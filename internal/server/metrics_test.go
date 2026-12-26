package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/storage"
)

func TestMetricsEndpointReportsRequests(t *testing.T) {
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
	handler := newHandler(nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, testAssets(), nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/ping", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/plain; version=0.0.4; charset=utf-8", rec.Header().Get("Content-Type"))
	body := rec.Body.String()
	assert.Contains(t, body, "benchdb_up 1\n")
	assert.Contains(t, body, `benchdb_http_requests_total{method="GET",route="/api/ping",status="200"} 1`)
	assert.Contains(t, body, `benchdb_http_request_duration_seconds_count{method="GET",route="/api/ping",status="200"} 1`)
	assert.Contains(t, body, `benchdb_http_request_duration_seconds_sum{method="GET",route="/api/ping",status="200"} `)
}

func TestMetricsEndpointReportsUnknownCommitCountForLocalProvider(t *testing.T) {
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
	handler := newHandler(nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, testAssets(), nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "# HELP benchdb_github_unknown_commits_total")
	assert.Contains(t, body, "# TYPE benchdb_github_unknown_commits_total counter")
	assert.Contains(t, body, "benchdb_github_unknown_commits_total 0\n")
}

func TestMetricsEndpointReportsUnknownCommitCountFromProvider(t *testing.T) {
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
	handler := newHandler(nil, auth.New("", true, nil, nil), fakeUnknownCommitProvider{count: 42}, authHandler, testAssets(), nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "benchdb_github_unknown_commits_total 42\n")
}

func TestMetricsDistinguishesFailedAndInterruptedMaintenance(t *testing.T) {
	for _, tc := range []struct {
		state, failed, interrupted string
	}{
		{"failed", "benchdb_storage_maintenance_failed 1\n", "benchdb_storage_maintenance_interrupted 0\n"},
		{"interrupted", "benchdb_storage_maintenance_failed 0\n", "benchdb_storage_maintenance_interrupted 1\n"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			recorder := newMetricsRecorder(nil)
			recorder.storage = maintenanceMetricStatus{state: tc.state}
			response := httptest.NewRecorder()
			recorder.serveMetrics(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))

			require.Equal(t, http.StatusOK, response.Code)
			assert.Contains(t, response.Body.String(), tc.failed)
			assert.Contains(t, response.Body.String(), tc.interrupted)
		})
	}
}

type maintenanceMetricStatus struct{ state string }

func (s maintenanceMetricStatus) StorageStatus(context.Context) (storage.StorageStatus, error) {
	return storage.StorageStatus{Maintenance: storage.MaintenanceStatus{Enabled: true, State: s.state}}, nil
}

func TestMetricsRouteLabelsAvoidRawIDs(t *testing.T) {
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
	handler := newHandler(nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, testAssets(), nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/unknown/abc123", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `route="/api/*"`)
	assert.NotContains(t, body, "abc123")
}

func TestMetricsRouteLabelsAlertRulePaths(t *testing.T) {
	assert.Equal(t, "/api/alert-rules", routeLabel("/api/alert-rules"))
	assert.Equal(t, "/api/alert-rules/{id}", routeLabel("/api/alert-rules/rule-1"))
	assert.Equal(t, "/api/alert-rules/{id}/events", routeLabel("/api/alert-rules/rule-1/events"))
	assert.Equal(t, "/api/alert-rules/{id}/events", routeLabel("/api/alert-rules/rule-2/events"))
}

func TestMetricsMethodLabelsAvoidRawInput(t *testing.T) {
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
	handler := newHandler(nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, testAssets(), nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "BREW", "/api/ping", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `benchdb_http_requests_total{method="OTHER",route="/api/ping",status="404"} 1`)
	assert.NotContains(t, body, `method="BREW"`)
}

func TestMetricsNotInOpenAPI(t *testing.T) {
	spec, err := OpenAPISpec()
	require.NoError(t, err)
	assert.NotContains(t, string(spec), "/metrics")
}

func TestMetricsRejectsPercentEncodedPaths(t *testing.T) {
	authHandler := api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)

	t.Run("root base path", func(t *testing.T) {
		handler := newHandler(nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, testAssets(), nil)
		for _, target := range []string{"/%6detrics", "/%6Detrics", "/metric%73"} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
			assert.Equal(t, http.StatusNotFound, rec.Code, "target %s", target)
			assert.NotContains(t, rec.Body.String(), "benchdb_up")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("prefixed base path", func(t *testing.T) {
		handler := newHandler(nil, auth.New("", true, nil, nil), commit.LocalProvider{}, authHandler, testAssets(), nil, "https://example.com/tools/bench")
		for _, target := range []string{"/tools/bench/%6detrics", "/tools/%62ench/metrics"} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
			assert.Equal(t, http.StatusNotFound, rec.Code, "target %s", target)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tools/bench/metrics", nil))
		assert.Equal(t, http.StatusOK, rec.Code)
	})
}

type fakeUnknownCommitProvider struct {
	count int64
}

func (p fakeUnknownCommitProvider) Resolve(context.Context, commit.Request) (*commit.Info, error) {
	return &commit.Info{}, nil
}

func (p fakeUnknownCommitProvider) UnknownCommitCount() int64 {
	return p.count
}
