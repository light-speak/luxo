package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

// Many handlers can refer to the same wide recursive DTO. Include graph
// preparation once per generation, not once per individual method.
func BenchmarkRPCSignatureGeneration(b *testing.B) {
	for _, n := range []int{1, 128} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("type Item { next: Item?\n")
			for i := range 32 {
				fmt.Fprintf(&source, "field%d: Int = %d\n", i, i)
			}
			source.WriteString("}\n")
			for i := range n {
				fmt.Fprintf(&source, "api echo%d(input: Item): Item { return input }\n", i)
			}
			input := semantic.AnalyzeModules([]*ast.File{parseStreamEnumSource(b, "origin/catalog/item.luxo", source.String())})
			if len(input.Errors) > 0 {
				b.Fatal(input.Errors)
			}
			ids := StableIDs{ModelFields: map[string]map[string]int{"Item": {"next": 1}}, APIs: map[string]int{}}
			for i := range 32 {
				ids.ModelFields["Item"][fmt.Sprintf("field%d", i)] = i + 2
			}
			for i := range n {
				ids.APIs[fmt.Sprintf("echo%d", i)] = i + 1
			}
			g := mustNewGenerator(b, GeneratorConfig{IDs: completeFixtureAPIIDs(input, ids)})
			g.objectDefaults = collectObjectDefaults(input.Files)
			apis := g.collectSchemaAPIs(input, nil)
			if len(apis) != n {
				b.Fatal(len(apis))
			}
			b.ReportAllocs()
			for b.Loop() {
				types := g.rpcTypes(input, nil, nil)
				var method rpcShape
				for _, a := range apis {
					if len(method.signature(g, a, types)) != 32 {
						b.Fatal("signature")
					}
				}
			}
		})
	}
}
