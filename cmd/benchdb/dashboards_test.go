package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const dashboardFile = `name: db
title: Database
repository: https://github.com/org/repo
machines:
  - bench-01
sections:
  - title: Queries
    benchmarks:
      - db-q*
    total: db-total
`

func runDashboards(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	cmd := dashboardsCommand(&stdout)
	cmd.SetArgs(args)
	cmd.SetErr(io.Discard)
	err := cmd.ExecuteContext(t.Context())
	return stdout.String(), err
}

func writeDashboard(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestDashboardsApplyAndGetKeepTheFile(t *testing.T) {
	var stored []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/dashboards/db", r.URL.Path)
		if r.Method == http.MethodPut {
			assert.Equal(t, "Bearer secret", r.Header.Get("Authorization"))
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			stored = append(bytes.TrimSuffix(bytes.TrimSpace(body), []byte("}")), `,"updated_at":"2026-01-01T00:00:00Z"}`...)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(stored)
	}))
	defer server.Close()

	out, err := runDashboards(t, "apply", writeDashboard(t, "db.yaml", dashboardFile), "--server", server.URL, "--token", "secret")
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"db","url":"`+server.URL+`/dashboards/db","updated_at":"2026-01-01T00:00:00Z"}`, out)
	out, err = runDashboards(t, "get", "db", "--server", server.URL)
	require.NoError(t, err)
	assert.Equal(t, dashboardFile, out, "the same text, so that a file stays readable")
}

func TestDashboardsApplyNothingWhenOneFileIsWrong(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "a request was sent")
	}))
	defer server.Close()
	good := writeDashboard(t, "good.yaml", dashboardFile)
	for name, tt := range map[string]struct{ content, want string }{
		"misspelled field":   {strings.Replace(dashboardFile, "machines:", "machine:", 1), "line 4: field machine not found"},
		"misspelled section": {strings.Replace(dashboardFile, "total:", "sum:", 1), "line 10: field sum not found in a section"},
		"invalid value":      {strings.Replace(dashboardFile, "https://github.com/org/repo", "org/repo", 1), "repository must be a URL"},
		"two dashboards":     {dashboardFile + "---\n" + dashboardFile, "a file defines one dashboard"},
		"empty":              {"", "the file is empty"},
		"name used twice":    {dashboardFile, `defines the dashboard "db" too`},
	} {
		bad := writeDashboard(t, "bad.yaml", tt.content)
		_, err := runDashboards(t, "apply", good, bad, "--server", server.URL)
		require.ErrorContains(t, err, tt.want, name)
		require.ErrorContains(t, err, "bad.yaml", name)
		_, err = runDashboards(t, "validate", good, bad)
		require.ErrorContains(t, err, tt.want, name)
	}
	out, err := runDashboards(t, "validate", good)
	require.NoError(t, err)
	assert.Contains(t, out, `"name":"db"`)
}
