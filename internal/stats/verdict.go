package stats

import "math"

// rounding is the share by which a value can miss a limit that it is exactly
// at. Most decimal numbers have no exact float64: 2.04-2 is a little more than
// 0.04. The share is far above such errors and far below any measured change.
const rounding = 1e-12

// Differs reports whether value and reference are further apart than limit. At
// the limit they are not, however the measurements are written: 0.28 and 0.25
// seconds are as far apart as 280 and 250 million nanoseconds.
func Differs(value, reference, limit float64) bool {
	return math.Abs(value-reference) > limit+rounding*math.Max(math.Abs(value), math.Abs(reference))
}

// AtLeastPercent reports whether a change of this many percent, up or down, is at
// or above limit.
func AtLeastPercent(percent, limit float64) bool {
	return math.Abs(percent) >= limit*(1-rounding)
}

// AtLeastSigma reports whether z is at or above a number of standard deviations.
func AtLeastSigma(z, sigma float64) bool {
	return z >= sigma*(1-sigmaRounding)
}

// sigmaRounding is wider than rounding: a standard deviation is the root of a
// sum of differences, and each of them has an error of its own.
const sigmaRounding = 1e-9

// ZScore ports _calculate_z_score (history.py:685). Returns nil if any input is
// nil or distStddev == 0. Sign-flips (x-1) only when lessIsBetter AND the score is
// non-zero (the legacy `if z_score and ...` guard, avoiding -0.0).
func ZScore(dataPoint *float64, lessIsBetter bool, distMean, distStddev *float64) *float64 {
	if dataPoint == nil || distMean == nil || distStddev == nil || *distStddev == 0 {
		return nil
	}
	z := (*dataPoint - *distMean) / *distStddev
	if z != 0 && lessIsBetter {
		z = -z
	}
	return &z
}

// PairwiseResult ports pairwise_analysis. PercentChange is full precision (Leaf B
// rounds for the wire); the booleans use the unrounded value, and a change at the
// threshold does not cross it.
type PairwiseResult struct {
	PercentChange        float64
	PercentThreshold     float64
	RegressionIndicated  bool
	ImprovementIndicated bool
}

// PairwiseVerdict returns nil if baselineSVS == 0 (legacy divide-by-zero guard).
func PairwiseVerdict(baselineSVS, contenderSVS float64, lessIsBetter bool, percentThreshold float64) *PairwiseResult {
	if baselineSVS == 0 {
		return nil
	}
	delta := contenderSVS - baselineSVS
	rel := delta / math.Abs(baselineSVS)
	if math.IsInf(delta, 0) { // the difference overflows, but the ratio may not
		rel = contenderSVS/math.Abs(baselineSVS) - math.Copysign(1, baselineSVS)
	}
	if lessIsBetter {
		rel = -rel
	}
	pct := rel * 100.0
	limit := percentThreshold + 100*rounding*(1+math.Abs(rel))
	return &PairwiseResult{
		PercentChange:        pct,
		PercentThreshold:     percentThreshold,
		RegressionIndicated:  -pct > limit,
		ImprovementIndicated: pct > limit,
	}
}

// LookbackResult ports lookback_z_score_analysis.
type LookbackResult struct {
	ZThreshold           float64
	ZScore               float64
	RegressionIndicated  bool
	ImprovementIndicated bool
}

// LookbackZVerdict returns nil if zscore is nil or NaN. A score at the threshold
// does not cross it.
func LookbackZVerdict(zscore *float64, thresholdZ float64) *LookbackResult {
	if zscore == nil || math.IsNaN(*zscore) {
		return nil
	}
	z := *zscore
	limit := thresholdZ * (1 + sigmaRounding)
	return &LookbackResult{
		ZThreshold:           thresholdZ,
		ZScore:               z,
		RegressionIndicated:  -z > limit,
		ImprovementIndicated: z > limit,
	}
}

// ExceedsMinimumChange reports whether value differs from reference by more
// than MinimumChangePercent of reference. It compares magnitudes rather than
// dividing, so any change from a zero reference counts.
func ExceedsMinimumChange(value, reference float64) bool {
	return Differs(value, reference, math.Abs(reference)*MinimumChangePercent/100)
}
