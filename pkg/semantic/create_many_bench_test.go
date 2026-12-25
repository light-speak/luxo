package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeCreateMany(b *testing.B) {
	for _, sample := range []struct{ name, declarations, call string }{
		{"model", "", `Tag.createMany(records)`},
		{"function", "", `createMany(Tag, records)`},
		{"ordinary function", `fn identity(records: [Tag]): [Tag] { return records }`, `identity(records)`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, `model Tag @noTime { id: Int @id } `+sample.declarations+
				` api probe(records: [Tag]): [Tag] { return `+sample.call+` }`)
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
