package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

const CIReportMaxComparisonRows = 5000
const CIReportBaselineAncestorLimit = 20

type CIReportStatus string

const (
	CIReportStatusSuccess        CIReportStatus = "success"
	CIReportStatusFailure        CIReportStatus = "failure"
	CIReportStatusActionRequired CIReportStatus = "action_required"
	CIReportStatusSkipped        CIReportStatus = "skipped"
)

type CIReportBaseline string

const (
	CIReportBaselineForkPoint     CIReportBaseline = "fork_point"
	CIReportBaselineParent        CIReportBaseline = "parent"
	CIReportBaselineLatestDefault CIReportBaseline = "latest_default"
	CIReportBaselineExplicitRun   CIReportBaseline = "explicit_run"
)

const (
	CIReportRowStatusRegressed       = statusRegressed
	CIReportRowStatusImproved        = statusImproved
	CIReportRowStatusStable          = statusStable
	CIReportRowStatusInsufficient    = statusInsufficient
	CIReportRowStatusErrored         = "errored"
	CIReportRowStatusMissingBaseline = "missing_baseline"
	CIReportRowStatusNotComparable   = "not_comparable"
)

const (
	CIReportBaselineErrorMissingCommitMetadata = "missing_commit_metadata"
	CIReportBaselineErrorNoBaselineRun         = "no_baseline_run"
	// CIReportBaselineErrorIncompleteAncestry means the search ran out of
	// known ancestors before its limit: a commit's parent is not in BenchDB
	// yet. Backfilling the ancestry lets the search continue.
	CIReportBaselineErrorIncompleteAncestry   = "incomplete_ancestry"
	CIReportBaselineErrorUnknownParent        = "unknown_parent"
	CIReportBaselineErrorUnknownForkPoint     = "unknown_fork_point"
	CIReportBaselineErrorDefaultBranchRun     = "default_branch_run"
	CIReportBaselineErrorUnknownLatestDefault = "unknown_latest_default"
	CIReportBaselineErrorUnknownCandidate     = "unknown_baseline_candidate"
	CIReportBaselineErrorExplicitRunNotFound  = "explicit_baseline_run_not_found"
	CIReportBaselineErrorAmbiguousBaselineRun = "ambiguous_baseline_run"
)

type CIReportQuery struct {
	Repository     string
	CommitSHA      string
	RunIDs         []string
	BaselineRunIDs []string
	Baseline       CIReportBaseline
	Threshold      float64
	ThresholdZ     float64
	PublicBaseURL  string
}

type CIReport struct {
	Evaluation      int                  `json:"evaluation,omitempty" doc:"Saved evaluation number; original reports use 1."`
	BaselineRunID   *string              `json:"baseline_run_id,omitempty" doc:"Resolved baseline run for a saved report."`
	EvaluatedAt     *time.Time           `json:"evaluated_at,omitempty"`
	AnalysisVersion int                  `json:"analysis_version,omitempty"`
	Repository      string               `json:"repository"`
	CommitSHA       *string              `json:"commit_sha"`
	SelectedRunIDs  []string             `json:"selected_run_ids"`
	MissingRunIDs   []string             `json:"missing_run_ids"`
	Baseline        CIReportBaseline     `json:"baseline"`
	Status          CIReportStatus       `json:"status" enum:"success,failure,action_required,skipped"`
	StatusReason    string               `json:"status_reason"`
	Threshold       float64              `json:"threshold"`
	ThresholdZ      float64              `json:"threshold_z"`
	Summary         CIReportSummary      `json:"summary"`
	Runs            []CIReportRun        `json:"runs"`
	ReportURL       string               `json:"report_url"`
	Comparisons     []CIReportComparison `json:"-"`
	// baselineDependencies is what each run's baseline search read, by run
	// ID, for deciding which later default-branch changes can alter the
	// report. It is never saved with a report.
	baselineDependencies map[string]ciReportBaselineDependency
}

type CIReportSummary struct {
	Runs              int `json:"runs"`
	MissingRuns       int `json:"missing_runs"`
	ContenderResults  int `json:"contender_results"`
	Compared          int `json:"compared"`
	Analyzed          int `json:"analyzed"`
	Regressions       int `json:"regressions"`
	Improvements      int `json:"improvements"`
	BenchmarkErrors   int `json:"benchmark_errors"`
	MissingBaseline   int `json:"missing_baseline"`
	NotComparable     int `json:"not_comparable"`
	commitlessRuns    int
	baselineErrors    int
	baselineActionErr int
	insufficient      int
	stable            int
}

type CIReportRun struct {
	RunID          string                 `json:"run_id"`
	RunTags        map[string]any         `json:"run_tags"`
	RunReason      *string                `json:"run_reason"`
	Commit         *Commit                `json:"commit"`
	BaselineRunID  *string                `json:"baseline_run_id"`
	BaselineCommit *Commit                `json:"baseline_commit"`
	CommitsSkipped []string               `json:"commits_skipped"`
	BaselineError  *CIReportBaselineError `json:"baseline_error"`
	Comparisons    []CIReportComparison   `json:"comparisons"`
}

// ciReportBaselineDependency is the default-branch evidence a run's baseline
// search read: every ancestry commit it examined, since a candidate at any
// depth can outrank the one it chose, and the chosen baseline's commit time,
// which caps the history the analysis reads. A result on another commit,
// committed after historyUntil, changes neither. The zero value is unbounded:
// the search depended on commits it could not enumerate.
type ciReportBaselineDependency struct {
	bounded      bool
	commitIDs    []string
	historyUntil *time.Time
}

// examine records an ancestry the search ranked. One that ended before its
// limit at a commit BenchDB does not fully know leaves the search unbounded,
// whether or not it found a baseline.
func (d *ciReportBaselineDependency) examine(ancestry []storage.CIReportCommitRow) {
	if !ciReportAncestryComplete(ancestry) {
		d.bounded = false
	}
	for _, c := range ancestry {
		d.commitIDs = append(d.commitIDs, c.CommitID)
	}
}

// ciReportAncestryComplete reports whether a baseline search saw every commit
// it could have used: it reached its limit or the repository's root.
// noBaselineRunError applies the same test.
func ciReportAncestryComplete(ancestry []storage.CIReportCommitRow) bool {
	if len(ancestry) == 0 {
		return false
	}
	if len(ancestry) >= CIReportBaselineAncestorLimit {
		return true
	}
	last := ancestry[len(ancestry)-1]
	return (last.Parent == nil || *last.Parent == "") && (last.Timestamp != nil || last.ForkPointSha != nil)
}

type CIReportComparison struct {
	HistoryPoints      *int                  `json:"history_points,omitempty" doc:"Results available to the statistical analysis at the baseline commit."`
	HistoryRequired    int                   `json:"history_required,omitempty" doc:"Minimum history results required for statistical analysis."`
	Status             string                `json:"status" enum:"regressed,improved,stable,insufficient,errored,missing_baseline,not_comparable"`
	Name               string                `json:"name"`
	Tags               map[string]any        `json:"tags"`
	Context            map[string]any        `json:"context"`
	Info               map[string]any        `json:"info"`
	Hardware           Hardware              `json:"hardware"`
	HistoryFingerprint string                `json:"history_fingerprint"`
	Unit               *string               `json:"unit"`
	LessIsBetter       *bool                 `json:"less_is_better"`
	Contender          CIReportSide          `json:"contender"`
	Baseline           *CIReportBaselineSide `json:"baseline"`
	Analysis           *CIReportAnalysis     `json:"analysis"`
	Error              NullableObject        `json:"error" nullable:"true"`
	Reason             *string               `json:"reason,omitempty"`
	Links              CIReportRowLinks      `json:"links"`
}

// CIReportAnalysis has the same wire shape as CompareAnalysis, but is nullable
// in CI report rows where comparison is not attempted or not comparable. Keeping
// it separate avoids marking the compare endpoint's non-null analysis nullable.
type CIReportAnalysis struct {
	_              struct{}          `json:"-" nullable:"true"`
	Pairwise       *PairwiseAnalysis `json:"pairwise"`
	LookbackZScore *LookbackAnalysis `json:"lookback_z_score"`
}

type CIReportSide struct {
	ResultID                 string         `json:"result_id"`
	RunID                    string         `json:"run_id"`
	ResultTimestamp          time.Time      `json:"result_timestamp"`
	CommitSHA                *string        `json:"commit_sha"`
	CommitTimestamp          *time.Time     `json:"commit_timestamp"`
	Error                    NullableObject `json:"error" nullable:"true"`
	SVS                      *float64       `json:"single_value_summary"`
	SVSType                  string         `json:"single_value_summary_type"`
	BeginsDistributionChange bool           `json:"begins_distribution_change"`
}

