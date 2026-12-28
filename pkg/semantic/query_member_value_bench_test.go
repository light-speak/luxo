package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

// Measure valid field reads with a value, a type-shadowing parameter and a query column.
func BenchmarkAnalyzeRecordBindings(b *testing.B) {
	for _, bench := range []struct{ name, source string }{
		{"instance", "fn score(row: User): Int { return row.score + row.id }"},
		{"shadow", "fn score(User: User): Int { return User.score + User.id }"},
		{"query", "fn scores(): [User] { return User.where(it.score > 0).orderBy(id.asc).all() }"},
		{"construct", "fn makeRow(): User { return User { id: 1, score: 1 } }"},
		{"function-create", "fn add(id: Int): User { return create(User, id: id, score: 0) }"},
		{"group", "type Summary { score: Int total: Int } fn grouped(): [Summary] { return User.groupBy { it.score }.select { Summary { score: it.key, total: it.sum { it.score } } } }"},
	} {
		b.Run(bench.name, func(b *testing.B) {
			file := parseFile(b, staticModelFields+bench.source)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
