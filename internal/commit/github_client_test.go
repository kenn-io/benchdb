package commit

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit/githubtest"
	"go.kenn.io/benchdb/internal/githubapi"
)

type renewableTestTokenSource struct {
	mu    sync.Mutex
	token string
}

func (s *renewableTestTokenSource) Token(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token, nil
}

func (s *renewableTestTokenSource) Invalidate(rejectedToken string) {
	s.mu.Lock()
	if s.token == rejectedToken {
		s.token = "fresh"
	}
	s.mu.Unlock()
}

func TestParseTokenEnv(t *testing.T) {
	cases := map[string][]string{
		"":                          nil,
		"x":                         nil,            // too short (<5), dropped like legacy
		"ghp_aaaaaa":                {"ghp_aaaaaa"}, // single token
		" ghp_aaaaaa , ghp_bbbbbb ": {"ghp_aaaaaa", "ghp_bbbbbb"},
		"ghp_aaaaaa,x":              {"ghp_aaaaaa"},
		strings.Repeat("a", 131):    nil, // too long (>130), dropped
	}
	for in, want := range cases {
		assert.Equal(t, want, parseTokenEnv(in), "parseTokenEnv(%q)", in)
	}
}

func TestClientCommitInfoParsesFixture(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/commits/02addad336ba19a654f9c857ede546331be7b631",
		githubtest.Fixture(t, "github_child.json"))
	c := NewGitHubClient("", srv.URL)

	got, err := c.commitInfo(t.Context(), "org/repo", "02addad336ba19a654f9c857ede546331be7b631")
	require.NoError(t, err)
	assert.Equal(t, "Diana Clarke", got.AuthorName)
	require.NotNil(t, got.Parent)
	assert.Equal(t, "4beb514d071c9beec69b8917b5265e77ade22fb3", *got.Parent)
	assert.True(t, got.Timestamp.Equal(time.Date(2021, 2, 25, 1, 2, 51, 0, time.UTC)))
	// First line only, and the legacy 240-char truncation.
	assert.Equal(t, "ARROW-11771: [Developer][Archery] Move benchmark tests (so CI runs them)", got.Message)
	require.NotNil(t, got.AuthorLogin)
	assert.Equal(t, "dianaclarke", *got.AuthorLogin)
	require.NotNil(t, got.AuthorAvatar)
}

func TestClientCommitInfoNullAuthor(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/commits/sha1", githubtest.Fixture(t, "github_commit_no_author.json"))
	c := NewGitHubClient("", srv.URL)

	got, err := c.commitInfo(t.Context(), "org/repo", "sha1")
	require.NoError(t, err)
	assert.Nil(t, got.AuthorLogin, "top-level author is JSON null in this fixture")
	assert.Nil(t, got.AuthorAvatar)
	assert.NotEmpty(t, got.AuthorName, "commit.author.name is still present")
}

