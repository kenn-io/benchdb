package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	credentialHelperArg = "credential-helper"
	remoteSubprocessArg = "remote-subprocess"
	leakedSecret        = "must-stay-secret"
)

// credentialHelper is the test binary acting as a credential provider. It logs
// each request, and its Nth exchange supplies the token "token-N".
func credentialHelper(log, mode string) int {
	request, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 3
	}
	file, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 3
	}
	fmt.Fprintf(file, "%s\n", bytes.TrimSpace(request))
	if file.Close() != nil {
		return 3
	}
	written, err := os.ReadFile(log)
	if err != nil {
		return 3
	}
	hour := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if expiry, ok := strings.CutPrefix(mode, "expires:"); ok {
		fmt.Printf(`{"version":1,"token":"token-%d","expires_at":%q}`, bytes.Count(written, []byte("\n")), expiry)
		return 0
	}
	switch mode {
	case "ok":
		fmt.Printf(`{"version":1,"token":"token-%d","expires_at":%q}`, bytes.Count(written, []byte("\n")), hour)
	case "no expiry":
		fmt.Printf(`{"version":1,"token":"token-%d"}`, bytes.Count(written, []byte("\n")))
	case "exits with 2", "exits with 7":
		fmt.Printf(`{"version":1,"token":%q,"expires_at":%q}`, leakedSecret, hour)
		fmt.Fprintln(os.Stderr, leakedSecret)
		return int(mode[len(mode)-1] - '0')
	case "expired":
		fmt.Printf(`{"version":1,"token":%q,"expires_at":"2001-02-03T04:05:06Z"}`, leakedSecret)
	case "null expiry":
		fmt.Printf(`{"version":1,"token":%q,"expires_at":null}`, leakedSecret)
	case "unknown field":
		fmt.Printf(`{"version":1,"token":%q,"scope":"all"}`, leakedSecret)
	case "second document":
		fmt.Printf(`{"version":1,"token":%q} {}`, leakedSecret)
	case "no version":
		fmt.Printf(`{"token":%q}`, leakedSecret)
	case "no token":
		fmt.Printf(`{"version":1,"expires_at":%q}`, hour)
	case "header injection":
		fmt.Printf(`{"version":1,"token":"%s\nX-Other: 1","expires_at":%q}`, leakedSecret, hour)
	case "other version":
		fmt.Printf(`{"version":2,"token":%q,"expires_at":%q}`, leakedSecret, hour)
	case "not JSON":
		fmt.Print(leakedSecret)
	case "too long":
		fmt.Printf(`{"version":1,"token":%q,"expires_at":%q}`, strings.Repeat(leakedSecret, 2000), hour)
	}
	return 0
}

type remoteFixture struct {
	url  string // The saved URL.
	pem  string
	log  string
	mu   sync.Mutex
	seen []string // Method, path, and Authorization of each request.
}

func (f *remoteFixture) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

