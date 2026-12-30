package semantic

import (
	"strconv"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkCompareTypeArguments(b *testing.B) {
	makeType := func(depth int) *ResolvedType {
		item := &ResolvedType{Kind: TypeInt, Name: "Int"}
		for range depth {
			item = &ResolvedType{Kind: TypeGeneric, Name: "Box", TypeArgs: []*ResolvedType{item}}
		}
		return item
	}
	for _, depth := range []int{1, 4, 8, 12} {
		b.Run(strconv.Itoa(depth), func(b *testing.B) {
			left, right := makeType(depth), makeType(depth)
			b.ReportAllocs()
			for b.Loop() {
				if !sameResolvedType(left, right) {
					b.Fatal("equivalent types did not match")
				}
			}
		})
	}
}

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
