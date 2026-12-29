package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestUnknownScopeExpressionDoesNotImplyOrder(t *testing.T) {
	scope := &ast.ScopeDecl{Expr: &ast.Ident{Name: "unknown"}}
	if scopeHasOrder(scope) || scopeMayUseMutationWindow(scope) {
		t.Fatal("unresolved scope introduced a sorting or window dependency")
	}
}

func TestMutationWindowNeedsAPositiveBoundAndDeclaredKey(t *testing.T) {
	for _, value := range []string{"-(0)", "-(1)", "0", "-5"} {
		if mutationBoundCanSelect(value) {
			t.Errorf("%s cannot select rows for a windowed mutation", value)
		}
	}
	for _, value := range []string{"2", "-(skip)", "skip"} {
		if !mutationBoundCanSelect(value) {
			t.Errorf("%s may select rows", value)
		}
	}
	models := map[string]*ast.ModelDecl{
		"Audit": {Fields: []*ast.FieldDecl{{Name: "id"}}},
	}
	w := walker{builder: &builder{models: models}, node: &Node{}}
	if w.recordMutationWindowKey("Audit", &queryPlan{unknown: true}, token.Position{}) || len(w.node.Steps) != 0 {
		t.Fatal("an unknown builder cannot turn an ordinary field into a primary key")
	}
}

func TestOrderUseReflectsTerminalRead(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime {
 id: Int @id
 rank: Int
 price: Int
 scope ranked = where(price > 0).orderBy(rank.asc)
}
api total(): Int { return Parcel.orderBy(rank.desc).count() }
api offsetCount(): Int { return Parcel.orderBy(rank.desc).offset(3).limit(1).count() }
api anyRows(): Boolean { return Parcel.orderBy(rank.desc).offset(1).exists() }
api value(): Int { return Parcel.orderBy(rank.desc).sum(it.price) }
api bounded(): Int { return Parcel.orderBy(rank.desc).limit(1).sum(it.price) }
api ordered(): [Parcel] { return Parcel.orderBy(rank.desc).all() }
api scopedCount(): Int @scope(ranked) { return Parcel.count() }
api totalPrice(): Int @scope(ranked) { return Parcel.sum(it.price) }
api topPrice(): Int @scope(ranked) { return Parcel.limit(2).sum(it.price) }
api zeroSkip(): Int { return Parcel.orderBy(rank.desc).offset(0).sum(it.price) }
api countParcels @scope(ranked)
api scopedList(): [Parcel] @scope(ranked) { return Parcel.all() }
api reuse(): [Parcel] {
 val q = Parcel.where(price > 0).orderBy(rank.asc)
 val cardinality = q.count()
 return q.all()
}`)
	rank := query(t, g, "Parcel.rank")
	for _, name := range []string{"total", "offsetCount", "anyRows", "value", "scopedCount", "totalPrice", "countParcels", "zeroSkip"} {
		entry := "api:ship/" + name
		if hasEntryUse(rank, entry, "order") {
			t.Errorf("%s reports SQL ordering on a read independent of row order", name)
		}
		requireUse(t, rank, entry, "query-reference")
	}
	for _, name := range []string{"bounded", "ordered", "topPrice", "scopedList", "reuse"} {
		requireUse(t, rank, "api:ship/"+name, "order")
	}
	requireUse(t, query(t, g, "Parcel.price"), "api:ship/scopedCount", "filter")
	orders := 0
	for _, step := range g.nodes["api:ship/reuse"].Steps {
		if step.Kind == "order" {
			orders++
		}
	}
	if orders != 1 {
		t.Fatalf("reused query should apply its ordering exactly once, got %d", orders)
	}
}

func TestMutationWindowUsesPrimaryKeyAndOnlyOrdersWindowRows(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime @soft {
 jobKey: Int @id
 rank: Int
 state: String
 scope ranked = where(rank > 0).orderBy(rank.asc)
 scope chosen = where(rank > 0).orderBy(rank.asc).limit(1)
}
api limited(): Int { return Parcel.where(rank > 0).orderBy(rank.asc).limit(1).update(state: "sent") }
api offsetDelete(): Int { return Parcel.where(rank > 0).orderBy(rank.asc).offset(1).deleteMany() }
api unbounded(): Int { return Parcel.where(rank > 0).orderBy(rank.asc).update(state: "sent") }
api zeroSkip(): Int { return Parcel.where(rank > 0).orderBy(rank.asc).offset(1).offset(0).updateMany(state: "sent") }
api scopedLimit(): Int @scope(chosen) {
 val q = Parcel.where(state: "ready")
 return q.update(state: "sent")
}
api scopedOrder(): Int @scope(ranked) { return Parcel.where(state: "ready").limit(1).updateMany(state: "sent") }
api unboundedScope(): Int @scope(ranked) { return Parcel.where(state: "ready").update(state: "sent") }
api deleteParcels(): Int @scope(chosen)`)
	key := query(t, g, "Parcel.jobKey")
	rank := query(t, g, "Parcel.rank")
	for _, name := range []string{"limited", "offsetDelete", "scopedLimit", "scopedOrder", "deleteParcels"} {
		entry := "api:ship/" + name
		requireUse(t, key, entry, "column")
		requireUse(t, rank, entry, "order")
		if query(t, g, entry).Incomplete {
			t.Errorf("%s has a known primary key and window", entry)
		}
	}
	for _, name := range []string{"unbounded", "zeroSkip", "unboundedScope"} {
		entry := "api:ship/" + name
		for _, usage := range []struct {
			report *Report
			kind   string
		}{{key, "column"}, {rank, "order"}} {
			if hasEntryUse(usage.report, entry, usage.kind) {
				t.Errorf("%s reports a %s dependency of the unused window", entry, usage.kind)
			}
		}
		requireUse(t, rank, entry, "query-reference")
	}
}

