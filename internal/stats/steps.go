package stats

import (
	"cmp"
	"math"
	"slices"
)

const (
	// MinStepLength is the number of results a new level has to last to count as
	// a step, so one or a few slow runs in a row are not one.
	MinStepLength = 4
	// MinStepPercent is the smallest step Steps reports.
	MinStepPercent = 3.0

	// stepLevelWindow is how many results next to a step set its size, so slow
	// drift elsewhere is not added to it.
	stepLevelWindow = 8
	// stepEdge is how many results on each side show whether the change is
	// abrupt, and stepAbruptness is the part of a step that has to happen between
	// them. A smooth drift spreads its change evenly over the whole level.
	stepEdge       = 2
	stepAbruptness = 0.6
	// stepNoiseFloor keeps a very quiet series from turning tiny changes into
	// steps. It is a relative change per result.
	stepNoiseFloor = 0.003
	// stepPenalty is the price of one more step, in units of the series' noise
	// and per unit of the logarithm of its length.
	stepPenalty = 3
	// stepTie is the price difference below which two fits are equally good.
	// The one whose last level starts earlier wins, not the rounding error.
	stepTie = 1e-9
)

// Step is a lasting change of a series' level. It happened after the result at
// Previous and no later than the result at Index.
type Step struct {
	// Previous is the last result at the old level.
	Previous int
	// Index is the first result at the new level.
	Index int
	// Before and After are the levels right next to the step.
	Before, After float64
}

// Steps finds the lasting changes in values, oldest first. It fits the logarithm
// of the values with constant levels: it adds up each result's distance from the
// median of its level, measured in the series' typical change from one result to
// the next, and charges a fixed price for every step. Medians keep single
// outliers from making a step.
//
// Constant levels also fit a smooth drift, in stairs. A step therefore counts only
// if most of its change happens between the results next to it.
//
// Relative steps need positive values. Any other value says nothing about a level,
// so Steps skips it like a result that is missing.
func Steps(values []float64) []Step {
	logs := make([]float64, 0, len(values))
	indexes := make([]int, 0, len(values)) // where each of logs is in values
	for i, v := range values {
		if v > 0 && !math.IsInf(v, 0) {
			logs, indexes = append(logs, math.Log(v)), append(indexes, i)
		}
	}
	n := len(logs)
	if n < 2*MinStepLength {
		return nil
	}
	changes := make([]float64, n-1)
	for i := range changes {
		changes[i] = math.Abs(logs[i+1] - logs[i])
	}
	noise := max(sortedMedian(changes), stepNoiseFloor)
	levels := settledLevels(logs, levelStarts(logs, noise, stepPenalty*math.Log(float64(n))))

	var steps []Step
	for i := 1; i < len(levels); i++ {
		older, newer := levels[i-1], levels[i]
		before, after := older.last(logs, stepLevelWindow), newer.first(logs, stepLevelWindow)
		jump := newer.first(logs, stepEdge) - older.last(logs, stepEdge)
		if math.Abs(math.Expm1(after-before))*100 < MinStepPercent*(1-rounding) || jump/(after-before) < stepAbruptness {
			continue
		}
		steps = append(steps, Step{
			Previous: indexes[older.end-1], Index: indexes[newer.start], Before: math.Exp(before), After: math.Exp(after),
		})
	}
	return steps
}

// level is a run of results, values[start:end], around one value.
type level struct{ start, end int }

// first and last are the medians of up to count results at the ends of the level.
func (l level) first(values []float64, count int) float64 {
	return sortedMedian(slices.Clone(values[l.start:min(l.end, l.start+count)]))
}

func (l level) last(values []float64, count int) float64 {
	return sortedMedian(slices.Clone(values[max(l.start, l.end-count):l.end]))
}

// settledLevels returns the levels of a fit that really have MinStepLength
// results. The fit gives every level that many, so a shorter one borrows results
// from its neighbors. They go back to the level they are closer to.
func settledLevels(values []float64, starts []int) []level {
	levels := make([]level, len(starts))
	for i, start := range starts {
		levels[i] = level{start: start, end: len(values)}
		if i > 0 {
			levels[i-1].end = start
		}
	}
	edges := slices.Clone(starts)
	for i := 1; i < len(levels); i++ {
		older, newer := levels[i-1], levels[i]
		before, after := older.last(values, stepLevelWindow), newer.first(values, stepLevelWindow)
		closerToOlder := func(index int) bool {
			return math.Abs(values[index]-before) < math.Abs(values[index]-after)
		}
		closerToNewer := func(index int) bool {
			return math.Abs(values[index]-after) < math.Abs(values[index]-before)
		}
		for edges[i] < newer.end && closerToOlder(edges[i]) {
			edges[i]++
		}
		if edges[i] == newer.start {
			for edges[i] > older.start && closerToNewer(edges[i]-1) {
				edges[i]--
			}
		}
	}
	settled := levels[:0]
	for i, start := range edges {
		end := len(values)
		if i+1 < len(edges) {
			end = edges[i+1]
		}
		if end-start >= MinStepLength {
			settled = append(settled, level{start: start, end: end})
		}
	}
	return settled
}

