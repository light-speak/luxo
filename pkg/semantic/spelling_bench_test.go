package semantic

import (
	"fmt"
	"testing"
)

// Once the first candidate is one edit away, only an exact match can win.
func BenchmarkSpellingAfterNearMatch(b *testing.B) {
	const target = "customerIdentifier"
	const near = "customerIdentifieX"
	for _, n := range []int{0, 1, 2} {
		names := []string{near}
		for i := range 96 {
			names = append(names, fmt.Sprintf("customerIdentifi%0*d", 2+n, i))
		}
		b.Run(fmt.Sprintf("delta%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if findClosestString(target, names) != near {
					b.Fatal("lost the closest identifier")
				}
			}
		})
	}
}
