package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeTypeNameCalls(b *testing.B) {
	for _, sample := range []struct{ name, source string }{
		{"independent", `type Box<T> { value: T }
fn read(value: Int): Int { return value }
fn probe(): Int { return read(7) }`},
		{"shared", `type Box<T> { value: T }
fn Box(value: Int): Int { return value }
fn probe(): Int { return Box(7) }`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			file := parseFile(b, sample.source)
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
