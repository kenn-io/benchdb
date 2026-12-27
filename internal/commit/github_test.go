package commit_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/commit/githubtest"
)

var _ commit.Provider = (*commit.GitHubProvider)(nil)

const childSha = "02addad336ba19a654f9c857ede546331be7b631"

// enqueueRecorder captures backfill enqueues.
type enqueueRecorder struct{ jobs []commit.BackfillJob }

func (r *enqueueRecorder) Enqueue(j commit.BackfillJob) { r.jobs = append(r.jobs, j) }

func newProvider(t *testing.T, srv *githubtest.Server, rec commit.BackfillEnqueuer) *commit.GitHubProvider {
	t.Helper()
	return commit.NewGitHubProvider(commit.NewGitHubClient("", srv.URL), 5*time.Second, rec)
}

// fakeRepo wires the happy-path endpoints: commit metadata, repo (default
// branch org:main), and a compare result whose merge base is the sha itself
// (i.e. the commit is on the default branch).
func fakeRepo(t *testing.T, srv *githubtest.Server) {
	t.Helper()
	srv.HandleJSON("/repos/org/repo/commits/"+childSha, githubtest.Fixture(t, "github_child.json"))
	srv.HandleJSON("/repos/org/repo", []byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	srv.HandleJSON("/repos/org/repo/compare/org:main..."+childSha,
		[]byte(`{"merge_base_commit":{"sha":"`+childSha+`"}}`))
}

func TestGitHubProviderEnrichesDefaultBranchCommit(t *testing.T) {
	srv := githubtest.NewServer(t)
	fakeRepo(t, srv)
	rec := &enqueueRecorder{}
	p := newProvider(t, srv, rec)

	info, err := p.Resolve(t.Context(), commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo/",
	})
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, childSha, info.Sha)
	assert.Equal(t, "https://github.com/org/repo", info.Repository, "normalized")
	assert.Equal(t, "Diana Clarke", info.AuthorName)
	require.NotNil(t, info.Branch)
	assert.Equal(t, "org:main", *info.Branch)
	require.NotNil(t, info.ForkPointSha)
	assert.Equal(t, childSha, *info.ForkPointSha)
	require.NotNil(t, info.Timestamp)
	assert.True(t, info.Timestamp.Equal(time.Date(2021, 2, 25, 1, 2, 51, 0, time.UTC)))

	// Default-branch commit with a timestamp: backfill enqueued.
	require.Len(t, rec.jobs, 1)
	assert.Equal(t, "https://github.com/org/repo", rec.jobs[0].RepoURL)
	assert.Equal(t, "org/repo", rec.jobs[0].Spec)
	assert.Equal(t, "org:main", rec.jobs[0].DefaultBranch)
	assert.Equal(t, "4beb514d071c9beec69b8917b5265e77ade22fb3", rec.jobs[0].From, "the commit itself is stored by the caller")
}

func TestGitHubProviderEnrichReturnsBackfillJobWithoutCountingUnknown(t *testing.T) {
	srv := githubtest.NewServer(t)
	fakeRepo(t, srv)
	p := newProvider(t, srv, nil)

	info, job, err := p.Enrich(t.Context(), commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo/",
	})
	require.NoError(t, err)
	require.NotNil(t, info)
	require.NotNil(t, job)
	assert.Equal(t, childSha, info.Sha)
	assert.Equal(t, "https://github.com/org/repo", info.Repository)
	assert.Equal(t, "org/repo", job.Spec)
	assert.Equal(t, int64(0), p.UnknownCommitCount())
}

func TestGitHubProviderEnrichUnsupportedRepositoryIsTyped(t *testing.T) {
	srv := githubtest.NewServer(t)
	p := newProvider(t, srv, nil)

	info, job, err := p.Enrich(t.Context(), commit.Request{
		Commit: "abc", Repository: "https://gitlab.com/org/repo",
	})
	require.ErrorIs(t, err, commit.ErrUnsupportedRepository)
	assert.Nil(t, info)
	assert.Nil(t, job)
	assert.Empty(t, srv.Requests())
	assert.Equal(t, int64(0), p.UnknownCommitCount(), "Enrich does not degrade/count")
}

func TestGitHubProviderExplicitBranchSkipsPRLookup(t *testing.T) {
	srv := githubtest.NewServer(t)
	fakeRepo(t, srv)
	rec := &enqueueRecorder{}
	p := newProvider(t, srv, rec)

	pr := 7
	info, err := p.Resolve(t.Context(), commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo",
		Branch: "org:feature", PRNumber: &pr,
	})
	require.NoError(t, err)
	require.NotNil(t, info.Branch)
	assert.Equal(t, "org:feature", *info.Branch, "explicit branch beats pr_number")
	for _, r := range srv.Requests() {
		assert.NotContains(t, r, "/pulls/", "explicit branch must not trigger a PR lookup")
	}
	// merge base == sha here, so this still looks like a default-branch
	// commit and enqueues; the branch label alone does not gate backfill.
	assert.Len(t, rec.jobs, 1)
}

