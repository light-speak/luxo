package main

import (
	"math"
	"slices"
	"testing"
)

func TestMedianEnvelopeAgainstEveryCompletion(t *testing.T) {
	// Include ties and readings that land between the two middle elements.
	domain := []float64{0, 1, 3, 8}
	for n := 6; n <= 9; n++ {
		for i := 0; i <= n; i++ {
			for j := i; j <= n; j++ {
				prefix := make([]float64, n)
				for a := i; a < j; a++ {
					prefix[a] = 2
				}
				for a := j; a < n; a++ {
					prefix[a] = 5
				}
				lo, hi := medianBounds(prefix)
				gotLow, gotHigh := math.Inf(1), math.Inf(-1)
				trials := 1 << (2 * (10 - n))
				for x := 0; x < trials; x++ {
					full := slices.Clone(prefix)
					for k := 0; k < 10-n; k++ {
						full = append(full, domain[(x>>(2*k))%4])
					}
					slices.Sort(full)
					median := (full[4] + full[5]) / 2
					gotLow = min(gotLow, median)
					gotHigh = max(gotHigh, median)
				}
				if lo != gotLow || hi != gotHigh {
					t.Fatalf("prefix %v: envelope %g..%g, completions %g..%g", prefix, lo, hi, gotLow, gotHigh)
				}
			}
		}
	}
}

func TestPRBoundsNoTradeoffs(t *testing.T) {
	b := reading{100, 8, 1}
	repeat := func(r reading, n int) []reading { return slices.Repeat([]reading{r}, n) }
	for _, c := range []struct {
		name       string
		base, head []reading
		ok         bool
	}{
		{"unchanged", repeat(b, 6), repeat(b, 6), true},
		{"rounding guard", repeat(b, 6), repeat(reading{105, 8, 1}, 6), false},
		{"time below limit", repeat(b, 7), repeat(reading{104.99, 8, 1}, 7), true},
		{"fast yet more bytes", repeat(b, 6), repeat(reading{50, 9, 1}, 6), false},
		{"fast yet allocates", repeat(b, 6), repeat(reading{99, 1, 2}, 6), false},
		{"zero bytes", repeat(reading{1, 0, 0}, 6), repeat(reading{1, 0, 0}, 6), true},
		{"from zero", repeat(reading{1, 0, 0}, 6), repeat(reading{1, 1, 0}, 6), false},
		{"one zero time", repeat(b, 7), append(repeat(b, 6), reading{0, 8, 1}), false},
		{"non-finite", append(repeat(b, 6), reading{math.Inf(1), 8, 1}), repeat(b, 7), false},
		{"zero time", repeat(b, 6), repeat(reading{}, 6), false},
		{"ordered", append(repeat(b, 5), reading{1, 8, 1}), repeat(b, 6), false},
		{"outlier no longer decisive", append(repeat(b, 6), reading{1, 8, 1}), repeat(b, 7), true},
		{"late tail", repeat(b, 6), append(repeat(b, 4), reading{100, 8, 1}, reading{111, 8, 1}), false},
		{"overflow", repeat(reading{1e308, 8, 1}, 6), repeat(reading{1e308, 8, 1}, 6), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, ok := boundedPair(c.base, c.head)
			if ok != c.ok {
				t.Fatalf("allowed=%v, want %v", ok, c.ok)
			}
		})
	}
}
