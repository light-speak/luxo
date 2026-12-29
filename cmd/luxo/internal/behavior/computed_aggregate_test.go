package behavior

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
)

const computedSumSource = `model PurchaseLine @noTime @soft {
 id: Int @id
 purchaseRef: String
 qty: Int
 unitPrice: Int
}
model Purchase @noTime @crud(only: [get]) {
 id: Int @id
 ref: String @unique
 lines: [PurchaseLine] @by(ref -> purchaseRef) @hidden
 val total: Int get @sum(lines.qty)
}
`

func TestComputedAggregateColumnChange(t *testing.T) {
	const entry = "api:orders/getPurchase"
	before := computedSumGraph(t, computedSumSource, "qty", "Ref", "purchase_ref")
	after := computedSumGraph(t, strings.Replace(computedSumSource, "lines.qty", "lines.unitPrice", 1), "unit_price", "Ref", "purchase_ref")

	t.Run("reverse lookup", func(t *testing.T) {
		requireUse(t, query(t, before, "PurchaseLine.qty"), entry, "column")
		requireUse(t, query(t, after, "PurchaseLine.unitPrice"), entry, "column")
		requireUse(t, query(t, before, "Purchase.ref"), entry, "relation")
		requireUse(t, query(t, before, "PurchaseLine.purchaseRef"), entry, "relation")
		requireUse(t, query(t, before, "PurchaseLine.deletedAt"), entry, "filter")
		for _, side := range []struct {
			graph  *Graph
			unused string
		}{{before, "PurchaseLine.unitPrice"}, {after, "PurchaseLine.qty"}} {
			if got := query(t, side.graph, side.unused).Entries; len(got) != 0 {
				t.Errorf("unused aggregate column %s reached %+v", side.unused, got)
			}
		}
	})

	t.Run("behavior diff", func(t *testing.T) {
		changes := before.Diff(after)
		if len(changes) != 1 || changes[0].ID != "field:orders/Purchase.total" ||
			!slices.Equal(changes[0].Entries, []string{entry}) {
			t.Fatalf("changing the aggregate operand should report its field and entry: %+v", changes)
		}
		for i, steps := range [][]Step{changes[0].Before, changes[0].After} {
			column := []string{"qty", "unitPrice"}[i]
			if !slices.ContainsFunc(steps, func(s Step) bool {
				return s.Kind == "column" && s.Target == "field:orders/PurchaseLine."+column
			}) {
				t.Errorf("missing aggregate operand %s in %+v", column, steps)
			}
		}
	})
}

func TestComputedAggregateRelationKeyChange(t *testing.T) {
	source := strings.NewReplacer(
		"purchaseRef: String", "purchaseRef: String\n alternateRef: String",
		"ref: String @unique", "ref: String @unique\n publicRef: String @unique",
	).Replace(computedSumSource) + "\napi getLine(id: Int): PurchaseLine { return PurchaseLine.find(id) }"
	before := computedSumGraph(t, source, "qty", "Ref", "purchase_ref")
	const entry = "api:orders/getPurchase"
	for _, sample := range []struct {
		name, mapping, goKey, column, unused, used string
	}{
		{"remote", "ref -> alternateRef", "Ref", "alternate_ref", "PurchaseLine.purchaseRef", "PurchaseLine.alternateRef"},
		{"local", "publicRef -> purchaseRef", "PublicRef", "purchase_ref", "Purchase.ref", "Purchase.publicRef"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			after := computedSumGraph(t, strings.Replace(source, "ref -> purchaseRef", sample.mapping, 1), "qty", sample.goKey, sample.column)
			requireUse(t, query(t, before, sample.unused), entry, "relation")
			requireUse(t, query(t, after, sample.used), entry, "relation")
			if got := query(t, after, sample.unused).Entries; slices.ContainsFunc(got, func(used Entry) bool {
				return used.ID == entry && slices.Contains(used.Uses, "relation")
			}) {
				t.Fatalf("the aggregate still uses its previous key: %+v", got)
			}
			for _, changes := range [][]Change{before.Diff(after), after.Diff(before)} {
				if len(changes) != 1 || changes[0].ID != "field:orders/Purchase.total" ||
					!slices.Equal(changes[0].Entries, []string{entry}) {
					t.Fatalf("changing the aggregate key should report only its field and entry: %+v", changes)
				}
			}
		})
	}
}

