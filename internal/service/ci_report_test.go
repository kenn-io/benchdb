package service_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

type ciCommitProvider map[string]commit.Info

func (p ciCommitProvider) Resolve(_ context.Context, req commit.Request) (*commit.Info, error) {
	if req.Commit == "" {
		return nil, nil
	}
	info, ok := p[req.Commit]
	if !ok {
		sha := req.Commit
		ts := req.ResultTimestamp
		return &commit.Info{
			Sha:          sha,
			Repository:   commit.NormalizeRepoURL(req.Repository),
			ForkPointSha: &sha,
			Timestamp:    &ts,
		}, nil
	}
	if info.Repository == "" {
		info.Repository = commit.NormalizeRepoURL(req.Repository)
	}
	return &info, nil
}

func ciCommitInfo(sha string, parent *string, forkPoint string, ts time.Time) commit.Info {
	fp := forkPoint
	return commit.Info{
		Sha:          sha,
		Repository:   testRepo,
		Parent:       parent,
		Message:      "commit " + sha,
		Timestamp:    &ts,
		ForkPointSha: &fp,
	}
}

func ciSubmit(t *testing.T, ing *service.Ingester, ctx context.Context, runID, sha string, value float64) *service.Result {
	t.Helper()
	req := machineReq(samples(value, value+1, value+2), "s")
	req.RunID = runID
	req.BatchID = runID + "-batch"
	req.GitHub.Commit = sha
	res, err := ing.Submit(ctx, req)
	require.NoError(t, err)
	return res
}

// seedEarlierHistory gives a lookback window the ten results it needs. It adds
// one default-branch commit per value, a day apart and ending a day before
// start, and submits that value on it.
func seedEarlierHistory(
	provider ciCommitProvider, start time.Time, submit func(sha string, at time.Time, value float64), values ...float64,
) {
	for i, value := range values {
		at := start.Add(-time.Duration(len(values)-i) * 24 * time.Hour)
		sha := fmt.Sprintf("%040x", i+1)
		provider[sha] = ciCommitInfo(sha, nil, sha, at)
		submit(sha, at, value)
	}
}

