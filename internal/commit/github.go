package commit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// ErrUnsupportedRepository reports that a commit request cannot be enriched
// through the GitHub API because its repository URL is not a supported
// github.com repository.
var ErrUnsupportedRepository = errors.New("unsupported github repository")

// errNotCommitSHA reports a commit that is not a full or abbreviated SHA.
var errNotCommitSHA = errors.New("commit is not a hexadecimal SHA")

// The submitter chooses the repository and commit that go into the API path
// beside the server's credential, so only these forms are sent.
var (
	repoSpecPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9._-]+$`)
	commitSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
)

// SHAPrefix returns what the full lowercase SHA starts with, when sha is a
// shortened one, as from git rev-parse --short, or has uppercase letters.
func SHAPrefix(sha string) (string, bool) {
	prefix := strings.ToLower(sha)
	return prefix, (len(sha) < 40 || prefix != sha) && commitSHAPattern.MatchString(sha)
}

// BackfillJob asks the ancestry backfiller to catch up the default branch of a
// repo through From: that commit and those of its ancestors that are missing.
type BackfillJob struct {
	RepoURL       string // normalized https URL (commit.repository column value)
	Spec          string // "org/repo" for API calls
	DefaultBranch string // "org:branch" form (commit.branch column value)
	From          string // full sha of a default-branch commit
}

// BackfillEnqueuer accepts backfill jobs; *Backfiller implements it, and tests
// substitute recorders.
type BackfillEnqueuer interface {
	Enqueue(job BackfillJob)
}

// GitHubProvider resolves commit metadata from the GitHub HTTP API within a
// per-resolve time budget. Any enrichment failure degrades to legacy's minimal
// "unknown" commit row (sha + repository only) — the benchmark result always
// persists — and is logged at WARN with a running counter. Budget exhaustion,
// including a parent request context with little time remaining, degrades the
// same way, and the unknown row persists permanently (resubmission
// short-circuits on it; only the Phase 6 repair job re-enriches). Successful
// enrichment enqueues an async backfill of the default-branch history the commit
// builds on.
type GitHubProvider struct {
	client   *GitHubClient
	budget   time.Duration
	backfill BackfillEnqueuer // nil disables backfill (tests, spec emission)
	unknown  atomic.Int64
	releases releaseCache
	now      func() time.Time
}

// NewGitHubProvider builds the provider. budget bounds the total in-request
// GitHub interaction per Resolve (spec default 5s).
func NewGitHubProvider(client *GitHubClient, budget time.Duration, backfill BackfillEnqueuer) *GitHubProvider {
	return &GitHubProvider{client: client, budget: budget, backfill: backfill, now: time.Now}
}

// HasUsableGitHubToken reports whether tokenEnv contains at least one token
// accepted by the legacy-compatible token parser.
func HasUsableGitHubToken(tokenEnv string) bool {
	return len(parseTokenEnv(tokenEnv)) > 0
}

// FirstUsableGitHubToken returns the first token accepted by the
// legacy-compatible token parser, or "" when the env value contains none.
func FirstUsableGitHubToken(tokenEnv string) string {
	tokens := parseTokenEnv(tokenEnv)
	if len(tokens) == 0 {
		return ""
	}
	return tokens[0]
}

// UnknownCommitCount reports how many resolves degraded to an unknown commit
// row since process start (Prometheus formalization lands in Phase 6).
func (p *GitHubProvider) UnknownCommitCount() int64 { return p.unknown.Load() }

// Resolve implements Provider.
func (p *GitHubProvider) Resolve(ctx context.Context, req Request) (*Info, error) {
	info, job, err := p.Enrich(ctx, req)
	if err != nil {
		repoURL := NormalizeRepoURL(req.Repository)
		p.unknown.Add(1)
		slog.Warn("github enrichment failed; storing unknown commit",
			"repository", repoURL, "sha", req.Commit, "error", err)
		return &Info{Sha: req.Commit, Repository: repoURL}, nil
	}
	if p.backfill != nil && job != nil {
		p.backfill.Enqueue(*job)
	}
	return info, nil
}

// Budget returns the configured per-request GitHub lookup timeout.
func (p *GitHubProvider) Budget() time.Duration { return p.budget }

// EnqueueBackfill schedules a default-branch ancestry backfill starting at
// fromSHA when the provider has a backfiller and repoURL is a GitHub repo.
func (p *GitHubProvider) EnqueueBackfill(repoURL, defaultBranch, fromSHA string) {
	if p.backfill == nil || fromSHA == "" || defaultBranch == "" {
		return
	}
	spec, ok := repoSpec(repoURL)
	if !ok {
		return
	}
	p.backfill.Enqueue(BackfillJob{
		RepoURL:       repoURL,
		Spec:          spec,
		DefaultBranch: defaultBranch,
		From:          fromSHA,
	})
}

// EnrichAndBackfill resolves commit metadata from GitHub and enqueues any
// default-branch ancestry backfill, returning the enrichment error instead of
// degrading to an unknown commit row. Callers use it when re-checking an
// already-known off-branch commit or resolving a run's base-sha tag.
func (p *GitHubProvider) EnrichAndBackfill(ctx context.Context, req Request) (*Info, error) {
	info, job, err := p.Enrich(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.backfill != nil && job != nil {
		p.backfill.Enqueue(*job)
	}
	return info, nil
}

// Enrich resolves commit metadata from GitHub and returns any default-branch
// backfill job the caller may choose to enqueue. The job starts at the parent of
// a default-branch commit, or at the fork point of any other commit, so that a
// pull request finds its baseline before the default branch is measured again.
func (p *GitHubProvider) Enrich(ctx context.Context, req Request) (*Info, *BackfillJob, error) {
	if req.Commit == "" {
		return nil, nil, nil
	}
	repoURL := NormalizeRepoURL(req.Repository)

	ctx, cancel := context.WithTimeout(ctx, p.budget)
	defer cancel()

	enr, err := p.enrich(ctx, repoURL, req)
	if err != nil {
		return nil, nil, err
	}

	info := enr.info
	var job *BackfillJob
	from := info.ForkPointSha
	if from != nil && *from == info.Sha {
		from = info.Parent
	}
	if from != nil && *from != "" {
		job = &BackfillJob{
			RepoURL: repoURL, Spec: enr.spec,
			DefaultBranch: enr.defaultBranch, From: *from,
		}
	}
	return info, job, nil
}

// enrichment carries the successful enrich outputs Resolve needs beyond the
// Info itself: the API spec and default branch the backfill job reuses.
type enrichment struct {
	info          *Info
	spec          string
	defaultBranch string
}

// enrich performs the in-request GitHub calls in legacy order: commit
// metadata, the fork point (merge base against the default branch), then the
// branch name (explicit branch > pr_number > default branch). The default
// branch is fetched once and reused for the fork-point base (legacy fetches it
// twice; same dependency set). An error aborts the whole enrichment, except in
// the pull request lookup: it runs last and only names the branch, so without
// it the commit keeps everything else.
func (p *GitHubProvider) enrich(ctx context.Context, repoURL string, req Request) (enrichment, error) {
	var zero enrichment
	spec, ok := repoSpec(repoURL)
	if !ok {
		return zero, fmt.Errorf("%w: %s", ErrUnsupportedRepository, repoURL)
	}
	if !commitSHAPattern.MatchString(req.Commit) {
		return zero, errNotCommitSHA
	}

	meta, err := p.client.commitInfo(ctx, spec, req.Commit)
	if err != nil {
		return zero, fmt.Errorf("fetch commit metadata: %w", err)
	}
	defaultBranch, err := p.client.defaultBranch(ctx, spec)
	if err != nil {
		return zero, fmt.Errorf("resolve default branch: %w", err)
	}

	// GitHub accepts a shortened SHA. Store the full one: a commit is on the
	// default branch when it equals its fork point, which is always full.
	sha := req.Commit
	if strings.HasPrefix(meta.Sha, strings.ToLower(sha)) {
		sha = meta.Sha
	}
	forkPoint, err := p.client.mergeBase(ctx, spec, defaultBranch, sha)
	if err != nil {
		return zero, fmt.Errorf("resolve fork point: %w", err)
	}

	branch := &defaultBranch
	if req.Branch != "" {
		branch = &req.Branch
	} else if req.PRNumber != nil {
		label, err := p.client.prBranch(ctx, spec, *req.PRNumber)
		if err != nil {
			slog.Warn("github pull request lookup failed; storing commit without a branch name",
				"repository", repoURL, "sha", req.Commit, "pr_number", *req.PRNumber, "error", err)
			branch = nil
		} else if label != "" {
			branch = &label
		}
	}

	ts := meta.Timestamp
	info := &Info{
		Sha:          sha,
		Repository:   repoURL,
		Parent:       meta.Parent,
		Message:      meta.Message,
		AuthorName:   meta.AuthorName,
		AuthorLogin:  meta.AuthorLogin,
		AuthorAvatar: meta.AuthorAvatar,
		Timestamp:    &ts,
		Branch:       branch,
		ForkPointSha: &forkPoint,
	}
	return enrichment{info: info, spec: spec, defaultBranch: defaultBranch}, nil
}

// repoSpec extracts "org/repo" from a normalized repository URL. Only URLs on
// the real github.com host qualify: legacy enforces the https://github.com
// prefix at request validation (benchmark_result.py:1499) before its substring
// split (repository_to_name, commit.py:365-387), so the prefix check here
// keeps lookalikes such as https://evil.example/github.com/org/repo or
// https://foo.github.com/org/repo from triggering GitHub API calls. ok is
// false for everything else, including anything after the repository name,
// which degrades to an unknown row with no call.
func repoSpec(repoURL string) (string, bool) {
	spec, found := strings.CutPrefix(repoURL, "https://github.com/")
	return spec, found && validRepoSpec(spec)
}

func validRepoSpec(spec string) bool {
	_, name, _ := strings.Cut(spec, "/")
	return repoSpecPattern.MatchString(spec) && name != "." && name != ".."
}
