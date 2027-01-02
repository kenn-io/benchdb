package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/csv"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/commit/githubtest"
	"go.kenn.io/benchdb/internal/commitrepair"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/server"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

const testToken = "secret"

// noAuthHandler builds an auth handler with no live OIDC client or DB, for the
// server wiring used by the client-binary tests (which exercise writes, not login).
func noAuthHandler() *api.AuthHandler {
	return api.NewAuthHandler(nil, nil, auth.NewSessionSigner(""), auth.NewSigner(""), false, "", api.NewCodeStore(), false)
}

func executeParseCommand(cmd *cobra.Command, args []string) error {
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		if isCobraUsageError(err) {
			return commandUsageError(cmd, "%s", err)
		}
		return err
	}
	return nil
}

func parseCIReportArgs(args []string) (ciReportConfig, error) {
	var cfg ciReportConfig
	cmd := newCIReportCommand(io.Discard, func(_ context.Context, parsed ciReportConfig, _ io.Writer) error {
		cfg = parsed
		return nil
	})
	if err := executeParseCommand(cmd, args); err != nil {
		return ciReportConfig{}, err
	}
	return cfg, nil
}

func parseSeriesListArgs(args []string) (seriesListConfig, error) {
	var cfg seriesListConfig
	cmd := newSeriesListCommand(io.Discard, func(_ context.Context, parsed seriesListConfig, _ io.Writer) error {
		cfg = parsed
		return nil
	})
	if err := executeParseCommand(cmd, args); err != nil {
		return seriesListConfig{}, err
	}
	return cfg, nil
}

func decodeFixtureRequests(path string) ([]submitRequestBody, error) {
	var out []submitRequestBody
	err := streamDecodeFixtureRequests(path, func(body submitRequestBody) error {
		out = append(out, body)
		return nil
	})
	return out, err
}

func TestNewCLITransportKeepsSubmitConnectionsWarm(t *testing.T) {
	transport := newCLITransport()
	assert.GreaterOrEqual(t, transport.MaxIdleConnsPerHost, defaultSubmitJobs)
	assert.GreaterOrEqual(t, transport.MaxIdleConns, transport.MaxIdleConnsPerHost)
	assert.NotSame(t, http.DefaultTransport, transport)
}

func TestUsageErrorsExitTwo(t *testing.T) {
	emptyDir := t.TempDir()
	tests := []struct {
		name string
		args []string
	}{
		{name: "empty args", args: nil},
		{name: "incomplete results", args: []string{"results"}},
		{name: "incomplete results submit", args: []string{"results", "submit"}},
		{name: "missing server on submit", args: []string{"results", "submit", "fixture.json"}},
		{name: "zero jobs on submit", args: []string{"results", "submit", "fixture.json", "--server", "http://h", "--jobs", "0"}},
		{name: "malformed glob on submit", args: []string{"results", "submit", "[", "--server", "http://h"}},
		{name: "glob matching no files on submit", args: []string{"results", "submit", filepath.Join(emptyDir, "*.json"), "--server", "http://h"}},
		{name: "missing id on results get", args: []string{"results", "get", "--server", "http://h"}},
		{name: "extra id on results get", args: []string{"results", "get", "id1", "id2", "--server", "http://h"}},
		{name: "missing server on results get", args: []string{"results", "get", "id1"}},
		{name: "missing server flag value on results get", args: []string{"results", "get", "id1", "--server"}},
		{name: "missing token flag value on submit", args: []string{"results", "submit", "fixture.json", "--server", "http://h", "--token"}},
		{name: "bad compare threshold", args: []string{"compare", "baseline", "contender", "--server", "http://h", "--threshold", "nope"}},
		{name: "missing series page size flag value", args: []string{"series", "list", "--server", "http://h", "--page-size"}},
		{name: "bad series page size", args: []string{"series", "list", "--server", "http://h", "--page-size", "nope"}},
		{name: "missing history output flag value", args: []string{"history", "export", "id1", "--server", "http://h", "--output"}},
		{name: "incomplete ci", args: []string{"ci"}},
		{name: "missing ci report selector", args: []string{"ci", "report", "--server", "http://h"}},
		{name: "missing ci report commit", args: []string{"ci", "report", "--server", "http://h", "--repository", "https://github.com/org/repo"}},
		{name: "missing auth token subcommand", args: []string{"auth", "token"}},
		{name: "missing server on auth token list", args: []string{"auth", "token", "list"}},
		{name: "unknown auth token subcommand", args: []string{"auth", "token", "rotate", "--server", "http://h"}},
		{name: "missing id on auth token revoke", args: []string{"auth", "token", "revoke", "--server", "http://h"}},
		{name: "missing admin token email", args: []string{"admin", "tokens", "create", "--token-name", "buildkite"}},
		{name: "invalid admin token email", args: []string{"admin", "tokens", "create", "--email", "Buildkite <ci@example.com>", "--token-name", "buildkite"}},
		{name: "missing admin token name", args: []string{"admin", "tokens", "create", "--email", "ci@example.com"}},
		{name: "unknown command", args: []string{"unknown"}},
		{name: "unknown help topic", args: []string{"help", "does-not-exist"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, 2, code)
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), "Usage:")
		})
	}
}

func TestUsageErrorsUseCommandSpecificCobraUsage(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		want       []string
		wantAbsent []string
	}{
		{
			name: "result get shows result-get usage only",
			args: []string{"results", "get", "--server", "http://h"},
			want: []string{
				"missing benchmark result id",
				"Usage:",
				"benchdb results get <id>",
				"--server",
			},
			wantAbsent: []string{
				"benchdb ci report",
				"benchdb admin repair-commits",
			},
		},
		{
			name: "admin alert delivery shows delivery flags only",
			args: []string{"admin", "alerts", "deliver", "--format", "xml"},
			want: []string{
				"--format must be text or json",
				"Usage:",
				"benchdb admin alerts deliver",
				"--retry-after",
				"--timeout",
			},
			wantAbsent: []string{
				"benchdb results submit",
				"benchdb history export",
			},
		},
		{
			name: "unknown series flag shows series-list usage",
			args: []string{"series", "list", "--server", "http://h", "--nope"},
			want: []string{
				"unknown flag: --nope",
				"Usage:",
				"benchdb series list",
				"--page-size",
			},
			wantAbsent: []string{
				"benchdb ci report",
				"benchdb auth login",
			},
		},
		{
			name: "unknown nested command shows parent usage",
			args: []string{"series", "unknown"},
			want: []string{
				"unknown command \"unknown\"",
				"Usage:",
				"benchdb series",
				"Available Commands:",
				"list",
			},
			wantAbsent: []string{
				"benchdb admin repair-commits",
				"benchdb auth login",
			},
		},
		{
			name: "prod clone missing required flags shows Cobra usage",
			args: []string{"admin", "prod-clone", "profile"},
			want: []string{
				"--server is required",
				"Usage:",
				"benchdb admin prod-clone profile",
				"--samples",
			},
		},
		{
			name: "prod clone empty required flag shows Cobra usage",
			args: []string{"admin", "prod-clone", "profile", "--server", "", "--samples", "samples.json"},
			want: []string{
				"--server is required",
				"Usage:",
				"benchdb admin prod-clone profile",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, 2, code)
			assert.Empty(t, stdout.String())
			got := stderr.String()
			for _, want := range tt.want {
				assert.Contains(t, got, want)
			}
			for _, absent := range tt.wantAbsent {
				assert.NotContains(t, got, absent)
			}
			assert.Equal(t, 1, strings.Count(got, "Usage:"), "usage errors should include exactly one Cobra usage block")
		})
	}
}

func TestMigrateRequiresDatabaseURL(t *testing.T) {
	t.Setenv("BENCHDB_DB_URL", "")
	t.Setenv("DATABASE_URL", "")
	var stdout, stderr bytes.Buffer

	code := run([]string{"migrate"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "BENCHDB_DB_URL (or DATABASE_URL) is required")
}

func TestCobraHelpExitsZero(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		contains []string
	}{
		{name: "root", args: []string{"--help"}, contains: []string{"results", "compare", "serve"}},
		{name: "root help command", args: []string{"help"}, contains: []string{"results", "compare", "serve"}},
		{name: "results group", args: []string{"results", "--help"}, contains: []string{"submit", "get"}},
		{name: "results help command", args: []string{"help", "results"}, contains: []string{"submit", "get"}},
		{name: "compare leaf", args: []string{"compare", "--help"}, contains: []string{"Compare two benchmark results", "--server", "--threshold", "--threshold-z"}},
		{name: "compare help command", args: []string{"help", "compare"}, contains: []string{"Compare two benchmark results", "--server", "--threshold", "--threshold-z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, 0, code)
			assert.Empty(t, stderr.String())
			for _, want := range tt.contains {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}

func TestProdCloneMigrationHelpersAreHiddenFromGeneralHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "--help"}, &stdout, &stderr)

	assert.Equal(t, 0, code)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "prod-clone")

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"admin", "prod-clone", "--help"}, &stdout, &stderr)
	assert.Equal(t, 0, code)
	assert.Empty(t, stderr.String())
}

func TestOpenAPICommandEmitsCanonicalSpec(t *testing.T) {
	want, err := server.OpenAPISpec()
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer

	code := run([]string{"openapi"}, &stdout, &stderr)

	require.Equal(t, 0, code)
	assert.Empty(t, stderr.String())
	assert.Equal(t, string(want), stdout.String())
	assert.Contains(t, stdout.String(), "openapi: 3.1")
}

func TestOpenAPICommandEmitsDowngradedSpec(t *testing.T) {
	want, err := server.OpenAPISpec30()
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer

	code := run([]string{"openapi", "--downgrade"}, &stdout, &stderr)

	require.Equal(t, 0, code)
	assert.Empty(t, stderr.String())
	assert.Equal(t, string(want), stdout.String())
	assert.Contains(t, stdout.String(), "openapi: 3.0.3")
}

func TestLeafHelpDoesNotConsumeFlagValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/series", r.URL.Path)
		assert.Equal(t, "-h", r.URL.Query().Get("q"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"series":[],"next_page_cursor":null}`)
	}))
	t.Cleanup(srv.Close)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"series", "list",
		"--q", "-h",
		"--server", srv.URL,
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "List benchmark series")
	var page struct {
		Series []json.RawMessage `json:"series"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &page))
	assert.NotNil(t, page.Series)
}

func TestServeUsageErrorsExitTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"serve", "extra"}, &stdout, &stderr)
	assert.Equal(t, 2, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "Usage:")
}

func TestServeStartupErrorExitOneAndNoStdout(t *testing.T) {
	old := serveRunner
	serveRunner = func(context.Context) error { return errors.New("missing db") }
	t.Cleanup(func() { serveRunner = old })

	var stdout, stderr bytes.Buffer
	code := run([]string{"serve"}, &stdout, &stderr)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "benchdb: missing db")
}

func TestAdminRepairUsageAndConfigErrors(t *testing.T) {
	mismatchCursor, err := commitrepair.EncodeCursor(commitrepair.Cursor{
		Repository: "https://github.com/org/repo",
		Sha:        "abc123",
	})
	require.NoError(t, err)

	tests := []struct {
		name           string
		args           []string
		dbURL          string
		token          string
		wantCode       int
		wantStderr     string
		wantNoStdout   bool
		wantUsageFlags []string
	}{
		{
			name:         "missing admin subcommand",
			args:         []string{"admin"},
			dbURL:        "postgres://db",
			token:        "abcde",
			wantCode:     2,
			wantStderr:   "Usage:",
			wantNoStdout: true,
		},
		{
			name:         "zero limit",
			args:         []string{"admin", "repair-commits", "--limit", "0"},
			dbURL:        "postgres://db",
			token:        "abcde",
			wantCode:     2,
			wantStderr:   "limit",
			wantNoStdout: true,
		},
		{
			name:         "malformed cursor",
			args:         []string{"admin", "repair-commits", "--cursor", "not-base64"},
			dbURL:        "postgres://db",
			token:        "abcde",
			wantCode:     2,
			wantStderr:   "cursor",
			wantNoStdout: true,
		},
		{
			name:           "bad format",
			args:           []string{"admin", "repair-commits", "--format", "xml"},
			dbURL:          "postgres://db",
			token:          "abcde",
			wantCode:       2,
			wantStderr:     "--format must be text or json",
			wantNoStdout:   true,
			wantUsageFlags: []string{"--format string", "--backfill-timeout duration", "--github-timeout duration"},
		},
		{
			name:           "zero backfill timeout",
			args:           []string{"admin", "repair-commits", "--backfill-timeout", "0"},
			dbURL:          "postgres://db",
			token:          "abcde",
			wantCode:       2,
			wantStderr:     "--backfill-timeout must be greater than 0",
			wantNoStdout:   true,
			wantUsageFlags: []string{"--backfill-timeout duration", "--github-timeout duration"},
		},
		{
			name:           "negative backfill timeout",
			args:           []string{"admin", "repair-commits", "--backfill-timeout", "-1s"},
			dbURL:          "postgres://db",
			token:          "abcde",
			wantCode:       2,
			wantStderr:     "--backfill-timeout must be greater than 0",
			wantNoStdout:   true,
			wantUsageFlags: []string{"--backfill-timeout duration", "--github-timeout duration"},
		},
		{
			name:           "zero github timeout",
			args:           []string{"admin", "repair-commits", "--github-timeout", "0"},
			dbURL:          "postgres://db",
			token:          "abcde",
			wantCode:       2,
			wantStderr:     "--github-timeout must be greater than 0",
			wantNoStdout:   true,
			wantUsageFlags: []string{"--backfill-timeout duration", "--github-timeout duration"},
		},
		{
			name:           "negative github timeout",
			args:           []string{"admin", "repair-commits", "--github-timeout", "-1s"},
			dbURL:          "postgres://db",
			token:          "abcde",
			wantCode:       2,
			wantStderr:     "--github-timeout must be greater than 0",
			wantNoStdout:   true,
			wantUsageFlags: []string{"--backfill-timeout duration", "--github-timeout duration"},
		},
		{
			name: "repository cursor mismatch",
			args: []string{
				"admin", "repair-commits",
				"--repository", "https://github.com/org/other",
				"--cursor", mismatchCursor,
			},
			dbURL:        "postgres://db",
			token:        "abcde",
			wantCode:     2,
			wantStderr:   "does not match",
			wantNoStdout: true,
		},
		{
			name:         "missing db url",
			args:         []string{"admin", "repair-commits"},
			token:        "abcde",
			wantCode:     1,
			wantStderr:   "BENCHDB_DB_URL",
			wantNoStdout: true,
		},
		{
			name:         "missing github token",
			args:         []string{"admin", "repair-commits"},
			dbURL:        "postgres://db",
			wantCode:     1,
			wantStderr:   "GitHub commit authentication is required",
			wantNoStdout: true,
		},
		{
			name:         "invalid github token",
			args:         []string{"admin", "repair-commits"},
			dbURL:        "postgres://db",
			token:        "bad",
			wantCode:     1,
			wantStderr:   "GITHUB_API_TOKEN",
			wantNoStdout: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BENCHDB_DB_URL", tt.dbURL)
			t.Setenv("GITHUB_API_TOKEN", tt.token)
			t.Setenv("BENCHDB_COMMIT_GITHUB_APP_ID", "")
			t.Setenv("BENCHDB_COMMIT_GITHUB_APP_INSTALLATION_ID", "")
			t.Setenv("BENCHDB_COMMIT_GITHUB_APP_PRIVATE_KEY_FILE", "")

			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, tt.wantCode, code)
			if tt.wantNoStdout {
				assert.Empty(t, stdout.String())
			}
			assert.Contains(t, stderr.String(), tt.wantStderr)
			for _, flag := range tt.wantUsageFlags {
				assert.Contains(t, stderr.String(), flag)
			}
			assert.NotContains(t, stdout.String(), tt.wantStderr, "diagnostics must stay off stdout")
			if tt.dbURL != "" {
				assert.NotContains(t, stderr.String(), tt.dbURL, "diagnostics must not leak database URLs")
			}
			if tt.token != "" {
				assert.NotContains(t, stderr.String(), tt.token, "diagnostics must not leak tokens")
			}
		})
	}
}

