package schema

import (
	"testing"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

func BenchmarkViaSelectionDependencies(b *testing.B) {
	s := viaTestSchema(b)
	plan, err := s.PrepareSelectionDependencies("User")
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ label, expression string }{
		{"direct", "memberships { team { id } }"},
		{"via", "teams { id }"},
	} {
		fields, err := selection.Parse(tc.expression)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(tc.label, func(b *testing.B) {
			dst := make([]ComputedSource, 0, 2)
			b.ReportAllocs()
			for b.Loop() {
				got, err := plan.AppendSources(dst, fields)
				if err != nil || len(got) != 2 {
					b.Fatalf("got %v / %v", got, err)
				}
			}
		})
	}
	b.Run("prepare", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := s.PrepareSelectionDependencies("User"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
