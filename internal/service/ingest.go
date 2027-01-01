package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/hardware"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/internal/units"
)

// partialErrorStatus is the generic error BenchDB records when a result's
// per-iteration data is missing or incomplete and the client gave no explicit
// error (benchmark_result.py: "Partial result: not all iterations completed").
const partialErrorStatus = "Partial result: not all iterations completed"

// ValidationError marks a request the client must fix. The API layer maps it to
// a 4xx response; everything else is treated as a server error.
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// Result is what a successful Submit returns: the new result's id and the
// fingerprint of the history series it belongs to.
type Result struct {
	ID                 string
	RunID              string
	HistoryFingerprint string
}

// ErrSubmissionConflict marks reuse of one idempotency key for different content.
var ErrSubmissionConflict = errors.New("submission key already exists with different content")

const maxSubmissionKeyLength = 255

// Ingester persists a submitted benchmark result. It composes the data layer
// (get-or-create of the related entities, the result insert), the stats/units/
// hardware ports, and a commit provider. It is the Go port of the legacy
// BenchmarkResult.create behavior.
type Ingester struct {
	store    storage.Store
	commits  commit.Provider
	mu       sync.Mutex
	inflight map[string]*inflightLookup
}

// NewIngester builds an Ingester over a store and a commit provider.
func NewIngester(store storage.Store, commits commit.Provider) *Ingester {
	return &Ingester{store: store, commits: commits, inflight: make(map[string]*inflightLookup)}
}

// Submit validates and persists one result, returning its id and history
// fingerprint. The flow mirrors the legacy create(): validate the hardware and
// stats/error presence, split the tags into the case name and the case
// permutation, resolve the stats branch (success aggregation, explicit error, or
// partial-data error), get-or-create the related entities, resolve the commit,
// compute the fingerprint, and insert the result row.
func (i *Ingester) Submit(ctx context.Context, req SubmitRequest) (*Result, error) {
	// PostgreSQL cannot store NUL characters. The output of a crashed benchmark
	// can hold some, and losing them is better than losing the failure.
	req.Error.Value, _ = withoutNUL(req.Error.Value).(map[string]any)
	if err := validateNoNUL(req); err != nil {
		return nil, err
	}
	if err := validateJSONNumbers("context", map[string]any(req.Context)); err != nil {
		return nil, err
	}
	if err := validateChangeAnnotations(req.ChangeAnnotations); err != nil {
		return nil, err
	}
	canonicalHash := ""
	if req.SubmissionKey != "" {
		if utf8.RuneCountInString(req.SubmissionKey) > maxSubmissionKeyLength {
			return nil, &ValidationError{Message: "submission_key must be at most 255 characters"}
		}
		var err error
		canonicalHash, err = canonicalSubmissionPayloadSHA256(req)
		if err != nil {
			return nil, err
		}
		existing, lookupErr := i.store.GetBenchmarkResultBySubmissionKey(ctx, req.SubmissionKey)
		if lookupErr != nil && !errors.Is(lookupErr, storage.ErrNotFound) {
			return nil, fmt.Errorf("look up submission key: %w", lookupErr)
		}
		if lookupErr == nil {
			return replaySubmission(existing, canonicalHash)
		}
	}
	if err := validateHardware(req); err != nil {
		return nil, err
	}
	if err := validateTimestamp(req.Timestamp, time.Now()); err != nil {
		return nil, err
	}
	if err := validateCommit(req.GitHub); err != nil {
		return nil, err
	}
	// An unset CI variable leaves these blank instead of absent. Results of
	// unrelated jobs would then share one run or belong to no project.
	if strings.TrimSpace(req.RunID) == "" {
		return nil, &ValidationError{Message: "run_id must not be blank"}
	}
	if strings.TrimSpace(commit.NormalizeRepoURL(req.GitHub.Repository)) == "" {
		return nil, &ValidationError{Message: "github.repository must not be blank"}
	}
	if req.Error.Present && req.Error.Null {
		return nil, &ValidationError{Message: "error: null is not allowed; omit the field or send an object"}
	}
	if req.Stats == nil && !req.Error.Present {
		return nil, &ValidationError{Message: "either stats or error field is required"}
	}

	name, caseTags, err := splitTags(req.Tags)
	if err != nil {
		return nil, err
	}
	rs, err := resolveStats(req)
	if err != nil {
		return nil, err
	}

	if rs.unit != nil {
		if _, err := resolveTolerance(req.OptionalBenchmarkInfo, *rs.unit); err != nil {
			return nil, err
		}
	}

	caseTagsJSON, err := json.Marshal(caseTags)
	if err != nil {
		return nil, fmt.Errorf("marshal case tags: %w", err)
	}
	contextJSON, err := marshalMapOrEmpty(req.Context)
	if err != nil {
		return nil, fmt.Errorf("marshal context: %w", err)
	}
	infoJSON, err := marshalMapOrEmpty(req.Info)
	if err != nil {
		return nil, fmt.Errorf("marshal info: %w", err)
	}

	caseID, err := i.store.GetOrCreateCase(ctx, name, caseTagsJSON)
	if errors.Is(err, storage.ErrValueTooLong) {
		return nil, &ValidationError{Message: "tags are too large to identify a benchmark; move descriptive values to info"}
	}
	if err != nil {
		return nil, fmt.Errorf("get-or-create case: %w", err)
	}
	contextID, err := i.store.GetOrCreateContext(ctx, contextJSON)
	if errors.Is(err, storage.ErrValueTooLong) {
		return nil, &ValidationError{Message: "context is too large to separate benchmark histories; move descriptive values to info"}
	}
	if err != nil {
		return nil, fmt.Errorf("get-or-create context: %w", err)
	}
	infoID, err := i.store.GetOrCreateInfo(ctx, infoJSON)
	if err != nil {
		return nil, fmt.Errorf("get-or-create info: %w", err)
	}

	hwParams, hwHash, err := buildHardware(req)
	if err != nil {
		return nil, err
	}
	hardwareID, err := i.store.GetOrCreateHardware(ctx, hwParams)
	if errors.Is(err, storage.ErrValueTooLong) {
		return nil, &ValidationError{Message: hwParams.Type + "_info is too large: shorten its name and other text values"}
	}
	if err != nil {
		return nil, fmt.Errorf("get-or-create hardware: %w", err)
	}

	repoURL := commit.NormalizeRepoURL(req.GitHub.Repository)
	// Share one configured GitHub budget across contender and base-sha lookups
	// while keeping the caller's context for database writes.
	enrichCtx := ctx
	if enricher, ok := i.commits.(commitEnricher); ok {
		if budget := enricher.Budget(); budget > 0 {
			var cancel context.CancelFunc
			enrichCtx, cancel = context.WithTimeout(ctx, budget)
			defer cancel()
		}
	}
	commitID, commitSHA, err := i.resolveCommit(ctx, enrichCtx, req)
	if err != nil {
		return nil, err
	}
	if err := i.ensureMergedBaseCommit(ctx, enrichCtx, req, repoURL, commitID, commitSHA); err != nil {
		return nil, err
	}

	fingerprint := stats.HistoryFingerprint(caseID, contextID, hwHash, repoURL)

	ins, err := buildInsertParams(req, rs, insertRefs{
		caseID: caseID, contextID: contextID, infoID: infoID,
		hardwareID: hardwareID, commitID: commitID,
		repoURL: repoURL, fingerprint: fingerprint,
	}, canonicalHash)
	if err != nil {
		return nil, err
	}

	id, err := i.store.InsertBenchmarkResult(ctx, ins)
	if errors.Is(err, storage.ErrConflict) && req.SubmissionKey != "" {
		existing, lookupErr := i.store.GetBenchmarkResultBySubmissionKey(ctx, req.SubmissionKey)
		if lookupErr != nil {
			return nil, fmt.Errorf("resolve concurrent submission replay: %w", lookupErr)
		}
		return replaySubmission(existing, canonicalHash)
	}
	if errors.Is(err, storage.ErrValueTooLong) {
		return nil, &ValidationError{Message: "run_id is too long"}
	}
	if err != nil {
		return nil, fmt.Errorf("insert benchmark result: %w", err)
	}
	return &Result{ID: id, RunID: req.RunID, HistoryFingerprint: fingerprint}, nil
}