func TestComputedAggregateUsesEachRelationsTarget(t *testing.T) {
	g := fixture(t, "inventory", `model Stock @noTime { id: Int @id parcelId: Int qty: Int }
model Return @noTime { id: Int @id parcelId: Int qty: Int }
model Parcel @noTime @crud(only: [get]) {
 id: Int @id
 stock: [Stock] @hidden
 returns: [Return] @hidden
 val available: Int get @max(stock.qty)
 val smallestReturn: Int get @min(returns.qty)
 val returnCount: Int get @count(returns)
}`)
	const entry = "api:inventory/getParcel"
	for _, item := range []struct{ name, model, aggregate string }{
		{"available", "Stock", "max"},
		{"smallestReturn", "Return", "min"},
	} {
		field := "field:inventory/Parcel." + item.name
		guardStep(t, g, field, "query", "model:inventory/"+item.model, item.aggregate)
		guardStep(t, g, field, "column", "field:inventory/"+item.model+".qty", item.aggregate)
		requireUse(t, query(t, g, item.model+".parcelId"), entry, "relation")
		requireUse(t, query(t, g, item.model+".qty"), entry, "column")
	}
	const count = "field:inventory/Parcel.returnCount"
	guardStep(t, g, count, "query", "model:inventory/Return", "count")
	guardStep(t, g, count, "relation", "field:inventory/Parcel.returns", "")
	for _, step := range g.nodes[count].Steps {
		if step.Kind == "column" {
			t.Errorf("count(*) claimed a value column: %+v", step)
		}
	}
}

func TestComputedAggregateMissingSourceIsIncomplete(t *testing.T) {
	for _, sample := range []struct{ model, field string }{
		{"Purchase", "lines"},
		{"PurchaseLine", "qty"},
	} {
		t.Run(sample.field, func(t *testing.T) {
			result, catalog := checkedGuardFixture(t, "orders", computedSumSource)
			omitGuardFixtureField(t, result, sample.model, sample.field)
			g := Build(result, catalog)
			const entry = "api:orders/getPurchase"
			if report := query(t, g, entry); !report.Incomplete || !slices.Contains(report.UnresolvedEntries, entry) {
				t.Fatalf("missing aggregate source %s still reported complete: %+v", sample.field, report)
			}
		})
	}
}

func TestComputedAggregateUnresolvedParts(t *testing.T) {
	for _, sample := range []struct {
		name string
		edit func(*ast.File)
	}{
		{"missing target model", func(file *ast.File) {
			file.Models = file.Models[1:]
		}},
		{"missing argument", func(file *ast.File) {
			declaredField(file.Models[1], "total").Computed.Directives[0].Args = nil
		}},
		{"unresolved column operand", func(file *ast.File) {
			argument := declaredField(file.Models[1], "total").Computed.Directives[0].Args[0]
			argument.Value = argument.Value.(*ast.MemberExpr).Object
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result, catalog := checkedGuardFixture(t, "orders", computedSumSource)
			sample.edit(result.Files[0])
			const entry = "api:orders/getPurchase"
			g := Build(result, catalog)
			if report := query(t, g, entry); !report.Incomplete || !slices.Contains(report.UnresolvedEntries, entry) {
				t.Fatalf("unresolved aggregate still reported complete: %+v", report)
			}
		})
	}
}

func computedSumGraph(t *testing.T, source, sqlColumn, goKey, sqlKey string) *Graph {
	t.Helper()
	result, catalog := checkedGuardFixture(t, "orders", source)
	lock := lockfile.New()
	if err := lock.Update(catalog); err != nil {
		t.Fatal(err)
	}
	generated, err := codegen.Generate(result, "orders", codegen.GeneratorConfig{IDs: lock.IDs()})
	if err != nil {
		t.Fatal(err)
	}
	sql := `SELECT "` + sqlKey + `", COALESCE(SUM("` + sqlColumn + `"), 0)::bigint FROM "purchase_lines" ` +
		`WHERE "` + sqlKey + `" = ANY($1) AND "deleted_at" IS NULL GROUP BY "` + sqlKey + `"`
	handler := string(generated.Files["handler.gen.go"])
	if !strings.Contains(handler, sql) {
		t.Fatalf("generated handler is missing the relationship aggregate SQL: %s", sql)
	}
	if key := "keys = append(keys, item." + goKey + ")"; !strings.Contains(handler, key) {
		t.Fatalf("generated handler is missing the local aggregate key: %s", key)
	}
	return Build(result, catalog)
}