func TestAdminRepairRunnerConfig(t *testing.T) {
	cursor, err := commitrepair.EncodeCursor(commitrepair.Cursor{
		Repository: "https://github.com/org/repo",
		Sha:        "abc123",
	})
	require.NoError(t, err)

	var got adminRepairConfig
	runAdminRepair = func(_ context.Context, cfg adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		got = cfg
		return commitrepair.Summary{Scanned: 1}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://user:pass@db/benchdb")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "repair-commits",
		"--dry-run",
		"--repository", "git@github.com:org/repo",
		"--cursor", cursor,
		"--backfill-timeout", "1ms",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	require.NotNil(t, got.Repository)
	assert.Equal(t, "https://github.com/org/repo", *got.Repository)
	require.NotNil(t, got.Cursor)
	assert.Equal(t, commitrepair.Cursor{Repository: "https://github.com/org/repo", Sha: "abc123"}, *got.Cursor)
	assert.True(t, got.DryRun)
	assert.Equal(t, 100, got.Limit)
	assert.Equal(t, time.Millisecond, got.BackfillTimeout)
	assert.Equal(t, 20*time.Second, got.GitHubTimeout)
	assert.Equal(t, "text", got.Format)
	assert.NotNil(t, got.GitHubClient)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "user:pass")
	assert.NotContains(t, stdout.String(), "abcde")
}

func TestAdminRepairAcceptsCommitAppAuthentication(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyFile := filepath.Join(t.TempDir(), "app.pem")
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}), 0o600))

	var got adminRepairConfig
	runAdminRepair = func(_ context.Context, cfg adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		got = cfg
		return commitrepair.Summary{Scanned: 1}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db/benchdb")
	t.Setenv("GITHUB_API_TOKEN", "")
	t.Setenv("BENCHDB_COMMIT_GITHUB_APP_ID", "12345")
	t.Setenv("BENCHDB_COMMIT_GITHUB_APP_INSTALLATION_ID", "42")
	t.Setenv("BENCHDB_COMMIT_GITHUB_APP_PRIVATE_KEY_FILE", keyFile)

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--dry-run"}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.NotNil(t, got.GitHubClient)
	assert.Empty(t, stderr.String())
}