// CI shards share a run ID and tag their results differently.
func TestCIReportMergesShardsOfOneRun(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 10, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base": ciCommitInfo("base", nil, "base", t0),
		"head": ciCommitInfo("head", new("base"), "base", t0.Add(24*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	submit := func(runID, sha, shard, reason string, value float64) {
		req := machineReq(samples(value, value+1, value+2), "s")
		req.Tags = map[string]any{"name": "sort", "shard": shard}
		req.RunID, req.RunReason = runID, reason
		req.RunTags = map[string]any{"suite": "gbench", "shard": shard}
		req.GitHub.Commit = sha
		_, err := ing.Submit(ctx, req)
		require.NoError(t, err)
	}
	for _, shard := range []string{"1", "2"} {
		submit("baseline", "base", shard, "commit", 10)
		submit("sharded", "head", shard, "attempt "+shard, 11)
	}
	reporter := service.NewCIReporter(store, "")

	for name, query := range map[string]service.CIReportQuery{
		"by commit":                  {Repository: testRepo, CommitSHA: "head", Baseline: service.CIReportBaselineParent},
		"by run ID":                  {RunIDs: []string{"sharded"}, Baseline: service.CIReportBaselineParent},
		"against a sharded baseline": {RunIDs: []string{"sharded"}, BaselineRunIDs: []string{"baseline"}},
	} {
		t.Run(name, func(t *testing.T) {
			report, err := reporter.Report(ctx, query)
			require.NoError(t, err)
			require.Len(t, report.Runs, 1)
			run := report.Runs[0]
			assert.Equal(t, map[string]any{"suite": "gbench"}, run.RunTags)
			assert.Nil(t, run.RunReason)
			assert.Nil(t, run.BaselineError)
			assert.Equal(t, "baseline", *run.BaselineRunID)
			assert.Len(t, run.Comparisons, 2)
			assert.Equal(t, 2, report.Summary.Compared)
		})
	}
}

func TestCIReportRunOnlyCommitlessAndMissing(t *testing.T) {
	ing, store, _, ctx := newIngester(t)
	reporter := service.NewCIReporter(store, "")

	req := machineReq(samples(1, 2, 3), "s")
	req.RunID = "commitless-run"
	req.GitHub.Commit = ""
	_, err := ing.Submit(ctx, req)
	require.NoError(t, err)

	report, err := reporter.Report(ctx, service.CIReportQuery{
		RunIDs: []string{"commitless-run", "missing-run"},
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
	assert.Equal(t, []string{"commitless-run"}, report.SelectedRunIDs)
	assert.Equal(t, []string{"missing-run"}, report.MissingRunIDs)
	assert.Nil(t, report.CommitSHA)
	require.Len(t, report.Runs, 1)
	assert.Nil(t, report.Runs[0].Commit)
	if assert.NotNil(t, report.Runs[0].BaselineError) {
		assert.Equal(t, service.CIReportBaselineErrorMissingCommitMetadata, report.Runs[0].BaselineError.Code)
	}
	assert.Empty(t, report.Runs[0].Comparisons)

	_, err = reporter.Report(ctx, service.CIReportQuery{RunIDs: []string{"missing-run"}})
	assert.ErrorIs(t, err, service.ErrNotFound)
}

func TestCIReportForkPointUsesLookbackStatusNotPairwiseOnly(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"c1": ciCommitInfo("c1", nil, "c1", t0),
		"c2": ciCommitInfo("c2", new("c1"), "c2", t0.Add(24*time.Hour)),
		"c3": ciCommitInfo("c3", new("c2"), "c3", t0.Add(48*time.Hour)),
		"c4": ciCommitInfo("c4", new("c3"), "c3", t0.Add(72*time.Hour)),
		"c5": ciCommitInfo("c5", new("c4"), "c5", t0.Add(96*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	seedEarlierHistory(provider, t0, func(sha string, _ time.Time, value float64) {
		ciSubmit(t, ing, ctx, "history-"+sha, sha, value)
	}, 10, 20, 30, 10, 20, 30, 20)
	ciSubmit(t, ing, ctx, "default-c1", "c1", 10)
	ciSubmit(t, ing, ctx, "default-c2", "c2", 20)
	baseline := ciSubmit(t, ing, ctx, "default-c3", "c3", 30)
	contender := ciSubmit(t, ing, ctx, "ci-run", "c4", 100)
	ciSubmit(t, ing, ctx, "ci-run", "c5", 1000)
	ciSubmit(t, ing, ctx, "default-c3", "c5", 2000)

	reporter := service.NewCIReporter(store, "https://benchdb.example")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "c4",
		Baseline:   service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportStatusFailure, report.Status)
	assert.Equal(t, []string{"ci-run"}, report.SelectedRunIDs)
	if assert.NotNil(t, report.CommitSHA) {
		assert.Equal(t, "c4", *report.CommitSHA)
	}
	assert.True(t, strings.HasPrefix(report.ReportURL, "https://benchdb.example/ci/report?"))
	require.Len(t, report.Runs, 1)
	assert.Equal(t, "c3", report.Runs[0].BaselineCommit.Sha)
	assert.Equal(t, "default-c3", *report.Runs[0].BaselineRunID)
	require.Len(t, report.Runs[0].Comparisons, 1)
	row := report.Runs[0].Comparisons[0]
	assert.Equal(t, contender.ID, row.Contender.ResultID)
	assert.Equal(t, "/series/"+contender.HistoryFingerprint, row.Links.Series)
	require.NotNil(t, row.Baseline)
	assert.Equal(t, baseline.ID, row.Baseline.ResultID)
	require.NotNil(t, row.Baseline.CommitSHA)
	assert.Equal(t, "c3", *row.Baseline.CommitSHA)
	assert.Equal(t, service.CIReportRowStatusRegressed, row.Status)
	require.NotNil(t, row.Analysis)
	require.NotNil(t, row.Analysis.Pairwise)
	require.NotNil(t, row.Analysis.LookbackZScore)
	assert.True(t, row.Analysis.Pairwise.RegressionIndicated)
	assert.True(t, row.Analysis.LookbackZScore.RegressionIndicated)
	assert.Equal(t, 1, report.Summary.Compared)
	assert.Equal(t, 1, report.Summary.Analyzed)
	assert.Equal(t, 1, report.Summary.Regressions)
}

func TestCIReportCommitSelectorRunIDsIgnoreSameRunIDOnOtherCommit(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 10, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base":  ciCommitInfo("base", nil, "base", t0),
		"head":  ciCommitInfo("head", new("base"), "base", t0.Add(24*time.Hour)),
		"later": ciCommitInfo("later", new("head"), "later", t0.Add(48*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	baseline := ciSubmit(t, ing, ctx, "baseline-run", "base", 10)
	contender := ciSubmit(t, ing, ctx, "ci-run", "head", 20)
	ciSubmit(t, ing, ctx, "ci-run", "later", 1000)

	reporter := service.NewCIReporter(store, "")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "head",
		RunIDs:     []string{"ci-run"},
		Baseline:   service.CIReportBaselineParent,
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"ci-run"}, report.SelectedRunIDs)
	assert.Empty(t, report.MissingRunIDs)
	if assert.NotNil(t, report.CommitSHA) {
		assert.Equal(t, "head", *report.CommitSHA)
	}
	require.Len(t, report.Runs, 1)
	require.NotNil(t, report.Runs[0].Commit)
	assert.Equal(t, "head", report.Runs[0].Commit.Sha)
	require.Len(t, report.Runs[0].Comparisons, 1)
	row := report.Runs[0].Comparisons[0]
	assert.Equal(t, contender.ID, row.Contender.ResultID)
	require.NotNil(t, row.Baseline)
	assert.Equal(t, baseline.ID, row.Baseline.ResultID)
}

func TestCIReportBaselineCanReuseContenderRunIDOnAncestorCommit(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 20, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base": ciCommitInfo("base", nil, "base", t0),
		"head": ciCommitInfo("head", new("base"), "base", t0.Add(24*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	baseline := ciSubmit(t, ing, ctx, "ci-run", "base", 10)
	contender := ciSubmit(t, ing, ctx, "ci-run", "head", 20)

	reporter := service.NewCIReporter(store, "")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "head",
		RunIDs:     []string{"ci-run"},
		Baseline:   service.CIReportBaselineParent,
	})
	require.NoError(t, err)

	require.Len(t, report.Runs, 1)
	require.NotNil(t, report.Runs[0].BaselineRunID)
	assert.Equal(t, "ci-run", *report.Runs[0].BaselineRunID)
	require.Len(t, report.Runs[0].Comparisons, 1)
	row := report.Runs[0].Comparisons[0]
	assert.Equal(t, contender.ID, row.Contender.ResultID)
	require.NotNil(t, row.Baseline)
	assert.Equal(t, baseline.ID, row.Baseline.ResultID)
	require.NotNil(t, row.Baseline.CommitSHA)
	assert.Equal(t, "base", *row.Baseline.CommitSHA)
}

func TestCIReportCarriesContenderDistributionBoundary(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 22, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base": ciCommitInfo("base", nil, "base", t0),
		"head": ciCommitInfo("head", new("base"), "head", t0.Add(24*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	ciSubmit(t, ing, ctx, "baseline-run", "base", 10)
	contenderReq := machineReq(samples(20, 21, 22), "s")
	contenderReq.RunID = "ci-run"
	contenderReq.GitHub.Commit = "head"
	contenderReq.ChangeAnnotations = map[string]any{"begins_distribution_change": true}
	_, err := ing.Submit(ctx, contenderReq)
	require.NoError(t, err)

	report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		RunIDs:         []string{"ci-run"},
		BaselineRunIDs: []string{"baseline-run"},
	})
	require.NoError(t, err)
	require.Len(t, report.Runs, 1)
	require.Len(t, report.Runs[0].Comparisons, 1)
	comparison := report.Runs[0].Comparisons[0]
	assert.True(t, comparison.Contender.BeginsDistributionChange)
	require.NotNil(t, comparison.Analysis, "manual report still computes the comparison")
}

func TestCIReportExplicitBaselineRunIDsCompareSelectedRuns(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 25, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"c1": ciCommitInfo("c1", nil, "c1", t0),
		"c2": ciCommitInfo("c2", new("c1"), "c2", t0.Add(24*time.Hour)),
		"c3": ciCommitInfo("c3", new("c2"), "c3", t0.Add(48*time.Hour)),
		"c4": ciCommitInfo("c4", new("c3"), "c4", t0.Add(72*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	seedEarlierHistory(provider, t0, func(sha string, _ time.Time, value float64) {
		ciSubmit(t, ing, ctx, "history-"+sha, sha, value)
	}, 10, 20, 30, 10, 20, 30, 20)
	ciSubmit(t, ing, ctx, "history-c1", "c1", 10)
	ciSubmit(t, ing, ctx, "history-c2", "c2", 20)
	baseline := ciSubmit(t, ing, ctx, "explicit-baseline", "c3", 30)
	contender := ciSubmit(t, ing, ctx, "ci-run", "c4", 100)

	reporter := service.NewCIReporter(store, "https://benchdb.example")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		RunIDs:         []string{"ci-run"},
		BaselineRunIDs: []string{"explicit-baseline"},
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportBaselineExplicitRun, report.Baseline)
	assert.Equal(t, service.CIReportStatusFailure, report.Status)
	assert.Equal(t, []string{"ci-run"}, report.SelectedRunIDs)
	assert.Contains(t, report.ReportURL, "run_ids=ci-run")
	assert.Contains(t, report.ReportURL, "baseline_run_ids=explicit-baseline")
	require.Len(t, report.Runs, 1)
	assert.Equal(t, "explicit-baseline", *report.Runs[0].BaselineRunID)
	require.NotNil(t, report.Runs[0].BaselineCommit)
	assert.Equal(t, "c3", report.Runs[0].BaselineCommit.Sha)
	require.Len(t, report.Runs[0].Comparisons, 1)
	row := report.Runs[0].Comparisons[0]
	assert.Equal(t, contender.ID, row.Contender.ResultID)
	require.NotNil(t, row.Baseline)
	assert.Equal(t, baseline.ID, row.Baseline.ResultID)
	assert.Equal(t, service.CIReportRowStatusRegressed, row.Status)
}

func TestCIReportExplicitBaselineRunIDsIgnoreOtherRepositories(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 26, 0, 0, 0, 0, time.UTC)
	otherRepo := "https://github.com/other/repo"
	provider := ciCommitProvider{
		"base":       ciCommitInfo("base", nil, "base", t0),
		"head":       ciCommitInfo("head", new("base"), "head", t0.Add(24*time.Hour)),
		"other-base": {Sha: "other-base", Repository: otherRepo, Timestamp: &t0},
	}
	ing := service.NewIngester(store, provider)
	baseline := ciSubmit(t, ing, ctx, "explicit-baseline", "base", 30)
	contender := ciSubmit(t, ing, ctx, "ci-run", "head", 100)
	otherReq := machineReq(samples(300, 301, 302), "s")
	otherReq.RunID = "explicit-baseline"
	otherReq.GitHub.Repository = otherRepo
	otherReq.GitHub.Commit = "other-base"
	_, err := ing.Submit(ctx, otherReq)
	require.NoError(t, err)

	reporter := service.NewCIReporter(store, "")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		RunIDs:         []string{"ci-run"},
		BaselineRunIDs: []string{"explicit-baseline"},
	})
	require.NoError(t, err)

	require.Len(t, report.Runs, 1)
	require.Nil(t, report.Runs[0].BaselineError)
	require.NotNil(t, report.Runs[0].BaselineRunID)
	assert.Equal(t, "explicit-baseline", *report.Runs[0].BaselineRunID)
	require.Len(t, report.Runs[0].Comparisons, 1)
	row := report.Runs[0].Comparisons[0]
	assert.Equal(t, contender.ID, row.Contender.ResultID)
	require.NotNil(t, row.Baseline)
	assert.Equal(t, baseline.ID, row.Baseline.ResultID)
}

func TestCIReportPairwiseOnlyRegressionIsSkipped(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base": ciCommitInfo("base", nil, "base", t0),
		"head": ciCommitInfo("head", new("base"), "base", t0.Add(24*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	ciSubmit(t, ing, ctx, "baseline-run", "base", 10)
	ciSubmit(t, ing, ctx, "ci-run", "head", 100)

	reporter := service.NewCIReporter(store, "")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "head",
		Baseline:   service.CIReportBaselineParent,
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportStatusSkipped, report.Status)
	require.Len(t, report.Runs, 1)
	require.Len(t, report.Runs[0].Comparisons, 1)
	row := report.Runs[0].Comparisons[0]
	assert.Equal(t, service.CIReportRowStatusInsufficient, row.Status)
	require.NotNil(t, row.Analysis)
	require.NotNil(t, row.Analysis.Pairwise)
	assert.True(t, row.Analysis.Pairwise.RegressionIndicated)
	assert.Nil(t, row.Analysis.LookbackZScore)
	assert.Equal(t, 0, report.Summary.Regressions)
	assert.Equal(t, 0, report.Summary.Analyzed)
}

func TestCIReportNoBaselineRunRequiresAction(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base": ciCommitInfo("base", nil, "base", t0),
		"head": ciCommitInfo("head", new("base"), "base", t0.Add(24*time.Hour)),
	}
	ing := service.NewIngester(store, provider)

	baselineReq := machineReq(samples(10, 11, 12), "s")
	baselineReq.RunID = "unrelated-baseline"
	baselineReq.Tags["name"] = "other-bench"
	baselineReq.GitHub.Commit = "base"
	_, err := ing.Submit(ctx, baselineReq)
	require.NoError(t, err)
	ciSubmit(t, ing, ctx, "ci-run", "head", 100)

	reporter := service.NewCIReporter(store, "")
	report, err := reporter.Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "head",
		Baseline:   service.CIReportBaselineParent,
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
	assert.Equal(t, "baseline coverage is incomplete", report.StatusReason)
	require.Len(t, report.Runs, 1)
	assert.Nil(t, report.Runs[0].BaselineRunID)
	if assert.NotNil(t, report.Runs[0].BaselineError) {
		assert.Equal(t, service.CIReportBaselineErrorNoBaselineRun, report.Runs[0].BaselineError.Code)
		assert.Equal(t, service.CIReportBaselineAncestorLimit, report.Runs[0].BaselineError.SearchedAncestorLimit)
	}
	assert.Equal(t, 1, report.Summary.MissingBaseline)
	require.Len(t, report.Runs[0].Comparisons, 1)
	require.NotNil(t, report.Runs[0].Comparisons[0].Reason)
	assert.Equal(t, "searched 1 commit, no baseline run found", *report.Runs[0].Comparisons[0].Reason)
}

func TestCIReportMissingBaselineMessagesAreExact(t *testing.T) {
	t.Run("reports actual ancestor count searched", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		var prev *string
		for i := range 8 {
			sha := fmt.Sprintf("c%d", i)
			provider[sha] = ciCommitInfo(sha, prev, sha, t0.Add(time.Duration(i)*time.Hour))
			prev = &sha
		}
		ing := service.NewIngester(store, provider)
		// Seed commits c0..c6 with an unrelated benchmark so all 7 ancestors exist in BenchDB.
		for i := range 7 {
			req := machineReq(samples(10, 11, 12), "s")
			req.RunID = fmt.Sprintf("other-%d", i)
			req.Tags["name"] = "other-bench"
			req.GitHub.Commit = fmt.Sprintf("c%d", i)
			_, err := ing.Submit(ctx, req)
			require.NoError(t, err)
		}
		ciSubmit(t, ing, ctx, "head-run", "c7", 100)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo,
			CommitSHA:  "c7",
			Baseline:   service.CIReportBaselineParent,
		})
		require.NoError(t, err)
		require.Len(t, report.Runs, 1)
		require.NotNil(t, report.Runs[0].BaselineError)
		assert.Equal(t, service.CIReportBaselineErrorNoBaselineRun, report.Runs[0].BaselineError.Code)
		assert.Equal(t, "searched 7 commits, no baseline run found", report.Runs[0].BaselineError.Message)
		assert.Equal(t, service.CIReportBaselineAncestorLimit, report.Runs[0].BaselineError.SearchedAncestorLimit)
	})

	t.Run("default branch run with fork_point tells caller to use parent", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{
			"main-1": ciCommitInfo("main-1", nil, "main-1", t0),
		}
		ing := service.NewIngester(store, provider)
		ciSubmit(t, ing, ctx, "main-run", "main-1", 100)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo,
			CommitSHA:  "main-1",
			Baseline:   service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)
		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		assert.Equal(t, "this run is on the default branch; use parent", report.StatusReason)
		require.Len(t, report.Runs, 1)
		require.NotNil(t, report.Runs[0].BaselineError)
		assert.Equal(t, service.CIReportBaselineErrorDefaultBranchRun, report.Runs[0].BaselineError.Code)
	})

	t.Run("incomplete fork point metadata still reports incomplete metadata", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
		unlinked := ciCommitInfo("pr-orphan", nil, "", t0.Add(2*time.Hour))
		unlinked.ForkPointSha = nil
		provider := ciCommitProvider{
			"pr-orphan": unlinked,
		}
		ing := service.NewIngester(store, provider)
		ciSubmit(t, ing, ctx, "orphan-run", "pr-orphan", 100)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			RunIDs:   []string{"orphan-run"},
			Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)
		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		assert.Equal(t, "baseline commit metadata is incomplete", report.StatusReason)
	})
}

