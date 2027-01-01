package service

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

func TestRound4SigFigsStaysFinite(t *testing.T) {
	assert.InEpsilon(t, math.MaxFloat64, round4SigFigs(math.Inf(1)), 1e-9)
	assert.InEpsilon(t, -math.MaxFloat64, round4SigFigs(math.Inf(-1)), 1e-9)
	assert.InEpsilon(t, 1.797e308, round4SigFigs(1.797e308), 1e-9)
	assert.InEpsilon(t, 5e-324, round4SigFigs(5e-324), 1e-9)
}

func TestToleranceStaysFinite(t *testing.T) {
	policy, err := resolveTolerance(map[string]any{"tolerance": map[string]any{"relative_percent": 1e300}}, "s")
	require.NoError(t, err)
	got := policy.evaluate(-1.7e308, 1.7e308)
	assert.InEpsilon(t, math.MaxFloat64, got.Delta, 1e-9)
	assert.InEpsilon(t, math.MaxFloat64, got.MinimumChange, 1e-9)
}

func TestToleranceDecidesWhenTheDifferenceOverflows(t *testing.T) {
	for percent, within := range map[float64]bool{150: false, 250: true} {
		policy, err := resolveTolerance(map[string]any{"tolerance": map[string]any{"relative_percent": percent}}, "s")
		require.NoError(t, err)
		assert.Equal(t, within, policy.evaluate(-1.7e308, 1.7e308).WithinTolerance, "a 200%% change against %v%%", percent)
	}
}

func TestAlertRowNeedsAFinitePercentChange(t *testing.T) {
	comparison := func(reference, measured float64) CIReportComparison {
		var row CIReportComparison
		row.Contender.SVS = &measured
		row.Analysis = &CIReportAnalysis{LookbackZScore: &LookbackAnalysis{Tolerance: &ChangeTolerance{Reference: reference}}}
		return row
	}

	_, ok := alertEventRow(comparison(1e-300, 1e300), "")
	assert.False(t, ok)
	row, ok := alertEventRow(comparison(2, 3), "")
	require.True(t, ok)
	assert.InDelta(t, 50.0, row.PercentChange, 1e-9)
}

func TestRound4SigFigs(t *testing.T) {
	cases := []struct {
		in, want float64
	}{
		{0, 0},
		{-10.0, -10.0},
		{1.23456, 1.235},
		{-3.21789, -3.218},
		{123456.0, 123500.0},
		{10.0, 10.0},
	}
	for _, c := range cases {
		assert.InDelta(t, c.want, round4SigFigs(c.in), 1e-9, "round4SigFigs(%v)", c.in)
	}
}

// TestLookbackWorseThanHistoryUsesTheUnroundedScoreStrictly checks the alert
// verdict at the threshold. The z-score is rounded for display; a contender
// whose rounded score reaches the threshold while its real score does not is
// not worse than its history.
func TestLookbackWorseThanHistoryUsesTheUnroundedScoreStrictly(t *testing.T) {
	history := membersFromSVS([]float64{1.00, 1.01, 0.99, 1.00, 1.02, 0.98, 1.01, 0.99, 1.00, 1.02, 0.98}, "s")
	points := make([]stats.SeriesPoint, 0, len(history))
	for _, row := range history {
		point, err := seriesPointFromRow(row, row.Data[0])
		require.NoError(t, err)
		points = append(points, point)
	}
	mean, stddev := stats.BaselineDistribution(points, stats.DistributionCommitsDefault)
	// Find a contender whose display rounding raises its z-score's magnitude.
	var contender, exact, rounded float64
	for c := 1.06; c < 1.5; c += 0.0001 {
		z := *stats.ZScore(&c, true, mean, stddev)
		if math.Abs(round4SigFigs(z)) > math.Abs(z) {
			contender, exact, rounded = c, math.Abs(z), math.Abs(round4SigFigs(z))
			break
		}
	}
	require.NotZero(t, contender)
	policy, err := resolveTolerance(nil, "s")
	require.NoError(t, err)
	last := history[len(history)-1]
	analyze := func(thresholdZ float64) *LookbackAnalysis {
		t.Helper()
		analysis, err := (&Reader{}).lookbackAnalysis(t.Context(), lookbackInput{
			tolerance: policy, contSVS: contender, baseSVS: contender, unit: "s", lessIsBetter: true,
			thresholdZ: thresholdZ,
			contender:  storage.CompareResultRow{HistoryFingerprint: "fp"},
			baseline:   storage.CompareResultRow{CommitID: new("commit"), CommitTimestamp: last.CommitTimestamp},
			history: func(context.Context, string, storage.CompareResultRow) ([]storage.HistoryRow, error) {
				return history, nil
			},
		})
		require.NoError(t, err)
		require.NotNil(t, analysis)
		return analysis
	}

	assert.False(t, analyze(rounded).WorseThanHistory, "the real score %v does not exceed %v", exact, rounded)
	assert.False(t, analyze(exact).WorseThanHistory, "a score at the threshold does not cross it")
	assert.True(t, analyze(exact-1e-6).WorseThanHistory)
}

