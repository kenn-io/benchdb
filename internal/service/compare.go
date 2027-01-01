package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/internal/units"
)

// ErrNotComparable is returned when two results cannot be compared (a failed
// result, a unit mismatch, or different history fingerprints when the caller
// did not allow a series change). The API maps it to 422. The wrapped message
// names the reason.
var ErrNotComparable = errors.New("not comparable")

// CompareSide identifies one side of a comparison.
type CompareSide struct {
	BenchmarkResultID string  `json:"benchmark_result_id"`
	SVS               float64 `json:"single_value_summary"`
	RunID             string  `json:"run_id"`
}

// PairwiseAnalysis is the direct baseline-vs-contender SVS verdict. The blank
// nullable marker makes huma emit the schema as nullable (it is null when the
// baseline SVS is 0); see the Commit type in read.go for the same pattern.
type PairwiseAnalysis struct {
	Tolerance            *ChangeTolerance `json:"tolerance,omitempty"`
	_                    struct{}         `json:"-" nullable:"true"`
	PercentChange        float64          `json:"percent_change"`
	PercentThreshold     float64          `json:"percent_threshold"`
	RegressionIndicated  bool             `json:"regression_indicated"`
	ImprovementIndicated bool             `json:"improvement_indicated"`
}

// LookbackAnalysis is the contender's z-score verdict against the baseline's
// window. Null when there is no baseline commit, the window is not single-unit,
// or the z-score is not computable.
type LookbackAnalysis struct {
	Tolerance *ChangeTolerance `json:"tolerance,omitempty"`
	_         struct{}         `json:"-" nullable:"true"`
	ZScore    float64          `json:"z_score"`
	// BaselineZScore measures the contender against its own baseline result,
	// in standard deviations of the baseline window. A change counts only
	// when it is also at least BaselineZThreshold from the baseline result.
	BaselineZScore       *float64 `json:"baseline_z_score"`
	BaselineZThreshold   float64  `json:"baseline_z_threshold"`
	ZThreshold           float64  `json:"z_threshold"`
	RegressionIndicated  bool     `json:"regression_indicated"`
	ImprovementIndicated bool     `json:"improvement_indicated"`
	// WorseThanHistory reports whether the contender is worse than its
	// history window alone: past the z threshold by the unrounded score,
	// beyond the tolerance, and more than the minimum change from the window
	// mean. Unlike RegressionIndicated it ignores the baseline result, so a
	// commit as slow as its slow parent still counts. It is computed for
	// alert evaluation and is not part of the API.
	WorseThanHistory bool `json:"-"`
}

// CompareAnalysis holds the two verdicts; either may be null.
type CompareAnalysis struct {
	Pairwise       *PairwiseAnalysis `json:"pairwise"`
	LookbackZScore *LookbackAnalysis `json:"lookback_z_score"`
}

// CompareResult is the GET /api/compare/benchmark-results response.
type CompareResult struct {
	Unit         string          `json:"unit"`
	LessIsBetter bool            `json:"less_is_better"`
	Baseline     CompareSide     `json:"baseline"`
	Contender    CompareSide     `json:"contender"`
	Analysis     CompareAnalysis `json:"analysis"`
}

// historyLoader returns default-branch history through the baseline execution.
type historyLoader func(ctx context.Context, fingerprint string, baseline storage.CompareResultRow) ([]storage.HistoryRow, error)

// Compare loads two results, validates they are comparable, and returns the
// pairwise + lookback-z analysis. The API defaults to 5 percent and 2 standard deviations.
// Results from different series are refused unless allowSeriesChange is set;
// either way the lookback window is the baseline's series.
func (r *Reader) Compare(
	ctx context.Context,
	baselineID, contenderID string,
	threshold, thresholdZ float64,
	allowSeriesChange bool,
) (*CompareResult, error) {
	baseline, err := r.loadCompareResult(ctx, baselineID)
	if err != nil {
		return nil, err
	}
	contender, err := r.loadCompareResult(ctx, contenderID)
	if err != nil {
		return nil, err
	}
	return r.compareRows(ctx, baseline, contender, threshold, thresholdZ, allowSeriesChange, r.historyAsOf)
}

func (r *Reader) historyAsOf(ctx context.Context, fingerprint string, baseline storage.CompareResultRow) ([]storage.HistoryRow, error) {
	rows, err := r.store.SelectHistoryForFingerprintsAsOf(ctx, []string{fingerprint}, *baseline.CommitTimestamp)
	return historyThroughBaseline(rows, baseline), err
}

// A commit-time query can include later executions with the same commit time.
// Keep their measurements and annotations out of this baseline's distribution.
// Clone before filtering because CI reports share batched query results.
func historyThroughBaseline(rows []storage.HistoryRow, baseline storage.CompareResultRow) []storage.HistoryRow {
	return slices.DeleteFunc(slices.Clone(rows), func(row storage.HistoryRow) bool {
		if row.CommitTimestamp == nil {
			return false // Preserve invalid rows for the analysis error path.
		}
		return cmp.Or(row.CommitTimestamp.Compare(*baseline.CommitTimestamp),
			row.Timestamp.Compare(baseline.Timestamp), strings.Compare(row.ID, baseline.ID)) > 0
	})
}