func TestExplicitAggregateSnapshotIsProjectionOnly(t *testing.T) {
	source := computedSumSource + `
api manual(): Purchase { return Purchase { id: 99, ref: "manual", total: 42 } }
api manualList(): [Purchase] { [Purchase { id: 99, ref: "manual", total: 42 }] }
api manualAlias(): Purchase {
 val row = Purchase { id: 99, ref: "manual", total: 42 }
 return row
}
api mixed(manual: Boolean): Purchase {
 if manual { return Purchase { id: 99, ref: "manual", total: 42 } }
 return Purchase.find(1)
}
api snapshotFromQuery(id: Int): Purchase {
 val row = Purchase.find(id)
 return Purchase { id: id, ref: row.ref, total: row.total }
}
api snapshotFromRelation(id: Int): Purchase {
 val row = Purchase.find(id)
 return Purchase { id: id, ref: row.ref, total: row.lines.size() }
}
api paged(): [Purchase] @paginate { return Purchase.all() }
api unknown(id: Int): Purchase @native
`
	g := fixture(t, "orders", source)

	for _, target := range []string{"PurchaseLine.qty", "PurchaseLine.deletedAt", "PurchaseLine.purchaseRef"} {
		report := query(t, g, target)
		for _, entry := range report.Entries {
			if slices.Contains([]string{"api:orders/manual", "api:orders/manualList", "api:orders/manualAlias"}, entry.ID) {
				t.Errorf("supplied aggregate gives %s a storage dependency on %s: %+v", entry.ID, target, entry.Uses)
			}
		}
	}
	for _, suffix := range []string{"manual", "manualList", "manualAlias"} {
		id := "api:orders/" + suffix
		report := query(t, g, id)
		if slices.ContainsFunc(report.Nodes, func(node *Node) bool { return node.ID == "model:orders/PurchaseLine" }) {
			t.Errorf("supplied aggregate gives %s an executable query: %+v", id, report.Nodes)
		}
		requireUse(t, query(t, g, "Purchase.total"), id, "projection")
	}
	column := query(t, g, "PurchaseLine.qty")
	requireUse(t, column, "api:orders/getPurchase", "column")
	requireUse(t, column, "api:orders/mixed", "column")
	requireUse(t, column, "api:orders/paged", "column")
	requireUse(t, column, "api:orders/snapshotFromQuery", "column")
	requireUse(t, query(t, g, "PurchaseLine.deletedAt"), "api:orders/snapshotFromRelation", "filter")
	guardStep(t, g, "api:orders/paged", "pagination", "model:orders/Purchase", databasePagination)
	if report := query(t, g, "api:orders/unknown"); !report.Incomplete {
		t.Fatalf("opaque source reported complete: %+v", report)
	}

	for _, change := range g.Diff(fixture(t, "orders", strings.Replace(source, "lines.qty", "lines.unitPrice", 1))) {
		if change.ID == "field:orders/Purchase.total" {
			if slices.Contains(change.Entries, "api:orders/manual") {
				t.Errorf("aggregate implementation change affects supplied snapshot: %+v", change)
			}
			return
		}
	}
	t.Fatal("missing aggregate change")
}