// exchanges returns the requests that the credential provider received.
func (f *remoteFixture) exchanges(t *testing.T) []string {
	t.Helper()
	file, err := os.Open(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	defer file.Close()
	var lines []string
	for scanner := bufio.NewScanner(file); scanner.Scan(); {
		lines = append(lines, scanner.Text())
	}
	return lines
}

func isolateConfig(t *testing.T) string {
	t.Helper()
	t.Setenv("BENCHDB_TOKEN", "")
	t.Setenv("BENCHDB_SERVER_URL", "")
	dir := filepath.Join(t.TempDir(), "benchdb")
	previous := credentialsPathFn
	credentialsPathFn = func() (string, error) { return filepath.Join(dir, "credentials.json"), nil }
	t.Cleanup(func() { credentialsPathFn = previous })
	return dir
}

// saveRemoteServer starts an HTTPS server below /tools/bench and saves it with
// `remote configure`. An empty mode saves no credential provider.
func saveRemoteServer(t *testing.T, mode string, handler http.HandlerFunc) *remoteFixture {
	t.Helper()
	isolateConfig(t)
	f := &remoteFixture{log: filepath.Join(t.TempDir(), "exchanges")}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	f.url = server.URL + "/tools/bench"
	f.pem = certificatePEM(server.Certificate().Raw)
	settings := map[string]any{"version": 1, "url": f.url, "certificate": f.pem}
	if mode != "" {
		helper, err := os.Executable()
		require.NoError(t, err)
		settings["credential_provider"] = []string{helper, credentialHelperArg, f.log, mode}
	}
	configure(t, settings)
	return f
}

func certificatePEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func configure(t *testing.T, settings map[string]any) string {
	t.Helper()
	document, err := json.Marshal(settings)
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	require.Zero(t, runWithInput([]string{"remote", "configure", "--json"}, bytes.NewReader(document), &stdout, &stderr), stderr.String())
	return stdout.String()
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	require.Zero(t, run(args, &stdout, &stderr), stderr.String())
	return stdout.String()
}

func accept(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"one","history_fingerprint":"fp"}`)
		return
	}
	_, _ = io.WriteString(w, `{}`)
}

// acceptOnly answers 401 to every request without the token.
func acceptOnly(token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		accept(w, r)
	}
}

func TestRemoteConfigureShowRemove(t *testing.T) {
	const nothing = `{"version":1,"configured":false}`
	dir := isolateConfig(t)
	assert.JSONEq(t, nothing, mustRun(t, "remote", "show", "--json"))
	source := httptest.NewUnstartedServer(nil)
	source.StartTLS()
	t.Cleanup(source.Close)
	roots := certificatePEM(source.Certificate().Raw)
	provider := []string{"bench-token", "--account", "a b"}

	saved := configure(t, map[string]any{
		"version": 1, "url": "https://Bench.Example.com:443/tools/bench/", "certificate": roots + "\n" + roots, "credential_provider": provider,
	})
	want, err := json.Marshal(map[string]any{
		"version": 1, "configured": true, "url": "https://bench.example.com/tools/bench",
		"certificate": roots + "\n" + roots, "credential_provider": provider,
	})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), saved)
	assert.JSONEq(t, string(want), mustRun(t, "remote", "show", "--json"))
	info, err := os.Stat(filepath.Join(dir, "remote.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	configure(t, map[string]any{"version": 1, "url": "https://[FE80::1%25Eth0]:443/tools/bench/"})
	assert.JSONEq(t, `{"version":1,"configured":true,"url":"https://[fe80::1%25Eth0]/tools/bench"}`, mustRun(t, "remote", "show", "--json"),
		"an IPv6 address with a zone keeps its percent-escaping when saved and reloaded")

	configure(t, map[string]any{"version": 1, "url": "https://other.example.com"})
	assert.JSONEq(t, `{"version":1,"configured":true,"url":"https://other.example.com"}`, mustRun(t, "remote", "show", "--json"),
		"a new server does not inherit the certificate or credential provider of the old one")

	mustRun(t, "remote", "remove")
	mustRun(t, "remote", "remove")
	assert.JSONEq(t, nothing, mustRun(t, "remote", "show", "--json"))
	assert.Equal(t, 2, run([]string{"series", "list"}, io.Discard, io.Discard))
}

func TestRemoteConfigureRejectsInvalidSettings(t *testing.T) {
	dir := isolateConfig(t)
	source := httptest.NewUnstartedServer(nil)
	source.StartTLS()
	t.Cleanup(source.Close)
	roots := certificatePEM(source.Certificate().Raw)
	quoted := func(text string) string {
		out, err := json.Marshal(text)
		require.NoError(t, err)
		return string(out)
	}
	const good = `"version":1,"url":"https://bench.example.com"`
	key := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte(leakedSecret)}))
	for name, document := range map[string]string{
		"nothing":             ``,
		"null":                `null`,
		"two documents":       `{` + good + `} {}`,
		"no version":          `{"url":"https://bench.example.com"}`,
		"other version":       `{"version":2,"url":"https://bench.example.com"}`,
		"no URL":              `{"version":1}`,
		"unknown field":       `{` + good + `,"token":"` + leakedSecret + `"}`,
		"repeated field":      `{` + good + `,"url":"https://other.example.com"}`,
		"cleartext":           `{"version":1,"url":"http://bench.example.com"}`,
		"cleartext LAN":       `{"version":1,"url":"http://192.0.2.1:8080"}`,
		"loopback look-alike": `{"version":1,"url":"http://127.0.0.1.example.com"}`,
		"localhost subdomain": `{"version":1,"url":"http://localhost.example.com"}`,
		"cleartext provider":  `{"version":1,"url":"http://127.0.0.1:8080","credential_provider":["bench-token"]}`,
		"cleartext pin":       `{"version":1,"url":"http://127.0.0.1:8080","certificate":` + quoted(roots) + `}`,
		"no host":             `{"version":1,"url":"https:///bench"}`,
		"credentials":         `{"version":1,"url":"https://user:` + leakedSecret + `@bench.example.com"}`,
		"query":               `{"version":1,"url":"https://bench.example.com?a=` + leakedSecret + `"}`,
		"unclean path":        `{"version":1,"url":"https://bench.example.com/a/../b"}`,
		"null certificate":    `{` + good + `,"certificate":null}`,
		"blank certificate":   `{` + good + `,"certificate":" "}`,
		"not PEM":             `{` + good + `,"certificate":"` + leakedSecret + `"}`,
		"broken certificate":  `{` + good + `,"certificate":` + quoted(certificatePEM([]byte("x"))+roots) + `}`,
		"private key":         `{` + good + `,"certificate":` + quoted(roots+key) + `}`,
		"null provider":       `{` + good + `,"credential_provider":null}`,
		"empty provider":      `{` + good + `,"credential_provider":[]}`,
		"blank argument":      `{` + good + `,"credential_provider":["bench-token",""]}`,
		"null argument":       `{` + good + `,"credential_provider":["bench-token",null]}`,
		"provider is text":    `{` + good + `,"credential_provider":"bench-token"}`,
		"too long":            `{` + good + `}` + strings.Repeat(" ", jsonDocumentLimit),
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			assert.Equal(t, 2, runWithInput([]string{"remote", "configure"}, strings.NewReader(document), &stdout, &stderr), stderr.String())
			assert.Empty(t, stdout.String())
			assert.NotContains(t, stderr.String(), leakedSecret)
			assert.NoFileExists(t, filepath.Join(dir, "remote.json"))
		})
	}
}

func TestRemoteConfigureURL(t *testing.T) {
	for given, want := range map[string]string{
		"https://Bench.Example.com:443/tools/bench/": "https://bench.example.com/tools/bench",
		"http://127.0.0.1:8080":                      "http://127.0.0.1:8080",
		"http://LOCALHOST:80/":                       "http://localhost",
		"http://[::1]:8080":                          "http://[::1]:8080",
	} {
		t.Run(given, func(t *testing.T) {
			isolateConfig(t)
			configure(t, map[string]any{"version": 1, "url": "https://old.example.com", "credential_provider": []string{"bench-token"}})
			var stderr bytes.Buffer
			require.Zero(t, runWithInput([]string{"remote", "configure", "--url", given}, strings.NewReader(""), io.Discard, &stderr), stderr.String())
			assert.JSONEq(t, `{"version":1,"configured":true,"url":"`+want+`"}`, mustRun(t, "remote", "show", "--json"))
		})
	}
}

func TestRemoteConfigureRejectsAnUnusableURLFlag(t *testing.T) {
	dir := isolateConfig(t)
	for _, given := range []string{
		"",
		"http://bench.example.com",
		"https://user:" + leakedSecret + "@bench.example.com",
	} {
		var stderr bytes.Buffer
		assert.Equal(t, 2, runWithInput([]string{"remote", "configure", "--url", given}, strings.NewReader(""), io.Discard, &stderr), given)
		assert.NotContains(t, stderr.String(), leakedSecret)
		assert.NoFileExists(t, filepath.Join(dir, "remote.json"))
	}
}

func TestRemoteConfigureDoesNotWaitForATerminal(t *testing.T) {
	isolateConfig(t)
	// The null device is a character device, as a terminal is.
	terminal, err := os.Open(os.DevNull)
	require.NoError(t, err)
	t.Cleanup(func() { _ = terminal.Close() })
	var stderr bytes.Buffer
	assert.Equal(t, 2, runWithInput([]string{"remote", "configure"}, terminal, io.Discard, &stderr))
	assert.Contains(t, stderr.String(), "--url is required")
	assert.Contains(t, stderr.String(), "Usage:")
	assert.Zero(t, runWithInput([]string{"remote", "configure", "--url", "https://bench.example.com"}, terminal, io.Discard, &stderr))
}

func TestRemoteConfigureURLDoesNotReadStdin(t *testing.T) {
	isolateConfig(t)
	const remaining = "next-loop-line\n"
	stdin := strings.NewReader(remaining)
	assert.Zero(t, runWithInput([]string{"remote", "configure", "--url", "https://bench.example.com"}, stdin, io.Discard, io.Discard))
	assert.Contains(t, mustRun(t, "remote", "show", "--json"), "https://bench.example.com")
	unread, err := io.ReadAll(stdin)
	require.NoError(t, err)
	assert.Equal(t, remaining, string(unread))

	pipeIn, pipeOut := io.Pipe()
	t.Cleanup(func() { _ = pipeOut.Close() })
	assert.Zero(t, runWithInput([]string{"remote", "configure", "--url", "https://bench2.example.com"}, pipeIn, io.Discard, io.Discard))
	assert.Contains(t, mustRun(t, "remote", "show", "--json"), "https://bench2.example.com")
}

func TestSavedLocalServerWorksOverHTTP(t *testing.T) {
	isolateConfig(t)
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		accept(w, r)
	}))
	t.Cleanup(server.Close)
	require.Zero(t, runWithInput([]string{"remote", "configure", "--url", server.URL}, strings.NewReader(""), io.Discard, io.Discard))
	mustRun(t, "series", "list")
	mustRun(t, "results", "submit", filepath.Join("testdata", "result.json"))
	assert.Equal(t, []string{"GET /api/series", "POST /api/results"}, seen)
}

func TestCommandsUseTheSavedServerAndProvider(t *testing.T) {
	f := saveRemoteServer(t, "ok", accept)
	fixture := filepath.Join("testdata", "result.json")
	for _, tc := range []struct {
		request string
		args    []string
	}{
		{"POST /tools/bench/api/results", []string{"results", "submit", fixture}},
		{"GET /tools/bench/api/benchmark-results/one", []string{"results", "get", "one"}},
		{"GET /tools/bench/api/compare/benchmark-results", []string{"compare", "one", "two"}},
		{"GET /tools/bench/api/series", []string{"series", "list"}},
		{"GET /tools/bench/api/trends", []string{"trends", "--repository", "https://github.com/org/repo", "--hardware", "h", "--name", "n"}},
		{"GET /tools/bench/api/releases", []string{"releases", "--repository", "https://github.com/org/repo"}},
		{"GET /tools/bench/api/table", []string{"table", "--repository", "https://github.com/org/repo", "--name", "n", "--rows", "machine", "--columns", "commit"}},
		{"GET /tools/bench/api/history/one", []string{"history", "export", "one"}},
		{"GET /tools/bench/api/ci/report", []string{"ci", "report", "--run-ids", "one"}},
		{"GET /tools/bench/api/dashboards", []string{"dashboards", "list"}},
		{"GET /tools/bench/api/tokens", []string{"auth", "token", "list"}},
	} {
		t.Run(strings.Join(tc.args[:2], " "), func(t *testing.T) {
			require.NoError(t, os.RemoveAll(f.log))
			before := len(f.requests())
			mustRun(t, tc.args...)
			assert.Equal(t, []string{tc.request + " Bearer token-1"}, f.requests()[before:])
			exchanges := f.exchanges(t)
			require.Len(t, exchanges, 1)
			assert.JSONEq(t, `{"version":1,"endpoint":"`+f.url+`"}`, exchanges[0])
		})
	}
}

func TestReadRenewsARefusedTokenOnce(t *testing.T) {
	const read = "GET /tools/bench/api/series Bearer "
	for _, tc := range []struct {
		name, accepted string
		code           int
	}{{"replacement works", "token-2", 0}, {"replacement is refused", "none", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			f := saveRemoteServer(t, "ok", acceptOnly(tc.accepted))
			assert.Equal(t, tc.code, run([]string{"series", "list"}, io.Discard, io.Discard))
			assert.Equal(t, []string{read + "token-1", read + "token-2"}, f.requests())
			assert.Len(t, f.exchanges(t), 2)
		})
	}
}

func TestReadGetsOneNewTokenAcrossRateLimitWaits(t *testing.T) {
	const read = "GET /tools/bench/api/series Bearer "
	for _, tc := range []struct {
		name     string
		statuses []int
		tokens   []string
		code     int
	}{
		{"refused before and after a wait", []int{401, 429, 401}, []string{"token-1", "token-2", "token-2"}, 1},
		{"refused after a wait", []int{429, 401, 200}, []string{"token-1", "token-1", "token-2"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers := make(chan int, len(tc.statuses))
			for _, status := range tc.statuses {
				answers <- status
			}
			f := saveRemoteServer(t, "ok", func(w http.ResponseWriter, _ *http.Request) {
				status := http.StatusTeapot // Only an extra request gets this.
				select {
				case status = <-answers:
				default:
				}
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{}`)
			})
			var stderr bytes.Buffer
			assert.Equal(t, tc.code, run([]string{"series", "list"}, io.Discard, &stderr), stderr.String())
			var want []string
			for _, token := range tc.tokens {
				want = append(want, read+token)
			}
			assert.Equal(t, want, f.requests())
			assert.Len(t, f.exchanges(t), 2)
			if tc.code != 0 {
				assert.Contains(t, stderr.String(), "401")
			}
		})
	}
}