// CIReportBaselineSide is nullable when a contender row has no baseline. It
// omits the contender-only error object so generated clients can model the
// nullable ref without tripping over a nested arbitrary-object union.
type CIReportBaselineSide struct {
	_               struct{}   `json:"-" nullable:"true"`
	ResultID        string     `json:"result_id"`
	RunID           string     `json:"run_id"`
	ResultTimestamp time.Time  `json:"result_timestamp"`
	CommitSHA       *string    `json:"commit_sha"`
	CommitTimestamp *time.Time `json:"commit_timestamp"`
	SVS             *float64   `json:"single_value_summary"`
	SVSType         string     `json:"single_value_summary_type"`
	// Unit is the baseline result's own unit. It differs from the row's unit
	// when the row is not comparable because the units differ.
	Unit *string `json:"unit"`
}

type CIReportRowLinks struct {
	Result  string `json:"result"`
	Compare string `json:"compare,omitempty"`
	Series  string `json:"series"`
}

type CIReportBaselineError struct {
	_                     struct{}         `json:"-" nullable:"true"`
	Code                  string           `json:"code"`
	Message               string           `json:"message"`
	RunID                 string           `json:"run_id"`
	Baseline              CIReportBaseline `json:"baseline"`
	CommitSHA             *string          `json:"commit_sha"`
	SearchedAncestorLimit int              `json:"searched_ancestor_limit,omitempty"`
	SearchedCommitSHAs    []string         `json:"searched_commit_shas,omitempty"`
}

type CIReporter struct {
	store         storage.Store
	reader        *Reader
	publicBaseURL string
}

func NewCIReporter(store storage.Store, publicBaseURL ...string) *CIReporter {
	baseURL := ""
	if len(publicBaseURL) > 0 {
		baseURL = publicBaseURL[0]
	}
	return &CIReporter{store: store, reader: NewReader(store), publicBaseURL: baseURL}
}

func (r *CIReporter) Report(ctx context.Context, q CIReportQuery) (*CIReport, error) {
	ctx = storage.EnsureReadBudget(ctx, storage.MaxReadBytes)
	baseline := ciReportBaseline(q.Baseline)
	if err := validateExplicitBaselineRunIDs(q); err != nil {
		return nil, err
	}
	if len(q.BaselineRunIDs) > 0 {
		baseline = CIReportBaselineExplicitRun
	} else if !validCIReportBaseline(baseline) {
		return nil, &ValidationError{Message: "invalid baseline"}
	}
	threshold := q.Threshold
	if threshold == 0 {
		threshold = stats.PairwisePercentThresholdDefault
	}
	thresholdZ := q.ThresholdZ
	if thresholdZ == 0 {
		thresholdZ = stats.ZScoreThresholdDefault
	}

	selection, err := r.selectCIReportRuns(ctx, q)
	if err != nil {
		return nil, err
	}

	report := &CIReport{
		Repository:     selection.repository,
		CommitSHA:      selection.commitSHA,
		SelectedRunIDs: ciReportSelectedRunIDs(selection.runs),
		MissingRunIDs:  selection.missingRunIDs,
		Baseline:       baseline,
		Threshold:      threshold,
		ThresholdZ:     thresholdZ,
		ReportURL:      r.ciReportURL(q, selection.repository, selection.commitSHA, baseline, threshold, thresholdZ),
	}
	report.Runs, err = ciReportRunsFromRows(selection.runs)
	if err != nil {
		return nil, err
	}
	report.Summary.Runs = len(report.Runs)
	report.Summary.MissingRuns = len(selection.missingRunIDs)

	if len(selection.runs) == 0 {
		report.Status = CIReportStatusActionRequired
		report.StatusReason = "no runs found for selected commit"
		return report, nil
	}
	if selection.allCommitless {
		report.Summary.commitlessRuns = len(selection.runs)
		report.applyCommitlessBaselineErrors(baseline)
		report.Status = CIReportStatusActionRequired
		report.StatusReason = "selected runs are not connected to commit metadata"
		return report, nil
	}

	runKeys := ciReportRunKeys(selection.runs)
	rowCount, err := r.store.CountCIReportRows(ctx, runKeys)
	if err != nil {
		return nil, fmt.Errorf("count ci report rows: %w", err)
	}
	if rowCount > CIReportMaxComparisonRows {
		return nil, &ValidationError{Message: fmt.Sprintf("comparison row limit exceeded: %d > %d", rowCount, CIReportMaxComparisonRows)}
	}
	report.Summary.ContenderResults = int(rowCount)
	if rowCount == 0 {
		report.Status = CIReportStatusActionRequired
		report.StatusReason = "selected runs contain no benchmark results"
		return report, nil
	}

	contenderRows, err := r.store.SelectCIReportRows(ctx, runKeys, nil)
	if err != nil {
		return nil, fmt.Errorf("select ci report contender rows: %w", err)
	}
	contendersByRun := ciReportRowsByRunID(contenderRows)
	var selections map[string]ciReportBaselineSelection
	if len(q.BaselineRunIDs) > 0 {
		selections, err = r.selectExplicitBaselineRuns(ctx, baseline, q.RunIDs, q.BaselineRunIDs, selection.runs)
	} else {
		selections, err = r.selectBaselineRuns(ctx, baseline, selection.runs, contendersByRun)
	}
	if err != nil {
		return nil, err
	}
	report.applyBaselineSelections(selections)

	baselineRunKeys := ciReportBaselineRunKeys(selections)
	rows, err := r.store.SelectCIReportRows(ctx, runKeys, baselineRunKeys)
	if err != nil {
		return nil, fmt.Errorf("select ci report rows: %w", err)
	}
	report.Comparisons, err = r.assembleComparisons(ctx, rows, selections, threshold, thresholdZ)
	if err != nil {
		return nil, err
	}
	report.attachComparisonsToRuns()
	report.deriveSummaryFromComparisons()
	report.Status = report.deriveStatus()
	report.StatusReason = report.deriveStatusReason()
	return report, nil
}

func validateExplicitBaselineRunIDs(q CIReportQuery) error {
	if len(q.BaselineRunIDs) == 0 {
		return nil
	}
	switch {
	case len(q.RunIDs) == 0:
		return &ValidationError{Message: "baseline_run_ids requires run_ids"}
	case q.Baseline != "":
		return &ValidationError{Message: "baseline cannot be set with baseline_run_ids"}
	case len(q.BaselineRunIDs) != len(q.RunIDs):
		return &ValidationError{Message: "baseline_run_ids must match run_ids count"}
	default:
		return nil
	}
}

// runsByCommits and runsByIDs read each run once, whatever the tags and
// reasons of its results.
func (r *CIReporter) runsByCommits(ctx context.Context, repository string, shas []string) ([]storage.CIReportRunRow, error) {
	rows, err := r.store.SelectCIReportRunsByCommits(ctx, repository, shas)
	if err != nil {
		return nil, err
	}
	return mergeCIReportRuns(rows)
}

func (r *CIReporter) runsByIDs(ctx context.Context, runIDs []string) ([]storage.CIReportRunRow, error) {
	rows, err := r.store.SelectCIReportRunsByIDs(ctx, runIDs)
	if err != nil {
		return nil, err
	}
	return mergeCIReportRuns(rows)
}

