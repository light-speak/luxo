package convert

import (
	"testing"
)

func BenchmarkListToString(b *testing.B) {
	ints := make([]int64, 128)
	raw := make([]byte, 4096)
	for i := range ints {
		ints[i] = 1000 + int64(i)
	}
	for i := range raw {
		raw[i] = byte(i)
	}
	b.Run("Int128", func(b *testing.B) {
		want := ToString(ints)
		var got string
		b.ReportAllocs()
		for b.Loop() {
			got = IntegerListToString(ints)
		}
		if got != want {
			b.Fatal("integer list changed")
		}
	})
	b.Run("Bytes4096", func(b *testing.B) {
		want := ToString(raw)
		var got string
		b.ReportAllocs()
		for b.Loop() {
			got = IntegerListToString(raw)
		}
		if got != want {
			b.Fatal("byte list changed")
		}
	})
}
