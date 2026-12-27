package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkFieldHelperContext(b *testing.B) {
	for _, sample := range []struct{ name, source string }{
		{"plain", "model Item @noTime { id: Int @id owner: String value: Int }"},
		{"direct", "model Item @noTime { id: Int @id owner: String? @visible(my.id == 1) value: Int @beforeSave { it + 1 } }"},
		{"shared", `fn ok(n: Int): Boolean { return n > 0 }
model Item @noTime {
  id: Int @id
  owner: String? @visible(ok(my.id))
  extra: String? @visible(ok(2))
  enabled: Boolean @beforeSave { it && ok(1) }
}`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			input := []*ast.File{parseFile(b, sample.source)}
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze(input); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