// mergeCIReportRuns joins the rows of one run on one commit. CI jobs that
// share a run ID can tag their results differently, for example by shard, and
// the store returns a row for each variant. The merged run keeps the reason
// and the tags that every variant has.
func mergeCIReportRuns(rows []storage.CIReportRunRow) ([]storage.CIReportRunRow, error) {
	type runKey struct{ runID, commitID, repository string }
	out := make([]storage.CIReportRunRow, 0, len(rows))
	index := make(map[runKey]int, len(rows))
	for _, row := range rows {
		key := runKey{row.RunID, metaCommitID(row), commit.NormalizeRepoURL(row.CommitRepoURL)}
		at, seen := index[key]
		if !seen {
			index[key] = len(out)
			out = append(out, row)
			continue
		}
		run := &out[at]
		if derefString(run.RunReason) != derefString(row.RunReason) {
			run.RunReason = nil
		}
		tags, err := jsonObject(run.RunTags)
		if err != nil {
			return nil, err
		}
		others, err := jsonObject(row.RunTags)
		if err != nil {
			return nil, err
		}
		maps.DeleteFunc(tags, func(name string, value any) bool {
			other, ok := others[name]
			return !ok || !reflect.DeepEqual(value, other)
		})
		if run.RunTags, err = json.Marshal(tags, json.Deterministic(true)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type ciReportRunSelection struct {
	repository     string
	commitSHA      *string
	runs           []storage.CIReportRunRow
	missingRunIDs  []string
	allCommitless  bool
	commitSelector bool
}

func (r *CIReporter) selectCIReportRuns(ctx context.Context, q CIReportQuery) (ciReportRunSelection, error) {
	hasRepo := strings.TrimSpace(q.Repository) != ""
	hasCommit := strings.TrimSpace(q.CommitSHA) != ""
	hasRunIDs := len(q.RunIDs) > 0
	if hasRepo != hasCommit {
		return ciReportRunSelection{}, &ValidationError{Message: "repository and commit_sha must be provided together"}
	}
	if !hasRepo && !hasRunIDs {
		return ciReportRunSelection{}, &ValidationError{Message: "provide repository and commit_sha or run_ids"}
	}

	if hasRepo {
		return r.selectCommitModeRuns(ctx, q)
	}
	return r.selectRunOnlyRuns(ctx, q.RunIDs)
}

func (r *CIReporter) selectCommitModeRuns(ctx context.Context, q CIReportQuery) (ciReportRunSelection, error) {
	repository := commit.NormalizeRepoURL(q.Repository)
	sha := strings.TrimSpace(q.CommitSHA)
	rows, err := r.runsByCommits(ctx, repository, []string{sha})
	if err == nil && len(rows) == 0 {
		// Same order as for submissions: the SHA as given, then the full one.
		if sha, err = fullCommitSHA(ctx, r.store, repository, sha); err != nil {
			return ciReportRunSelection{}, err
		}
		rows, err = r.runsByCommits(ctx, repository, []string{sha})
	}
	if err != nil {
		return ciReportRunSelection{}, fmt.Errorf("select ci report runs by commit: %w", err)
	}
	out := ciReportRunSelection{
		repository: repository, commitSHA: &sha, commitSelector: true,
	}
	if len(q.RunIDs) == 0 {
		out.runs = rows
		return out, nil
	}

	out.runs = ciReportFilterRunsByIDs(rows, q.RunIDs)
	out.missingRunIDs = ciReportMissingRunIDs(q.RunIDs, rows)
	return out, nil
}

func (r *CIReporter) selectRunOnlyRuns(ctx context.Context, runIDs []string) (ciReportRunSelection, error) {
	rows, err := r.runsByIDs(ctx, runIDs)
	if err != nil {
		return ciReportRunSelection{}, fmt.Errorf("select ci report runs by ids: %w", err)
	}
	if len(rows) == 0 {
		return ciReportRunSelection{}, ErrNotFound
	}
	repository, commitSHA, allCommitless, err := ciReportValidateRunOnlyRows(rows)
	if err != nil {
		return ciReportRunSelection{}, err
	}
	return ciReportRunSelection{
		repository:    repository,
		commitSHA:     commitSHA,
		runs:          rows,
		missingRunIDs: ciReportMissingRunIDs(runIDs, rows),
		allCommitless: allCommitless,
	}, nil
}

func ciReportValidateRunOnlyRows(rows []storage.CIReportRunRow) (string, *string, bool, error) {
	repository := commit.NormalizeRepoURL(rows[0].CommitRepoURL)
	allCommitless := rows[0].CommitSha == nil
	var commitSHA *string
	if rows[0].CommitSha != nil {
		sha := *rows[0].CommitSha
		commitSHA = &sha
	}

	for _, row := range rows {
		if commit.NormalizeRepoURL(row.CommitRepoURL) != repository {
			return "", nil, false, &ValidationError{Message: "run_ids must share the same repository and commit"}
		}
		rowCommitless := row.CommitSha == nil
		if rowCommitless != allCommitless {
			return "", nil, false, &ValidationError{Message: "run_ids must share the same repository and commit"}
		}
		if allCommitless {
			continue
		}
		if row.CommitRepository == nil || commit.NormalizeRepoURL(*row.CommitRepository) != repository ||
			row.CommitSha == nil || *row.CommitSha != *commitSHA {
			return "", nil, false, &ValidationError{Message: "run_ids must share the same repository and commit"}
		}
	}
	return repository, commitSHA, allCommitless, nil
}

func ciReportMissingRunIDs(explicit []string, rows []storage.CIReportRunRow) []string {
	found := make(map[string]bool, len(rows))
	for _, row := range rows {
		found[row.RunID] = true
	}
	seenMissing := map[string]bool{}
	missing := []string{}
	for _, id := range explicit {
		if found[id] || seenMissing[id] {
			continue
		}
		seenMissing[id] = true
		missing = append(missing, id)
	}
	return missing
}

func ciReportFilterRunsByIDs(rows []storage.CIReportRunRow, runIDs []string) []storage.CIReportRunRow {
	keep := make(map[string]bool, len(runIDs))
	for _, id := range runIDs {
		keep[id] = true
	}
	out := make([]storage.CIReportRunRow, 0, len(rows))
	for _, row := range rows {
		if keep[row.RunID] {
			out = append(out, row)
		}
	}
	return out
}

func ciReportRunsFromRows(rows []storage.CIReportRunRow) ([]CIReportRun, error) {
	runs := make([]CIReportRun, 0, len(rows))
	for _, row := range rows {
		tags, err := jsonObject(row.RunTags)
		if err != nil {
			return nil, err
		}
		if tags == nil {
			tags = map[string]any{}
		}
		runs = append(runs, CIReportRun{
			RunID:     row.RunID,
			RunTags:   tags,
			RunReason: row.RunReason,
			Commit:    ciReportCommitFromRun(row),
		})
	}
	return runs, nil
}

type ciReportBaselineSelection struct {
	runID             string
	contenderCommitID string
	baselineRunID     *string
	baselineCommitID  string
	fallbackBaselines map[string]storage.CIReportRunKey
	commit            *storage.CIReportCommitRow
	commitsSkipped    []string
	baselineError     *CIReportBaselineError
	dependency        ciReportBaselineDependency
}

type ciReportBaselineCandidate struct {
	runID                    string
	commitID                 string
	runReason                *string
	commit                   storage.CIReportCommitRow
	depth                    int
	resultTimestamp          time.Time
	usableTimestamp          time.Time
	matchingFingerprintCount int
	usableFingerprintCount   int
	sameReason               bool
}

func hasComparableContenderRows(rows []storage.CIReportResultRow) bool {
	for _, row := range rows {
		if row.Error == nil {
			return true
		}
	}
	return false
}

func ciReportFallbackRunKeys(fallbacks map[string]ciReportBaselineCandidate) map[string]storage.CIReportRunKey {
	if len(fallbacks) == 0 {
		return nil
	}
	out := make(map[string]storage.CIReportRunKey, len(fallbacks))
	for fp, candidate := range fallbacks {
		out[fp] = storage.CIReportRunKey{RunID: candidate.runID, CommitID: candidate.commitID}
	}
	return out
}

func ciReportLatestCommitTime(primary ciReportBaselineCandidate, fallbacks map[string]ciReportBaselineCandidate) *time.Time {
	latest := primary.commit.Timestamp
	for _, candidate := range fallbacks {
		if candidate.commit.Timestamp == nil {
			continue
		}
		if latest == nil || candidate.commit.Timestamp.After(*latest) {
			latest = candidate.commit.Timestamp
		}
	}
	return latest
}

func (r *CIReporter) selectBaselineRuns(
	ctx context.Context,
	baseline CIReportBaseline,
	runs []storage.CIReportRunRow,
	contendersByRun map[string][]storage.CIReportResultRow,
) (map[string]ciReportBaselineSelection, error) {
	selections := make(map[string]ciReportBaselineSelection, len(runs))
	for _, run := range runs {
		selection := ciReportBaselineSelection{runID: run.RunID}
		if run.CommitID != nil {
			selection.contenderCommitID = *run.CommitID
		}
		if run.CommitSha == nil {
			selections[run.RunID] = selection
			continue
		}
		if !hasComparableContenderRows(contendersByRun[run.RunID]) {
			if baseline == CIReportBaselineForkPoint && knownDefaultBranchRun(run) {
				selection.baselineError = &CIReportBaselineError{
					Code: CIReportBaselineErrorDefaultBranchRun, Message: "contender is already on the default branch",
					RunID: run.RunID, Baseline: baseline, CommitSHA: run.CommitSha,
				}
			} else {
				selection.dependency = ciReportBaselineDependency{bounded: true, commitIDs: []string{}}
			}
			selections[run.RunID] = selection
			continue
		}
		// A merged-main run's recorded base is tried first, so it still finds
		// a baseline when enrichment never recorded the fork point. When a
		// valid base-sha is present and its ancestry is missing or has no
		// baseline run, report that error instead of silently falling back to
		// the fork point and charging changes on main to the pull request.
		dependency := ciReportBaselineDependency{bounded: true}
		if baseline == CIReportBaselineForkPoint && !knownDefaultBranchRun(run) {
			mb, err := r.mergedBaseRun(ctx, run, contendersByRun[run.RunID])
			if err != nil {
				return nil, err
			}
			if mb.baseSHA != "" {
				// A recorded base not in BenchDB yet leaves the search
				// unbounded; its arrival would change it.
				dependency.examine(mb.ancestry)
				if mb.ok {
					runID := mb.candidate.runID
					selection.baselineRunID = &runID
					selection.baselineCommitID = mb.candidate.commitID
					selection.fallbackBaselines = ciReportFallbackRunKeys(mb.fallbacks)
					selection.commit = &mb.candidate.commit
					selection.commitsSkipped = ciReportSkippedCommits(mb.ancestry, mb.candidate.depth)
					dependency.historyUntil = ciReportLatestCommitTime(mb.candidate, mb.fallbacks)
					selection.dependency = dependency
					selections[run.RunID] = selection
					continue
				}
				switch {
				case len(mb.ancestry) == 0:
					selection.baselineError = &CIReportBaselineError{
						Code:      CIReportBaselineErrorUnknownCandidate,
						Message:   fmt.Sprintf("merged base commit %s is not in BenchDB yet", mb.baseSHA),
						RunID:     run.RunID,
						Baseline:  baseline,
						CommitSHA: run.CommitSha,
					}
				case mb.incomplete:
					selection.baselineError = &CIReportBaselineError{
						Code:      CIReportBaselineErrorIncompleteAncestry,
						Message:   fmt.Sprintf("merged base commit %s does not have confirmed default-branch metadata yet", mb.baseSHA),
						RunID:     run.RunID,
						Baseline:  baseline,
						CommitSHA: run.CommitSha,
					}
				default:
					selection.baselineError = noBaselineRunError(run, baseline, mb.ancestry)
				}
				selection.dependency = dependency
				selections[run.RunID] = selection
				continue
			}
		}
		var ancestry []storage.CIReportCommitRow
		repoURL := commit.NormalizeRepoURL(run.CommitRepoURL)
		if baseline == CIReportBaselineParent && isLocalDefaultBranchRun(run) {
			var err error
			ancestry, err = r.store.SelectCIReportDefaultBranchAncestryByTimestamp(
				ctx, repoURL, *run.CommitTimestamp, *run.CommitSha, CIReportBaselineAncestorLimit,
			)
			if err != nil {
				return nil, fmt.Errorf("select ci report default branch ancestry by timestamp: %w", err)
			}
		}
		if len(ancestry) == 0 {
			candidateSHA, candidateErr, err := r.resolveBaselineCandidate(ctx, baseline, run)
			if err != nil {
				return nil, err
			}
			if candidateErr != nil {
				selection.baselineError = candidateErr
				selections[run.RunID] = selection
				continue
			}

			ancestry, err = r.store.SelectCIReportBaselineAncestry(ctx, repoURL, candidateSHA, CIReportBaselineAncestorLimit)
			if err != nil {
				return nil, fmt.Errorf("select ci report baseline ancestry: %w", err)
			}
			if baseline == CIReportBaselineLatestDefault && len(ancestry) == 1 && isLocalDefaultBranchCommit(ancestry[0]) && CIReportBaselineAncestorLimit > 1 {
				earlier, err := r.store.SelectCIReportDefaultBranchAncestryByTimestamp(
					ctx, repoURL, *ancestry[0].Timestamp, ancestry[0].CommitSha, CIReportBaselineAncestorLimit-1,
				)
				if err != nil {
					return nil, fmt.Errorf("select ci report default branch ancestry by timestamp: %w", err)
				}
				ancestry = append(ancestry, earlier...)
			}
			if len(ancestry) == 0 {
				selection.baselineError = &CIReportBaselineError{
					Code: CIReportBaselineErrorUnknownCandidate, Message: "baseline candidate commit metadata not found",
					RunID: run.RunID, Baseline: baseline, CommitSHA: run.CommitSha,
				}
				selections[run.RunID] = selection
				continue
			}
		}

		candidate, fallbacks, ok, err := r.findBaselineRun(ctx, run, contendersByRun[run.RunID], ancestry)
		if err != nil {
			return nil, err
		}
		dependency.examine(ancestry)
		if ok {
			runID := candidate.runID
			selection.baselineRunID = &runID
			selection.baselineCommitID = candidate.commitID
			selection.fallbackBaselines = ciReportFallbackRunKeys(fallbacks)
			selection.commit = &candidate.commit
			selection.commitsSkipped = ciReportSkippedCommits(ancestry, candidate.depth)
			dependency.historyUntil = ciReportLatestCommitTime(candidate, fallbacks)
		} else {
			selection.baselineError = noBaselineRunError(run, baseline, ancestry)
		}
		selection.dependency = dependency
		selections[run.RunID] = selection
	}
	return selections, nil
}

// noBaselineRunError explains a search that found no baseline run. A search
// that stopped before its limit is incomplete, not finished, when it stopped at
// a commit whose parent BenchDB does not have yet, or at a commit known only by
// its SHA. Such a commit has no timestamp or fork point until a commit repair
// fills them in, the same test the repair itself uses.
func noBaselineRunError(
	run storage.CIReportRunRow, baseline CIReportBaseline, ancestry []storage.CIReportCommitRow,
) *CIReportBaselineError {
	searched := len(ancestry)
	ancestorWord := "ancestors"
	if searched == 1 {
		ancestorWord = "ancestor"
	}
	out := &CIReportBaselineError{
		Code:                  CIReportBaselineErrorNoBaselineRun,
		Message:               fmt.Sprintf("searched %d %s, no baseline run found", searched, ancestorWord),
		RunID:                 run.RunID,
		Baseline:              baseline,
		CommitSHA:             run.CommitSha,
		SearchedAncestorLimit: CIReportBaselineAncestorLimit,
		SearchedCommitSHAs:    ciReportCommitSHAs(ancestry),
	}
	if len(ancestry) >= CIReportBaselineAncestorLimit {
		return out
	}
	last := ancestry[len(ancestry)-1]
	switch {
	case last.Parent != nil && *last.Parent != "":
		out.Code = CIReportBaselineErrorIncompleteAncestry
		out.Message = fmt.Sprintf("ancestry stops at %s: its parent %s is not in BenchDB yet", last.CommitSha, *last.Parent)
	case last.Timestamp == nil && last.ForkPointSha == nil:
		out.Code = CIReportBaselineErrorIncompleteAncestry
		out.Message = fmt.Sprintf("ancestry stops at %s: its commit metadata has not been filled in yet", last.CommitSha)
	}
	return out
}

func (r *CIReporter) selectExplicitBaselineRuns(
	ctx context.Context,
	baseline CIReportBaseline,
	runIDs []string,
	baselineRunIDs []string,
	runs []storage.CIReportRunRow,
) (map[string]ciReportBaselineSelection, error) {
	baselineByRunID := make(map[string]string, len(runIDs))
	for i, runID := range runIDs {
		baselineByRunID[runID] = baselineRunIDs[i]
	}

	baselineRows, err := r.runsByIDs(ctx, baselineRunIDs)
	if err != nil {
		return nil, fmt.Errorf("select ci report explicit baseline runs: %w", err)
	}
	baselineRowsByID := map[string][]storage.CIReportRunRow{}
	for _, row := range baselineRows {
		baselineRowsByID[row.RunID] = append(baselineRowsByID[row.RunID], row)
	}

	selections := make(map[string]ciReportBaselineSelection, len(runs))
	for _, run := range runs {
		selection := ciReportBaselineSelection{
			runID:             run.RunID,
			contenderCommitID: metaCommitID(run),
		}
		baselineRunID := baselineByRunID[run.RunID]
		if baselineRunID == "" {
			selections[run.RunID] = selection
			continue
		}
		rows := baselineRowsByID[baselineRunID]
		contenderRepo := commit.NormalizeRepoURL(run.CommitRepoURL)
		sameRepoRows := make([]storage.CIReportRunRow, 0, len(rows))
		for _, row := range rows {
			if commit.NormalizeRepoURL(row.CommitRepoURL) == contenderRepo {
				sameRepoRows = append(sameRepoRows, row)
			}
		}
		rows = sameRepoRows
		switch {
		case len(rows) == 0:
			selection.baselineError = &CIReportBaselineError{
				Code:     CIReportBaselineErrorExplicitRunNotFound,
				Message:  "explicit baseline run was not found",
				RunID:    run.RunID,
				Baseline: baseline,
			}
		case len(rows) > 1:
			selection.baselineError = &CIReportBaselineError{
				Code:     CIReportBaselineErrorAmbiguousBaselineRun,
				Message:  "explicit baseline run id matched multiple commits",
				RunID:    run.RunID,
				Baseline: baseline,
			}
		default:
			base := rows[0]
			if base.CommitID == nil || base.CommitSha == nil {
				selection.baselineError = &CIReportBaselineError{
					Code:     CIReportBaselineErrorMissingCommitMetadata,
					Message:  "explicit baseline run is not connected to commit metadata",
					RunID:    run.RunID,
					Baseline: baseline,
				}
				break
			}
			commitRow, err := r.store.GetCIReportCommit(ctx, commit.NormalizeRepoURL(base.CommitRepoURL), *base.CommitSha)
			if err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					selection.baselineError = &CIReportBaselineError{
						Code:     CIReportBaselineErrorMissingCommitMetadata,
						Message:  "explicit baseline commit metadata was not found",
						RunID:    run.RunID,
						Baseline: baseline,
					}
					break
				}
				return nil, fmt.Errorf("get explicit baseline commit: %w", err)
			}
			id := baselineRunID
			selection.baselineRunID = &id
			selection.baselineCommitID = *base.CommitID
			selection.commit = &commitRow
		}
		selections[run.RunID] = selection
	}
	return selections, nil
}

// mergedBaseTag names the run tag that records the default-branch commit a
// run's measured code was merged onto, for runs that measure a pull request
// merged onto the default branch rather than its head alone.
const mergedBaseTag = "base-sha"

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// knownDefaultBranchRun reports that the run's commit is recorded as on the
// default branch, where a pull-request baseline does not apply.
func knownDefaultBranchRun(run storage.CIReportRunRow) bool {
	return run.CommitSha != nil && run.CommitForkPointSha != nil && *run.CommitForkPointSha == *run.CommitSha
}

// isLocalDefaultBranchRun reports a default-branch commit recorded without
// GitHub metadata (LocalProvider leaves parent and message empty).
func isLocalDefaultBranchRun(run storage.CIReportRunRow) bool {
	return knownDefaultBranchRun(run) &&
		(run.CommitParent == nil || *run.CommitParent == "") &&
		run.CommitTimestamp != nil &&
		derefString(run.CommitMessage) == ""
}

func isLocalDefaultBranchCommit(c storage.CIReportCommitRow) bool {
	return c.ForkPointSha != nil && *c.ForkPointSha == c.CommitSha &&
		(c.Parent == nil || *c.Parent == "") &&
		c.Timestamp != nil &&
		c.Message == ""
}

type mergedBaseResult struct {
	candidate  ciReportBaselineCandidate
	fallbacks  map[string]ciReportBaselineCandidate
	ancestry   []storage.CIReportCommitRow
	baseSHA    string
	ok         bool
	incomplete bool
}

// mergedBaseRun searches from a merged-main run's recorded base. baseSHA is
// non-empty when the run records a valid base-sha, even when that commit is
// not in BenchDB yet. incomplete is true when the walk stopped on a commit
// lacking confirmed default-branch metadata.
func (r *CIReporter) mergedBaseRun(
	ctx context.Context,
	run storage.CIReportRunRow,
	contenderRows []storage.CIReportResultRow,
) (mergedBaseResult, error) {
	tags, err := jsonObject(run.RunTags)
	if err != nil {
		return mergedBaseResult{}, fmt.Errorf("decode run tags for %s: %w", run.RunID, err)
	}
	base, _ := tags[mergedBaseTag].(string)
	if !fullSHA.MatchString(base) {
		return mergedBaseResult{}, nil
	}
	ancestry, err := r.store.SelectCIReportBaselineAncestry(ctx, commit.NormalizeRepoURL(run.CommitRepoURL), base, CIReportBaselineAncestorLimit)
	if err != nil {
		return mergedBaseResult{baseSHA: base}, fmt.Errorf("select ci report merged base ancestry: %w", err)
	}
	if len(ancestry) == 0 {
		return mergedBaseResult{baseSHA: base}, nil
	}
	// Only commits with confirmed default-branch metadata qualify as merged-base
	// baselines. Stopping before an unenriched or unconfirmed commit ensures
	// pending enrichment produces incomplete_ancestry instead of skipped.
	confirmed := make([]storage.CIReportCommitRow, 0, len(ancestry))
	incomplete := false
	for _, c := range ancestry {
		if c.Timestamp == nil || c.ForkPointSha == nil || *c.ForkPointSha != c.CommitSha {
			ancestry = ancestry[:len(confirmed)+1]
			incomplete = true
			break
		}
		confirmed = append(confirmed, c)
	}
	if len(confirmed) == 0 {
		return mergedBaseResult{ancestry: ancestry, baseSHA: base, incomplete: incomplete}, nil
	}
	candidate, fallbacks, ok, err := r.findBaselineRun(ctx, run, contenderRows, confirmed)
	return mergedBaseResult{
		candidate:  candidate,
		fallbacks:  fallbacks,
		ancestry:   ancestry,
		baseSHA:    base,
		ok:         ok,
		incomplete: incomplete,
	}, err
}

func (r *CIReporter) resolveBaselineCandidate(
	ctx context.Context,
	baseline CIReportBaseline,
	run storage.CIReportRunRow,
) (string, *CIReportBaselineError, error) {
	switch baseline {
	case CIReportBaselineParent:
		if run.CommitParent == nil || *run.CommitParent == "" {
			return "", &CIReportBaselineError{
				Code: CIReportBaselineErrorUnknownParent, Message: "contender parent commit is unknown",
				RunID: run.RunID, Baseline: baseline, CommitSHA: run.CommitSha,
			}, nil
		}
		return *run.CommitParent, nil, nil
	case CIReportBaselineForkPoint:
		if run.CommitForkPointSha == nil || *run.CommitForkPointSha == "" {
			return "", &CIReportBaselineError{
				Code: CIReportBaselineErrorUnknownForkPoint, Message: "contender fork point is unknown",
				RunID: run.RunID, Baseline: baseline, CommitSHA: run.CommitSha,
			}, nil
		}
		if run.CommitSha != nil && *run.CommitForkPointSha == *run.CommitSha {
			return "", &CIReportBaselineError{
				Code: CIReportBaselineErrorDefaultBranchRun, Message: "contender is already on the default branch",
				RunID: run.RunID, Baseline: baseline, CommitSHA: run.CommitSha,
			}, nil
		}
		return *run.CommitForkPointSha, nil, nil
	case CIReportBaselineLatestDefault:
		row, err := r.store.SelectLatestDefaultCommit(ctx, commit.NormalizeRepoURL(run.CommitRepoURL))
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return "", &CIReportBaselineError{
					Code: CIReportBaselineErrorUnknownLatestDefault, Message: "latest default branch commit is unknown",
					RunID: run.RunID, Baseline: baseline, CommitSHA: run.CommitSha,
				}, nil
			}
			return "", nil, fmt.Errorf("select latest default commit: %w", err)
		}
		return row.CommitSha, nil, nil
	default:
		return "", nil, &ValidationError{Message: "invalid baseline"}
	}
}

