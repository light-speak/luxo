package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeTransactionQueryBuilders(b *testing.B) {
	const query = `
    val query = Item.where(id: id)
    val alias = query.limit(1)
    count = count + alias.count()
`
	for _, sample := range []struct{ name, body string }{
		{"outside", strings.Repeat("if true {\n"+query+"}\n", 8)},
		{"inside", "transaction {\n" + strings.Repeat("if true {\n"+query+"}\n", 8) + "}\n"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, "model Item @noTime { id: Int @id } fn run(id: Int): Int { var count = 0\n"+sample.body+"return count }")
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
