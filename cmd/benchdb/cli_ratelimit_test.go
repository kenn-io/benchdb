package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/sdk/go/benchdb"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCLIWaitsOutRateLimit(t *testing.T) {
	const payload = `{"run_id":"r1"}`
	for _, tc := range []struct {
		name      string
		refusals  int
		wantOK    bool
		wantTries int
		wantWait  time.Duration
	}{
		{name: "accepted after two refusals", refusals: 2, wantOK: true, wantTries: 3, wantWait: 2 * time.Minute},
		{name: "gives up in the end", refusals: 100, wantTries: 6, wantWait: 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tries := 0
				client, err := benchdb.NewHTTPClient("http://benchdb.example", &http.Client{Transport: rateLimitWaiter{next: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					tries++
					sent, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					assert.JSONEq(t, payload, string(sent), "every try sends the whole result")
					status, body, header := http.StatusCreated, `{"id":"res-1","history_fingerprint":"fp"}`, http.Header{"Content-Type": {"application/json"}}
					if tries <= tc.refusals {
						status, body = http.StatusTooManyRequests, `{"status":429}`
						header.Set("Retry-After", "60")
					}
					return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})}})
				require.NoError(t, err)

				start := time.Now()
				line, err := submitBody(t.Context(), client, &benchdb.SubmitResultHeaders{}, "http://benchdb.example", submitRequestBody{Body: []byte(payload)})
				assert.Equal(t, tc.wantOK, line.OK)
				assert.Equal(t, tc.wantOK, err == nil)
				assert.Equal(t, tc.wantTries, tries)
				assert.Equal(t, tc.wantWait, time.Since(start))
			})
		})
	}
}

// A gateway can answer 429 after the server has acted, so with a credential
// provider only reads wait.
func TestReadsStillWaitOutRateLimitWithAProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for method, want := range map[string]int{http.MethodGet: 2, http.MethodPost: 1, http.MethodPut: 1, http.MethodDelete: 1} {
			tries := 0
			waiter := rateLimitWaiter{readsOnly: true, next: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				tries++
				status := http.StatusTooManyRequests
				if tries > 1 {
					status = http.StatusOK
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"60"}}, Body: http.NoBody, Request: r}, nil
			})}
			request, err := http.NewRequestWithContext(t.Context(), method, "https://bench.example.com", nil)
			require.NoError(t, err)
			response, err := waiter.RoundTrip(request)
			require.NoError(t, err)
			response.Body.Close()
			assert.Equal(t, want, tries, method)
		}
	})
}