func (r *CIReporter) findBaselineRun(
	ctx context.Context,
	contender storage.CIReportRunRow,
	contenderRows []storage.CIReportResultRow,
	ancestry []storage.CIReportCommitRow,
) (ciReportBaselineCandidate, map[string]ciReportBaselineCandidate, bool, error) {
	fingerprints := map[string]bool{}
	for _, row := range contenderRows {
		if row.Error != nil {
			continue
		}
		fingerprints[row.HistoryFingerprint] = true
	}
	if len(fingerprints) == 0 {
		return ciReportBaselineCandidate{}, nil, false, nil
	}

	if len(ancestry) == 0 {
		return ciReportBaselineCandidate{}, nil, false, nil
	}

	// Search the bounded ancestry together so each commit does not open two
	// more analytical reads. Run IDs can repeat on different commits.
	shas := ciReportCommitSHAs(ancestry)
	repository := commit.NormalizeRepoURL(contender.CommitRepoURL)
	runs, err := r.runsByCommits(ctx, repository, shas)
	if err != nil {
		return ciReportBaselineCandidate{}, nil, false, fmt.Errorf("select ci report baseline runs: %w", err)
	}
	runsByCommit := map[string]map[string]storage.CIReportRunRow{}
	candidateRunKeys := []storage.CIReportRunKey{}
	for _, run := range runs {
		if run.CommitID == nil {
			continue
		}
		if run.RunID == contender.RunID && contender.CommitID != nil && *run.CommitID == *contender.CommitID {
			continue
		}
		key := ciReportRunKeyString(run.RunID, *run.CommitID)
		if runsByCommit[*run.CommitID] == nil {
			runsByCommit[*run.CommitID] = map[string]storage.CIReportRunRow{}
		}
		runsByCommit[*run.CommitID][key] = run
		candidateRunKeys = append(candidateRunKeys, storage.CIReportRunKey{RunID: run.RunID, CommitID: *run.CommitID})
	}
	if len(candidateRunKeys) == 0 {
		return ciReportBaselineCandidate{}, nil, false, nil
	}
	rows, err := r.store.SelectCIReportCandidateRows(ctx, candidateRunKeys)
	if err != nil {
		return ciReportBaselineCandidate{}, nil, false, fmt.Errorf("select ci report baseline candidate rows: %w", err)
	}
	latestByRunKey := map[string]time.Time{}
	latestUsableByRunKey := map[string]time.Time{}
	fingerprintsByRunKey := map[string]map[string]bool{}
	usableByRunKey := map[string]map[string]time.Time{}
	for _, row := range rows {
		if !fingerprints[row.HistoryFingerprint] {
			continue
		}
		key := ciReportRunKeyString(row.RunID, row.CommitID)
		if ts, ok := latestByRunKey[key]; !ok || row.ResultTimestamp.After(ts) {
			latestByRunKey[key] = row.ResultTimestamp
		}
		if fingerprintsByRunKey[key] == nil {
			fingerprintsByRunKey[key] = map[string]bool{}
		}
		fingerprintsByRunKey[key][row.HistoryFingerprint] = true
		if row.UsableTimestamp != nil {
			if ts, ok := latestUsableByRunKey[key]; !ok || row.UsableTimestamp.After(ts) {
				latestUsableByRunKey[key] = *row.UsableTimestamp
			}
			if usableByRunKey[key] == nil {
				usableByRunKey[key] = map[string]time.Time{}
			}
			usableByRunKey[key][row.HistoryFingerprint] = *row.UsableTimestamp
		}
	}
	var candidates []ciReportBaselineCandidate
	for depth, c := range ancestry {
		for runKey, meta := range runsByCommit[c.CommitID] {
			usableTS, ok := latestUsableByRunKey[runKey]
			if !ok {
				continue
			}
			candidates = append(candidates, ciReportBaselineCandidate{
				runID: meta.RunID, commitID: metaCommitID(meta), runReason: meta.RunReason, commit: c, depth: depth,
				resultTimestamp:          latestByRunKey[runKey],
				usableTimestamp:          usableTS,
				matchingFingerprintCount: len(fingerprintsByRunKey[runKey]),
				usableFingerprintCount:   len(usableByRunKey[runKey]),
				sameReason:               sameStringPtr(contender.RunReason, meta.RunReason),
			})
		}
	}
	if len(candidates) == 0 {
		return ciReportBaselineCandidate{}, nil, false, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.matchingFingerprintCount != b.matchingFingerprintCount {
			return a.matchingFingerprintCount > b.matchingFingerprintCount
		}
		if a.sameReason != b.sameReason {
			return a.sameReason
		}
		if !sameTimePtr(a.commit.Timestamp, b.commit.Timestamp) {
			if a.commit.Timestamp == nil {
				return false
			}
			if b.commit.Timestamp == nil {
				return true
			}
			return a.commit.Timestamp.After(*b.commit.Timestamp)
		}
		if a.depth != b.depth {
			return a.depth < b.depth
		}
		if a.usableFingerprintCount != b.usableFingerprintCount {
			return a.usableFingerprintCount > b.usableFingerprintCount
		}
		if !a.usableTimestamp.Equal(b.usableTimestamp) {
			return a.usableTimestamp.After(b.usableTimestamp)
		}
		if !a.resultTimestamp.Equal(b.resultTimestamp) {
			return a.resultTimestamp.After(b.resultTimestamp)
		}
		if a.runID != b.runID {
			return a.runID > b.runID
		}
		return a.commitID > b.commitID
	})
	primary := candidates[0]
	primaryKey := ciReportRunKeyString(primary.runID, primary.commitID)
	var fallbacks map[string]ciReportBaselineCandidate
	for fp := range fingerprints {
		if _, ok := usableByRunKey[primaryKey][fp]; ok {
			continue
		}
		var best ciReportBaselineCandidate
		var bestTS time.Time
		found := false
		for _, cand := range candidates {
			candKey := ciReportRunKeyString(cand.runID, cand.commitID)
			ts, ok := usableByRunKey[candKey][fp]
			if !ok {
				continue
			}
			if !found || ciReportFallbackBetter(cand, ts, best, bestTS) {
				best, bestTS, found = cand, ts, true
			}
		}
		if found {
			if fallbacks == nil {
				fallbacks = map[string]ciReportBaselineCandidate{}
			}
			fallbacks[fp] = best
		}
	}
	return primary, fallbacks, true, nil
}

