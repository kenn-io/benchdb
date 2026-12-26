package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"go.kenn.io/benchdb/internal/storage"
)

// VerdictSettle is how long the server waits for a run's results to stop
// arriving, so a run that submits many results is evaluated once instead of
// once per result.
const VerdictSettle = 15 * time.Second

const (
	// runVerdictWindow bounds which pull-request runs a change to a
	// repository's default-branch history re-evaluates. Older runs keep the
	// verdict they last had. Migration 20's result trigger applies the same
	// 14 days to runs whose baseline search examined a changed commit.
	runVerdictWindow = 14 * 24 * time.Hour
	verdictLease     = 2 * time.Minute
	verdictBatch     = 20
	// verdictTick bounds how long a new benchmark result waits to be scored,
	// since benchmark keys need no settling. An idle tick is one indexed
	// query.
	verdictTick = time.Second
)

// Verdicts recomputes stored run attention verdicts and benchmark statuses
// from the durable queue that database triggers fill when results or commits
// change.
type Verdicts struct {
	store    storage.Store
	reporter *CIReporter
	settle   time.Duration
	now      func() time.Time
}

// NewVerdicts returns a worker that processes a queued key once it has been
// unchanged for settle.
func NewVerdicts(store storage.Store, settle time.Duration) *Verdicts {
	return &Verdicts{store: store, reporter: NewCIReporter(store), settle: settle, now: time.Now}
}

// Process recomputes up to one batch of settled keys and returns how many it
// claimed. A key that fails stays queued and is retried when its lease ends.
// A key whose lease expired mid-processing belongs to another worker, so its
// results are discarded without error.
func (v *Verdicts) Process(ctx context.Context) (int, error) {
	now := v.now().UTC()
	claims, err := v.store.ClaimVerdicts(ctx, now.Add(-v.settle), now.Add(verdictLease), verdictBatch)
	if err != nil {
		return 0, fmt.Errorf("claim verdicts: %w", err)
	}
	var errs []error
	for _, claim := range claims {
		err := v.process(ctx, claim)
		if err != nil && !errors.Is(err, storage.ErrLeaseLost) {
			errs = append(errs, fmt.Errorf("%s verdict %q: %w", claim.Kind, claim.Key, err))
		}
	}
	return len(claims), errors.Join(errs...)
}

func (v *Verdicts) process(ctx context.Context, claim storage.VerdictClaim) error {
	switch claim.Kind {
	case storage.VerdictKindCommit:
		subjects, err := v.store.SelectCommitVerdictSubjects(ctx, claim.Key)
		if err != nil {
			return err
		}
		// Enqueue all three kinds even when the repaired commit left the
		// default branch: its old history contribution must be removed.
		keys := map[storage.VerdictKind]map[string]bool{
			storage.VerdictKindRun: {}, storage.VerdictKindRepository: {}, storage.VerdictKindBenchmark: {},
		}
		for _, subject := range subjects {
			keys[storage.VerdictKindRun][subject.RunID] = true
			keys[storage.VerdictKindRepository][subject.Repository] = true
			keys[storage.VerdictKindBenchmark][subject.BenchmarkID] = true
		}
		for _, kind := range []storage.VerdictKind{storage.VerdictKindRun, storage.VerdictKindRepository, storage.VerdictKindBenchmark} {
			for _, key := range slices.Sorted(maps.Keys(keys[kind])) {
				if err := v.store.EnqueueVerdict(ctx, kind, key); err != nil {
					return err
				}
			}
		}
		return v.store.FinishVerdictClaim(ctx, claim)
	case storage.VerdictKindRun:
		verdicts, err := v.runVerdicts(ctx, claim.Key)
		if err != nil {
			return err
		}
		return v.store.FinishRunVerdicts(ctx, claim, verdicts)
	case storage.VerdictKindRepository:
		if err := v.queueRepositoryRuns(ctx, claim.Key, claim.HistorySince); err != nil {
			return err
		}
		return v.store.FinishVerdictClaim(ctx, claim)
	case storage.VerdictKindBenchmark:
		rows, err := v.store.SelectHistoryForBenchmark(ctx, claim.Key)
		if errors.Is(err, storage.ErrReadTooLarge) {
			// A retry would load the same history. Keep the stored status.
			log.Printf("verdicts: benchmark %q keeps its last status: %v", claim.Key, err)
			return v.store.FinishVerdictClaim(ctx, claim)
		}
		if err != nil {
			return err
		}
		verdicts, err := benchmarkVerdicts(rows)
		if err != nil {
			return err
		}
		return v.store.FinishBenchmarkVerdicts(ctx, claim, verdicts)
	default:
		return fmt.Errorf("unknown verdict kind %q", claim.Kind)
	}
}

