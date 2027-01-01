package commit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/commit/githubtest"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/storage"
)

const repoURL = "https://github.com/org/repo"

type blockingBackfillStore struct{}

func (blockingBackfillStore) FirstMissingAncestor(ctx context.Context, _, _ string, _ int32) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func (blockingBackfillStore) UpsertDefaultBranchCommit(context.Context, storage.InsertCommitParams) (string, error) {
	return "", nil
}

type recordingBackfillStore struct {
	calls []string
}

func (s *recordingBackfillStore) FirstMissingAncestor(ctx context.Context, _, _ string, _ int32) (string, error) {
	s.calls = append(s.calls, "FirstMissingAncestor")
	return "", ctx.Err()
}

func (s *recordingBackfillStore) UpsertDefaultBranchCommit(ctx context.Context, _ storage.InsertCommitParams) (string, error) {
	s.calls = append(s.calls, "UpsertDefaultBranchCommit")
	return "", ctx.Err()
}

// serveHistory answers the commits list of a linear history c1 (the root) to
// cN. Each commit was written before its parent, as after a rebase, so only
// parents give the order. The author name is longer than the database allows. The
// handler asks fail about the requested sha first, when it is set.
func serveHistory(t *testing.T, srv *githubtest.Server, n int, fail func(sha string) bool) {
	t.Helper()
	srv.Mux.HandleFunc("/repos/org/repo/commits", func(w http.ResponseWriter, r *http.Request) {
		if fail != nil && fail(r.URL.Query().Get("sha")) {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		var head int
		_, err := fmt.Sscanf(query.Get("sha"), "c%d", &head)
		assert.NoError(t, err)
		page, err := strconv.Atoi(query.Get("page"))
		assert.NoError(t, err)
		size, err := strconv.Atoi(query.Get("per_page"))
		assert.NoError(t, err)
		list := []map[string]any{}
		for i := head - (page-1)*size; i > 0 && len(list) < size; i-- {
			parents := []any{}
			if i > 1 {
				parents = append(parents, map[string]any{"sha": fmt.Sprintf("c%d", i-1)})
			}
			list = append(list, map[string]any{
				"sha": fmt.Sprintf("c%d", i),
				"commit": map[string]any{
					"author":    map[string]any{"name": strings.Repeat("ü", 150), "date": historyDate(n - i).Format(time.RFC3339)},
					"committer": map[string]any{"date": historyDate(n - i).Format(time.RFC3339)},
					"message":   "msg",
				},
				"parents": parents,
			})
		}
		assert.NoError(t, json.NewEncoder(w).Encode(list))
	})
}

func historyDate(day int) time.Time {
	return time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, day)
}

func storeCommits(t *testing.T, store *db.Store, ctx context.Context, numbers ...int) {
	t.Helper()
	for _, i := range numbers {
		sha := fmt.Sprintf("c%d", i)
		p := storage.InsertCommitParams{
			Sha: sha, Repository: repoURL, Branch: new("org:main"), Timestamp: new(historyDate(i)), ForkPointSha: &sha,
		}
		if i > 1 {
			p.Parent = new(fmt.Sprintf("c%d", i-1))
		}
		_, err := store.GetOrCreateCommit(ctx, p)
		require.NoError(t, err)
	}
}

func storedCommits(t *testing.T, store *db.Store, ctx context.Context, n int) []int {
	t.Helper()
	var stored []int
	for i := 1; i <= n; i++ {
		_, err := store.GetCommitID(ctx, fmt.Sprintf("c%d", i), repoURL)
		if err == nil {
			stored = append(stored, i)
		} else {
			require.ErrorIs(t, err, storage.ErrNotFound)
		}
	}
	return stored
}

func backfillFrom(sha string) commit.BackfillJob {
	return commit.BackfillJob{RepoURL: repoURL, Spec: "org/repo", DefaultBranch: "org:main", From: sha}
}

func drain(t *testing.T, b *commit.Backfiller) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.False(t, b.Shutdown(ctx))
}

func TestBackfillerShutdownReportsNoTimeoutWhenDrained(t *testing.T) {
	b := commit.NewBackfiller(commit.NewGitHubClient("", ""), blockingBackfillStore{})

	shutdownCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	timedOut := b.Shutdown(shutdownCtx)

	assert.False(t, timedOut)
}

func TestBackfillerShutdownReportsTimeoutBranch(t *testing.T) {
	b := commit.NewBackfiller(commit.NewGitHubClient("", ""), blockingBackfillStore{})
	b.Enqueue(backfillFrom("c1"))

	shutdownCtx, cancel := context.WithTimeout(t.Context(), time.Millisecond) //nolint:kennlint // deadlinetest: the deadline is the expected result; blockingBackfillStore holds the job until its context ends
	defer cancel()
	timedOut := b.Shutdown(shutdownCtx)

	assert.True(t, timedOut)
}

