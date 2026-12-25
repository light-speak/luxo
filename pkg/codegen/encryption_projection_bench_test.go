package codegen

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func BenchmarkGenerateProjectionScanner(b *testing.B) {
	for _, directive := range []string{"", "@encrypt"} {
		name := "plain"
		if directive != "" {
			name = "encrypted"
		}
		b.Run(name, func(b *testing.B) {
			owner := parseStreamEnumSource(b, "origin/owner/vault.luxo", "model Vault @noTime { id: Int @id code: String "+directive+" }")
			reader := parseStreamEnumSource(b, "origin/reader/vault.luxo", "extend Vault { code: String }")
			files := []*ast.File{owner, reader}
			result := semantic.AnalyzeModules(files)
			if len(result.Errors) != 0 {
				b.Fatal(result.Errors)
			}
			result.Files = files[1:]
			b.ReportAllocs()
			for b.Loop() {
				g := defaultGenerator()
				g.events = BuildEventContext(files, "")
				if len(g.generateDBFile(result, "generated", nil)) == 0 {
					b.Fatal("missing projection scanner")
				}
			}
		})
	}
}
