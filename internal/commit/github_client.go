package commit

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v7"
)

// defaultGitHubBaseURL is the live API; tests inject an httptest URL.
const defaultGitHubBaseURL = "https://api.github.com"

// maxResponseBytes caps response reads; commit-list pages are well under this.
const maxResponseBytes = 8 << 20

// GitHubClient is a minimal GitHub HTTP API client: the endpoints that the
// commit provider, the ancestry backfill, and the release list need, with the legacy token-pool
// rotation and bounded retry behavior (commit.py:836-995).
// Safe for concurrent use: the rotating token indexes are atomic.
type GitHubClient struct {
	baseURL     string
	httpc       *http.Client
	tokens      []string
	tokenSource GitHubTokenSource
	// Rotating indexes into tokens. GitHub counts queries apart from other
	// requests, so a token whose quota for one of them is spent can have the other.
	cur, curQuery atomic.Int64
	private       map[string]bool // lower-case "org/repo" the operator allows
}

// GitHubTokenSource supplies renewable credentials to the commit client.
type GitHubTokenSource interface {
	Token(context.Context) (string, error)
	Invalidate(rejectedToken string)
}

// errQuotaExhausted is the permanent failure after every token in the pool hit
// its hourly quota (legacy commit.py:973).
var errQuotaExhausted = errors.New("github API quota exhausted across token pool")

var errUnauthorized = errors.New("github API unauthorized")

// errPrivateRepository keeps commit details out of BenchDB, where anyone who
// can open the server can read them, unless the operator listed the repository.
var errPrivateRepository = errors.New("private repository is not listed in BENCHDB_COMMIT_GITHUB_PRIVATE_REPOSITORIES")

type unauthorizedError struct {
	requestURL string
	token      string
	body       string
}

func (e *unauthorizedError) Error() string {
	return fmt.Sprintf("unexpected github response 401 for %s: %.150s", e.requestURL, e.body)
}

func (e *unauthorizedError) Unwrap() error { return errUnauthorized }

// NewGitHubClient builds a client from the GITHUB_API_TOKEN env value
// (comma-separated tokens, whitespace-trimmed, length-sanity-filtered like
// legacy commit.py:575-631; empty means unauthenticated). baseURL "" means the
// live GitHub API; tests pass an httptest URL.
func NewGitHubClient(tokenEnv, baseURL string) *GitHubClient {
	client := newGitHubClient(baseURL)
	client.tokens = parseTokenEnv(tokenEnv)
	return client
}

// NewGitHubClientWithTokenSource builds a client that asks source for a
// credential before each request.
func NewGitHubClientWithTokenSource(source GitHubTokenSource, baseURL string) *GitHubClient {
	client := newGitHubClient(baseURL)
	client.tokenSource = source
	return client
}

func newGitHubClient(baseURL string) *GitHubClient {
	if baseURL == "" {
		baseURL = defaultGitHubBaseURL
	}
	return &GitHubClient{
		baseURL: baseURL,
		httpc:   &http.Client{Timeout: 30 * time.Second},
	}
}

// AllowPrivateRepositories lets the client look up commits in the listed
// private repositories, a comma-separated list of "org/repo". Public
// repositories need no listing. Call it before the client is shared.
func (c *GitHubClient) AllowPrivateRepositories(list string) error {
	allowed := map[string]bool{}
	for raw := range strings.SplitSeq(list, ",") {
		spec := strings.TrimSpace(raw)
		if spec == "" {
			continue
		}
		if !validRepoSpec(spec) {
			return fmt.Errorf("%q is not a repository in org/repo form", spec)
		}
		allowed[strings.ToLower(spec)] = true
	}
	c.private = allowed
	return nil
}

// parseTokenEnv splits the comma-separated token list, trims whitespace, and
// drops entries with implausible lengths (legacy: 5 <= len <= 130).
func parseTokenEnv(env string) []string {
	var out []string
	for raw := range strings.SplitSeq(env, ",") {
		tok := strings.TrimSpace(raw)
		if len(tok) < 5 || len(tok) > 130 {
			if tok != "" {
				slog.Info("github: ignoring token with unexpected length", "length", len(tok))
			}
			continue
		}
		out = append(out, tok)
	}
	return out
}

