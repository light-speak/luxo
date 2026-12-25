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

func BenchmarkQueryReceiverCompletion(b *testing.B) {
	model := "model Record @noTime { id: Int @id label: String fixed: String @immutable }\n"
	for _, test := range []struct {
		name, source string
	}{
		{"model", "fn edit() { Record.| }"},
		{"completed_row", "fn edit(record: Record) { record.up|date(label: \"hello\") }"},
		{"incomplete_row", "fn edit(record: Record) { record.| }"},
		{"incomplete_query", "fn edit() { val rows = Record.where(id: 1) rows.| }"},
		{"bulk_arguments", "fn edit() { Record.updateMany(|) }"},
	} {
		b.Run(test.name, func(b *testing.B) {
			prefix := model + strings.Repeat("fn unused() { val number = 1 }\n", 50)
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