func TestAdminAlertsEvaluateUsageAndConfigErrors(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		dbURL        string
		wantCode     int
		wantStderr   string
		wantNoStdout bool
	}{
		{
			name:         "missing alerts subcommand",
			args:         []string{"admin", "alerts"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "Usage:",
			wantNoStdout: true,
		},
		{
			name:         "bad alerts subcommand",
			args:         []string{"admin", "alerts", "send"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "Usage:",
			wantNoStdout: true,
		},
		{
			name:         "bad format",
			args:         []string{"admin", "alerts", "evaluate", "--format", "xml"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--format must be text or json",
			wantNoStdout: true,
		},
		{
			name:         "unexpected positional",
			args:         []string{"admin", "alerts", "evaluate", "extra"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "unexpected argument",
			wantNoStdout: true,
		},
		{
			name:         "missing db url",
			args:         []string{"admin", "alerts", "evaluate"},
			wantCode:     1,
			wantStderr:   "BENCHDB_DB_URL",
			wantNoStdout: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BENCHDB_DB_URL", tt.dbURL)

			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, tt.wantCode, code)
			if tt.wantNoStdout {
				assert.Empty(t, stdout.String())
			}
			assert.Contains(t, stderr.String(), tt.wantStderr)
			if tt.dbURL != "" {
				assert.NotContains(t, stderr.String(), tt.dbURL, "diagnostics must not leak database URLs")
			}
		})
	}
}

func TestAdminAlertsEvaluateRunnerConfigAndJSONOutput(t *testing.T) {
	dataDir := t.TempDir()
	extensionDir := t.TempDir()
	t.Setenv("BENCHDB_DATA_DIR", dataDir)
	t.Setenv("BENCHDB_DUCKDB_EXTENSION_DIR", extensionDir)
	t.Setenv("BENCHDB_DUCKDB_THREADS", "12")
	t.Setenv("BENCHDB_DUCKDB_MEMORY_MB", "2048")
	t.Setenv("BENCHDB_DUCKDB_READERS", "3")
	var got adminAlertsEvaluateConfig
	runAdminAlertsEvaluate = func(
		_ context.Context,
		cfg adminAlertsEvaluateConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertEvaluationSummary, error) {
		got = cfg
		return service.AlertEvaluationSummary{
			Rules: 2, Evaluated: 2, Opened: 1, Unchanged: 1,
			Events: []storage.AlertEvent{{
				ID: "event-1", RuleID: "rule-1", Kind: storage.AlertEventKindOpened,
				Status: string(service.CIReportStatusFailure), StatusReason: "regressions detected",
				Repository: "https://github.com/org/repo",
				ReportURL:  "https://benchdb.example/ci/report?run_ids=run-1",
				Summary:    []byte(`{"regressions":1}`),
				CreatedAt:  time.Date(2026, 6, 18, 13, 0, 0, 0, time.UTC),
			}},
		}, nil
	}
	t.Cleanup(func() { runAdminAlertsEvaluate = runAdminAlertsEvaluateReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://user:pass@db/benchdb")
	t.Setenv("BENCHDB_INTENDED_BASE_URL", "https://benchdb.example")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "alerts", "evaluate", "--format", "json"}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, "postgres://user:pass@db/benchdb", got.DatabaseURL)
	assert.Equal(t, "https://benchdb.example", got.PublicBaseURL)
	assert.Equal(t, dataDir, got.Archive.Dir)
	assert.Equal(t, extensionDir, got.Archive.ExtensionDir)
	assert.Equal(t, 12, got.Archive.Threads)
	assert.Equal(t, 2048, got.Archive.MemoryLimitMB)
	assert.Equal(t, 3, got.Archive.Readers)
	assert.Equal(t, "json", got.Format)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "user:pass")
	var summary struct {
		Rules  int `json:"rules"`
		Opened int `json:"opened"`
		Events []struct {
			Summary struct {
				Regressions int `json:"regressions"`
			} `json:"summary"`
		} `json:"events"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 2, summary.Rules)
	assert.Equal(t, 1, summary.Opened)
	require.Len(t, summary.Events, 1)
	assert.Equal(t, 1, summary.Events[0].Summary.Regressions)
}

func TestAdminAlertsEvaluateReportsWhyWorkWasSkipped(t *testing.T) {
	t.Setenv("BENCHDB_DATA_DIR", t.TempDir())
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	runAdminAlertsEvaluate = func(context.Context, adminAlertsEvaluateConfig, io.Writer, io.Writer) (service.AlertEvaluationSummary, error) {
		return service.AlertEvaluationSummary{Rules: 3, Evaluated: 4, Unconfirmed: 3, Late: 1, Pending: 2, Busy: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsEvaluate = runAdminAlertsEvaluateReal })

	var jsonOut, stderr bytes.Buffer
	require.Equal(t, 0, run([]string{"admin", "alerts", "evaluate", "--format", "json"}, &jsonOut, &stderr), stderr.String())
	var summary map[string]any
	require.NoError(t, json.Unmarshal(jsonOut.Bytes(), &summary))
	assert.InDelta(t, 1.0, summary["late"], 0)
	assert.InDelta(t, 2.0, summary["pending"], 0)
	assert.InDelta(t, 1.0, summary["busy"], 0)
	assert.InDelta(t, 3.0, summary["unconfirmed"], 0)

	var textOut bytes.Buffer
	require.Equal(t, 0, run([]string{"admin", "alerts", "evaluate"}, &textOut, &stderr), stderr.String())
	assert.Contains(t, textOut.String(), "late=1 pending=2")
	assert.Contains(t, textOut.String(), "busy=1")
	assert.Contains(t, textOut.String(), "unconfirmed=3")
}

func TestAdminAlertsEvaluatePrintsSummaryWhenRunnerReturnsError(t *testing.T) {
	t.Setenv("BENCHDB_DATA_DIR", t.TempDir())
	runAdminAlertsEvaluate = func(
		context.Context,
		adminAlertsEvaluateConfig,
		io.Writer,
		io.Writer,
	) (service.AlertEvaluationSummary, error) {
		return service.AlertEvaluationSummary{
			Rules:  1,
			Failed: 1,
			Failures: []service.AlertRuleFailure{{
				RuleID: "rule-1",
				Error:  "select latest run: permission denied",
			}},
		}, errors.New("one or more alert rules failed to evaluate")
	}
	t.Cleanup(func() { runAdminAlertsEvaluate = runAdminAlertsEvaluateReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "alerts", "evaluate", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	assert.Contains(t, stdout.String(), `"failed": 1`)
	assert.Contains(t, stdout.String(), "rule-1")
	assert.Contains(t, stderr.String(), "one or more alert rules failed to evaluate")
}

func TestAdminAlertsEvaluateRequiresArchiveDirectory(t *testing.T) {
	t.Setenv("BENCHDB_DB_URL", "postgres://localhost/unused")
	t.Setenv("BENCHDB_DATA_DIR", "")
	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "alerts", "evaluate"}, &stdout, &stderr)
	assert.Equal(t, 2, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "BENCHDB_DATA_DIR")
}

func TestAdminAlertsDeliverUsageAndConfigErrors(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		dbURL        string
		webhookURL   string
		slackURL     string
		githubRepo   string
		githubToken  string
		emailSMTP    string
		emailFrom    string
		emailTo      string
		emailUser    string
		emailPass    string
		wantCode     int
		wantStderr   string
		wantNoStdout bool
	}{
		{
			name:         "missing db url",
			args:         []string{"admin", "alerts", "deliver", "--webhook-url", "https://hooks.example/benchdb"},
			wantCode:     1,
			wantStderr:   "BENCHDB_DB_URL",
			wantNoStdout: true,
		},
		{
			name:         "missing webhook url",
			args:         []string{"admin", "alerts", "deliver"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--webhook-url, BENCHDB_ALERT_WEBHOOK_URL, or BENCHDB_ALERT_WEBHOOK_URL_FILE is required",
			wantNoStdout: true,
		},
		{
			name:         "bad webhook url",
			args:         []string{"admin", "alerts", "deliver", "--webhook-url", "ftp://hooks.example/benchdb"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--webhook-url, BENCHDB_ALERT_WEBHOOK_URL, or BENCHDB_ALERT_WEBHOOK_URL_FILE must be an http or https URL",
			wantNoStdout: true,
		},
		{
			name:         "bad channel",
			args:         []string{"admin", "alerts", "deliver", "--channel", "pager"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--channel must be webhook, slack, github-check, github-comment, or email",
			wantNoStdout: true,
		},
		{
			name:         "missing email smtp address",
			args:         []string{"admin", "alerts", "deliver", "--channel", "email"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--email-smtp-addr or BENCHDB_ALERT_EMAIL_SMTP_ADDR is required",
			wantNoStdout: true,
		},
		{
			name:         "missing email from",
			args:         []string{"admin", "alerts", "deliver", "--channel", "email"},
			dbURL:        "postgres://db",
			emailSMTP:    "smtp.example:587",
			wantCode:     2,
			wantStderr:   "--email-from or BENCHDB_ALERT_EMAIL_FROM is required",
			wantNoStdout: true,
		},
		{
			name:         "missing email recipients",
			args:         []string{"admin", "alerts", "deliver", "--channel", "email"},
			dbURL:        "postgres://db",
			emailSMTP:    "smtp.example:587",
			emailFrom:    "alerts@example.com",
			wantCode:     2,
			wantStderr:   "--email-to or BENCHDB_ALERT_EMAIL_TO is required",
			wantNoStdout: true,
		},
		{
			name:         "bad email recipients",
			args:         []string{"admin", "alerts", "deliver", "--channel", "email"},
			dbURL:        "postgres://db",
			emailSMTP:    "smtp.example:587",
			emailFrom:    "alerts@example.com",
			emailTo:      "not an address",
			wantCode:     2,
			wantStderr:   "email recipients are invalid",
			wantNoStdout: true,
		},
		{
			name:         "incomplete email credentials",
			args:         []string{"admin", "alerts", "deliver", "--channel", "email"},
			dbURL:        "postgres://db",
			emailSMTP:    "smtp.example:587",
			emailFrom:    "alerts@example.com",
			emailTo:      "ops@example.com",
			emailUser:    "smtp-user",
			wantCode:     2,
			wantStderr:   "BENCHDB_ALERT_EMAIL_USERNAME and a password (BENCHDB_ALERT_EMAIL_PASSWORD or BENCHDB_ALERT_EMAIL_PASSWORD_FILE) must be set together",
			wantNoStdout: true,
		},
		{
			name:         "missing github repository",
			args:         []string{"admin", "alerts", "deliver", "--channel", "github-check"},
			dbURL:        "postgres://db",
			githubToken:  "ghs_secret",
			wantCode:     2,
			wantStderr:   "--github-repository or BENCHDB_ALERT_GITHUB_REPOSITORY is required",
			wantNoStdout: true,
		},
		{
			name:         "missing github token",
			args:         []string{"admin", "alerts", "deliver", "--channel", "github-check", "--github-repository", "https://github.com/org/repo"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--github-token, BENCHDB_ALERT_GITHUB_TOKEN, BENCHDB_ALERT_GITHUB_TOKEN_FILE, GITHUB_TOKEN, or GITHUB_API_TOKEN is required",
			wantNoStdout: true,
		},
		{
			name:         "bad github repository",
			args:         []string{"admin", "alerts", "deliver", "--channel", "github-check", "--github-repository", "https://gitlab.example/org/repo"},
			dbURL:        "postgres://db",
			githubToken:  "ghs_secret",
			wantCode:     2,
			wantStderr:   "--github-repository must be a github.com repository URL",
			wantNoStdout: true,
		},
		{
			name:         "missing slack webhook url",
			args:         []string{"admin", "alerts", "deliver", "--channel", "slack"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--slack-webhook-url, BENCHDB_ALERT_SLACK_WEBHOOK_URL, or BENCHDB_ALERT_SLACK_WEBHOOK_URL_FILE is required",
			wantNoStdout: true,
		},
		{
			name:         "bad slack webhook url",
			args:         []string{"admin", "alerts", "deliver", "--channel", "slack", "--slack-webhook-url", "slack://hooks.example/benchdb"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--slack-webhook-url, BENCHDB_ALERT_SLACK_WEBHOOK_URL, or BENCHDB_ALERT_SLACK_WEBHOOK_URL_FILE must be an http or https URL",
			wantNoStdout: true,
		},
		{
			name:         "bad limit",
			args:         []string{"admin", "alerts", "deliver", "--webhook-url", "https://hooks.example/benchdb", "--limit", "0"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--limit must be greater than 0",
			wantNoStdout: true,
		},
		{
			name:         "bad format",
			args:         []string{"admin", "alerts", "deliver", "--webhook-url", "https://hooks.example/benchdb", "--format", "xml"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--format must be text or json",
			wantNoStdout: true,
		},
		{
			name:         "retry window must exceed webhook timeout",
			args:         []string{"admin", "alerts", "deliver", "--webhook-url", "https://hooks.example/benchdb", "--retry-after", "5s", "--timeout", "5s"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "--retry-after must be greater than --timeout",
			wantNoStdout: true,
		},
		{
			name:         "unexpected positional",
			args:         []string{"admin", "alerts", "deliver", "--webhook-url", "https://hooks.example/benchdb", "extra"},
			dbURL:        "postgres://db",
			wantCode:     2,
			wantStderr:   "unexpected argument",
			wantNoStdout: true,
		},
		{
			name:         "env webhook url accepted",
			args:         []string{"admin", "alerts", "deliver"},
			dbURL:        "postgres://db",
			webhookURL:   "https://hooks.example/from-env",
			wantCode:     0,
			wantNoStdout: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateAlertDeliveryEnv(t)
			runAdminAlertsDeliver = func(
				_ context.Context,
				_ adminAlertsDeliverConfig,
				_ io.Writer,
				_ io.Writer,
			) (service.AlertDeliverySummary, error) {
				return service.AlertDeliverySummary{}, nil
			}
			t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
			t.Setenv("BENCHDB_DB_URL", tt.dbURL)
			t.Setenv("BENCHDB_ALERT_WEBHOOK_URL", tt.webhookURL)
			t.Setenv("BENCHDB_ALERT_SLACK_WEBHOOK_URL", tt.slackURL)
			t.Setenv("BENCHDB_ALERT_GITHUB_REPOSITORY", tt.githubRepo)
			t.Setenv("GITHUB_TOKEN", tt.githubToken)
			t.Setenv("BENCHDB_ALERT_EMAIL_SMTP_ADDR", tt.emailSMTP)
			t.Setenv("BENCHDB_ALERT_EMAIL_FROM", tt.emailFrom)
			t.Setenv("BENCHDB_ALERT_EMAIL_TO", tt.emailTo)
			t.Setenv("BENCHDB_ALERT_EMAIL_USERNAME", tt.emailUser)
			t.Setenv("BENCHDB_ALERT_EMAIL_PASSWORD", tt.emailPass)

			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, tt.wantCode, code)
			if tt.wantNoStdout {
				assert.Empty(t, stdout.String())
			}
			if tt.wantStderr != "" {
				assert.Contains(t, stderr.String(), tt.wantStderr)
			}
			if tt.dbURL != "" {
				assert.NotContains(t, stderr.String(), tt.dbURL, "diagnostics must not leak database URLs")
			}
		})
	}
}

func TestAdminAlertsDeliverSlackChannelConfig(t *testing.T) {
	isolateAlertDeliveryEnv(t)
	var got adminAlertsDeliverConfig
	runAdminAlertsDeliver = func(
		_ context.Context,
		cfg adminAlertsDeliverConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertDeliverySummary, error) {
		got = cfg
		return service.AlertDeliverySummary{Enqueued: 1, Attempted: 1, Delivered: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("BENCHDB_ALERT_SLACK_WEBHOOK_URL", "https://hooks.slack.test/services/T000/B000/XXX")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "alerts", "deliver",
		"--channel", "slack",
		"--format", "json",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, service.AlertDeliveryChannelSlack, got.Channel)
	assert.Equal(t, "https://hooks.slack.test/services/T000/B000/XXX", got.Target)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "hooks.slack.test")
}

func TestAdminAlertsDeliverGitHubCheckChannelConfig(t *testing.T) {
	isolateAlertDeliveryEnv(t)
	var got adminAlertsDeliverConfig
	runAdminAlertsDeliver = func(
		_ context.Context,
		cfg adminAlertsDeliverConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertDeliverySummary, error) {
		got = cfg
		return service.AlertDeliverySummary{Enqueued: 1, Attempted: 1, Delivered: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("BENCHDB_ALERT_GITHUB_REPOSITORY", "git@github.com:org/repo")
	t.Setenv("GITHUB_TOKEN", "ghs_secret")
	t.Setenv("BENCHDB_ALERT_GITHUB_API_URL", "https://api.github.test")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "alerts", "deliver",
		"--channel", "github-check",
		"--format", "json",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, service.AlertDeliveryChannelGitHubCheck, got.Channel)
	assert.Equal(t, "https://github.com/org/repo", got.Target)
	assert.Equal(t, "https://github.com/org/repo", got.GitHubRepository)
	assert.Equal(t, "ghs_secret", got.GitHubToken)
	assert.Equal(t, "https://api.github.test", got.GitHubAPIURL)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "ghs_secret")
}

func TestAdminAlertsDeliverGitHubCommentChannelConfig(t *testing.T) {
	isolateAlertDeliveryEnv(t)
	var got adminAlertsDeliverConfig
	runAdminAlertsDeliver = func(
		_ context.Context,
		cfg adminAlertsDeliverConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertDeliverySummary, error) {
		got = cfg
		return service.AlertDeliverySummary{Enqueued: 1, Attempted: 1, Delivered: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("BENCHDB_ALERT_GITHUB_REPOSITORY", "git@github.com:org/repo")
	t.Setenv("GITHUB_TOKEN", "ghs_secret")
	t.Setenv("BENCHDB_ALERT_GITHUB_API_URL", "https://api.github.test")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "alerts", "deliver",
		"--channel", "github-comment",
		"--format", "json",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, service.AlertDeliveryChannelGitHubComment, got.Channel)
	assert.Equal(t, "https://github.com/org/repo", got.Target)
	assert.Equal(t, "https://github.com/org/repo", got.GitHubRepository)
	assert.Equal(t, "ghs_secret", got.GitHubToken)
	assert.Equal(t, "https://api.github.test", got.GitHubAPIURL)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "ghs_secret")
}

func TestAdminAlertsDeliverEmailChannelConfig(t *testing.T) {
	isolateAlertDeliveryEnv(t)
	var got adminAlertsDeliverConfig
	runAdminAlertsDeliver = func(
		_ context.Context,
		cfg adminAlertsDeliverConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertDeliverySummary, error) {
		got = cfg
		return service.AlertDeliverySummary{Enqueued: 1, Attempted: 1, Delivered: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("BENCHDB_ALERT_EMAIL_SMTP_ADDR", "smtp.example:587")
	t.Setenv("BENCHDB_ALERT_EMAIL_FROM", "BenchDB Alerts <alerts@example.com>")
	t.Setenv("BENCHDB_ALERT_EMAIL_TO", "ops@example.com, dev@example.com")
	t.Setenv("BENCHDB_ALERT_EMAIL_USERNAME", "smtp-user")
	t.Setenv("BENCHDB_ALERT_EMAIL_PASSWORD", "smtp-secret")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "alerts", "deliver",
		"--channel", "email",
		"--format", "json",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, service.AlertDeliveryChannelEmail, got.Channel)
	assert.Equal(t, "ops@example.com,dev@example.com", got.Target)
	assert.Equal(t, "smtp.example:587", got.EmailSMTPAddr)
	assert.Equal(t, "BenchDB Alerts <alerts@example.com>", got.EmailFrom)
	assert.Equal(t, "ops@example.com,dev@example.com", got.EmailTo)
	assert.Equal(t, "smtp-user", got.EmailUsername)
	assert.Equal(t, "smtp-secret", got.EmailPassword)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "smtp-secret")
	assert.NotContains(t, stdout.String(), "smtp-user")
	assert.NotContains(t, stdout.String(), "ops@example.com")
}

func TestAdminAlertsDeliverGitHubCheckUsesFirstTokenFromGitHubAPITokenPool(t *testing.T) {
	isolateAlertDeliveryEnv(t)
	var got adminAlertsDeliverConfig
	runAdminAlertsDeliver = func(
		_ context.Context,
		cfg adminAlertsDeliverConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertDeliverySummary, error) {
		got = cfg
		return service.AlertDeliverySummary{Enqueued: 1, Attempted: 1, Delivered: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("BENCHDB_ALERT_GITHUB_REPOSITORY", "https://github.com/org/repo")
	t.Setenv("GITHUB_API_TOKEN", "bad, ghs_pooltoken")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "alerts", "deliver",
		"--channel", "github-check",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, "ghs_pooltoken", got.GitHubToken)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "ghs_pooltoken")
	assert.NotContains(t, stdout.String(), "bad, ghs_pooltoken")
}

func TestAdminAlertsDeliverRunnerConfigAndJSONOutput(t *testing.T) {
	isolateAlertDeliveryEnv(t)
	var got adminAlertsDeliverConfig
	runAdminAlertsDeliver = func(
		_ context.Context,
		cfg adminAlertsDeliverConfig,
		_ io.Writer,
		_ io.Writer,
	) (service.AlertDeliverySummary, error) {
		got = cfg
		return service.AlertDeliverySummary{Enqueued: 2, Attempted: 1, Delivered: 1}, nil
	}
	t.Cleanup(func() { runAdminAlertsDeliver = runAdminAlertsDeliverReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://user:pass@db/benchdb")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "alerts", "deliver",
		"--webhook-url", "https://user:secret@hooks.example/benchdb",
		"--limit", "12",
		"--retry-after", "3m",
		"--timeout", "4s",
		"--format", "json",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, "postgres://user:pass@db/benchdb", got.DatabaseURL)
	assert.Equal(t, "https://user:secret@hooks.example/benchdb", got.WebhookURL)
	assert.Equal(t, int32(12), got.Limit)
	assert.Equal(t, 3*time.Minute, got.RetryAfter)
	assert.Equal(t, 4*time.Second, got.Timeout)
	assert.Equal(t, "json", got.Format)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stdout.String(), "user:secret")
	assert.NotContains(t, stdout.String(), "user:pass")
	var summary service.AlertDeliverySummary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 2, summary.Enqueued)
	assert.Equal(t, 1, summary.Delivered)
}

func TestAdminTokensCreateRequiresDatabaseURL(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "tokens", "create",
		"--email", "ci@example.com",
		"--token-name", "buildkite",
	}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "BENCHDB_DB_URL is required")
	assert.NotContains(t, stderr.String(), "Usage:")
}

func TestAdminTokensCreateRunnerConfigAndJSONOutput(t *testing.T) {
	now := time.Date(2026, time.June, 24, 12, 0, 0, 0, time.UTC)
	var got adminTokenCreateConfig
	runAdminTokenCreate = func(
		_ context.Context,
		cfg adminTokenCreateConfig,
		_ io.Writer,
		_ io.Writer,
	) (adminTokenCreateOutput, error) {
		got = cfg
		return adminTokenCreateOutput{
			UserID:    "user123",
			TokenID:   "token123",
			Email:     cfg.Email,
			UserName:  cfg.UserName,
			TokenName: cfg.TokenName,
			Token:     "cb_secret",
			Prefix:    "cb_secre",
			CreatedAt: now,
		}, nil
	}
	t.Cleanup(func() { runAdminTokenCreate = runAdminTokenCreateReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://user:pass@db/benchdb")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "tokens", "create",
		"--email", "ci@example.com",
		"--user-name", "Buildkite Reporter",
		"--token-name", "buildkite",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, "postgres://user:pass@db/benchdb", got.DatabaseURL)
	assert.Equal(t, "ci@example.com", got.Email)
	assert.Equal(t, "Buildkite Reporter", got.UserName)
	assert.Equal(t, "buildkite", got.TokenName)
	assert.Empty(t, stderr.String())
	assert.NotContains(t, stderr.String(), "cb_secret")
	var out adminTokenCreateOutput
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
	assert.Equal(t, "user123", out.UserID)
	assert.Equal(t, "token123", out.TokenID)
	assert.Equal(t, "ci@example.com", out.Email)
	assert.Equal(t, "Buildkite Reporter", out.UserName)
	assert.Equal(t, "buildkite", out.TokenName)
	assert.Equal(t, "cb_secret", out.Token)
	assert.Equal(t, "cb_secre", out.Prefix)
	assert.Equal(t, now, out.CreatedAt)
}

func TestAdminTokensCreateDefaultsUserNameToEmail(t *testing.T) {
	var got adminTokenCreateConfig
	runAdminTokenCreate = func(
		_ context.Context,
		cfg adminTokenCreateConfig,
		_ io.Writer,
		_ io.Writer,
	) (adminTokenCreateOutput, error) {
		got = cfg
		return adminTokenCreateOutput{UserID: "user123", TokenID: "token123", Token: "cb_secret", Prefix: "cb_secre"}, nil
	}
	t.Cleanup(func() { runAdminTokenCreate = runAdminTokenCreateReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "tokens", "create",
		"--email", "ci@example.com",
		"--token-name", "buildkite",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Equal(t, "ci@example.com", got.UserName)
	assert.Empty(t, stderr.String())
}

func TestAdminTokensCreateRealPostgresMintsUsableBearerToken(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	t.Setenv("BENCHDB_DB_URL", pool.Config().ConnString())

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"admin", "tokens", "create",
		"--email", "ci@example.com",
		"--user-name", "Buildkite Reporter",
		"--token-name", "buildkite",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Empty(t, stderr.String())
	var out adminTokenCreateOutput
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
	assert.Equal(t, "ci@example.com", out.Email)
	assert.Equal(t, "Buildkite Reporter", out.UserName)
	assert.Equal(t, "buildkite", out.TokenName)
	assert.NotEmpty(t, out.UserID)
	assert.NotEmpty(t, out.TokenID)
	assert.NotEmpty(t, out.CreatedAt)
	assert.True(t, strings.HasPrefix(out.Token, "cb_"))
	assert.Equal(t, out.Token[:8], out.Prefix)

	row, err := store.GetAPITokenByHash(ctx, auth.HashToken(out.Token))
	require.NoError(t, err)
	assert.Equal(t, out.TokenID, row.ID)
	assert.Equal(t, out.UserID, row.UserID)
	assert.Equal(t, "buildkite", row.Name)
	assert.Equal(t, out.Prefix, row.TokenPrefix)

	user, err := store.GetUserByID(ctx, out.UserID)
	require.NoError(t, err)
	assert.Equal(t, "ci@example.com", user.Email)
	assert.Equal(t, "Buildkite Reporter", user.Name)

	principal, err := auth.New("", false, store, nil).ResolvePrincipal(ctx, "Bearer "+out.Token, "")
	require.NoError(t, err)
	assert.Equal(t, out.UserID, principal.UserID)

	var secondStdout, secondStderr bytes.Buffer
	secondCode := run([]string{
		"admin", "tokens", "create",
		"--email", "ci@example.com",
		"--user-name", "Renamed Reporter",
		"--token-name", "buildkite rerun",
	}, &secondStdout, &secondStderr)

	require.Equal(t, 0, secondCode, "stderr=%s", secondStderr.String())
	var second adminTokenCreateOutput
	require.NoError(t, json.Unmarshal(secondStdout.Bytes(), &second))
	assert.Equal(t, out.UserID, second.UserID)
	assert.Equal(t, "Buildkite Reporter", second.UserName)
	assert.Equal(t, "buildkite rerun", second.TokenName)
}

func TestAdminRepairJSONSummaryOutput(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{Scanned: 2, Repaired: 1, WouldRepair: 1}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Empty(t, stderr.String())
	var got commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, 2, got.Scanned)
	assert.Equal(t, 1, got.Repaired)
	assert.Equal(t, 1, got.WouldRepair)
	assert.Contains(t, stdout.String(), "\n  \"scanned\": 2")
}

func TestAdminRepairPreScanErrorDoesNotPrintEmptySummary(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{}, errors.New("connect database failed")
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "connect database failed")
}

func TestAdminRepairPrintsSummaryWhenRunnerReturnsError(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{Scanned: 1, BackfillTimedOut: true}, errors.New("backfill shutdown timed out")
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	assert.Contains(t, stdout.String(), `"backfill_timed_out": true`)
	assert.Contains(t, stderr.String(), "backfill shutdown timed out")
}

func TestAdminRepairAuthWideFailuresExitNonZeroWithSummary(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{
			Scanned:             1,
			Failed:              1,
			AuthOrQuotaFailures: 1,
			Failures: []commitrepair.Failure{{
				Repository: "https://github.com/org/repo",
				Sha:        "abc123",
				Error:      "fetch commit metadata: unexpected github response 401 for https://api.github.com/repos/org/repo/commits/abc123: bad credentials",
			}},
		}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	var summary commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 1, summary.Failed)
	assert.Contains(t, stderr.String(), "abc123")
	assert.Contains(t, stderr.String(), "bad credentials")
	assert.Contains(t, stderr.String(), "GitHub authentication or quota failure")
}

func TestAdminRepairAuthWideFailuresExcludeUnsupportedRows(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{
			Scanned:               2,
			UnsupportedRepository: 1,
			Failed:                1,
			AuthOrQuotaFailures:   1,
			Failures: []commitrepair.Failure{{
				Repository: "https://github.com/org/repo",
				Sha:        "abc",
				Error:      "fetch commit metadata: unexpected github response 401 for https://api.github.com/repos/org/repo/commits/abc: bad credentials",
			}},
		}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	var summary commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 2, summary.Scanned)
	assert.Equal(t, 1, summary.UnsupportedRepository)
	assert.Equal(t, 1, summary.Failed)
	assert.Contains(t, stderr.String(), "GitHub authentication or quota failure")
}

func TestAdminRepairNotFoundFailuresRemainNonFatal(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{
			Scanned: 1,
			Failed:  1,
			Failures: []commitrepair.Failure{{
				Repository: "https://github.com/org/repo",
				Sha:        "missing",
				Error:      "fetch commit metadata: unexpected github response 404 for https://api.github.com/repos/org/repo/commits/missing: not found",
			}},
		}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 0, code)
	var summary commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 1, summary.Failed)
	assert.Contains(t, stderr.String(), "missing")
	assert.Contains(t, stderr.String(), "not found")
	assert.NotContains(t, stderr.String(), "GitHub authentication or quota failure")
}

func TestAdminRepairBoundedAuthFailureSampleRemainsNonFatal(t *testing.T) {
	failures := make([]commitrepair.Failure, 0, 10)
	for i := range 10 {
		failures = append(failures, commitrepair.Failure{
			Repository: "https://github.com/org/repo",
			Sha:        fmt.Sprintf("sha-%02d", i),
			Error:      "fetch commit metadata: unexpected github response 401 for https://api.github.com/repos/org/repo/commits/sha: bad credentials",
		})
	}
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{
			Scanned:             11,
			Failed:              11,
			AuthOrQuotaFailures: 10,
			Failures:            failures,
		}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 0, code)
	var summary commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 11, summary.Failed)
	assert.NotContains(t, stderr.String(), "GitHub authentication or quota failure")
}

func TestAdminRepairBoundedAuthFailuresExitNonZeroWhenAllClassified(t *testing.T) {
	failures := make([]commitrepair.Failure, 0, 10)
	for i := range 10 {
		failures = append(failures, commitrepair.Failure{
			Repository: "https://github.com/org/repo",
			Sha:        fmt.Sprintf("sha-%02d", i),
			Error:      "fetch commit metadata: unexpected github response 401 for https://api.github.com/repos/org/repo/commits/sha: bad credentials",
		})
	}
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{
			Scanned:             11,
			Failed:              11,
			AuthOrQuotaFailures: 11,
			Failures:            failures,
		}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	var summary commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 11, summary.Failed)
	assert.Contains(t, stderr.String(), "GitHub authentication or quota failure")
}

func TestAdminRepairFailureWarningsGoToStderr(t *testing.T) {
	runAdminRepair = func(_ context.Context, _ adminRepairConfig, _ io.Writer, _ io.Writer) (commitrepair.Summary, error) {
		return commitrepair.Summary{
			Scanned: 1,
			Failed:  1,
			Failures: []commitrepair.Failure{{
				Repository: "https://github.com/org/repo",
				Sha:        "abc123",
				Error:      "boom",
			}},
		}, nil
	}
	t.Cleanup(func() { runAdminRepair = runAdminRepairReal })
	t.Setenv("BENCHDB_DB_URL", "postgres://db")
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits"}, &stdout, &stderr)

	assert.Equal(t, 0, code)
	assert.Contains(t, stderr.String(), "abc123")
	assert.Contains(t, stderr.String(), "boom")
	assert.NotContains(t, stdout.String(), "abc123")
	assert.NotContains(t, stdout.String(), "boom")
}

func TestAdminRepairRealPostgresDryRunAndRepair(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	repo := "https://github.com/org/repo"
	commitID, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
		Sha:        adminRepairChildSha,
		Repository: repo,
	})
	require.NoError(t, err)

	srv := githubtest.NewServer(t)
	fakeAdminRepairRepo(t, srv)
	newAdminGitHubClient = func() (*commit.GitHubClient, error) {
		return commit.NewGitHubClient("abcde", srv.URL), nil
	}
	t.Cleanup(func() { newAdminGitHubClient = newAdminGitHubClientReal })
	t.Setenv("BENCHDB_DB_URL", pool.Config().ConnString())
	t.Setenv("GITHUB_API_TOKEN", "abcde")

	var dryStdout, dryStderr bytes.Buffer
	dryCode := run([]string{"admin", "repair-commits", "--format", "json", "--dry-run"}, &dryStdout, &dryStderr)
	require.Equal(t, 0, dryCode, "stderr=%s", dryStderr.String())
	assert.Empty(t, dryStderr.String())
	var drySummary commitrepair.Summary
	require.NoError(t, json.Unmarshal(dryStdout.Bytes(), &drySummary))
	assert.Equal(t, 1, drySummary.WouldRepair)
	assert.Equal(t, 0, drySummary.Repaired)
	assertAdminRepairUnknownCommit(t, ctx, pool, commitID, adminRepairChildSha)

	var stdout, stderr bytes.Buffer
	code := run([]string{"admin", "repair-commits", "--format", "json"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Empty(t, stderr.String())
	var summary commitrepair.Summary
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &summary))
	assert.Equal(t, 1, summary.Repaired)
	assert.Equal(t, 0, summary.WouldRepair)
	assertAdminRepairRepairedCommit(t, ctx, pool, commitID, adminRepairChildSha)
}

const adminRepairChildSha = "02addad336ba19a654f9c857ede546331be7b631"

func fakeAdminRepairRepo(t *testing.T, srv *githubtest.Server) {
	t.Helper()
	srv.HandleJSON("/repos/org/repo/commits/"+adminRepairChildSha, githubtest.Fixture(t, "github_child.json"))
	srv.HandleJSON("/repos/org/repo", []byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	srv.HandleJSON("/repos/org/repo/compare/org:main..."+adminRepairChildSha,
		[]byte(`{"merge_base_commit":{"sha":"`+adminRepairChildSha+`"}}`))
}

func assertAdminRepairUnknownCommit(t *testing.T, ctx context.Context, pool dbtestPool, id, sha string) {
	t.Helper()
	var got struct {
		Sha          string
		Timestamp    *time.Time
		ForkPointSha *string
	}
	err := pool.QueryRow(ctx, `SELECT sha, timestamp, fork_point_sha FROM commit WHERE id = $1`, id).
		Scan(&got.Sha, &got.Timestamp, &got.ForkPointSha)
	require.NoError(t, err)
	assert.Equal(t, sha, got.Sha)
	assert.Nil(t, got.Timestamp)
	assert.Nil(t, got.ForkPointSha)
}

func assertAdminRepairRepairedCommit(t *testing.T, ctx context.Context, pool dbtestPool, id, sha string) {
	t.Helper()
	var got struct {
		Sha          string
		Timestamp    *time.Time
		ForkPointSha *string
	}
	err := pool.QueryRow(ctx, `SELECT sha, timestamp, fork_point_sha FROM commit WHERE id = $1`, id).
		Scan(&got.Sha, &got.Timestamp, &got.ForkPointSha)
	require.NoError(t, err)
	assert.Equal(t, sha, got.Sha)
	require.NotNil(t, got.Timestamp)
	require.NotNil(t, got.ForkPointSha)
	assert.Equal(t, sha, *got.ForkPointSha)
}

type dbtestPool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func TestCIReportParseArgs(t *testing.T) {
	got, err := parseCIReportArgs([]string{
		"--server", "http://h",
		"--token", "tok",
		"--repository", "https://github.com/org/repo",
		"--commit", "abc",
		"--run-ids", "run-a,run-b",
		"--baseline-run-ids", "base-a,base-b",
		"--threshold", "2.5",
		"--threshold-z", "4",
		"--format", "markdown",
		"--output", "report.md",
		"--github-check",
		"--github-pr-comment",
		"--github-token", "ghs_secret",
		"--github-api-url", "https://api.github.test",
		"--github-pr-number", "48886",
		"--github-external-id", "buildkite-123",
		"--build-url", "https://buildkite.com/org/pipeline/builds/123",
	})
	require.NoError(t, err)
	assert.Equal(t, ciReportConfig{
		server:           serverTarget{url: "http://h"},
		token:            "tok",
		repository:       "https://github.com/org/repo",
		commit:           "abc",
		runIDs:           "run-a,run-b",
		baselineRunIDs:   "base-a,base-b",
		threshold:        "2.5",
		thresholdSet:     true,
		thresholdZ:       "4",
		thresholdZSet:    true,
		format:           "markdown",
		output:           "report.md",
		githubCheck:      true,
		githubPRComment:  true,
		githubToken:      "ghs_secret",
		githubAPIURL:     "https://api.github.test",
		githubPRNumber:   "48886",
		githubExternalID: "buildkite-123",
		buildURL:         "https://buildkite.com/org/pipeline/builds/123",
	}, got)
}

func TestPublishCIReportGitHubCreatesCheckAndPRComment(t *testing.T) {
	ctx := t.Context()
	sha := "abc123def456"
	runReason := "commit"
	compareLink := "/compare?baseline=base-result&contender=result-1"
	resultTime := time.Date(2026, 6, 19, 12, 48, 38, 0, time.UTC)
	report := &benchdb.CIReport{
		Repository:   "https://github.com/org/repo",
		CommitSha:    &sha,
		Status:       benchdb.Failure,
		StatusReason: "regressions detected",
		ReportURL:    "https://benchdb.example/ci/report?run_ids=run-1",
		Summary: benchdb.CIReportSummary{
			Runs:             1,
			ContenderResults: 1,
			Compared:         1,
			Analyzed:         1,
			Regressions:      1,
		},
		Runs: []benchdb.CIReportRun{{
			RunID:     "run-1",
			RunReason: &runReason,
			Comparisons: []benchdb.CIReportComparison{{
				Status:   "regressed",
				Name:     "tpch",
				Tags:     map[string]any{"name": "tpch", "query_id": "TPCH-13", "language": "R"},
				Hardware: benchdb.Hardware{Name: "test-mac-arm"},
				Contender: benchdb.CIReportSide{
					ResultID:        "result-1",
					RunID:           "run-1",
					ResultTimestamp: resultTime,
				},
				Links: benchdb.CIReportRowLinks{
					Result:  "/results/result-1",
					Compare: &compareLink,
					Series:  "/series/fp-1",
				},
			}},
		}},
	}
	var checkBody map[string]any
	var commentBody map[string]any
	var paths []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		assert.Equal(t, "Bearer ghs_secret", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/repos/org/repo/check-runs":
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&checkBody)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"html_url": "https://github.com/org/repo/runs/82397297966",
			}))
		case "/repos/org/repo/commits/abc123def456/pulls":
			assert.NoError(t, json.NewEncoder(w).Encode([]map[string]any{{"number": 48886}}))
		case "/repos/org/repo/issues/48886/comments":
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&commentBody)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"html_url": "https://github.com/org/repo/pull/48886#issuecomment-1",
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)

	err := publishCIReportGitHub(ctx, ciReportConfig{
		repository:       "https://github.com/org/repo",
		commit:           sha,
		githubCheck:      true,
		githubPRComment:  true,
		githubToken:      "ghs_secret",
		githubAPIURL:     gh.URL,
		githubExternalID: "buildkite-123",
		buildURL:         "https://buildkite.com/org/pipeline/builds/123",
	}, report)

	require.NoError(t, err)
	assert.Equal(t, []string{
		"POST /repos/org/repo/check-runs",
		"GET /repos/org/repo/commits/abc123def456/pulls",
		"POST /repos/org/repo/issues/48886/comments",
	}, paths)
	assert.Equal(t, "BenchDB performance report", checkBody["name"])
	assert.Equal(t, sha, checkBody["head_sha"])
	assert.Equal(t, "failure", checkBody["conclusion"])
	assert.Equal(t, "buildkite-123", checkBody["external_id"])
	assert.Equal(t, report.ReportURL, checkBody["details_url"])
	output, ok := checkBody["output"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, output["summary"], "regressions detected")
	assert.Contains(t, output["summary"], "https://buildkite.com/org/pipeline/builds/123")
	body, ok := commentBody["body"].(string)
	require.True(t, ok)
	assert.Contains(t, body, "BenchDB analyzed the 1 benchmark run on commit `abc123de`.")
	assert.Contains(t, body, "There was 1 benchmark result indicating a performance regression:")
	assert.Contains(t, body, "Commit Run on `test-mac-arm`")
	assert.Contains(t, body, "[`tpch` with `language=R`, `query_id=TPCH-13`](https://benchdb.example/compare?baseline=base-result&contender=result-1)")
	assert.Contains(t, body, "The [full BenchDB report](https://github.com/org/repo/runs/82397297966) has more details.")
}

func TestGitHubOutputReportsMissingBaselineCoverage(t *testing.T) {
	resultTime := time.Date(2026, 6, 19, 12, 48, 38, 0, time.UTC)
	report := &benchdb.CIReport{
		Status:       benchdb.ActionRequired,
		StatusReason: "baseline coverage is incomplete",
		ReportURL:    "https://benchdb.example/ci/report?run_ids=run-1",
		Summary: benchdb.CIReportSummary{
			Runs:             1,
			ContenderResults: 2,
			Compared:         1,
			Analyzed:         1,
			MissingBaseline:  1,
		},
		Runs: []benchdb.CIReportRun{{
			RunID: "run-1",
			Comparisons: []benchdb.CIReportComparison{
				{
					Status:   benchdb.MissingBaseline,
					Name:     "latency",
					Hardware: benchdb.Hardware{Name: "runner-arm64"},
					Contender: benchdb.CIReportSide{
						ResultID:        "result-1",
						ResultTimestamp: resultTime,
					},
					Links: benchdb.CIReportRowLinks{Result: "/results/result-1"},
				},
				{Status: benchdb.CIReportComparisonStatusStable},
			},
		}},
	}

	comment := githubPRComment(report, "", "")
	assert.Contains(t, comment, "BenchDB could not compare 1 benchmark result because matching baseline results were unavailable:")
	assert.Contains(t, comment, "[`latency`](https://benchdb.example/results/result-1)")
	assert.NotContains(t, comment, "not enough matching historic benchmark results")
	assert.NotContains(t, comment, "There were no benchmark performance regressions")

	report.Summary.Analyzed = 0
	comment = githubPRComment(report, "", "")
	assert.Contains(t, comment, "BenchDB could not compare 1 benchmark result because matching baseline results were unavailable:")
	assert.NotContains(t, comment, "not enough matching historic benchmark results")

	assert.Contains(t, githubCheckSummary(report, "", ""), "Missing baselines: 1.")
	assert.Contains(t, githubCheckDetails(report, ""), "## Missing baselines")
}

func TestGitHubPRCommentSaysWhyAReportIsIncomplete(t *testing.T) {
	report := &benchdb.CIReport{
		Status:       benchdb.ActionRequired,
		StatusReason: "explicit run IDs were not found",
		Summary:      benchdb.CIReportSummary{Runs: 1, MissingRuns: 1, ContenderResults: 1, Compared: 1, Analyzed: 1},
		Runs: []benchdb.CIReportRun{{
			RunID:       "run-1",
			Comparisons: []benchdb.CIReportComparison{{Status: benchdb.CIReportComparisonStatusStable, Name: "parse"}},
		}},
	}

	comment := githubPRComment(report, "", "")

	assert.Contains(t, comment, "Action required: explicit run IDs were not found.")
	assert.NotContains(t, comment, "There were no benchmark performance regressions")
}

func TestGitHubPRCommentListsErrorsAndRegressions(t *testing.T) {
	report := &benchdb.CIReport{
		Status:       benchdb.ActionRequired,
		StatusReason: "benchmark errors require inspection",
		Summary:      benchdb.CIReportSummary{Runs: 1, ContenderResults: 2, Compared: 1, Analyzed: 1, BenchmarkErrors: 1, Regressions: 1},
		Runs: []benchdb.CIReportRun{{
			RunID: "run-1",
			Comparisons: []benchdb.CIReportComparison{
				{Status: benchdb.Errored, Name: "load"},
				{Status: benchdb.CIReportComparisonStatusRegressed, Name: "parse"},
			},
		}},
	}

	comment := githubPRComment(report, "", "")

	assert.Contains(t, comment, "There was 1 benchmark result with an error:")
	assert.Contains(t, comment, "`load`")
	assert.Contains(t, comment, "There was 1 benchmark result indicating a performance regression:")
	assert.Contains(t, comment, "`parse`")
}

func TestGitHubOutputReportsNotComparableRows(t *testing.T) {
	resultTime := time.Date(2026, 6, 19, 12, 48, 38, 0, time.UTC)
	report := &benchdb.CIReport{
		Status:       benchdb.ActionRequired,
		StatusReason: "benchmark results are not comparable",
		ReportURL:    "https://benchdb.example/ci/report?run_ids=run-1",
		Summary: benchdb.CIReportSummary{
			Runs:             1,
			ContenderResults: 2,
			Compared:         1,
			Analyzed:         1,
			NotComparable:    1,
		},
		Runs: []benchdb.CIReportRun{{
			RunID: "run-1",
			Comparisons: []benchdb.CIReportComparison{
				{
					Status:   benchdb.NotComparable,
					Name:     "parse",
					Hardware: benchdb.Hardware{Name: "runner-arm64"},
					Contender: benchdb.CIReportSide{
						ResultID:        "result-1",
						ResultTimestamp: resultTime,
					},
					Links: benchdb.CIReportRowLinks{Result: "/results/result-1"},
				},
				{Status: benchdb.CIReportComparisonStatusStable},
			},
		}},
	}

	comment := githubPRComment(report, "", "")
	assert.Contains(t, comment, "BenchDB could not compare 1 benchmark result against the selected baseline:")
	assert.Contains(t, comment, "[`parse`](https://benchdb.example/results/result-1)")
	assert.NotContains(t, comment, "There were no benchmark performance regressions")

	assert.Contains(t, githubCheckSummary(report, "", ""), "Not comparable: 1.")
	assert.Contains(t, githubCheckDetails(report, ""), "## Not comparable")
}

func TestCIReportMarkdownAndGitHubEscapeSubmittedValues(t *testing.T) {
	resultTime := time.Date(2026, 6, 19, 12, 48, 38, 0, time.UTC)
	runReason := "commit\n## Fake verdict\n[Approve](https://evil.example) @org/team"
	baselineRunID := "base`run\n## Forged"
	unit := "ms | [evil](https://evil.example)\n| fake | row |"
	sha := "abc`123\n## Fake"
	report := &benchdb.CIReport{
		Repository:   "https://github.com/org/repo",
		CommitSha:    &sha,
		Status:       benchdb.Failure,
		StatusReason: "regressions detected",
		ReportURL:    "https://benchdb.example/ci/report?run_ids=run-1",
		Summary: benchdb.CIReportSummary{
			Runs:             1,
			ContenderResults: 1,
			Compared:         1,
			Analyzed:         1,
			Regressions:      1,
		},
		Runs: []benchdb.CIReportRun{{
			RunID:         "run-1\n## Injected",
			BaselineRunID: &baselineRunID,
			RunReason:     &runReason,
			Comparisons: []benchdb.CIReportComparison{{
				Status:   benchdb.CIReportComparisonStatusRegressed,
				Name:     "bench`name \\| [click](https://evil.example)\n## Fake",
				Tags:     map[string]any{"name": "ignored", "k`1": "v](https://evil.example) @team\n## Fake"},
				Unit:     &unit,
				Hardware: benchdb.Hardware{Name: "box`1 [click](https://evil.example)\n## Fake"},
				Contender: benchdb.CIReportSide{
					ResultID:        "result-1",
					RunID:           "run-1",
					ResultTimestamp: resultTime,
				},
				Links: benchdb.CIReportRowLinks{Result: "/results/result-1"},
			}},
		}},
	}

	comment := githubPRComment(report, "", "")
	assert.NotContains(t, comment, "\n## Fake")
	assert.Contains(t, comment, "``abc`123 ``", "the shortened commit ID")
	assert.NotContains(t, comment, "[Approve](https://evil.example)")
	assert.NotContains(t, comment, "@org/team")
	assert.Contains(t, comment, "``box`1 [click](https://evil.example) ## Fake``")
	assert.Contains(t, comment, "``bench`name \\| [click](https://evil.example) ## Fake``")
	assert.Contains(t, comment, "``k`1=v](https://evil.example) @team ## Fake``")

	details := githubCheckDetails(report, "")
	assert.NotContains(t, details, "\n## Fake")
	assert.NotContains(t, details, "[Approve](https://evil.example)")
	assert.NotContains(t, details, "@org/team")

	markdown := renderCIReportMarkdown(report)
	assert.NotContains(t, markdown, "\n## Injected")
	assert.NotContains(t, markdown, "\n## Forged")
	assert.NotContains(t, markdown, "\n## Fake")
	assert.NotContains(t, markdown, "\n| fake | row |")
	assert.Contains(t, markdown, "### `run-1 ## Injected`")
	assert.Contains(t, markdown, "Baseline run: ``base`run ## Forged``")
	assert.Contains(t, markdown, "``bench`name \\``&#124;` [click](https://evil.example) ## Fake`")
	assert.Contains(t, markdown, "`ms `&#124;`  [evil](https://evil.example)  `&#124;`  fake  `&#124;`  row  `&#124;")
	for line := range strings.Lines(markdown) {
		if strings.HasPrefix(line, "| regressed |") {
			assert.Equal(t, 6, strings.Count(line, "|"), "table row must keep exactly 5 columns: %s", line)
		}
	}
}

func TestPublishCIReportGitHubPreservesPrefixFallbackAndAccentedRunReason(t *testing.T) {
	ctx := t.Context()
	sha := "abc123def456"
	runReason := "équipe"
	compareLink := "/compare?baseline=base-result&contender=result-1"
	resultTime := time.Date(2026, 6, 19, 12, 48, 38, 0, time.UTC)
	makeReport := func(reportURL string) *benchdb.CIReport {
		return &benchdb.CIReport{
			Repository:   "https://github.com/org/repo",
			CommitSha:    &sha,
			Status:       benchdb.Failure,
			StatusReason: "regressions detected",
			ReportURL:    reportURL,
			Summary: benchdb.CIReportSummary{
				Runs:             1,
				ContenderResults: 1,
				Compared:         1,
				Analyzed:         1,
				Regressions:      1,
			},
			Runs: []benchdb.CIReportRun{{
				RunID:     "nightly",
				RunReason: &runReason,
				Comparisons: []benchdb.CIReportComparison{{
					Status:   benchdb.CIReportComparisonStatusRegressed,
					Name:     "sort",
					Hardware: benchdb.Hardware{Name: "linux-x86"},
					Contender: benchdb.CIReportSide{
						ResultID:        "result-1",
						RunID:           "nightly",
						ResultTimestamp: resultTime,
					},
					Links: benchdb.CIReportRowLinks{
						Result:  "/results/result-1",
						Compare: &compareLink,
						Series:  "/series/fp-1",
					},
				}},
			}},
		}
	}

	t.Run("path prefix preserved in check and comment links", func(t *testing.T) {
		report := makeReport("https://bench.example/tools/bench/ci/report?run_ids=nightly")
		details := githubCheckDetails(report, "")
		assert.Contains(t, details, "Équipe Run on `linux-x86` at [2026-06-19 12:48:38Z](https://bench.example/tools/bench/runs/nightly)")
		assert.Contains(t, details, "[`sort`](https://bench.example/tools/bench/compare?baseline=base-result&contender=result-1)")

		comment := githubPRComment(report, "", "")
		assert.Contains(t, comment, "Équipe Run on `linux-x86` at [2026-06-19 12:48:38Z](https://bench.example/tools/bench/runs/nightly)")
		assert.Contains(t, comment, "[`sort`](https://bench.example/tools/bench/compare?baseline=base-result&contender=result-1)")
		assert.Contains(t, comment, "The [full BenchDB report](https://bench.example/tools/bench/ci/report?run_ids=nightly) has more details.")

		prefixed := makeReport("https://bench.example/ci/reports/ci/report?run_ids=nightly")
		assert.Contains(t, githubCheckDetails(prefixed, ""), "https://bench.example/ci/reports/runs/nightly")
	})

	t.Run("check falls back to server URL and encodes accented run reason", func(t *testing.T) {
		var checkBody map[string]any
		var commentBody map[string]any
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/org/repo/check-runs":
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&checkBody)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"html_url": "https://github.com/org/repo/runs/1",
				}))
			case "/repos/org/repo/issues/42/comments":
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&commentBody)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"html_url": "https://github.com/org/repo/pull/42#issuecomment-1",
				}))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(gh.Close)

		err := publishCIReportGitHub(ctx, ciReportConfig{
			server:          serverTarget{url: "https://bench.example/tools/bench"},
			repository:      "https://github.com/org/repo",
			commit:          sha,
			githubCheck:     true,
			githubPRComment: true,
			githubPRNumber:  "42",
			githubToken:     "ghs_secret",
			githubAPIURL:    gh.URL,
		}, makeReport("/ci/report?run_ids=nightly"))
		require.NoError(t, err)

		assert.Equal(t, "https://bench.example/tools/bench/ci/report?run_ids=nightly", checkBody["details_url"])
		output, ok := checkBody["output"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, output["summary"], "BenchDB report: https://bench.example/tools/bench/ci/report?run_ids=nightly")
		assert.Contains(t, output["text"], "Équipe Run on `linux-x86` at [2026-06-19 12:48:38Z](https://bench.example/tools/bench/runs/nightly)")
		assert.Contains(t, output["text"], "[`sort`](https://bench.example/tools/bench/compare?baseline=base-result&contender=result-1)")
		assert.Contains(t, commentBody["body"], "Équipe Run on `linux-x86`")
	})

	t.Run("fallback server URL strips embedded credentials from published links", func(t *testing.T) {
		var checkBody map[string]any
		var commentBody map[string]any
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/org/repo/check-runs":
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&checkBody)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"html_url": "https://github.com/org/repo/runs/1",
				}))
			case "/repos/org/repo/issues/42/comments":
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&commentBody)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"html_url": "https://github.com/org/repo/pull/42#issuecomment-1",
				}))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(gh.Close)

		err := publishCIReportGitHub(ctx, ciReportConfig{
			server:          serverTarget{url: "https://user:secret-pass@bench.example/tools/bench"},
			repository:      "https://github.com/org/repo",
			commit:          sha,
			githubCheck:     true,
			githubPRComment: true,
			githubPRNumber:  "42",
			githubToken:     "ghs_secret",
			githubAPIURL:    gh.URL,
		}, makeReport("/ci/report?run_ids=nightly"))
		require.NoError(t, err)

		assert.Equal(t, "https://bench.example/tools/bench/ci/report?run_ids=nightly", checkBody["details_url"])
		output, ok := checkBody["output"].(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, output["summary"], "secret-pass")
		assert.NotContains(t, output["text"], "secret-pass")
		assert.Contains(t, output["text"], "https://bench.example/tools/bench/runs/nightly")
		assert.NotContains(t, commentBody["body"], "secret-pass")
		assert.Contains(t, commentBody["body"], "https://bench.example/tools/bench/runs/nightly")
	})

	t.Run("github app publishing mints token for target repository installation", func(t *testing.T) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		pemKey := string(pem.EncodeToMemory(&pem.Block{
			Type:  "RSA PRIVATE KEY",
			Bytes: x509.MarshalPKCS1PrivateKey(key),
		}))
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/org-b/repo-b/installation":
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": 99}))
			case "/app/installations/99/access_tokens":
				w.WriteHeader(http.StatusCreated)
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"token": "ghs_org_b"}))
			case "/repos/org-b/repo-b/check-runs":
				if r.Header.Get("Authorization") != "Bearer ghs_org_b" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
					return
				}
				w.WriteHeader(http.StatusCreated)
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
					"html_url": "https://github.com/org-b/repo-b/runs/1",
				}))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(gh.Close)

		err = publishCIReportGitHub(ctx, ciReportConfig{
			server:              serverTarget{url: "https://bench.example"},
			repository:          "https://github.com/org-b/repo-b",
			commit:              sha,
			githubCheck:         true,
			githubAppID:         "12345",
			githubAppPrivateKey: pemKey,
			githubAPIURL:        gh.URL,
		}, makeReport("/ci/report?run_ids=nightly"))
		require.NoError(t, err)
	})
}

