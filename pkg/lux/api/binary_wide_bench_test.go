package api

import (
	"fmt"
	"slices"
	"testing"
)

func BenchmarkWideParameterPlan(b *testing.B) {
	for _, count := range []int{17, 256} {
		for _, stride := range []int{1, 1009} {
			name := fmt.Sprintf("count=%d/stride=%d", count, stride)
			params := wideParameters(count, 127, stride)
			b.Run(name+"/setup", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					newBinaryParamLookup(params)
				}
			})
			reversed := slices.Clone(params)
			slices.Reverse(reversed)
			b.Run(name+"/reorder", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					newBinaryParamLookup(reversed)
				}
			})
			b.Run(name+"/decode", func(b *testing.B) {
				registry, body := wideRequest(b, params)
				benchmarkIDDecode(b, registry, body, count)
			})
		}
	}
}