func canonicalSubmissionPayloadSHA256(req SubmitRequest) (string, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("encode submission payload: %w", err)
	}
	var canonicalObject map[string]any
	if err := json.Unmarshal(payload, &canonicalObject, json.WithUnmarshalers(json.UnmarshalFromFunc(func(dec *jsontext.Decoder, out *any) error {
		if dec.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		if f, ok := exactFloat64JSONNumber(string(raw), false); ok {
			*out = f
			return nil
		}
		*out = jsontext.Value(canonicalJSONNumber(string(raw)))
		return nil
	}))); err != nil {
		return "", fmt.Errorf("normalize submission payload: %w", err)
	}
	delete(canonicalObject, "submission_key")
	preserveEmptyCollectionPresence(req, canonicalObject)
	payload, err = json.Marshal(canonicalObject, json.Deterministic(true))
	if err != nil {
		return "", fmt.Errorf("canonicalize submission payload: %w", err)
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

// preserveEmptyCollectionPresence restores empty maps and slices omitted by
// encoding/json struct tags. Nil and empty collections can persist as different
// SQL values, so they must not share an idempotency hash.
func preserveEmptyCollectionPresence(req SubmitRequest, payload map[string]any) {
	if req.Info != nil {
		payload["info"] = req.Info
	}
	if req.RunTags != nil {
		payload["run_tags"] = req.RunTags
	}
	if req.OptionalBenchmarkInfo != nil {
		payload["optional_benchmark_info"] = req.OptionalBenchmarkInfo
	}
	if req.Validation != nil {
		payload["validation"] = req.Validation
	}
	if req.ChangeAnnotations != nil {
		payload["change_annotations"] = req.ChangeAnnotations
	}
	if req.Stats != nil && req.Stats.Times != nil {
		payload["stats"].(map[string]any)["times"] = req.Stats.Times
	}
	if req.MachineInfo != nil && req.MachineInfo.GpuProductNames != nil {
		payload["machine_info"].(map[string]any)["gpu_product_names"] = req.MachineInfo.GpuProductNames
	}
	if req.ClusterInfo != nil && req.ClusterInfo.OptionalInfo != nil {
		payload["cluster_info"].(map[string]any)["optional_info"] = req.ClusterInfo.OptionalInfo
	}
}

func replaySubmission(existing storage.SubmissionResult, canonicalHash string) (*Result, error) {
	if existing.PayloadSHA256 != canonicalHash {
		return nil, ErrSubmissionConflict
	}
	return &Result{
		ID: existing.ID, RunID: existing.RunID,
		HistoryFingerprint: existing.HistoryFingerprint,
	}, nil
}

// insertRefs carries the resolved entity references the insert-params builder
// needs alongside the request and the resolved stats branch.
type insertRefs struct {
	caseID, contextID, infoID, hardwareID string
	commitID                              *string
	repoURL, fingerprint                  string
}

// buildInsertParams assembles the full column set for the result row: request
// passthroughs, the resolved stats branch, the annotation blobs, and the
// resolved entity references.
func buildInsertParams(req SubmitRequest, rs resolved, refs insertRefs, submissionPayloadSHA256 string) (storage.InsertBenchmarkResultParams, error) {
	var zero storage.InsertBenchmarkResultParams
	runTags, err := buildRunTags(req)
	if err != nil {
		return zero, fmt.Errorf("marshal run tags: %w", err)
	}
	validationJSON, err := marshalMapOrNil(req.Validation)
	if err != nil {
		return zero, fmt.Errorf("marshal validation: %w", err)
	}
	obiJSON, err := marshalMapOrNil(req.OptionalBenchmarkInfo)
	if err != nil {
		return zero, fmt.Errorf("marshal optional_benchmark_info: %w", err)
	}
	caJSON, err := json.Marshal(filterNullValues(req.ChangeAnnotations))
	if err != nil {
		return zero, fmt.Errorf("marshal change_annotations: %w", err)
	}

	ins := storage.InsertBenchmarkResultParams{
		CaseID:                  refs.caseID,
		ContextID:               refs.contextID,
		InfoID:                  refs.infoID,
		HardwareID:              refs.hardwareID,
		RunID:                   req.RunID,
		RunTags:                 runTags,
		RunReason:               strOrNil(req.RunReason),
		CommitID:                refs.commitID,
		CommitRepoUrl:           refs.repoURL,
		HistoryFingerprint:      refs.fingerprint,
		Timestamp:               req.Timestamp.UTC(),
		Unit:                    rs.unit,
		TimeUnit:                rs.timeUnit,
		BatchID:                 strOrNil(req.BatchID),
		Iterations:              rs.iterations,
		Error:                   rs.errorJSON,
		Data:                    rs.data,
		Times:                   rs.times,
		Validation:              validationJSON,
		OptionalBenchmarkInfo:   obiJSON,
		ChangeAnnotations:       caJSON,
		SubmissionKey:           strOrNil(req.SubmissionKey),
		SubmissionPayloadSHA256: strOrNil(submissionPayloadSHA256),
	}
	ins.Mean, ins.Min, ins.Max, ins.Median = rs.aggs.Mean, rs.aggs.Min, rs.aggs.Max, rs.aggs.Median
	ins.Q1, ins.Q3, ins.Stdev, ins.Iqr = rs.aggs.Q1, rs.aggs.Q3, rs.aggs.Stdev, rs.aggs.Iqr
	return ins, nil
}

// commitEnricher is implemented by providers that can look up real commit
// metadata and enqueue default-branch backfill without degrading failures to an
// unknown commit row (such as *commit.GitHubProvider).
type commitEnricher interface {
	Budget() time.Duration
	EnqueueBackfill(repoURL, defaultBranch, fromSHA string)
	EnrichAndBackfill(ctx context.Context, req commit.Request) (*commit.Info, error)
}

type inflightLookup struct {
	done           chan struct{}
	err            error
	leaderCanceled bool
}

// coalesce runs fn once per key across concurrent submissions so parallel
// shards for one run do not fire duplicate GitHub lookups. If the leader's
// context ends before the lookup completes, waiting followers whose own
// context is still active retry with retrying=true instead of inheriting the
// cancellation.
func (i *Ingester) coalesce(ctx context.Context, key string, fn func(retrying bool) error) error {
	retrying := false
	for {
		i.mu.Lock()
		if call, ok := i.inflight[key]; ok {
			i.mu.Unlock()
			select {
			case <-call.done:
				if call.leaderCanceled {
					if ctx.Err() == nil {
						retrying = true
						continue
					}
					return ctx.Err()
				}
				return call.err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if i.inflight == nil {
			i.inflight = make(map[string]*inflightLookup)
		}
		call := &inflightLookup{done: make(chan struct{})}
		i.inflight[key] = call
		i.mu.Unlock()

		func() {
			defer func() {
				call.leaderCanceled = ctx.Err() != nil ||
					errors.Is(call.err, context.Canceled) ||
					errors.Is(call.err, context.DeadlineExceeded)
				i.mu.Lock()
				delete(i.inflight, key)
				i.mu.Unlock()
				close(call.done)
			}()
			call.err = fn(retrying)
		}()
		return call.err
	}
}

func isDefaultBranchCommit(c storage.CommitState) bool {
	return c.Timestamp != nil && c.ForkPointSha != nil && *c.ForkPointSha == c.Sha
}

func insertCommitParamsFromInfo(info *commit.Info, sha string) storage.InsertCommitParams {
	return storage.InsertCommitParams{
		Sha:          sha,
		Parent:       info.Parent,
		Repository:   info.Repository,
		Message:      info.Message,
		AuthorName:   info.AuthorName,
		AuthorLogin:  info.AuthorLogin,
		AuthorAvatar: info.AuthorAvatar,
		Timestamp:    info.Timestamp,
		Branch:       info.Branch,
		ForkPointSha: info.ForkPointSha,
	}
}

// resolveCommit returns the commit row id and stored SHA for the request, or
// (nil, "", nil) for a request with no sha (NULL commit_id, excluded from
// history). Known default-branch commits and previously-unknown rows are reused
// with no provider call (unknown rows wait for the repair job). Known
// off-branch commits are re-checked once per new run when no PR number is set,
// so a commit benchmarked in a merge queue or before a fast-forward merge joins
// the default branch once it lands there.
func (i *Ingester) resolveCommit(ctx, enrichCtx context.Context, req SubmitRequest) (*string, string, error) {
	if req.GitHub.Commit == "" {
		return nil, "", nil
	}
	repoURL := commit.NormalizeRepoURL(req.GitHub.Repository)
	// A commit stored exactly as sent comes first. Otherwise, one run could be
	// split between it and the full SHA when that becomes known later.
	state, err := i.store.GetCommitState(ctx, req.GitHub.Commit, repoURL)
	if errors.Is(err, storage.ErrNotFound) {
		var sha string
		if sha, err = fullCommitSHA(ctx, i.store, repoURL, req.GitHub.Commit); err != nil {
			return nil, "", err
		}
		if sha != req.GitHub.Commit {
			state, err = i.store.GetCommitState(ctx, sha, repoURL)
		} else {
			err = storage.ErrNotFound
		}
	}
	if err == nil {
		if !isDefaultBranchCommit(state) && (state.Timestamp != nil || state.ForkPointSha != nil) && req.GitHub.PRNumber == nil {
			key := "recheck\x00" + repoURL + "\x00" + state.Sha + "\x00" + req.RunID
			if err := i.coalesce(enrichCtx, key, func(retrying bool) error {
				if retrying {
					if fresh, freshErr := i.store.GetCommitState(ctx, state.Sha, repoURL); freshErr == nil && isDefaultBranchCommit(fresh) {
						return nil
					}
				} else {
					seen, seenErr := i.store.HasRunCommitResult(ctx, req.RunID, state.ID)
					if seenErr != nil {
						return fmt.Errorf("check run commit: %w", seenErr)
					}
					if seen {
						return nil
					}
				}
				return i.recheckCommitForDefaultBranch(ctx, enrichCtx, req, repoURL, state)
			}); err != nil {
				if ctx.Err() == nil && enrichCtx.Err() != nil {
					slog.Warn("github default-branch recheck budget exceeded; keeping stored commit",
						"repository", repoURL, "sha", state.Sha, "error", err)
				} else {
					return nil, "", err
				}
			}
		}
		return &state.ID, state.Sha, nil
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return nil, "", fmt.Errorf("look up commit: %w", err)
	}

	var branch string
	if req.GitHub.Branch != nil {
		branch = *req.GitHub.Branch
	}
	info, err := i.commits.Resolve(enrichCtx, commit.Request{
		Commit:          req.GitHub.Commit,
		Repository:      req.GitHub.Repository,
		ResultTimestamp: req.Timestamp,
		Branch:          branch,
		PRNumber:        req.GitHub.PRNumber,
	})
	if err != nil {
		return nil, "", fmt.Errorf("resolve commit: %w", err)
	}
	if info == nil {
		return nil, "", nil
	}
	// The lookup can take seconds and fail. Another submission may have stored
	// the full SHA by then.
	sha, err := fullCommitSHA(ctx, i.store, info.Repository, info.Sha)
	if err != nil {
		return nil, "", err
	}
	params := insertCommitParamsFromInfo(info, sha)
	var created string
	if info.ForkPointSha != nil && *info.ForkPointSha == info.Sha && sha == info.Sha {
		created, err = i.store.UpsertDefaultBranchCommit(ctx, params)
	} else {
		created, err = i.store.GetOrCreateCommit(ctx, params)
	}
	if err != nil {
		return nil, "", fmt.Errorf("get-or-create commit: %w", err)
	}
	return &created, sha, nil
}

// recheckCommitForDefaultBranch asks the commit provider whether an already
// stored off-branch commit is now on the default branch, promoting the row if
// so. Provider failures are logged and leave the stored metadata intact.
func (i *Ingester) recheckCommitForDefaultBranch(
	ctx, enrichCtx context.Context, req SubmitRequest, repoURL string, state storage.CommitState,
) error {
	creq := commit.Request{
		Commit:          state.Sha,
		Repository:      req.GitHub.Repository,
		ResultTimestamp: req.Timestamp,
		Branch:          derefString(req.GitHub.Branch),
		PRNumber:        req.GitHub.PRNumber,
	}
	var (
		info *commit.Info
		err  error
	)
	if enricher, ok := i.commits.(commitEnricher); ok {
		info, err = enricher.EnrichAndBackfill(enrichCtx, creq)
		if err != nil {
			slog.Warn("github default-branch recheck failed; keeping stored commit",
				"repository", repoURL, "sha", state.Sha, "error", err)
			return nil
		}
	} else {
		info, err = i.commits.Resolve(enrichCtx, creq)
		if err != nil {
			return fmt.Errorf("recheck commit: %w", err)
		}
	}
	// Skip promotion when the resolved SHA differs from the stored spelling
	// (e.g. a previously stored shortened SHA): writing a full fork_point_sha
	// beside a shortened sha would leave the row off-branch and trigger loops.
	if info == nil || info.ForkPointSha == nil || *info.ForkPointSha != info.Sha || info.Sha != state.Sha {
		return nil
	}
	if _, err := i.store.UpsertDefaultBranchCommit(ctx, insertCommitParamsFromInfo(info, state.Sha)); err != nil {
		return fmt.Errorf("promote commit to default branch: %w", err)
	}
	return nil
}

// ensureMergedBaseCommit enriches and backfills a valid run_tags.base-sha
// commit when it is not yet recorded on the default branch, or retries
// backfill once per run when an already-stored base-sha has missing ancestors.
// Enrichment failures and budget overruns are logged and do not fail the
// result submission.
func (i *Ingester) ensureMergedBaseCommit(
	ctx, enrichCtx context.Context, req SubmitRequest, repoURL string, commitID *string, commitSHA string,
) error {
	if len(req.RunTags) == 0 {
		return nil
	}
	baseSHA, _ := req.RunTags[mergedBaseTag].(string)
	if !fullSHA.MatchString(baseSHA) || baseSHA == commitSHA {
		return nil
	}
	enricher, ok := i.commits.(commitEnricher)
	if !ok {
		return nil
	}
	key := "base\x00" + repoURL + "\x00" + baseSHA + "\x00" + req.RunID
	err := i.coalesce(enrichCtx, key, func(retrying bool) error {
		if !retrying && commitID != nil {
			seen, err := i.store.HasRunCommitResult(ctx, req.RunID, *commitID)
			if err != nil {
				return fmt.Errorf("check run commit for merged base: %w", err)
			}
			if seen {
				return nil
			}
		}
		state, err := i.store.GetCommitState(ctx, baseSHA, repoURL)
		if err == nil && isDefaultBranchCommit(state) {
			if state.Parent == nil || *state.Parent == "" {
				return nil
			}
			missing, missErr := i.store.FirstMissingAncestor(ctx, repoURL, *state.Parent, CIReportBaselineAncestorLimit)
			if missErr != nil || missing == "" {
				return nil
			}
			if state.Branch != nil && *state.Branch != "" {
				enricher.EnqueueBackfill(repoURL, *state.Branch, *state.Parent)
				return nil
			}
			if _, enrichErr := enricher.EnrichAndBackfill(enrichCtx, commit.Request{
				Commit:     baseSHA,
				Repository: req.GitHub.Repository,
			}); enrichErr != nil {
				slog.Warn("github merged base backfill recovery failed",
					"repository", repoURL, "base_sha", baseSHA, "error", enrichErr)
			}
			return nil
		}
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return fmt.Errorf("look up merged base commit: %w", err)
		}
		info, err := enricher.EnrichAndBackfill(enrichCtx, commit.Request{
			Commit:     baseSHA,
			Repository: req.GitHub.Repository,
		})
		if err != nil {
			slog.Warn("github merged base lookup failed",
				"repository", repoURL, "base_sha", baseSHA, "error", err)
			return nil
		}
		if info == nil {
			return nil
		}
		params := insertCommitParamsFromInfo(info, info.Sha)
		if info.ForkPointSha != nil && *info.ForkPointSha == info.Sha {
			_, err = i.store.UpsertDefaultBranchCommit(ctx, params)
		} else {
			_, err = i.store.GetOrCreateCommit(ctx, params)
		}
		if err != nil {
			slog.Warn("store merged base commit failed",
				"repository", repoURL, "base_sha", baseSHA, "error", err)
		}
		return nil
	})
	if err != nil && ctx.Err() == nil && enrichCtx.Err() != nil {
		slog.Warn("github merged base lookup budget exceeded",
			"repository", repoURL, "base_sha", baseSHA, "error", err)
		return nil
	}
	return err
}

// fullCommitSHA returns the full lowercase SHA when sha is another spelling of
// one known commit of the repository, and sha itself otherwise.
func fullCommitSHA(ctx context.Context, store storage.Store, repository, sha string) (string, error) {
	prefix, ok := commit.SHAPrefix(sha)
	if !ok {
		return sha, nil
	}
	full, err := store.FullCommitSHA(ctx, prefix, repository)
	if errors.Is(err, storage.ErrNotFound) {
		return sha, nil
	}
	if err != nil {
		return "", fmt.Errorf("look up shortened commit: %w", err)
	}
	return full, nil
}

// maxClockSkew is how far ahead of the server a result's timestamp may be.
const maxClockSkew = 24 * time.Hour

// validateTimestamp keeps results in a range every reader can order and encode.
// Without GitHub metadata the timestamp also dates the commit, where a future
// date would stay the newest point of its series.
func validateTimestamp(ts, now time.Time) error {
	if ts.Before(time.Unix(0, 0)) || ts.After(now.Add(maxClockSkew)) {
		return &ValidationError{Message: "timestamp must be between 1970-01-01 and one day from now"}
	}
	return nil
}

// validateCommit rejects a commit that no later lookup could find: reports trim
// spaces around the commit they are asked for. An empty commit is allowed. The
// lengths are those of the commit table, which also holds text from GitHub, so
// its errors could not name the field.
func validateCommit(github GitHubInfo) error {
	if strings.TrimSpace(github.Commit) != github.Commit {
		return &ValidationError{Message: "github.commit must not start or end with whitespace"}
	}
	if github.Commit == "" {
		return nil
	}
	for _, field := range []struct {
		name, value string
		limit       int
	}{
		{"commit", github.Commit, 50},
		{"repository", commit.NormalizeRepoURL(github.Repository), 300},
		{"branch", derefString(github.Branch), 510},
	} {
		if utf8.RuneCountInString(field.value) > field.limit {
			return &ValidationError{Message: fmt.Sprintf("github.%s must be at most %d characters", field.name, field.limit)}
		}
	}
	return nil
}

// validateNoNUL names the first field that holds a NUL character.
func validateNoNUL(req SubmitRequest) error {
	req.Timestamp = time.Time{} // checked later, and not every date can be encoded
	if req.Stats != nil {
		// The samples are numbers. Skip them, since a result can hold many.
		req.Stats = &StatsInput{Unit: req.Stats.Unit, TimeUnit: req.Stats.TimeUnit}
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode submission: %w", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("decode submission: %w", err)
	}
	return refuseNUL("", fields)
}

func refuseNUL(path string, value any) error {
	switch v := value.(type) {
	case string:
		if strings.ContainsRune(v, 0) {
			return &ValidationError{Message: path + " must not contain NUL characters"}
		}
	case []any:
		for i, item := range v {
			if err := refuseNUL(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if strings.ContainsRune(key, 0) {
				return &ValidationError{Message: "the keys of " + path + " must not contain NUL characters"}
			}
			child := key
			if path != "" {
				child = path + "." + key
			}
			if err := refuseNUL(child, v[key]); err != nil {
				return err
			}
		}
	}
	return nil
}

func withoutNUL(value any) any {
	strip := func(s string) string { return strings.ReplaceAll(s, "\x00", "") }
	switch v := value.(type) {
	case string:
		return strip(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = withoutNUL(item)
		}
		return out
	case map[string]any:
		if v == nil {
			return v
		}
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[strip(key)] = withoutNUL(item)
		}
		return out
	default:
		return value
	}
}

func validateHardware(req SubmitRequest) error {
	switch {
	case req.MachineInfo == nil && req.ClusterInfo == nil:
		return &ValidationError{Message: "either machine_info or cluster_info field is required"}
	case req.MachineInfo != nil && req.ClusterInfo != nil:
		return &ValidationError{Message: "machine_info and cluster_info fields can not be used at the same time"}
	}
	return nil
}

// buildHardware turns the request's machine or cluster info into insert params
// with the computed hash, ported from Machine/Cluster.generate_hash.
func buildHardware(req SubmitRequest) (storage.InsertHardwareParams, string, error) {
	if m := req.MachineInfo; m != nil {
		hash := hardware.MachineHash(m.Name, i32to64(m.GpuCount), i32to64(m.CpuCoreCount), i32to64(m.CpuThreadCount), m.MemoryBytes)
		gpuNames := m.GpuProductNames
		if gpuNames == nil {
			gpuNames = []string{} // legacy Machine.gpu_product_names defaults to []
		}
		return storage.InsertHardwareParams{
			Type:              "machine",
			Name:              m.Name,
			Hash:              hash,
			ArchitectureName:  m.ArchitectureName,
			KernelName:        m.KernelName,
			OsName:            m.OsName,
			OsVersion:         m.OsVersion,
			CpuModelName:      m.CpuModelName,
			CpuL1dCacheBytes:  m.CpuL1dCacheBytes,
			CpuL1iCacheBytes:  m.CpuL1iCacheBytes,
			CpuL2CacheBytes:   m.CpuL2CacheBytes,
			CpuL3CacheBytes:   m.CpuL3CacheBytes,
			CpuCoreCount:      m.CpuCoreCount,
			CpuThreadCount:    m.CpuThreadCount,
			CpuFrequencyMaxHz: m.CpuFrequencyMaxHz,
			MemoryBytes:       m.MemoryBytes,
			GpuCount:          m.GpuCount,
			GpuProductNames:   gpuNames,
		}, hash, nil
	}

	c := req.ClusterInfo
	infoMap := c.Info
	if infoMap == nil {
		infoMap = map[string]any{}
	}
	infoJSON, err := json.Marshal(infoMap)
	if err != nil {
		return storage.InsertHardwareParams{}, "", fmt.Errorf("marshal cluster info: %w", err)
	}
	hash, err := hardware.ClusterHash(c.Name, infoJSON)
	if err != nil {
		return storage.InsertHardwareParams{}, "", fmt.Errorf("cluster hash: %w", err)
	}
	var optJSON []byte
	if c.OptionalInfo != nil {
		optJSON, err = json.Marshal(c.OptionalInfo)
		if err != nil {
			return storage.InsertHardwareParams{}, "", fmt.Errorf("marshal cluster optional_info: %w", err)
		}
	}
	return storage.InsertHardwareParams{
		Type:         "cluster",
		Name:         c.Name,
		Hash:         hash,
		Info:         infoJSON,
		OptionalInfo: optJSON,
	}, hash, nil
}

// aggCols is the eight aggregate columns of a result row. The success path
// fills it from the computed stats; the error paths copy the user-given
// values verbatim (legacy stores the complete stats object before error
// handling, benchmark_result.py:209).
type aggCols struct {
	Mean, Min, Max, Median, Q1, Q3, Stdev, Iqr *float64
}

// resolved is the outcome of the stats/error branch: the columns to store.
// Errored and partial results keep the user's raw stats — data/times with
// null elements, unvalidated unit/time_unit, user aggregates; only the
// success path validates the unit and recomputes aggregates.
type resolved struct {
	errorJSON  []byte
	unit       *string
	timeUnit   *string
	iterations *int32
	data       []*float64
	times      []*float64
	aggs       aggCols
}

// finite reports whether every present aggregate can be sent as JSON. Finite
// samples can still overflow when summed or squared.
func (a aggCols) finite() bool {
	for _, v := range []*float64{a.Mean, a.Min, a.Max, a.Median, a.Q1, a.Q3, a.Stdev, a.Iqr} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0)) {
			return false
		}
	}
	return true
}