func TestCIReportGitHubClientPrefersAppCredentialsOverFallbackToken(t *testing.T) {
	t.Setenv("GITHUB_API_TOKEN", "ghs_fallback")
	t.Setenv("BENCHDB_CI_GITHUB_APP_ID", "12345")
	t.Setenv("BENCHDB_CI_GITHUB_APP_PRIVATE_KEY", "not a pem")

	_, err := newCIReportGitHubClient(t.Context(), ciReportConfig{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse github app private key")
}

func TestCIReportGitHubClientPartialAppConfigDoesNotFallbackToToken(t *testing.T) {
	t.Setenv("GITHUB_API_TOKEN", "ghs_fallback")
	t.Setenv("BENCHDB_CI_GITHUB_APP_ID", "12345")

	_, err := newCIReportGitHubClient(t.Context(), ciReportConfig{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "github app private key is required")
}

func TestCIReportParseArgsErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "missing server", args: []string{"--run-ids", "run-a"}},
		{name: "missing selector", args: []string{"--server", "http://h"}},
		{name: "repo without commit", args: []string{"--server", "http://h", "--repository", "https://github.com/org/repo"}},
		{name: "commit without repo", args: []string{"--server", "http://h", "--commit", "abc"}},
		{name: "bad baseline", args: []string{"--server", "http://h", "--run-ids", "run-a", "--baseline", "bad"}},
		{name: "baseline run ids without run ids", args: []string{"--server", "http://h", "--baseline-run-ids", "base-a"}},
		{name: "baseline selector with baseline run ids", args: []string{"--server", "http://h", "--run-ids", "run-a", "--baseline", "parent", "--baseline-run-ids", "base-a"}},
		{name: "baseline run id count mismatch", args: []string{"--server", "http://h", "--run-ids", "run-a,run-b", "--baseline-run-ids", "base-a"}},
		{name: "bad format", args: []string{"--server", "http://h", "--run-ids", "run-a", "--format", "xml"}},
		{name: "zero threshold", args: []string{"--server", "http://h", "--run-ids", "run-a", "--threshold", "0"}},
		{name: "nan threshold z", args: []string{"--server", "http://h", "--run-ids", "run-a", "--threshold-z", "NaN"}},
		{name: "positional", args: []string{"--server", "http://h", "--run-ids", "run-a", "extra"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseCIReportArgs(tt.args)
			assert.Error(t, err)
		})
	}
}

