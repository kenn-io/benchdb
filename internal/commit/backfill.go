package commit

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.kenn.io/benchdb/internal/storage"
)

// backfillCallTimeout bounds each logical GitHub GET during backfill (legacy's
// per-request retry deadline was 20s, commit.py:848). The job as a whole is
// unbounded — a first-ever backfill of a large repo legitimately pages for a
// while — but every page fetch must conclude.
const backfillCallTimeout = 20 * time.Second

// backfillCheckDepth is how many stored commits in a row count as complete
// history. It bounds the check that each job makes on a long history. A result
// for an older commit starts its own backfill.
const backfillCheckDepth = 10_000

// BackfillStore is the slice of the data layer the backfiller needs; *db.Store
// satisfies it.
type BackfillStore interface {
	FirstMissingAncestor(ctx context.Context, repository, sha string, limit int32) (string, error)
	UpsertDefaultBranchCommit(ctx context.Context, p storage.InsertCommitParams) (string, error)
}

// Backfiller catches up default-branch ancestry asynchronously: one in-flight
// job per repository, with later enqueues for the same repository queued behind
// it. Failures are logged and never affect the
// originating submit. Shutdown drains in-flight and pending work, aborting via
// context cancellation if the drain deadline passes.
type Backfiller struct {
	client   *GitHubClient
	store    BackfillStore
	pageSize int

	//nolint:containedctx // The root context is the worker's lifecycle handle:
	// async backfill goroutines outlive any single Enqueue caller, and Shutdown
	// cancels through it to abort in-flight GitHub calls on drain overrun.
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	state  map[string]*repoState
	closed bool
	wg     sync.WaitGroup
}

type repoState struct {
	running bool
	pending []BackfillJob
}

// NewBackfiller builds a worker over the GitHub client and the data layer.
func NewBackfiller(client *GitHubClient, store BackfillStore) *Backfiller {
	ctx, cancel := context.WithCancel(context.Background())
	return &Backfiller{client: client, store: store, pageSize: 100, ctx: ctx, cancel: cancel, state: make(map[string]*repoState)}
}

// Enqueue implements BackfillEnqueuer. It never blocks: if the repo already
// has a job in flight, the job is queued behind it. Keeping every requested
// start matters for out-of-order repaired default-branch commits; after
// Shutdown, jobs are dropped.
func (b *Backfiller) Enqueue(job BackfillJob) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		slog.Info("backfill: enqueue after shutdown, dropping", "repository", job.RepoURL)
		return
	}
	st := b.state[job.RepoURL]
	if st == nil {
		st = &repoState{}
		b.state[job.RepoURL] = st
	}
	if st.running {
		st.pending = append(st.pending, job)
		return
	}
	st.running = true
	b.wg.Add(1)
	go b.runLoop(job)
}

// Shutdown stops accepting jobs and waits for in-flight (and already-pending)
// work to drain. If ctx expires first, outstanding GitHub calls are cancelled
// and Shutdown waits for the goroutines to observe that. The returned bool is
// true only when Shutdown took that timeout branch.
func (b *Backfiller) Shutdown(ctx context.Context) bool {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()

	timedOut := false
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		timedOut = true
		slog.Warn("backfill: drain deadline passed, aborting in-flight work")
		b.cancel()
		<-done
	}
	b.cancel()
	return timedOut
}

// runLoop runs the job, then any jobs queued while it ran. The repo's state
// entry is removed once it goes idle so the map stays bounded by active repos,
// not by every repo ever seen.
func (b *Backfiller) runLoop(job BackfillJob) {
	defer b.wg.Done()
	for {
		b.runOne(job)
		b.mu.Lock()
		st := b.state[job.RepoURL]
		if len(st.pending) == 0 {
			delete(b.state, job.RepoURL)
			b.mu.Unlock()
			return
		}
		job = st.pending[0]
		copy(st.pending, st.pending[1:])
		st.pending = st.pending[:len(st.pending)-1]
		b.mu.Unlock()
	}
}

// runOne executes a single backfill. It finds the first commit missing from
// the stored ancestry, then lists GitHub's history from there until the chain is
// whole again. A gap that an earlier job left, for example when GitHub failed or
// the server stopped, is therefore filled by the next job. Every failure path
// logs and returns; nothing propagates.
func (b *Backfiller) runOne(job BackfillJob) {
	missing, err := b.firstMissing(job, job.From)
	if err != nil {
		slog.Error("backfill: find missing ancestor", "repository", job.RepoURL, "error", err)
		return
	}
	if missing == "" {
		return
	}
	stored := 0
	start := missing
	for page := 1; missing != ""; page++ {
		commits, err := b.client.commitsFrom(b.ctx, job.Spec, start, page, b.pageSize)
		if err != nil {
			slog.Error("backfill: list commits", "repository", job.RepoURL, "from", start, "page", page, "error", err)
			return
		}
		for i := range commits {
			if err := b.insertOne(job, commits[i]); err != nil {
				slog.Error("backfill: store commit", "repository", job.RepoURL, "sha", commits[i].Sha, "error", err)
				return
			}
			stored++
		}
		missing, err = b.firstMissing(job, missing)
		if err != nil {
			slog.Error("backfill: find missing ancestor", "repository", job.RepoURL, "error", err)
			return
		}
		if missing != "" && len(commits) < b.pageSize {
			slog.Error("backfill: github history ended before a stored commit", "repository", job.RepoURL, "missing", missing)
			return
		}
	}
	slog.Info("backfill: done", "repository", job.RepoURL, "commits", stored)
}

func (b *Backfiller) firstMissing(job BackfillJob, sha string) (string, error) {
	ctx, cancel := context.WithTimeout(b.ctx, backfillCallTimeout)
	defer cancel()
	return b.store.FirstMissingAncestor(ctx, job.RepoURL, sha, backfillCheckDepth)
}

// insertOne parses and upserts one backfilled commit: on the default branch by
// definition (fork_point_sha = own sha), promoting any earlier off-branch or
// unknown row for that commit.
func (b *Backfiller) insertOne(job BackfillJob, cj commitJSON) error {
	parsed, err := parseCommit(cj)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(b.ctx, backfillCallTimeout)
	defer cancel()
	sha := cj.Sha
	branch := job.DefaultBranch
	ts := parsed.Timestamp
	_, err = b.store.UpsertDefaultBranchCommit(ctx, storage.InsertCommitParams{
		Sha:          sha,
		Parent:       parsed.Parent,
		Repository:   job.RepoURL,
		Message:      parsed.Message,
		AuthorName:   parsed.AuthorName,
		AuthorLogin:  parsed.AuthorLogin,
		AuthorAvatar: parsed.AuthorAvatar,
		Timestamp:    &ts,
		Branch:       &branch,
		ForkPointSha: &sha,
	})
	return err
}