func TestCIReportPartialBaselineRequiresActionAndExplainsGap(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 3, 10, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"base": ciCommitInfo("base", nil, "base", t0),
		"head": ciCommitInfo("head", new("base"), "base", t0.Add(24*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	ciSubmit(t, ing, ctx, "baseline-run", "base", 10)
	ciSubmit(t, ing, ctx, "ci-run", "head", 20)
	missingReq := machineReq(samples(30, 31, 32), "s")
	missingReq.RunID = "ci-run"
	missingReq.BatchID = "ci-run-missing-batch"
	missingReq.Tags["name"] = "other-benchmark"
	missingReq.GitHub.Commit = "head"
	_, err := ing.Submit(ctx, missingReq)
	require.NoError(t, err)

	report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		RunIDs:         []string{"ci-run"},
		BaselineRunIDs: []string{"baseline-run"},
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
	assert.Equal(t, "baseline coverage is incomplete", report.StatusReason)
	assert.Equal(t, 2, report.Summary.ContenderResults)
	assert.Equal(t, 1, report.Summary.Compared)
	assert.Equal(t, 1, report.Summary.MissingBaseline)
	require.Len(t, report.Runs, 1)
	require.Len(t, report.Runs[0].Comparisons, 2)
	var missing *service.CIReportComparison
	for i := range report.Runs[0].Comparisons {
		if report.Runs[0].Comparisons[i].Status == service.CIReportRowStatusMissingBaseline {
			missing = &report.Runs[0].Comparisons[i]
		}
	}
	require.NotNil(t, missing)
	require.NotNil(t, missing.Reason)
	assert.Equal(t, "selected baseline run does not contain a matching benchmark result", *missing.Reason)
}

func TestCIReportPrefersCompleteBaselineOverNewerPartialRun(t *testing.T) {
	for _, partialRunID := range []string{"partial-baseline", "complete-baseline"} {
		t.Run(partialRunID, func(t *testing.T) {
			_, store, _, ctx := newIngester(t)
			t0 := time.Date(2024, 3, 20, 0, 0, 0, 0, time.UTC)
			provider := ciCommitProvider{
				"older":     ciCommitInfo("older", nil, "older", t0),
				"complete":  ciCommitInfo("complete", new("older"), "complete", t0.Add(24*time.Hour)),
				"partial":   ciCommitInfo("partial", new("complete"), "partial", t0.Add(48*time.Hour)),
				"contender": ciCommitInfo("contender", new("complete"), "complete", t0.Add(72*time.Hour)),
			}
			ing := service.NewIngester(store, provider)
			first := ciSubmit(t, ing, ctx, "complete-baseline", "complete", 10)
			completeSecond := machineReq(samples(20, 21, 22), "s")
			completeSecond.RunID = "complete-baseline"
			completeSecond.BatchID = "complete-baseline-second"
			completeSecond.Tags["name"] = "second-benchmark"
			completeSecond.GitHub.Commit = "complete"
			second, err := ing.Submit(ctx, completeSecond)
			require.NoError(t, err)
			ciSubmit(t, ing, ctx, partialRunID, "partial", 30)
			ciSubmit(t, ing, ctx, "ci-run", "contender", 40)
			contenderSecond := machineReq(samples(50, 51, 52), "s")
			contenderSecond.RunID = "ci-run"
			contenderSecond.BatchID = "ci-run-second"
			contenderSecond.Tags["name"] = "second-benchmark"
			contenderSecond.GitHub.Commit = "contender"
			_, err = ing.Submit(ctx, contenderSecond)
			require.NoError(t, err)

			report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
				Repository: testRepo,
				CommitSHA:  "contender",
				Baseline:   service.CIReportBaselineLatestDefault,
			})
			require.NoError(t, err)

			require.Len(t, report.Runs, 1)
			require.NotNil(t, report.Runs[0].BaselineRunID)
			assert.Equal(t, "complete-baseline", *report.Runs[0].BaselineRunID)
			require.NotNil(t, report.Runs[0].BaselineCommit)
			assert.Equal(t, "complete", report.Runs[0].BaselineCommit.Sha)
			assert.Equal(t, []string{"partial"}, report.Runs[0].CommitsSkipped)
			var baselineIDs []string
			for _, comparison := range report.Runs[0].Comparisons {
				require.NotNil(t, comparison.Baseline)
				baselineIDs = append(baselineIDs, comparison.Baseline.ResultID)
			}
			assert.ElementsMatch(t, []string{first.ID, second.ID}, baselineIDs)
			assert.Equal(t, 2, report.Summary.Compared)
			assert.Zero(t, report.Summary.MissingBaseline)
		})
	}
}

func TestCIReportRejectsMixedRunSelector(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	ing := service.NewIngester(store, commit.LocalProvider{})
	req := machineReq(samples(1, 2, 3), "s")
	req.RunID = "run-a"
	req.GitHub.Commit = "sha-a"
	_, err := ing.Submit(ctx, req)
	require.NoError(t, err)
	req.RunID = "run-b"
	req.GitHub.Commit = "sha-b"
	_, err = ing.Submit(ctx, req)
	require.NoError(t, err)

	reporter := service.NewCIReporter(store, "")
	_, err = reporter.Report(ctx, service.CIReportQuery{RunIDs: []string{"run-a", "run-b"}})
	var validation *service.ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, validation.Error(), "same repository and commit")
}

func TestCIReportRejectsInvalidExplicitBaselineRunIDs(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	reporter := service.NewCIReporter(store, "")

	tests := []struct {
		name  string
		query service.CIReportQuery
		want  string
	}{
		{
			name: "without run ids",
			query: service.CIReportQuery{
				Repository:     testRepo,
				CommitSHA:      "head",
				BaselineRunIDs: []string{"baseline-run"},
			},
			want: "baseline_run_ids requires run_ids",
		},
		{
			name: "with automatic baseline selector",
			query: service.CIReportQuery{
				RunIDs:         []string{"ci-run"},
				BaselineRunIDs: []string{"baseline-run"},
				Baseline:       service.CIReportBaselineParent,
			},
			want: "baseline cannot be set with baseline_run_ids",
		},
		{
			name: "count mismatch",
			query: service.CIReportQuery{
				RunIDs:         []string{"ci-run", "other-run"},
				BaselineRunIDs: []string{"baseline-run"},
			},
			want: "baseline_run_ids must match run_ids",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := reporter.Report(ctx, tt.query)
			var validation *service.ValidationError
			require.ErrorAs(t, err, &validation)
			assert.Contains(t, validation.Error(), tt.want)
		})
	}
}