// A rebase or squash merge keeps the date a commit was written.
func TestCommitTimeIsWhenItLanded(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/commits/s", []byte(`{"sha":"s","commit":{
		"author":{"name":"a","date":"2026-03-07T09:00:00Z"},"committer":{"date":"2026-03-10T14:00:00+02:00"},"message":"m"},"parents":[]}`))

	got, err := NewGitHubClient("", srv.URL).commitInfo(t.Context(), "org/repo", "s")

	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC), got.Timestamp)
}

func TestClientMessageTruncatedTo240Runes(t *testing.T) {
	long := strings.Repeat("ä", 300) // multibyte: truncation must count runes
	body := fmt.Sprintf(`{"sha":"s","commit":{"author":{"name":"a","date":"2021-01-01T00:00:00Z"},"committer":{"date":"2021-01-01T00:00:00Z"},"message":%q},"author":null,"parents":[]}`, long+"\nsecond line")
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/commits/s", []byte(body))
	c := NewGitHubClient("", srv.URL)

	got, err := c.commitInfo(t.Context(), "org/repo", "s")
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("ä", 240), got.Message)
	assert.Nil(t, got.Parent, "no parents -> nil parent")
}

func TestClientDefaultBranch(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo", []byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	srv.HandleJSON("/repos/fork/repo", []byte(`{"fork":true,"owner":{"login":"fork"},"default_branch":"main","source":{"owner":{"login":"upstream"},"default_branch":"trunk"}}`))
	c := NewGitHubClient("", srv.URL)

	b, err := c.defaultBranch(t.Context(), "org/repo")
	require.NoError(t, err)
	assert.Equal(t, "org:main", b)

	b, err = c.defaultBranch(t.Context(), "fork/repo")
	require.NoError(t, err)
	assert.Equal(t, "fork:main", b, "a fork has its own default branch")
}

func TestClientPRBranchAndMergeBase(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/pulls/7", []byte(`{"head":{"label":"someuser:feature"}}`))
	srv.HandleJSON("/repos/org/repo/compare/org:main...abc", []byte(`{"merge_base_commit":{"sha":"forkpoint"}}`))
	c := NewGitHubClient("", srv.URL)

	b, err := c.prBranch(t.Context(), "org/repo", 7)
	require.NoError(t, err)
	assert.Equal(t, "someuser:feature", b)

	fp, err := c.mergeBase(t.Context(), "org/repo", "org:main", "abc")
	require.NoError(t, err)
	assert.Equal(t, "forkpoint", fp)
}

func TestClientRetriesOn5xx(t *testing.T) {
	srv := githubtest.NewServer(t)
	var calls int
	srv.Mux.HandleFunc("/repos/org/repo", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	})
	c := NewGitHubClient("", srv.URL)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, err := c.defaultBranch(ctx, "org/repo")
	require.NoError(t, err)
	assert.Equal(t, "org:main", b)
	assert.Equal(t, 2, calls)
}

func TestClientPermanentErrorNoRetry(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleStatus("/repos/org/repo/commits/gone", http.StatusNotFound)
	c := NewGitHubClient("", srv.URL)

	_, err := c.commitInfo(t.Context(), "org/repo", "gone")
	require.Error(t, err)
	assert.Len(t, srv.Requests(), 1, "404 is permanent, no retry")
}

func TestClientRefreshesTokenSourceOnceAfterUnauthorized(t *testing.T) {
	var authorizations []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		if len(authorizations) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	}))
	t.Cleanup(server.Close)

	source := &renewableTestTokenSource{token: "expired"}
	client := NewGitHubClientWithTokenSource(source, server.URL)
	branch, err := client.defaultBranch(t.Context(), "org/repo")

	require.NoError(t, err)
	assert.Equal(t, "org:main", branch)
	assert.Equal(t, []string{"Bearer expired", "Bearer fresh"}, authorizations)
}

func TestClientStopsAfterSecondUnauthorizedFromTokenSource(t *testing.T) {
	var authorizations []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	source := &renewableTestTokenSource{token: "expired"}
	client := NewGitHubClientWithTokenSource(source, server.URL)
	_, err := client.defaultBranch(t.Context(), "org/repo")

	require.Error(t, err)
	assert.Equal(t, []string{"Bearer expired", "Bearer fresh"}, authorizations)
}

func TestClientConcurrentUnauthorizedResponsesDoNotEvictRefreshedToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	privateKey := string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))

	var exchanges atomic.Int32
	var oldRequests atomic.Int32
	bothOldRequestsArrived := make(chan struct{})
	refreshedTokenMinted := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			exchange := exchanges.Add(1)
			if exchange == 2 {
				close(refreshedTokenMinted)
			}
			_, _ = fmt.Fprintf(w, `{"token":"token-%d","expires_at":"2030-08-26T14:00:00Z"}`, exchange)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo":
			switch r.Header.Get("Authorization") {
			case "Bearer token-1":
				request := oldRequests.Add(1)
				if request == 2 {
					close(bothOldRequestsArrived)
				}
				if request == 1 {
					<-bothOldRequestsArrived
				} else {
					<-refreshedTokenMinted
				}
				w.WriteHeader(http.StatusUnauthorized)
			default:
				_, _ = w.Write([]byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	source, err := githubapi.NewAppTokenSource(githubapi.AppTokenSourceConfig{
		AppID:          "12345",
		InstallationID: 42,
		AppPrivateKey:  privateKey,
		BaseURL:        server.URL,
		HTTPClient:     server.Client(),
	})
	require.NoError(t, err)
	client := NewGitHubClientWithTokenSource(source, server.URL)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, branchErr := client.defaultBranch(ctx, "org/repo")
			errs <- branchErr
		})
	}
	wg.Wait()
	close(errs)
	for branchErr := range errs {
		require.NoError(t, branchErr)
	}
	assert.Equal(t, int32(2), exchanges.Load())
}

func TestClientBudgetExceeded(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleStatus("/repos/org/repo", http.StatusBadGateway) // always retryable
	c := NewGitHubClient("", srv.URL)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond) //nolint:kennlint // deadlinetest: the deadline is the expected result; the fake always returns 502, so only the context ends the retries
	defer cancel()
	_, err := c.defaultBranch(ctx, "org/repo")
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestClientUsesNextTokenWhenOneIsRefusedOrExhausted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		header http.Header
	}{
		{name: "expired token", status: http.StatusUnauthorized},
		{name: "quota spent, 403", status: http.StatusForbidden, header: http.Header{"X-Ratelimit-Remaining": {"0"}}},
		{name: "quota spent, 429", status: http.StatusTooManyRequests, header: http.Header{"X-Ratelimit-Remaining": {"0"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := githubtest.NewServer(t)
			var seen []string
			srv.Mux.HandleFunc("/repos/org/repo", func(w http.ResponseWriter, r *http.Request) {
				auth := r.Header.Get("Authorization")
				seen = append(seen, auth)
				if auth == "Bearer ghp_aaaaaa" {
					maps.Copy(w.Header(), tc.header)
					w.WriteHeader(tc.status)
					return
				}
				_, _ = w.Write([]byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
			})
			c := NewGitHubClient("ghp_aaaaaa,ghp_bbbbbb", srv.URL)

			for range 2 {
				b, err := c.defaultBranch(t.Context(), "org/repo")
				require.NoError(t, err)
				assert.Equal(t, "org:main", b)
			}
			assert.Equal(t, []string{"Bearer ghp_aaaaaa", "Bearer ghp_bbbbbb", "Bearer ghp_bbbbbb"}, seen,
				"later requests stay on the token that works")
		})
	}
}

// GitHub counts REST requests and GraphQL queries apart. The tokens of a pool can
// see different repositories, so a spent quota must not move the other kind.
func TestClientKeepsTheTokenOfRequestsWhoseQuotaIsNotSpent(t *testing.T) {
	const first, second = "Bearer ghp_aaaaaa", "Bearer ghp_bbbbbb"
	for _, spent := range []string{"query", "lookup"} {
		t.Run(spent, func(t *testing.T) {
			srv := githubtest.NewServer(t)
			seen := map[string][]string{}
			answer := func(kind string, status int, body string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					auth := r.Header.Get("Authorization")
					seen[kind] = append(seen[kind], auth)
					if kind == spent && auth == first {
						w.Header().Set("X-Ratelimit-Remaining", "0")
						w.WriteHeader(status)
						_, _ = w.Write([]byte(`{"errors":[{"type":"RATE_LIMIT"}]}`))
						return
					}
					_, _ = w.Write([]byte(body))
				}
			}
			srv.Mux.HandleFunc("POST /graphql", answer("query", http.StatusOK, `{"data":{"repository":{"isPrivate":false}}}`))
			srv.Mux.HandleFunc("/repos/org/repo", answer("lookup", http.StatusForbidden, `{"owner":{"login":"org"},"default_branch":"main"}`))
			c := NewGitHubClient("ghp_aaaaaa,ghp_bbbbbb", srv.URL)

			for range 2 {
				_, err := c.versionTags(t.Context(), "org/repo")
				require.NoError(t, err)
				_, err = c.defaultBranch(t.Context(), "org/repo")
				require.NoError(t, err)
			}
			want := map[string][]string{"query": {first, first}, "lookup": {first, first}}
			want[spent] = []string{first, second, second}
			assert.Equal(t, want, seen)
		})
	}
}

func TestClientReportsRefusalWhenEveryTokenIsRefused(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleStatus("/repos/org/repo", http.StatusUnauthorized)
	c := NewGitHubClient("ghp_aaaaaa,ghp_bbbbbb", srv.URL)

	_, err := c.defaultBranch(t.Context(), "org/repo")
	require.ErrorIs(t, err, errUnauthorized)
	assert.LessOrEqual(t, len(srv.Requests()), 3)
}

func TestClientConcurrentRefusalsKeepTheWorkingToken(t *testing.T) {
	srv := githubtest.NewServer(t)
	bothRefused := make(chan struct{})
	var refused atomic.Int32
	srv.Mux.HandleFunc("/repos/org/repo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer ghp_aaaaaa" {
			if refused.Add(1) == 2 {
				close(bothRefused)
			}
			<-bothRefused
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	})
	c := NewGitHubClient("ghp_aaaaaa,ghp_bbbbbb", srv.URL)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := c.defaultBranch(t.Context(), "org/repo")
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Equal(t, int32(2), refused.Load(), "neither request goes back to the refused token")
}

func TestClientQuotaExhaustedAcrossPoolFails(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.Mux.HandleFunc("/repos/org/repo", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-ratelimit-remaining", "0")
		w.WriteHeader(http.StatusForbidden)
	})
	c := NewGitHubClient("ghp_aaaaaa,ghp_bbbbbb", srv.URL)

	_, err := c.defaultBranch(t.Context(), "org/repo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota")
	// pool size 2: initial try + one try per rotation, capped like legacy
	// (rotations <= pool size), so at most 3 requests.
	assert.LessOrEqual(t, len(srv.Requests()), 3)
}