func TestTerminalWhereRemainsOnSharedQuery(t *testing.T) {
	for _, terminal := range []string{
		`updateMany(where: rank > 1, state: "first")`,
		`deleteMany(where: rank > 1)`,
		`count(where: rank > 1)`,
		`exists(where: rank > 1)`,
	} {
		t.Run(terminal, func(t *testing.T) {
			g := fixture(t, "ship", `model Parcel @noTime { id: Int @id rank: Int state: String }
api reuse(): Int {
 val q = Parcel.where(id > 0)
 val same = q
 same.`+terminal+`
 return q.update(state: "second")
}`)
			const entry = "api:ship/reuse"
			var updateSeen, inherited bool
			for _, step := range g.nodes[entry].Steps {
				updateSeen = updateSeen || step.Kind == "query" && step.Value == "update"
				if updateSeen && step.Kind == "filter" && step.Target == "field:ship/Parcel.rank" {
					inherited = step.At.Line == 5
				}
			}
			if !inherited || query(t, g, entry).Incomplete {
				t.Fatalf("reused update lost its earlier predicate: %+v", g.nodes[entry].Steps)
			}
		})
	}
}

func TestQueryWindowKeepsOnlyEffectiveChainAndAliasBounds(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id }
api chain(skip: Int): Int {
 return Parcel.orderBy(id.asc).limit(9).offset(skip).limit(3).deleteMany()
}
api alias(): Int {
 val q = Parcel.where().orderBy(id.asc).limit(8).offset(4)
 val same = q
 same.limit(2)
 same.offset(0)
 return q.deleteMany()
}
api reuse(skip: Int): [Parcel] {
 val q = Parcel.where().limit(8)
 val found = q.findMany(limit: 3, offset: skip)
 return q.all()
}
api idle(): Int {
 val q = Parcel.limit(9)
 return Parcel.count()
}
api empty(): [Parcel] { return Parcel.limit(0).all() }
api offsetOnly(skip: Int): Int { return Parcel.offset(skip).count() }`)
	for name, want := range map[string][]string{
		"chain":      {"limit:3", "offset:skip"},
		"alias":      {"limit:2", "offset:0"},
		"reuse":      {"limit:3", "offset:skip", "limit:3", "offset:skip"},
		"idle":       nil,
		"empty":      {"limit:0"},
		"offsetOnly": {"offset:skip"},
	} {
		t.Run(name, func(t *testing.T) {
			entry := "api:ship/" + name
			assertQueryWindows(t, g, entry, want...)
			if report := query(t, g, entry); report.Incomplete {
				t.Fatalf("known window reported as incomplete: %+v", g.nodes[entry].Steps)
			}
		})
	}
	const idle = "api:ship/idle"
	guardStep(t, g, idle, "query-reference", "model:ship/Parcel", "limit(9)")
}

func TestQueryWindowBranchIsUncertainUntilReplaced(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id }
api outside(flag: Boolean): Int {
 val q = Parcel.where().orderBy(id.asc)
 if flag { q.limit(1) }
 return q.deleteMany()
}
api inside(flag: Boolean): Int {
 val q = Parcel.where().orderBy(id.asc).limit(8)
 if flag {
  q.limit(2)
  return q.deleteMany()
 }
 return 0
}
api alternatives(flag: Boolean): Int {
 val q = Parcel.where().orderBy(id.asc).limit(8)
 if flag { q.limit(2) q.limit(5) }
 return q.deleteMany()
}
api overwritten(flag: Boolean): Int {
 val q = Parcel.where().orderBy(id.asc).limit(8)
 if flag { q.limit(2) q.limit(5) }
 q.limit(4)
 return q.deleteMany()
}`)
	for name, expected := range map[string]struct {
		windows    []string
		incomplete bool
	}{
		"outside":      {[]string{"limit:1"}, true},
		"inside":       {[]string{"limit:2"}, false},
		"alternatives": {[]string{"limit:8", "limit:5"}, true},
		"overwritten":  {[]string{"limit:4"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			entry := "api:ship/" + name
			assertQueryWindows(t, g, entry, expected.windows...)
			if report := query(t, g, entry); report.Incomplete != expected.incomplete {
				t.Fatalf("incomplete = %t, want %t: %+v", report.Incomplete, expected.incomplete, g.nodes[entry].Steps)
			}
		})
	}
	outside := g.nodes["api:ship/outside"]
	window := guardStep(t, g, outside.ID, "limit", "model:ship/Parcel", "1")
	if window.Within == 0 || outside.Steps[window.Within-1].Value != "flag" || window.At.Line != 4 {
		t.Fatalf("missing source bound and branch evidence: %+v", window)
	}
	unknown := guardStep(t, g, outside.ID, "unknown", "model:ship/Parcel", "query builder window depends on another control path")
	if unknown.At.Line != 5 || unknown.Within != 0 {
		t.Fatalf("missing terminal location for the uncertain window: %+v", unknown)
	}
}

