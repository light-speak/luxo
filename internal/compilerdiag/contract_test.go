package compilerdiag

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

const contractShop = "origin/shop/main.luxo"

func TestContractLocatesRealParameter(t *testing.T) {
	old := `fn getLimit(limit: Int): Int { return limit }
api listOrders(prefix: String = "😀", limit: Int = 20): Int { return limit }`
	next := strings.Replace(old, "limit: Int = 20", "limit: Int", 1)
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, map[string]string{contractShop: next}), map[string]string{contractShop: next}, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "api listOrders.limit default")
	if issue.Code != "contract.default_changed" || issue.File != contractShop || issue.Source != "luxo/contract" || issue.Severity != "error" || issue.Fix != nil {
		t.Fatalf("unexpected parameter diagnostic: %+v", issue)
	}
	if issue.Change.Before != "default 20" || issue.Change.After != "required" || issue.Change.Incomplete ||
		!slices.Equal(issue.Change.Affected, []string{"listOrders"}) {
		t.Fatalf("unexpected contract: %+v", issue.Change)
	}
	tokens, _ := lexer.New(next, contractShop).Tokenize()
	for _, tok := range tokens {
		if tok.Val == "limit" && tok.Pos.Line == 2 {
			want := Span(next, tok.Pos, len("limit"))
			if issue.Range != want {
				t.Fatalf("range = %+v, want %+v", issue.Range, want)
			}
			return
		}
	}
	t.Fatal("missing parameter token in fixture")
}

func TestContractRedactsStringDefault(t *testing.T) {
	const old = `api token(value: String = "very-private-old"): String { return value }`
	const next = `api token(value: String = "very-private-new"): String { return value }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, map[string]string{contractShop: next}), map[string]string{contractShop: next}, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "api token.value default")
	encoded, err := json.Marshal(issue)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "very-private-") || issue.Change.Before != "default <redacted>" || issue.Change.After != "default <redacted>" {
		t.Fatalf("string defaults were not redacted: %s", encoded)
	}
}

func TestContractTracksNestedTypesThroughCycles(t *testing.T) {
	const old = `type Leaf { title: String parent: Branch? }
type Branch { leaf: Leaf? }
api updateBranch(value: Branch): Boolean { return true }
api inspectBranch(): Branch { return Branch { leaf: null } }
api unrelated(limit: Int): Int { return limit }`
	next := strings.Replace(old, "title: String", "title: Int", 1)
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, map[string]string{contractShop: next}), map[string]string{contractShop: next}, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "type Leaf.title")
	if issue.Code != "contract.type_changed" || issue.File != contractShop || issue.Change.Incomplete ||
		!slices.Equal(issue.Change.Affected, []string{"inspectBranch", "updateBranch"}) {
		t.Fatalf("incorrect nested type impact: %+v / %+v", issue, issue.Change)
	}
}

func TestRemovedDeclarationsHaveNoInventedLocation(t *testing.T) {
	const old = `type Order { orderID: Int detail: String }
api show(value: Order): Boolean { return true }
api obsolete(limit: Int): Int { return limit }
api keep(limit: Int): Int { return limit }`
	const next = `type Order { orderID: Int }
api show(value: Order): Boolean { return true }
api keep(): Int { return 1 }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, map[string]string{contractShop: next}), map[string]string{contractShop: next}, before)
	if err != nil {
		t.Fatal(err)
	}
	for path, affected := range map[string]string{"api obsolete": "obsolete", "api keep.limit": "keep", "type Order.detail": "show"} {
		issue := contractIssue(t, issues, path)
		if issue.Code != "contract.removed" || issue.File != "" || issue.Range != (Range{}) ||
			!issue.Change.Incomplete || !slices.Equal(issue.Change.Affected, []string{affected}) {
			t.Fatalf("incorrect removal: %+v / %+v", issue, issue.Change)
		}
	}
}

