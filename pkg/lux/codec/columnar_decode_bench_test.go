package codec

import (
	"strconv"
	"testing"
)

// Keep the decoder local, as in a generated reader. A helper returning the
// decoder would measure a possible heap escape in the benchmark itself.
func BenchmarkColumnarDecoder(b *testing.B) {
	for _, rows := range []int{0, 1, 128} {
		data := AppendVarint(nil, uint64(rows))
		data = append(data, 0)
		if rows > 0 {
			data = append(data, 1)
			for range rows {
				data = append(data, 2)
			}
		}
		data = append(data, 0)
		b.Run(strconv.Itoa(rows), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				d, count, arena := NewColumnarReader(data).Decoder(1)
				sum := int64(0)
				for d.NextField() {
					for range count {
						sum += d.ReadInt()
					}
				}
				if sum != int64(rows) || arena != 0 || d.Finish() != nil {
					b.Fatal("invalid columnar payload")
				}
			}
		})
	}
}