func TestSubmitNeverRepeatsARefusedResult(t *testing.T) {
	const submit = "POST /tools/bench/api/results Bearer "
	result := filepath.Join("testdata", "result.json")
	f := saveRemoteServer(t, "ok", acceptOnly("token-2"))
	var stdout, stderr bytes.Buffer

	assert.Equal(t, 1, run([]string{"results", "submit", result}, &stdout, &stderr))
	assert.Equal(t, []string{submit + "token-1"}, f.requests())
	assert.Contains(t, stderr.String(), "401")

	// Later results in a batch get the new token; the refused one stays failed.
	require.NoError(t, os.Remove(f.log))
	assert.Equal(t, 1, run([]string{"results", "submit", result, result, result, "--jobs", "1"}, &stdout, &stderr))
	assert.Equal(t, []string{submit + "token-1", submit + "token-2", submit + "token-2"}, f.requests()[1:])
	assert.Equal(t, 2, strings.Count(stdout.String(), `"ok":true`))
	assert.Equal(t, 1, strings.Count(stdout.String(), `"ok":false`))
}

func TestEveryRefusedTokenIsForgotten(t *testing.T) {
	const submit = "POST /tools/bench/api/results Bearer "
	result := filepath.Join("testdata", "result.json")
	f := saveRemoteServer(t, "ok", acceptOnly("token-3"))
	assert.Equal(t, 1, run([]string{"results", "submit", result, result, result, result, "--jobs", "1"}, io.Discard, io.Discard))
	assert.Equal(t, []string{submit + "token-1", submit + "token-2", submit + "token-3", submit + "token-3"}, f.requests())
}

