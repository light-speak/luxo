package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
)

// Keep pure column and response-only reads as controls for query-time aggregation.
func BenchmarkBusinessAggregateGeneration(b *testing.B) {
	input := analyzePermissionFixture(b, businessAggregateSource)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator()
	for _, api := range input.Files[0].APIs {
		b.Run(api.Name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var out strings.Builder
				g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
			}
		})
	}
	b.Run("lookup", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var out strings.Builder
			g.compileFunction(&out, functions["lookup"], models, nil, nil, functions, selected, nil, "")
		}
	})
}