func TestNestedAggregateSnapshotOnlySuppressesItsOwnPath(t *testing.T) {
	g := fixture(t, "orders", computedSumSource+`
model ReceiptLine @noTime { id: Int @id receiptId: Int qty: Int }
model Receipt @noTime {
 id: Int @id
 lines: [ReceiptLine] @hidden
 val total: Int get @sum(lines.qty)
}
type Envelope { purchase: Purchase? receipt: Receipt? }
type Collection { items: [Envelope] }
api wrapped(): Envelope {
 return Envelope { purchase: Purchase { id: 99, ref: "manual", total: 42 }, receipt: null }
}
api mixed(): Envelope {
 return Envelope { purchase: Purchase { id: 99, ref: "manual", total: 42 }, receipt: Receipt.find(1) }
}
api wrappedList(): Collection {
 return Collection { items: [Envelope { purchase: Purchase { id: 99, ref: "manual", total: 42 }, receipt: null },
                            Envelope { purchase: null, receipt: null }] }
}
api mixedList(): Collection {
 return Collection { items: [Envelope { purchase: Purchase { id: 99, ref: "manual", total: 42 }, receipt: null },
                            Envelope { purchase: Purchase.find(1), receipt: null }] }
}
api mixedBranches(manual: Boolean): Envelope {
 if manual { return Envelope { purchase: Purchase { id: 99, ref: "manual", total: 42 }, receipt: null } }
 return Envelope { purchase: Purchase.find(1), receipt: null }
}
api snapshotPage(): [Purchase] @paginate {
 return [Purchase { id: 99, ref: "manual", total: 42 }]
}
type Duo { computed: Purchase supplied: Purchase }
api siblings(): Duo {
 return Duo { computed: Purchase.find(1), supplied: Purchase { id: 99, ref: "manual", total: 42 } }
}
api absent(): Envelope? { return null }
api emptyList(): Collection { return Collection { items: [] } }
api emptyPage(): [Purchase] @paginate { return [] }
api opaque(): Envelope @native
`)
	column := query(t, g, "PurchaseLine.qty")
	for _, name := range []string{"mixedBranches", "mixedList", "getPurchase", "siblings"} {
		requireUse(t, column, "api:orders/"+name, "column")
	}
	for _, name := range []string{"wrapped", "mixed", "wrappedList", "snapshotPage", "absent", "emptyList", "emptyPage"} {
		id := "api:orders/" + name
		if hasEntryUse(column, id, "column") {
			t.Errorf("%s acquired a database aggregate from a supplied nested value", id)
		}
		if report := query(t, g, id); slices.ContainsFunc(report.Nodes, func(node *Node) bool {
			return node.ID == "model:orders/PurchaseLine"
		}) {
			t.Errorf("forward %s acquired a database aggregate from a supplied nested value", id)
		}
		requireUse(t, query(t, g, "Purchase.total"), id, "projection")
	}
	receiptColumn := query(t, g, "ReceiptLine.qty")
	requireUse(t, receiptColumn, "api:orders/mixed", "column")
	for _, name := range []string{"wrapped", "wrappedList", "mixedList", "mixedBranches", "absent", "emptyList"} {
		if hasEntryUse(receiptColumn, "api:orders/"+name, "column") {
			t.Errorf("%s acquired a database aggregate from a missing nested value", name)
		}
	}
	projection := g.nodes["projection:orders/Duo.*:local:snapshot:.supplied"]
	if projection == nil {
		t.Fatal("missing projection with distinct snapshot provenance for the supplied sibling")
	}
	if !slices.ContainsFunc(projection.Steps, func(step Step) bool {
		return step.Target == "projection:orders/Purchase.*:local:snapshot"
	}) || !slices.ContainsFunc(projection.Steps, func(step Step) bool {
		return step.Target == "projection:orders/Purchase.*:local"
	}) {
		t.Errorf("same-model siblings shared one aggregate provenance: %+v", projection.Steps)
	}
	if report := query(t, g, "api:orders/opaque"); !report.Incomplete {
		t.Errorf("opaque return lost its uncertainty: %+v", report)
	}
}

func TestAbsentParentDoesNotActivateRelationAggregates(t *testing.T) {
	g := fixture(t, "orders", computedSumSource+`
model Tracking @noTime {
 id: Int @id
 purchaseId: Int
 purchase: Purchase @by(purchaseId -> id)
}
api missing(): Tracking? { return null }
api present(id: Int): Tracking { return Tracking.find(id) }
`)
	quantity := query(t, g, "PurchaseLine.qty")
	requireUse(t, quantity, "api:orders/present", "column")
	if hasEntryUse(quantity, "api:orders/missing", "column") {
		t.Errorf("null parent activated the child aggregate: %+v", quantity.Entries)
	}
}