func TestSubmitWithAProviderIsNotRepeatedAfterRateLimit(t *testing.T) {
	f := saveRemoteServer(t, "ok", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	var stderr bytes.Buffer
	assert.Equal(t, 1, run([]string{"results", "submit", filepath.Join("testdata", "result.json")}, io.Discard, &stderr))
	assert.Equal(t, []string{"POST /tools/bench/api/results Bearer token-1"}, f.requests())
	assert.Contains(t, stderr.String(), "429")
}

func TestTokenWithoutExpiryLastsForTheCommand(t *testing.T) {
	const submit = "POST /tools/bench/api/results Bearer token-1"
	result := filepath.Join("testdata", "result.json")
	f := saveRemoteServer(t, "no expiry", accept)
	mustRun(t, "results", "submit", result, result, "--jobs", "1")
	assert.Equal(t, []string{submit, submit}, f.requests())
	assert.Len(t, f.exchanges(t), 1)
}

func TestProviderTokenStaysWithTheSavedServer(t *testing.T) {
	f := saveRemoteServer(t, "ok", accept)
	require.NoError(t, saveRemoteToken(t, f.url, "saved-login"))
	// The flag wins over the variable.
	t.Setenv("BENCHDB_SERVER_URL", f.url)
	var seen []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		accept(w, r)
	}))
	t.Cleanup(other.Close)

	mustRun(t, "series", "list", "--server", other.URL)
	mustRun(t, "results", "submit", filepath.Join("testdata", "result.json"), "--server", other.URL)
	assert.Equal(t, []string{"GET ", "POST "}, seen)

	// Another path or scheme on the same host is another server, which also
	// does not get the saved certificate.
	for _, server := range []string{
		strings.TrimSuffix(f.url, "/tools/bench"), f.url + "/nested", strings.Replace(f.url, "https:", "http:", 1),
	} {
		assert.NotZero(t, run([]string{"series", "list", "--server", server}, io.Discard, io.Discard), server)
	}
	assert.Empty(t, f.requests())
	assert.Empty(t, f.exchanges(t), "the provider runs only for the saved server")

	mustRun(t, "series", "list", "--server", f.url+"/")
	assert.Equal(t, []string{"GET /tools/bench/api/series Bearer token-1"}, f.requests())
}

