package codec

import (
	"fmt"
	"math"
	"testing"
)

func BenchmarkSignedArray(b *testing.B) {
	for _, tc := range []struct {
		name  string
		start int64
	}{
		{"byte", 0}, {"two", 255}, {"three", 1000000}, {"four", 100000000}, {"wide", math.MaxInt64 - 1024}, {"mixed", 0},
	} {
		for _, n := range []int{1, 128, 1024} {
			data, _ := AppendArrayHeader(nil, n)
			for i := range n {
				v := tc.start + int64(i%32)
				if tc.name == "mixed" {
					v = []int64{-1, 255, 256, -1024, 1000000, 1 << 40, math.MinInt64}[i%7]
				}
				data = AppendSvarint(data, v)
			}
			b.Run(fmt.Sprintf("%s/%d", tc.name, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					d := NewDecoder(data)
					if values := d.ReadIntArray(); len(values) != n || d.Offset() != len(data) {
						b.Fatal(d.Err())
					}
				}
			})
		}
	}
}
