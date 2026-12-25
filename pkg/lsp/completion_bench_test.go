package lsp

import (
	"fmt"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkInferredFieldCompletion(b *testing.B) {
	for _, count := range []int{1, 128} {
		model := &ast.ModelDecl{Name: "User"}
		for index := range count {
			model.Fields = append(model.Fields, &ast.FieldDecl{
				Name: fmt.Sprintf("field%d", index), Type: &ast.TypeRef{Name: "String"},
			})
		}
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if items := buildModelAPICompletions(model, nil, "get"); len(items) < count {
					b.Fatal("completion lost declared fields")
				}
			}
		})
	}
}

func BenchmarkBatchMemberCompletion(b *testing.B) {
	const model = "model Tag @noTime { id: Int @id name: String }\n"
	for _, sample := range []struct{ name, source string }{
		{"model", "fn add(records: [Tag]) { Tag.|createMany(records) }"},
		{"row", "fn show(row: Tag) { val value = row.|name }"},
		{"shadow", "fn show(Tag: Tag) { val value = Tag.|name }"},
		{"loop", "fn show(rows: [Tag]) { for Tag in rows { val value = Tag.|name } }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			s, doc, pos := relationFixture(b, model+sample.source)
			if doc.File == nil || len(doc.File.Functions) != 1 {
				b.Fatal("completion needs a parsed function")
			}
			b.ReportAllocs()
			for b.Loop() {
				if len(s.getCompletions(doc, pos)) == 0 {
					b.Fatal("no members")
				}
			}
		})
	}
}

func BenchmarkGroupedSelectCompletion(b *testing.B) {
	const definitions = "model Item @noTime { id: Int @id } type Summary { total: Int } "
	const query = "Item.groupBy { it.id }.|select { Summary { total: it.count() } }"
	for _, sample := range []struct{ name, source string }{
		{"query", "fn probe() { " + query + " }"},
		{"collection lambda", "fn probe() { [1].forEach { _ -> " + query + " } }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			server, doc, pos := relationFixture(b, definitions+sample.source)
			b.ReportAllocs()
			for b.Loop() {
				server.getCompletions(doc, pos)
			}
		})
	}
}
