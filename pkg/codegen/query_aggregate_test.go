package codegen

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

const businessAggregateSource = `
model Entry @noTime {
 id: Int @id
 ledgerRef: String
 amount: Int
}
model Ledger @noTime {
 id: Int @id
 ref: String @unique
 entries: [Entry] @by(ref -> ledgerRef) @hidden
 val balance: Int get @sum(entries.amount)
 val quantity: Int get @count(entries)
}
fn lookup(id: Int): Ledger { return Ledger.find(id) }
fn amount(row: Ledger): Int { return row.balance }
api one(id: Int): Int {
 val row = Ledger.find(id)
 return row.balance + row.balance
}
api many(): [Int] { return Ledger.all().map { it.balance } }
api forwarded(id: Int): Int { val row = lookup(id) return row.balance }
api throughArgument(id: Int): Int { val row = Ledger.find(id) return amount(row) }
api stored(id: Int): String { val row = Ledger.find(id) return row.ref }
api response(id: Int): Ledger { return Ledger.find(id) }
api both(id: Int): Ledger {
 val row = Ledger.find(id)
 if row.balance < 0 { throw error.NotFound }
 return row
}
`

func TestAggregateWrapperReadSources(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
type Pair { original: Ledger current: Ledger }
fn pure(row: Ledger): Pair { return Pair { original: row, current: row } }
fn withRead(row: Ledger): Pair { return Pair { original: row, current: Ledger.find(2) } }
api pureResult(): Pair { return pure(Ledger.find(1)) }
api mixedResult(): Pair { return withRead(Ledger.find(1)) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, fns := inferred.Models(input.Files), collectFunctionDeclarations(input)
	for _, api := range input.Files[0].APIs {
		want := map[string]int{"pureResult": 1, "mixedResult": 2}[api.Name]
		if want == 0 {
			continue
		}
		queries := aggregateSites(nil).analyzeQueries(api.Body, api.ReturnType, models, fns, true)
		if len(queries) != want {
			t.Errorf("%s: planned %d sources for %d reads", api.Name, len(queries), want)
		}
	}
}

func TestAggregateCallerStorage(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
fn keep(target: Ledger): Ledger { return target }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	fns := collectFunctionDeclarations(input)
	call := &ast.CallExpr{Func: &ast.Ident{Name: "keep"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "target"}}}}
	object := newLoadObject(nil)
	a := loadDemandAnalysis{models: models, functions: fns, queries: make(queryDemands),
		scopes: []map[string][]loadOrigin{{"target": {loadObjectOrigin(object)}}}}
	a.markExternal(object, true)
	origins := a.forwardedResults(call, fns["keep"])
	if len(origins) != 2 || origins[0].demand.object != object || !a.external[origins[1].demand.object] {
		t.Fatalf("return lost its caller-owned storage: %+v", origins)
	}
	// A partially typed load can lack an argument while the editor analyzes it.
	empty := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Ledger"}, Field: "load"}}
	body := &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: empty}}}
	queries := queryDemands{empty: {model: "Ledger", client: true}}
	if len(queries.loadProjections(body, models, &ast.TypeRef{Name: "Ledger"})) != 0 {
		t.Fatal("load without an argument should not bind a projection")
	}
}