// historyRecordingStore records the fingerprints each lookback history query
// requests, keyed by its cutoff.
type historyRecordingStore struct {
	*db.Store
	requested    map[time.Time][]string
	compareReads int
}

func (s *historyRecordingStore) GetResultForCompare(ctx context.Context, id string) (storage.CompareResultRow, error) {
	s.compareReads++
	return s.Store.GetResultForCompare(ctx, id)
}

func (s *historyRecordingStore) SelectHistoryForFingerprintsAsOf(ctx context.Context, fingerprints []string, asOf time.Time) ([]storage.HistoryRow, error) {
	s.requested[asOf.UTC()] = append(s.requested[asOf.UTC()], fingerprints...)
	return s.Store.SelectHistoryForFingerprintsAsOf(ctx, fingerprints, asOf)
}

func TestCIReportLoadsEachBaselineHistoryOnlyForItsComparisons(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"c1": ciCommitInfo("c1", nil, "c1", t0),
		"c2": ciCommitInfo("c2", new("c1"), "c2", t0.Add(24*time.Hour)),
		"c3": ciCommitInfo("c3", new("c2"), "c3", t0.Add(48*time.Hour)),
		"pr": ciCommitInfo("pr", new("c3"), "c3", t0.Add(72*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	submit := func(runID, sha, name string, value float64) *service.Result {
		t.Helper()
		req := machineReq(samples(value, value+1, value+2), "s")
		req.Tags = map[string]any{"name": name, "source": "test"}
		req.RunID, req.GitHub.Commit = runID, sha
		if name == "bench-a" {
			req.OptionalBenchmarkInfo = map[string]any{"tolerance": map[string]any{"absolute": 100}}
		}
		res, err := ing.Submit(ctx, req)
		require.NoError(t, err)
		return res
	}
	seedEarlierHistory(provider, t0, func(sha string, _ time.Time, value float64) {
		submit("history-"+sha, sha, "bench-a", value)
		submit("history-"+sha, sha, "bench-b", value+10)
	}, 10, 11, 10, 11, 10, 11, 10, 11)
	// Benchmark A's baseline is on c2 and B's on c3, so each pull-request run
	// compares against a different baseline commit.
	submit("main-c1", "c1", "bench-a", 10)
	submit("main-c1", "c1", "bench-b", 20)
	baselineA := submit("main-c2", "c2", "bench-a", 11)
	baselineB := submit("main-c3", "c3", "bench-b", 21)
	contenderA := submit("pr-a", "pr", "bench-a", 30)
	contenderB := submit("pr-b", "pr", "bench-b", 40)

	recording := &historyRecordingStore{Store: store, requested: map[time.Time][]string{}}
	report, err := service.NewCIReporter(recording, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)
	assert.Zero(t, recording.compareReads, "CI comparisons use the result values already loaded in the batch")

	assert.Equal(t, map[time.Time][]string{
		t0.Add(24 * time.Hour): {contenderA.HistoryFingerprint},
		t0.Add(48 * time.Hour): {contenderB.HistoryFingerprint},
	}, recording.requested, "each cutoff loads only the fingerprints compared against it")

	reader := service.NewReader(store)
	analyzed := 0
	for _, run := range report.Runs {
		for _, row := range run.Comparisons {
			baseline := map[string]string{contenderA.ID: baselineA.ID, contenderB.ID: baselineB.ID}[row.Contender.ResultID]
			require.NotEmpty(t, baseline, "unexpected contender %s", row.Contender.ResultID)
			single, err := reader.Compare(ctx, baseline, row.Contender.ResultID,
				stats.PairwisePercentThresholdDefault, stats.ZScoreThresholdDefault, false)
			require.NoError(t, err)
			require.NotNil(t, row.Analysis)
			require.NotNil(t, single.Analysis.LookbackZScore, "the comparison has lookback history")
			assert.Equal(t, single.Analysis.LookbackZScore, row.Analysis.LookbackZScore)
			assert.Equal(t, single.Analysis.Pairwise, row.Analysis.Pairwise)
			if row.Contender.ResultID == contenderA.ID {
				require.NotNil(t, row.Analysis.Pairwise)
				assert.True(t, row.Analysis.Pairwise.Tolerance.WithinTolerance)
				assert.False(t, row.Analysis.Pairwise.RegressionIndicated)
				assert.InDelta(t, 100.0, row.Analysis.Pairwise.Tolerance.MinimumChange, 1e-9)
			}
			analyzed++
		}
	}
	assert.Equal(t, 2, analyzed)
}

// TestCIReportForkPointUsesTheMergedBase covers runs that measure a pull
// request merged onto the default branch. The default branch slowed down after
// the pull request forked; the pull request itself changed nothing.
func TestCIReportForkPointUsesTheMergedBase(t *testing.T) {
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	main1, main2, main3, main4, pr := sha('1'), sha('2'), sha('3'), sha('4'), sha('f')
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	provider := func(forkPointKnown bool) ciCommitProvider {
		prInfo := ciCommitInfo(pr, new(main3), main3, t0.Add(72*time.Hour))
		if !forkPointKnown {
			// GitHub enrichment did not record where the pull request forked.
			prInfo.ForkPointSha = nil
		}
		return ciCommitProvider{
			main1: ciCommitInfo(main1, nil, main1, t0),
			main2: ciCommitInfo(main2, new(main1), main2, t0.Add(24*time.Hour)),
			main3: ciCommitInfo(main3, new(main2), main3, t0.Add(48*time.Hour)),
			main4: ciCommitInfo(main4, new(main3), main4, t0.Add(96*time.Hour)),
			pr:    prInfo,
		}
	}
	for _, tt := range []struct {
		name           string
		base           any
		forkPointKnown bool
		baselineSHA    string
		status         service.CIReportStatus
		comparisonIs   string
	}{
		{"merged base", main4, true, main4, service.CIReportStatusSuccess, service.CIReportRowStatusStable},
		{"merged base without a fork point", main4, false, main4, service.CIReportStatusSuccess, service.CIReportRowStatusStable},
		{"no merged base", nil, true, main3, service.CIReportStatusFailure, service.CIReportRowStatusRegressed},
		{"malformed merged base", "main", true, main3, service.CIReportStatusFailure, service.CIReportRowStatusRegressed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, store, _, ctx := newIngester(t)
			commits := provider(tt.forkPointKnown)
			ing := service.NewIngester(store, commits)
			seedEarlierHistory(commits, t0, func(sha string, _ time.Time, value float64) {
				ciSubmit(t, ing, ctx, "history-"+sha, sha, value)
			}, 10, 10.2, 9.8, 10, 10.2, 9.8, 10)
			ciSubmit(t, ing, ctx, "main-1", main1, 10)
			ciSubmit(t, ing, ctx, "main-2", main2, 10.2)
			ciSubmit(t, ing, ctx, "main-3", main3, 9.8)
			ciSubmit(t, ing, ctx, "main-4", main4, 15)
			req := machineReq(samples(15.05, 16.05, 17.05), "s")
			req.RunID, req.BatchID, req.GitHub.Commit = "pr-run", "pr-batch", pr
			if tt.base != nil {
				req.RunTags = map[string]any{"measurement-mode": "merged-main", "base-sha": tt.base}
			}
			_, err := ing.Submit(ctx, req)
			require.NoError(t, err)

			report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
				Repository: testRepo, CommitSHA: pr, Baseline: service.CIReportBaselineForkPoint,
			})
			require.NoError(t, err)
			require.Len(t, report.Runs, 1)
			assert.Equal(t, tt.baselineSHA, report.Runs[0].BaselineCommit.Sha)
			assert.Equal(t, tt.status, report.Status)
			require.Len(t, report.Runs[0].Comparisons, 1)
			assert.Equal(t, tt.comparisonIs, report.Runs[0].Comparisons[0].Status)
		})
	}

	// #278: When base-sha is valid but not yet in BenchDB, or its ancestry
	// stops at a missing parent before reaching any benchmarked commit, the
	// report must return action_required instead of silently falling back to
	// the fork point and blaming the PR for a slowdown on main.
	t.Run("unknown merged base needs action instead of blaming fork point", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		commits := provider(true)
		ing := service.NewIngester(store, commits)
		seedEarlierHistory(commits, t0, func(sha string, _ time.Time, value float64) {
			ciSubmit(t, ing, ctx, "history-"+sha, sha, value)
		}, 10, 10.2, 9.8, 10, 10.2, 9.8, 10)
		ciSubmit(t, ing, ctx, "main-1", main1, 10)
		ciSubmit(t, ing, ctx, "main-2", main2, 10.2)
		ciSubmit(t, ing, ctx, "main-3", main3, 9.8)
		ciSubmit(t, ing, ctx, "main-4", main4, 15)
		unknownBase := sha('9')
		req := machineReq(samples(15.05, 16.05, 17.05), "s")
		req.RunID, req.BatchID, req.GitHub.Commit = "pr-run", "pr-batch", pr
		req.RunTags = map[string]any{"measurement-mode": "merged-main", "base-sha": unknownBase}
		_, err := ing.Submit(ctx, req)
		require.NoError(t, err)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: pr, Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)
		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		require.Len(t, report.Runs, 1)
		assert.Nil(t, report.Runs[0].BaselineCommit)
		require.NotNil(t, report.Runs[0].BaselineError)
		assert.Equal(t, service.CIReportBaselineErrorUnknownCandidate, report.Runs[0].BaselineError.Code)
		assert.Contains(t, report.Runs[0].BaselineError.Message, unknownBase)
	})

	t.Run("incomplete merged base ancestry needs action", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		commits := provider(true)
		ing := service.NewIngester(store, commits)
		ciSubmit(t, ing, ctx, "main-3", main3, 9.8)
		ciSubmit(t, ing, ctx, "main-4", main4, 15)
		gapParent := sha('8')
		unbenchmarkedBase := sha('9')
		_, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
			Sha: unbenchmarkedBase, Repository: testRepo, Parent: &gapParent,
			Timestamp: new(t0.Add(120 * time.Hour)), ForkPointSha: &unbenchmarkedBase,
		})
		require.NoError(t, err)
		req := machineReq(samples(15.05, 16.05, 17.05), "s")
		req.RunID, req.BatchID, req.GitHub.Commit = "pr-run", "pr-batch", pr
		req.RunTags = map[string]any{"measurement-mode": "merged-main", "base-sha": unbenchmarkedBase}
		_, err = ing.Submit(ctx, req)
		require.NoError(t, err)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: pr, Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)
		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		require.Len(t, report.Runs, 1)
		assert.Nil(t, report.Runs[0].BaselineCommit)
		require.NotNil(t, report.Runs[0].BaselineError)
		assert.Equal(t, service.CIReportBaselineErrorIncompleteAncestry, report.Runs[0].BaselineError.Code)
		assert.Contains(t, report.Runs[0].BaselineError.Message, gapParent)
	})

	t.Run("unenriched merged base with results returns incomplete_ancestry instead of skipped", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		commits := provider(true)
		ing := service.NewIngester(store, commits)
		unknownBase := sha('7')
		// Base commit exists only as an unenriched unknown row, yet has results.
		_, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
			Sha: unknownBase, Repository: testRepo,
		})
		require.NoError(t, err)
		ciSubmit(t, ing, ctx, "base-unknown-run", unknownBase, 15)
		ciSubmit(t, ing, ctx, "main-3", main3, 9.8)

		req := machineReq(samples(15.05, 16.05, 17.05), "s")
		req.RunID, req.BatchID, req.GitHub.Commit = "pr-run", "pr-batch", pr
		req.RunTags = map[string]any{"measurement-mode": "merged-main", "base-sha": unknownBase}
		_, err = ing.Submit(ctx, req)
		require.NoError(t, err)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: pr, Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)
		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		require.Len(t, report.Runs, 1)
		assert.Nil(t, report.Runs[0].BaselineCommit)
		require.NotNil(t, report.Runs[0].BaselineError)
		assert.Equal(t, service.CIReportBaselineErrorIncompleteAncestry, report.Runs[0].BaselineError.Code)
	})

	t.Run("timestamped unconfirmed merged base returns incomplete_ancestry instead of no_baseline_run", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		commits := provider(true)
		ing := service.NewIngester(store, commits)
		unconfirmedBase := sha('8')
		// Commit has a timestamp (as LocalProvider records) but no fork point or parent.
		_, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
			Sha: unconfirmedBase, Repository: testRepo, Timestamp: new(t0.Add(130 * time.Hour)),
		})
		require.NoError(t, err)
		ciSubmit(t, ing, ctx, "main-3", main3, 9.8)

		req := machineReq(samples(15.05, 16.05, 17.05), "s")
		req.RunID, req.BatchID, req.GitHub.Commit = "pr-run", "pr-batch", pr
		req.RunTags = map[string]any{"measurement-mode": "merged-main", "base-sha": unconfirmedBase}
		_, err = ing.Submit(ctx, req)
		require.NoError(t, err)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: pr, Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)
		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		require.Len(t, report.Runs, 1)
		assert.Nil(t, report.Runs[0].BaselineCommit)
		require.NotNil(t, report.Runs[0].BaselineError)
		assert.Equal(t, service.CIReportBaselineErrorIncompleteAncestry, report.Runs[0].BaselineError.Code)
	})
}

