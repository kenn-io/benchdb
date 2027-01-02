package commit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/commit/githubtest"
)

// tagPage is one page of GitHub's answer. more names the cursor of the next one.
func tagPage(private bool, more string, nodes ...string) string {
	list := ""
	for i, node := range nodes {
		if i > 0 {
			list += ","
		}
		list += node
	}
	return fmt.Sprintf(`{"data":{"repository":{"isPrivate":%t,"refs":{"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}}}`,
		private, more != "", more, list)
}

func lightTag(name, sha, at string) string {
	return fmt.Sprintf(`{"name":%q,"target":{"oid":%q,"committedDate":%q}}`, name, sha, at)
}

func releaseProvider(t *testing.T, answer http.HandlerFunc) (*commit.GitHubProvider, *githubtest.Server) {
	t.Helper()
	srv := githubtest.NewServer(t)
	srv.Mux.HandleFunc("POST /graphql", answer)
	return commit.NewGitHubProvider(commit.NewGitHubClient("token-1", srv.URL), 5*time.Second, nil), srv
}

func TestReleasesAreTheVersionTagsOfEveryPage(t *testing.T) {
	provider, _ := releaseProvider(t, func(w http.ResponseWriter, r *http.Request) {
		var query struct{ Variables map[string]string }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&query))
		assert.Equal(t, "org", query.Variables["owner"])
		assert.Equal(t, "repo", query.Variables["name"])
		if query.Variables["after"] == "" {
			_, _ = fmt.Fprint(w, tagPage(false, "page-2",
				`{"name":"v2.0.0","target":{"target":{"oid":"c3","committedDate":"2026-03-01T12:00:00+02:00"}}}`, // annotated
				lightTag("v2.0.0-rc1", "c2", "2026-02-01T00:00:00Z"),
				lightTag("nightly", "c2", "2026-02-01T00:00:00Z"),
				`{"name":"v1.9.9","target":{}}`)) // a tag of a file
			return
		}
		assert.Equal(t, "page-2", query.Variables["after"])
		_, _ = fmt.Fprint(w, tagPage(false, "", lightTag("1.0", "c1", "2026-01-01T00:00:00Z")))
	})
	releases, err := provider.Releases(t.Context(), "git@github.com:org/repo")
	require.NoError(t, err)
	assert.Equal(t, []commit.Release{
		{Version: "v2.0.0", Sha: "c3", CommittedAt: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)},
		{Version: "1.0", Sha: "c1", CommittedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	}, releases)
}

func TestReleasesOfAPrivateRepositoryNeedTheOperatorsConsent(t *testing.T) {
	answer := func(w http.ResponseWriter, r *http.Request) {
		var query struct{ Query string }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&query))
		assert.Contains(t, query.Query, "isPrivate", "GitHub answers only what it is asked")
		_, _ = fmt.Fprint(w, tagPage(true, "", lightTag("v1.0", "secret", "2026-01-01T00:00:00Z")))
	}
	provider, srv := releaseProvider(t, answer)
	releases, err := provider.Releases(t.Context(), "https://github.com/org/repo")
	require.NoError(t, err)
	assert.Empty(t, releases)

	client := commit.NewGitHubClient("token-1", srv.URL)
	require.NoError(t, client.AllowPrivateRepositories("Org/Repo"))
	releases, err = commit.NewGitHubProvider(client, 5*time.Second, nil).Releases(t.Context(), "https://github.com/org/repo")
	require.NoError(t, err)
	assert.Len(t, releases, 1)

	releases, err = provider.Releases(t.Context(), "https://gitlab.com/org/other")
	require.NoError(t, err)
	assert.Empty(t, releases)
	assert.Len(t, srv.Requests(), 2, "GitHub is not asked about other hosts")
}

func TestReleasesAreReadAgainAfterAWhileAndSurviveAFailure(t *testing.T) {
	var fail atomic.Bool
	var version atomic.Value
	version.Store("v1.0")
	provider, srv := releaseProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			_, _ = fmt.Fprint(w, `{"data":null,"errors":[{"type":"INTERNAL","message":"something went wrong"}]}`)
			return
		}
		_, _ = fmt.Fprint(w, tagPage(false, "", lightTag(version.Load().(string), "c1", "2026-01-01T00:00:00Z")))
	})
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	provider.SetClock(func() time.Time { return now })
	list := func(repository string) ([]string, error) {
		releases, err := provider.Releases(t.Context(), "https://github.com/"+repository)
		var versions []string
		for _, release := range releases {
			versions = append(versions, release.Version)
		}
		return versions, err
	}
	expect := func(version string, requests int) {
		t.Helper()
		found, err := list("org/repo")
		require.NoError(t, err)
		assert.Equal(t, []string{version}, found)
		assert.Len(t, srv.Requests(), requests)
	}
	expect("v1.0", 1)
	version.Store("v1.1")
	now = now.Add(9 * time.Minute)
	expect("v1.0", 1)
	fail.Store(true)
	now = now.Add(2 * time.Minute)
	expect("v1.0", 2) // the last list stays
	expect("v1.0", 2)

	_, err := list("org/other")
	require.ErrorContains(t, err, "something went wrong")
	_, err = list("org/other")
	require.Error(t, err)
	assert.Len(t, srv.Requests(), 3, "a failure is not repeated at once")
	fail.Store(false)
	now = now.Add(time.Minute)
	expect("v1.1", 4)
	found, err := list("org/other")
	require.NoError(t, err)
	assert.Equal(t, []string{"v1.1"}, found)
}

func TestReleasesDoNotHoldAReaderWhoLeft(t *testing.T) {
	asked, answer := make(chan struct{}), make(chan struct{})
	srv := githubtest.NewServer(t)
	srv.Mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		close(asked)
		<-answer
		_, _ = fmt.Fprint(w, tagPage(false, "", lightTag("v1.0", "c1", "2026-01-01T00:00:00Z")))
	})
	provider := commit.NewGitHubProvider(commit.NewGitHubClient("token-1", srv.URL), time.Hour, nil)
	first := make(chan []commit.Release)
	go func() {
		releases, err := provider.Releases(t.Context(), "https://github.com/org/repo")
		assert.NoError(t, err)
		first <- releases
	}()
	<-asked
	left, leave := context.WithCancel(t.Context())
	leave()
	_, err := provider.Releases(left, "https://github.com/org/repo")
	require.ErrorIs(t, err, context.Canceled)
	close(answer)
	assert.Len(t, <-first, 1)
}

func TestReleasesUseTheNextTokenWhenOneHasNoQuotaLeft(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.Mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer spent-token" {
			w.Header().Set("X-RateLimit-Remaining", "0")
			_, _ = fmt.Fprint(w, `{"errors":[{"type":"RATE_LIMIT","message":"API rate limit already exceeded"}]}`)
			return
		}
		assert.Equal(t, "Bearer good-token", r.Header.Get("Authorization"))
		_, _ = fmt.Fprint(w, tagPage(false, "", lightTag("v1.0", "c1", "2026-01-01T00:00:00Z")))
	})
	list := func(tokens string) (int, error) {
		releases, err := commit.NewGitHubProvider(commit.NewGitHubClient(tokens, srv.URL), 5*time.Second, nil).Releases(t.Context(), "https://github.com/org/repo")
		return len(releases), err
	}
	found, err := list("spent-token,good-token")
	require.NoError(t, err)
	assert.Equal(t, 1, found)
	_, err = list("spent-token")
	require.ErrorContains(t, err, "quota exhausted")
}
