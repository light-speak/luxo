package sourcecontext

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

const modelSource = `model Order @noTime { id: Int @id @auto @serial status: Int }
model Shipment @noTime { id: Int @id status: Int }
type Input { status: Int }
fn inspect(row: Order, status: Int): Int {
  if status > 0 { return row.status }
  return status
}
fn first(row: Order, depth: Int): Int {
  if depth > 0 { return second(row, depth - 1) }
  return inspect(row, 1)
}
fn second(row: Order, depth: Int): Int { return first(row, depth) }
api relay(row: Order): Int { return first(row, 2) }
api place(status: Int): Order { return Order.create(status: status) }
api freePlace(status: Int): Order { return create(Order, status: status) }
api revise(status: Int): Int {
  val query = Order.where(it.status == status)
  return query.updateMany(status: status)
}
api named(status: Int): Int { return Order.where(status: status).update(status: status) }
api filter(status: Int): Int { return Order.where(status == status).count() }
api lambda(status: Int): Int { return Order.where { current -> current.status == status }.count() }
api quantity(status: Int): Int { return count(Order, where: status == status) }
api set(row: Order, status: Int): Int {
  row.status = status
  row.status += 1
  return row.status
}
api unrelated(row: Shipment, status: Int): Int {
  val Order = row
  return Order.status + status
}
api send(status: Int): Input { return Input { status: status } }
api inbound(dto: Input): Int { return dto.status }
`

func TestLookupSourceSites(t *testing.T) {
	result := analyze(t, source{file: "origin/order/action.luxo", content: modelSource})
	got := Lookup(result, "order", "Order", "status")
	want := []string{
		"order.inspect:read:5", "order.place:write:14", "order.freePlace:write:15",
		"order.revise:filter:17", "order.revise:write:18", "order.named:filter:20", "order.named:write:20",
		"order.filter:filter:21", "order.lambda:filter:22", "order.quantity:filter:23",
		"order.set:write:25", "order.set:read:26", "order.set:write:26", "order.set:read:27",
	}
	assertSites(t, got, want)
	assertEntries(t, got, "order.filter", "order.freePlace", "order.lambda", "order.named", "order.place", "order.quantity", "order.relay", "order.revise", "order.set")
	if got.Incomplete {
		t.Fatal("ordinary checked source was reported as incomplete")
	}
	payload := Lookup(result, "order", "Input", "status")
	assertSites(t, payload, []string{"order.send:write:33", "order.inbound:read:34"})
	assertEntries(t, payload, "order.inbound", "order.send")
}

func TestLookupCrossModuleAndUncertainSources(t *testing.T) {
	result := analyze(t,
		source{"origin/common/order.luxo", `model Order @noTime { id: Int @id status: Int }
fn shared(row: Order): Int { return row.status }`},
		source{"origin/store/action.luxo", `api readOrder(row: Order): Int { return shared(row) }
api externalValue(): Int @native`},
		source{"origin/other/action.luxo", `model Shipment @noTime { id: Int @id status: Int }
api shipmentState(row: Shipment): Int { return row.status }`},
	)
	got := Lookup(result, "common", "Order", "status")
	assertSites(t, got, []string{"common.shared:read:2"})
	assertEntries(t, got, "store.readOrder")
	if !got.Incomplete {
		t.Fatal("native code should limit the source-only result")
	}
	if wrong := Lookup(result, "other", "Order", "status"); len(wrong.Sites) != 0 || len(wrong.Entries) != 0 {
		t.Fatalf("wrong declaring module produced usage: %+v", wrong)
	}
}

func TestLookupDoesNotMistakeLocalCallableForMutation(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id status: Int }
fn create(value: Order, status: Int): Int { return status }
api inspect(Order: Order, status: Int): Int { return create(Order, status: status) }`})
	got := Lookup(result, "order", "Order", "status")
	assertSites(t, got, nil)
	assertEntries(t, got)
}

func TestLookupPredicatesAndGenericField(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id status: String ready: Boolean }
type Envelope<T> { status: T }
api stringConditions(prefix: String): Int {
  return Order.where(it.status.startsWith(prefix) && !it.status.endsWith(prefix) || it.status.contains(prefix)).count()
}
api booleanConditions(): Int { return Order.where(ready || !it.ready).count() }
api generic(value: Envelope<Int>): Int { return value.status }
`})
	assertSites(t, Lookup(result, "order", "Order", "status"), []string{"order.stringConditions:filter:4", "order.stringConditions:filter:4", "order.stringConditions:filter:4"})
	assertSites(t, Lookup(result, "order", "Order", "ready"), []string{"order.booleanConditions:filter:6", "order.booleanConditions:filter:6"})
	assertSites(t, Lookup(result, "order", "Envelope", "status"), []string{"order.generic:read:7"})
}

