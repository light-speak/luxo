package semantic

import (
	"fmt"

	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeModuleAddressNames(b *testing.B) {
	for _, sample := range []struct {
		label, last string
		errors      int
	}{
		{"lowercase", "shop15", 0},
		{"mixed", "Shop15", 0},
		{"collision", "Shop0", 1},
	} {
		b.Run(sample.label, func(b *testing.B) {
			files := make([]*ast.File, 16)
			for i := range files {
				module := fmt.Sprintf("shop%d", i)
				if i == len(files)-1 {
					module = sample.last
				}
				file := parseFile(b, fmt.Sprintf("api read%d(): Int { return %d }", i, i))
				file.Name = "origin/" + module + "/main.luxo"
				files[i] = file
			}
			b.ReportAllocs()
			for b.Loop() {
				if result := AnalyzeModules(files); len(result.Errors) != sample.errors {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