func ciReportFallbackBetter(a ciReportBaselineCandidate, aTS time.Time, b ciReportBaselineCandidate, bTS time.Time) bool {
	if !sameTimePtr(a.commit.Timestamp, b.commit.Timestamp) {
		if a.commit.Timestamp == nil {
			return false
		}
		if b.commit.Timestamp == nil {
			return true
		}
		return a.commit.Timestamp.After(*b.commit.Timestamp)
	}
	if a.depth != b.depth {
		return a.depth < b.depth
	}
	if a.sameReason != b.sameReason {
		return a.sameReason
	}
	if !aTS.Equal(bTS) {
		return aTS.After(bTS)
	}
	if a.runID != b.runID {
		return a.runID > b.runID
	}
	return a.commitID > b.commitID
}

// ciReportPendingComparison is a contender row with a matching baseline row,
// whose analysis needs the baseline's lookback history.
type ciReportPendingComparison struct {
	index       int
	row         storage.CompareResultRow
	baselineRow storage.CompareResultRow
}

// batchedHistory loads lookback history in one query per baseline commit time.
// Each query asks only for the fingerprints compared against a baseline at that
// time; comparisons without a baseline commit time never read history.
func (r *CIReporter) batchedHistory(pending []ciReportPendingComparison) historyLoader {
	requested := map[int64][]string{}
	for _, comparison := range pending {
		if at := comparison.baselineRow.CommitTimestamp; at != nil {
			key := at.UnixMicro()
			requested[key] = append(requested[key], comparison.baselineRow.HistoryFingerprint)
		}
	}
	loaded := map[int64]map[string][]storage.HistoryRow{}
	return func(ctx context.Context, fingerprint string, baseline storage.CompareResultRow) ([]storage.HistoryRow, error) {
		asOf := *baseline.CommitTimestamp
		key := asOf.UnixMicro()
		byFingerprint, ok := loaded[key]
		if !ok {
			fingerprints := requested[key]
			if !slices.Contains(fingerprints, fingerprint) {
				fingerprints = append(fingerprints, fingerprint)
			}
			rows, err := r.store.SelectHistoryForFingerprintsAsOf(ctx, fingerprints, asOf)
			if err != nil {
				return nil, err
			}
			byFingerprint = map[string][]storage.HistoryRow{}
			for _, row := range rows {
				byFingerprint[row.HistoryFingerprint] = append(byFingerprint[row.HistoryFingerprint], row)
			}
			loaded[key] = byFingerprint
		}
		return historyThroughBaseline(byFingerprint[fingerprint], baseline), nil
	}
}