func TestServerVariableOverridesTheSavedServer(t *testing.T) {
	f := saveRemoteServer(t, "ok", accept)
	var seen []string
	record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		accept(w, r)
	})
	other := httptest.NewServer(record)
	t.Cleanup(other.Close)
	t.Setenv("BENCHDB_SERVER_URL", other.URL)
	mustRun(t, "series", "list")
	mustRun(t, "results", "submit", filepath.Join("testdata", "result.json"))
	assert.Equal(t, []string{"GET ", "POST "}, seen)
	assert.Equal(t, 2, run([]string{"series", "list", "--server", ""}, io.Discard, io.Discard),
		"an empty flag does not select the variable either")

	// Test servers share one certificate, so only the saved one makes this fail.
	otherTLS := httptest.NewTLSServer(record)
	t.Cleanup(otherTLS.Close)
	t.Setenv("BENCHDB_SERVER_URL", otherTLS.URL)
	var stderr bytes.Buffer
	assert.Equal(t, 1, run([]string{"series", "list"}, io.Discard, &stderr))
	assert.Contains(t, stderr.String(), "certificate")

	assert.Len(t, seen, 2)
	assert.Empty(t, f.requests())
	assert.Empty(t, f.exchanges(t))

	t.Setenv("BENCHDB_SERVER_URL", f.url)
	mustRun(t, "series", "list")
	assert.Equal(t, []string{"GET /tools/bench/api/series Bearer token-1"}, f.requests(), "the saved URL gets the saved settings")
}