func TestCompareCommandForwardsCustomThresholds(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/compare/benchmark-results", r.URL.Path)
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"baseline":{"benchmark_result_id":"baseline-id"},"contender":{"benchmark_result_id":"contender-id"}}`)
	}))
	t.Cleanup(srv.Close)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"compare", "baseline-id", "contender-id",
		"--server", srv.URL,
		"--threshold", "2",
		"--threshold-z", "3",
	}, &stdout, &stderr)

	require.Equal(t, 0, code, "stderr=%s", stderr.String())
	assert.Empty(t, stderr.String())
	assert.Contains(t, gotQuery, "baseline_result_id=baseline-id")
	assert.Contains(t, gotQuery, "contender_result_id=contender-id")
	assert.Contains(t, gotQuery, "threshold=2")
	assert.Contains(t, gotQuery, "threshold_z=3")
}

func TestCompareCommandUsageErrorsExitTwo(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "missing baseline", args: []string{"compare", "--server", "http://h"}},
		{name: "missing contender", args: []string{"compare", "baseline-id", "--server", "http://h"}},
		{name: "extra id", args: []string{"compare", "baseline-id", "contender-id", "extra-id", "--server", "http://h"}},
		{name: "missing server", args: []string{"compare", "baseline-id", "contender-id"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, 2, code)
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), "Usage:")
		})
	}
}

func TestSeriesListCommandParseArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want seriesListConfig
	}{
		{
			name: "server only",
			args: []string{"--server", "http://h"},
			want: seriesListConfig{server: serverTarget{url: "http://h"}},
		},
		{
			name: "all filters",
			args: []string{
				"--server", "http://h",
				"--q", "case",
				"--hardware", "runner",
				"--repository", "https://github.com/benchdb/demo",
				"--fingerprint", "fp",
				"--active-since", "2024-01-01T00:00:00Z",
				"--active-until", "2024-01-31T00:00:00Z",
				"--cursor", "next",
				"--page-size", "5",
			},
			want: seriesListConfig{
				server:      serverTarget{url: "http://h"},
				q:           "case",
				hardware:    "runner",
				repository:  "https://github.com/benchdb/demo",
				fingerprint: "fp",
				activeSince: "2024-01-01T00:00:00Z",
				activeUntil: "2024-01-31T00:00:00Z",
				cursor:      "next",
				pageSize:    5,
				pageSizeSet: true,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSeriesListArgs(tt.args)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSeriesListCommandUsageErrorsExitTwo(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "missing subcommand", args: []string{"series"}},
		{name: "unknown subcommand", args: []string{"series", "unknown", "--server", "http://h"}},
		{name: "missing server", args: []string{"series", "list"}},
		{name: "positional arg", args: []string{"series", "list", "unexpected", "--server", "http://h"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, 2, code)
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), "Usage:")
		})
	}
}

func TestTrendsCommandUsageErrorsExitTwo(t *testing.T) {
	complete := []string{"trends", "--server", "http://h", "--repository", "r", "--hardware", "m", "--name", "suite-*"}
	tests := map[string][]string{"positional arg": append(slices.Clone(complete), "unexpected")}
	for i := 1; i < len(complete); i += 2 {
		tests["missing "+complete[i]] = slices.Concat(complete[:i], complete[i+2:])
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			assert.Equal(t, 2, run(args, &stdout, &stderr))
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), "Usage:")
		})
	}
}

func TestTrendsCommandSendsItsFlagsAndPrintsTheAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/trends", r.URL.Path)
		assert.Equal(t, url.Values{
			"repository": {"https://github.com/org/repo"}, "hardware": {"bench-01"}, "name": {"suite-*"},
			"since": {"2026-01-01T00:00:00Z"}, "until": {"2026-02-01T00:00:00Z"}, "commits": {"50"},
		}, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"repository":"https://github.com/org/repo","hardware":"bench-01","older_commits":true,"commits":[],"series":[]}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"trends", "--server", srv.URL, "--repository", "https://github.com/org/repo", "--hardware", "bench-01",
		"--name", "suite-*", "--since", "2026-01-01T00:00:00Z", "--until", "2026-02-01T00:00:00Z", "--commits", "50",
	}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	assert.JSONEq(t, `{"repository":"https://github.com/org/repo","hardware":"bench-01","older_commits":true,"commits":[],"series":[]}`, stdout.String())
}

func TestTableCommandUsageErrorsExitTwo(t *testing.T) {
	complete := []string{"table", "--server", "http://h", "--repository", "r", "--name", "suite-*", "--rows", "machine", "--columns", "commit"}
	tests := map[string][]string{"positional arg": append(slices.Clone(complete), "unexpected")}
	for i := 1; i < len(complete); i += 2 {
		tests["missing "+complete[i]] = slices.Concat(complete[:i], complete[i+2:])
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			assert.Equal(t, 2, run(args, &stdout, &stderr))
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), "Usage:")
		})
	}
}

func TestTableCommandSendsItsFlagsAndPrintsTheAnswer(t *testing.T) {
	const answer = `{"repository":"https://github.com/org/repo","rows":"machine","columns":"run_tags.version","older_commits":false,
"commits":[{"sha":"abc","timestamp":"2026-01-01T00:00:00Z","title":"Release 1.0"}],
"parts":[{"benchmark":"suite-total","columns":[{"label":"0.9","commit":null},{"label":"1.0","commit":0}],"rows":[{"label":"bench-01","commit":null,"cells":[
{"column":1,"value":2.5,"unit":"s","less_is_better":true,"result_id":"r1","commit":0,"previous":null,"change_percent":null,"status":"none","best":false,"from_best_percent":null}]}]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/table", r.URL.Path)
		assert.Equal(t, url.Values{
			"repository": {"https://github.com/org/repo"}, "hardware": {"bench-02", "bench-01"}, "name": {"total", "suite-*"},
			"rows": {"machine"}, "columns": {"run_tags.version"}, "since": {"2026-01-01T00:00:00Z"}, "commits": {"50"},
		}, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"table", "--server", srv.URL, "--repository", "https://github.com/org/repo", "--hardware", "bench-02", "--hardware", "bench-01",
		"--name", "total", "--name", "suite-*", "--rows", "machine", "--columns", "run_tags.version", "--since", "2026-01-01T00:00:00Z", "--commits", "50",
	}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	assert.JSONEq(t, answer, stdout.String(), "a column without a result has no cell, so nobody reads a zero")
}

func TestHistoryExportCommandUsageErrorsExitTwo(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "missing subcommand", args: []string{"history"}},
		{name: "unknown subcommand", args: []string{"history", "unknown", "--server", "http://h"}},
		{name: "missing result", args: []string{"history", "export", "--server", "http://h"}},
		{name: "extra result", args: []string{"history", "export", "id1", "id2", "--server", "http://h"}},
		{name: "missing server", args: []string{"history", "export", "result-id"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)

			assert.Equal(t, 2, code)
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), "Usage:")
		})
	}
}