// parsedCommit is the subset of a GitHub commit object the commit table needs,
// matching legacy _parse_commit (commit.py:812-834).
type parsedCommit struct {
	Sha          string
	Parent       *string
	Timestamp    time.Time
	Message      string
	AuthorName   string
	AuthorLogin  *string
	AuthorAvatar *string
}

// commitJSON mirrors the GitHub commit-object fields we read. The top-level
// author can be JSON null (github_commit_no_author.json).
type commitJSON struct {
	Sha    string `json:"sha"`
	Commit struct {
		Author struct {
			Name string `json:"name"`
		} `json:"author"`
		Committer struct {
			Date string `json:"date"`
		} `json:"committer"`
		Message string `json:"message"`
	} `json:"commit"`
	Author *struct {
		Login     string `json:"login"`
		AvatarURL string `json:"avatar_url"`
	} `json:"author"`
	Parents []struct {
		Sha string `json:"sha"`
	} `json:"parents"`
}

// parseCommit converts a GitHub commit object to the column subset: first
// parent, commit date, first message line truncated to 240 characters, and the
// author identity (login and avatar are null when GitHub cannot associate a user
// account). The commit date orders history: a rebase or squash merge sets it to
// the merge, while the author date can be older than commits already on the
// branch. The name is cut
// to the column's 100 characters, because Git does not limit it.
func parseCommit(cj commitJSON) (parsedCommit, error) {
	ts, err := time.Parse(time.RFC3339, cj.Commit.Committer.Date)
	if err != nil {
		return parsedCommit{}, fmt.Errorf("parse commit date %q: %w", cj.Commit.Committer.Date, err)
	}
	p := parsedCommit{
		Sha:        cj.Sha,
		Timestamp:  ts.UTC(),
		Message:    firstLine240(cj.Commit.Message),
		AuthorName: truncateRunes(cj.Commit.Author.Name, 100),
	}
	if len(cj.Parents) > 0 {
		p.Parent = &cj.Parents[0].Sha
	}
	if cj.Author != nil {
		p.AuthorLogin = &cj.Author.Login
		p.AuthorAvatar = &cj.Author.AvatarURL
	}
	return p, nil
}

// firstLine240 keeps the first message line truncated to 240 characters
// (runes, matching Python's [:240] slice; the column is varchar(250)).
func firstLine240(msg string) string {
	line, _, _ := strings.Cut(msg, "\n")
	return truncateRunes(line, 240)
}

func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		r = r[:limit]
	}
	return string(r)
}

// commitInfo fetches and parses GET /repos/{spec}/commits/{sha}.
func (c *GitHubClient) commitInfo(ctx context.Context, spec, sha string) (parsedCommit, error) {
	var cj commitJSON
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/commits/%s", c.baseURL, spec, sha), &cj); err != nil {
		return parsedCommit{}, err
	}
	return parseCommit(cj)
}

// defaultBranch returns the repo's default branch in "org:branch" form. A fork
// uses its own branch, not the one of the project it was forked from: results
// are kept per repository, and its own commits may never reach that project. It
// fails for a private repository that the operator did not list.
func (c *GitHubClient) defaultBranch(ctx context.Context, spec string) (string, error) {
	var repo struct {
		Private       bool   `json:"private"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s", c.baseURL, spec), &repo); err != nil {
		return "", err
	}
	if repo.Private && !c.private[strings.ToLower(spec)] {
		return "", errPrivateRepository
	}
	return repo.Owner.Login + ":" + repo.DefaultBranch, nil
}

// prBranch returns the head label ("org:branch") of a pull request.
func (c *GitHubClient) prBranch(ctx context.Context, spec string, pr int) (string, error) {
	var pull struct {
		Head struct {
			Label string `json:"label"`
		} `json:"head"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/pulls/%d", c.baseURL, spec, pr), &pull); err != nil {
		return "", err
	}
	return pull.Head.Label, nil
}

