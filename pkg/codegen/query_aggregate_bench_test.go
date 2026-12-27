package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
)

// Keep pure column and response-only reads as controls for query-time aggregation.
func BenchmarkBusinessAggregateGeneration(b *testing.B) {
	input := analyzePermissionFixture(b, businessAggregateSource)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator()
	for _, api := range input.Files[0].APIs {
		b.Run(api.Name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var out strings.Builder
				g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
			}
		})
	}
	b.Run("lookup", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var out strings.Builder
			g.compileFunction(&out, functions["lookup"], models, nil, nil, functions, selected, nil, "")
		}
	})
}

func BenchmarkAggregateContainerGeneration(b *testing.B) {
	input := analyzePermissionFixture(b, businessAggregateSource+`
type Statement { ledger: Ledger }
fn statement(id: Int): Statement { return Statement { ledger: Ledger.find(id) } }
fn wrap(row: Ledger): Statement { return Statement { ledger: row } }
api readArgument(id: Int): Statement { return wrap(Ledger.find(id)) }
api afterArgument(id: Int): Statement {
  val result = wrap(Ledger.find(id))
  val removed = Entry.deleteMany(where: it.ledgerRef == result.ledger.ref)
  if removed == 0 { throw error.NotFound }
  return result
}
api afterKeyChange(id: Int): Statement {
  val row = Ledger.find(id)
  row.ref = "new"
  return Statement { ledger: row }
}
api readOnly(id: Int): Statement {
  return Statement { ledger: Ledger.find(id) }
}
api afterWrite(id: Int): Statement {
  val row = Ledger.find(id)
  val removed = Entry.deleteMany(where: it.ledgerRef == row.ref)
  if removed == 0 { throw error.NotFound }
  return Statement { ledger: row }
}
api afterHelper(id: Int): Statement {
  val result = statement(id)
  val removed = Entry.deleteMany(where: it.ledgerRef == result.ledger.ref)
  if removed == 0 { throw error.NotFound }
  return result
}
`)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator().withModelReferences(input)
	for _, api := range input.Files[0].APIs {
		switch api.Name {
		case "readOnly", "afterWrite", "afterHelper", "readArgument", "afterArgument", "afterKeyChange":
			b.Run(api.Name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					var out strings.Builder
					g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
				}
			})
		}
	}
}