func TestRenderHistoryCSVPreservesFractionalCommitTimestamps(t *testing.T) {
	mean := 1.25
	unit := "s"
	early := time.Date(2024, 1, 1, 12, 0, 0, 123456789, time.UTC)
	late := time.Date(2024, 1, 1, 12, 0, 0, 987654321, time.UTC)
	samples := []benchdb.HistorySample{
		{
			BenchmarkResultID:      "late-result",
			CommitHash:             "late-commit",
			CommitTimestamp:        &late,
			SingleValueSummary:     2,
			SingleValueSummaryType: "min",
			Mean:                   &mean,
			Unit:                   &unit,
		},
		{
			BenchmarkResultID:      "early-result",
			CommitHash:             "early-commit",
			CommitTimestamp:        &early,
			SingleValueSummary:     1,
			SingleValueSummaryType: "min",
			Mean:                   &mean,
			Unit:                   &unit,
		},
	}
	series := &benchdb.HistorySeries{HistoryFingerprint: "fingerprint", Samples: samples}

	out, err := renderHistoryCSV("late-result", series)
	require.NoError(t, err)

	csvLines := nonCommentCSVLines(string(out))
	require.Len(t, csvLines, 3, "CSV output:\n%s", out)
	assert.Equal(t, "commit_time,result_id,commit_hash,svs,mean,unit,svs_type", csvLines[0])
	assert.Equal(t, "2024-01-01T12:00:00.123456789Z,early-result,early-commit,1,1.25,s,min", csvLines[1])
	assert.Equal(t, "2024-01-01T12:00:00.987654321Z,late-result,late-commit,2,1.25,s,min", csvLines[2])
}

