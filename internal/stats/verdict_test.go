package stats

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestZScoreFromFormula(t *testing.T) {
	p := func(v float64) *float64 { return &v }

	// x=1.5, mean=1.0, stddev=0.25 -> raw z = 2.0.
	got := ZScore(p(1.5), false, p(1.0), p(0.25))
	require.NotNil(t, got)
	assert.InDelta(t, 2.0, *got, 1e-9)

	// lessIsBetter flips the sign: an above-mean (slower) point becomes -2.0.
	got = ZScore(p(1.5), true, p(1.0), p(0.25))
	require.NotNil(t, got)
	assert.InDelta(t, -2.0, *got, 1e-9)

	// Exactly on the mean -> z is 0; the flip is skipped so it stays +0.0, never -0.0.
	// Compare raw bits: +0.0 is 0x0..0, -0.0 is 0x8..0, so this asserts both
	// "is zero" and "is positive zero" without a float-equality operator.
	got = ZScore(p(1.0), true, p(1.0), p(0.25))
	require.NotNil(t, got)
	assert.Equal(t, uint64(0), math.Float64bits(*got), "must be +0.0, not -0.0")

	// Nil inputs and zero stddev -> nil (no division).
	assert.Nil(t, ZScore(nil, false, p(1.0), p(0.25)))
	assert.Nil(t, ZScore(p(1.5), false, nil, p(0.25)))
	assert.Nil(t, ZScore(p(1.5), false, p(1.0), nil))
	assert.Nil(t, ZScore(p(1.5), false, p(1.0), p(0)))
}

func TestVerdictsFromFormula(t *testing.T) {
	p := func(v float64) *float64 { return &v }

	// pairwise, less_is_better (seconds): +10% contender is a regression.
	pw := PairwiseVerdict(1.0, 1.10, true, PairwisePercentThresholdDefault)
	require.NotNil(t, pw)
	assert.InDelta(t, -10.0, pw.PercentChange, 1e-9)
	assert.True(t, pw.RegressionIndicated)
	assert.False(t, pw.ImprovementIndicated)
	// The result echoes its threshold for the wire layer (Leaf B).
	assert.InDelta(t, PairwisePercentThresholdDefault, pw.PercentThreshold, 1e-9)

	// less_is_better: -10% (faster) contender is an improvement.
	pw = PairwiseVerdict(1.0, 0.90, true, PairwisePercentThresholdDefault)
	require.NotNil(t, pw)
	assert.InDelta(t, 10.0, pw.PercentChange, 1e-9)
	assert.False(t, pw.RegressionIndicated)
	assert.True(t, pw.ImprovementIndicated)

	// Exactly at the threshold is NOT indicated (strict >, never >=).
	pw = PairwiseVerdict(16.0, 17.0, false, 6.25)
	require.NotNil(t, pw)
	assert.InDelta(t, 6.25, pw.PercentChange, 1e-9)
	assert.False(t, pw.RegressionIndicated)
	assert.False(t, pw.ImprovementIndicated)

	// higher_is_better (i/s): +10% contender is an improvement, not a regression.
	pw = PairwiseVerdict(1.0, 1.10, false, PairwisePercentThresholdDefault)
	require.NotNil(t, pw)
	assert.False(t, pw.RegressionIndicated)
	assert.True(t, pw.ImprovementIndicated)

	// baseline 0 -> nil (divide-by-zero guard).
	assert.Nil(t, PairwiseVerdict(0.0, 1.0, false, PairwisePercentThresholdDefault))

	// lookback: oriented z, strict > threshold. Strongly negative -> regression.
	lb := LookbackZVerdict(p(-7.0), ZScoreThresholdDefault)
	require.NotNil(t, lb)
	assert.True(t, lb.RegressionIndicated)
	assert.False(t, lb.ImprovementIndicated)
	// The result echoes the threshold and the raw input z for the wire layer.
	assert.InDelta(t, ZScoreThresholdDefault, lb.ZThreshold, 1e-9)
	assert.InDelta(t, -7.0, lb.ZScore, 1e-9)

	// Strongly positive -> improvement.
	lb = LookbackZVerdict(p(7.0), ZScoreThresholdDefault)
	require.NotNil(t, lb)
	assert.False(t, lb.RegressionIndicated)
	assert.True(t, lb.ImprovementIndicated)

	// Exactly at either threshold is NOT indicated (strict >).
	for _, z := range []float64{-ZScoreThresholdDefault, ZScoreThresholdDefault} {
		lb = LookbackZVerdict(p(z), ZScoreThresholdDefault)
		require.NotNil(t, lb)
		assert.False(t, lb.RegressionIndicated)
		assert.False(t, lb.ImprovementIndicated)
	}

	// nil / NaN z -> nil.
	assert.Nil(t, LookbackZVerdict(nil, ZScoreThresholdDefault))
	assert.Nil(t, LookbackZVerdict(p(math.NaN()), ZScoreThresholdDefault))
}

