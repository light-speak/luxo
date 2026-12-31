package main

import (
	"math"
	"slices"

	"github.com/light-speak/luxo/internal/benchlayout"
)

// The three metrics are independent. An inconclusive one keeps the entire pair.
type reading [3]float64 // ns/op, B/op, allocs/op

type sampleBounds struct {
	BaseMin reading
	HeadMax reading
}

// The final median averages the two central order statistics. Put every
// unobserved value below the prefix to get a lower bound, or above it to
// get an upper bound. This needs > half the observations, but no assumptions
// about their distribution or the significance of a partial sample.
func medianBounds(prefix []float64) (float64, float64) {
	const right = benchlayout.SamplePairs / 2
	slices.Sort(prefix)
	left := len(prefix) - right
	return (prefix[left-1] + prefix[left]) / 2, (prefix[right-1] + prefix[right]) / 2
}

func boundedPair(base, head []reading) (sampleBounds, bool) {
	var proof sampleBounds
	for metric := range proof.BaseMin {
		var x, y [benchlayout.SamplePairs]float64
		for i := range base {
			x[i], y[i] = base[i][metric], head[i][metric]
			if !eligibleReading(x[i], metric) || !eligibleReading(y[i], metric) {
				return sampleBounds{}, false
			}
		}
		low, _ := medianBounds(x[:len(base)])
		_, high := medianBounds(y[:len(head)])
		// Keep a 0.01 percentage point margin for benchstat's displayed delta.
		limit := low
		if metric == 0 {
			limit = low * (100 + benchlayout.MaxTimeRegression - 0.01) / 100
		}
		if math.IsInf(limit, 0) || high > limit {
			return sampleBounds{}, false
		}
		proof.BaseMin[metric], proof.HeadMax[metric] = low, high
	}
	return proof, true
}

func eligibleReading(v float64, metric int) bool {
	return v >= 0 && !math.IsInf(v, 1) && (metric != 0 || v > 0)
}