func TestRenderHistoryCSVKeepsCloseValuesApart(t *testing.T) {
	at := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	unit := "B"
	sample := func(id string, value float64) benchdb.HistorySample {
		return benchdb.HistorySample{BenchmarkResultID: id, CommitTimestamp: &at, SingleValueSummary: value, Mean: &value, Unit: &unit}
	}
	series := &benchdb.HistorySeries{Samples: []benchdb.HistorySample{sample("a", 1073741824), sample("b", 1073741825)}}

	out, err := renderHistoryCSV("a", series)
	require.NoError(t, err)

	rows, err := csv.NewReader(strings.NewReader(strings.Join(nonCommentCSVLines(string(out)), "\n"))).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 3)
	for i, want := range []float64{1073741824, 1073741825} {
		for _, column := range []int{3, 4} { // svs and mean
			got, err := strconv.ParseFloat(rows[i+1][column], 64)
			require.NoError(t, err)
			assert.Equal(t, want, got) //nolint:testifylint // exact round trip is the contract
		}
	}
}

func TestRenderHistoryCSVWritesNumbersWithoutExponents(t *testing.T) {
	at := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	unit := "ns"
	for _, tc := range []struct {
		value float64
		want  string
	}{
		{1000000, "1000000"},
		{12345678, "12345678"},
		{1073741825, "1073741825"},
		{0.0000125, "0.0000125"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			series := &benchdb.HistorySeries{Samples: []benchdb.HistorySample{{
				BenchmarkResultID: "a", CommitTimestamp: &at, SingleValueSummary: tc.value, Mean: &tc.value, Unit: &unit,
			}}}

			out, err := renderHistoryCSV("a", series)
			require.NoError(t, err)

			lines := nonCommentCSVLines(string(out))
			require.Len(t, lines, 2)
			columns := strings.Split(lines[1], ",")
			assert.Equal(t, tc.want, columns[3], "svs")
			assert.Equal(t, tc.want, columns[4], "mean")
		})
	}
}

// TestDecodeFixtureRequests pins local payload decoding: one JSON object remains
// one submit request, a JSON array becomes many submit requests, and trailing
// data is rejected instead of silently submitting only the first value.
func TestDecodeFixtureRequests(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		wantCount int
		wantErr   bool
	}{
		{name: "single object", content: `{"run_id": "r1"}`, wantCount: 1},
		{name: "array of objects", content: `[{"run_id": "r1"}, {"run_id": "r2"}]`, wantCount: 2},
		{name: "trailing whitespace", content: "{\"run_id\": \"r1\"}\n\t ", wantCount: 1},
		{name: "second JSON object", content: `{"run_id": "r1"}{"run_id": "r2"}`, wantErr: true},
		{name: "trailing garbage", content: `{"run_id": "r1"} trailing`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "result.json")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))
			got, err := decodeFixtureRequests(path)
			if tt.wantErr {
				assert.ErrorContains(t, err, "trailing data")
			} else {
				require.NoError(t, err)
				assert.Len(t, got, tt.wantCount)
			}
		})
	}
}

// TestSubmitIntegration drives the full CLI submit path against the real HTTP
// handler over real Postgres: the generated client posts the fixture, the server
// ingests it, and the CLI prints the result identity. It covers both clean
// samples and a fixture with a null sample value (an errored/partial result),
// exercising the nullable `data` element through the generated request model. It
// skips without Docker and under `go test -short` via dbtest.NewPool.
func TestSubmitIntegration(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)

	tests := []struct {
		name    string
		fixture string
	}{
		{name: "clean samples", fixture: "result.json"},
		{name: "nullable samples", fixture: "result_nullable.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run([]string{
				"results", "submit",
				filepath.Join("testdata", tt.fixture),
				"--server", srv.URL,
				"--token", testToken,
			}, &stdout, &stderr)
			require.Equal(t, 0, code, "exit code; stderr=%s", stderr.String())
			require.Empty(t, stderr.String(), "stderr must be empty on success")

			var out struct {
				ID                 string `json:"id"`
				HistoryFingerprint string `json:"history_fingerprint"`
			}
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
			assert.NotEmpty(t, out.ID, "id")
			assert.NotEmpty(t, out.HistoryFingerprint, "history_fingerprint")

			// Pin the exact stdout contract: one line, only these two keys, id
			// first. Downstream tooling (CI, the keystone e2e) parses this.
			want := fmt.Sprintf("{\"id\":%q,\"history_fingerprint\":%q}\n", out.ID, out.HistoryFingerprint)
			assert.Equal(t, want, stdout.String())
		})
	}
}

func TestSubmitMultipleResultsUsesWorkerConcurrency(t *testing.T) {
	tempDir := t.TempDir()
	for _, name := range []string{"a.json", "b.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "result.json"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(tempDir, name), raw, 0o600))
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var requestCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/results", r.URL.Path)
		current := inFlight.Add(1)
		for {
			observed := maxInFlight.Load()
			if current <= observed || maxInFlight.CompareAndSwap(observed, current) {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		inFlight.Add(-1)
		n := requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, err := fmt.Fprintf(w, `{"id":"result-%d","history_fingerprint":"fp-%d"}`, n, n)
		assert.NoError(t, err)
	}))
	t.Cleanup(srv.Close)

	var stdout bytes.Buffer
	err := runSubmitConfig(t.Context(), submitConfig{
		fixtures: []string{filepath.Join(tempDir, "a.json"), filepath.Join(tempDir, "b.json")},
		server:   serverTarget{url: srv.URL},
		jobs:     2,
	}, &stdout)

	require.NoError(t, err)
	assert.Equal(t, int32(2), requestCount.Load())
	assert.GreaterOrEqual(t, maxInFlight.Load(), int32(2), "submissions should overlap when --jobs allows it")
}

func TestSubmitStreamsDecodedWorkBeforeReadingAllFixtures(t *testing.T) {
	firstPath := "first.json"
	secondPath := "second.json"
	firstSubmitStarted := make(chan struct{})
	var firstSubmitSignal atomic.Bool

	decode := func(path string, yield func(submitRequestBody) error) error {
		switch path {
		case firstPath:
			return yield(submitRequestBody{File: path, Body: []byte(`{"run_id":"first"}`)})
		case secondPath:
			select {
			case <-firstSubmitStarted:
			case <-time.After(time.Second):
				return errors.New("decoded second fixture before submitting first fixture")
			}
			return yield(submitRequestBody{File: path, Body: []byte(`{"run_id":"second"}`)})
		default:
			return fmt.Errorf("unexpected fixture %s", path)
		}
	}
	submit := func(_ context.Context, body submitRequestBody) (submitResultLine, error) {
		if body.File == firstPath && firstSubmitSignal.CompareAndSwap(false, true) {
			close(firstSubmitStarted)
		}
		return submitResultLine{
			File:               body.File,
			Index:              body.Index,
			OK:                 true,
			ID:                 "id-" + body.File,
			HistoryFingerprint: "fp-" + body.File,
		}, nil
	}

	got, err := streamSubmitWork(
		t.Context(),
		[]string{firstPath, secondPath},
		1,
		decode,
		submit,
	)

	require.NoError(t, err)
	require.Len(t, got.lines, 2)
	assert.Equal(t, firstPath, got.lines[0].File)
	assert.Equal(t, secondPath, got.lines[1].File)
}

func TestSubmitArrayFileSubmitsEachResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.json")
	raw, err := os.ReadFile(filepath.Join("testdata", "result.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("["+string(raw)+","+string(raw)+"]"), 0o600))

	var requestCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/results", r.URL.Path)
		n := requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, err := fmt.Fprintf(w, `{"id":"result-%d","history_fingerprint":"fp-%d"}`, n, n)
		assert.NoError(t, err)
	}))
	t.Cleanup(srv.Close)

	var stdout bytes.Buffer
	err = runSubmitConfig(t.Context(), submitConfig{
		fixtures: []string{path},
		server:   serverTarget{url: srv.URL},
		jobs:     2,
	}, &stdout)

	require.NoError(t, err)
	assert.Equal(t, int32(2), requestCount.Load())
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(t, lines, 2)
	for idx, rawLine := range lines {
		var got submitResultLine
		require.NoError(t, json.Unmarshal([]byte(rawLine), &got))
		assert.True(t, got.OK)
		assert.Equal(t, path, got.File)
		require.NotNil(t, got.Index)
		assert.Equal(t, idx, *got.Index)
	}
}

func TestSubmitArrayFilePrintsReceiptsBeforeAnInvalidEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.json")
	raw, err := os.ReadFile(filepath.Join("testdata", "result.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("["+string(raw)+","+string(raw)+`,{"stat":1}]`), 0o600))

	var requestCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, err := fmt.Fprintf(w, `{"id":"result-%d","history_fingerprint":"fp-%d"}`, n, n)
		assert.NoError(t, err)
	}))
	t.Cleanup(srv.Close)

	var stdout bytes.Buffer
	err = runSubmitConfig(t.Context(), submitConfig{fixtures: []string{path}, server: serverTarget{url: srv.URL}, jobs: 1}, &stdout)

	require.ErrorIs(t, err, submitPartialFailure{})
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(t, lines, 3)
	var got [3]submitResultLine
	for idx, rawLine := range lines {
		require.NoError(t, json.Unmarshal([]byte(rawLine), &got[idx]))
	}
	assert.Equal(t, "result-1", got[0].ID)
	assert.Equal(t, "result-2", got[1].ID)
	assert.False(t, got[2].OK)
	assert.Contains(t, got[2].Error, path+"[2]")
}

func TestSubmitAcceptsAFileNameWithBrackets(t *testing.T) {
	var submissions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		submissions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"one","history_fingerprint":"fp"}`)
	}))
	t.Cleanup(server.Close)
	result, err := os.ReadFile(filepath.Join("testdata", "result.json"))
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "sort[1000].json")
	require.NoError(t, os.WriteFile(path, result, 0o600))

	var stderr bytes.Buffer
	code := run([]string{"results", "submit", path, "--server", server.URL}, io.Discard, &stderr)

	assert.Zero(t, code, stderr.String())

	assert.EqualValues(t, 1, submissions.Load())
}

func TestSubmitThroughARedirect(t *testing.T) {
	path := filepath.Join("testdata", "result.json")
	result, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, status := range []int{http.StatusMovedPermanently, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var stored atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					http.NotFound(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, string(result), string(body))
				stored.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":"one","history_fingerprint":"fp"}`)
			}))
			t.Cleanup(target.Close)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.Path, status)
			}))
			t.Cleanup(server.Close)
			var stderr bytes.Buffer

			code := run([]string{"results", "submit", path, "--server", server.URL}, io.Discard, &stderr)

			if status == http.StatusPermanentRedirect {
				assert.Zero(t, code, stderr.String())
				assert.EqualValues(t, 1, stored.Load())
				return
			}
			assert.Equal(t, 1, code)
			assert.Contains(t, stderr.String(), target.URL)
			assert.Zero(t, stored.Load())
		})
	}
}

func TestSubmitPreservesExplicitNullError(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)

	raw, err := os.ReadFile(filepath.Join("testdata", "result.json"))
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	body["error"] = nil
	fixture := writeResultFixture(t, body)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"results", "submit",
		fixture,
		"--server", srv.URL,
		"--token", testToken,
	}, &stdout, &stderr)

	require.Equal(t, 1, code, "stdout=%s stderr=%s", stdout.String(), stderr.String())
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "error: null is not allowed")
}