func userAggCols(s *StatsInput) aggCols {
	if s == nil {
		return aggCols{}
	}
	return aggCols{
		Mean: s.Mean, Min: s.Min, Max: s.Max, Median: s.Median,
		Q1: s.Q1, Q3: s.Q3, Stdev: s.Stdev, Iqr: s.Iqr,
	}
}

func computedAggCols(agg stats.Aggregates) aggCols {
	return aggCols{
		Mean: &agg.Mean, Min: agg.Min, Max: agg.Max, Median: agg.Median,
		Q1: agg.Q1, Q3: agg.Q3, Stdev: agg.Stdev, Iqr: agg.Iqr,
	}
}

// resolveStats ports the create() branch that decides success vs. error. The
// order matches the legacy: an explicit error key wins, then incomplete data is
// treated as a partial error, otherwise the samples are validated and aggregated.
func resolveStats(req SubmitRequest) (resolved, error) {
	var r resolved
	if req.Stats != nil {
		r.iterations = req.Stats.Iterations
		r.timeUnit = strOrNil(req.Stats.TimeUnit)
		r.data = req.Stats.Data
		r.times = req.Stats.Times
	}

	if req.Error.Present {
		errJSON, err := json.Marshal(req.Error.Value)
		if err != nil {
			return r, fmt.Errorf("marshal error: %w", err)
		}
		r.errorJSON = errJSON
		r.unit = rawUnit(req.Stats)
		r.aggs = userAggCols(req.Stats)
		return r, nil
	}

	// No explicit error means stats is present (validated by the caller).
	if looksLikeError(req.Stats.Data) {
		errJSON, err := json.Marshal(map[string]string{"status": partialErrorStatus})
		if err != nil {
			return r, fmt.Errorf("marshal partial error: %w", err)
		}
		r.errorJSON = errJSON
		r.unit = rawUnit(req.Stats)
		r.aggs = userAggCols(req.Stats)
		return r, nil
	}

	unit, err := units.LegacyConvert(req.Stats.Unit)
	if err != nil {
		return r, &ValidationError{Message: err.Error()}
	}
	r.unit = &unit

	// data is dense here (looksLikeError returned false); times stays as
	// given, nulls included — legacy stores it unvalidated even on success.
	samples := make([]float64, len(req.Stats.Data))
	for idx, d := range req.Stats.Data {
		samples[idx] = *d
	}
	r.aggs = computedAggCols(stats.Aggregate(samples))
	if !r.aggs.finite() {
		return r, &ValidationError{Message: "stats.data values are too large to summarize"}
	}
	return r, nil
}

