package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeQueryWindows(b *testing.B) {
	const model = `model Item @noTime { id: Int @id name: String pageSize: String }`
	for _, sample := range []struct {
		name, body string
	}{
		{"without_window", "return Item.where(id > 0).all()"},
		{"with_window", "return Item.where(id > 0).limit(maximum).offset(2).all()"},
		{"builder_alias", "val query = Item.where(id > 0) return query.limit(maximum).offset(2).all()"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, model+" api probe(maximum: Int): [Item] { "+sample.body+" }")
			files := []*ast.File{file}
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze(files); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}

func BenchmarkAnalyzeParameterizedScope(b *testing.B) {
	file := parseFile(b, `model Item @noTime {
  id: Int @id
  scope from(minimum: Int) = where(id >= minimum)
}`)
	b.ReportAllocs()
	for b.Loop() {
		if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
			b.Fatal(result.Errors)
		}
	}
}

func BenchmarkAnalyzeScopedQueries(b *testing.B) {
	const model = `model Item @noTime {
  id: Int @id
  active: Boolean
  scope live = where(active: true)
  scope chosen = where(active: true).orderBy(id.asc).limit(1)
}`
	for _, sample := range []struct{ name, api string }{
		{"inferred", "api listItems(): [Item] @scope(live)"},
		{"explicit", "api feed(): [Item] @scope(live) { return Item.select().all() }"},
		{"window", "api feed(): [Item] @scope(chosen) { return Item.offset(1).all() }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, model+"\n"+sample.api)
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
