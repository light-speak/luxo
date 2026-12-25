package compilerdiag

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lockfile"
)

func TestFieldContextWithoutBaseline(t *testing.T) {
	const source = `model Order @noTime { id: Int @id status: String }
type PublicOrder { order: Order }
api order(id: Int): Order? { return Order.load(id) }
api check(value: PublicOrder): Boolean { return true }
api unrelated(): Int { return 1 }`
	sources := map[string]string{contractShop: source}
	result := contractAnalysis(t, sources)
	for _, tc := range []struct {
		module, owner, field string
		affected             []string
	}{
		{"shop", "Order", "status", []string{"check", "order"}},
		{"shop", "PublicOrder", "order", []string{"check"}},
		{"shop", "order", "id", []string{"order"}},
		{"", "Order", "status", []string{"check", "order"}},
	} {
		got, err := FieldContext(result, sources, nil, tc.module, tc.owner, tc.field)
		if err != nil || !got.Found || got.BaselineFound || got.Incomplete || len(got.Changes) != 0 || !slices.Equal(got.Affected, tc.affected) {
			t.Fatalf("%+v: unexpected current relationships %+v / %v", tc, got, err)
		}
	}
}

func TestFieldContextSeparatesCurrentVisibilityAndHistory(t *testing.T) {
	const old = `model Order @noTime { id: Int @id status: String note: String }
api read(id: Int): Order? { return Order.load(id) }`
	const next = `model Order @noTime { id: Int @id status: String @hidden }
api read(id: Int): Order? { return Order.load(id) }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	result := contractAnalysis(t, sources)
	for _, tc := range []struct {
		field, code string
		found       bool
	}{
		{"status", "contract.field_scope_changed", true},
		{"note", "contract.removed", false},
	} {
		got, err := FieldContext(result, sources, before, "shop", "Order", tc.field)
		if err != nil || got.Found != tc.found || !got.BaselineFound || len(got.Affected) != 0 || len(got.Changes) != 1 {
			t.Fatalf("%+v: unexpected context %+v / %v", tc, got, err)
		}
		change := got.Changes[0]
		if change.Code != tc.code || !slices.Equal(change.Change.Affected, []string{"read"}) ||
			(!tc.found && (change.File != "" || !change.Change.Incomplete)) {
			t.Fatalf("history lost its proven baseline impact: %+v / %+v", change, change.Change)
		}
	}
}

func TestFieldContextFindsOnlyExactOwnerParameter(t *testing.T) {
	const old = `api listOrders(limit: Int = 20): Int { return limit }
api listInvoices(limit: Int = 5): Int { return limit }
type Options { limit: Int = 10 }`
	next := strings.NewReplacer("limit: Int = 20", "limit: Int", "limit: Int = 5", "limit: Int", "limit: Int = 10", "limit: Int").Replace(old)
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	result := contractAnalysis(t, sources)
	got, err := FieldContext(result, sources, before, "shop", "listOrders", "limit")
	if err != nil || !got.Found || !got.BaselineFound || len(got.Changes) != 1 || !slices.Equal(got.Affected, []string{"listOrders"}) {
		t.Fatalf("same spelling matched the wrong field: %+v / %v", got, err)
	}
	if got.Changes[0].Change.Path != "api listOrders.limit default" {
		t.Fatalf("wrong issue: %+v", got.Changes[0])
	}
	if absent, err := FieldContext(result, sources, before, "billing", "listOrders", "limit"); err != nil || absent.Found || absent.BaselineFound || len(absent.Changes) != 0 {
		t.Fatalf("field matched the wrong module: %+v / %v", absent, err)
	}
}

func TestFieldContextKeepsCurrentReachabilityAfterRemovingOldAPI(t *testing.T) {
	const old = `type Leaf { title: String }
type Wrapper { value: Leaf? }
api legacy(value: Wrapper): Int { return 1 }
api keep(value: Leaf): Int { return 1 }`
	const next = `type Leaf { title: Int }
type Wrapper { value: Leaf? }
api keep(value: Leaf): Int { return 1 }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	got, err := FieldContext(contractAnalysis(t, sources), sources, before, "", "Leaf", "title")
	if err != nil || !slices.Equal(got.Affected, []string{"keep"}) || len(got.Changes) != 1 ||
		!slices.Equal(got.Changes[0].Change.Affected, []string{"keep", "legacy"}) {
		t.Fatalf("current impact includes a removed API: %+v / %v", got, err)
	}
}