func TestBackfillerFillsTheGapUpToStoredHistory(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := githubtest.NewServer(t)
	serveHistory(t, srv, 8, nil)
	storeCommits(t, store, ctx, 1, 2, 3)
	// A pull request result without a number is filed under main's name. It must
	// not hide the commits before it.
	_, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
		Sha: "pull", Repository: repoURL, Branch: new("org:main"), Parent: new("c7"),
		Timestamp: new(historyDate(100)), ForkPointSha: new("c7"),
	})
	require.NoError(t, err)

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	b.SetPageSize(2)
	b.Enqueue(backfillFrom("c7"))
	drain(t, b)

	assert.Equal(t, []int{1, 2, 3, 4, 5, 6, 7}, storedCommits(t, store, ctx, 8), "c8 is newer than the job")
	assert.Equal(t, []string{
		"GET /repos/org/repo/commits?per_page=2&sha=c7&page=1",
		"GET /repos/org/repo/commits?per_page=2&sha=c7&page=2",
	}, srv.Requests(), "the listing stops at stored history")
}

func TestBackfillerStoresWholeHistoryOfANewRepository(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := githubtest.NewServer(t)
	serveHistory(t, srv, 5, nil)

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	b.SetPageSize(2)
	b.Enqueue(backfillFrom("c5"))
	drain(t, b)

	assert.Equal(t, []int{1, 2, 3, 4, 5}, storedCommits(t, store, ctx, 5), "the root commit is part of it")
}

func TestBackfillerFillsAGapLeftByAFailedJob(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := githubtest.NewServer(t)
	var calls atomic.Int32
	serveHistory(t, srv, 9, func(string) bool { return calls.Add(1) == 1 })
	storeCommits(t, store, ctx, 1, 2)

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	storeCommits(t, store, ctx, 6)
	b.Enqueue(backfillFrom("c5")) // GitHub fails, so c3 to c5 stay missing
	storeCommits(t, store, ctx, 7, 8)
	b.Enqueue(backfillFrom("c7")) // a newer result finds the gap behind it
	drain(t, b)

	assert.Equal(t, []int{1, 2, 3, 4, 5, 6, 7, 8}, storedCommits(t, store, ctx, 9))
}

func TestBackfillerAsksGitHubNothingWhenHistoryIsComplete(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := githubtest.NewServer(t)
	storeCommits(t, store, ctx, 1, 2, 3)

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	b.Enqueue(backfillFrom("c3"))
	drain(t, b)

	assert.Empty(t, srv.Requests())
}

func TestBackfillerRunsJobsQueuedBehindOneInFlight(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	release := make(chan struct{})
	srv := githubtest.NewServer(t)
	// The newest job fails, so only the last job can store c3 and c4.
	serveHistory(t, srv, 6, func(sha string) bool { <-release; return sha == "c6" })

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	b.Enqueue(backfillFrom("c2"))
	// While job 1 is in flight: a newer commit, then an out-of-order older one.
	b.Enqueue(backfillFrom("c6"))
	b.Enqueue(backfillFrom("c4"))
	close(release)
	drain(t, b)

	assert.Equal(t, []int{1, 2, 3, 4}, storedCommits(t, store, ctx, 6))
}

func TestBackfillerEnqueueAfterShutdownDropped(t *testing.T) {
	store := &recordingBackfillStore{}
	srv := githubtest.NewServer(t)

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	shutdownCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	b.Shutdown(shutdownCtx)
	b.Enqueue(backfillFrom("c1"))
	b.Shutdown(shutdownCtx)
	assert.Empty(t, store.calls, "post-shutdown enqueues are dropped before accessing the store")
}

func TestBackfillerPromotesOffBranchAncestorOntoDefaultBranch(t *testing.T) {
	pool, ctx := dbtest.NewPool(t)
	store := db.NewStore(pool)
	srv := githubtest.NewServer(t)
	serveHistory(t, srv, 5, nil)
	storeCommits(t, store, ctx, 1, 2)
	// c3 was benchmarked in a merge queue before main fast-forwarded to it.
	_, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
		Sha: "c3", Repository: repoURL, Parent: new("c2"),
		Branch: new("org:gh-readonly-queue/main/pr-1"), Timestamp: new(historyDate(3)),
		ForkPointSha: new("c2"),
	})
	require.NoError(t, err)

	b := commit.NewBackfiller(commit.NewGitHubClient("", srv.URL), store)
	b.SetPageSize(2)
	b.Enqueue(backfillFrom("c4"))
	drain(t, b)

	state, err := store.GetCommitState(ctx, "c3", repoURL)
	require.NoError(t, err)
	require.NotNil(t, state.ForkPointSha)
	assert.Equal(t, "c3", *state.ForkPointSha, "c3 must be promoted onto main")
	assert.Equal(t, []int{1, 2, 3, 4}, storedCommits(t, store, ctx, 5))
}