// looksLikeError ports do_iteration_samples_look_like_error: an empty data slice,
// or any null element, marks the result as a partial-data error.
func looksLikeError(data []*float64) bool {
	if len(data) == 0 {
		return true
	}
	for _, d := range data {
		if d == nil {
			return true
		}
	}
	return false
}

// nonNullFloats returns the slice as []float64 when every element is present,
// else nil (a null element has no single value, so the SVS callers treat the
// result as measurement-less).
func nonNullFloats(xs []*float64) []float64 {
	if len(xs) == 0 {
		return nil
	}
	out := make([]float64, len(xs))
	for i, x := range xs {
		if x == nil {
			return nil
		}
		out[i] = *x
	}
	return out
}

// rawUnit returns the user-given unit unchanged (no validation), used for errored
// results which legacy stores without unit conversion.
func rawUnit(s *StatsInput) *string {
	if s == nil {
		return nil
	}
	return strOrNil(s.Unit)
}

// splitTags ports validate_and_augment_result_tags + the create() name pop: the
// "name" tag becomes the case name and is removed from the stored permutation;
// empty/null values are dropped, primitive values are stringified Python-style,
// and array/object values are rejected.
func splitTags(tags map[string]any) (string, map[string]any, error) {
	if _, ok := tags["name"]; !ok {
		return "", nil, &ValidationError{Message: "`name` property must be present in `tags`"}
	}
	out := make(map[string]any, len(tags))
	for k, v := range tags {
		if k == "" {
			return "", nil, &ValidationError{Message: "tags: zero-length string as key is not allowed"}
		}
		s, drop, err := stringifyTagValue(k, v)
		if err != nil {
			return "", nil, err
		}
		if drop {
			continue
		}
		out[k] = s
	}
	name, ok := out["name"]
	if !ok {
		return "", nil, &ValidationError{Message: "`name` tag must be a non-empty value"}
	}
	delete(out, "name")
	return name.(string), out, nil
}

