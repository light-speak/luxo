package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkRepeatedScopedReads(b *testing.B) {
	for _, sample := range []struct{ name, directive, body string }{
		{"all", "", "return Item.all()"},
		{"ordered", "@scope(ordered)", "return Item.all()"},
		{"window", "@scope(page)", "return Item.all()"},
		{"alias", "@scope(ordered)", "val q = Item.where(id > 1) return q.first()"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			var source strings.Builder
			source.WriteString(`model Item @noTime {
                id: Int @id
                scope ordered = where(id > 0).orderBy(id.desc)
                scope page = where(id > 0).orderBy(id.desc).offset(1).limit(8)
            }`)
			resultType := "[Item]"
			if sample.name == "alias" {
				resultType = "Item?"
			}
			for i := range 32 {
				fmt.Fprintf(&source, "\napi read%d(): %s %s { %s }", i, resultType, sample.directive, sample.body)
			}
			files := []*ast.File{parseFile(b, source.String())}
			b.ReportAllocs()
			for b.Loop() {
				if result := AnalyzeModules(files); len(result.Errors) != 0 || len(result.Warnings) != 0 {
					b.Fatal(result.Errors, result.Warnings)
				}
			}
		})
	}
}