func TestContractRefusesStaleOrMissingSource(t *testing.T) {
	const old = `api listOrders(limit: Int = 20): Int { return limit }`
	const next = `api listOrders(limit: Int): Int { return limit }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	result := contractAnalysis(t, map[string]string{contractShop: next})
	for _, sources := range []map[string]string{nil, {contractShop: strings.Replace(next, "limit:", "other:", 1)}} {
		issues, err := Contract(result, sources, before)
		if err != nil {
			t.Fatal(err)
		}
		issue := contractIssue(t, issues, "api listOrders.limit default")
		if issue.File != "" || issue.Range != (Range{}) || !issue.Change.Incomplete {
			t.Fatalf("accepted incorrect source mapping: %+v / %+v", issue, issue.Change)
		}
	}
}

func TestContractNoWireChanges(t *testing.T) {
	const old = `api compute(value: Int): Int { return value }`
	const next = `api compute(value: Int): Int { return value + 1 }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, map[string]string{contractShop: next}), nil, before)
	if err != nil || len(issues) != 0 {
		t.Fatalf("pure behavior change produced wire issues: %+v, %v", issues, err)
	}
	if issues, err := Contract(nil, nil, nil); err != nil || len(issues) != 0 {
		t.Fatalf("optional baseline produced issues: %+v, %v", issues, err)
	}
}

func contractAnalysis(t testing.TB, sources map[string]string) *semantic.Result {
	t.Helper()
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	slices.Sort(names)
	files := make([]*ast.File, 0, len(names))
	for _, name := range names {
		tokens, lexErrors := lexer.New(sources[name], name).Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		file, parseErrors := parser.New(tokens).Parse(name)
		if len(parseErrors) != 0 {
			t.Fatal(parseErrors)
		}
		files = append(files, file)
	}
	analyzed := semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true})
	if len(analyzed.Errors) != 0 {
		t.Fatal(analyzed.Errors)
	}
	return analyzed
}

func contractBaseline(t testing.TB, sources map[string]string) *lockfile.LockFile {
	t.Helper()
	view, err := semantic.CompilationView(contractAnalysis(t, sources))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	lock := lockfile.New()
	if err := lock.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	return lock
}

func contractIssue(t *testing.T, issues []Issue, path string) Issue {
	t.Helper()
	for _, issue := range issues {
		if issue.Change != nil && issue.Change.Path == path {
			return issue
		}
	}
	t.Fatalf("missing contract path %q in %+v", path, issues)
	return Issue{}
}