func TestCIReportWithoutForkPointOrMergedBaseNeedsAction(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	main1, pr := strings.Repeat("1", 40), strings.Repeat("f", 40)
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	prInfo := ciCommitInfo(pr, new(main1), main1, t0.Add(time.Hour))
	prInfo.ForkPointSha = nil
	ing := service.NewIngester(store, ciCommitProvider{main1: ciCommitInfo(main1, nil, main1, t0), pr: prInfo})
	ciSubmit(t, ing, ctx, "main-1", main1, 10)
	ciSubmit(t, ing, ctx, "pr-run", pr, 10)

	report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo, CommitSHA: pr, Baseline: service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)
	assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
	require.Len(t, report.Runs, 1)
	require.NotNil(t, report.Runs[0].BaselineError)
	assert.Equal(t, service.CIReportBaselineErrorUnknownForkPoint, report.Runs[0].BaselineError.Code)
}

// TestCIReportNeedsTenEarlierResults covers the minimum lookback window: a
// standard deviation from a handful of points is too uncertain to call a
// change, so a short history leaves the row insufficient instead of flagging
// noise.
func TestCIReportNeedsTenEarlierResults(t *testing.T) {
	for _, tt := range []struct {
		window int
		status service.CIReportStatus
		row    string
	}{
		{9, service.CIReportStatusSkipped, service.CIReportRowStatusInsufficient},
		{10, service.CIReportStatusFailure, service.CIReportRowStatusRegressed},
	} {
		t.Run(fmt.Sprintf("%d results", tt.window), func(t *testing.T) {
			_, store, _, ctx := newIngester(t)
			t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
			provider := ciCommitProvider{}
			ing := service.NewIngester(store, provider)
			var parent *string
			for i := range tt.window {
				sha := fmt.Sprintf("main-%d", i)
				provider[sha] = ciCommitInfo(sha, parent, sha, t0.Add(time.Duration(i)*24*time.Hour))
				ciSubmit(t, ing, ctx, sha, sha, []float64{10, 20, 30}[i%3])
				parent = &sha
			}
			provider["pr"] = ciCommitInfo("pr", parent, *parent, t0.Add(time.Duration(tt.window)*24*time.Hour))
			ciSubmit(t, ing, ctx, "pr-run", "pr", 100)

			report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
				Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
			})

			require.NoError(t, err)
			assert.Equal(t, tt.status, report.Status)
			require.Len(t, report.Runs, 1)
			require.Len(t, report.Runs[0].Comparisons, 1)
			assert.Equal(t, tt.row, report.Runs[0].Comparisons[0].Status)
		})
	}
}

func TestCIReportReportsAnAncestrySearchCutShortByMissingCommits(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"head":      ciCommitInfo("head", new("x1"), "head", t0.Add(48*time.Hour)),
		"gap":       ciCommitInfo("gap", nil, "gap", t0),
		"root-head": ciCommitInfo("root-head", new("root"), "root-head", t0.Add(48*time.Hour)),
	}
	ing := service.NewIngester(store, provider)
	// x1 is known without results, but its parent gap is not in BenchDB yet.
	// root is a real root commit, also without results.
	for _, c := range []storage.InsertCommitParams{
		{Sha: "x1", Parent: new("gap"), ForkPointSha: new("x1"), Timestamp: new(t0.Add(24 * time.Hour))},
		{Sha: "root", ForkPointSha: new("root"), Timestamp: new(t0.Add(24 * time.Hour))},
	} {
		c.Repository = testRepo
		_, err := store.GetOrCreateCommit(ctx, c)
		require.NoError(t, err)
	}
	ciSubmit(t, ing, ctx, "head-run", "head", 10)
	ciSubmit(t, ing, ctx, "root-head-run", "root-head", 10)
	reporter := service.NewCIReporter(store, "")
	report := func(runID string) *service.CIReport {
		t.Helper()
		out, err := reporter.Report(ctx, service.CIReportQuery{RunIDs: []string{runID}, Baseline: service.CIReportBaselineParent})
		require.NoError(t, err)
		require.Len(t, out.Runs, 1)
		return out
	}

	cutShort := report("head-run")
	assert.Equal(t, service.CIReportStatusActionRequired, cutShort.Status)
	require.NotNil(t, cutShort.Runs[0].BaselineError)
	assert.Equal(t, service.CIReportBaselineErrorIncompleteAncestry, cutShort.Runs[0].BaselineError.Code)
	finished := report("root-head-run")
	require.NotNil(t, finished.Runs[0].BaselineError)
	assert.Equal(t, service.CIReportBaselineErrorNoBaselineRun, finished.Runs[0].BaselineError.Code,
		"a search that reaches a root commit is complete")

	// Backfill brings in the missing commit, with a run on it.
	ciSubmit(t, ing, ctx, "gap-run", "gap", 10)
	repaired := report("head-run")

	assert.Nil(t, repaired.Runs[0].BaselineError)
	require.NotNil(t, repaired.Runs[0].BaselineRunID)
	assert.Equal(t, "gap-run", *repaired.Runs[0].BaselineRunID)
}