// mergeBase returns the fork point: the merge base between base (default
// branch, org:branch form) and sha (legacy get_fork_point_sha).
func (c *GitHubClient) mergeBase(ctx context.Context, spec, base, sha string) (string, error) {
	var cmp struct {
		MergeBaseCommit struct {
			Sha string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/compare/%s...%s", c.baseURL, spec, url.PathEscape(base), sha), &cmp); err != nil {
		return "", err
	}
	return cmp.MergeBaseCommit.Sha, nil
}

// commitsFrom fetches one page of GET /repos/{spec}/commits: the commit sha and
// its ancestors, newest first. Pages start at 1. The page gets its own timeout,
// because the backfiller's root context has none and the retry loop would spin on
// a persistently failing page forever.
func (c *GitHubClient) commitsFrom(ctx context.Context, spec, sha string, page, perPage int) ([]commitJSON, error) {
	ctx, cancel := context.WithTimeout(ctx, backfillCallTimeout)
	defer cancel()
	var commits []commitJSON
	err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/commits?per_page=%d&sha=%s&page=%d",
		c.baseURL, spec, perPage, url.QueryEscape(sha), page), &commits)
	return commits, err
}

// getJSON fetches url, retrying retryable failures (network errors, 5xx,
// rate limits) with exponential backoff and jitter until ctx expires, and decodes
// the 200 body into out. A refused token or an exhausted quota rotates the token
// pool and retries until rotations exceed the pool size.
func (c *GitHubClient) getJSON(ctx context.Context, u string, out any) error {
	return c.requestJSON(ctx, u, nil, out)
}

// requestJSON is getJSON that posts query, if there is one.
func (c *GitHubClient) requestJSON(ctx context.Context, u string, query []byte, out any) error {
	rotations := 0
	refreshedSource := false
	policy := backoff.NewExponentialBackOff()
	policy.InitialInterval = 2 * time.Second / 3
	policy.MaxInterval = 5500 * time.Millisecond
	policy.Multiplier = 2
	_, err := backoff.Retry(ctx, func() (struct{}, error) {
		body, retryable, err := c.attempt(ctx, u, query, &rotations)
		var unauthorized *unauthorizedError
		if errors.As(err, &unauthorized) && c.tokenSource != nil && !refreshedSource {
			c.tokenSource.Invalidate(unauthorized.token)
			refreshedSource = true
			// Refresh immediately, but consume the rejected attempt's backoff step.
			_ = policy.NextBackOff()
			body, retryable, err = c.attempt(ctx, u, query, &rotations)
		}
		if err == nil {
			if err := json.Unmarshal(body, out); err != nil {
				return struct{}{}, backoff.Permanent(fmt.Errorf("decode github response for %s: %w", u, err))
			}
			return struct{}{}, nil
		}
		if !retryable {
			return struct{}{}, backoff.Permanent(err)
		}
		return struct{}{}, err
	}, backoff.WithBackOff(policy), backoff.WithMaxTries(0), backoff.WithMaxElapsedTime(0))
	if err == nil {
		return nil
	}
	retryErr := backoff.AsRetryError(err)
	if errors.Is(retryErr.Cause, backoff.ErrPermanent) {
		return retryErr.LastErr
	}
	return fmt.Errorf("github request budget exceeded for %s (last error: %w): %w", u, retryErr.LastErr, ctx.Err())
}

