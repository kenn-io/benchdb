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
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	credentialHelperArg = "credential-helper"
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
	fmt.Fprintf(file, "%s\n", request)
	if file.Close() != nil {
		return 3
	}
	written, err := os.ReadFile(log)
	if err != nil {
		return 3
	}
	hour := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	switch mode {
	case "ok":
		fmt.Printf(`{"version":1,"token":"token-%d","expires_at":%q}`, bytes.Count(written, []byte("\n")), hour)
	case "fails":
		fmt.Printf(`{"version":1,"token":%q,"expires_at":%q}`, leakedSecret, hour)
		fmt.Fprintln(os.Stderr, leakedSecret)
		return 1
	case "expired":
		fmt.Printf(`{"version":1,"token":%q,"expires_at":"2001-02-03T04:05:06Z"}`, leakedSecret)
	case "no expiry":
		fmt.Printf(`{"version":1,"token":%q}`, leakedSecret)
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
	ca   string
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
	f.ca = writeCertificate(t, server.Certificate().Raw)
	args := []string{"remote", "configure", "--url", f.url, "--ca-cert", f.ca}
	if mode != "" {
		helper, err := os.Executable()
		require.NoError(t, err)
		args = append(args, "--credential-provider", helper)
		for _, arg := range []string{credentialHelperArg, f.log, mode} {
			args = append(args, "--credential-provider-arg", arg)
		}
	}
	mustRun(t, args...)
	return f
}

func writeCertificate(t *testing.T, der []byte) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return file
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
	dir := isolateConfig(t)
	source := httptest.NewUnstartedServer(nil)
	source.StartTLS()
	t.Cleanup(source.Close)
	ca := writeCertificate(t, source.Certificate().Raw)
	helper, err := os.Executable()
	require.NoError(t, err)

	mustRun(t, "remote", "configure", "--url", "https://Bench.Example.com:443/tools/bench/", "--ca-cert", ca,
		"--credential-provider", helper, "--credential-provider-arg", "--account", "--credential-provider-arg", "a b")
	want, err := json.Marshal(map[string]any{
		"url": "https://bench.example.com/tools/bench", "ca_cert": ca,
		"credential_provider": map[string]any{"command": helper, "args": []string{"--account", "a b"}},
	})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), mustRun(t, "remote", "show", "--json"))
	info, err := os.Stat(filepath.Join(dir, "remote.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	mustRun(t, "remote", "configure", "--url", "https://other.example.com")
	assert.JSONEq(t, `{"url":"https://other.example.com"}`, mustRun(t, "remote", "show", "--json"),
		"a new server does not inherit the certificate or credential provider of the old one")

	mustRun(t, "remote", "remove")
	mustRun(t, "remote", "remove")
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 1, run([]string{"remote", "show", "--json"}, &stdout, &stderr))
	assert.Empty(t, stdout.String())
	assert.Equal(t, 2, run([]string{"series", "list"}, &stdout, &stderr))
}

func TestRemoteConfigureRejectsUnsafeSettings(t *testing.T) {
	dir := isolateConfig(t)
	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(notPEM, []byte("not a certificate"), 0o600))
	const good = "https://bench.example.com"
	for name, tc := range map[string]struct {
		args []string
		code int
	}{
		"no URL":             {nil, 2},
		"cleartext":          {[]string{"--url", "http://bench.example.com"}, 2},
		"cleartext loopback": {[]string{"--url", "http://127.0.0.1:8080"}, 2},
		"no host":            {[]string{"--url", "https:///bench"}, 2},
		"credentials":        {[]string{"--url", "https://user:" + leakedSecret + "@bench.example.com"}, 2},
		"query":              {[]string{"--url", good + "?a=" + leakedSecret}, 2},
		"unclean path":       {[]string{"--url", good + "/a/../b"}, 2},
		"argument only":      {[]string{"--url", good, "--credential-provider-arg", "a"}, 2},
		"missing CA":         {[]string{"--url", good, "--ca-cert", notPEM + ".missing"}, 1},
		"CA is not PEM":      {[]string{"--url", good, "--ca-cert", notPEM}, 1},
		"missing provider":   {[]string{"--url", good, "--credential-provider", notPEM + ".missing"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			assert.Equal(t, tc.code, run(append([]string{"remote", "configure"}, tc.args...), io.Discard, &stderr), stderr.String())
			assert.NotContains(t, stderr.String(), leakedSecret)
			assert.NoFileExists(t, filepath.Join(dir, "remote.json"))
		})
	}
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
			assert.JSONEq(t, `{"version":1,"operation":"authorize","endpoint":"`+f.url+`"}`, exchanges[0])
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
			exchanges := f.exchanges(t)
			require.Len(t, exchanges, 2)
			assert.Contains(t, exchanges[1], `"operation":"renew"`)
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

func TestProviderTokenStaysWithTheSavedServer(t *testing.T) {
	f := saveRemoteServer(t, "ok", accept)
	require.NoError(t, saveRemoteToken(t, f.url, "saved-login"))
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
	mustRun(t, "remote", "configure", "--url", f.url, "--ca-cert", writeCertificate(t, der))

	var stderr bytes.Buffer
	assert.Equal(t, 1, run([]string{"series", "list"}, io.Discard, &stderr))
	assert.Contains(t, stderr.String(), "certificate")
	assert.Empty(t, f.requests())
}

func TestCredentialProviderFailuresStopTheRequest(t *testing.T) {
	for _, mode := range []string{
		"fails", "expired", "no expiry", "no token", "header injection", "other version", "not JSON", "too long",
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
		})
	}
}

func TestProviderRenewsATokenNearExpiry(t *testing.T) {
	helper, err := os.Executable()
	require.NoError(t, err)
	f := &remoteFixture{log: filepath.Join(t.TempDir(), "exchanges")}
	transport := &providerTransport{
		provider: credentialProvider{Command: helper, Args: []string{credentialHelperArg, f.log, "ok"}},
	}
	for range 2 {
		token, err := transport.currentToken(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "token-1", token, "a token is reused while it is valid")
	}
	transport.renewAt = time.Now()
	token, err := transport.currentToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "token-2", token)
	assert.Contains(t, f.exchanges(t)[1], `"operation":"renew"`)
}

func TestLoginExchangeTrustsTheSavedCertificateAndSendsNoToken(t *testing.T) {
	f := saveRemoteServer(t, "ok", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"token":"cb_new","prefix":"cb_n"}`)
	})
	token, _, err := exchangeCode(t.Context(), f.url, "code")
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
	for _, saved := range []string{`{`, `{"url":"` + server.URL + `"}`} {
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