func TestCIReportTreatsAnUnenrichedAncestorAsIncomplete(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{
		"head": ciCommitInfo("head", new("bare"), "head", t0.Add(48*time.Hour)),
		"gap":  ciCommitInfo("gap", nil, "gap", t0),
	}
	ing := service.NewIngester(store, provider)
	// bare is known only by its SHA: no parent, timestamp, or fork point yet.
	bareID, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{Repository: testRepo, Sha: "bare"})
	require.NoError(t, err)
	ciSubmit(t, ing, ctx, "head-run", "head", 10)
	reporter := service.NewCIReporter(store, "")
	report := func() *service.CIReport {
		t.Helper()
		out, err := reporter.Report(ctx, service.CIReportQuery{RunIDs: []string{"head-run"}, Baseline: service.CIReportBaselineParent})
		require.NoError(t, err)
		require.Len(t, out.Runs, 1)
		return out
	}

	unenriched := report()
	assert.Equal(t, service.CIReportStatusActionRequired, unenriched.Status)
	require.NotNil(t, unenriched.Runs[0].BaselineError)
	assert.Equal(t, service.CIReportBaselineErrorIncompleteAncestry, unenriched.Runs[0].BaselineError.Code,
		"a commit known only by its SHA is not a root")

	// A commit repair fills bare in, and its parent has a run.
	ciSubmit(t, ing, ctx, "gap-run", "gap", 10)
	updated, err := store.UpdateUnknownCommit(ctx, storage.UpdateUnknownCommitParams{
		ID: bareID, Parent: new("gap"), ForkPointSha: new("bare"), Timestamp: t0.Add(24 * time.Hour), Message: "bare",
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, updated)
	repaired := report()

	assert.Nil(t, repaired.Runs[0].BaselineError)
	require.NotNil(t, repaired.Runs[0].BaselineRunID)
	assert.Equal(t, "gap-run", *repaired.Runs[0].BaselineRunID)
}

func ciSubmitNamed(t *testing.T, ing *service.Ingester, ctx context.Context, runID, sha, name string, ts time.Time, value float64) *service.Result {
	t.Helper()
	req := machineReq(samples(value, value+0.1, value+0.2), "s")
	req.Tags = map[string]any{"name": name, "source": "test"}
	req.RunID = runID
	req.BatchID = runID + "-" + name
	req.Timestamp = ts
	req.GitHub.Commit = sha
	res, err := ing.Submit(ctx, req)
	require.NoError(t, err)
	return res
}

func ciSubmitErrorNamed(t *testing.T, ing *service.Ingester, ctx context.Context, runID, sha, name string, ts time.Time) *service.Result {
	t.Helper()
	req := machineReq(nil, "")
	req.Stats = nil
	req.Error = service.JSONObject{Present: true, Value: map[string]any{"message": "runner lost network"}}
	req.Tags = map[string]any{"name": name, "source": "test"}
	req.RunID = runID
	req.BatchID = runID + "-" + name + "-err"
	req.Timestamp = ts
	req.GitHub.Commit = sha
	res, err := ing.Submit(ctx, req)
	require.NoError(t, err)
	return res
}

func TestCIReportSkipsFailedBaselineOnForkPointAndDetectsRegression(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{}
	ing := service.NewIngester(store, provider)

	var parent *string
	for i := range 12 {
		sha := fmt.Sprintf("main-%02d", i)
		ts := t0.Add(time.Duration(i) * 24 * time.Hour)
		provider[sha] = ciCommitInfo(sha, parent, sha, ts)
		val := []float64{10, 10.2, 9.8}[i%3]
		ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts, val)
		ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, val)
		parent = &sha
	}
	failedTS := t0.Add(12 * 24 * time.Hour)
	provider["main-failed"] = ciCommitInfo("main-failed", parent, "main-failed", failedTS)
	ciSubmitNamed(t, ing, ctx, "run-main-failed", "main-failed", "write", failedTS, 10)
	ciSubmitErrorNamed(t, ing, ctx, "run-main-failed", "main-failed", "parse", failedTS)

	prTS := t0.Add(13 * 24 * time.Hour)
	provider["pr-slow"] = ciCommitInfo("pr-slow", new("main-failed"), "main-failed", prTS)
	ciSubmitNamed(t, ing, ctx, "pr-run", "pr-slow", "write", prTS, 10)
	ciSubmitNamed(t, ing, ctx, "pr-run", "pr-slow", "parse", prTS, 20)

	report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "pr-slow",
		Baseline:   service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)

	assert.Equal(t, service.CIReportStatusFailure, report.Status)
	assert.Equal(t, 1, report.Summary.Regressions)
	assert.Zero(t, report.Summary.NotComparable)
	require.Len(t, report.Runs, 1)
	require.NotNil(t, report.Runs[0].BaselineCommit)
	assert.Equal(t, "main-failed", report.Runs[0].BaselineCommit.Sha,
		"primary baseline stays on main-failed for healthy benchmarks")
	assert.Empty(t, report.Runs[0].CommitsSkipped)
	byName := map[string]service.CIReportComparison{}
	for _, comp := range report.Runs[0].Comparisons {
		byName[comp.Name] = comp
	}
	assert.Equal(t, service.CIReportRowStatusRegressed, byName["parse"].Status)
	require.NotNil(t, byName["parse"].Baseline)
	require.NotNil(t, byName["parse"].Baseline.CommitSHA)
	assert.Equal(t, "main-11", *byName["parse"].Baseline.CommitSHA,
		"failed parse on main-failed falls back to its last good commit")
	assert.Equal(t, service.CIReportRowStatusStable, byName["write"].Status)
	require.NotNil(t, byName["write"].Baseline)
	require.NotNil(t, byName["write"].Baseline.CommitSHA)
	assert.Equal(t, "main-failed", *byName["write"].Baseline.CommitSHA)

	// A PR that only ran the failed benchmark also skips main-failed instead of
	// stopping on the failed result.
	provider["pr-parse-only"] = ciCommitInfo("pr-parse-only", new("main-failed"), "main-failed", prTS.Add(time.Hour))
	ciSubmitNamed(t, ing, ctx, "pr-parse-only-run", "pr-parse-only", "parse", prTS.Add(time.Hour), 20)

	singleReport, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "pr-parse-only",
		Baseline:   service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)
	assert.Equal(t, service.CIReportStatusFailure, singleReport.Status)
	require.Len(t, singleReport.Runs, 1)
	require.NotNil(t, singleReport.Runs[0].BaselineCommit)
	assert.Equal(t, "main-11", singleReport.Runs[0].BaselineCommit.Sha)
	assert.Equal(t, []string{"main-failed"}, singleReport.Runs[0].CommitsSkipped)

	// When every ancestor only has failed results for the benchmark, no usable
	// baseline exists and the report requires action.
	provider["pr-never-passed"] = ciCommitInfo("pr-never-passed", new("main-failed"), "main-failed", prTS.Add(2*time.Hour))
	ciSubmitErrorNamed(t, ing, ctx, "run-main-failed", "main-failed", "only-failed", failedTS)
	ciSubmitNamed(t, ing, ctx, "pr-never-passed-run", "pr-never-passed", "only-failed", prTS.Add(2*time.Hour), 20)

	noGoodReport, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo,
		CommitSHA:  "pr-never-passed",
		Baseline:   service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)
	assert.Equal(t, service.CIReportStatusActionRequired, noGoodReport.Status)
	assert.Equal(t, 1, noGoodReport.Summary.MissingBaseline)
	require.Len(t, noGoodReport.Runs, 1)
	assert.Nil(t, noGoodReport.Runs[0].BaselineRunID)
	require.NotNil(t, noGoodReport.Runs[0].BaselineError)
	assert.Equal(t, service.CIReportBaselineErrorNoBaselineRun, noGoodReport.Runs[0].BaselineError.Code)
}

