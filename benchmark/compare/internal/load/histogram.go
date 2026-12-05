package load

import (
	"math"
	"math/bits"
	"time"
)

// Histogram retains bounded memory and reports upper bucket bounds (<=3.125%
// relative width after the first 64 nanoseconds), not false exact percentiles.
type Histogram struct {
	bins  [1920]uint64
	count uint64
}

func (h *Histogram) Record(d time.Duration) {
	n := uint64(max(d, 0))
	index := n
	if n >= 64 {
		shift := bits.Len64(n) - 6
		index = uint64(shift*32) + (n >> shift)
	}
	h.bins[index]++
	h.count++
}

func (h *Histogram) Merge(other *Histogram) {
	for i, n := range other.bins {
		h.bins[i] += n
	}
	h.count += other.count
}

func (h *Histogram) Quantile(q float64) time.Duration {
	if h.count == 0 {
		return 0
	}
	rank := uint64(math.Ceil(q * float64(h.count)))
	rank = max(rank, 1)
	var cumulative uint64
	for i, n := range h.bins {
		cumulative += n
		if cumulative < rank {
			continue
		}
		if i < 64 {
			return time.Duration(i)
		}
		shift, mantissa := i/32-1, uint64(i%32+32)
		upper := ((mantissa + 1) << shift) - 1
		return time.Duration(min(upper, uint64(math.MaxInt64)))
	}
	return 0
}