// TestCompareAcrossSeriesUsesTheBaselineWindow compares a result from a new
// series with a result from the series it replaced. The contender's own
// series sits at its new level, so only the baseline's window shows the move.
func TestCompareAcrossSeriesUsesTheBaselineWindow(t *testing.T) {
	windows := map[string][]storage.HistoryRow{
		"old": membersFromSVS([]float64{0.180, 0.181, 0.182, 0.181, 0.179, 0.183, 0.181, 0.180, 0.182, 0.181, 0.181}, "s"),
		"new": membersFromSVS([]float64{0.306, 0.307, 0.308, 0.307, 0.305, 0.309, 0.307, 0.306, 0.308, 0.307, 0.307}, "s"),
	}
	history := func(_ context.Context, fingerprint string, _ storage.CompareResultRow) ([]storage.HistoryRow, error) {
		return windows[fingerprint], nil
	}
	result := func(id, fingerprint string, svs float64) storage.CompareResultRow {
		at := windows["old"][len(windows["old"])-1].CommitTimestamp
		return storage.CompareResultRow{
			ID: id, RunID: id, HistoryFingerprint: fingerprint, Timestamp: *at,
			Unit: new("s"), Data: []*float64{new(svs)}, CommitID: new("commit-" + id), CommitTimestamp: at,
		}
	}
	baseline := result("baseline", "old", 0.181)
	compare := func(contender storage.CompareResultRow, allowSeriesChange bool) (*CompareResult, error) {
		return (&Reader{}).compareRows(t.Context(), baseline, contender, 5, 2, allowSeriesChange, history)
	}

	_, err := compare(result("slow", "new", 0.307), false)
	require.ErrorIs(t, err, ErrNotComparable)

	slow, err := compare(result("slow", "new", 0.307), true)
	require.NoError(t, err)
	require.NotNil(t, slow.Analysis.LookbackZScore)
	assert.True(t, slow.Analysis.LookbackZScore.RegressionIndicated)
	assert.InDelta(t, 0.181, slow.Analysis.LookbackZScore.Tolerance.Reference, 1e-3)

	steady, err := compare(result("steady", "new", 0.182), true)
	require.NoError(t, err)
	require.NotNil(t, steady.Analysis.LookbackZScore)
	assert.False(t, steady.Analysis.LookbackZScore.RegressionIndicated)

	same := result("same", "old", 0.307)
	without, err := compare(same, false)
	require.NoError(t, err)
	with, err := compare(same, true)
	require.NoError(t, err)
	assert.Equal(t, without, with)
}