func (r *CIReporter) assembleComparisons(
	ctx context.Context,
	rows []storage.CIReportResultRow,
	selections map[string]ciReportBaselineSelection,
	threshold float64,
	thresholdZ float64,
) ([]CIReportComparison, error) {
	contenderRunKeys := map[string]bool{}
	baselineRunKeys := map[string]bool{}
	for runID, selection := range selections {
		if selection.contenderCommitID != "" {
			contenderRunKeys[ciReportRunKeyString(runID, selection.contenderCommitID)] = true
		}
		if selection.baselineRunID != nil && selection.baselineCommitID != "" {
			baselineRunKeys[ciReportRunKeyString(*selection.baselineRunID, selection.baselineCommitID)] = true
		}
		for _, fallback := range selection.fallbackBaselines {
			baselineRunKeys[ciReportRunKeyString(fallback.RunID, fallback.CommitID)] = true
		}
	}
	baselineRows := map[string]map[string]storage.CIReportResultRow{}
	for _, row := range rows {
		runKey, ok := ciReportResultRunKey(row)
		if !ok || !baselineRunKeys[runKey] {
			continue
		}
		if baselineRows[runKey] == nil {
			baselineRows[runKey] = map[string]storage.CIReportResultRow{}
		}
		baselineRows[runKey][row.HistoryFingerprint] = row
	}

	comparisons := []CIReportComparison{}
	var pending []ciReportPendingComparison
	for _, row := range rows {
		runKey, ok := ciReportResultRunKey(row)
		if !ok || !contenderRunKeys[runKey] {
			continue
		}
		comp, err := ciReportComparisonBase(row)
		if err != nil {
			return nil, err
		}
		if row.Error != nil {
			comp.Status = CIReportRowStatusErrored
			comp.Error, err = jsonObject(row.Error)
			if err != nil {
				return nil, err
			}
			comp.Contender.Error = comp.Error
			comparisons = append(comparisons, comp)
			continue
		}
		selection := selections[row.RunID]
		if selection.baselineRunID == nil {
			comp.Status = CIReportRowStatusMissingBaseline
			if selection.baselineError != nil {
				reason := selection.baselineError.Message
				comp.Reason = &reason
			}
			comparisons = append(comparisons, comp)
			continue
		}
		baselineKey := ciReportRunKeyString(*selection.baselineRunID, selection.baselineCommitID)
		if fallback, ok := selection.fallbackBaselines[row.HistoryFingerprint]; ok {
			baselineKey = ciReportRunKeyString(fallback.RunID, fallback.CommitID)
		}
		baselineRow, ok := baselineRows[baselineKey][row.HistoryFingerprint]
		if !ok {
			comp.Status = CIReportRowStatusMissingBaseline
			reason := "selected baseline run does not contain a matching benchmark result"
			comp.Reason = &reason
			comparisons = append(comparisons, comp)
			continue
		}
		baseSide := ciReportBaselineSideFromRow(baselineRow)
		comp.Baseline = &baseSide
		pending = append(pending, ciReportPendingComparison{index: len(comparisons), row: ciReportCompareInput(row), baselineRow: ciReportCompareInput(baselineRow)})
		comparisons = append(comparisons, comp)
	}

	history := r.batchedHistory(pending)
	for _, item := range pending {
		if err := r.analyzeComparison(ctx, &comparisons[item.index], item, threshold, thresholdZ, history); err != nil {
			return nil, err
		}
	}
	return comparisons, nil
}