func TestAggregateOwnedLoaderPaths(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
type Pair { left: Ledger right: Ledger }
api boxed(id: Int): Pair {
  val row = Ledger.load(id) ?: throw error.NotFound
  Entry.deleteMany(where: it.ledgerRef == row.ref)
  return Pair { left: row, right: row }
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	var out strings.Builder
	c := compiler{b: &out, generator: defaultGenerator().withModelReferences(input), models: inferred.Models(input.Files),
		api: input.Files[0].APIs[len(input.Files[0].APIs)-1], functions: collectFunctionDeclarations(input)}
	c.generator.bindingPlan = &bindingSymbolPlan{computed: map[string][]string{
		"Ledger": {"ExtendLedger"}, "Unrelated": {"ExtendUnrelated"}, "NoLoader": nil,
	}}
	c.planAPIQueries()
	c.responseAggregates.bindings = &out
	for expr, items := range c.responseAggregates.returns {
		c.responseAggregates.returns[expr] = append(items, items...)
	}
	c.writeDeferredLoaderOwnership()
	output := out.String()
	if strings.Count(output, "WithDeferredResolution[Ledger]") != 1 || strings.Contains(output, "Unrelated") ||
		strings.Count(output, "selection.IncludesAny(") != 2 || !strings.Contains(output, " || ") {
		t.Fatalf("only two distinct return paths should share the loader guard: %s", output)
	}
}

func TestQueryBusinessAggregateDemand(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator()
	for _, api := range input.Files[0].APIs {
		var out strings.Builder
		g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
		code := out.String()
		switch api.Name {
		case "stored", "response":
			if strings.Contains(code, "resolveLedgerComputedFields") {
				t.Errorf("%s added an early aggregation to a read without business demand: %s", api.Name, code)
			}
		case "forwarded":
			if !strings.Contains(code, `Name: "balance"`) || strings.Contains(code, "resolveLedgerComputedFields") {
				t.Errorf("forwarded result must be prepared by its source: %s", code)
			}
		default:
			want := `Name: "balance"`
			if api.Name == "both" {
				want = `selection.EnsureField(req.Select, "balance")`
			}
			if strings.Count(code, "resolveLedgerComputedFields") != 1 ||
				!strings.Contains(code, want) || strings.Contains(code, `Name: "quantity"`) {
				t.Errorf("%s lost the single required aggregate at the query boundary: %s", api.Name, code)
			}
		}
	}
	var out strings.Builder
	g.compileFunction(&out, functions["lookup"], models, nil, nil, functions, selected, nil, "")
	if !strings.Contains(out.String(), "resolveLedgerComputedFields(ctx, app, []*Ledger{result}, _select)") {
		t.Fatalf("function dropped its caller's aggregate demand: %s", out.String())
	}
}

func TestAggregateResponseReadBindings(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
type Statement { ledger: Ledger }
fn statement(id: Int): Statement { return Statement { ledger: Ledger.find(id) } }
api afterDirect(id: Int): Statement {
 val row = Ledger.find(id)
 val removed = Entry.deleteMany(where: it.ledgerRef == row.ref)
 if removed == 0 { throw error.NotFound }
 return Statement { ledger: row }
}
api afterLoad(id: Int): Statement {
 val row = Ledger.load(id) ?: throw error.NotFound
 val removed = Entry.deleteMany(where: it.ledgerRef == row.ref)
 if removed == 0 { throw error.NotFound }
 return Statement { ledger: row }
}
api afterModelHelper(id: Int): Statement {
 val row = lookup(id)
 val removed = Entry.deleteMany(where: it.ledgerRef == row.ref)
 if removed == 0 { throw error.NotFound }
 return Statement { ledger: row }
}
api afterContainerHelper(id: Int): Statement {
 val result = statement(id)
 val removed = Entry.deleteMany(where: it.ledgerRef == result.ledger.ref)
 if removed == 0 {
   return Statement { ledger: Ledger { id: id, ref: "manual", balance: 1, quantity: 1 } }
 }
 return result
}
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator().withModelReferences(input)
	want := map[string]bool{
		"afterDirect": false, "afterLoad": true, "afterModelHelper": true, "afterContainerHelper": true,
	}
	for _, api := range input.Files[0].APIs {
		wantBinding, ok := want[api.Name]
		if !ok {
			continue
		}
		t.Run(api.Name, func(t *testing.T) {
			c := compiler{generator: g, api: api, models: models, functions: functions, selectionFunctions: selected}
			c.planAPIQueries()
			if c.responseAggregates == nil || c.needsAggregateReadBindings() != wantBinding {
				t.Fatalf("response plan does not match expected read binding: %t", wantBinding)
			}
			var out strings.Builder
			g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
			code := out.String()
			binding := strings.Index(code, "_aggregateRead0 := selection.ReadProjection")
			if (binding >= 0) != wantBinding || binding >= strings.Index(code, "return func(") {
				t.Fatalf("read bindings must precede the request closure when needed: %s", code)
			}
			if strings.Count(code, "resolveLedgerComputedFields(ctx, app,") != 1 {
				t.Fatalf("only the stored response needs refreshing: %s", code)
			}
		})
	}
}

func TestAggregateDeferralBelongsToTheRead(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+"\ntype Summary { target: Ledger }\n")
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	g := defaultGenerator().withModelReferences(input)
	c := &compiler{generator: g, models: inferred.Models(input.Files), clientSelection: "req.Select"}
	plan := aggregatePlanner{generationTypes: c.generationTypes(), root: &ast.TypeRef{Name: "Summary"}}
	handler, helper := &ast.CallExpr{}, &ast.CallExpr{}
	read := &loadDemand{model: "Ledger"}
	read.addClientPath(nil, []string{"target"})
	// The same client path can be used by a response and a business read.
	business := *read
	plan.collectOne(handler, read, true)
	plan.collectOne(helper, &business, false)
	if !c.deferQueryResponseAggregates(handler, read.model, projectionForDemand(read, nil)) {
		t.Fatal("response must refresh its aggregate after a write")
	}
	if c.deferQueryResponseAggregates(helper, business.model, projectionForDemand(&business, nil)) {
		t.Fatal("planning the response also deferred an independent business read")
	}
}