func saveRemoteToken(t *testing.T, server, token string) error {
	t.Helper()
	path, err := credentialsPathFn()
	require.NoError(t, err)
	return saveToken(path, server, token)
}

func TestExplicitTokenOverridesTheProvider(t *testing.T) {
	const read = "GET /tools/bench/api/history/one Bearer "
	f := saveRemoteServer(t, "ok", accept)
	t.Setenv("BENCHDB_TOKEN", "from-env")
	mustRun(t, "history", "export", "one")
	mustRun(t, "history", "export", "one", "--token", "from-flag")
	assert.Equal(t, []string{read + "from-env", read + "from-flag"}, f.requests())
	assert.Empty(t, f.exchanges(t))
}

func TestSavedServerUsesTheSavedLoginWithoutAProvider(t *testing.T) {
	f := saveRemoteServer(t, "", accept)
	require.NoError(t, saveRemoteToken(t, f.url, "saved-login"))
	mustRun(t, "series", "list")
	assert.Equal(t, []string{"GET /tools/bench/api/series Bearer saved-login"}, f.requests())
}

func TestSavedServerCannotRedirect(t *testing.T) {
	var reached []string
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.Header.Get("Authorization"))
	}))
	t.Cleanup(target.Close)
	f := saveRemoteServer(t, "ok", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	for _, args := range [][]string{
		{"series", "list"},
		{"results", "submit", filepath.Join("testdata", "result.json")},
		{"history", "export", "one", "--token", "from-flag"},
	} {
		var stderr bytes.Buffer
		assert.Equal(t, 1, run(args, io.Discard, &stderr))
		assert.Contains(t, stderr.String(), "redirects to "+strings.TrimPrefix(target.URL, "http://"))
	}
	assert.Len(t, f.requests(), 3)
	assert.Empty(t, reached)
}