func TestGitHubProviderPRNumberResolvesBranch(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/commits/"+childSha, githubtest.Fixture(t, "github_child.json"))
	srv.HandleJSON("/repos/org/repo", []byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
	srv.HandleJSON("/repos/org/repo/pulls/7", []byte(`{"head":{"label":"someuser:feature"}}`))
	srv.HandleJSON("/repos/org/repo/compare/org:main..."+childSha,
		[]byte(`{"merge_base_commit":{"sha":"otherforkpoint"}}`))
	rec := &enqueueRecorder{}
	p := newProvider(t, srv, rec)

	pr := 7
	info, err := p.Resolve(t.Context(), commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo", PRNumber: &pr,
	})
	require.NoError(t, err)
	require.NotNil(t, info.Branch)
	assert.Equal(t, "someuser:feature", *info.Branch)
	require.NotNil(t, info.ForkPointSha)
	assert.Equal(t, "otherforkpoint", *info.ForkPointSha)
	require.Len(t, rec.jobs, 1)
	assert.Equal(t, "otherforkpoint", rec.jobs[0].From, "a pull request needs the default branch up to its fork point")
}

func TestGitHubProviderKeepsCommitWhenPullRequestLookupFails(t *testing.T) {
	for name, handle := range map[string]http.HandlerFunc{
		"unknown pull request": http.NotFound,
		"missing permission": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := githubtest.NewServer(t)
			srv.HandleJSON("/repos/org/repo/commits/"+childSha, githubtest.Fixture(t, "github_child.json"))
			srv.HandleJSON("/repos/org/repo", []byte(`{"fork":false,"owner":{"login":"org"},"default_branch":"main"}`))
			srv.HandleJSON("/repos/org/repo/compare/org:main..."+childSha,
				[]byte(`{"merge_base_commit":{"sha":"otherforkpoint"}}`))
			var lookups atomic.Int32
			srv.Mux.HandleFunc("/repos/org/repo/pulls/7", func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				handle(w, r)
			})
			p := newProvider(t, srv, nil)

			info, err := p.Resolve(t.Context(), commit.Request{
				Commit: childSha, Repository: "https://github.com/org/repo", PRNumber: new(7),
			})

			require.NoError(t, err)
			assert.Equal(t, "Diana Clarke", info.AuthorName)
			require.NotNil(t, info.ForkPointSha)
			assert.Equal(t, "otherforkpoint", *info.ForkPointSha)
			assert.Nil(t, info.Branch, "the branch name is unknown, not the default branch")
			assert.Equal(t, int32(1), lookups.Load(), "neither answer is worth a retry")
			assert.Zero(t, p.UnknownCommitCount())
		})
	}
}

func TestGitHubProviderDegradesToUnknownOnAPIError(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleStatus("/repos/org/repo/commits/"+childSha, http.StatusNotFound)
	rec := &enqueueRecorder{}
	p := newProvider(t, srv, rec)

	info, err := p.Resolve(t.Context(), commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo",
	})
	require.NoError(t, err, "degradation must not surface an error; the result must persist")
	require.NotNil(t, info)
	assert.Equal(t, childSha, info.Sha)
	assert.Equal(t, "https://github.com/org/repo", info.Repository)
	assert.Empty(t, info.Message)
	assert.Empty(t, info.AuthorName)
	assert.Nil(t, info.Timestamp)
	assert.Nil(t, info.Branch)
	assert.Nil(t, info.ForkPointSha)
	assert.Nil(t, info.Parent)
	assert.Equal(t, int64(1), p.UnknownCommitCount())
	assert.Empty(t, rec.jobs, "unknown commits never enqueue backfill")
}

func TestGitHubProviderDegradesOnBranchResolutionError(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.HandleJSON("/repos/org/repo/commits/"+childSha, githubtest.Fixture(t, "github_child.json"))
	srv.HandleStatus("/repos/org/repo", http.StatusNotFound) // default-branch lookup fails
	p := newProvider(t, srv, nil)

	info, err := p.Resolve(t.Context(), commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo",
	})
	require.NoError(t, err)
	assert.Nil(t, info.Timestamp, "degradation discards the partial metadata (legacy parity)")
	assert.Equal(t, int64(1), p.UnknownCommitCount())
}