func TestAggregatePlannerRejectsUnprovenPaths(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
type Summary { target: Ledger label: String }
sealed Outcome { Valid(value: Ledger) Skipped }
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	g := defaultGenerator().withModelReferences(input)
	c := &compiler{generator: g, models: inferred.Models(input.Files)}
	plan := aggregatePlanner{generationTypes: c.generationTypes(), root: &ast.TypeRef{Name: "Summary"}}
	g.ids.ModelFields = map[string]map[string]int{"Outcome": {"Valid": 1, "Skipped": 2}, "Outcome.Valid": {"value": 1}}
	if err := g.prepareSealeds(input); err != nil {
		t.Fatal(err)
	}
	paths := &loadClientSelection{paths: []loadClientPath{
		{response: []string{"target"}},
		{response: []string{"missing"}},
		{response: []string{"label"}},
		{response: []string{"target", "id"}},
	}}
	// A partially known path cannot defer all of the original query's fields.
	partial := &loadDemand{client: true, model: "Ledger", clientSelection: paths}
	plan.collect(queryDemands{
		&ast.CallExpr{}: partial,
		&ast.CallExpr{}: {client: true, model: "Ledger"},
		&ast.CallExpr{}: {client: true, model: "Entry"},
		&ast.Ident{}:    {client: true, model: "Summary"},
		&ast.CallExpr{Func: &ast.Ident{Name: "external"}}: {client: true, model: "Summary"},
		&ast.Ident{Name: "local"}:                         {model: "Ledger"},
	}, true)
	if partial.responseOnly || len(plan.paths) != 1 || plan.paths[0].fields[0].accessor != ".Target" {
		t.Fatalf("invalid or unknown projection was treated as complete: %+v", plan.paths)
	}
	if !plan.add([]string{"target"}, "Ledger") || len(plan.paths) != 1 {
		t.Fatal("two branches returning the same field should share one resolver")
	}
	if plan.aggregateResponseFields(nil, []string{"label"}) != nil {
		t.Fatal("incomplete root produced an accessor")
	}
	for _, path := range [][]string{nil, {"Unknown", "value"}, {"Valid", "unknown"}} {
		if plan.aggregateResponseFields(&ast.TypeRef{Name: "Outcome"}, path) != nil {
			t.Fatalf("accepted invalid variant path %v", path)
		}
	}
	c.clientSelection = "req.Select"
	c.responseAggregates = &aggregateResponsePlan{}
	for _, model := range []string{"Ledger", "Summary"} {
		call := &ast.CallExpr{Func: &ast.Ident{Name: "native"}}
		demand := &loadDemand{model: model, client: true, clientSelection: paths}
		projection := projectionForDemand(demand, nil)
		if c.readSelection(call, demand, projection) != projectionSelection(projection, "req.Select") {
			t.Fatalf("unverified path for %s should keep the full selection", model)
		}
	}
}