func TestSavedCertificateIsTheOnlyTrustedRoot(t *testing.T) {
	f := saveRemoteServer(t, "ok", accept)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	require.NoError(t, err)
	otherCA := certificatePEM(der)
	configure(t, map[string]any{"version": 1, "url": f.url, "certificate": otherCA})

	var stderr bytes.Buffer
	assert.Equal(t, 1, run([]string{"series", "list"}, io.Discard, &stderr))
	assert.Contains(t, stderr.String(), "certificate")
	assert.Empty(t, f.requests())

	if runtime.GOOS != "linux" {
		return
	}
	// Run an isolated process whose system root store trusts the server's
	// certificate via SSL_CERT_FILE: without a saved certificate it connects,
	// and with a different saved certificate system trust must not bypass it.
	exe, err := os.Executable()
	require.NoError(t, err)
	certFile := filepath.Join(t.TempDir(), "system-root.pem")
	require.NoError(t, os.WriteFile(certFile, []byte(f.pem), 0o600))
	xdgConfig := t.TempDir()
	runSub := func(stdin []byte, args ...string) (int, string) {
		cmd := exec.CommandContext(t.Context(), exe, append([]string{remoteSubprocessArg}, args...)...)
		cmd.Env = append(os.Environ(),
			"SSL_CERT_FILE="+certFile,
			"XDG_CONFIG_HOME="+xdgConfig,
			"BENCHDB_SERVER_URL=",
			"BENCHDB_TOKEN=",
		)
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		out, runErr := cmd.CombinedOutput()
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			return exitErr.ExitCode(), string(out)
		}
		require.NoError(t, runErr, string(out))
		return 0, string(out)
	}

	withoutPin, err := json.Marshal(map[string]any{"version": 1, "url": f.url})
	require.NoError(t, err)
	code, out := runSub(withoutPin, "remote", "configure")
	require.Equal(t, 0, code, out)
	code, out = runSub(nil, "series", "list")
	assert.Equal(t, 0, code, "server trusted by system roots succeeds without a saved certificate: %s", out)
	assert.Len(t, f.requests(), 1)

	withOtherPin, err := json.Marshal(map[string]any{"version": 1, "url": f.url, "certificate": otherCA})
	require.NoError(t, err)
	code, out = runSub(withOtherPin, "remote", "configure")
	require.Equal(t, 0, code, out)
	code, out = runSub(nil, "series", "list")
	assert.Equal(t, 1, code, "different saved certificate must not fall back to system roots: %s", out)
	assert.Contains(t, out, "certificate")
	assert.Len(t, f.requests(), 1)
}