// attempt performs one GET, or a POST of query. It returns the body on 200; otherwise an error and
// whether the failure is retryable.
func (c *GitHubClient) attempt(ctx context.Context, u string, query []byte, rotations *int) (body []byte, retryable bool, err error) {
	method, cur := http.MethodGet, &c.cur
	if query != nil {
		method, cur = http.MethodPost, &c.curQuery
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(query))
	if err != nil {
		return nil, false, fmt.Errorf("build github request: %w", err)
	}
	tok, position, err := c.token(ctx, cur)
	if err != nil {
		return nil, false, fmt.Errorf("get github authentication token: %w", err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("github request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, true, fmt.Errorf("read github response: %w", err)
	}

	switch {
	case resp.StatusCode == http.StatusOK && query != nil && quotaError(body):
		retryable, ferr := c.handleRateLimit(resp, cur, position, rotations)
		return nil, retryable, ferr
	case resp.StatusCode == http.StatusOK:
		return body, false, nil
	case resp.StatusCode == http.StatusForbidden && bytes.Contains(body, []byte("Resource not accessible")):
		// The credential lacks a permission, so waiting cannot help.
		return nil, false, fmt.Errorf("unexpected github response 403 for %s: %.150s", u, string(body))
	case resp.StatusCode == http.StatusUnauthorized:
		rotated := c.rotate(cur, position, rotations)
		if rotated {
			slog.Warn("github: token refused, trying the next one", "token_position", position%int64(len(c.tokens))+1)
		}
		return nil, rotated, &unauthorizedError{requestURL: u, token: tok, body: string(body)}
	case resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusTooManyRequests:
		retryable, ferr := c.handleRateLimit(resp, cur, position, rotations)
		return nil, retryable, ferr
	case resp.StatusCode >= 500:
		return nil, true, fmt.Errorf("github %d for %s", resp.StatusCode, u)
	default:
		return nil, false, fmt.Errorf("unexpected github response %d for %s: %.150s", resp.StatusCode, u, string(body))
	}
}

// quotaError reports whether the answer to a query is that the token has no
// quota left, which GitHub says with the status 200.
func quotaError(body []byte) bool {
	var answer struct {
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}
	if !bytes.Contains(body, []byte("RATE_LIMIT")) || json.Unmarshal(body, &answer) != nil {
		return false
	}
	for _, one := range answer.Errors {
		if strings.HasPrefix(one.Type, "RATE_LIMIT") { // RATE_LIMITED or RATE_LIMIT
			return true
		}
	}
	return false
}

// token returns the current auth token, or "" when unauthenticated, and the
// pool index that it read from cur.
func (c *GitHubClient) token(ctx context.Context, cur *atomic.Int64) (string, int64, error) {
	if c.tokenSource != nil {
		tok, err := c.tokenSource.Token(ctx)
		return tok, 0, err
	}
	if len(c.tokens) == 0 {
		return "", 0, nil
	}
	position := cur.Load()
	return c.tokens[int(position)%len(c.tokens)], position, nil
}

// rotate moves cur off the token read at position and reports whether the
// request may try again. A request gives up after more rotations than the pool
// has tokens. When another request already moved cur, it stays where it
// is, so concurrent failures of one token do not skip the next one.
func (c *GitHubClient) rotate(cur *atomic.Int64, position int64, rotations *int) bool {
	if len(c.tokens) < 2 {
		return false
	}
	cur.CompareAndSwap(position, position+1)
	*rotations++
	return *rotations <= len(c.tokens)
}

// handleRateLimit decides whether a 403 or 429 is retryable; GitHub sends
// either for a rate limit. An exhausted quota (remaining: 0) rotates the token
// pool and fails permanently with errQuotaExhausted once the pool is spent
// (legacy commit.py:944-973). Others are transient rate limiting; the backoff
// loop absorbs them.
func (c *GitHubClient) handleRateLimit(resp *http.Response, cur *atomic.Int64, position int64, rotations *int) (bool, error) {
	if resp.Header.Get("x-ratelimit-remaining") != "0" {
		return true, fmt.Errorf("github %d (rate limited, quota remaining)", resp.StatusCode)
	}
	if c.rotate(cur, position, rotations) {
		slog.Info("github: quota exhausted, rotated auth token")
		return true, fmt.Errorf("github %d (quota exhausted, token rotated)", resp.StatusCode)
	}
	return false, errQuotaExhausted
}