func TestAggregatePlanStoresPrivateJoinKeys(t *testing.T) {
	input := analyzePermissionFixture(t, strings.Replace(businessAggregateSource, "ref: String @unique", "ref: String @unique @hidden", 1))
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	c := &compiler{generator: defaultGenerator().withModelReferences(input), models: inferred.Models(input.Files)}
	var out strings.Builder
	c.writeAggregateReadPlan(&out, "Ledger", nil)
	stored, _, _ := strings.Cut(out.String(), "Keys:")
	if strings.Count(stored, `Name:"ref"`) != 1 {
		t.Fatalf("full read needs the private dependency key exactly once: %s", out.String())
	}
}

func TestAggregateLoaderBatches(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	g := defaultGenerator()
	g.modelDeclarations = inferred.Models(input.Files)
	for width := 0; width <= 2; width++ {
		var out strings.Builder
		if width == 0 {
			g.generateExtendByPKBatchFunc(&out, "Ledger", false)
		} else {
			g.generateFKLoadBatchFunc(&out, loadCallInfo{
				modelName: "Ledger", argNames: []string{"ref", "id"}[:width], argTypes: []string{"string", "int64"}[:width],
			}, false)
		}
		code := out.String()
		const call = "resolveLedgerComputedFields(ctx, app, rows, selected)"
		if strings.Count(code, call) != 1 || strings.Index(code, call) > strings.Index(code, "for _, row := range rows") {
			t.Errorf("loader width %d did not resolve aggregates once per batch: %s", width, code)
		}
	}
}

func TestQueryAggregateWriteback(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	body, read := &ast.Block{}, &ast.CallExpr{}
	source := &loadDemand{model: "Ledger", paths: [][]string{nil, {"balance"}, {"balance"}, {"ref"}, {"missing"}}}
	queries := queryDemands{read: {model: "Ledger"}}
	w := &loadWritebacks{bodies: map[*ast.Block]queryDemands{body: {read: source}}}
	w.merge(body, queries, models)
	if paths := queries[read].paths; len(paths) != 1 || paths[0][0] != "balance" {
		t.Fatalf("static writeback lost or widened an aggregate selection: %v", paths)
	}
}