func TestGitHubProviderNonGitHubRepoDegradesWithoutAPICall(t *testing.T) {
	srv := githubtest.NewServer(t)
	p := newProvider(t, srv, nil)

	// Lookalike URLs must not pass the host check: only the real
	// https://github.com/ prefix may trigger API calls.
	repos := []string{
		"https://gitlab.com/org/repo",
		"https://evil.example/github.com/org/repo",
		"https://foo.github.com/org/repo",
		"github.com/org/repo",
	}
	for _, repo := range repos {
		info, err := p.Resolve(t.Context(), commit.Request{
			Commit: "abc", Repository: repo,
		})
		require.NoError(t, err, "repo %q", repo)
		require.NotNil(t, info, "repo %q", repo)
		assert.Equal(t, repo, info.Repository, "repo %q", repo)
		assert.Empty(t, info.AuthorName, "repo %q", repo)
	}
	assert.Empty(t, srv.Requests(), "no GitHub API call for any non-GitHub URL")
	assert.Equal(t, int64(len(repos)), p.UnknownCommitCount())
}

func TestGitHubProviderSkipsUnlistedPrivateRepository(t *testing.T) {
	const url = "https://github.com/Org/Repo"
	for _, tc := range []struct {
		name, listed, author string
		jobs                 int
	}{
		{name: "unlisted", listed: "org/other"},
		{name: "listed", listed: "org/other, org/repo", author: "Diana Clarke", jobs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := githubtest.NewServer(t)
			srv.HandleJSON("/repos/Org/Repo/commits/"+childSha, githubtest.Fixture(t, "github_child.json"))
			srv.HandleJSON("/repos/Org/Repo", []byte(`{"private":true,"owner":{"login":"org"},"default_branch":"main"}`))
			srv.HandleJSON("/repos/Org/Repo/compare/org:main..."+childSha,
				[]byte(`{"merge_base_commit":{"sha":"`+childSha+`"}}`))
			client := commit.NewGitHubClient("", srv.URL)
			require.NoError(t, client.AllowPrivateRepositories(tc.listed))
			rec := &enqueueRecorder{}

			info, err := commit.NewGitHubProvider(client, 5*time.Second, rec).
				Resolve(t.Context(), commit.Request{Commit: childSha, Repository: url})

			require.NoError(t, err)
			assert.Equal(t, childSha, info.Sha, "the result still gets a commit row")
			assert.Equal(t, tc.author, info.AuthorName)
			assert.Len(t, rec.jobs, tc.jobs)
		})
	}
}

func TestGitHubProviderSendsOnlyRepositoriesAndSHAs(t *testing.T) {
	srv := githubtest.NewServer(t)
	p := newProvider(t, srv, nil)
	const repo = "https://github.com/org/repo"
	for _, req := range []commit.Request{
		{Commit: childSha, Repository: repo + "/../../user"},
		{Commit: childSha, Repository: repo + "?ref=x"},
		{Commit: childSha, Repository: "https://github.com/org/.."},
		{Commit: childSha, Repository: "https://github.com/org"},
		{Commit: "main", Repository: repo},
		{Commit: childSha + "/../../pulls", Repository: repo},
	} {
		info, err := p.Resolve(t.Context(), req)
		require.NoError(t, err)
		assert.Nil(t, info.Timestamp, "%+v", req)
	}
	assert.Empty(t, srv.Requests())
}

func TestGitHubProviderBudgetDegrades(t *testing.T) {
	srv := githubtest.NewServer(t)
	srv.Mux.HandleFunc("/repos/org/repo/commits/"+childSha, func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	p := commit.NewGitHubProvider(commit.NewGitHubClient("", srv.URL), time.Second, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	info, err := p.Resolve(ctx, commit.Request{
		Commit: childSha, Repository: "https://github.com/org/repo",
	})
	require.NoError(t, err)
	require.Contains(t, srv.Requests(), "GET /repos/org/repo/commits/"+childSha, "Resolve did not reach the GitHub handler")
	assert.Nil(t, info.Timestamp, "budget blown -> unknown commit")
	require.NoError(t, ctx.Err(), "Resolve must respect the budget, not the caller deadline")
}

func TestGitHubProviderNoCommitYieldsNil(t *testing.T) {
	srv := githubtest.NewServer(t)
	p := newProvider(t, srv, nil)
	info, err := p.Resolve(t.Context(), commit.Request{Repository: "https://github.com/org/repo"})
	require.NoError(t, err)
	assert.Nil(t, info)
}

func TestHasUsableGitHubToken(t *testing.T) {
	assert.False(t, commit.HasUsableGitHubToken(""))
	assert.False(t, commit.HasUsableGitHubToken("x, bad"))
	assert.True(t, commit.HasUsableGitHubToken("abcde"))
	assert.Equal(t, "abcde", commit.FirstUsableGitHubToken("x, abcde, fghij"))
	assert.Empty(t, commit.FirstUsableGitHubToken("x, bad"))
}