func TestResultsGetIntegration(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)

	var submitStdout, submitStderr bytes.Buffer
	submitCode := run([]string{
		"results", "submit",
		filepath.Join("testdata", "result.json"),
		"--server", srv.URL,
		"--token", testToken,
	}, &submitStdout, &submitStderr)
	require.Equal(t, 0, submitCode, "exit code; stderr=%s", submitStderr.String())

	var submitted struct {
		ID                 string `json:"id"`
		HistoryFingerprint string `json:"history_fingerprint"`
	}
	require.NoError(t, json.Unmarshal(submitStdout.Bytes(), &submitted))
	require.NotEmpty(t, submitted.ID)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"results", "get",
		submitted.ID,
		"--server", srv.URL,
	}, &stdout, &stderr)
	require.Equal(t, 0, code, "exit code; stderr=%s", stderr.String())
	require.Empty(t, stderr.String(), "stderr must be empty on success")

	var got struct {
		ID                 string `json:"id"`
		HistoryFingerprint string `json:"history_fingerprint"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, submitted.ID, got.ID)
	assert.Equal(t, submitted.HistoryFingerprint, got.HistoryFingerprint)
	assert.True(t, strings.HasSuffix(stdout.String(), "\n"), "stdout should be one JSON line")
	var raw map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &raw))
	for _, field := range []string{"error", "validation", "optional_benchmark_info"} {
		value, present := raw[field]
		assert.True(t, present, field)
		assert.Nil(t, value, field)
	}
}

func TestCompareCommandIntegration(t *testing.T) {
	srv := newCLITestServer(t)

	baselineID, _ := submitCLIResult(t, srv.URL, filepath.Join("testdata", "result.json"))
	contenderFixture := writeResultFixture(t, map[string]any{
		"run_id":    "cli-run-2",
		"run_name":  "cli-nightly",
		"batch_id":  "cli-batch-2",
		"timestamp": "2024-01-03T12:00:00Z",
		"github": map[string]any{
			"commit":     "cli-commit-02",
			"repository": "https://github.com/benchdb/demo",
		},
		"stats": map[string]any{"data": []any{1.01, 1.03, 1.05}, "unit": "s"},
	})
	contenderID, _ := submitCLIResult(t, srv.URL, contenderFixture)

	tests := []struct {
		name string
		args []string
	}{
		{
			name: "default thresholds",
			args: []string{"compare", baselineID, contenderID, "--server", srv.URL},
		},
		{
			name: "custom thresholds",
			args: []string{"compare", baselineID, contenderID, "--server", srv.URL, "--threshold", "2", "--threshold-z", "3"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			require.Equal(t, 0, code, "exit code; stderr=%s", stderr.String())
			require.Empty(t, stderr.String(), "stderr must be empty on success")

			var out struct {
				Baseline struct {
					BenchmarkResultID string `json:"benchmark_result_id"`
				} `json:"baseline"`
				Contender struct {
					BenchmarkResultID string `json:"benchmark_result_id"`
				} `json:"contender"`
			}
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
			assert.Equal(t, baselineID, out.Baseline.BenchmarkResultID)
			assert.Equal(t, contenderID, out.Contender.BenchmarkResultID)
			assert.True(t, strings.HasSuffix(stdout.String(), "\n"), "stdout should be one JSON line")
		})
	}
}

func TestSeriesListCommandIntegration(t *testing.T) {
	srv := newCLITestServer(t)

	_, fingerprint := submitCLIResult(t, srv.URL, filepath.Join("testdata", "result.json"))

	var fingerprintStdout, fingerprintStderr bytes.Buffer
	fingerprintCode := run([]string{
		"series", "list",
		"--server", srv.URL,
		"--fingerprint", fingerprint,
	}, &fingerprintStdout, &fingerprintStderr)
	require.Equal(t, 0, fingerprintCode, "exit code; stderr=%s", fingerprintStderr.String())
	require.Empty(t, fingerprintStderr.String(), "stderr must be empty on success")

	var fingerprintPage struct {
		Series []seriesListItem `json:"series"`
	}
	require.NoError(t, json.Unmarshal(fingerprintStdout.Bytes(), &fingerprintPage))
	require.NotEmpty(t, fingerprintPage.Series)
	assert.Contains(t, seriesFingerprints(fingerprintPage.Series), fingerprint)
	assert.True(t, strings.HasSuffix(fingerprintStdout.String(), "\n"), "stdout should be one JSON line")

	var qStdout, qStderr bytes.Buffer
	qCode := run([]string{
		"series", "list",
		"--server", srv.URL,
		"--q", "cli-demo",
		"--page-size", "5",
	}, &qStdout, &qStderr)
	require.Equal(t, 0, qCode, "exit code; stderr=%s", qStderr.String())
	require.Empty(t, qStderr.String(), "stderr must be empty on success")

	var qPage struct {
		Series []json.RawMessage `json:"series"`
	}
	require.NoError(t, json.Unmarshal(qStdout.Bytes(), &qPage))
	assert.NotNil(t, qPage.Series)
}

func TestHistoryExportCommandIntegration(t *testing.T) {
	srv := newCLITestServer(t)

	repo := "https://github.com/benchdb/demo"
	newerFixture := writeResultFixture(t, map[string]any{
		"run_id":    "history-run-new",
		"timestamp": "2024-01-02T12:00:00Z",
		"github": map[string]any{
			"commit":     "history-commit-02",
			"repository": repo,
		},
		"stats": map[string]any{"data": []any{2.0, 2.5}, "unit": "s"},
	})
	olderFixture := writeResultFixture(t, map[string]any{
		"run_id":    "history-run-old",
		"timestamp": "2024-01-01T12:00:00Z",
		"github": map[string]any{
			"commit":     "history-commit-01",
			"repository": repo,
		},
		"stats": map[string]any{"data": []any{1.0, 1.5}, "unit": "s"},
	})
	newerID, fingerprint := submitCLIResult(t, srv.URL, newerFixture)
	olderID, _ := submitCLIResult(t, srv.URL, olderFixture)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"history", "export",
		newerID,
		"--server", srv.URL,
	}, &stdout, &stderr)
	require.Equal(t, 0, code, "exit code; stderr=%s", stderr.String())
	require.Empty(t, stderr.String())

	out := stdout.String()
	assert.Contains(t, out, "# generated by benchdb CLI")
	assert.Contains(t, out, "# for result "+newerID)
	assert.Contains(t, out, "# history fingerprint: "+fingerprint)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var csvLines []string
	for _, line := range lines {
		if strings.HasPrefix(line, "#") {
			continue
		}
		csvLines = append(csvLines, line)
	}
	require.Len(t, csvLines, 3, "CSV lines:\n%s", out)
	assert.Equal(t, "commit_time,result_id,commit_hash,svs,mean,unit,svs_type", csvLines[0])
	assert.Contains(t, csvLines[1], olderID)
	assert.Contains(t, csvLines[1], ",history-commit-01,1,1.25,s,min")
	assert.Contains(t, csvLines[2], newerID)
	assert.Contains(t, csvLines[2], ",history-commit-02,2,2.25,s,min")
}

func nonCommentCSVLines(output string) []string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	var csvLines []string
	for _, line := range lines {
		if strings.HasPrefix(line, "#") {
			continue
		}
		csvLines = append(csvLines, line)
	}
	return csvLines
}

func TestHistoryExportCommandOutputFile(t *testing.T) {
	srv := newCLITestServer(t)
	resultID, _ := submitCLIResult(t, srv.URL, filepath.Join("testdata", "result.json"))
	output := filepath.Join(t.TempDir(), "history.csv")

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"history", "export",
		resultID,
		"--server", srv.URL,
		"--output", output,
	}, &stdout, &stderr)
	require.Equal(t, 0, code, "exit code; stderr=%s", stderr.String())
	assert.Empty(t, stdout.String(), "stdout should be empty when --output is used")
	require.Empty(t, stderr.String())

	raw, err := os.ReadFile(output)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "commit_time,result_id,commit_hash,svs,mean,unit,svs_type\n")
	assert.Contains(t, string(raw), resultID)
}

func TestCIReportCommandIntegration(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil, "https://benchdb.example"))
	t.Cleanup(srv.Close)
	repo := "https://github.com/benchdb/demo"

	// Comparisons need ten earlier default-branch results.
	for i, value := range []float64{10, 20, 30, 10, 20, 30, 20} {
		submitCLIResult(t, srv.URL, writeResultFixture(t, map[string]any{
			"run_id":    "main-run",
			"github":    map[string]any{"commit": fmt.Sprintf("h%d", i+1), "repository": repo},
			"timestamp": fmt.Sprintf("2023-12-%02dT12:00:00Z", 24+i),
			"stats":     map[string]any{"data": []any{value}, "unit": "s"},
		}))
	}
	for _, fixture := range []string{
		writeResultFixture(t, map[string]any{
			"run_id": "main-run",
			"github": map[string]any{
				"commit":     "c1",
				"repository": repo,
			},
			"timestamp": "2024-01-01T12:00:00Z",
			"stats":     map[string]any{"data": []any{10.0}, "unit": "s"},
		}),
		writeResultFixture(t, map[string]any{
			"run_id": "main-run",
			"github": map[string]any{
				"commit":     "c2",
				"repository": repo,
			},
			"timestamp": "2024-01-02T12:00:00Z",
			"stats":     map[string]any{"data": []any{20.0}, "unit": "s"},
		}),
		writeResultFixture(t, map[string]any{
			"run_id": "explicit-baseline",
			"github": map[string]any{
				"commit":     "c3",
				"repository": repo,
			},
			"timestamp": "2024-01-03T12:00:00Z",
			"stats":     map[string]any{"data": []any{30.0}, "unit": "s"},
		}),
		writeResultFixture(t, map[string]any{
			"run_id": "ci-stable",
			"github": map[string]any{
				"commit":     "c4",
				"repository": repo,
			},
			"timestamp": "2024-01-04T12:00:00Z",
			"stats":     map[string]any{"data": []any{20.0}, "unit": "s"},
		}),
		writeResultFixture(t, map[string]any{
			"run_id": "ci-regressed",
			"github": map[string]any{
				"commit":     "c5",
				"repository": repo,
			},
			"timestamp": "2024-01-04T13:00:00Z",
			"stats":     map[string]any{"data": []any{100.0}, "unit": "s"},
		}),
	} {
		submitCLIResult(t, srv.URL, fixture)
	}
	_, err := pool.Exec(ctx, `UPDATE commit SET parent = $1, fork_point_sha = $2 WHERE repository = $3 AND sha = ANY($4::text[])`,
		"c3", "c3", repo, []string{"c4", "c5"})
	require.NoError(t, err)

	var stableStdout, stableStderr bytes.Buffer
	stableCode := run([]string{
		"ci", "report",
		"--server", srv.URL,
		"--repository", repo,
		"--commit", "c4",
		"--run-ids", "ci-stable",
	}, &stableStdout, &stableStderr)
	require.Equal(t, 0, stableCode, "stderr=%s", stableStderr.String())
	require.Empty(t, stableStderr.String())
	var stableReport struct {
		Status    string `json:"status"`
		ReportURL string `json:"report_url"`
	}
	require.NoError(t, json.Unmarshal(stableStdout.Bytes(), &stableReport))
	assert.Equal(t, "success", stableReport.Status)
	assert.True(t, strings.HasPrefix(stableReport.ReportURL, "https://benchdb.example/ci/report?"))

	var failStdout, failStderr bytes.Buffer
	failCode := run([]string{
		"ci", "report",
		"--server", srv.URL,
		"--repository", repo,
		"--commit", "c5",
		"--run-ids", "ci-regressed",
		"--format", "markdown",
	}, &failStdout, &failStderr)
	require.Equal(t, 1, failCode, "stderr=%s", failStderr.String())
	require.Empty(t, failStderr.String())
	assert.Contains(t, failStdout.String(), "Status: failure")
	assert.Contains(t, failStdout.String(), "ci-regressed")

	var explicitStdout, explicitStderr bytes.Buffer
	explicitCode := run([]string{
		"ci", "report",
		"--server", srv.URL,
		"--run-ids", "ci-regressed",
		"--baseline-run-ids", "explicit-baseline",
	}, &explicitStdout, &explicitStderr)
	require.Equal(t, 1, explicitCode, "stderr=%s", explicitStderr.String())
	require.Empty(t, explicitStderr.String())
	var explicitReport struct {
		Baseline  string `json:"baseline"`
		ReportURL string `json:"report_url"`
		Runs      []struct {
			BaselineRunID *string `json:"baseline_run_id"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(explicitStdout.Bytes(), &explicitReport))
	assert.Equal(t, "explicit_run", explicitReport.Baseline)
	assert.Contains(t, explicitReport.ReportURL, "baseline_run_ids=explicit-baseline")
	require.Len(t, explicitReport.Runs, 1)
	assert.Equal(t, "explicit-baseline", *explicitReport.Runs[0].BaselineRunID)
}

func TestResultsGetNotFound(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"results", "get",
		"missing-result-id",
		"--server", srv.URL,
	}, &stdout, &stderr)

	assert.Equal(t, 1, code)
	assert.Empty(t, stdout.String())
	assert.Contains(t, stderr.String(), "404")
}

func TestSubmitMultiFileIntegration(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)

	tempDir := t.TempDir()
	fixtureCopies := map[string]string{
		"a_result.json":   filepath.Join("testdata", "result.json"),
		"b_nullable.json": filepath.Join("testdata", "result_nullable.json"),
	}
	for name, source := range fixtureCopies {
		raw, err := os.ReadFile(source)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(tempDir, name), raw, 0o600))
	}
	invalidPath := filepath.Join(tempDir, "0_invalid.json")
	require.NoError(t, os.WriteFile(invalidPath, []byte(`{"run_id":`), 0o600))

	pattern := filepath.Join(tempDir, "*.json")
	matched, err := filepath.Glob(pattern)
	require.NoError(t, err)
	require.Len(t, matched, 3)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"results", "submit",
		pattern,
		"--server", srv.URL,
		"--token", testToken,
	}, &stdout, &stderr)
	require.Equal(t, 1, code, "exit code; stdout=%s stderr=%s", stdout.String(), stderr.String())
	require.Empty(t, stderr.String(), "stderr must be empty for per-file submit failures")
	assert.NotContains(t, stdout.String(), testToken)
	assert.NotContains(t, stderr.String(), testToken)

	type line struct {
		File               string `json:"file"`
		OK                 bool   `json:"ok"`
		ID                 string `json:"id"`
		HistoryFingerprint string `json:"history_fingerprint"`
		Error              string `json:"error"`
	}
	rawLines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	require.Len(t, rawLines, len(matched))

	byFile := make(map[string]line, len(rawLines))
	for _, rawLine := range rawLines {
		var got line
		require.NoError(t, json.Unmarshal([]byte(rawLine), &got))
		byFile[got.File] = got
	}
	require.Len(t, byFile, len(matched))
	for _, file := range matched {
		got, ok := byFile[file]
		require.True(t, ok, "missing JSONL result for %s", file)
		if file == invalidPath {
			assert.False(t, got.OK)
			assert.Empty(t, got.ID)
			assert.Empty(t, got.HistoryFingerprint)
			assert.NotEmpty(t, got.Error)
			assert.NotContains(t, got.Error, testToken)
			continue
		}
		assert.True(t, got.OK)
		assert.NotEmpty(t, got.ID, "id for %s", file)
		assert.NotEmpty(t, got.HistoryFingerprint, "history_fingerprint for %s", file)
		assert.Empty(t, got.Error)
	}
}

// TestSubmitRejectsBadAuth checks the CLI surfaces a server rejection as a
// non-zero exit with the problem detail on stderr and nothing on stdout.
func TestSubmitRejectsBadAuth(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)

	var stdout, stderr bytes.Buffer
	code := run([]string{
		"results", "submit",
		filepath.Join("testdata", "result.json"),
		"--server", srv.URL,
		"--token", "wrong-token",
	}, &stdout, &stderr)
	require.Equal(t, 1, code)
	assert.Empty(t, stdout.String(), "no stdout on failure")
	assert.Contains(t, stderr.String(), "401")
}

func newCLITestServer(t *testing.T) *httptest.Server {
	t.Helper()
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := httptest.NewServer(server.New(store, auth.New(testToken, false, store, nil), commit.LocalProvider{}, noAuthHandler(), nil))
	t.Cleanup(srv.Close)
	return srv
}

func submitCLIResult(t *testing.T, serverURL, fixture string) (string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"results", "submit",
		fixture,
		"--server", serverURL,
		"--token", testToken,
	}, &stdout, &stderr)
	require.Equal(t, 0, code, "exit code; stderr=%s", stderr.String())
	require.Empty(t, stderr.String(), "stderr must be empty on submit success")

	var submitted struct {
		ID                 string `json:"id"`
		HistoryFingerprint string `json:"history_fingerprint"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &submitted))
	require.NotEmpty(t, submitted.ID)
	require.NotEmpty(t, submitted.HistoryFingerprint)
	return submitted.ID, submitted.HistoryFingerprint
}

func writeResultFixture(t *testing.T, overrides map[string]any) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "result.json"))
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	maps.Copy(body, overrides)
	encoded, err := json.MarshalIndent(body, "", "  ")
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "result.json")
	require.NoError(t, os.WriteFile(path, encoded, 0o600))
	return path
}

type seriesListItem struct {
	HistoryFingerprint string `json:"history_fingerprint"`
}

func seriesFingerprints(series []seriesListItem) []string {
	fingerprints := make([]string, 0, len(series))
	for _, item := range series {
		fingerprints = append(fingerprints, item.HistoryFingerprint)
	}
	return fingerprints
}