// stringifyTagValue applies the legacy tag value rules: empty string and null are
// dropped; bool/number are stringified the way Python's str() would; strings pass
// through; arrays and objects are rejected.
func stringifyTagValue(key string, v any) (string, bool, error) {
	switch x := v.(type) {
	case nil:
		return "", true, nil
	case string:
		if x == "" {
			return "", true, nil
		}
		return x, false, nil
	case bool:
		if x {
			return "True", false, nil
		}
		return "False", false, nil
	case int:
		return strconv.Itoa(x), false, nil
	case int32:
		return strconv.FormatInt(int64(x), 10), false, nil
	case int64:
		return strconv.FormatInt(x, 10), false, nil
	case uint:
		return strconv.FormatUint(uint64(x), 10), false, nil
	case uint32:
		return strconv.FormatUint(uint64(x), 10), false, nil
	case uint64:
		return strconv.FormatUint(x, 10), false, nil
	case float32:
		return formatNumber(float64(x)), false, nil
	case float64:
		return formatNumber(x), false, nil
	case jsontext.Value:
		return formatTagJSONNumber(string(x)), false, nil
	default:
		return "", false, &ValidationError{
			Message: fmt.Sprintf("tags: bad value type for key `%s`, JSON object and array is not allowed", key),
		}
	}
}