// compareRows shares validation and analysis with callers that already loaded
// the results and their lookback history in batches.
func (r *Reader) compareRows(
	ctx context.Context,
	baseline, contender storage.CompareResultRow,
	threshold, thresholdZ float64,
	allowSeriesChange bool,
	history historyLoader,
) (*CompareResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	baseSVS, err := comparableSVS(baseline)
	if err != nil {
		return nil, err
	}
	contSVS, err := comparableSVS(contender)
	if err != nil {
		return nil, err
	}

	unit := *contender.Unit
	if *baseline.Unit != unit {
		return nil, fmt.Errorf("%w: units differ (%s vs %s)", ErrNotComparable, *baseline.Unit, unit)
	}
	// comparableSVS already computed both SVS values in best mode, which rejects an
	// unknown unit, so this lookup cannot fail here; the error guard is defensive.
	lessIsBetter, err := units.LessIsBetter(unit)
	if err != nil {
		return nil, fmt.Errorf("%w: unknown unit %q", ErrNotComparable, unit)
	}
	if !allowSeriesChange && baseline.HistoryFingerprint != contender.HistoryFingerprint {
		return nil, fmt.Errorf("%w: history fingerprints differ", ErrNotComparable)
	}

	info, err := jsonObject(contender.OptionalBenchmarkInfo)
	if err != nil {
		return nil, err
	}
	policy, err := resolveTolerance(info, unit)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotComparable, err)
	}
	lookback, err := r.lookbackAnalysis(ctx, lookbackInput{
		contender: contender, baseline: baseline, contSVS: contSVS, baseSVS: baseSVS,
		unit: unit, lessIsBetter: lessIsBetter, thresholdZ: thresholdZ, tolerance: policy,
		history: history,
	})
	if err != nil {
		return nil, err
	}
	out := &CompareResult{
		Unit:         unit,
		LessIsBetter: lessIsBetter,
		Baseline:     CompareSide{BenchmarkResultID: baseline.ID, SVS: baseSVS, RunID: baseline.RunID},
		Contender:    CompareSide{BenchmarkResultID: contender.ID, SVS: contSVS, RunID: contender.RunID},
		Analysis: CompareAnalysis{
			Pairwise:       pairwiseAnalysis(baseSVS, contSVS, lessIsBetter, threshold),
			LookbackZScore: lookback,
		},
	}
	if pairwise := out.Analysis.Pairwise; pairwise != nil {
		pairwise.Tolerance = policy.evaluate(baseSVS, contSVS)
		if pairwise.Tolerance.WithinTolerance {
			pairwise.RegressionIndicated = false
			pairwise.ImprovementIndicated = false
		}
	}
	return out, nil
}

// loadCompareResult fetches one result's compare fields, mapping not-found.
func (r *Reader) loadCompareResult(ctx context.Context, id string) (storage.CompareResultRow, error) {
	row, err := r.store.GetResultForCompare(ctx, id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return storage.CompareResultRow{}, ErrNotFound
		}
		return storage.CompareResultRow{}, fmt.Errorf("load result for compare: %w", err)
	}
	return row, nil
}

// comparableSVS returns the result's single value summary, or ErrNotComparable
// when the result failed (error set, or no usable measurement).
func comparableSVS(row storage.CompareResultRow) (float64, error) {
	if row.Error != nil || row.Unit == nil || len(row.Data) == 0 {
		return 0, fmt.Errorf("%w: result %s failed or has no measurement", ErrNotComparable, row.ID)
	}
	data := nonNullFloats(row.Data)
	if data == nil {
		return 0, fmt.Errorf("%w: result %s failed or has no measurement", ErrNotComparable, row.ID)
	}
	svs, err := stats.SingleValueSummary(data, row.Unit, defaultSVSMode)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrNotComparable, err)
	}
	if math.IsNaN(svs) || math.IsInf(svs, 0) {
		return 0, fmt.Errorf("%w: result %s has no finite single value summary", ErrNotComparable, row.ID)
	}
	return svs, nil
}

// pairwiseAnalysis maps the engine verdict to the wire type, rounding the display
// percent for the wire while keeping the engine's raw-float booleans.
func pairwiseAnalysis(baseSVS, contSVS float64, lessIsBetter bool, threshold float64) *PairwiseAnalysis {
	v := stats.PairwiseVerdict(baseSVS, contSVS, lessIsBetter, threshold)
	if v == nil {
		return nil
	}
	return &PairwiseAnalysis{
		PercentChange:        round4SigFigs(v.PercentChange),
		PercentThreshold:     v.PercentThreshold,
		RegressionIndicated:  v.RegressionIndicated,
		ImprovementIndicated: v.ImprovementIndicated,
	}
}

