package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeMemberFind(b *testing.B) {
	for _, sample := range []struct{ name, query string }{
		{"named", "Entry.find(id: value).id"},
		{"named-many", "Entry.findMany(score: value, id: value, limit: value).size"},
		{"named-first", "Entry.findFirst(id: value)?.id ?: 0"},
		{"positional", "Entry.find(value).id"},
		{"where", "Entry.find(where: it.score == value).size"},
		{"function", "find(Entry, id: value).id"},
		{"chain", "Entry.where(score: value).findFirst(id: value)?.id ?: 0"},
		{"terminal", "Entry.where(score: value).count()"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			var input strings.Builder
			input.WriteString("model Entry @noTime { id: Int @id score: Int label: String }\n")
			for i := range 128 {
				fmt.Fprintf(&input, "api probe%d(value: Int): Int { return %s }\n", i, sample.query)
			}
			file := parseFile(b, input.String())
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
