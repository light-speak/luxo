package dataloader

import (
	"testing"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

func BenchmarkProjectedBatchGroups(b *testing.B) {
	for _, test := range []struct {
		name      string
		alternate bool
	}{
		{"Equal", false},
		{"Alternating", true},
	} {
		b.Run(test.name, func(b *testing.B) {
			var reads [16][]*selection.Field
			for i := range reads {
				leaf := "id"
				if test.alternate && i%2 != 0 {
					leaf = "name"
				}
				reads[i] = []*selection.Field{{Name: "author", Children: []*selection.Field{{Name: leaf}}}}
			}
			b.ReportAllocs()
			for b.Loop() {
				var window batch[int, int]
				for key, fields := range reads {
					window.enqueue(key, fields, true)
				}
				if window.size() != len(reads) {
					b.Fatal("lost requests")
				}
			}
		})
	}
}
