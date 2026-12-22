package codegen

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
)

func generatedRPCSignature(t *testing.T, module, name, source string, ids StableIDs) string {
	t.Helper()
	input := semantic.AnalyzeModules([]*ast.File{parseStreamEnumSource(t, "origin/"+module+"/main.luxo", source)})
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	g := mustNewGenerator(t, GeneratorConfig{IDs: completeFixtureAPIIDs(input, ids)})
	generated := string(g.generateSchemaFile(input, "generated", collectEnums(input)))
	_, tail, found := strings.Cut(generated, "Name: "+strconv.Quote(name)+", Module:")
	tail, _, _ = strings.Cut(tail, "}); err != nil")
	_, line, ok := strings.Cut(tail, "RPCSignature: ")
	lit, _, _ := strings.Cut(line, ",\n")
	sig, err := strconv.Unquote(lit)
	if !found || !ok || err != nil || len(sig) != 32 {
		t.Fatalf("missing compiler RPC signature for %s: %q", name, tail)
	}
	if lit != strconv.QuoteToASCII(sig) {
		t.Fatalf("signature introduced binary text in a generated Go file: %s", lit)
	}
	return sig
}

func TestGeneratedRPCSignaturesBindMethodAndReachableTypes(t *testing.T) {
	ids := StableIDs{
		APIs:        map[string]int{"check": 7},
		APIParams:   map[string]map[string]int{"check": {"box": 2, "lag": 3}},
		ModelFields: map[string]map[string]int{"Box": {"code": 2, "next": 5, "level": 9}, "Level": {"Low": 1}, "Level.Low": {"value": 1}},
	}
	src := `enum Phase { OPEN DONE }
sealed Level { Low(value: Int = 7) }
type Box { code: Phase = Phase.OPEN next: Box? level: Level }
api check(box: Box, lag: Duration = 1m): Int { return 1 }`
	base := generatedRPCSignature(t, "shop", "check", src, ids)
	for _, tt := range []struct {
		part, replacement string
		same              bool
	}{
		{"1m", "60s", true}, {"return 1", "return 2", true}, {"OPEN DONE", "DONE OPEN", true},
		{"next: Box? level: Level", "level: Level next: Box?", true}, {"api check", "type Unused { name: String }\napi check", true},
		{"1m", "2m", false}, {"Phase.OPEN", "Phase.DONE", false}, {"DONE", "DONE CLOSED", false},
		{"Int = 7", "Int = 0", false}, {"next: Box?", "next: [Box]?", false}, {"Phase = Phase.OPEN", "Phase", false},
	} {
		got := generatedRPCSignature(t, "shop", "check", strings.Replace(src, tt.part, tt.replacement, 1), ids)
		if (got == base) != tt.same {
			t.Errorf("unexpected signature equality for %q -> %q", tt.part, tt.replacement)
		}
	}
	if base == generatedRPCSignature(t, "tax", "check", src, ids) {
		t.Error("module move ignored")
	}
	for _, change := range []func(StableIDs){
		func(x StableIDs) { x.APIs["check"]++ }, func(x StableIDs) { x.APIParams["check"]["box"] = 6 },
		func(x StableIDs) { x.ModelFields["Box"]["code"]++ }, func(x StableIDs) { x.ModelFields["Level"]["Low"]++ },
		func(x StableIDs) { x.ModelFields["Level.Low"]["value"]++ },
	} {
		changed := cloneStableIDs(ids)
		change(changed)
		if base == generatedRPCSignature(t, "shop", "check", src, changed) {
			t.Error("wire identifier ignored")
		}
	}
}

func TestGeneratedRPCSignatureDetectsBranchCollision(t *testing.T) {
	call := func(name string) string {
		return generatedRPCSignature(t, "shop", "svc:"+name, "fn "+name+"(value: Int): Int @service { return value }", StableIDs{APIs: map[string]int{"svc:" + name: 2}})
	}
	if call("previewPrice") == call("previewTax") {
		t.Fatal("same wire ID hid a method change")
	}
}

func TestRPCContractStreamRouting(t *testing.T) {
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"updates": 1}}})
	method := schemaAPIInfo{name: "updates", moduleName: "shop", stream: true}
	var shape rpcShape
	events := shape.signature(g, method, nil)
	method.directives = []*ast.Directive{{Name: "native"}}
	if events == shape.signature(g, method, nil) {
		t.Fatal("event bus and forwarded streams have different routing contracts")
	}
	method.stream = false
	native := shape.signature(g, method, nil)
	method.directives = nil
	if native != shape.signature(g, method, nil) {
		t.Fatal("a unary implementation change does not change its wire contract")
	}
}

func TestRPCContractQueryCapabilities(t *testing.T) {
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"find": 1}}})
	query := &schema.QueryCapabilities{
		Filters: []schema.QueryFilter{{Field: "rating", Type: "Int", Operators: []string{"gt", "eq"}}, {Field: "city", Type: "String", Operators: []string{"eq"}}},
		Sorters: []string{"rating", "city"},
	}
	method := schemaAPIInfo{name: "find", query: query, paginated: true, defaultPageSize: 20}
	var shape rpcShape
	base := shape.signature(g, method, nil)
	query.Filters[0], query.Filters[1] = query.Filters[1], query.Filters[0]
	query.Filters[1].Operators = []string{"eq", "gt"}
	query.Sorters = []string{"city", "rating"}
	if shape.signature(g, method, nil) != base {
		t.Fatal("control declaration order changed the contract")
	}
	query.Filters[1].Operators = []string{"eq"}
	if shape.signature(g, method, nil) == base {
		t.Fatal("removed filter operator was ignored")
	}
}

func TestRPCContractNestedEventTypes(t *testing.T) {
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"events": 1}}})
	enum := &ast.EnumDecl{Name: "Phase", Values: []string{"OPEN", "DONE"}}
	g.events = &EventContext{Enums: map[string]*ast.EnumDecl{enum.Name: enum}}
	method := schemaAPIInfo{name: "events", returnType: &ast.TypeRef{
		Name: "Channel", TypeArgs: []*ast.TypeRef{{Tuple: []*ast.TypeRef{{Name: "Int"}, {Name: "Phase"}}}},
	}}
	var shape rpcShape
	signature := func() string {
		return shape.signature(g, method, g.rpcTypes(&semantic.Result{}, nil, nil))
	}
	base := signature()
	enum.Values = append(enum.Values, "CANCELLED")
	if signature() == base {
		t.Fatal("nested event declaration change was ignored")
	}
}

func TestRPCContractRejectsUnsupportedDefault(t *testing.T) {
	var shape rpcShape
	defer func() {
		failure, ok := recover().(*InternalCompilerError)
		if !ok || !strings.Contains(failure.Detail, "cannot encode RPC default") {
			t.Fatalf("invalid RPC default must stop generation, got %v", failure)
		}
	}()
	shape.defaultValue(&ast.TypeRef{Name: "Int"}, &ast.CallExpr{})
}