func TestCIReportUsesLastGoodMeasurementWhenLaterBaselineMeasurementFails(t *testing.T) {
	for _, failedLast := range []bool{false, true} {
		name := "failed first"
		if failedLast {
			name = "failed last"
		}
		t.Run(name, func(t *testing.T) {
			_, store, _, ctx := newIngester(t)
			t0 := time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
			provider := ciCommitProvider{}
			ing := service.NewIngester(store, provider)

			var parent *string
			for i := range 11 {
				sha := fmt.Sprintf("main-%02d", i)
				ts := t0.Add(time.Duration(i) * 24 * time.Hour)
				provider[sha] = ciCommitInfo(sha, parent, sha, ts)
				val := []float64{10, 10.2, 9.8}[i%3]
				ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts, val)
				parent = &sha
			}
			baseTS := t0.Add(11 * 24 * time.Hour)
			provider["main-multi"] = ciCommitInfo("main-multi", parent, "main-multi", baseTS)
			var goodID string
			if failedLast {
				ciSubmitNamed(t, ing, ctx, "run-main-multi", "main-multi", "parse", baseTS, 10.0)
				goodID = ciSubmitNamed(t, ing, ctx, "run-main-multi", "main-multi", "parse", baseTS.Add(time.Minute), 10.1).ID
				ciSubmitErrorNamed(t, ing, ctx, "run-main-multi", "main-multi", "parse", baseTS.Add(2*time.Minute))
			} else {
				ciSubmitErrorNamed(t, ing, ctx, "run-main-multi", "main-multi", "parse", baseTS)
				ciSubmitNamed(t, ing, ctx, "run-main-multi", "main-multi", "parse", baseTS.Add(time.Minute), 10.0)
				goodID = ciSubmitNamed(t, ing, ctx, "run-main-multi", "main-multi", "parse", baseTS.Add(2*time.Minute), 10.1).ID
			}

			prTS := t0.Add(12 * 24 * time.Hour)
			provider["pr-slow"] = ciCommitInfo("pr-slow", new("main-multi"), "main-multi", prTS)
			ciSubmitNamed(t, ing, ctx, "pr-run", "pr-slow", "parse", prTS, 20.0)

			report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
				Repository: testRepo,
				CommitSHA:  "pr-slow",
				Baseline:   service.CIReportBaselineForkPoint,
			})
			require.NoError(t, err)

			assert.Equal(t, service.CIReportStatusFailure, report.Status)
			assert.Equal(t, 1, report.Summary.Regressions)
			require.Len(t, report.Runs, 1)
			require.Len(t, report.Runs[0].Comparisons, 1)
			comp := report.Runs[0].Comparisons[0]
			assert.Equal(t, service.CIReportRowStatusRegressed, comp.Status)
			require.NotNil(t, comp.Baseline)
			assert.Equal(t, goodID, comp.Baseline.ResultID)
		})
	}
}

func TestCIReportNotComparableRequiresActionUnlessRegressionWins(t *testing.T) {
	t.Run("unit mismatch alongside stable row requires action", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 11 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			val := []float64{10, 10.2, 9.8}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, val)
			parent = &sha
		}
		baseTS := t0.Add(11 * 24 * time.Hour)
		provider["main-base"] = ciCommitInfo("main-base", parent, "main-base", baseTS)
		ciSubmitNamed(t, ing, ctx, "run-base", "main-base", "write", baseTS, 10)
		nsReq := machineReq(samples(1000, 1010, 1020), "ns")
		nsReq.Tags = map[string]any{"name": "parse", "source": "test"}
		nsReq.RunID, nsReq.BatchID, nsReq.Timestamp, nsReq.GitHub.Commit = "run-base", "run-base-parse", baseTS, "main-base"
		_, err := ing.Submit(ctx, nsReq)
		require.NoError(t, err)

		prTS := t0.Add(12 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", new("main-base"), "main-base", prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 10)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		assert.Equal(t, "benchmark results are not comparable", report.StatusReason)
		assert.Equal(t, 1, report.Summary.Analyzed)
		assert.Equal(t, 1, report.Summary.NotComparable)
	})

	t.Run("explicit failed baseline requires action", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 11 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			val := []float64{10, 10.2, 9.8}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, val)
			parent = &sha
		}
		baseTS := t0.Add(11 * 24 * time.Hour)
		provider["main-base"] = ciCommitInfo("main-base", parent, "main-base", baseTS)
		ciSubmitNamed(t, ing, ctx, "run-base", "main-base", "write", baseTS, 10)
		failedBase := ciSubmitErrorNamed(t, ing, ctx, "run-base", "main-base", "parse", baseTS)

		prTS := t0.Add(12 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", new("main-base"), "main-base", prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 10)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			RunIDs: []string{"pr-run"}, BaselineRunIDs: []string{"run-base"},
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		assert.Equal(t, "benchmark results are not comparable", report.StatusReason)
		assert.Equal(t, 1, report.Summary.NotComparable)
		byName := map[string]service.CIReportComparison{}
		for _, comp := range report.Runs[0].Comparisons {
			byName[comp.Name] = comp
		}
		assert.Equal(t, service.CIReportRowStatusNotComparable, byName["parse"].Status)
		require.NotNil(t, byName["parse"].Baseline)
		assert.Equal(t, failedBase.ID, byName["parse"].Baseline.ResultID)
	})

	t.Run("regression takes precedence over not comparable", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 11 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			val := []float64{10, 10.2, 9.8}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, val)
			parent = &sha
		}
		baseTS := t0.Add(11 * 24 * time.Hour)
		provider["main-base"] = ciCommitInfo("main-base", parent, "main-base", baseTS)
		ciSubmitNamed(t, ing, ctx, "run-base", "main-base", "write", baseTS, 10)
		ciSubmitErrorNamed(t, ing, ctx, "run-base", "main-base", "parse", baseTS)

		prTS := t0.Add(12 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", new("main-base"), "main-base", prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 25)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			RunIDs: []string{"pr-run"}, BaselineRunIDs: []string{"run-base"},
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusFailure, report.Status)
		assert.Equal(t, 1, report.Summary.Regressions)
		assert.Equal(t, 1, report.Summary.NotComparable)
	})

	t.Run("winning partial baseline falls back per benchmark when older good result exists", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 11 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			val := []float64{10, 10.2, 9.8}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, val)
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts, val)
			parent = &sha
		}
		newerTS := t0.Add(11 * 24 * time.Hour)
		provider["main-newer"] = ciCommitInfo("main-newer", parent, "main-newer", newerTS)
		ciSubmitNamed(t, ing, ctx, "run-newer", "main-newer", "write", newerTS, 10)
		ciSubmitNamed(t, ing, ctx, "run-newer", "main-newer", "extra-1", newerTS, 5)
		ciSubmitNamed(t, ing, ctx, "run-newer", "main-newer", "extra-2", newerTS, 5)
		ciSubmitErrorNamed(t, ing, ctx, "run-newer", "main-newer", "parse", newerTS)

		prTS := t0.Add(12 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", new("main-newer"), "main-newer", prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 10)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "extra-1", prTS, 5)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "extra-2", prTS, 5)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusFailure, report.Status)
		assert.Equal(t, 1, report.Summary.Regressions)
		assert.Zero(t, report.Summary.NotComparable)
		require.Len(t, report.Runs, 1)
		assert.Equal(t, "main-newer", report.Runs[0].BaselineCommit.Sha)
		byName := map[string]service.CIReportComparison{}
		for _, comp := range report.Runs[0].Comparisons {
			byName[comp.Name] = comp
		}
		assert.Equal(t, service.CIReportRowStatusRegressed, byName["parse"].Status)
		require.NotNil(t, byName["parse"].Baseline)
		require.NotNil(t, byName["parse"].Baseline.CommitSHA)
		assert.Equal(t, "main-10", *byName["parse"].Baseline.CommitSHA)
		require.NotNil(t, byName["write"].Baseline)
		require.NotNil(t, byName["write"].Baseline.CommitSHA)
		assert.Equal(t, "main-newer", *byName["write"].Baseline.CommitSHA)
	})

	t.Run("failed benchmark with no good ancestor requires action", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 11 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			val := []float64{10, 10.2, 9.8}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, val)
			ciSubmitErrorNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts)
			parent = &sha
		}
		prTS := t0.Add(11 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", parent, *parent, prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 10)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
		assert.Equal(t, "benchmark results are not comparable", report.StatusReason)
		assert.Equal(t, 1, report.Summary.NotComparable)
		assert.Equal(t, 1, report.Summary.Analyzed)
	})
}