// levelStarts returns the first index of every level in the cheapest fit.
func levelStarts(values []float64, noise, penalty float64) []int {
	n := len(values)
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(values[a], values[b]) })

	// cheapest[end] is the price of the best fit of values[:end], and from[end]
	// is where the last level of that fit starts.
	cheapest := make([]float64, n+1)
	from := make([]int, n+1)
	for end := 1; end <= n; end++ {
		cheapest[end] = math.Inf(1)
	}
	segment := newShrinkingSegment(values, order)
	for start := 0; start+MinStepLength <= n; start++ {
		if math.IsInf(cheapest[start], 1) {
			continue
		}
		segment.reset(start)
		for end := n; end-start >= MinStepLength; end-- {
			price := cheapest[start] + segment.distance()/noise + penalty
			if price < cheapest[end]-stepTie {
				cheapest[end], from[end] = price, start
			}
			segment.removeLast()
		}
	}
	var starts []int
	for end := n; end > 0; end = from[end] {
		starts = append(starts, from[end])
	}
	slices.Reverse(starts)
	return starts
}

// shrinkingSegment holds values[start:end] in sorted order while end moves down.
// Taking one value out of a sorted linked list moves the median by one place at
// most, so the summed distance from the median of every segment costs constant
// time.
type shrinkingSegment struct {
	values     []float64
	order      []int // indexes of values, by value
	rank       []int // position of each index in order
	prev, next []int // neighbors by value within the segment, -1 at the ends
	end        int   // exclusive
	size       int
	middle     int     // the lowest index of the upper half
	low, high  float64 // sums of the lower and the upper half
}

func newShrinkingSegment(values []float64, order []int) *shrinkingSegment {
	n := len(values)
	s := &shrinkingSegment{values: values, order: order, rank: make([]int, n), prev: make([]int, n), next: make([]int, n)}
	for position, index := range order {
		s.rank[index] = position
	}
	return s
}

// reset makes the segment values[start:].
func (s *shrinkingSegment) reset(start int) {
	s.end, s.size = len(s.values), len(s.values)-start
	s.low, s.high, s.middle = 0, 0, -1
	last, seen := -1, 0
	for _, index := range s.order {
		if index < start {
			continue
		}
		s.prev[index], s.next[index] = last, -1
		if last >= 0 {
			s.next[last] = index
		}
		if seen < s.size/2 {
			s.low += s.values[index]
		} else {
			if s.middle < 0 {
				s.middle = index
			}
			s.high += s.values[index]
		}
		last = index
		seen++
	}
}

// distance is the summed distance of the segment's values from their median.
func (s *shrinkingSegment) distance() float64 {
	if s.size%2 == 1 {
		return s.high - s.values[s.middle] - s.low
	}
	return s.high - s.low
}

// removeLast takes the newest value out of the segment.
func (s *shrinkingSegment) removeLast() {
	s.end--
	gone := s.end
	value := s.values[gone]
	inLow := s.rank[gone] < s.rank[s.middle]
	switch {
	case inLow && s.size%2 == 1: // the lower half needs one from the upper half
		s.low += s.values[s.middle] - value
		s.high -= s.values[s.middle]
		s.middle = s.next[s.middle]
	case inLow:
		s.low -= value
	case s.size%2 == 0: // the upper half needs one from the lower half
		below := s.prev[s.middle]
		s.high += s.values[below] - value
		s.low -= s.values[below]
		s.middle = below
	default:
		s.high -= value
		if gone == s.middle {
			s.middle = s.next[gone]
		}
	}
	before, after := s.prev[gone], s.next[gone]
	if before >= 0 {
		s.next[before] = after
	}
	if after >= 0 {
		s.prev[after] = before
	}
	s.size--
}

// sortedMedian sorts xs in place and returns its median.
func sortedMedian(xs []float64) float64 {
	slices.Sort(xs)
	middle := len(xs) / 2
	if len(xs)%2 == 1 {
		return xs[middle]
	}
	return (xs[middle-1] + xs[middle]) / 2
}