func TestLookupSeparatesArgumentLabelsFromCallerReads(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id count: Int }
model Shipment @noTime { id: Int @id count: Int }
api copy(row: Order): Int { return Order.where(id: row.id).update(count: row.count + 1) }
api mirror(row: Order): Int { return Order.where(count: row.count).count() }
api compare(row: Order, count: Int): Int { return Order.where(it.count == row.count).where(count == count).count() }
api compareOther(row: Shipment): Int { return Order.where(it.count == row.count).count() }
api aggregateOnly(): Int { return Order.count() }
api optional(row: Order?): Int? { return row?.count }
api argumentLabel(row: Order): Order { return Order.create(id: row.id, count: row.count) }
`})
	got := Lookup(result, "order", "Order", "count")
	assertSites(t, got, []string{
		"order.copy:read:3", "order.copy:write:3", "order.mirror:filter:4", "order.mirror:read:4",
		"order.compare:filter:5", "order.compare:read:5", "order.compare:filter:5", "order.compareOther:filter:6",
		"order.optional:read:8", "order.argumentLabel:read:9", "order.argumentLabel:write:9",
	})
	var named []string
	for _, site := range got.Sites {
		if site.Named {
			named = append(named, site.Subject+":"+site.Kind)
		}
	}
	if !slices.Equal(named, []string{"order.copy:write", "order.mirror:filter", "order.argumentLabel:write"}) || got.Incomplete {
		t.Fatalf("unexpected named uses %v or incomplete result %+v", named, got)
	}
}

func TestLookupSeparatesListSizeFromRowField(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id size: Int }
api listSize(rows: [Order]): Int { return rows.size }
api rowSize(row: Order): Int { return row.size }`})
	got := Lookup(result, "order", "Order", "size")
	assertSites(t, got, []string{"order.rowSize:read:3"})
	assertEntries(t, got, "order.rowSize")
	if got.Incomplete {
		t.Fatal("list length and the field of an individual row have distinct receivers")
	}
}

func TestLookupFlagsConflictingMemberTypes(t *testing.T) {
	for _, field := range []string{"String", "[Int]", "Int?"} {
		t.Run(field, func(t *testing.T) {
			model := `model Order @noTime { id: Int @id count: ` + field + ` }
`
			result := analyzeWithDiagnostic(t, model+`api ambiguous(row: Order): Int { return row.count }`, "return expects 'Int', got '"+field+"'")
			got := Lookup(result, "order", "Order", "count")
			assertSites(t, got, nil)
			if !got.Incomplete {
				t.Fatal("inconsistent property and field types should limit coverage")
			}

			valid := analyze(t, source{"origin/order/action.luxo", model + `api readCount(row: Order): ` + field + ` { return row.count }
api total(): Int { return Order.count() }`})
			got = Lookup(valid, "order", "Order", "count")
			assertSites(t, got, []string{"order.readCount:read:2"})
			assertEntries(t, got, "order.readCount")
			if got.Incomplete {
				t.Fatal("a checked count field must remain distinct from the count aggregate")
			}
		})
	}
}

func TestLookupFlagsSameNamedReceiver(t *testing.T) {
	const model = `model Order @noTime { id: Int @id count: Int }
`
	result := analyzeWithDiagnostic(t, model+`api fallback(): Int { return Order.count }`, "count requires an invocation")
	got := Lookup(result, "order", "Order", "count")
	assertSites(t, got, nil)
	if !got.Incomplete {
		t.Fatal("a method missing its call must not produce a complete result")
	}

	const root = "origin/origin"
	files := parseLookupSources(t, source{root + "/order/action.luxo", model + `api shadowed(Order: Order): Int { return Order.count }
api total(): Int { return Order.count() }`})
	valid := semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true, SourceRoot: root})
	if len(valid.Errors) != 0 {
		t.Fatal(valid.Errors)
	}
	if other := Lookup(valid, "origin", "Order", "count"); other.Incomplete || len(other.Sites) != 0 || len(other.Entries) != 0 {
		t.Fatal("source root leaked a field use into the outer module")
	}
	got = Lookup(valid, "order", "Order", "count")
	assertSites(t, got, []string{"order.shadowed:read:2"})
	assertEntries(t, got, "order.shadowed")
	if got.Incomplete {
		t.Fatal("the checked parameter resolves the same-named receiver")
	}
}

