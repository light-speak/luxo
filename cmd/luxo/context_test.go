package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/spf13/cobra"
)

const contextOrders = `model Purchase @noTime @crud(only: [get, update]) {
  id: Int @id
  units: Int
  approved: Boolean
}
event Reduced(id: Int)
fn revise(id: Int, amount: Int): Int {
  return Purchase.updateMany(where: it.id == id, units: amount, approved: false)
}
api reduce(id: Int, amount: Int = 10): Int {
  val changed = revise(id, amount)
  if changed > 0 {
    emit Reduced(id: id)
  }
  return changed
}
fn reserve(id: Int): Result<Int> @native
`

func contextCommand(t *testing.T, out io.Writer, args ...string) error {
	t.Helper()
	cmd, _, err := rootCmd.Find([]string{"context"})
	if err != nil || cmd == rootCmd || cmd.RunE == nil {
		t.Fatalf("context is missing from the CLI: %v", err)
	}
	if err := cmd.Args(cmd, args); err != nil {
		return err
	}
	invocation := &cobra.Command{}
	invocation.SetOut(out)
	return cmd.RunE(invocation, args)
}

func querySource(t *testing.T, args ...string) sourceReport {
	t.Helper()
	var out bytes.Buffer
	if err := contextCommand(t, &out, args...); err != nil {
		t.Fatal(err)
	}
	var report sourceReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Format != 1 || report.CLIVersion != Version || report.Scope != "source" || strings.Contains(out.String(), "not-in-context") {
		t.Fatalf("bad context envelope or leaked content: %s", out.String())
	}
	return report
}

func queryDeclaration(t *testing.T, name, kind string) sourceDeclaration {
	t.Helper()
	report := querySource(t, "stock/"+name)
	if report.Module != "stock" {
		t.Fatal(report)
	}
	for _, d := range report.Declarations {
		if d.Name != name || !strings.HasPrefix(d.At, "origin/stock/") {
			t.Fatal(d)
		}
		if d.Kind == kind {
			return d
		}
	}
	t.Fatalf("%s %q missing: %+v", kind, name, report)
	return sourceDeclaration{}
}