func TestInferredAndDatabasePaginationExposeTheirWindow(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime @crud { id: Int @id state: String }
api listTop3ParcelsOrderByIdDesc(): [Parcel]
api listParcelsByState(state: String): [Parcel]
api explicitPage(state: String): [Parcel] @paginate {
 val unused = Parcel.where(state: "draft").all()
 return Parcel.where(state: state).all()
}
api memoryPage(): [Parcel] @paginate { return [Parcel { id: 1, state: "draft" }] }
api unpaged(): [Parcel] { return Parcel.all() }`)
	assertQueryWindows(t, g, "api:ship/listTop3ParcelsOrderByIdDesc", "limit:3")
	assertQueryWindows(t, g, "api:ship/listParcelsByState", "pagination:PageWithCount(page, pageSize)")
	assertQueryWindows(t, g, "api:ship/listParcels", "pagination:PageWithCount(page, pageSize)")
	assertQueryWindows(t, g, "api:ship/explicitPage", "pagination:PageWithCount(page, pageSize)")
	assertQueryWindows(t, g, "api:ship/memoryPage")
	assertQueryWindows(t, g, "api:ship/unpaged")
	if got := guardStep(t, g, "api:ship/explicitPage", "pagination", "model:ship/Parcel", "PageWithCount(page, pageSize)"); got.At.Line != 6 {
		t.Fatalf("paging was attached to a non-returned query: %+v", got)
	}
}

func TestQueryWindowRedactsSourceLiteralsAndKeepsDifferences(t *testing.T) {
	source := `model Parcel @noTime { id: Int @id limit: Int }
api inspect(value: Int): Int { return Parcel.where(limit: value).limit(convert.toInt("614293")).count() }`
	g := fixture(t, "ship", source)
	const entry = "api:ship/inspect"
	assertQueryWindows(t, g, entry, "limit:convert.toInt(<string>)")
	requireUse(t, query(t, g, "Parcel.limit"), entry, "filter")
	data, err := json.Marshal(query(t, g, entry))
	if err != nil || strings.Contains(string(data), "614293") {
		t.Fatalf("window source literal escaped redaction: %s, %v", data, err)
	}
	changed := fixture(t, "ship", strings.ReplaceAll(source, "614293", "90001"))
	changes := g.Diff(changed)
	if len(changes) != 1 || changes[0].ID != entry || !slices.ContainsFunc(changes[0].After, func(step Step) bool {
		return step.Kind == "limit" && step.Value == "convert.toInt(<string>)"
	}) {
		t.Fatalf("private window changes disappeared from the diff: %+v", changes)
	}
}

func TestInMemoryPaginationDoesNotClaimADatabaseWindow(t *testing.T) {
	g := fixture(t,
		"ship/helpers", `model Parcel @noTime { id: Int @id }
fn records(): [Parcel] { return [Parcel { id: 1 }] }`,
		"ship/pagination", `api pageAvailable(): [Parcel] @paginate { return records() }`,
		"other/app", `fn unrelated(): Int { return 7 }`,
		"common/utils", `fn shared(): Int { return 1 }`,
	)
	const entry = "api:ship/pageAvailable"
	assertQueryWindows(t, g, entry)
	report := query(t, g, entry)
	if report.Incomplete || !slices.ContainsFunc(report.Nodes, func(node *Node) bool { return node.ID == "fn:ship/records" }) {
		t.Fatalf("in-memory pagination lost its helper dependency: %+v", report)
	}
}

func TestPartialPaginationReportsUnprovedQueryWindow(t *testing.T) {
	const original = `model Parcel @noTime { id: Int @id }
api page(): [Parcel] @paginate { return Parcel.all() }`
	_, catalog := checkedGuardFixture(t, "ship", original)
	const path = "origin/ship.luxo"
	edited := strings.Replace(original, "Parcel.all()", "Parcel.all().filter { row -> row.id > 0 }", 1)
	tokens, lexErrors := lexer.New(edited, path).Tokenize()
	file, parseErrors := parser.New(tokens).Parse(path)
	if len(lexErrors)+len(parseErrors) != 0 {
		t.Fatalf("expected a parsed edit, got %v %v", lexErrors, parseErrors)
	}
	result := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true})
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "cannot safely push down pagination") {
		t.Fatalf("expected the compiler's pagination diagnosis, got %v", result.Errors)
	}
	// The prior catalog can accompany a parsed edit before the edited program
	// can be compiled. No database window can be asserted for that edit.
	g := Build(result, catalog)
	const entry = "api:ship/page"
	assertQueryWindows(t, g, entry)
	if report := query(t, g, entry); !report.Incomplete {
		t.Fatal("a partial analysis was reported as complete")
	}
	unknown := guardStep(t, g, entry, "unknown", "", "database pagination")
	if unknown.At != (Site{File: path, Line: 2, Column: 1}) {
		t.Fatalf("pagination diagnostic lost its declaration location: %+v", unknown)
	}
	requireUse(t, query(t, g, "Parcel"), entry, "query")
}

func TestQueryWindowEvidenceMatchesGeneratedGo(t *testing.T) {
	const source = `model Parcel @noTime { id: Int @id state: String }
api bounded(flag: Boolean): Int {
 val q = Parcel.where().orderBy(id.asc)
 if flag { q.limit(1) }
 return q.deleteMany()
}
api listTop3ParcelsOrderByIdDesc(): [Parcel]
api listParcelsByState(state: String): [Parcel]`
	result, catalog := checkedGuardFixture(t, "ship", source)
	g := Build(result, catalog)
	assertQueryWindows(t, g, "api:ship/bounded", "limit:1")
	assertQueryWindows(t, g, "api:ship/listTop3ParcelsOrderByIdDesc", "limit:3")
	assertQueryWindows(t, g, "api:ship/listParcelsByState", "pagination:PageWithCount(page, pageSize)")
	generated, err := codegen.Generate(result, "ship", codegen.GeneratorConfig{Driver: codegen.DriverPG, IDs: codegen.StableIDs{
		ModelFields: map[string]map[string]int{"Parcel": {"id": 1, "state": 2}},
		APIs:        map[string]int{"bounded": 1, "listTop3ParcelsOrderByIdDesc": 2, "listParcelsByState": 3},
		APIParams:   map[string]map[string]int{"bounded": {"flag": 1}, "listParcelsByState": {"state": 1, "page": 2, "pageSize": 3}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handlers := string(generated.Files["handler.gen.go"])
	for _, call := range []string{"q.Limit(1)", "q.Delete(ctx)", "q.Limit(3).All(ctx)", "q.PageWithCount(ctx, req.Page, req.PageSize)"} {
		if !strings.Contains(handlers, call) {
			t.Fatalf("query window is missing from generated Go: %s", call)
		}
	}
}

func assertQueryWindows(t *testing.T, g *Graph, entry string, want ...string) {
	t.Helper()
	node := g.nodes[entry]
	if node == nil {
		t.Fatalf("missing entry %s", entry)
	}
	var got []string
	for _, step := range node.Steps {
		switch step.Kind {
		case "limit", "offset", "pagination":
			if step.Target != "model:ship/Parcel" {
				t.Fatalf("window has no model target: %+v", step)
			}
			got = append(got, step.Kind+":"+step.Value)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("windows = %v, want %v, steps = %+v", got, want, node.Steps)
	}
}
