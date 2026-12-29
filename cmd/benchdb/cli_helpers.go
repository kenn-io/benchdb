package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

var errUsage = errors.New("usage")

type usageErr struct {
	msg string
}

func (e usageErr) Error() string {
	return e.msg
}

func (e usageErr) Is(target error) bool {
	return target == errUsage
}

func usageError(message string) error {
	return usageErr{msg: message}
}

func commandUsageError(cmd *cobra.Command, format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	usage := strings.TrimRight(cmd.UsageString(), "\n")
	if message == "" {
		return usageError(usage)
	}
	return usageError(message + "\n" + usage)
}

func isUsage(err error) bool {
	return errors.Is(err, errUsage)
}

func configureCommand(cmd *cobra.Command) *cobra.Command {
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return commandUsageError(cmd, "%s", err)
	})
	return cmd
}

func resolveBearer(flagToken, server string) (string, error) {
	token, err := resolveTokenFromSources(flagToken, server)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", nil
	}
	return "Bearer " + token, nil
}

func newClient(server string) (*benchdb.Client, error) {
	client, err := benchdb.NewHTTPClient(server, newCLIHTTPClient())
	if err != nil {
		return nil, fmt.Errorf("create client: %w", err)
	}
	return client, nil
}

func newCLIHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 128
	transport.MaxIdleConnsPerHost = 64
	return &http.Client{Transport: rateLimitWaiter{next: transport}}
}

// rateLimitPatience is how long one request keeps trying while the server
// answers 429. Other jobs behind the same address share the allowance.
const rateLimitPatience = 5 * time.Minute

// rateLimitWaiter repeats a request that the server refused with a 429, after
// the wait the server asks for. The server refuses before it reads the
// request, so repeating a write is safe.
type rateLimitWaiter struct {
	next http.RoundTripper
}

func (w rateLimitWaiter) RoundTrip(req *http.Request) (*http.Response, error) {
	giveUp := time.Now().Add(rateLimitPatience)
	for {
		resp, err := w.next.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		wait := time.Duration(seconds) * time.Second
		if wait <= 0 || time.Now().Add(wait).After(giveUp) || (req.Body != nil && req.GetBody == nil) {
			return resp, nil
		}
		_ = resp.Body.Close()
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(wait):
		}
		if req.Body != nil {
			req = req.Clone(req.Context())
			if req.Body, err = req.GetBody(); err != nil {
				return nil, err
			}
		}
	}
}

func bearerRequestEditor(bearer string) runtime.RequestEditorFn {
	return func(_ context.Context, req *http.Request) error {
		if bearer != "" {
			req.Header.Set("Authorization", bearer)
		}
		return nil
	}
}

// keepNull prints an object that the server sent as null as null again. The
// default is {}, which makes a successful result look like a failed one.
var keepNull = json.FormatNilMapAsNull(true)

func writeJSONLine(stdout io.Writer, value any) error {
	out, err := json.Marshal(value, keepNull)
	if err != nil {
		return fmt.Errorf("encode output: %w", err)
	}
	fmt.Fprintln(stdout, string(out))
	return nil
}

func statusError(resp *http.Response, body []byte) error {
	return fmt.Errorf("server returned %s: %s", resp.Status, bytes.TrimSpace(body))
}