func TestFieldContextGenericTemplateUsesConcreteOwners(t *testing.T) {
	const old = `type Box<T> { item: T limit: Int = 20 }
api checkInt(value: Box<Int>): Boolean { return true }`
	const next = `type Box<T> { item: T limit: Int }
api checkInt(value: Box<Int>): Boolean { return true }
api checkString(value: Box<String>): Boolean { return true }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	got, err := FieldContext(contractAnalysis(t, sources), sources, before, "shop", "Box", "limit")
	if err != nil || !got.Found || !got.BaselineFound || !got.Incomplete ||
		!slices.Equal(got.Affected, []string{"checkInt", "checkString"}) || len(got.Changes) != 1 {
		t.Fatalf("incorrect generic template relationship: %+v / %v", got, err)
	}
	if !strings.HasSuffix(got.Changes[0].Change.Path, ".limit default") || !slices.Equal(got.Changes[0].Change.Affected, []string{"checkInt"}) {
		t.Fatalf("new instantiation was attributed to the historical breaking change: %+v", got.Changes[0].Change)
	}
}

func TestFieldContextCannotGuessRetiredGenericOwners(t *testing.T) {
	const old = `type Box<T> { value: T limit: Int = 20 }
api check(value: Box<Int>): Boolean { return true }`
	const next = `type Box<T> { value: T limit: Int = 20 }
api check(): Boolean { return true }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	got, err := FieldContext(contractAnalysis(t, sources), sources, before, "", "Box", "limit")
	if err != nil || got.Found || got.BaselineFound || !got.Incomplete || len(got.Changes) != 0 {
		t.Fatalf("an unused generic template cannot identify a retired instance: %+v / %v", got, err)
	}
}

func TestFieldContextDoesNotInventSealedVariantHistory(t *testing.T) {
	const old = `sealed Outcome { Done Pending }
api state(): Outcome { return Outcome.Done() }`
	next := strings.Replace(old, "Done Pending", "Done", 1)
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	got, err := FieldContext(contractAnalysis(t, sources), sources, before, "shop", "Outcome", "Pending")
	if err != nil || got.Found || !got.BaselineFound || len(got.Changes) != 0 || !got.Incomplete {
		t.Fatalf("ambiguous lock path claimed as a field change: %+v / %v", got, err)
	}
}

func TestFieldContextWithUnchangedBaseline(t *testing.T) {
	const source = `api inspect(value: Int): Int { return value }`
	sources := map[string]string{contractShop: source}
	baseline := contractBaseline(t, sources)
	got, err := FieldContext(contractAnalysis(t, sources), sources, baseline, "", "inspect", "value")
	if err != nil || !got.Found || !got.BaselineFound || len(got.Changes) != 0 {
		t.Fatalf("an unchanged protected field should have no changes: %+v / %v", got, err)
	}
	if _, err := FieldContext(nil, nil, baseline, "", "inspect", "value"); err == nil {
		t.Fatal("field context requires successful semantic analysis")
	}
}

func TestFieldContextDisambiguatesOwners(t *testing.T) {
	const remote = "origin/remote/api.luxo"
	const definition = `type Candidate { value: Int }`
	const method = `api Candidate(value: Int): Int { return value }`
	sources := map[string]string{contractShop: definition, remote: method}
	result := contractAnalysis(t, sources)
	got, err := FieldContext(result, sources, nil, "remote", "Candidate", "value")
	if err != nil || !got.Found || !slices.Equal(got.Affected, []string{"Candidate"}) {
		t.Fatalf("explicit module should select the method: %+v / %v", got, err)
	}
	if _, err := FieldContext(result, sources, nil, "", "Candidate", "value"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("unqualified fields require an unambiguous owner, got %v", err)
	}
	baseline := lockfile.New()
	if err := baseline.Update(wire.Catalog{
		Models: map[string]*wire.Object{},
		Types: map[string]*wire.Object{
			"Candidate": {Service: "shop", Fields: map[string]wire.Field{"value": {Type: "Int"}}},
		},
		APIs: map[string]*wire.Method{
			"Candidate": {Service: "remote", Access: "public", Mode: "unary", Result: "Int", Params: map[string]wire.Field{"value": {Type: "Int"}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sources = map[string]string{contractShop: definition}
	if _, err := FieldContext(contractAnalysis(t, sources), sources, baseline, "", "Candidate", "value"); err == nil ||
		!strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("baseline owner collision yielded an uncertain history: %v", err)
	}
}
func TestFieldContextReportsGeneratedParameterShape(t *testing.T) {
	src := map[string]string{contractShop: `model Order @noTime @crud(only: [get]) {id: Int @id @auto status: Int}`}
	result := contractAnalysis(t, src)
	shape, err := FieldContext(result, src, nil, "", "getOrder", "id")
	if err != nil || shape.Service != "shop" || shape.Type != "Int" || shape.HasDefault {
		t.Fatal(shape, err)
	}
	status, err := FieldContext(result, src, nil, "", "Order", "status")
	if err != nil || status.Service != "shop" || status.Type != "Int" {
		t.Fatal(status, err)
	}
}