// PostgreSQL jsonb stores numbers as numeric, which supports exponents in
// roughly [-16383, 131071] and up to 131072 significant digits.
const (
	pgNumericMinExp    = -16383
	pgNumericMaxExp    = 131071
	pgNumericMaxDigits = 131072
	maxSafeJSONInt     = "9007199254740992" // 2^53
)

type parsedJSONNumber struct {
	neg    bool
	digits string // significant decimal digits without leading or trailing zeros; "" means zero
	exp    int64  // value == (-1)^neg * digits * 10^exp
	sciExp int64  // exponent when written as d0.d1...e<sciExp>
	rawExp int64  // parsedExp - len(fracPart); PostgreSQL jsonb rejects -rawExp > 16383 even for zero
}

func parseJSONNumber(raw string) (parsedJSONNumber, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedJSONNumber{}, false
	}
	var neg bool
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	mantissa := s
	var exp int64
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mantissa = s[:idx]
		parsedExp, err := strconv.ParseInt(s[idx+1:], 10, 64)
		if err != nil {
			return parsedJSONNumber{}, false
		}
		exp = parsedExp
	}
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if intPart == "" || (hasDot && fracPart == "") {
		return parsedJSONNumber{}, false
	}
	allDigits := intPart + fracPart
	for i := range len(allDigits) {
		if allDigits[i] < '0' || allDigits[i] > '9' {
			return parsedJSONNumber{}, false
		}
	}
	if hasDot {
		fracLen := int64(len(fracPart))
		if exp < math.MinInt64+fracLen {
			return parsedJSONNumber{}, false
		}
		exp -= fracLen
	}
	rawExp := exp
	trimmed := strings.TrimLeft(allDigits, "0")
	if trimmed == "" {
		return parsedJSONNumber{neg: neg, rawExp: rawExp}, true
	}
	withoutTrailing := strings.TrimRight(trimmed, "0")
	trailingZeros := int64(len(trimmed) - len(withoutTrailing))
	if exp > math.MaxInt64-trailingZeros {
		return parsedJSONNumber{}, false
	}
	exp += trailingZeros
	sigShift := int64(len(withoutTrailing)) - 1
	if exp > math.MaxInt64-sigShift {
		return parsedJSONNumber{}, false
	}
	sciExp := exp + sigShift
	return parsedJSONNumber{
		neg:    neg,
		digits: withoutTrailing,
		exp:    exp,
		sciExp: sciExp,
		rawExp: rawExp,
	}, true
}

