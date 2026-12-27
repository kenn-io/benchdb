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