func TestHistoryDropsOnlyNonFiniteAndPreservesTiedTimestampAnnotations(t *testing.T) {
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int) *time.Time {
		ts := base.AddDate(0, 0, d)
		return &ts
	}
	unit := "s"
	row := func(id string, d int, data []float64, ann string) storage.HistoryRow {
		ts := day(d)
		var rawAnn []byte
		if ann != "" {
			rawAnn = []byte(ann)
		}
		return storage.HistoryRow{
			ID:                id,
			Timestamp:         *ts,
			CommitTimestamp:   ts,
			Unit:              &unit,
			Data:              data,
			ChangeAnnotations: rawAnn,
		}
	}

	// Empty data is a data-integrity fault, not a non-finite summary: must error.
	_, err := historySamples([]storage.HistoryRow{
		row("ok", 0, []float64{10}, ""),
		row("empty", 1, []float64{}, ""),
	})
	require.Error(t, err)

	// Non-finite row FOLLOWING a usable row at the same commit timestamp must
	// still start the new segment on that commit timestamp (not delay to day 2
	// or get lost at the tail).
	samples, err := historySamples([]storage.HistoryRow{
		row("d0", 0, []float64{10}, `{"baseline_override":{"value":10}}`),
		row("d1-good", 1, []float64{20}, ""),
		row("d1-inf", 1, []float64{math.Inf(1)}, `{"begins_distribution_change":true}`),
		row("d2", 2, []float64{22}, ""),
	})
	require.NoError(t, err)
	require.Len(t, samples, 3)
	require.NotNil(t, samples[1].ZScoreStats)
	assert.Equal(t, 1, samples[0].ZScoreStats.SegmentID)
	assert.True(t, samples[0].ZScoreStats.FixedBaseline)
	assert.Equal(t, 2, samples[1].ZScoreStats.SegmentID, "d1-good must enter the new segment opened by tied d1-inf")
	assert.False(t, samples[1].ZScoreStats.FixedBaseline, "d0 fixed baseline must not bleed onto d1-good")
	assert.Equal(t, 2, samples[2].ZScoreStats.SegmentID)

	// Same-timestamp override priority: first override in input order wins
	// whether it is on a usable row or a dropped non-finite row.
	usableFirst, err := historySamples([]storage.HistoryRow{
		row("d0", 0, []float64{10}, ""),
		row("d1-good", 1, []float64{20}, `{"baseline_override":{"value":15}}`),
		row("d1-nan", 1, []float64{math.NaN()}, `{"baseline_override":{"value":99}}`),
	})
	require.NoError(t, err)
	require.Len(t, usableFirst, 2)
	require.NotNil(t, usableFirst[1].ZScoreStats.RollingMean)
	assert.InDelta(t, 15.0, *usableFirst[1].ZScoreStats.RollingMean, 1e-9, "earlier usable override must beat later dropped override")

	droppedFirst, err := historySamples([]storage.HistoryRow{
		row("d0", 0, []float64{10}, ""),
		row("d1-nan", 1, []float64{math.NaN()}, `{"baseline_override":{"value":15}}`),
		row("d1-good", 1, []float64{20}, `{"baseline_override":{"value":99}}`),
	})
	require.NoError(t, err)
	require.Len(t, droppedFirst, 2)
	require.NotNil(t, droppedFirst[1].ZScoreStats.RollingMean)
	assert.InDelta(t, 15.0, *droppedFirst[1].ZScoreStats.RollingMean, 1e-9, "earlier dropped override must beat later usable override")

	// When every row at a commit timestamp is non-finite, its boundary carries
	// forward to the next surviving commit timestamp (unless that timestamp
	// opens its own segment), advancing segment_id only once even with multiple
	// tied survivors.
	carried, err := historySamples([]storage.HistoryRow{
		row("d0", 0, []float64{10}, `{"baseline_override":{"value":10}}`),
		row("d1-only-inf", 1, []float64{math.Inf(1)}, `{"begins_distribution_change":true}`),
		row("d2-a", 2, []float64{30}, ""),
		row("d2-b", 2, []float64{32}, ""),
	})
	require.NoError(t, err)
	require.Len(t, carried, 3)
	assert.Equal(t, 1, carried[0].ZScoreStats.SegmentID)
	assert.Equal(t, 2, carried[1].ZScoreStats.SegmentID)
	assert.Equal(t, 2, carried[2].ZScoreStats.SegmentID, "tied survivors must advance segment_id once, not twice")
	assert.False(t, carried[1].ZScoreStats.FixedBaseline)
	assert.False(t, carried[2].ZScoreStats.FixedBaseline)

	// A dropped row in another unit still marks the history as mixed-unit so
	// rolling stats (and any override on the dropped row) do not cross scales.
	otherUnit := "B/s"
	mixedRow := row("d0-other-unit", 0, []float64{math.Inf(1)}, `{"baseline_override":{"value":999}}`)
	mixedRow.Unit = &otherUnit
	mixed, err := historySamples([]storage.HistoryRow{
		mixedRow,
		row("d1", 1, []float64{10}, ""),
	})
	require.NoError(t, err)
	require.Len(t, mixed, 1)
	assert.Nil(t, mixed[0].ZScoreStats, "mixed units across original rows must suppress rolling stats")

	// Series scoring ignores an older non-finite member when enough finite
	// history remains to score the latest result.
	seriesRows := []storage.HistoryRow{
		row("old-inf", 0, []float64{math.Inf(1)}, ""),
	}
	for d := 1; d <= 10; d++ {
		seriesRows = append(seriesRows, row("h", d, []float64{1.0 + float64(d%2)*0.01}, ""))
	}
	seriesRows = append(seriesRows, row("latest", 11, []float64{2.0}, ""))
	lessIsBetter := true
	verdict := scoreLatest(seriesRows, &unit, &lessIsBetter)
	assert.Equal(t, statusRegressed, verdict.status, "an old non-finite row must not suppress regression scoring")
}