// queueRepositoryRuns re-evaluates the recent pull-request runs that changed
// default-branch history can affect. Results on a commit a run's baseline
// search walked already queued that run, so this queues runs whose stored
// verdict read history committed at or after historySince, plus runs whose
// search could not be bounded and runs without a verdict. A nil historySince
// queues every recent run.
func (v *Verdicts) queueRepositoryRuns(ctx context.Context, repository string, historySince *time.Time) error {
	since := v.now().UTC().Add(-runVerdictWindow)
	runIDs, err := v.store.SelectRepositoryVerdictRuns(ctx, repository, since, historySince)
	if err != nil {
		return err
	}
	for _, runID := range runIDs {
		if err := v.store.EnqueueVerdict(ctx, storage.VerdictKindRun, runID); err != nil {
			return err
		}
	}
	return nil
}

// runVerdicts evaluates the run once per repository it has results in. A run
// without results gets no verdicts.
func (v *Verdicts) runVerdicts(ctx context.Context, runID string) ([]storage.RunVerdict, error) {
	subjects, err := v.store.SelectRunVerdictSubjects(ctx, runID)
	if err != nil {
		return nil, err
	}
	verdicts := make([]storage.RunVerdict, 0, len(subjects))
	for _, subject := range subjects {
		// A default-branch run is its own baseline and never needs attention;
		// evaluating it would also fail on runs too large to report on.
		// Read before the evaluation, so a default-branch change during it
		// keeps the run queued instead of storing what it read before.
		generation, err := v.store.SelectRepositoryGeneration(ctx, subject.Repository)
		if err != nil {
			return nil, err
		}
		var attention *RecentRunAttention
		var dependency ciReportBaselineDependency
		if !subject.DefaultBranch {
			if attention, dependency, err = runAttention(ctx, v.reporter, runID, subject.Repository, subject.CommitSHA); err != nil {
				return nil, err
			}
		}
		var encoded []byte
		if attention != nil {
			if encoded, err = json.Marshal(attention); err != nil {
				return nil, fmt.Errorf("encode attention: %w", err)
			}
		}
		verdict := storage.RunVerdict{
			RunID:          runID,
			Repository:     subject.Repository,
			LastResultAt:   subject.LastResultAt,
			LastResultID:   subject.LastResultID,
			DefaultBranch:  subject.DefaultBranch,
			NeedsAttention: attention != nil,
			Attention:      encoded,
			Generation:     generation,
		}
		// An unbounded search stays nil, so any default-branch change
		// rechecks the run.
		if dependency.bounded {
			verdict.BaselineCommitIDs = dependency.commitIDs
			verdict.HistoryUntil = dependency.historyUntil
		}
		verdicts = append(verdicts, verdict)
	}
	return verdicts, nil
}

// Run processes the queue until ctx ends, draining full batches back to back.
// The caller owns this goroutine and waits for it during shutdown.
func (v *Verdicts) Run(ctx context.Context) {
	ticker := time.NewTicker(verdictTick)
	defer ticker.Stop()
	for {
		for {
			claimed, err := v.Process(ctx)
			if err != nil && ctx.Err() == nil {
				log.Printf("verdicts: %v", err)
			}
			if claimed < verdictBatch || ctx.Err() != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// runAttention evaluates the run's CI report against its fork point. It
// returns nil when the run needs no attention, including when the run has no
// comparable report. A report the server refuses to evaluate needs attention;
// any other error is returned so the caller can retry.
// runAttention evaluates a pull-request run against its fork point and
// reports what default-branch evidence that evaluation read.
func runAttention(
	ctx context.Context, reporter *CIReporter, runID, repository string, commitSHA *string,
) (*RecentRunAttention, ciReportBaselineDependency, error) {
	q := CIReportQuery{
		RunIDs:   []string{runID},
		Baseline: CIReportBaselineForkPoint,
	}
	if repository != "" && commitSHA != nil && *commitSHA != "" {
		q.Repository = repository
		q.CommitSHA = *commitSHA
	}
	report, err := reporter.Report(ctx, q)
	if errors.Is(err, ErrNotFound) {
		return nil, ciReportBaselineDependency{}, nil
	}
	refusal := ""
	if invalid, ok := errors.AsType[*ValidationError](err); ok {
		refusal = invalid.Message
	} else if errors.Is(err, storage.ErrReadTooLarge) {
		refusal = "the runs and their history are too large to load at once"
	}
	if refusal != "" {
		return &RecentRunAttention{
			Status:       CIReportStatusActionRequired,
			StatusReason: "CI report could not be evaluated: " + refusal,
			ReportURL:    reporter.ciReportURL(q, repository, commitSHA, CIReportBaselineForkPoint, 0, 0),
		}, ciReportBaselineDependency{}, nil
	}
	if err != nil {
		return nil, ciReportBaselineDependency{}, fmt.Errorf("evaluate CI report: %w", err)
	}
	return recentRunAttentionFromReport(report), report.baselineDependencies[runID], nil
}