// lookbackInput carries the contender's z-score inputs for the baseline window.
type lookbackInput struct {
	tolerance    TolerancePolicy
	contender    storage.CompareResultRow
	baseline     storage.CompareResultRow
	contSVS      float64
	baseSVS      float64
	unit         string
	lessIsBetter bool
	thresholdZ   float64
	history      historyLoader
}

// lookbackAnalysis scores the contender against the default-branch history of
// the baseline's series, ending at the selected baseline execution. Returns (nil, nil) for the
// legitimately-absent cases: no baseline commit, a window shorter than
// minHistoryPoints, a mixed-unit window, or an uncomputable z-score. A query failure or data-integrity fault
// propagates as an error so the caller can surface it as a 500, matching
// History().
func (r *Reader) lookbackAnalysis(ctx context.Context, in lookbackInput) (*LookbackAnalysis, error) {
	if in.baseline.CommitID == nil || in.baseline.CommitTimestamp == nil {
		return nil, nil
	}
	rows, err := in.history(ctx, in.baseline.HistoryFingerprint, in.baseline)
	if err != nil {
		return nil, fmt.Errorf("lookback window: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	points := make([]stats.SeriesPoint, 0, len(rows))
	var carried *segmentAnnotations
	for _, row := range rows {
		if !sameUnitPtr(row.Unit, &in.unit) { // mixed-unit window: no distribution across scales
			return nil, nil
		}
		svs, _, err := historySVS(row.Unit, row.Data)
		if err != nil {
			ann, annErr := decodeSegmentAnnotations(row.ChangeAnnotations)
			if annErr == nil {
				carried = mergeCarriedBoundary(carried, ann)
			}
			continue
		}
		point, err := seriesPointFromRow(row, svs)
		if err != nil {
			return nil, err
		}
		applyCarriedBoundary(&point, &carried)
		points = append(points, point)
	}
	if len(points) < minHistoryPoints {
		return nil, nil
	}
	mean, stddev := stats.BaselineDistribution(points, stats.DistributionCommitsDefault)
	z := stats.ZScore(&in.contSVS, in.lessIsBetter, mean, stddev)
	v := stats.LookbackZVerdict(z, in.thresholdZ)
	if v == nil {
		return nil, nil // z not computable (nil/zero-stddev/NaN) — a legitimate absent lookback
	}
	tolerance := in.tolerance.evaluate(*mean, in.contSVS)
	regressed, improved, fromBaseline := movedFromBaseline(in, stddev)
	analysis := &LookbackAnalysis{
		Tolerance:            tolerance,
		ZScore:               round4SigFigs(v.ZScore),
		BaselineZThreshold:   stats.BaselineSigmaThreshold,
		ZThreshold:           v.ZThreshold,
		RegressionIndicated:  v.RegressionIndicated && regressed && !tolerance.WithinTolerance,
		ImprovementIndicated: v.ImprovementIndicated && improved && !tolerance.WithinTolerance,
		WorseThanHistory: v.RegressionIndicated && !tolerance.WithinTolerance &&
			stats.ExceedsMinimumChange(in.contSVS, *mean),
	}
	if fromBaseline != nil {
		rounded := round4SigFigs(*fromBaseline)
		analysis.BaselineZScore = &rounded
	}
	return analysis, nil
}

// movedFromBaseline reports whether the contender moved away from its own
// baseline result, worse or better, by at least BaselineSigmaThreshold
// standard deviations of the baseline window and by more than
// MinimumChangePercent. Being outside the window's band is not enough on its
// own: a contender that matches its baseline did not cause the difference,
// which an earlier default-branch commit already carried, and a change of a
// percent or two is noise across dozens of benchmarks.
func movedFromBaseline(in lookbackInput, stddev *float64) (regressed, improved bool, z *float64) {
	z = stats.ZScore(&in.contSVS, in.lessIsBetter, &in.baseSVS, stddev)
	if z == nil {
		return false, false, z
	}
	large := stats.ExceedsMinimumChange(in.contSVS, in.baseSVS)
	regressed = large && -*z >= stats.BaselineSigmaThreshold
	improved = large && *z >= stats.BaselineSigmaThreshold
	return regressed, improved, z
}

// round4SigFigs rounds x to 4 significant figures for display only. Verdict
// booleans never use this value; only the wire number is rounded.
func round4SigFigs(x float64) float64 {
	x = clampInf(x)
	if x == 0 || math.IsNaN(x) {
		return x
	}
	power := 4 - int(math.Ceil(math.Log10(math.Abs(x))))
	mag := math.Pow(10, float64(power))
	rounded := math.Round(x*mag) / mag
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) {
		return x // the scale itself overflows at either end of the float64 range
	}
	return rounded
}

// clampInf returns the largest finite number in place of an infinity, which
// JSON cannot carry. Finite measurements can overflow when compared.
func clampInf(x float64) float64 {
	if math.IsInf(x, 0) {
		return math.Copysign(math.MaxFloat64, x)
	}
	return x
}