func TestContextLookup(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/stock/order.luxo", contextOrders)
	writeCoverageFile(t, "origin/stock/other.luxo", `api extra(): Int { return 0 }`)
	writeCoverageFile(t, "origin/other.luxo", `api unrelated(): String { return "not-in-context" }`)
	writeCoverageFile(t, ".env", "HIDDEN=not-in-context")
	writeCoverageFile(t, "luxo.schema.json", "stale")
	writeCoverageFile(t, "luxo.lock", "unchanged")
	before := addProjectSnapshot(t)
	top := querySource(t)
	if !slices.Equal(top.Modules, []string{"other", "stock"}) || len(top.Declarations) != 0 {
		t.Fatal(top)
	}
	summary := querySource(t, "stock")
	var names []string
	for _, d := range summary.Declarations {
		if len(d.Sites)+len(d.Fields)+len(d.Params) != 0 {
			t.Fatal(d)
		}
		names = append(names, d.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Purchase", "Reduced", "extra", "getPurchase", "reduce", "reserve", "revise", "updatePurchase"}) {
		t.Fatal(names)
	}
	focused := queryDeclaration(t, "reduce", "api")
	if focused.At != "origin/stock/order.luxo:10:1" || len(focused.Params) != 2 || !focused.Params[1].Default || focused.Returns.Type != "Int" ||
		len(focused.Sites) != 2 || focused.Sites[0].Name != "revise" || focused.Sites[1].Kind != "emit" || focused.Sites[1].Name != "Reduced" {
		t.Fatal(focused)
	}
	revise := queryDeclaration(t, "revise", "fn")
	if len(revise.Sites) == 0 || revise.Sites[0].Name != "updateMany" || !slices.Equal(revise.Sites[0].NamedArgs, []string{"where", "units", "approved"}) {
		t.Fatal(revise)
	}
	native := queryDeclaration(t, "reserve", "fn")
	if !slices.Equal(native.Directives, []string{"native"}) || len(native.Sites) > 0 || native.Returns.Args[0].Type != "Int" {
		t.Fatal(native)
	}
	update := queryDeclaration(t, "updatePurchase", "crud")
	if update.Model != "Purchase" || update.Operation != "update" {
		t.Fatal(update)
	}
	querySource(t, "other/unrelated")
	assertAddProjectSnapshot(t, before)
}

const contextTypes = `interface Tag { title: String }
type Box<T> { value: T }
enum State { OPEN CLOSED }
sealed Decision { Rejected Accepted(units: Int) }
error InvalidOrder(id: Int) { code: 409 message: "not-in-context" }
val initial = 100
fn log(message: String) { print(message) }
fn audit() { log("not-in-context") }
model Invoice @noTime { id: Int @id }
extend Purchase { units: Int }
on Reduced @broadcast { val id = it.id }
event Archived(id: Int)
on Archived @native
api getPurchaseByUnits
api listInvoicesById
api boxed(units: Int): Box<Int> { return Box<Int>(value: units) }
api mark(id: Int): Int {
  transaction {
    val p = Purchase.find(id)
    revise(id, p.units)
  }
  return id
}
override api getPurchase(id: Int): Purchase { return Purchase.find(id) }
api feed(): (Purchase, Invoice)
`

func TestContextTypesAndSameNameDeclarations(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/stock/order.luxo", contextOrders)
	writeCoverageFile(t, "origin/stock/more.luxo", contextTypes)
	var one, two bytes.Buffer
	for _, out := range []*bytes.Buffer{&one, &two} {
		if err := contextCommand(t, out, "stock"); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(one.Bytes(), two.Bytes()) {
		t.Fatal("unstable module index")
	}
	for name, count := range map[string]int{"Purchase": 2, "Reduced": 2, "getPurchase": 1} {
		if got := len(querySource(t, "stock/"+name).Declarations); got != count {
			t.Fatalf("%s has %d declarations, want %d", name, got, count)
		}
	}
	for _, e := range []struct{ kind, name, member string }{{"model", "Purchase", "id"}, {"extend", "Purchase", "units"}, {"type", "Box", "value"}, {"interface", "Tag", "title"}} {
		if d := queryDeclaration(t, e.name, e.kind); len(d.Fields) == 0 || d.Fields[0].Name != e.member || d.Fields[0].At == "" {
			t.Fatal(d)
		}
	}
	if d := queryDeclaration(t, "getPurchase", "api"); !d.Override {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "State", "enum"); !slices.Equal(d.Members, []string{"OPEN", "CLOSED"}) {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "Decision", "sealed"); !slices.Equal(d.Members, []string{"Rejected", "Accepted"}) {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "InvalidOrder", "error"); len(d.Params) != 1 || d.Params[0].Name != "id" {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "Reduced", "event"); len(d.Params) != 1 || d.Params[0].Type != "Int" {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "Reduced", "on"); !slices.Contains(d.Directives, "broadcast") {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "Archived", "on"); !slices.Contains(d.Directives, "native") {
		t.Fatal(d)
	}
	if d := queryDeclaration(t, "audit", "fn"); !d.HasBody || len(d.Sites) != 1 || d.Sites[0].Kind != "call" || d.Sites[0].Name != "log" {
		t.Fatal(d)
	}
	queryDeclaration(t, "initial", "global")
}

func TestContextMiddlewareSyntaxDoesNotBypassAnalysis(t *testing.T) {
	enterCacheGenerationScratch(t)
	const path = "origin/stock/audit.luxo"
	const source = `middleware audit { log("not-in-context") }`
	writeCoverageFile(t, path, source)
	var out bytes.Buffer
	err := contextCommand(t, &out, "stock/audit")
	if err == nil || !strings.Contains(err.Error(), "middleware 'audit' is not executable") ||
		!strings.Contains(err.Error(), "luxo check --json") || out.Len() != 0 {
		t.Fatalf("invalid middleware must fail source analysis without output: %v, %q", err, out.String())
	}

	file := parseGenerationSource(t, source, path)
	report, err := describeSource([]*ast.File{file}, []string{"stock/audit"})
	if err != nil || report.Module != "stock" || len(report.Declarations) != 1 {
		t.Fatalf("syntactic declaration: %+v, %v", report, err)
	}
	decl := report.Declarations[0]
	if decl.Kind != "middleware" || decl.Name != "audit" || decl.At != path+":1:1" || !decl.HasBody ||
		len(decl.Sites) != 1 || decl.Sites[0].Kind != "call" || decl.Sites[0].Name != "log" {
		t.Fatalf("missing middleware syntax or call site: %+v", decl)
	}
	payload, err := json.Marshal(report)
	if err != nil || strings.Contains(string(payload), "not-in-context") {
		t.Fatalf("unexpected syntax report: %s, %v", payload, err)
	}
}

func TestContextEffectiveTypesAndSites(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/stock/order.luxo", contextOrders)
	writeCoverageFile(t, "origin/stock/more.luxo", contextTypes)
	list := queryDeclaration(t, "listInvoicesById", "api")
	if !list.Inferred || !list.Returns.List || len(list.Params) != 3 || list.Params[1].Name != "page" || list.Params[2].Name != "pageSize" || !list.Params[2].Default {
		t.Fatal(list)
	}
	lookup := queryDeclaration(t, "getPurchaseByUnits", "api")
	if len(lookup.Params) != 1 || lookup.Params[0].Name != "units" || lookup.Params[0].Type != "Int" {
		t.Fatal(lookup)
	}
	boxed := queryDeclaration(t, "boxed", "api")
	if boxed.Returns.Type != "Box" || boxed.Returns.Args[0].Type != "Int" {
		t.Fatal(boxed)
	}
	tuple := queryDeclaration(t, "feed", "api")
	if len(tuple.Returns.Tuple) != 2 || tuple.Returns.Tuple[1].Type != "Invoice" {
		t.Fatal(tuple)
	}
	mark := queryDeclaration(t, "mark", "api")
	if len(mark.Sites) != 4 || mark.Sites[0].Name != "transaction" || mark.Sites[1].ReceiverType != "Purchase" || mark.Sites[2].Name != "revise" || mark.Sites[3].Kind != "field" || mark.Sites[3].Name != "units" || mark.Sites[3].ReceiverType != "Purchase" {
		t.Fatal(mark.Sites)
	}
}

func TestContextDistinguishesDerivedFieldsAndBindings(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/stock/data.luxo", `model Base @noTime { id: Int @id }
model Author @noTime { id: Int @id
  active: Boolean = true
  posts: [Post]
  val postCount: Int get @count(posts)
  scope enabled = where(active == true)
}
model Post : Base @noTime { authorId: Int }
fn join(prefix: String, ...values: String): String { return prefix }
type Pair<K,V> { key: K value: V }
`)
	model := queryDeclaration(t, "Author", "model")
	if !slices.Equal(queryDeclaration(t, "Post", "model").Parents, []string{"Base"}) || len(model.Scopes) != 1 ||
		model.Scopes[0].Name != "enabled" || !strings.Contains(model.Scopes[0].At, "data.luxo:6:") {
		t.Fatal(model)
	}
	if len(model.Fields) != 4 || !model.Fields[1].Default || model.Fields[1].Computed || !model.Fields[2].List ||
		!model.Fields[3].Computed || !slices.Equal(model.Fields[3].Directives, []string{"count"}) {
		t.Fatal(model.Fields)
	}
	fn := queryDeclaration(t, "join", "fn")
	if len(fn.Params) != 2 || fn.Params[0].Variadic || !fn.Params[1].Variadic || !fn.HasBody {
		t.Fatal(fn)
	}
	if pair := queryDeclaration(t, "Pair", "type"); !slices.Equal(pair.TypeParams, []string{"K", "V"}) {
		t.Fatal(pair)
	}
}

func TestContextInvalidSelectors(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/stock.luxo", contextOrders)
	for _, args := range [][]string{{""}, {"stock/"}, {"stock/x/y"}, {"../foo"}, {"missing"}, {"stock/missing"}, {"stock", "reduce"}} {
		var out bytes.Buffer
		if err := contextCommand(t, &out, args...); err == nil || out.Len() != 0 {
			t.Fatalf("bad selector %q returned %q (%v)", args, out.String(), err)
		}
	}
}

func TestContextKeepsCRUDWhenBodylessDeclarationOnlyAddsPolicy(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("LUXO_EVENT_BACKEND", "memory")
	t.Setenv("LUXO_RATE_LIMIT_BACKEND", "memory")
	writeCoverageFile(t, "go.mod", "module example.org/stock\n")
	writeCoverageFile(t, "origin/stock/model.luxo", `model Purchase @noTime @crud(only: [get, update]) {
  id: Int @id @auto
  units: Int
  approved: Boolean
}
model Parcel @noTime @crud(only: [list]) {
  id: Int @id
  rank: Int @sortable
}`)
	writeCoverageFile(t, "origin/stock/policy.luxo", `api updatePurchase(id: Int, units: Int): Purchase @rateLimit(max: 5, window: 1m)
api listParcels(): [Parcel] @paginate(defaultPageSize: 7) @rateLimit(max: 8, window: 1m)
api getPurchase(): Int @stream @native`)
	if output, err := captureCLIResponse(t, func() error { return runGen(nil, nil) }); err != nil {
		t.Fatal(output, err)
	}
	assertDeployArtifactContains(t, "service/stock/luxo/handler.gen.go",
		`router.HandleLocal("updatePurchase", handleUpdatePurchase(app))`, `router.RequireRateLimit("updatePurchase", 5, time.Minute)`,
		`router.RequireRateLimit("listParcels", 8, time.Minute)`, `parseParcelSorters(req.Sorters)`)
	before := addProjectSnapshot(t)
	if op := queryDeclaration(t, "listParcels", "crud"); op.Model != "Parcel" || op.Operation != "list" {
		t.Fatal("list decoration displaced its model declaration", op)
	}
	if got := querySource(t, "stock/getPurchase").Declarations; len(got) != 1 || got[0].Kind != "api" {
		t.Fatal("stream replaces the CRUD handler", got)
	}
	api := queryDeclaration(t, "updatePurchase", "api")
	crud := queryDeclaration(t, "updatePurchase", "crud")
	if api.HasBody || !strings.Contains(api.At, "policy.luxo:") || !slices.Contains(api.Directives, "rateLimit") ||
		!strings.Contains(crud.At, "model.luxo:") || crud.Operation != "update" || crud.Model != "Purchase" {
		t.Fatal(api, crud)
	}
	var kinds []string
	for _, decl := range querySource(t, "stock").Declarations {
		if decl.Name == "updatePurchase" {
			kinds = append(kinds, decl.Kind)
		}
	}
	if !slices.Equal(kinds, []string{"crud", "api"}) {
		t.Fatal(kinds)
	}
	assertAddProjectSnapshot(t, before)
}

func TestContextErrors(t *testing.T) {
	enterCacheGenerationScratch(t)
	for _, source := range []string{"", "api invalid(", "api bad(): Int {return unknown}"} {
		if source != "" {
			writeCoverageFile(t, "origin/stock.luxo", source)
		}
		var out bytes.Buffer
		if err := contextCommand(t, &out); err == nil || out.Len() != 0 {
			t.Fatal("invalid source must not produce a partial index")
		}
	}
	writeCoverageFile(t, "origin/stock.luxo", contextOrders)
	if err := contextCommand(t, failingContextOutput{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

type failingContextOutput struct{}

func (failingContextOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
