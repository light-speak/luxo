package lsp

import (
	"strings"
	"testing"
)

func BenchmarkQueryFieldDefinition(b *testing.B) {
	const model = "model Record @noTime { id: Int @id order: Int label: String }\n"
	for _, tc := range []struct{ name, source string }{
		{"create", "fn edit() { Record.create(id: 1, or|der: 1) }"},
		{"find", "fn edit() { Record.find(where: id == 1, or|der: id.asc) }"},
		{"setter", "fn edit() { Record.create(id: 1, la|bel: \"hi\") }"},
		{"parameter", "fn edit(key: Int) { Record.find(id: k|ey) }"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			server, doc, pos := relationFixture(b, model+tc.source)
			word := doc.WordAt(pos)
			b.ReportAllocs()
			for b.Loop() {
				server.resolveDefinition(doc, word, pos)
			}
		})
	}
}

func BenchmarkInferredAPIEditor(b *testing.B) {
	const model = "model Ticket @noTime { id: Int @id rank: Int page: Int pageSize: Int }\n"
	for _, name := range []string{"listTicketsById", "listTop2TicketsByRank"} {
		b.Run("hover_"+name, func(b *testing.B) {
			server, doc, pos := relationFixture(b, model+"api "+name+"|")
			b.ReportAllocs()
			for b.Loop() {
				if server.resolveInferredAPIHover(doc, name, pos) == "" {
					b.Fatal("missing hover")
				}
			}
		})
	}
	for _, name := range []string{"getTicketBy", "listTicketsBy", "listTicketsByPage"} {
		b.Run("complete_"+name, func(b *testing.B) {
			server, doc, pos := relationFixture(b, model+"api "+name+"|")
			b.ReportAllocs()
			for b.Loop() {
				if len(server.getInferredAPICompletions(doc, pos, name)) == 0 {
					b.Fatal("missing completions")
				}
			}
		})
	}
}

func BenchmarkInferredPatternPreview(b *testing.B) {
	const model = "model User @noTime { id: Int @id email: String }\n"
	for _, name := range []string{"getUserByEmailNotLike", "getUserByEmailNotContaining", "getUserByEmail"} {
		b.Run(name, func(b *testing.B) {
			server, doc, pos := relationFixture(b, model+"api "+name+"|(value: String): User")
			b.ReportAllocs()
			for b.Loop() {
				if server.resolveInferredAPIHover(doc, name, pos) == "" {
					b.Fatal("missing signed preview")
				}
			}
		})
	}
}

func BenchmarkQueryReceiverCompletion(b *testing.B) {
	model := "model Record @noTime { id: Int @id label: String fixed: String @immutable }\n"
	for _, test := range []struct {
		name, source string
		extraModels  string
	}{
		{"model", "fn edit() { Record.| }", ""},
		{"completed_row", "fn edit(record: Record) { record.up|date(label: \"hello\") }", ""},
		{"incomplete_row", "fn edit(record: Record) { record.| }", ""},
		{"incomplete_query", "fn edit() { val rows = Record.where(id: 1) rows.| }", ""},
		{"bulk_arguments", "fn edit() { Record.updateMany(|) }", ""},
		{"where_scalar_fields", "fn edit() { Product.where(|) }", completionFilterFields},
		{"scoped_load", "api list(): [Record] @scope(visible) { Record.|load(1) return Record.all() }", completionScopedModels},
		{"scoped_load_pending", "api list(): [Record] @scope(visible) { return Record.|", completionScopedModels},
		{"scoped_scalar_load_pending", "api total(): Int @scope(visible) { val count = Record.where(id > 0).count() Record.|", completionScopedModels},
	} {
		b.Run(test.name, func(b *testing.B) {
			declarations := model
			if test.extraModels != "" {
				declarations = test.extraModels
			}
			prefix := declarations + strings.Repeat("fn unused() { val number = 1 }\n", 50)
			server, doc, pos := relationFixture(b, prefix+test.source)
			b.ReportAllocs()
			for b.Loop() {
				if len(server.getCompletions(doc, pos)) == 0 {
					b.Fatal("empty completions")
				}
			}
		})
	}
}
