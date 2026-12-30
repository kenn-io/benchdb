package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.kenn.io/kit/processtree"
)

const (
	credentialProviderTimeout   = time.Minute
	credentialProviderMaxOutput = 16 << 10
)

// credentialProvider is a local program that supplies short-lived tokens. It
// runs without a shell, reads one JSON request on stdin, and writes one JSON
// response to stdout. docs/site/auth-and-tokens.md describes the exchange.
type credentialProvider struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type credentialRequest struct {
	Version   int    `json:"version"`
	Operation string `json:"operation"`
	Endpoint  string `json:"endpoint"`
}

type credentialResponse struct {
	Version   int       `json:"version"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// exchange asks the program for a token. Errors never include what it printed,
// because that can hold the token.
func (p credentialProvider) exchange(ctx context.Context, operation, endpoint string) (credentialResponse, error) {
	var response credentialResponse
	request, err := json.Marshal(credentialRequest{Version: 1, Operation: operation, Endpoint: endpoint})
	if err != nil {
		return response, err
	}
	// The program has its own process group, so Ctrl-C reaches only the CLI.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, credentialProviderTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.Command, p.Args...)
	cmd.Stdin = bytes.NewReader(request)
	var stdout boundedBuffer
	cmd.Stdout = &stdout
	if err := processtree.Run(ctx, cmd, processtree.Options{}); err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return response, fmt.Errorf("credential provider %s: %w", p.Command, err)
	}
	if json.Unmarshal(stdout.data, &response) != nil || (response.Version != 0 && response.Version != 1) ||
		!validToken(response.Token) || response.ExpiresAt.IsZero() {
		return credentialResponse{}, fmt.Errorf("credential provider %s returned an invalid response", p.Command)
	}
	if !time.Now().Before(response.ExpiresAt) {
		return credentialResponse{}, fmt.Errorf("credential provider %s returned an expired token; check this computer's clock", p.Command)
	}
	return response, nil
}

// validToken accepts visible ASCII, which is what fits in the header.
func validToken(token string) bool {
	return token != "" && !strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' })
}

type boundedBuffer struct{ data []byte }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(b.data)+len(p) > credentialProviderMaxOutput {
		return 0, errors.New("the response is too long")
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

// providerTransport sends each request with a token from the provider. Tokens
// stay in memory. It serves one endpoint; the client that uses it refuses
// redirects, so a token goes nowhere else.
type providerTransport struct {
	next     http.RoundTripper
	provider credentialProvider
	endpoint string

	mu        sync.Mutex
	token     string
	renewAt   time.Time
	issued    bool  // The provider has supplied a token before.
	recovered bool  // The one replacement for a refused token is used up.
	err       error // The provider failed; later requests do not run it again.
}

func (t *providerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.currentToken(req.Context())
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	resp, err := t.send(req, token)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	// Only a read is repeated. A gateway can answer 401 after the server has
	// acted, so repeating a write could store it twice.
	if !t.refused(token) || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
		return resp, nil
	}
	_ = resp.Body.Close()
	if token, err = t.currentToken(req.Context()); err != nil {
		return nil, err
	}
	return t.send(req, token)
}

func (t *providerTransport) send(req *http.Request, token string) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return t.next.RoundTrip(req)
}

func (t *providerTransport) currentToken(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return "", t.err
	}
	if t.token != "" && time.Now().Before(t.renewAt) {
		return t.token, nil
	}
	operation := "authorize"
	if t.issued {
		operation = "renew"
	}
	response, err := t.provider.exchange(ctx, operation, t.endpoint)
	if err != nil {
		t.err = err
		return "", err
	}
	// Renew 30 seconds early, or halfway through a lifetime under a minute.
	// Round drops the monotonic clock, which can stop while a computer sleeps.
	left := time.Until(response.ExpiresAt)
	t.renewAt = time.Now().Round(0).Add(max(left/2, left-30*time.Second))
	t.token, t.issued = response.Token, true
	return t.token, nil
}

// refused forgets a token that the server refused and reports whether another
// one is worth trying. A server that refuses every token gets one replacement
// per command, not one per request.
func (t *providerTransport) refused(token string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != token {
		return true // Another request already replaced it.
	}
	if t.recovered {
		return false
	}
	t.recovered, t.token = true, ""
	return true
}