func TestLookupSeparatesSameNamedModelAndQueryBuilder(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id count: Int }
model OrderQueryBuilder @noTime { id: Int @id count: Int }
api ambiguous(row: OrderQueryBuilder): Int { return row.count }
api updateOrder(row: Order): Int {
  val query = Order.where(count: row.count)
  return query.updateMany(count: 1)
}
api updateSameNamedModel(row: OrderQueryBuilder): Int {
  row.count += 1
  return OrderQueryBuilder.where(count: row.count).updateMany(count: 1)
}
api countSameNamedModel(): Int { return OrderQueryBuilder.count(where: count > 0) }`})
	builderModel := Lookup(result, "order", "Order", "count")
	assertSites(t, builderModel, []string{"order.updateOrder:filter:5", "order.updateOrder:read:5", "order.updateOrder:write:6"})
	assertEntries(t, builderModel, "order.updateOrder")
	concreteModel := Lookup(result, "order", "OrderQueryBuilder", "count")
	assertSites(t, concreteModel, []string{
		"order.ambiguous:read:3", "order.updateSameNamedModel:read:9", "order.updateSameNamedModel:write:9",
		"order.updateSameNamedModel:filter:10", "order.updateSameNamedModel:read:10", "order.updateSameNamedModel:write:10",
		"order.countSameNamedModel:filter:12",
	})
	assertEntries(t, concreteModel, "order.ambiguous", "order.countSameNamedModel", "order.updateSameNamedModel")
	if builderModel.Incomplete || concreteModel.Incomplete {
		t.Fatal("resolved model and query builder identities should retain coverage")
	}
}

func TestLookupSeparatesInheritedFieldsByRequestedModel(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model Base @noTime { id: Int @id status: Int }
model Order : Base @noTime { total: Int }
model Shipment : Base @noTime { shipping: Int }
api orderStatus(row: Order): Int { return row.status }
api shipmentStatus(row: Shipment): Int { return row.status }
`})
	got := Lookup(result, "order", "Order", "status")
	assertSites(t, got, []string{"order.orderStatus:read:4"})
	assertEntries(t, got, "order.orderStatus")
	assertSites(t, Lookup(result, "order", "Base", "status"), []string{"order.orderStatus:read:4", "order.shipmentStatus:read:5"})
}