func TestPairwiseVerdictWhenTheDifferenceOverflows(t *testing.T) {
	pw := PairwiseVerdict(-1.7e308, 1.7e308, true, 300)
	require.NotNil(t, pw)
	assert.InDelta(t, -200.0, pw.PercentChange, 1e-9)
	assert.False(t, pw.RegressionIndicated)

	pw = PairwiseVerdict(1.7e308, -1.7e308, false, 100)
	require.NotNil(t, pw)
	assert.InDelta(t, -200.0, pw.PercentChange, 1e-9)
	assert.True(t, pw.RegressionIndicated)
}

func TestLimitsDoNotDependOnHowAMeasurementIsWritten(t *testing.T) {
	// The same measurements in seconds and in nanoseconds. As float64, most of
	// the decimal numbers are a little off, and so is their difference.
	units := map[string]float64{"s": 1, "ns": 1e9}
	for unit, scale := range units {
		at := func(seconds float64) float64 {
			if scale == 1 {
				return seconds
			}
			return math.Round(seconds * scale)
		}
		for _, pair := range [][2]float64{{1, 1.05}, {1, 0.95}, {2, 2.1}, {0.3, 0.315}, {0.7, 0.665}, {1.1, 1.155}} {
			pw := PairwiseVerdict(at(pair[0]), at(pair[1]), true, PairwisePercentThresholdDefault)
			assert.False(t, pw.RegressionIndicated || pw.ImprovementIndicated, "%v %s is a change of exactly 5%%", pair, unit)
			pw = PairwiseVerdict(at(pair[0]), at(pair[1]+(pair[1]-pair[0])*1e-6), true, PairwisePercentThresholdDefault)
			assert.True(t, pw.RegressionIndicated || pw.ImprovementIndicated, "%v %s is a little more than 5%%", pair, unit)
		}
		for _, pair := range [][2]float64{{2, 2.04}, {1, 0.98}, {0.1, 0.102}, {1.1, 1.122}, {0.7, 0.714}} {
			assert.False(t, ExceedsMinimumChange(at(pair[1]), at(pair[0])), "%v %s is a change of exactly 2%%", pair, unit)
			assert.True(t, ExceedsMinimumChange(at(pair[1]+(pair[1]-pair[0])*1e-6), at(pair[0])), "%v %s is a little more than 2%%", pair, unit)
		}
		for _, pair := range [][2]float64{{0.25, 0.28}, {0.7, 0.73}, {1.1, 1.07}, {100.1, 100.13}} {
			assert.False(t, Differs(at(pair[1]), at(pair[0]), at(0.03)), "%v %s are exactly 30 ms apart", pair, unit)
		}

		// A history that swings between 950 and 1050 ms, and a result three standard deviations from 1 s.
		var points []SeriesPoint
		for i := range 20 {
			points = append(points, SeriesPoint{CommitTimestamp: time.Unix(int64(i), 0), SVS: at([]float64{0.95, 1.05}[i%2])})
		}
		_, stddev := BaselineDistribution(points, DistributionCommitsDefault)
		require.NotNil(t, stddev)
		baseline, contender := at(1), at(1)+3**stddev
		z := ZScore(&contender, true, &baseline, stddev)
		assert.True(t, AtLeastSigma(-*z, BaselineSigmaThreshold), "exactly three standard deviations in %s, got %v", unit, *z)
		nearer := at(1) + 2.99999*(*stddev)
		assert.False(t, AtLeastSigma(-*ZScore(&nearer, true, &baseline, stddev), BaselineSigmaThreshold), unit)
	}
	assert.True(t, AtLeastSigma(2.9999999999999996, 3), "what an exact limit can come out as")
	almost := 2.0000000000000004
	assert.False(t, LookbackZVerdict(&almost, ZScoreThresholdDefault).ImprovementIndicated)
	assert.True(t, ExceedsMinimumChange(1e-300, 0), "any change from zero counts")
}