func TestAggregateProjectionThroughLoadedFunction(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
fn loadByID(id: Int): Ledger { Ledger.load(id) ?: throw error.NotFound }
api apiLoad(id: Int): Ledger { return loadByID(id) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator()
	var out strings.Builder
	g.compileFunction(&out, functions["loadByID"], models, nil, nil, functions, selected, nil, "")
	if !strings.Contains(out.String(), "app.loaders.ExtendLedger.Load(ctx, id, _select)") {
		t.Fatal("caller fields must reach a load batch without loading unrequested aggregates", out.String())
	}
}

func TestAggregateReuseNeedsAnUnchangedQuery(t *testing.T) {
	query := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Ledger"}, Field: "find"}}
	row := &ast.ValStmt{Name: "row", Value: query}
	out := &ast.ReturnStmt{Value: &ast.Ident{Name: "row"}}
	for _, sample := range []struct {
		name  string
		stmts []ast.Stmt
		want  *ast.CallExpr
	}{
		{"immutable", []ast.Stmt{row, out}, query},
		{"implicit result", []ast.Stmt{row, &ast.ExprStmt{Expr: out.Value}}, query},
		{"different result", []ast.Stmt{row, &ast.ExprStmt{Expr: &ast.Ident{Name: "row"}}}, nil},
		{"empty", nil, nil},
		{"pure neighbor", []ast.Stmt{row, &ast.ValStmt{Name: "n", Value: &ast.Literal{Value: "1"}}, out}, query},
		{"return outside block", []ast.Stmt{row}, nil},
		{"branch assignment", []ast.Stmt{row, &ast.IfStmt{Condition: &ast.Ident{Name: "flag"}, Then: &ast.Block{Stmts: []ast.Stmt{&ast.AssignStmt{}}}}, out}, nil},
		{"outer parameter", []ast.Stmt{out}, nil},
		{"intervening call", []ast.Stmt{row, &ast.ExprStmt{Expr: query}, out}, nil},
		{"replaced binding", []ast.Stmt{row, &ast.ValStmt{Name: "other", Value: query}, out}, nil},
	} {
		if got := unchangedRead(&ast.Block{Stmts: sample.stmts}, out); got != sample.want {
			t.Fatalf("%s: wrong SQL read identity: %v", sample.name, got)
		}
	}
	if unchangedRead(nil, &ast.ReturnStmt{Value: &ast.ObjectExpr{}}) != nil {
		t.Fatal("constructed object cannot use a query result")
	}
	c := &compiler{models: map[string]*ast.ModelDecl{"Ledger": {Name: "Ledger", Fields: []*ast.FieldDecl{{Type: &ast.TypeRef{Name: "Ledger"}}}}}}
	if !c.returnsSelectedRead(&ast.FnDecl{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: query}}}}, "Ledger") ||
		!c.returnsSelectedRead(&ast.FnDecl{Body: &ast.Block{Stmts: []ast.Stmt{row, out}}}, "Ledger") ||
		c.returnsSelectedRead(&ast.FnDecl{Body: &ast.Block{Stmts: []ast.Stmt{out}}}, "Ledger") {
		t.Fatal("only a known unmodified query can forward a fresh response")
	}
	self := &ast.CallExpr{Func: &ast.Ident{Name: "loop"}}
	c.functions = map[string]*ast.FnDecl{"loop": {Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: self}}}}}
	c.selectionFunctions = map[string]bool{"loop": true}
	if c.returnsSelectedRead(c.functions["loop"], "Ledger") ||
		c.returnsSelectedRead(nil, "Ledger") ||
		c.returnsSelectedRead(&ast.FnDecl{Body: &ast.Block{Stmts: []ast.Stmt{row}}}, "Ledger") {
		t.Fatal("recursion and unresolved function bodies cannot prove freshness")
	}
}

func TestAggregateKeepsStoredRelationsAndValueRepresentation(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	var buf strings.Builder
	c := &compiler{b: &buf, models: inferred.Models(input.Files)}
	aggregate, relations := c.queryHydration(&ast.CallExpr{}, "Ledger", loadProjection{columns: [][]string{{"balance"}, {"entries", "id"}}})
	if !aggregate || !relations {
		t.Fatal("aggregate and related values must be prepared together")
	}
	c.writeReturnByType("row", valType{name: "Ledger", isModel: true, isValue: true})
	if !strings.Contains(buf.String(), "[]*Ledger{&row}") {
		t.Fatal(buf.String())
	}
}