func TestCredentialProviderFailuresStopTheRequest(t *testing.T) {
	for _, mode := range []string{
		"exits with 2", "exits with 7", "expired", "null expiry", "unknown field", "second document", "no version",
		"no token", "header injection", "other version", "not JSON", "too long",
	} {
		t.Run(mode, func(t *testing.T) {
			f := saveRemoteServer(t, mode, accept)
			require.NoError(t, saveRemoteToken(t, f.url, "saved-login"))
			var stdout, stderr bytes.Buffer
			result := filepath.Join("testdata", "result.json")
			assert.Equal(t, 1, run([]string{"results", "submit", result, result}, &stdout, &stderr))
			assert.Empty(t, f.requests(), "no request goes out without the provider's token")
			assert.Contains(t, stdout.String(), "credential provider")
			assert.NotContains(t, stdout.String()+stderr.String(), leakedSecret)
			assert.Len(t, f.exchanges(t), 1, "a failed provider does not run again for each result")

			stderr.Reset()
			assert.Equal(t, 1, run([]string{"series", "list"}, io.Discard, &stderr), "the provider's exit status is not the command's")
			assert.Contains(t, stderr.String(), "credential provider")
			assert.NotContains(t, stderr.String(), leakedSecret)
			assert.NotContains(t, stderr.String(), "exit status")
		})
	}
}

func TestProviderRenewsATokenNearExpiry(t *testing.T) {
	helper, err := os.Executable()
	require.NoError(t, err)
	f := &remoteFixture{log: filepath.Join(t.TempDir(), "exchanges")}
	now := time.Date(2026, 10, 24, 15, 0, 0, 0, time.UTC)
	expiry := now.Add(2 * time.Minute).Format(time.RFC3339)
	transport := &providerTransport{
		argv:     []string{helper, credentialHelperArg, f.log, "expires:" + expiry},
		endpoint: "https://bench.example.com",
		now:      func() time.Time { return now },
	}
	token, err := transport.currentToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "token-1", token)

	now = now.Add(89 * time.Second) // 31s left: still before the 30s lead window.
	token, err = transport.currentToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "token-1", token, "a token is reused before its computed renewal time")

	now = now.Add(2 * time.Second) // 29s left: past the 30s lead window, still before expiry.
	token, err = transport.currentToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "token-2", token, "production code calculates renewal from expires_at")
}

func TestLoginExchangeTrustsTheSavedCertificateAndSendsNoToken(t *testing.T) {
	f := saveRemoteServer(t, "ok", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"token":"cb_new","prefix":"cb_n"}`)
	})
	saved, err := loadRemote()
	require.NoError(t, err)
	token, _, err := exchangeCode(t.Context(), serverTarget{url: f.url, saved: saved}, "code")
	require.NoError(t, err)
	assert.Equal(t, "cb_new", token)
	assert.Equal(t, []string{"POST /tools/bench/api/auth/cli-exchange "}, f.requests())
	assert.Empty(t, f.exchanges(t))
}

func TestUnusableSavedServerStopsOnlyCommandsThatNeedIt(t *testing.T) {
	dir := isolateConfig(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		accept(w, r)
	}))
	t.Cleanup(server.Close)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	for _, saved := range []string{`{`, `{"version":1,"url":"http://bench.example.com"}`} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "remote.json"), []byte(saved), 0o600))
		var stderr bytes.Buffer
		assert.Equal(t, 2, run([]string{"series", "list"}, io.Discard, &stderr))
		assert.Contains(t, stderr.String(), "saved server")
		mustRun(t, "series", "list", "--server", server.URL)
	}
}

func TestEmptyServerFlagDoesNotSelectTheSavedServer(t *testing.T) {
	f := saveRemoteServer(t, "ok", accept)
	assert.Equal(t, 2, run([]string{"results", "submit", filepath.Join("testdata", "result.json"), "--server", ""}, io.Discard, io.Discard))
	assert.Empty(t, f.requests())
}

func TestVersionJSON(t *testing.T) {
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(mustRun(t, "version", "--json")), &got))
	assert.Equal(t, "benchdb", got["name"])
	assert.NotEmpty(t, got["version"])
	assert.Contains(t, got, "revision")
	assert.Len(t, got, 3)
	assert.Equal(t, mustRun(t, "--version"), mustRun(t, "version"))
}
