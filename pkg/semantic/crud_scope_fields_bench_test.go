package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzePredicateScope(b *testing.B) {
	for _, width := range []int{3, 128} {
		var source strings.Builder
		source.WriteString("model Item @noTime { id: Int @id\n")
		for i := 1; i < width; i++ {
			fmt.Fprintf(&source, "f%d: Int\n", i)
		}
		source.WriteString("}\napi items(value: Int): [Item] { return Item.where(")
		for _, query := range []struct{ name, predicate string }{
			{"field", "f1 == value"},
			{"row", "it.f1 == value"},
			{"compound", "it.f1 == value && it.f2 > 0"},
		} {
			b.Run(fmt.Sprintf("%d/%s", width, query.name), func(b *testing.B) {
				file := parseFile(b, source.String()+query.predicate+").all() }")
				b.ReportAllocs()
				for b.Loop() {
					if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
						b.Fatal(result.Errors)
					}
				}
			})
		}
	}
}