func TestAggregateFreshnessAcrossFunctionCalls(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
fn forward(id: Int): Ledger { return lookup(id) }
fn localRow(id: Int): Ledger { val row = Ledger.find(id) return row }
fn localBatch(id: Int): Ledger { val row = Ledger.load(id) ?: throw error.NotFound
 row }
fn refresh(id: Int): Ledger {
 val row = Ledger.find(id)
 val other = Ledger.find(id)
 return row
}
fn fallback(id: Int): Ledger {
 if id == 0 { return Ledger.find(1) }
 return Ledger.find(id)
}
api queryEarly(id: Int): Ledger {
 val row = Ledger.find(id)
 if row.balance == 7 { return row }
 return row
}
api queryForward(id: Int): Ledger { return forward(id) }
api queryRow(id: Int): Ledger { return localRow(id) }
api queryBatch(id: Int): Ledger { return localBatch(id) }
api queryRefresh(id: Int): Ledger { return refresh(id) }
api queryFallback(id: Int): Ledger { return fallback(id) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	selected := collectSelectionAwareFunctions(functions, models)
	g := defaultGenerator()
	for _, api := range input.Files[0].APIs {
		if !strings.HasPrefix(api.Name, "query") {
			continue
		}
		var out strings.Builder
		g.compileAPIBody(&out, api, models, nil, nil, functions, selected)
		want := api.Name == "queryRefresh" || api.Name == "queryFallback"
		if got := strings.Contains(out.String(), "resolveLedgerComputed("); got != want {
			t.Errorf("%s: response query %v, want %v", api.Name, got, want)
		}
	}
}

func TestBehaviorAggregateSnapshotPaths(t *testing.T) {
	input := analyzePermissionFixture(t, behaviorAggregateSnapshotSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	cases := map[string][]string{
		"literalSnapshot":         {""},
		"implicitSnapshot":        {""},
		"incompleteLiteral":       nil,
		"incompleteBranch":        nil,
		"nonaggregateSnapshot":    nil,
		"snapshotAliasAfterGuard": {""},
		"snapshotAliasAfterWrite": nil,
		"orderedSnapshots":        {"left", "note.*", "right"},
		"nestedSnapshots":         {"items.left"},
		"mixedSnapshots":          {"right.*"},
		"snapshotOrEmpty":         {""},
		"snapshotOrCall":          nil,
		"nullSnapshot":            {"*"},
		"emptySnapshots":          {"items.*"},
		"opaqueSnapshot":          nil,
		"thrownSnapshot":          nil,
	}
	for _, api := range input.Files[0].APIs {
		want, ok := cases[api.Name]
		if !ok {
			continue
		}
		t.Run(api.Name, func(t *testing.T) {
			if got := AggregateSnapshotPaths(api.Body, models); !slices.Equal(got, want) {
				t.Fatalf("snapshot paths = %q, want %q", got, want)
			}
		})
		delete(cases, api.Name)
	}
	if len(cases) != 0 {
		t.Fatalf("missing snapshot test declarations: %v", cases)
	}
}

func TestBehaviorAggregateSnapshotsFollowHandlerReturns(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
api snapshotAfterCallback(): Ledger {
  val ignored = [1].map { return it + 1 }
  return Ledger { id: 99, ref: "root", balance: 42, quantity: 1 }
}
api snapshotWithBranch(early: Boolean): Ledger {
  if early { return Ledger { id: 99, ref: "branch", balance: 42 } }
  Ledger { id: 99, ref: "root", balance: 42, quantity: 1 }
}
api snapshotWithLoop(): Ledger {
  for value in [1] { if value > 0 { return Ledger { id: 99, ref: "loop", balance: 42 } } }
  return Ledger { id: 99, ref: "root", balance: 42, quantity: 1 }
}
api snapshotWithAwait(early: Boolean): Ledger {
  await { if early { return Ledger { id: 99, ref: "await", balance: 42 } } }
  return Ledger { id: 99, ref: "root", balance: 42, quantity: 1 }
}
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	generator := defaultGenerator()
	for _, api := range input.Files[0].APIs {
		if !strings.HasPrefix(api.Name, "snapshot") {
			continue
		}
		t.Run(api.Name, func(t *testing.T) {
			var out strings.Builder
			generator.compileAPIBody(&out, api, models, nil, nil, nil, nil)
			wantsSnapshot := api.Name == "snapshotAfterCallback"
			if refreshes := strings.Contains(out.String(), "resolveLedgerComputed("); refreshes == wantsSnapshot {
				t.Errorf("generated handler runs aggregate refresh = %t, want %t:\n%s", refreshes, !wantsSnapshot, out.String())
			}
			var want []string
			if wantsSnapshot {
				want = []string{""}
			}
			if got := AggregateSnapshotPaths(api.Body, models); !slices.Equal(got, want) {
				t.Errorf("snapshot paths = %q, want %q", got, want)
			}
		})
	}
}

func TestBehaviorAggregateSnapshotsFollowValueLoopReturns(t *testing.T) {
	input := analyzePermissionFixture(t, businessAggregateSource+`
api snapshotLocalValueLoop(early: Boolean): [Ledger] {
  val ignored = for value in [1] {
    if early { return [Ledger { id: value, ref: "local", balance: 42 }] }
    Ledger { id: value, ref: "local", balance: 42, quantity: 1 }
  }
  return [Ledger { id: 99, ref: "root", balance: 42, quantity: 1 }]
}
api snapshotOutwardValueLoop(early: Boolean): [Ledger] {
  val ignored = for value in [1] {
    await {
      if early { return [Ledger { id: value, ref: "outward", balance: 42 }] }
    }
    Ledger { id: value, ref: "local", balance: 42, quantity: 1 }
  }
  return [Ledger { id: 99, ref: "root", balance: 42, quantity: 1 }]
}
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	generator := defaultGenerator()
	for _, api := range input.Files[0].APIs {
		if !strings.HasSuffix(api.Name, "ValueLoop") {
			continue
		}
		t.Run(api.Name, func(t *testing.T) {
			var out strings.Builder
			generator.compileAPIBody(&out, api, models, nil, nil, nil, nil)
			local := api.Name == "snapshotLocalValueLoop"
			if closure := strings.Contains(out.String(), "ignored := func() []*Ledger {"); closure != local {
				t.Errorf("generated loop uses a local value closure = %t, want %t:\n%s", closure, local, out.String())
			}
			if refresh := strings.Contains(out.String(), "resolveLedgerComputed("); refresh == local {
				t.Errorf("generated handler refreshes the response aggregates = %t, want %t:\n%s", refresh, !local, out.String())
			}
			var want []string
			if local {
				want = []string{""}
			}
			if got := AggregateSnapshotPaths(api.Body, models); !slices.Equal(got, want) {
				t.Errorf("snapshot paths = %q, want %q", got, want)
			}
		})
	}
}

func TestBehaviorAggregateSnapshotPartialInputs(t *testing.T) {
	input := analyzePermissionFixture(t, behaviorAggregateSnapshotSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := inferred.Models(input.Files)
	if got := AggregateSnapshotPaths(&ast.Block{}, models); len(got) != 0 {
		t.Fatalf("empty body yielded snapshot paths: %q", got)
	}
	if got := countStatementReturns(nil); got != 0 {
		t.Fatalf("missing body yielded %d statement returns, want 0", got)
	}

	ledger := &ast.ObjectExpr{TypeName: "Ledger", Fields: []*ast.NamedArg{
		{Name: "balance", Value: &ast.Literal{Kind: token.Int, Value: "42"}},
		{Name: "quantity", Value: &ast.Literal{Kind: token.Int, Value: "1"}},
	}}
	for _, tc := range []struct {
		name, path string
		value      ast.Expr
	}{
		{"unresolved type", "", &ast.ObjectExpr{TypeName: "Unknown"}},
		{"nonaggregate model", "", &ast.ObjectExpr{TypeName: "Entry"}},
		{"relation inside a model", "entries", ledger},
		{"missing wrapper field", "left", &ast.ObjectExpr{TypeName: "SnapshotBox"}},
		{"ordinary scalar", "", &ast.Literal{Kind: token.Int, Value: "42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if hasAggregateSnapshotAt(tc.value, tc.path, models) {
				t.Fatal("partial input was taken as proof of an aggregate snapshot")
			}
		})
	}
}