func TestLookupOnlyClaimsCheckedCoverage(t *testing.T) {
	for _, result := range []*semantic.Result{nil, {Errors: []semantic.Error{{Message: "invalid input"}}}} {
		if got := Lookup(result, "order", "Order", "status"); !got.Incomplete || len(got.Sites) != 0 {
			t.Fatalf("unchecked source produced %+v", got)
		}
	}
	result := analyze(t, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id status: Int scope open = where(it.status > 0) }
model OrderQueryBuilder @noTime { id: Int @id status: Int }
api saveRow(row: Order): Order { return row.save() }
api updateAlias(): Int { val q = Order.where(id > 0) return q.updateMany(status: 1) }
`})
	got := Lookup(result, "order", "Order", "status")
	assertSites(t, got, []string{"order.updateAlias:write:4"})
	if !got.Incomplete {
		t.Fatal("scopes and instance save should limit field coverage")
	}
	if got := Lookup(result, "order", "OrderQueryBuilder", "status"); len(got.Sites) != 0 || got.Incomplete {
		t.Fatalf("unrelated model usage leaked across a builder tag: %+v", got)
	}
	if got := Lookup(result, "order", "Order", "absent"); len(got.Sites) != 0 || got.Incomplete {
		t.Fatalf("non-field lookup produced %+v", got)
	}
}

func TestLookupOnListenerAndNonFieldArguments(t *testing.T) {
	result := analyze(t, source{"origin/order/action.luxo", `model StateQueryBuilder @noTime { id: Int @id status: Int }
event Changed(id: Int)
on Changed { StateQueryBuilder.where(status > 0).count() }
api changed(): Int { print(42) return StateQueryBuilder.where(true).updateMany(status: 1) }
`})
	got := Lookup(result, "order", "StateQueryBuilder", "status")
	assertSites(t, got, []string{"order.on Changed:filter:3", "order.changed:write:4"})
	assertEntries(t, got, "order.changed")
}

func TestLookupFlagsNonlocalCallsWithoutInventingEntries(t *testing.T) {
	result := analyze(t,
		source{"origin/originator/action.luxo", `model Order @noTime { id: Int @id status: Int }
fn inspect(row: Order): Int { return row.status }`},
		source{"origin/reader/action.luxo", `extend Order { status: Int }
api probe(row: Order): Int { return inspect(row) }`},
	)
	got := Lookup(result, "originator", "Order", "status")
	assertSites(t, got, []string{"originator.inspect:read:2"})
	assertEntries(t, got)
	if !got.Incomplete {
		t.Fatal("nonlocal function resolution should limit the source-only result")
	}
}

func TestDefensiveLookupMetadata(t *testing.T) {
	a := analysis{result: &semantic.Result{}}
	receiver := &ast.Ident{}
	receiver.SetTypeMetadata("UnresolvedQueryBuilder", false, false, true, false)
	if a.queryModel(receiver) != nil {
		t.Fatal("query receiver resolved without a type declaration")
	}
	a.scanPredicate(&callable{}, &ast.LambdaExpr{}, nil)
	if !a.usage.Incomplete {
		t.Fatal("missing checked predicate body should limit coverage")
	}
}

func TestCompareSites(t *testing.T) {
	left := Site{File: "a", Subject: "a.fn", Kind: "read", Position: token.Position{Offset: 7}}
	for _, right := range []Site{
		{File: "b", Subject: "a.fn", Kind: "read", Position: token.Position{Offset: 7}},
		{File: "a", Subject: "b.fn", Kind: "read", Position: token.Position{Offset: 7}},
		{File: "a", Subject: "a.fn", Kind: "read", Position: token.Position{Offset: 7}, Named: true},
	} {
		if compareSites(left, right) >= 0 || compareSites(right, left) <= 0 {
			t.Fatalf("%+v should sort before %+v", left, right)
		}
	}
	if compareSites(left, left) != 0 {
		t.Fatal("identical sites should compare equal")
	}
}

func BenchmarkLookup(b *testing.B) {
	result := analyze(b, source{file: "origin/order/action.luxo", content: modelSource})
	for b.Loop() {
		Lookup(result, "order", "Order", "status")
	}
}

func BenchmarkLookupQueryNamedField(b *testing.B) {
	result := analyze(b, source{"origin/order/action.luxo", `model Order @noTime { id: Int @id count: String }
api readCount(Order: Order): String { return Order.count }
api total(): Int { return Order.count() }`})
	b.ReportAllocs()
	for b.Loop() {
		got := Lookup(result, "order", "Order", "count")
		if got.Incomplete || len(got.Entries) != 1 || got.Entries[0] != "order.readCount" {
			b.Fatal(got)
		}
	}
}

type source struct{ file, content string }

func analyze(t testing.TB, input ...source) *semantic.Result {
	t.Helper()
	result := analyzeSources(t, input...)
	if len(result.Errors) != 0 {
		t.Fatalf("analyze: %v", result.Errors)
	}
	return result
}

func analyzeWithDiagnostic(t testing.TB, content, want string) *semantic.Result {
	t.Helper()
	result := analyzeSources(t, source{"origin/order/action.luxo", content})
	if len(result.Errors) != 1 || result.Errors[0].Pos.Line != 2 || !strings.Contains(result.Errors[0].Message, want) {
		t.Fatalf("expected %q on line 2, got %v", want, result.Errors)
	}
	return result
}

func analyzeSources(t testing.TB, input ...source) *semantic.Result {
	t.Helper()
	return semantic.AnalyzeModules(parseLookupSources(t, input...))
}
func parseLookupSources(t testing.TB, input ...source) []*ast.File {
	t.Helper()
	files := make([]*ast.File, 0, len(input))
	for _, src := range input {
		tokens, lexErrors := lexer.New(src.content, src.file).Tokenize()
		if len(lexErrors) != 0 {
			t.Fatalf("lex %s: %v", src.file, lexErrors)
		}
		file, parseErrors := parser.New(tokens).Parse(src.file)
		if len(parseErrors) != 0 {
			t.Fatalf("parse %s: %v", src.file, parseErrors)
		}
		files = append(files, file)
	}
	return files
}

func assertSites(t *testing.T, result Usage, want []string) {
	t.Helper()
	var got []string
	for _, site := range result.Sites {
		got = append(got, fmt.Sprintf("%s:%s:%d", site.Subject, site.Kind, site.Position.Line))
		if site.File != site.Position.File || !strings.HasPrefix(site.File, "origin/") || site.Position.Col == 0 {
			t.Fatalf("invalid source position: %+v", site)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sites:\n got: %v\nwant: %v", got, want)
	}
}

func assertEntries(t *testing.T, result Usage, want ...string) {
	t.Helper()
	if !slices.Equal(result.Entries, want) {
		t.Fatalf("entries: got %v, want %v", result.Entries, want)
	}
}
