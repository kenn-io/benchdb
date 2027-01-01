package stats

import (
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wobble returns count results within 0.5% of level.
func wobble(level float64, count int) []float64 {
	pattern := []float64{1, 1.004, 0.997, 1.002, 0.999, 1.003, 0.996}
	out := make([]float64, count)
	for i := range out {
		out[i] = level * pattern[i%len(pattern)]
	}
	return out
}

func TestStepsFindsLastingChanges(t *testing.T) {
	t.Parallel()
	steps := Steps(slices.Concat(wobble(2, 20), wobble(1.5, 12), wobble(1.65, 15)))
	require.Len(t, steps, 2)
	assert.Equal(t, 20, steps[0].Index)
	assert.InEpsilon(t, 2, steps[0].Before, 0.005)
	assert.InEpsilon(t, 1.5, steps[0].After, 0.005)
	assert.Equal(t, 19, steps[0].Previous)
	assert.Equal(t, 32, steps[1].Index)
	assert.InEpsilon(t, 1.5, steps[1].Before, 0.005)
	assert.InEpsilon(t, 1.65, steps[1].After, 0.005)
}

func TestStepsIgnoresWhatDoesNotLast(t *testing.T) {
	t.Parallel()
	slowRuns := wobble(1, 40)
	slowRuns[10], slowRuns[25], slowRuns[26] = 1.4, 1.3, 1.35
	fast := wobble(1, 40)
	for i := range fast { // noise of about 10% hides a change of 4%
		fast[i] *= 1 + 0.1*float64(i%2)
		if i >= 20 {
			fast[i] *= 1.04
		}
	}
	drift := func(perResult float64, count int) []float64 {
		out := make([]float64, count)
		for i := range out {
			out[i] = math.Exp(perResult * float64(i))
		}
		return out
	}
	for name, values := range map[string][]float64{
		"a level without change":       wobble(1, 40),
		"a short smooth drift":         drift(0.01, 16),
		"a long smooth drift":          drift(0.005, 100),
		"a steep smooth drift":         drift(-0.05, 40),
		"one or two slow runs":         slowRuns,
		"a change too new to know":     slices.Concat(wobble(1, 30), wobble(1.5, MinStepLength-1)),
		"a change below the threshold": slices.Concat(wobble(1, 20), wobble(1.02, 20)),
		"a change within the noise":    fast,
		"too few results":              {1, 1, 1, 2, 2, 2, 2},
		"a fall to zero":               slices.Concat(wobble(1, 20), make([]float64, 20)),
		"no results":                   nil,
	} {
		assert.Empty(t, Steps(values), name)
	}
	settled := Steps(slices.Concat(wobble(1, 30), wobble(1.5, MinStepLength)))
	require.Len(t, settled, 1, "one more result settles it")
	assert.Equal(t, 30, settled[0].Index)
}

func TestStepsSpansResultsBetweenTwoLevels(t *testing.T) {
	t.Parallel()
	// Three results at 1.2 are too few for a level of their own, so either change can be the cause.
	steps := Steps(slices.Concat(wobble(1, 20), wobble(1.2, 3), wobble(1.5, 20)))
	require.Len(t, steps, 1)
	assert.Equal(t, 19, steps[0].Previous)
	assert.Equal(t, 23, steps[0].Index)
	assert.InEpsilon(t, 1, steps[0].Before, 0.005)
	assert.InEpsilon(t, 1.5, steps[0].After, 0.005)

	assert.Empty(t, Steps(slices.Concat(wobble(1, 20), wobble(1.5, 3), wobble(1, 20))), "back at the old level")
}

func TestStepsReportsAStepAtTheThresholdInEveryUnit(t *testing.T) {
	for _, levels := range [][2]float64{{1, 1.03}, {0.1, 0.103}, {1e8, 1.03e8}, {100, 103}, {200, 206}, {2, 1.94}} {
		values := slices.Concat(slices.Repeat([]float64{levels[0]}, 10), slices.Repeat([]float64{levels[1]}, 10))
		assert.Len(t, Steps(values), 1, "%v is a change of exactly 3%%", levels)
		smaller := levels[0] + (levels[1]-levels[0])*(1-1e-6)
		assert.Empty(t, Steps(append(slices.Repeat([]float64{levels[0]}, 10), slices.Repeat([]float64{smaller}, 10)...)), "%v is a little less", levels)
	}
}

func TestStepsSkipsValuesThatAreNotPositive(t *testing.T) {
	t.Parallel()
	steps := Steps(slices.Concat([]float64{0}, wobble(100, 10), []float64{0, -1}, wobble(200, 10), []float64{0}))
	require.Len(t, steps, 1)
	assert.Equal(t, 10, steps[0].Previous)
	assert.Equal(t, 13, steps[0].Index)
	assert.InEpsilon(t, 100, steps[0].Before, 0.005)
	assert.InEpsilon(t, 200, steps[0].After, 0.005)
}

func TestStepsFindsAnAbruptChangeWithinADrift(t *testing.T) {
	t.Parallel()
	values := make([]float64, 40)
	for i := range values {
		values[i] = math.Exp(0.002 * float64(i))
		if i >= 20 {
			values[i] *= 1.2
		}
	}
	steps := Steps(values)
	require.Len(t, steps, 1)
	assert.Equal(t, 20, steps[0].Index)
}

func TestStepsPutsATieOnTheEarlierResult(t *testing.T) {
	t.Parallel()
	// The result at 10 is exactly between the levels in logarithms, so it fits both equally well.
	values := slices.Concat(slices.Repeat([]float64{1}, 10), []float64{2}, slices.Repeat([]float64{4}, 10))
	steps := Steps(values)
	require.Len(t, steps, 1)
	assert.Equal(t, 10, steps[0].Index)
}

func TestShrinkingSegmentMatchesDirectDistance(t *testing.T) {
	t.Parallel()
	values := []float64{3, 1, 4, 1, 5, 9, 2, 6, 5, 3, 5, 8, 9, 7, 9, 3, 2, 3}
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return int(values[a] - values[b]) })
	segment := newShrinkingSegment(values, order)
	for start := range values {
		segment.reset(start)
		for end := len(values); end > start; end-- {
			median := sortedMedian(slices.Clone(values[start:end]))
			want := 0.0
			for _, v := range values[start:end] {
				want += math.Abs(v - median)
			}
			require.InDelta(t, want, segment.distance(), 1e-9, "values[%d:%d]", start, end)
			if end-start > 1 {
				segment.removeLast()
			}
		}
	}
}

func BenchmarkSteps(b *testing.B) {
	values := slices.Concat(wobble(1, 500), wobble(1.1, 500))
	for b.Loop() {
		Steps(values)
	}
}
