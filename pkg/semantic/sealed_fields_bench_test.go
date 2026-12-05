package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func BenchmarkAnalyzeSealedPayloads(b *testing.B) {
	for _, sample := range []struct {
		name             string
		variants, fields int
	}{
		{"scalar_control", 0, 0},
		{"one_field", 1, 1},
		{"sixteen_fields", 1, 16},
		{"many_variants", 128, 1},
		{"large_payload_catalog", 128, 16},
	} {
		var source strings.Builder
		if sample.variants == 0 {
			source.WriteString("fn echo(value: Int): Int { return value }")
		} else {
			source.WriteString("sealed Outcome {\n")
			for variant := range sample.variants {
				fmt.Fprintf(&source, "Value%d(", variant)
				for field := range sample.fields {
					if field != 0 {
						source.WriteString(", ")
					}
					fmt.Fprintf(&source, "field%d: Int", field)
				}
				source.WriteString(")\n")
			}
			source.WriteString("}")
		}
		file := parseFile(b, source.String())
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}

func BenchmarkAnalyzeSealedPayloadFlow(b *testing.B) {
	for _, sample := range []struct {
		prefix, body string
	}{
		{"", `
   for item in items {
    if item > 0 { total += current.value }
   }
   val alias = current
   val offset = when { choose -> current.value else -> alias.value }
   total + offset
`},
		{"any/", `
   val found = [1,2].any {
    total += current.value + it
    current = Outcome.Pending()
    true
   }
   total
`},
	} {
		for _, count := range []int{1, 128} {
			var source strings.Builder
			source.WriteString("sealed Outcome { Ready(value: Int) Pending }\n")
			for i := range count {
				fmt.Fprintf(&source, `
fn probe%d(value: Outcome, items: [Int], choose: Boolean): Int {
 var current = value
 return when(current) {
  is Ready -> {
   var total = 0
   %s
  }
  is Pending -> 0
 }
}
`, i, sample.body)
			}
			file := parseFile(b, source.String())
			b.Run(fmt.Sprintf("%s%d", sample.prefix, count), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
						b.Fatal(result.Errors)
					}
				}
			})
		}
	}
}