// analyzeComparison fills in the pairwise and lookback analysis for a contender
// row with a matching baseline row.
func (r *CIReporter) analyzeComparison(
	ctx context.Context,
	comp *CIReportComparison,
	item ciReportPendingComparison,
	threshold, thresholdZ float64,
	history historyLoader,
) error {
	countedHistory := func(ctx context.Context, fingerprint string, baseline storage.CompareResultRow) ([]storage.HistoryRow, error) {
		rows, err := history(ctx, fingerprint, baseline)
		if err == nil {
			usable := 0
			for _, row := range rows {
				if _, _, svsErr := historySVS(row.Unit, row.Data); !errors.Is(svsErr, errNonFiniteHistorySVS) {
					usable++
				}
			}
			comp.HistoryPoints = new(usable)
			comp.HistoryRequired = minHistoryPoints
		}
		return rows, err
	}
	analysis, err := r.reader.compareRows(ctx, item.baselineRow, item.row, threshold, thresholdZ, false, countedHistory)
	if errors.Is(err, ErrNotComparable) {
		comp.Status = CIReportRowStatusNotComparable
		reason := err.Error()
		comp.Reason = &reason
		return nil
	}
	if err != nil {
		return err
	}
	comp.Analysis = ciReportAnalysisFromCompare(analysis.Analysis)
	comp.Unit = &analysis.Unit
	comp.LessIsBetter = &analysis.LessIsBetter
	comp.Baseline.SVS = &analysis.Baseline.SVS
	comp.Contender.SVS = &analysis.Contender.SVS
	comp.Links.Compare = ciReportCompareLink(item.baselineRow.ID, item.row.ID, threshold, thresholdZ)
	comp.Status = ciReportComparisonStatus(analysis.Analysis.LookbackZScore)
	if comp.Status == CIReportRowStatusInsufficient {
		reason := "Statistical analysis unavailable"
		if comp.HistoryPoints != nil && *comp.HistoryPoints < minHistoryPoints {
			reason = fmt.Sprintf("History contains %d results; at least %d required", *comp.HistoryPoints, minHistoryPoints)
		}
		comp.Reason = &reason
	}
	return nil
}

func ciReportCompareInput(row storage.CIReportResultRow) storage.CompareResultRow {
	return storage.CompareResultRow{
		ID: row.ResultID, RunID: row.RunID, HistoryFingerprint: row.HistoryFingerprint,
		Timestamp: row.ResultTimestamp,
		Unit:      row.Unit, Data: row.Data, Error: row.Error,
		OptionalBenchmarkInfo: row.OptionalBenchmarkInfo,
		CommitID:              row.CommitID, CommitTimestamp: row.CommitTimestamp,
	}
}

func ciReportComparisonBase(row storage.CIReportResultRow) (CIReportComparison, error) {
	tags, err := jsonObject(row.CaseTags)
	if err != nil {
		return CIReportComparison{}, err
	}
	if tags == nil {
		tags = map[string]any{}
	}
	tags["name"] = row.CaseName
	contextTags, err := jsonObject(row.ContextTags)
	if err != nil {
		return CIReportComparison{}, err
	}
	infoTags, err := jsonObject(row.InfoTags)
	if err != nil {
		return CIReportComparison{}, err
	}
	contender := ciReportSideFromRow(row)
	contender.BeginsDistributionChange, err = beginsDistributionChange(row.ChangeAnnotations)
	if err != nil {
		return CIReportComparison{}, err
	}
	return CIReportComparison{
		Name:               row.CaseName,
		Tags:               tags,
		Context:            contextTags,
		Info:               infoTags,
		Hardware:           Hardware{ID: row.HardwareID, Type: row.HardwareType, Name: row.HardwareName, Hash: row.HardwareHash},
		HistoryFingerprint: row.HistoryFingerprint,
		Unit:               row.Unit,
		LessIsBetter:       lessIsBetterPtr(row.Unit),
		Contender:          contender,
		Links: CIReportRowLinks{
			Result: ciReportResultLink(row.ResultID),
			Series: ciReportSeriesLink(row.HistoryFingerprint),
		},
	}, nil
}

func ciReportSideFromRow(row storage.CIReportResultRow) CIReportSide {
	svs, svsType, err := resultSVS(row.Unit, nonNullFloats(row.Data), row.Error != nil)
	if err != nil {
		svs = nil
		svsType = "n/a"
	}
	return CIReportSide{
		ResultID:        row.ResultID,
		RunID:           row.RunID,
		ResultTimestamp: safeJSONTime(row.ResultTimestamp),
		CommitSHA:       row.CommitSha,
		CommitTimestamp: safeJSONTimePtr(row.CommitTimestamp),
		SVS:             finiteFloatPtr(svs),
		SVSType:         svsType,
	}
}

func ciReportBaselineSideFromRow(row storage.CIReportResultRow) CIReportBaselineSide {
	side := ciReportSideFromRow(row)
	return CIReportBaselineSide{
		ResultID:        side.ResultID,
		RunID:           side.RunID,
		ResultTimestamp: side.ResultTimestamp,
		CommitSHA:       side.CommitSHA,
		CommitTimestamp: side.CommitTimestamp,
		SVS:             side.SVS,
		SVSType:         side.SVSType,
		Unit:            row.Unit,
	}
}

func ciReportComparisonStatus(lookback *LookbackAnalysis) string {
	switch {
	case lookback == nil:
		return CIReportRowStatusInsufficient
	case lookback.RegressionIndicated:
		return CIReportRowStatusRegressed
	case lookback.ImprovementIndicated:
		return CIReportRowStatusImproved
	default:
		return CIReportRowStatusStable
	}
}

func ciReportAnalysisFromCompare(analysis CompareAnalysis) *CIReportAnalysis {
	return &CIReportAnalysis{
		Pairwise:       analysis.Pairwise,
		LookbackZScore: analysis.LookbackZScore,
	}
}

func (r *CIReport) applyBaselineSelections(selections map[string]ciReportBaselineSelection) {
	for i := range r.Runs {
		selection := selections[r.Runs[i].RunID]
		if r.baselineDependencies == nil {
			r.baselineDependencies = map[string]ciReportBaselineDependency{}
		}
		r.baselineDependencies[r.Runs[i].RunID] = selection.dependency
		if selection.baselineRunID != nil {
			r.Runs[i].BaselineRunID = selection.baselineRunID
		}
		if selection.commit != nil {
			r.Runs[i].BaselineCommit = ciReportCommitFromCommit(*selection.commit)
			r.Runs[i].CommitsSkipped = selection.commitsSkipped
		}
		if selection.baselineError != nil {
			r.Runs[i].BaselineError = selection.baselineError
			r.Summary.baselineErrors++
			if selection.baselineError.Code != CIReportBaselineErrorNoBaselineRun {
				r.Summary.baselineActionErr++
			}
		}
	}
}

func (r *CIReport) deriveSummaryFromComparisons() {
	for _, comp := range r.Comparisons {
		switch comp.Status {
		case CIReportRowStatusErrored:
			r.Summary.BenchmarkErrors++
		case CIReportRowStatusMissingBaseline:
			r.Summary.MissingBaseline++
		case CIReportRowStatusNotComparable:
			r.Summary.NotComparable++
		case CIReportRowStatusInsufficient:
			r.Summary.insufficient++
			r.Summary.Compared++
		case CIReportRowStatusRegressed:
			r.Summary.Regressions++
			r.Summary.Compared++
			r.Summary.Analyzed++
		case CIReportRowStatusImproved:
			r.Summary.Improvements++
			r.Summary.Compared++
			r.Summary.Analyzed++
		case CIReportRowStatusStable:
			r.Summary.stable++
			r.Summary.Compared++
			r.Summary.Analyzed++
		}
	}
}

