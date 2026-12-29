package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkBoundaryApplication(b *testing.B) {
	const start = "model Entry @noTime { id: Int @id } fn read(id: Int) {\n"
	for _, sample := range []struct{ name, body string }{
		{"capture", "async { val copy = id }"},
		{"find", "async { val found = Entry.where(id: id).first() }"},
		{"transaction", "transaction { val found = Entry.where(id: id).first() }"},
		{"nested", "transaction { val nestedID = id transaction { val found = Entry.where(id: nestedID).first() } }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			program := parseFile(b, start+strings.Repeat(sample.body+"\n", 8)+"}")
			b.ReportAllocs()
			for b.Loop() {
				if r := Analyze([]*ast.File{program}); len(r.Errors) > 0 {
					b.Fatal(r.Errors)
				}
			}
		})
	}
}