func TestCIReportPerBenchmarkFallbackKeepsOtherBenchmarksOnLatestBaseline(t *testing.T) {
	t.Run("catches regression on another benchmark that sped up while parse failed", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 7, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 12 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			delta := []float64{0, 0.2, -0.2}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts, 10+delta)
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, 20+delta)
			parent = &sha
		}
		// At main-12, write speeds up from 20s to 10s (new distribution), and
		// parse begins failing across main-12..main-25.
		for i := 12; i <= 25; i++ {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			delta := []float64{0, 0.2, -0.2}[i%3]
			req := machineReq(samples(10+delta, 10.1+delta, 10.2+delta), "s")
			req.Tags = map[string]any{"name": "write", "source": "test"}
			req.RunID, req.BatchID, req.Timestamp, req.GitHub.Commit = "run-"+sha, "run-"+sha+"-write", ts, sha
			if i == 12 {
				req.ChangeAnnotations = map[string]any{"begins_distribution_change": true}
			}
			_, err := ing.Submit(ctx, req)
			require.NoError(t, err)
			ciSubmitErrorNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts)
			parent = &sha
		}

		// PR branches from main-25, restores parse, and regresses write back to 20s.
		prTS := t0.Add(26 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", parent, *parent, prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 10)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusFailure, report.Status)
		assert.Equal(t, 1, report.Summary.Regressions)
		require.Len(t, report.Runs, 1)
		assert.Equal(t, "main-25", report.Runs[0].BaselineCommit.Sha)
		byName := map[string]service.CIReportComparison{}
		for _, comp := range report.Runs[0].Comparisons {
			byName[comp.Name] = comp
		}
		assert.Equal(t, service.CIReportRowStatusRegressed, byName["write"].Status)
		assert.Equal(t, "main-25", *byName["write"].Baseline.CommitSHA)
		assert.Equal(t, service.CIReportRowStatusStable, byName["parse"].Status)
		assert.Equal(t, "main-11", *byName["parse"].Baseline.CommitSHA)
	})

	t.Run("does not blame PR for slowdown on main while parse failed", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 7, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		var parent *string
		for i := range 12 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			delta := []float64{0, 0.2, -0.2}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts, 10+delta)
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, 10+delta)
			parent = &sha
		}
		// At main-12, write slows down on main to 20s while parse fails.
		for i := 12; i <= 25; i++ {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			delta := []float64{0, 0.2, -0.2}[i%3]
			ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, 20+delta)
			ciSubmitErrorNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts)
			parent = &sha
		}

		// PR branches from main-25 and leaves write unchanged at 20s.
		prTS := t0.Add(26 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", parent, *parent, prTS)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "parse", prTS, 10)
		ciSubmitNamed(t, ing, ctx, "pr-run", "pr", "write", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusSuccess, report.Status)
		assert.Zero(t, report.Summary.Regressions)
		byName := map[string]service.CIReportComparison{}
		for _, comp := range report.Runs[0].Comparisons {
			byName[comp.Name] = comp
		}
		assert.Equal(t, service.CIReportRowStatusStable, byName["write"].Status)
		assert.Equal(t, "main-25", *byName["write"].Baseline.CommitSHA)
		assert.Equal(t, service.CIReportRowStatusStable, byName["parse"].Status)
		assert.Equal(t, "main-11", *byName["parse"].Baseline.CommitSHA)
	})

	t.Run("fallback prefers newer usable commit over older run with same reason", func(t *testing.T) {
		_, store, _, ctx := newIngester(t)
		t0 := time.Date(2024, 7, 1, 0, 0, 0, 0, time.UTC)
		provider := ciCommitProvider{}
		ing := service.NewIngester(store, provider)

		submitReason := func(runID, sha, name, reason string, ts time.Time, value float64) {
			t.Helper()
			req := machineReq(samples(value, value+0.1, value+0.2), "s")
			req.Tags = map[string]any{"name": name, "source": "test"}
			req.RunID, req.BatchID, req.RunReason, req.Timestamp, req.GitHub.Commit = runID, runID+"-"+name, reason, ts, sha
			_, err := ing.Submit(ctx, req)
			require.NoError(t, err)
		}

		var parent *string
		for i := range 11 {
			sha := fmt.Sprintf("main-%02d", i)
			ts := t0.Add(time.Duration(i) * 24 * time.Hour)
			provider[sha] = ciCommitInfo(sha, parent, sha, ts)
			delta := []float64{0, 0.2, -0.2}[i%3]
			submitReason("run-"+sha, sha, "parse", "commit", ts, 10+delta)
			submitReason("run-"+sha, sha, "write", "commit", ts, 10+delta)
			parent = &sha
		}
		// On main-11, the scheduled "commit" run fails parse, then a manual rerun
		// on main-11 records parse at 20s.
		baseTS := t0.Add(11 * 24 * time.Hour)
		provider["main-11"] = ciCommitInfo("main-11", parent, "main-11", baseTS)
		submitReason("run-main-11", "main-11", "write", "commit", baseTS, 10)
		errReq := machineReq(nil, "")
		errReq.Stats = nil
		errReq.Error = service.JSONObject{Present: true, Value: map[string]any{"message": "timeout"}}
		errReq.Tags = map[string]any{"name": "parse", "source": "test"}
		errReq.RunID, errReq.BatchID, errReq.RunReason, errReq.Timestamp, errReq.GitHub.Commit = "run-main-11", "run-main-11-parse", "commit", baseTS, "main-11"
		_, err := ing.Submit(ctx, errReq)
		require.NoError(t, err)
		submitReason("rerun-main-11", "main-11", "parse", "manual", baseTS.Add(time.Minute), 20)

		prTS := t0.Add(12 * 24 * time.Hour)
		provider["pr"] = ciCommitInfo("pr", new("main-11"), "main-11", prTS)
		submitReason("pr-run", "pr", "write", "commit", prTS, 10)
		submitReason("pr-run", "pr", "parse", "commit", prTS, 20)

		report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
			Repository: testRepo, CommitSHA: "pr", Baseline: service.CIReportBaselineForkPoint,
		})
		require.NoError(t, err)

		assert.Equal(t, service.CIReportStatusSuccess, report.Status)
		byName := map[string]service.CIReportComparison{}
		for _, comp := range report.Runs[0].Comparisons {
			byName[comp.Name] = comp
		}
		assert.Equal(t, service.CIReportRowStatusStable, byName["parse"].Status)
		require.NotNil(t, byName["parse"].Baseline)
		assert.Equal(t, "rerun-main-11", byName["parse"].Baseline.RunID)
		assert.Equal(t, "main-11", *byName["parse"].Baseline.CommitSHA)
	})
}

func TestCIReportErroredContenderRowDoesNotMoveOtherBenchmarksBaseline(t *testing.T) {
	_, store, _, ctx := newIngester(t)
	t0 := time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
	provider := ciCommitProvider{}
	ing := service.NewIngester(store, provider)

	var parent *string
	for i := range 12 {
		sha := fmt.Sprintf("main-%02d", i)
		ts := t0.Add(time.Duration(i) * 24 * time.Hour)
		provider[sha] = ciCommitInfo(sha, parent, sha, ts)
		delta := []float64{0, 0.2, -0.2}[i%3]
		ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "parse", ts, 10+delta)
		ciSubmitNamed(t, ing, ctx, "run-"+sha, sha, "write", ts, 20+delta)
		parent = &sha
	}
	// On main-12..main-25, parse is absent while write speeds up from 20s to 10s.
	// If findBaselineRun counted the contender's errored parse row, main-11
	// (2 matching fingerprints) would beat main-25 (1 matching fingerprint) and
	// hide the write regression.
	for i := 12; i <= 25; i++ {
		sha := fmt.Sprintf("main-%02d", i)
		ts := t0.Add(time.Duration(i) * 24 * time.Hour)
		provider[sha] = ciCommitInfo(sha, parent, sha, ts)
		delta := []float64{0, 0.2, -0.2}[i%3]
		req := machineReq(samples(10+delta, 10.1+delta, 10.2+delta), "s")
		req.Tags = map[string]any{"name": "write", "source": "test"}
		req.RunID, req.BatchID, req.Timestamp, req.GitHub.Commit = "run-"+sha, "run-"+sha+"-write", ts, sha
		if i == 12 {
			req.ChangeAnnotations = map[string]any{"begins_distribution_change": true}
		}
		_, err := ing.Submit(ctx, req)
		require.NoError(t, err)
		parent = &sha
	}

	// PR fails parse and regresses write back to 20s: write must still
	// compare against main-25 and report regressed.
	prTS := t0.Add(26 * 24 * time.Hour)
	provider["pr-mixed"] = ciCommitInfo("pr-mixed", parent, *parent, prTS)
	ciSubmitErrorNamed(t, ing, ctx, "pr-mixed-run", "pr-mixed", "parse", prTS)
	ciSubmitNamed(t, ing, ctx, "pr-mixed-run", "pr-mixed", "write", prTS, 20)

	report, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo, CommitSHA: "pr-mixed", Baseline: service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)
	assert.Equal(t, service.CIReportStatusActionRequired, report.Status)
	assert.Equal(t, 1, report.Summary.BenchmarkErrors)
	assert.Equal(t, 1, report.Summary.Regressions)
	require.Len(t, report.Runs, 1)
	assert.Equal(t, "main-25", report.Runs[0].BaselineCommit.Sha)
	byName := map[string]service.CIReportComparison{}
	for _, comp := range report.Runs[0].Comparisons {
		byName[comp.Name] = comp
	}
	assert.Equal(t, service.CIReportRowStatusRegressed, byName["write"].Status)
	assert.Equal(t, "main-25", *byName["write"].Baseline.CommitSHA)
	assert.Equal(t, service.CIReportRowStatusErrored, byName["parse"].Status)

	// A contender run where every benchmark errored reports benchmark errors
	// without a spurious no_baseline_run baseline error.
	provider["pr-all-err"] = ciCommitInfo("pr-all-err", parent, *parent, prTS.Add(time.Hour))
	ciSubmitErrorNamed(t, ing, ctx, "pr-all-err-run", "pr-all-err", "parse", prTS.Add(time.Hour))

	allErr, err := service.NewCIReporter(store, "").Report(ctx, service.CIReportQuery{
		Repository: testRepo, CommitSHA: "pr-all-err", Baseline: service.CIReportBaselineForkPoint,
	})
	require.NoError(t, err)
	assert.Equal(t, service.CIReportStatusActionRequired, allErr.Status)
	assert.Equal(t, "benchmark errors require inspection", allErr.StatusReason)
	assert.Equal(t, 1, allErr.Summary.BenchmarkErrors)
	require.Len(t, allErr.Runs, 1)
	assert.Nil(t, allErr.Runs[0].BaselineRunID)
	assert.Nil(t, allErr.Runs[0].BaselineError)
}