func exceedsSafeJSONInt(n parsedJSONNumber) bool {
	if n.digits == "" || n.exp < 0 {
		return false
	}
	intDigits := int64(len(n.digits)) + n.exp
	if intDigits != int64(len(maxSafeJSONInt)) {
		return intDigits > int64(len(maxSafeJSONInt))
	}
	return n.digits+strings.Repeat("0", int(n.exp)) > maxSafeJSONInt
}

// exactFloat64JSONNumber returns the float64 representation of raw when it
// round-trips without losing decimal precision. When preserveLargeInts is true,
// integers above 2^53 are excluded so tag values keep their exact digits.
func exactFloat64JSONNumber(raw string, preserveLargeInts bool) (float64, bool) {
	n, ok := parseJSONNumber(raw)
	if !ok {
		return 0, false
	}
	if n.digits == "" {
		if n.neg && !preserveLargeInts {
			return math.Copysign(0, -1), true
		}
		return 0, true
	}
	if preserveLargeInts && exceedsSafeJSONInt(n) {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if canonicalJSONNumber(strconv.FormatFloat(f, 'g', -1, 64)) != canonicalJSONNumber(raw) {
		return 0, false
	}
	return f, true
}

// formatTagJSONNumber keeps existing float64 tag formatting for numbers that
// float64 represents losslessly (preserving existing benchmark histories),
// while rendering integers above 2^53 and higher-precision decimals with exact
// decimal digits so distinct benchmarks never collapse.
func formatTagJSONNumber(raw string) string {
	if f, ok := exactFloat64JSONNumber(raw, true); ok {
		return formatNumber(f)
	}
	return canonicalJSONNumber(raw)
}

// canonicalJSONNumber renders a JSON number token without routing through
// float64, so equivalent forms (2, 2.0, 2e0) normalize identically while
// adjacent integers above 2^53 and high-precision decimals stay distinct.
func canonicalJSONNumber(raw string) string {
	n, ok := parseJSONNumber(raw)
	if !ok {
		return strings.TrimSpace(raw)
	}
	if n.digits == "" {
		return "0"
	}
	sign := ""
	if n.neg {
		sign = "-"
	}
	// Exact integer when non-negative exponent fits in a bounded decimal width.
	if n.exp >= 0 && n.exp <= 100 && int64(len(n.digits))+n.exp <= 100 {
		return sign + n.digits + strings.Repeat("0", int(n.exp))
	}
	// Exact fixed decimal for ordinary fractional numbers.
	if n.exp < 0 && n.exp >= -100 && n.sciExp >= -4 && n.sciExp < 15 && int64(len(n.digits))-n.exp <= 100 {
		if n.sciExp >= 0 {
			dot := int(n.sciExp) + 1
			return sign + n.digits[:dot] + "." + n.digits[dot:]
		}
		return sign + "0." + strings.Repeat("0", int(-n.sciExp-1)) + n.digits
	}
	// Exact scientific notation for very large, very small, or wide numbers.
	mantissa := n.digits[:1]
	if len(n.digits) > 1 {
		mantissa += "." + n.digits[1:]
	}
	expSign := "+"
	var absExp uint64
	if n.sciExp < 0 {
		expSign = "-"
		absExp = uint64(-(n.sciExp + 1)) + 1
	} else {
		absExp = uint64(n.sciExp)
	}
	expDigits := strconv.FormatUint(absExp, 10)
	if len(expDigits) < 2 {
		expDigits = "0" + expDigits
	}
	return sign + mantissa + "e" + expSign + expDigits
}

// validateJSONNumbers rejects raw JSON numbers whose magnitude or precision
// exceeds what PostgreSQL jsonb numeric can store.
func validateJSONNumbers(path string, value any) error {
	switch v := value.(type) {
	case jsontext.Value:
		n, ok := parseJSONNumber(string(v))
		if !ok {
			return &ValidationError{Message: path + " contains a number outside the supported range"}
		}
		if n.rawExp < pgNumericMinExp || n.rawExp > pgNumericMaxExp {
			return &ValidationError{Message: path + " contains a number outside the supported range"}
		}
		if n.digits != "" && (n.sciExp < pgNumericMinExp || n.sciExp > pgNumericMaxExp || len(n.digits) > pgNumericMaxDigits) {
			return &ValidationError{Message: path + " contains a number outside the supported range"}
		}
	case []any:
		for i, item := range v {
			if err := validateJSONNumbers(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			child := key
			if path != "" {
				child = path + "." + key
			}
			if err := validateJSONNumbers(child, v[key]); err != nil {
				return err
			}
		}
	}
	return nil
}

// formatNumber renders a JSON number as a tag string. Whole values format as
// integers (matching Python str(int)); fractional values use the shortest exact
// decimal. JSON decodes all numbers to float64, so an integer sent over the wire
// (the common case) round-trips as "2", not "2.0".
func formatNumber(f float64) string {
	if f == math.Trunc(f) && !math.IsInf(f, 0) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// buildRunTags merges run_name into run_tags under "name" when absent,
// matching the legacy divert. Legacy keys this on run_name presence, not
// non-emptiness (benchmark_result.py:274): an explicit empty-string run_name
// still lands. The column is NOT NULL, so an absent map becomes "{}".
func buildRunTags(req SubmitRequest) ([]byte, error) {
	rt := make(map[string]any, len(req.RunTags)+1)
	maps.Copy(rt, req.RunTags)
	if req.RunName != nil {
		if _, ok := rt["name"]; !ok {
			rt["name"] = *req.RunName
		}
	}
	return json.Marshal(rt)
}

func marshalMapOrEmpty(m map[string]any) ([]byte, error) {
	if m == nil {
		m = map[string]any{}
	}
	return json.Marshal(m)
}

// filterNullValues ports the create-time change_annotations rule
// (benchmark_result.py:283): drop null-valued keys. The caller marshals the
// result even when empty — the column always stores an object, never NULL.
func filterNullValues(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if v != nil {
			out[k] = v
		}
	}
	return out
}

// marshalMapOrNil keeps an absent object as a NULL column (contrast
// marshalMapOrEmpty, for NOT NULL jsonb columns).
func marshalMapOrNil(m map[string]any) ([]byte, error) {
	if m == nil {
		return nil, nil
	}
	return json.Marshal(m)
}

func i32to64(p *int32) *int64 {
	if p == nil {
		return nil
	}
	v := int64(*p)
	return &v
}

func strOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