func (r *CIReport) deriveStatus() CIReportStatus {
	if r.Summary.MissingRuns > 0 ||
		r.Summary.commitlessRuns > 0 ||
		r.Summary.ContenderResults == 0 ||
		r.Summary.BenchmarkErrors > 0 ||
		r.Summary.baselineActionErr > 0 {
		return CIReportStatusActionRequired
	}
	if r.Summary.Regressions > 0 {
		return CIReportStatusFailure
	}
	if r.Summary.MissingBaseline > 0 || r.Summary.NotComparable > 0 {
		return CIReportStatusActionRequired
	}
	if r.Summary.Analyzed == 0 {
		return CIReportStatusSkipped
	}
	return CIReportStatusSuccess
}

func (r *CIReport) deriveStatusReason() string {
	switch r.Status {
	case CIReportStatusActionRequired:
		switch {
		case r.Summary.MissingRuns > 0:
			return "explicit run IDs were not found"
		case r.Summary.commitlessRuns > 0:
			return "selected runs are not connected to commit metadata"
		case r.Summary.ContenderResults == 0:
			return "selected runs contain no benchmark results"
		case r.Summary.BenchmarkErrors > 0:
			return "benchmark errors require inspection"
		case r.Summary.baselineActionErr > 0:
			if r.allBaselineActionErrorsAre(CIReportBaselineErrorDefaultBranchRun) {
				return "this run is on the default branch; use parent"
			}
			return "baseline commit metadata is incomplete"
		case r.Summary.MissingBaseline > 0:
			return "baseline coverage is incomplete"
		case r.Summary.NotComparable > 0:
			return "benchmark results are not comparable"
		default:
			return "action required"
		}
	case CIReportStatusFailure:
		return "lookback regression detected"
	case CIReportStatusSkipped:
		return "no row has enough baseline history for z-score analysis"
	default:
		return "no regressions"
	}
}

func (r *CIReport) allBaselineActionErrorsAre(code string) bool {
	matched := false
	for _, run := range r.Runs {
		if run.BaselineError == nil || run.BaselineError.Code == CIReportBaselineErrorNoBaselineRun {
			continue
		}
		if run.BaselineError.Code != code {
			return false
		}
		matched = true
	}
	return matched
}

func (r *CIReport) applyCommitlessBaselineErrors(baseline CIReportBaseline) {
	for i := range r.Runs {
		r.Runs[i].BaselineError = &CIReportBaselineError{
			Code:     CIReportBaselineErrorMissingCommitMetadata,
			Message:  "selected run is not connected to commit metadata",
			RunID:    r.Runs[i].RunID,
			Baseline: baseline,
		}
		r.Summary.baselineErrors++
		r.Summary.baselineActionErr++
	}
}

func (r *CIReport) attachComparisonsToRuns() {
	byRun := map[string][]CIReportComparison{}
	for _, comp := range r.Comparisons {
		byRun[comp.Contender.RunID] = append(byRun[comp.Contender.RunID], comp)
	}
	for i := range r.Runs {
		r.Runs[i].Comparisons = byRun[r.Runs[i].RunID]
		if r.Runs[i].Comparisons == nil {
			r.Runs[i].Comparisons = []CIReportComparison{}
		}
	}
}

func ciReportCommitFromRun(row storage.CIReportRunRow) *Commit {
	if row.CommitID == nil {
		return nil
	}
	return &Commit{
		ID:         *row.CommitID,
		Sha:        derefString(row.CommitSha),
		Repository: derefString(row.CommitRepository),
		Message:    derefString(row.CommitMessage),
		Timestamp:  safeJSONTimePtr(row.CommitTimestamp),
	}
}

func ciReportCommitFromCommit(row storage.CIReportCommitRow) *Commit {
	return &Commit{
		ID:         row.CommitID,
		Sha:        row.CommitSha,
		Repository: row.Repository,
		Message:    row.Message,
		Timestamp:  safeJSONTimePtr(row.Timestamp),
	}
}

func ciReportSelectedRunIDs(rows []storage.CIReportRunRow) []string {
	out := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		if seen[row.RunID] {
			continue
		}
		seen[row.RunID] = true
		out = append(out, row.RunID)
	}
	return out
}

func ciReportRowsByRunID(rows []storage.CIReportResultRow) map[string][]storage.CIReportResultRow {
	out := map[string][]storage.CIReportResultRow{}
	for _, row := range rows {
		out[row.RunID] = append(out[row.RunID], row)
	}
	return out
}

func ciReportRunKeyString(runID, commitID string) string {
	return runID + "\x00" + commitID
}

func ciReportResultRunKey(row storage.CIReportResultRow) (string, bool) {
	if row.CommitID == nil {
		return "", false
	}
	return ciReportRunKeyString(row.RunID, *row.CommitID), true
}

func ciReportRunKeys(rows []storage.CIReportRunRow) []storage.CIReportRunKey {
	out := make([]storage.CIReportRunKey, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		if row.CommitID == nil {
			continue
		}
		key := storage.CIReportRunKey{RunID: row.RunID, CommitID: *row.CommitID}
		dedupe := ciReportRunKeyString(key.RunID, key.CommitID)
		if seen[dedupe] {
			continue
		}
		seen[dedupe] = true
		out = append(out, key)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}
		return out[i].CommitID < out[j].CommitID
	})
	return out
}

func ciReportBaselineRunKeys(selections map[string]ciReportBaselineSelection) []storage.CIReportRunKey {
	seen := map[string]bool{}
	out := []storage.CIReportRunKey{}
	add := func(key storage.CIReportRunKey) {
		if key.RunID == "" || key.CommitID == "" {
			return
		}
		dedupe := ciReportRunKeyString(key.RunID, key.CommitID)
		if seen[dedupe] {
			return
		}
		seen[dedupe] = true
		out = append(out, key)
	}
	for _, selection := range selections {
		if selection.baselineRunID != nil {
			add(storage.CIReportRunKey{RunID: *selection.baselineRunID, CommitID: selection.baselineCommitID})
		}
		for _, fallback := range selection.fallbackBaselines {
			add(fallback)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}
		return out[i].CommitID < out[j].CommitID
	})
	return out
}

func metaCommitID(row storage.CIReportRunRow) string {
	if row.CommitID == nil {
		return ""
	}
	return *row.CommitID
}

func ciReportSkippedCommits(ancestry []storage.CIReportCommitRow, selectedDepth int) []string {
	out := make([]string, 0, selectedDepth)
	for i := 0; i < selectedDepth && i < len(ancestry); i++ {
		out = append(out, ancestry[i].CommitSha)
	}
	return out
}

func ciReportCommitSHAs(commits []storage.CIReportCommitRow) []string {
	out := make([]string, len(commits))
	for i, commit := range commits {
		out[i] = commit.CommitSha
	}
	return out
}

func ciReportBaseline(b CIReportBaseline) CIReportBaseline {
	if b == "" {
		return CIReportBaselineForkPoint
	}
	return b
}

func validCIReportBaseline(b CIReportBaseline) bool {
	return b == CIReportBaselineForkPoint || b == CIReportBaselineParent || b == CIReportBaselineLatestDefault
}

func (r *CIReporter) ciReportURL(q CIReportQuery, repository string, commitSHA *string, baseline CIReportBaseline, threshold float64, thresholdZ float64) string {
	values := url.Values{}
	if repository != "" && commitSHA != nil {
		values.Set("repository", repository)
		values.Set("commit_sha", *commitSHA)
	}
	if len(q.RunIDs) > 0 {
		values.Set("run_ids", strings.Join(q.RunIDs, ","))
	}
	if len(q.BaselineRunIDs) > 0 {
		values.Set("baseline_run_ids", strings.Join(q.BaselineRunIDs, ","))
	}
	if q.Baseline != "" {
		values.Set("baseline", string(baseline))
	}
	setNonDefaultReportFloat(values, "threshold", threshold, stats.PairwisePercentThresholdDefault)
	setNonDefaultReportFloat(values, "threshold_z", thresholdZ, stats.ZScoreThresholdDefault)
	path := "/ci/report"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	baseURL := q.PublicBaseURL
	if baseURL == "" {
		baseURL = r.publicBaseURL
	}
	if baseURL == "" {
		return path
	}
	return strings.TrimRight(baseURL, "/") + path
}

func ciReportResultLink(resultID string) string {
	return "/results/" + url.PathEscape(resultID)
}

func ciReportCompareLink(baselineID, contenderID string, threshold float64, thresholdZ float64) string {
	values := url.Values{}
	values.Set("baseline", baselineID)
	values.Set("contender", contenderID)
	setNonDefaultReportFloat(values, "threshold", threshold, stats.PairwisePercentThresholdDefault)
	setNonDefaultReportFloat(values, "threshold_z", thresholdZ, stats.ZScoreThresholdDefault)
	return "/compare?" + values.Encode()
}

func ciReportSeriesLink(historyFingerprint string) string {
	return "/series/" + url.PathEscape(historyFingerprint)
}

func setNonDefaultReportFloat(values url.Values, key string, value float64, fallback float64) {
	if value == 0 || value == fallback {
		return
	}
	values.Set(key, strconv.FormatFloat(value, 'g', -1, 64))
}

func sameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}
