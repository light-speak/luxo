package codegen

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkDiagnosticMigrationArrayState(b *testing.B) {
	for _, sample := range []struct{ name, field string }{
		{"int", "[Int]"},
		{"decimal", "[Decimal]"},
		{"constrained", "[Decimal] @decimal(10, 2)"},
	} {
		for _, count := range []int{1, 128} {
			b.Run(fmt.Sprintf("%s/%d", sample.name, count), func(b *testing.B) {
				var source strings.Builder
				for i := range count {
					fmt.Fprintf(&source, "model Record%d @noTime { amounts: %s }\n", i, sample.field)
				}
				input := analyzePermissionFixture(b, source.String())
				dialect := pgDialect()
				b.ReportAllocs()
				for b.Loop() {
					state, err := ComputeState(input, nil, dialect)
					if err != nil {
						b.Fatal(err)
					}
					migrationDefaultStateSink = state
				}
			})
		}
	}
}
