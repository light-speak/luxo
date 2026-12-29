package codegen

import (
	"slices"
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

const behaviorAggregateSnapshotSource = businessAggregateSource + `
type SnapshotBox { left: Ledger? right: Ledger? note: String? }
type SnapshotList { items: [SnapshotBox] }

api literalSnapshot(): Ledger {
  return Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }
}
api implicitSnapshot(): Ledger {
  val row = Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }
  row
}
api incompleteLiteral(): Ledger {
  return Ledger { id: 99, ref: "manual", balance: 42 }
}
api incompleteBranch(incomplete: Boolean): Ledger {
  if incomplete { return Ledger { id: 99, ref: "manual", balance: 42 } }
  return Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }
}
api nonaggregateSnapshot(): Entry {
  return Entry { id: 12, ledgerRef: "manual", amount: 7 }
}
api snapshotAliasAfterGuard(stop: Boolean): Ledger {
  val row = Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }
  if stop { throw error.NotFound }
  return row
}
api snapshotAliasAfterWrite(): Ledger {
  val row = Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }
  val _ = Entry.deleteMany(where: it.id == 1)
  return row
}
api orderedSnapshots(): SnapshotBox {
  return SnapshotBox {
    right: Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 },
    left: Ledger { id: 17, ref: "other", balance: 5, quantity: 2 },
    note: null
  }
}
api nestedSnapshots(): SnapshotList {
  return SnapshotList { items: [
    SnapshotBox { left: Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }, note: "first" },
    SnapshotBox { left: Ledger { id: 17, ref: "other", balance: 5, quantity: 2 }, right: null, note: null }
  ] }
}
api mixedSnapshots(): [SnapshotBox] {
  return [
    SnapshotBox { left: Ledger.find(1), right: null, note: "first" },
    SnapshotBox { left: Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }, right: null, note: null }
  ]
}
api snapshotOrEmpty(empty: Boolean): [Ledger] {
  if empty { return [] }
  return [Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }]
}
api snapshotOrCall(useStored: Boolean): Ledger {
  if useStored { return lookup(1) }
  return Ledger { id: 99, ref: "manual", balance: 42, quantity: 1 }
}
api nullSnapshot(): Ledger? { return null }
api emptySnapshots(): SnapshotList { return SnapshotList { items: [] } }
api opaqueSnapshot(): Ledger @native
api thrownSnapshot(): Ledger { throw error.NotFound }
`

// Measure the analysis used by behavior inspection without timing code generation.
func BenchmarkBehaviorAggregateSnapshotPaths(b *testing.B) {
	input := analyzePermissionFixture(b, behaviorAggregateSnapshotSource)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	cases := map[string][]string{
		"literalSnapshot": {""},
		"nestedSnapshots": {"items.left"},
		"mixedSnapshots":  {"right.*"},
		"snapshotOrCall":  nil,
	}
	for _, api := range input.Files[0].APIs {
		want, ok := cases[api.Name]
		if !ok {
			continue
		}
		b.Run(api.Name, func(b *testing.B) {
			if got := AggregateSnapshotPaths(api.Body, models); !slices.Equal(got, want) {
				b.Fatalf("snapshot paths = %q, want %q", got, want)
			}
			b.ReportAllocs()
			for b.Loop() {
				AggregateSnapshotPaths(api.Body, models)
			}
		})
	}
}

// The same inputs exercise ordinary generation with explicit and queried aggregates.
func BenchmarkAggregateSnapshotResponseGeneration(b *testing.B) {
	input := analyzePermissionFixture(b, behaviorAggregateSnapshotSource)
	if len(input.Errors) != 0 {
		b.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator().withModelReferences(input)
	for _, api := range input.Files[0].APIs {
		switch api.Name {
		case "literalSnapshot", "nestedSnapshots", "mixedSnapshots":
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
