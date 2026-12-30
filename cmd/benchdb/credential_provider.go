package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	"go.kenn.io/kit/processtree"
)

const credentialProviderTimeout = time.Minute

// bearerToken is the token syntax that fits in an Authorization header.
var bearerToken = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

type credentialRequest struct {
	Version  int    `json:"version"`
	Endpoint string `json:"endpoint"`
}

type credentialResponse struct {
	Version   int        `json:"version"`
	Token     string     `json:"token"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// requestCredential runs the credential provider, a local program that reads
// one JSON request on stdin and writes one JSON response to stdout. It runs
// without a shell. docs/site/auth-and-tokens.md describes the exchange. Errors
// never include what the program printed, because that can hold the token, or
// wrap its exit status, which would become the exit status of this command.
func requestCredential(ctx context.Context, argv []string, endpoint string, now time.Time) (credentialResponse, error) {
	var response credentialResponse
	request, err := json.Marshal(credentialRequest{Version: 1, Endpoint: endpoint})
	if err != nil {
		return response, err
	}
	if len(request) >= jsonDocumentLimit {
		return response, errors.New("the server URL is too long for the credential provider")
	}
	// The program has its own process group, so Ctrl-C reaches only the CLI.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, credentialProviderTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = bytes.NewReader(append(request, '\n'))
	var stdout boundedBuffer
	cmd.Stdout = &stdout
	err = processtree.Run(ctx, cmd, processtree.Options{})
	exit, exited := errors.AsType[*exec.ExitError](err)
	switch {
	case stdout.overflow:
		return response, errors.New("the credential provider printed more than 16 KiB")
	case ctx.Err() != nil:
		return response, fmt.Errorf("credential provider stopped: %w", context.Cause(ctx))
	case exited && exit.ExitCode() == 2:
		return response, errors.New("the credential provider does not accept this server or its own settings")
	case exited:
		return response, errors.New("the credential provider failed")
	case err != nil:
		return response, fmt.Errorf("run credential provider: %w", err)
	}
	if !decodeStrict(stdout.data, &response) || response.Version != 1 || !bearerToken.MatchString(response.Token) {
		return credentialResponse{}, errors.New("the credential provider returned an invalid response")
	}
	if response.ExpiresAt != nil && !now.Before(*response.ExpiresAt) {
		return credentialResponse{}, errors.New("the credential provider returned an expired token; check this computer's clock")
	}
	return response, nil
}

type boundedBuffer struct {
	data     []byte
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(b.data)+len(p) > jsonDocumentLimit {
		b.overflow = true
		return 0, io.ErrShortWrite
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

// providerTransport sends each request with a token from the credential
// provider. Tokens stay in memory. It serves one endpoint, and the client that
// uses it refuses redirects, so a token goes nowhere else.
type providerTransport struct {
	next     http.RoundTripper
	argv     []string
	endpoint string
	now      func() time.Time

	mu      sync.Mutex
	token   string
	renewAt time.Time // Zero for a token without an expiry.
	err     error     // The provider failed; later requests do not run it again.
}

func (t *providerTransport) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *providerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.send(req)
	// Only a read is repeated, and only once. A gateway can answer 401 after
	// the server has acted, so repeating a write could store it twice.
	if err == nil && resp.StatusCode == http.StatusUnauthorized && isRead(req) {
		_ = resp.Body.Close()
		return t.send(req)
	}
	return resp, err
}

// send tries a request once and forgets a token that the server refuses.
func (t *providerTransport) send(req *http.Request) (*http.Response, error) {
	token, err := t.currentToken(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := t.next.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		t.mu.Lock()
		if t.token == token { // Another request can have replaced it already.
			t.token = ""
		}
		t.mu.Unlock()
	}
	return resp, err
}

func (t *providerTransport) currentToken(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return "", t.err
	}
	now := t.clock()
	if t.token != "" && (t.renewAt.IsZero() || now.Before(t.renewAt)) {
		return t.token, nil
	}
	response, err := requestCredential(ctx, t.argv, t.endpoint, now)
	if err != nil {
		t.err = err
		return "", err
	}
	t.token, t.renewAt = response.Token, time.Time{}
	if response.ExpiresAt != nil {
		// Renew 30 seconds early, or halfway through a lifetime under a minute.
		// Round drops the monotonic clock, which can stop while a computer sleeps.
		now = t.clock()
		left := response.ExpiresAt.Sub(now)
		t.renewAt = now.Round(0).Add(max(left/2, left-30*time.Second))
	}
	return t.token, nil
}