func TestContractUsesOriginalDeclarationTokens(t *testing.T) {
	const old = `api compute(value: Int): Int { return value }`
	const next = `api compute(value: Int): Float { return 2.5 }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, map[string]string{contractShop: next}), map[string]string{contractShop: next}, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "api compute return")
	want := Span(next, token.Position{File: contractShop, Line: 1, Col: 5, Offset: 4}, len("compute"))
	if issue.Code != "contract.return_changed" || issue.Range != want {
		t.Fatalf("incorrect API declaration range: %+v, want %+v", issue, want)
	}
}

func TestContractLocatesGenericTemplate(t *testing.T) {
	const old = `type Box<T> { value: T limit: Int = 20 }
api filter(box: Box<String>): Boolean { return true }`
	next := strings.Replace(old, "limit: Int = 20", "limit: Int", 1)
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	result := contractAnalysis(t, sources)
	issues, err := Contract(result, sources, before)
	if err != nil || len(issues) != 1 {
		t.Fatalf("unexpected generic comparison: %+v, %v", issues, err)
	}
	issue := issues[0]
	if issue.Code != "contract.default_changed" || issue.File != contractShop || issue.Change.Incomplete ||
		!slices.Equal(issue.Change.Affected, []string{"filter"}) || result.Files[0].Types[0].Name != "Box" {
		t.Fatalf("generic contract lost its source or mutated the template: %+v / %+v", issue, issue.Change)
	}
}

func TestContractFindsDeclaredStreamForEventChange(t *testing.T) {
	const old = `event Changed(value: Int = 20)
api watch(): Int @deprecated(reason: "use other") @stream(Changed) { true }
api other(): Int { return 1 }`
	next := strings.Replace(old, "value: Int = 20", "value: Int", 1)
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "event Changed.value default")
	if issue.File != contractShop || !issue.Change.Incomplete || !slices.Equal(issue.Change.Affected, []string{"watch"}) {
		t.Fatalf("expected a known stream and unknown baseline subscribers: %+v / %+v", issue, issue.Change)
	}
}

func TestContractRemovedEnumAndIncompleteStructuredLookup(t *testing.T) {
	const old = `enum Status { Ready }
api status(): Status { return Status.Ready }`
	const next = `api status(): String { return "Ready" }`
	before := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: next}
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "enum Status")
	if issue.File != "" || !slices.Equal(issue.Change.Affected, []string{"status"}) {
		t.Fatalf("lost a baseline enum consumer: %+v / %+v", issue, issue.Change)
	}

	unknown := contractSubject{kind: "unknown", name: "Missing", member: "value"}
	if field := contractField(before.Catalog, unknown); field != (wire.Field{}) {
		t.Fatalf("an unsupported declaration kind unexpectedly has a field: %+v", field)
	}
	unnamed := lockfile.BreakingChange{Path: "future format", Before: "old", After: "new"}
	if code := contractCode(unnamed, contractTarget{facet: contractDeclaration}, before.Catalog, before.Catalog); code != "contract.changed" {
		t.Fatalf("unexpected generic code %q", code)
	}
	graph := graphForContract(before.Catalog)
	affected := make(map[string]struct{})
	graph.addImpact(contractSubject{kind: "api", name: "status"}, affected)
	if _, ok := affected["status"]; !ok {
		t.Fatalf("a direct route in an ambiguous target did not retain baseline evidence: %v", affected)
	}
}

func TestContractFindsServiceParamAndEnum(t *testing.T) {
	const old = `enum Status { Ready Pending }
fn signal(value: Int = 20): Int @service {return value}
api status(): Status { return Status.Ready }`
	next := strings.NewReplacer("Ready Pending", "Ready", "value: Int = 20", "value: Int").Replace(old)
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, code, affected string }{
		{"api svc:signal.value default", "contract.default_changed", "svc:signal"},
		{"enum Status", "contract.enum_changed", "status"},
	} {
		issue := contractIssue(t, issues, tc.path)
		if issue.Code != tc.code || issue.File != contractShop || issue.Change.Incomplete || !slices.Equal(issue.Change.Affected, []string{tc.affected}) {
			t.Fatalf("incorrect service or enum issue: %+v / %+v", issue, issue.Change)
		}
	}
}

func TestContractPreservesSealedPathAmbiguity(t *testing.T) {
	const old = `sealed Outcome { Done Pending }
api state(): Outcome { return Outcome.Done() }`
	next := strings.Replace(old, "Done Pending", "Done", 1)
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{contractShop: old})
	result := contractAnalysis(t, sources)
	issues, err := Contract(result, sources, before)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, issue := range issues {
		if issue.Change.Path == "type Outcome.Pending" {
			count++
			if issue.File != "" || !issue.Change.Incomplete || !slices.Equal(issue.Change.Affected, []string{"state"}) {
				t.Fatalf("ambiguous variant path is not a source location: %+v / %+v", issue, issue.Change)
			}
		}
	}
	if count != 2 {
		t.Fatalf("want both variant changes, got %+v", issues)
	}
	for range 15 {
		again, err := Contract(result, sources, before)
		if err != nil {
			t.Fatal(err)
		}
		for index, issue := range again {
			if compareContractIssues(issue, issues[index]) != 0 {
				t.Fatalf("contract issues order changed: %+v / %+v", issues, again)
			}
		}
	}
}

func TestContractServiceMoveAndRequiredParameter(t *testing.T) {
	const oldFile = "origin/orders/main.luxo"
	const old = `api listOrders(): Int { return 1 }`
	const next = `api listOrders(limit: Int): Int { return limit }`
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{oldFile: old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, code string }{
		{"api listOrders", "contract.method_changed"},
		{"api listOrders.limit", "contract.required_added"},
	} {
		issue := contractIssue(t, issues, tc.path)
		if issue.Code != tc.code || issue.File != contractShop || issue.Change.Incomplete ||
			!slices.Equal(issue.Change.Affected, []string{"listOrders"}) {
			t.Fatalf("incorrect move or new required parameter: %+v / %+v", issue, issue.Change)
		}
	}
}

func TestContractDoesNotJoinEdgesFromDifferentVersions(t *testing.T) {
	const old = `type Other { title: String }
type Leaf { title: String }
type Box { value: Other }
api inspect(box: Box): Boolean { return true }`
	const next = `type Other { title: String }
type Leaf { title: Int }
type Box { value: Leaf }
api inspect(box: Other): Boolean { return true }`
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "type Leaf.title")
	if len(issue.Change.Affected) != 0 || !issue.Change.Incomplete {
		t.Fatalf("the combined graph invented a dependency: %+v / %+v", issue, issue.Change)
	}
}

func TestContractRejectsInvalidInputs(t *testing.T) {
	before := lockfile.New()
	tests := []struct {
		name    string
		input   *semantic.Result
		lock    *lockfile.LockFile
		message string
	}{
		{"invalid lock", nil, &lockfile.LockFile{}, "invalid contract baseline"},
		{"missing semantic analysis", nil, before, "requires a semantic result"},
		{"semantic error", &semantic.Result{Errors: []semantic.Error{{Message: "expected error"}}}, before, "requires successful semantic analysis"},
		{"wire error", &semantic.Result{Files: []*ast.File{{Name: contractShop, Enums: []*ast.EnumDecl{{Name: "E"}, {Name: "E"}}}}}, before, "duplicate wire enum"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := Contract(tc.input, nil, tc.lock)
			if err == nil || !strings.Contains(err.Error(), tc.message) || len(issues) != 0 {
				t.Fatalf("unexpected result: %+v / %v", issues, err)
			}
		})
	}
}

func TestContractReportsGeneratedQueryControlsWithoutLocation(t *testing.T) {
	const old = `model Item @noTime @crud {id: Int @id title: String @filterable @sortable}`
	const next = `model Item @noTime @crud {id: Int @id title: String}`
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"api listItems filter title", "api listItems sorters"} {
		issue := contractIssue(t, issues, path)
		if issue.File != "" || issue.Code != "contract.query_changed" || !issue.Change.Incomplete ||
			!slices.Equal(issue.Change.Affected, []string{"listItems"}) {
			t.Fatalf("guessed an inferred query location: %+v / %+v", issue, issue.Change)
		}
	}
}

func TestContractLocatesVisibleModelField(t *testing.T) {
	const old = `model Item @noTime {id: Int @id title: String}
api read(id: Int): Item? { return Item.load(id) }`
	next := strings.Replace(old, "title: String", "title: String @hidden", 1)
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{contractShop: old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "model Item.title")
	if issue.File != contractShop || issue.Code != "contract.field_scope_changed" || issue.Change.Incomplete ||
		!slices.Equal(issue.Change.Affected, []string{"read"}) {
		t.Fatalf("missing old visible dependency: %+v / %+v", issue, issue.Change)
	}
}

func TestContractLocatesMovingObjectAndChangingKind(t *testing.T) {
	const old = `type Payload { value: Int }
api unpack(value: Payload): Int { return 1 }`
	const next = `sealed Payload { Wrapped(value: Int) }
api unpack(value: Payload): Int { return 1 }`
	sources := map[string]string{contractShop: next}
	before := contractBaseline(t, map[string]string{"origin/legacy/main.luxo": old})
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, code string }{
		{"type Payload service", "contract.service_changed"},
		{"type Payload kind", "contract.kind_changed"},
	} {
		issue := contractIssue(t, issues, tc.path)
		if issue.File != contractShop || issue.Code != tc.code || issue.Change.Incomplete ||
			!slices.Equal(issue.Change.Affected, []string{"unpack"}) {
			t.Fatalf("incorrect object diagnostic: %+v / %+v", issue, issue.Change)
		}
	}
}

func TestContractLocatesExtensionAndIgnoresProjectionStubs(t *testing.T) {
	const billing = "origin/billing/items.luxo"
	const old = `extend Item { title: String tag: Tag? @by(id -> itemKey) }
model Tag @noTime { id: Int @id itemKey: Int }`
	next := strings.Replace(old, "tag: Tag?", "tag: [Tag]", 1)
	oldSources := map[string]string{billing: old, contractShop: `model Item @noTime {id: Int @id title: String}
api read(id: Int): Item? { return Item.load(id) }`}
	sources := map[string]string{billing: next, contractShop: oldSources[contractShop]}
	before := contractBaseline(t, oldSources)
	issues, err := Contract(contractAnalysis(t, sources), sources, before)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "model Item.tag")
	if issue.File != billing || issue.Code != "contract.type_changed" || !slices.Contains(issue.Change.Affected, "read") {
		t.Fatalf("extension member was not attributed to the billing declaration: %+v / %+v", issue, issue.Change)
	}
}

func TestContractNameTokenVerifiesPrefixAndOffset(t *testing.T) {
	const source = `api /* location */ resolve(): Int { return 1 }`
	tokens, _ := lexer.New(source, contractShop).Tokenize()
	anchor := contractAnchor{pos: tokens[0].Pos, name: "resolve", prefix: token.Api}
	pos, ok := contractNameToken(anchor, tokens)
	if !ok || !strings.HasPrefix(source[pos.Offset:], "resolve") {
		t.Fatalf("failed to locate the declaration through a comment: %+v", pos)
	}
	anchor.prefix = token.Fn
	if _, ok := contractNameToken(anchor, tokens); ok {
		t.Fatal("accepted different declaration kind in an old snapshot")
	}
	anchor.pos.Offset = len(source) + 1
	if _, ok := contractNameToken(anchor, tokens); ok {
		t.Fatal("accepted an offset outside the snapshot")
	}
}

func TestContractLocatesPrefixedMemberAndRejectsMultipleAnchors(t *testing.T) {
	const source = "...values\nval total"
	tokens, _ := lexer.New(source, contractShop).Tokenize()
	loc := contractLocations{
		anchors: make(map[contractSubject]contractAnchor),
		sources: map[string]string{contractShop: source},
		tokens:  make(map[string][]token.Token),
	}
	method := contractSubject{kind: "api", name: "format"}
	loc.addParams(method, []*ast.ParamDecl{{Pos: tokens[0].Pos, Name: "values", Spread: true}})
	param := method
	param.member = "values"
	file, pos := loc.find(param)
	if file != contractShop || pos != Span(source, tokens[1].Pos, len("values")) {
		t.Fatalf("variadic parameter lost its identifier range: %s %+v", file, pos)
	}

	model := contractSubject{kind: "model", name: "Totals"}
	loc.addField(model, &ast.FieldDecl{Pos: tokens[2].Pos, Name: "total", Computed: &ast.ComputedField{}})
	model.member = "total"
	file, pos = loc.find(model)
	if file != contractShop || pos != Span(source, tokens[3].Pos, len("total")) {
		t.Fatalf("computed field lost its identifier range: %s %+v", file, pos)
	}
	loc.add(model, contractAnchor{pos: tokens[0].Pos, name: "total"})
	if file, _ := loc.find(model); file != "" {
		t.Fatalf("ambiguous member unexpectedly attributed to %s", file)
	}
}
