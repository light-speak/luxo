package codegen

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestGeneratedAwaitQueryBuilderPreparesSharedAliasInSourceOrder(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn countBeforeAndAfterChangingQuery(): Int {
 val query = Entry.where(id: 1)
 val alias = query
 val (before, after) = await {
  alias.count()
  query.where(value: 2).count()
 }
 return before * 100 + after * 10 + query.count()
}
fn countBeforeAndAfterTerminalWhere(): Int {
 val query = Entry.where(id: 1)
 val alias = query
 val (before, after) = await {
  alias.count()
  query.count(where: it.value == 2)
 }
 return before * 100 + after * 10 + query.count()
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), `package generated

import (
 "context"
 "sync/atomic"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux"
)

type App struct { Entry *entryClient }
type entryClient struct {
 calls atomic.Int32
 started chan struct{}
}
type entryQuery struct {
 conditions []lux.Condition
 client *entryClient
}
var EntryWhere = struct { Id, Value lux.IntField }{lux.NewIntField("id"), lux.NewIntField("value")}
func (c *entryClient) Where(conditions ...lux.Condition) *entryQuery {
 return &entryQuery{conditions: conditions, client: c}
}
func (q *entryQuery) Where(conditions ...lux.Condition) *entryQuery {
 q.conditions = append(q.conditions, conditions...)
 return q
}
func (q *entryQuery) Count(ctx context.Context) (int64,error) {
 count := int64(len(q.conditions))
 if q.client.calls.Add(1) == 2 { close(q.client.started) }
 select {
 case <-q.client.started: return count,nil
 case <-ctx.Done(): return 0,ctx.Err()
 }
}
func TestQueryAlias(t *testing.T) {
 for _, sample := range []struct{
  name string
  run func(*App,context.Context)(int64,error)
 }{
  {"modifier", (*App).countBeforeAndAfterChangingQuery},
  {"terminal where", (*App).countBeforeAndAfterTerminalWhere},
 } {
  t.Run(sample.name, func(t *testing.T){
   ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
   defer cancel()
   app := &App{Entry: &entryClient{started: make(chan struct{})}}
   if result,err := sample.run(app,ctx); result != 122 || err != nil {
    t.Fatalf("result = %d, error = %v; want 122 with both database calls live", result, err)
   }
  })
 }
}
`)
}

func TestAwaitReadQueryDoesNotPrepareMutableOrNullableOperands(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	for _, tag := range []string{"Bytes", "JSON", "Int"} {
		field := &ast.Ident{Name: "operand"}
		field.SetTypeTag(tag)
		field.SetNullable(tag == "Int")
		receiver := &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Entry"}, Field: "where"},
			Args: []*ast.NamedArg{{Name: "value", Value: field}},
		}
		terminal := &ast.CallExpr{Func: &ast.MemberExpr{Object: receiver, Field: "count"}}
		if c.awaitQueryTerminal(terminal) {
			t.Errorf("raw %s operand was prepared before the query", tag)
		}
	}
}

func TestAwaitReadQueryDoesNotPrepareNullableMembership(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	values := &ast.Ident{Name: "values", TypeTagged: ast.TypeTagged{TypeTag: "Int"}}
	values.SetListType(true)
	predicate := &ast.BinaryExpr{Left: &ast.Ident{Name: "id"}, Op: "in", Right: values}
	query := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Entry"}, Field: "count"},
		Args: []*ast.NamedArg{{Name: "where", Value: predicate}},
	}
	if !c.awaitQueryTerminal(query) {
		t.Fatal("non-null membership should allow query preparation")
	}
	values.SetNullable(true)
	if c.awaitQueryTerminal(query) {
		t.Fatal("nullable membership must keep the original task boundary")
	}
}

func TestAwaitUpdateSnapshotsRequireRecognizedSetter(t *testing.T) {
	payload := &ast.Ident{Name: "payload", TypeTagged: ast.TypeTagged{TypeTag: "Bytes"}}
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "query"}, Field: "update"},
		Args: []*ast.NamedArg{{Name: "payload", Value: payload}},
	}
	prefix := &awaitPhasePrefix{terminalQuery: call}
	if !prefix.detachesUpdateSetters() {
		t.Fatal("update must detach mutable setter storage")
	}
	call.Func = &ast.CallExpr{Func: &ast.Ident{Name: "resolveTerminal"}}
	if prefix.detachesUpdateSetters() {
		t.Fatal("the setter contract does not extend to an indirect terminal")
	}
}

func TestGeneratedAwaitQueryBindsOperandsBeforeSiblingWrites(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id ids: [Int] start: Int end: Int filter: Int? }
fn replaceIds(item: Entry, afterPreparation: Channel<Int>): Int {
 item.ids = [8]
 item.start = 8
 item.end = 8
 item.filter = 8
 afterPreparation <- 1
 return 8
}
fn countWithIds(item: Entry, afterPreparation: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.where { it.id in item.ids }.count()
  replaceIds(item, afterPreparation)
 }
 return count * 10 + updated
}
fn countWithFilteredIds(item: Entry, afterPreparation: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.where { it.id in item.ids.filter { it > 0 }.map { it + 1 } }.count()
  replaceIds(item, afterPreparation)
 }
 return count * 10 + updated
}
fn countWithRange(item: Entry, afterPreparation: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.where { it.id in item.start..item.end }.count()
  replaceIds(item, afterPreparation)
 }
 return count * 10 + updated
}
fn makeIds(value: Int): [Int] { return [value + 2] }
fn countWithLocalIds(item: Entry, afterPreparation: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.count(where: it.id in makeIds(item.start))
  replaceIds(item, afterPreparation)
 }
 return count * 10 + updated
}
fn countWithLiteralIds(item: Entry, afterPreparation: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.count(where: it.id in [item.start + 3, item.end])
  replaceIds(item, afterPreparation)
 }
 return count * 10 + updated
}
fn countWithOptionalId(item: Entry, afterPreparation: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.count(where: it.id == item.filter)
  replaceIds(item, afterPreparation)
 }
 return count * 10 + updated
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "ids": 2, "start": 3, "end": 4, "filter": 5}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), `package generated

import (
 "context"
 "fmt"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux"
)

type Entry struct { Id int64; Ids []int64; Start, End int64; Filter *int64 }
type App struct { Entry *entryClient }
type entryClient struct { release chan int64 }
type entryQuery struct { conditions []lux.Condition; release chan int64 }
var EntryWhere = struct { Id lux.IntField }{lux.NewIntField("id")}
func (c *entryClient) Where(conditions ...lux.Condition) *entryQuery {
 return &entryQuery{conditions: conditions, release: c.release}
}
func (q *entryQuery) Count(ctx context.Context) (int64,error) {
 select {
 case <-q.release:
  query, values := q.conditions[0].ToSQL(1)
  if len(values) == 0 {
   if query == "id IS NULL" { return 9,nil }
   return 0,fmt.Errorf("unexpected unbound query %q",query)
  }
  return values[0].(int64),nil
 case <-ctx.Done(): return 0,ctx.Err()
 }
}
func TestMembershipSnapshot(t *testing.T) {
 for _, sample := range []struct{
  name string
  run func(*App,context.Context,*Entry,chan int64)(int64,error)
  expected int64
  absent bool
 }{
  {"list", (*App).countWithIds, 38, false},
  {"filter and map", (*App).countWithFilteredIds, 48, false},
  {"range", (*App).countWithRange, 38, false},
  {"local calculation", (*App).countWithLocalIds, 58, false},
  {"literal", (*App).countWithLiteralIds, 68, false},
  {"optional", (*App).countWithOptionalId, 38, false},
  {"null", (*App).countWithOptionalId, 98, true},
 } {
  t.Run(sample.name, func(t *testing.T){
   for range 32 {
    release := make(chan int64, 1)
    app := &App{Entry: &entryClient{release: release}}
    row := &Entry{Ids: []int64{3}, Start:3, End:5}
    if !sample.absent { row.Filter = new(int64(3)) }
    ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
    result, err := sample.run(app, ctx, row, release)
    cancel()
    if result != sample.expected || err != nil || row.Ids[0] != 8 || row.Start != 8 || row.End != 8 ||
      row.Filter == nil || *row.Filter != 8 {
     t.Fatalf("result = %d, error = %v, row = %+v; want %d and updated fields", result, err, row, sample.expected)
    }
   }
  })
 }
}
`)
}

func TestAwaitQueryScopeAndEmitterFallbacks(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	t.Run("malformed scope", func(t *testing.T) {
		defer func() {
			failure, ok := recover().(*InternalCompilerError)
			if !ok || !strings.Contains(failure.Detail, "scope requires a chain of query modifier calls") {
				t.Fatalf("unexpected compiler diagnostic: %v", failure)
			}
		}()
		var scope strings.Builder
		c.compileScopeExpr(&scope, "Entry", &ast.ScopeDecl{
			Expr: &ast.CallExpr{Func: &ast.Literal{Kind: token.Int, Value: "1"}},
		})
	})

	literal := &ast.Literal{Kind: token.Int, Value: "0"}
	tasks := []awaitTask{{varName: "first", source: literal}, {varName: "second", source: literal}}
	phases := []awaitTaskPhase{{signal: "firstReady"}, {signal: "secondReady"}}
	groups := []awaitAggregateGroup{{tasks: []awaitAggregate{{taskIndex: 0}}}}
	bodies := c.emitReusableAwaitBodies(tasks, phases, groups)
	if len(bodies) != 2 || bodies[0] != "" || bodies[1] == "" {
		t.Fatalf("callbacks = %v, want only the standalone task to share its body", bodies)
	}
}

func TestAwaitSharesCallbackWithoutAPhaseSignalAcrossAliasPaths(t *testing.T) {
	c := newCompiler(nil)
	value := &ast.Literal{Kind: token.Int, Value: "42"}
	task := c.newAwaitTask("answer", value)
	c.emitAwaitGroupWithAliases([]awaitTask{task}, []awaitTaskPhase{{}}, awaitAliasPair{"left", "right"})
	source := c.b.String()
	if strings.Count(source, "answer = 42") != 1 || strings.Count(source, "g.Go(_awaitBody") != 2 {
		t.Fatalf("task should share its callback in both alias paths:\n%s", source)
	}
	if strings.Contains(source, "g.GoPhase(") {
		t.Fatalf("an independent task should not allocate a phase:\n%s", source)
	}
}

func TestAwaitEmitsOneWorkerBodyWithConditionalMemoryGuards(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn writeAndSignal(item: Entry, signal: Channel<Int>): Int {
 item.value += 1
 signal <- 1
 return item.value
}
fn countAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (count, value) = await { Entry.where(id: left.value).count() writeAndSignal(right, signal) }
 return count + value
}
fn typedCountAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 var result = 0
 await {
  val count: Int = Entry.where(id: left.value).count()
  val value = writeAndSignal(right, signal)
  result = count + value
 }
 return result
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}}
	result, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	source := string(result.Files["handler.gen.go"])
	workers := strings.Count(source, "g.Go(func()") + strings.Count(source, ", func() error {")
	if strings.Count(source, "if left == right {") != 2 || strings.Count(source, ".WaitIfEnabled()") != 2 || workers != 4 {
		t.Fatalf("want one worker per task and conditional guards for both functions, got %d workers:\n%s", workers, source)
	}
	if strings.Contains(source, "var item *Entry = _argument") || strings.Contains(source, "var signal chan int64 = _argument") {
		t.Fatalf("forwarded parameters should reuse the captured typed arguments:\n%s", source)
	}
}

func TestAwaitAggregateKeepsWholeTaskCompletion(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	tasks := []awaitTask{
		{source: modelAggregateCall("Entry", "count", "")},
		{source: modelAggregateCall("Entry", "count", "")},
	}
	phases := []awaitTaskPhase{
		{signal: "completed"},
		{signal: "prepared", cut: awaitPhaseCut{kind: awaitQueryBoundary}},
	}
	groups := []awaitAggregateGroup{{tasks: []awaitAggregate{{taskIndex: 0}, {taskIndex: 1}}}}
	c.planAwaitAggregatePhases(tasks, phases, groups)
	if phases[0].signal != "completed" || phases[0].cut.kind != awaitWholeTask || phases[1].signal != "prepared" {
		t.Fatalf("completion signals changed for an aggregate that cannot publish early: %+v", phases)
	}
}

func TestAwaitReadQueryPhaseChecksPreparation(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	model := &ast.Ident{Name: "Entry"}
	field := &ast.Ident{Name: "id"}
	number := &ast.Literal{Kind: token.Int, Value: "1"}
	opaque := &ast.CallExpr{Func: &ast.Ident{Name: "opaque"}}
	method := func(receiver ast.Expr, name string, args ...*ast.NamedArg) *ast.CallExpr {
		return &ast.CallExpr{Func: &ast.MemberExpr{Object: receiver, Field: name}, Args: args}
	}
	lambda := &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.BinaryExpr{Left: field, Op: "==", Right: number}},
	}}}
	filtered := method(model, "where", &ast.NamedArg{Value: lambda})
	ordered := method(filtered, "orderBy", &ast.NamedArg{Value: &ast.MemberExpr{Object: field, Field: "desc"}})
	restricted := method(ordered, "limit", &ast.NamedArg{Value: &ast.UnaryExpr{Op: "+", Value: number}})
	find := &ast.Ident{Name: "find"}
	for _, sample := range []struct {
		name string
		call *ast.CallExpr
		want bool
	}{
		{"safe builder and modifiers", method(restricted, "all"), true},
		{"find with ordering", method(model, "findMany", &ast.NamedArg{Name: "order", Value: field}), true},
		{"find with opaque key", method(model, "find", &ast.NamedArg{Value: opaque}), false},
		{"find without model", &ast.CallExpr{Func: find, Args: []*ast.NamedArg{{Value: field}}}, false},
		{"opaque predicate", method(method(model, "where", &ast.NamedArg{Value: opaque}), "count"), false},
		{"opaque query receiver", method(opaque, "count"), false},
		{"unknown query modifier", method(method(model, "other"), "count"), false},
		{"unknown terminal", method(model, "save"), false},
		{"unknown builtin", opaque, false},
		{"non-query receiver", method(number, "count"), false},
		{"indirect call", &ast.CallExpr{Func: opaque}, false},
		{"opaque HAVING argument", &ast.CallExpr{Group: &ast.GroupProjection{Input: model,
			Having: []*ast.GroupCondition{{Operator: "==", Value: opaque}}}}, false},
	} {
		if actual := c.awaitQueryTerminal(sample.call); actual != sample.want {
			t.Errorf("%s: phase available = %t, want %t", sample.name, actual, sample.want)
		}
	}
}

func TestQueryBuilderIdentityDoesNotDependOnTypeSpelling(t *testing.T) {
	c := newCompiler(makeModels("Item", "ItemQueryBuilder"))
	row := &ast.Ident{Name: "row"}
	row.SetTypeMetadata("ItemQueryBuilder", false, false, true, false)
	if c.generationTypes().awaitQueryAlias(row) != nil || c.awaitQueryReceiver(row, nil) {
		t.Fatal("row with a builder-like name was prepared as a query")
	}
	rowCall := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Item"}, Field: "where"}}
	rowCall.SetQueryBuilderTypeMetadata("ItemQueryBuilder", false, false)
	if !c.awaitQueryBuilder(rowCall) || c.awaitQueryBuilder(row) {
		t.Fatal("await prepared the wrong receiver for a colliding builder name")
	}
	binding, ok := c.valTypeFromExpr(rowCall)
	if !ok || binding.isModel {
		t.Fatal("query alias was emitted as a model instance")
	}
	c.vars["query"] = binding
	if got := c.queryAliasModel("query"); got != "Item" {
		t.Fatalf("query resolved to %q", got)
	}
	for _, bad := range []string{"Item", "MissingQueryBuilder"} {
		c.vars["bad"] = valType{name: bad, isBuilder: true}
		if got := c.queryAliasModel("bad"); got != "" {
			t.Errorf("invalid builder %q resolved to %q", bad, got)
		}
	}
}

func TestAwaitReadQueryPhaseChecksInjectedScopes(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	c.models["Entry"].Scopes = []*ast.ScopeDecl{
		{Name: "safe", Expr: &ast.CallExpr{Func: &ast.Ident{Name: "where"}, Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.True, Value: "true"}}}}},
		{Name: "blocking", Expr: &ast.CallExpr{Func: &ast.Ident{Name: "where"}, Args: []*ast.NamedArg{{Value: &ast.CallExpr{Func: &ast.Ident{Name: "wait"}}}}}},
		{Name: "offset", Expr: &ast.CallExpr{Func: &ast.Ident{Name: "offset"}, Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "1"}}}}},
		{Name: "blockingOffset", Expr: &ast.CallExpr{Func: &ast.Ident{Name: "offset"}, Args: []*ast.NamedArg{{Value: &ast.CallExpr{Func: &ast.Ident{Name: "wait"}}}}}},
		{Name: "malformed", Expr: &ast.CallExpr{Func: &ast.Ident{Name: "offset"}}},
	}
	c.api = &ast.ApiDecl{Directives: []*ast.Directive{
		{Name: "public"}, {Name: "scope", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "safe"}}}},
	}}
	query := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Entry"}, Field: "count"}}
	if !c.awaitQueryTerminal(query) {
		t.Fatal("a local scalar scope prevented preparation")
	}
	otherScope := &ast.Ident{Name: "blocking"}
	otherScope.SetTypeTag("Other")
	c.api.Directives[1].Args = []*ast.NamedArg{{Value: otherScope}}
	if !c.awaitQueryTerminal(query) {
		t.Fatal("a same-named scope on a different model prevented query preparation")
	}
	c.api.Directives[1].Args = nil
	if c.awaitQueryTerminal(query) {
		t.Fatal("an empty scope must not reach concurrent query preparation")
	}
	for _, sample := range []struct {
		name string
		want bool
	}{
		{"blocking", false},
		{"offset", true},
		{"blockingOffset", false},
		{"malformed", false},
	} {
		c.api.Directives[1].Args = []*ast.NamedArg{{Value: &ast.Ident{Name: sample.name}}}
		if got := c.awaitQueryTerminal(query); got != sample.want {
			t.Errorf("%s: scope preparation = %v, want %v", sample.name, got, sample.want)
		}
	}
}

func TestAwaitReadQueryKeepsPreviousPlanWhenAnOperandIsUnsupported(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	c.nativeFunctions = map[string]bool{"wait": true}
	c.functions = map[string]*ast.FnDecl{"wait": {Name: "wait"}}
	wait := &ast.CallExpr{Func: &ast.Ident{Name: "wait"}}
	previous := &ast.CallExpr{Func: &ast.Ident{Name: "previous"}}
	receiver := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Entry"}, Field: "where"},
		Args: []*ast.NamedArg{
			{Name: "id", Value: &ast.UnaryExpr{Op: "?", Value: wait}},
			{Name: "value", Value: &ast.CallExpr{Func: &ast.Ident{Name: "opaque"}}},
		},
	}
	terminal := &ast.CallExpr{Func: &ast.MemberExpr{Object: receiver, Field: "count"}}
	sites := awaitForwardingSites{nativeCalls: []*ast.CallExpr{previous}}
	if c.recordAwaitQueryBoundary(terminal, &sites) || len(sites.nativeCalls) != 1 || sites.nativeCalls[0] != previous {
		t.Fatalf("unsupported query changed the earlier native suspension plan: %+v", sites.nativeCalls)
	}
}

func TestAwaitQueryOperationCannotPublishUnpreparedReceiver(t *testing.T) {
	defer func() {
		failure, ok := recover().(*InternalCompilerError)
		if !ok || failure.Detail != "await query published before its receiver was prepared" {
			t.Fatalf("unexpected query preparation failure: %v", failure)
		}
	}()
	query := &ast.CallExpr{}
	c := &compiler{awaitPhasePrefix: &awaitPhasePrefix{terminalQuery: query}}
	c.recordAwaitQueryOperation(query, 1)
}

func TestGeneratedAwaitQueryArgumentReadsModelStorage(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
type Summary { count: Int }
fn increase(item: Entry): Int { item.value += 1 return item.value }
fn readAndWrite(left: Entry, right: Entry): Int {
 val (first, second, third) = await {
  Entry.where(id: left.value).count()
  Entry.where(id: left.value).sum(it.value)
  increase(right)
 }
 return first + second + third
}
fn writeAndSignal(signal: Channel<Int>, item: Entry): Int {
 item.value += 1
 val updated = item.value
 signal <- 1
 return updated
}
fn queryAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (first, second) = await { Entry.where(id: left.value).count() writeAndSignal(signal, right) }
 return first * 10 + second
}
fn shiftArgument(value: Int): Int { return value + 2 }
fn computedQueryAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (count, updated) = await { Entry.where(id: shiftArgument(left.value)).count() writeAndSignal(signal, right) }
 return count * 10 + updated
}
fn waitForArgument(value: Int, signal: Channel<Int>): Result<Int> @native
fn suspendedQueryAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (count, updated) = await {
  Entry.where(id: waitForArgument(left.value, signal)?).count()
  writeAndSignal(signal, right)
 }
 return count * 10 + updated
}
fn fusedQueryAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (first, second, changed) = await {
  Entry.where(id: left.value).count()
  Entry.where(id: -left.value).count()
  writeAndSignal(signal, right)
 }
 return first * 100 + second * 10 + changed
}
fn fusedQueryBetweenWrites(item: Entry, signal: Channel<Int>): Int {
 val (before, first, second, after) = await {
  increase(item)
  Entry.where(id: item.value).count()
  Entry.where(id: -item.value).count()
  writeAndSignal(signal, item)
 }
 return before * 1000 + first * 100 + second * 10 + after
}
fn queriesAroundWrite(item: Entry): Int {
 val (first, changed, second) = await {
  Entry.where(id: item.value).count()
  increase(item)
  Entry.where(id: item.value).count()
 }
 return first * 100 + changed * 10 + second
}
fn fusedMixedQueryAndWrite(ctxItem: Entry, signal: Channel<Int>): Float {
 val (first, average, changed) = await {
  Entry.where(id: ctxItem.value).count()
  Entry.where(id: ctxItem.value).avg { it.value }
  writeAndSignal(signal, ctxItem)
 }
 return average
}
fn countThroughFunction(item: Entry): Int {
 return count(Entry, where: it.id == item.value)
}
fn forwardedQueryAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (first, second) = await { countThroughFunction(left) writeAndSignal(signal, right) }
 return first * 10 + second
}
fn typedQueryAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 var result = 0
 await {
  val first: Int = Entry.where(id: left.value).count()
  val second = writeAndSignal(signal, right)
  result = first * 10 + second
 }
 return result
}
fn queryThenAdvance(item: Entry): Int {
 val before = Entry.where(id: item.value).count()
 item.value += 1
 return before
}
fn queryAndResume(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (first, second) = await { queryThenAdvance(left) writeAndSignal(signal, right) }
 return first * 10 + second
}
fn queryAfterIO(item: Entry): Int {
 val before = Entry.where(id: item.value).count()
 return Entry.where(id: item.value).sum(it.value)
}
fn queryTwiceAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (secondRead, result) = await { queryAfterIO(left) writeAndSignal(signal, right) }
 return secondRead * 10 + result
}
fn lookupAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (row, result) = await { find(Entry, left.value) writeAndSignal(signal, right) }
 return row.value * 10 + result
}
fn loadAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (row, result) = await { Entry.load(left.value) writeAndSignal(signal, right) }
 return (row?.value ?: 0) * 10 + result
}
fn aliasAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val query = Entry.where(id: 0)
 val (first, second) = await { query.where(id: left.value).count() writeAndSignal(signal, right) }
 return first * 10 + second
}
fn countAliased(item: Entry): Int {
 val query = Entry.where(id: item.value)
 return query.count()
}
fn aliasThroughFunction(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (first, second) = await { countAliased(left) writeAndSignal(signal, right) }
 return first * 10 + second
}
fn groupAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (grouped, result) = await {
  Entry.where(id: left.value).groupBy { it.value }.select { Summary { count: it.count() } }
   .having { it.count() == left.value && it.count() >= 0 }
  writeAndSignal(signal, right)
 }
 return grouped.size * 10 + result
}
fn prepareBuilder(item: Entry): Int {
 val query = Entry.where(id: item.value)
 return 3
}
fn prepareAndWrite(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (first, second) = await { prepareBuilder(left) writeAndSignal(signal, right) }
 return first * 10 + second
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}, "Summary": {"count": 1}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("LUXO_TRANSACTION_RACE") == "1" {
		t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -race")
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), `package generated

import (
 "context"
 "fmt"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux"
 "github.com/light-speak/luxo/pkg/lux/pg"
 "github.com/light-speak/luxo/pkg/lux/selection"
)

type Entry struct { Value int64 }
type Summary struct { Count int64 }
type App struct {
 Entry *queryClient
 loaders queryLoaders
 Resolver queryArgumentResolver
}
type queryArgumentResolver struct {}
func (queryArgumentResolver) WaitForArgument(ctx context.Context, value int64, signal chan int64) (int64, error) {
 select {
 case <-signal:
  return value, nil
 case <-ctx.Done():
  return 0, ctx.Err()
 }
}
type queryLoaders struct { ExtendEntry *queryClient }
type queryClient struct {
 release chan int64
 onWhere func(int64)
 batches int
}
type query struct { value int64; client *queryClient }
type field struct {}
type numericCondition int64
var EntryWhere struct { Id field }

func (field) Eq(value int64) numericCondition { return numericCondition(value) }
func (v numericCondition) ToSQL(int) (string, []any) { return "", []any{int64(v)} }
func (c *queryClient) Where(values ...numericCondition) *query {
 var value int64
 if len(values) != 0 { value = int64(values[0]) }
 if c.onWhere != nil && len(values) != 0 {
  c.onWhere(value)
 }
 return &query{value, c}
}
func (q *query) Where(value numericCondition) *query { return &query{int64(value), q.client} }
func (q *query) Count(ctx context.Context) (int64, error) {
 if q.client.release != nil {
  select {
  case <-q.client.release:
  case <-ctx.Done(): return 0, ctx.Err()
  }
 }
 return q.value, nil
}
func (q *query) AggregateBatch(ctx context.Context, specs ...lux.AggregateSpec) ([]int64, error) {
 q.client.batches++
 base, err := q.Count(ctx)
 if err != nil { return nil, err }
 result := make([]int64, len(specs))
 for i, spec := range specs {
  result[i] = base
  if len(spec.Conditions) != 0 {
   _, args := spec.Conditions[0].ToSQL(1)
   result[i] = args[0].(int64)
  }
 }
 return result, nil
}
func (q *query) AggregateBatchTo(ctx context.Context, targets []pg.AggregateDestination, specs ...lux.AggregateSpec) error {
 values, err := q.AggregateBatch(ctx, specs...)
 if err != nil { return err }
 for i, target := range targets {
  if target.Int != nil { *target.Int = values[i] }
  if target.Float != nil { *target.Float = float64(values[i]) + 0.5 }
 }
 return nil
}
func (q *query) Avg(ctx context.Context, _ string) (float64, error) {
 value, err := q.Count(ctx)
 return float64(value) + 0.5, err
}
func (q *query) Sum(context.Context, string) (int64, error) { return q.value, nil }
func (q *query) Select(columns ...string) *query {
 if len(columns)!=2 || columns[0]!="\"value\"" || columns[1]!="\"id\"" {panic(fmt.Sprintf("unexpected await selection: %v",columns))}
 return q
}
func (q *query) FirstRequired(ctx context.Context) (*Entry, error) {
 value, err := q.Count(ctx)
 return &Entry{Value: value}, err
}
func (c *queryClient) Load(ctx context.Context, key int64, _ []*selection.Field) (*Entry, error) {
 return c.Where(numericCondition(key)).FirstRequired(ctx)
}
func (q *query) GroupBy(ctx context.Context, _ []string, _ []lux.GroupAgg, _ func(pg.Rows) (Summary, error), having ...lux.Condition) ([]Summary, error) {
 value, err := q.Count(ctx)
 if err != nil {
  return nil, err
 }
 _, args := having[0].ToSQL(1)
 if args[0] != value {
  return nil, fmt.Errorf("HAVING argument = %v, want %d", args[0], value)
 }
 return make([]Summary, value), nil
}

func TestQueryArgumentReadsModelStorage(t *testing.T) {
 app := &App{Entry: &queryClient{}}
 distinct := &Entry{Value: 3}
 other := &Entry{Value: 10}
 if got, err := app.readAndWrite(t.Context(), distinct, other); err != nil || got != 17 || distinct.Value != 3 || other.Value != 11 {
  t.Fatalf("distinct result = %d, %v; fields %d, %d", got, err, distinct.Value, other.Value)
 }
 var violations int
 for range 64 {
  item := &Entry{Value: 3}
  got, err := app.readAndWrite(t.Context(), item, item)
  if err != nil || item.Value != 4 {
   t.Fatalf("aliased result = %d, %v; field %d", got, err, item.Value)
  }
  if got != 10 { violations++ }
 }
 if violations > 0 { t.Fatalf("%d query arguments observed the later write", violations) }
}

func TestQueryPreparationDoesNotWaitForQueryCompletion(t *testing.T) {
 for _, sample := range []struct {
  name string
  run func(*App, context.Context, *Entry, *Entry, chan int64) (int64, error)
  final int64
 }{
  {"terminal", (*App).queryAndWrite, 4},
  {"through a function", (*App).forwardedQueryAndWrite, 4},
  {"typed binding", (*App).typedQueryAndWrite, 4},
  {"resumed memory", (*App).queryAndResume, 5},
  {"lookup", (*App).lookupAndWrite, 4},
  {"load", (*App).loadAndWrite, 4},
  {"query builder alias", (*App).aliasAndWrite, 4},
  {"query builder alias through a function", (*App).aliasThroughFunction, 4},
  {"grouped query with HAVING", (*App).groupAndWrite, 4},
  {"nonblocking builder preparation", (*App).prepareAndWrite, 4},
 } {
  t.Run(sample.name, func(t *testing.T) {
   for range 64 {
    release := make(chan int64, 1)
    var prepared int64
    client := &queryClient{release: release}
    if sample.name == "nonblocking builder preparation" {
     client.onWhere = func(value int64) { prepared = value }
    }
    app := &App{Entry: client, loaders: queryLoaders{ExtendEntry: client}}
    item := &Entry{Value: 3}
    ctx, cancel := context.WithTimeout(t.Context(), time.Second)
    got, err := sample.run(app, ctx, item, item, release)
    cancel()
    if err != nil || got != 34 || item.Value != sample.final {
     t.Fatalf("query and writer = %d, %v; field %d", got, err, item.Value)
    }
    if client.onWhere != nil && prepared != 3 {
     t.Fatalf("builder used %d, want the pre-write value 3", prepared)
    }
   }
  })
 }
}

func TestQueryPreparesLocalCalculationBeforeWriting(t *testing.T) {
 for range 64 {
  release := make(chan int64, 1)
  app := &App{Entry: &queryClient{release: release}}
  item := &Entry{Value: 3}
  ctx, cancel := context.WithTimeout(t.Context(), time.Second)
  got, err := app.computedQueryAndWrite(ctx, item, item, release)
  cancel()
  if err != nil || got != 54 || item.Value != 4 {
   t.Fatalf("computed query and writer = %d, %v; field %d", got, err, item.Value)
  }
 }
}

func TestQueryArgumentNativeWaitDoesNotHoldModelStorage(t *testing.T) {
 for range 64 {
  signal := make(chan int64)
  app := &App{Entry: &queryClient{}}
  item := &Entry{Value: 3}
  ctx, cancel := context.WithTimeout(t.Context(), time.Second)
  got, err := app.suspendedQueryAndWrite(ctx, item, item, signal)
  cancel()
  if err != nil || got != 34 || item.Value != 4 {
   t.Fatalf("suspended query and writer = %d, %v; field %d", got, err, item.Value)
  }
 }
}

func TestAggregateBatchPreparesEveryPredicateBeforePublishing(t *testing.T) {
 for _, aliased := range []bool{true, false} {
  release := make(chan int64, 1)
  client := &queryClient{release: release}
  app := &App{Entry: client}
  left := &Entry{Value: 3}
  right := &Entry{Value: 3}
  if aliased { right = left }
  ctx, cancel := context.WithTimeout(t.Context(), time.Second)
  result, err := app.fusedQueryAndWrite(ctx, left, right, release)
  cancel()
  if err != nil || result != 274 || right.Value != 4 || client.batches != 1 {
   t.Fatalf("aliased=%v: result=%d err=%v updated=%d batches=%d", aliased, result, err, right.Value, client.batches)
  }
 }
}

func TestAggregateBatchPreparesCheckedOperandsAfterPrerequisites(t *testing.T) {
 release := make(chan int64, 1)
 client := &queryClient{release: release}
 app := &App{Entry: client}
 item := &Entry{Value: 3}
 ctx, cancel := context.WithTimeout(t.Context(), time.Second)
 defer cancel()
 result, err := app.fusedQueryBetweenWrites(ctx, item, release)
 if err != nil || result != 4365 || item.Value != 5 || client.batches != 1 {
  t.Fatalf("result=%d err=%v updated=%d batches=%d", result, err, item.Value, client.batches)
 }
}

func TestQueryBatchDoesNotFuseAcrossAnInterveningWrite(t *testing.T) {
 client := &queryClient{}
 app := &App{Entry: client}
 item := &Entry{Value: 3}
 ctx, cancel := context.WithTimeout(t.Context(), time.Second)
 defer cancel()
 result, err := app.queriesAroundWrite(ctx, item)
 if err != nil || result != 344 || item.Value != 4 || client.batches != 0 {
  t.Fatalf("result=%d err=%v updated=%d batches=%d", result, err, item.Value, client.batches)
 }
}

func TestMixedAggregateBatchPreservesTypedResults(t *testing.T) {
 release := make(chan int64, 1)
 client := &queryClient{release: release}
 app := &App{Entry: client}
 item := &Entry{Value: 3}
 ctx, cancel := context.WithTimeout(t.Context(), time.Second)
 defer cancel()
 result, err := app.fusedMixedQueryAndWrite(ctx, item, release)
 if err != nil || result != 3.5 || item.Value != 4 || client.batches != 1 {
  t.Fatalf("result=%v err=%v updated=%d batches=%d", result, err, item.Value, client.batches)
 }
}

func TestQueryResumesBeforePreparingASecondQuery(t *testing.T) {
 for range 64 {
  release := make(chan int64, 1)
  app := &App{Entry: &queryClient{release: release}}
  item := &Entry{Value: 3}
  ctx, cancel := context.WithTimeout(t.Context(), time.Second)
  got, err := app.queryTwiceAndWrite(ctx, item, item, release)
  cancel()
  if err != nil || got != 44 || item.Value != 4 {
   t.Fatalf("second query and writer = %d, %v; field %d", got, err, item.Value)
  }
 }
}
`)
}

func TestFlattenChainPreservesLongQueryOrder(t *testing.T) {
	model := &ast.Ident{Name: "Entry"}
	key := &ast.NamedArg{Value: &ast.Ident{Name: "id"}}
	find := &ast.CallExpr{Func: &ast.Ident{Name: "find"}, Args: []*ast.NamedArg{{Value: model}, key}}
	var outer ast.Expr = find
	var calls [12]*ast.CallExpr
	for i := range calls {
		member := &ast.MemberExpr{Object: outer, Field: fmt.Sprintf("modifier%d", i)}
		argument := &ast.NamedArg{Value: &ast.Ident{Name: "operand"}}
		call := &ast.CallExpr{Func: member, Args: []*ast.NamedArg{argument}}
		calls[i], outer = call, call
	}

	links := flattenChain(outer)
	if len(links) != len(calls)+2 || links[0].expr != model {
		t.Fatalf("invalid query root: %+v", links)
	}
	root := links[1]
	if root.method != "find" || root.expr != find || len(root.args) != 1 || root.args[0] != key {
		t.Fatalf("invalid function-style query: %+v", root)
	}
	for i, call := range calls {
		link := links[i+2]
		if link.method != call.Func.(*ast.MemberExpr).Field || link.expr != call || link.args[0] != call.Args[0] {
			t.Fatalf("modifier %d changed: %+v", i, link)
		}
	}
}

func TestAwaitQueryPreparesProvenOperandsOnly(t *testing.T) {
	const models = `enum Stage { Pending Active }
model Entry @noTime { id: Int @id value: Int stage: Stage }
fn normalize(value: String): String { return value }
fn currentStage(): Stage? { return Stage.Active }
`
	checkCall := func(t *testing.T, definition string) *ast.CallExpr {
		t.Helper()
		input := analyzePermissionFixture(t, models+definition)
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		functions := input.Files[0].Functions
		statements := functions[len(functions)-1].Body.Stmts
		return statements[len(statements)-1].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	}
	cases := []struct {
		name       string
		parameters string
		expression string
		prepare    bool
	}{
		{"nullable enum", "stage: Stage?", "Entry.count(where: it.stage == stage)", true},
		{"nullable call", "", "Entry.count(where: it.stage == currentStage())", false},
		{"elvis value", "value: Int?", "Entry.count(where: it.id == (value ?: 1))", false},
		{"elvis item", "value: Int?", "Entry.count(where: it.id in [value ?: 1])", false},
		{"elvis list", "ids: [Int]?", "Entry.count(where: it.id in (ids ?: [1]))", false},
	}
	for _, sample := range cases {
		t.Run(sample.name, func(t *testing.T) {
			call := checkCall(t, "fn check("+sample.parameters+"): Int { return "+sample.expression+" }")
			c := newCompiler(makeModels("Entry"))
			c.enums = map[string]bool{"Stage": true}
			if c.awaitQueryTerminal(call) != sample.prepare {
				t.Fatalf("query preparation decision differs for %s", sample.expression)
			}
		})
	}
	t.Run("alias find modifiers", func(t *testing.T) {
		call := checkCall(t, `fn check(): [Entry] {
 val initial = Entry.where(id: 1)
 return initial.findMany(where: it.value == 2)
}`)
		c := newCompiler(makeModels("Entry"))
		alias, write := c.awaitQueryAliasAccess(call)
		if alias == nil || alias.Name != "initial" || !write {
			t.Fatalf("find with a condition must write to the query alias: %v, %v", alias, write)
		}
	})
	t.Run("call value is not an alias", func(t *testing.T) {
		call := checkCall(t, `fn check(): Boolean {
 return normalize("word").contains("or")
}`)
		c := newCompiler(makeModels("Entry"))
		alias, write := c.awaitQueryAliasAccess(call)
		if alias != nil || write {
			t.Fatalf("string result is not a query alias: %v, %v", alias, write)
		}
	})
}

func TestQueryAliasCapturesEarlierModifierBeforeArgumentEffects(t *testing.T) {
	for _, sample := range []struct{ expression, earlier string }{
		{"q.limit(marker.id).offset(advance(marker)).count()", ".Limit(int(marker.Id))"},
		{"q.where(id > marker.id).limit(advance(marker)).count()", ".Where(ItemWhere.Id.Gt(marker.Id))"},
		{"q.offset(marker.id).limit(advance(marker)).first()", ".Offset(int(marker.Id))"},
		{"q.findMany(limit: marker.id, offset: advance(marker))", ".Limit(int(marker.Id))"},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			code := compileQueryTerminalFixture(t, `
fn advance(marker: Item): Int { marker.id = 99 return 1 }
api probe(): Int {
  val marker = Item { id: 1 }
  val q = Item.where()
  val result = `+sample.expression+`
  return marker.id
}`)
			before, call := strings.Index(code, sample.earlier), strings.Index(code, "app.advance(")
			if before < 0 || call < before || strings.Count(code, "app.advance(") != 1 {
				t.Fatalf("expected %s before a single call to advance:\n%s", sample.earlier, code)
			}
		})
	}
}

func TestGeneratedFindAliasPreservesWindowAndIsolatesColumns(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int other: Int }
fn syncFind(): Int {
 val q = Entry.where()
 val found = q.findMany(where: it.value > 0, order: id.desc, limit: 2, offset: 1)
 val read = q.all()
 return found.sumOf { it.value } + read.sumOf { it.other } + q.update(value: 9)
}
fn awaitFind(): Int {
 val q = Entry.where()
 val (found, read) = await {
  q.findMany(where: it.value > 0, order: id.desc, limit: 2, offset: 1)
  q.all()
 }
 return found.sumOf { it.value } + read.sumOf { it.other } + q.update(value: 9)
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2, "other": 3}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), `package generated

import (
 "context"
 "fmt"
 "slices"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
)

type App struct { Entry *entryClient }
type Entry struct { Id, Value, Other int64 }
type entryClient struct{}
type entryQuery struct {
 filters []lux.Condition
 order, columns []string
 limit, offset int
}

var EntryWhere = struct { Value lux.IntField }{lux.NewIntField("value")}
func (*entryClient) Where(filters ...lux.Condition) *entryQuery { return &entryQuery{filters: filters} }
func (q *entryQuery) Where(filters ...lux.Condition) *entryQuery { q.filters = append(q.filters, filters...); return q }
func (q *entryQuery) OrderBy(order ...string) *entryQuery { q.order = append(q.order, order...); return q }
func (q *entryQuery) Limit(limit int) *entryQuery { q.limit = limit; return q }
func (q *entryQuery) Offset(offset int) *entryQuery { q.offset = offset; return q }
func (q *entryQuery) Select(columns ...string) *entryQuery { q.columns = columns; return q }

func (q *entryQuery) checkWindow() error {
 sql, args := lux.BuildSelectSQL("entries", []string{"id"}, q.filters, q.order, q.limit, q.offset)
 if sql != "SELECT id FROM entries WHERE value > $1 ORDER BY \"id\" DESC LIMIT $2 OFFSET $3" ||
  fmt.Sprint(args) != "[0 2 1]" {
  return fmt.Errorf("window = %s %v", sql, args)
 }
 return nil
}

func (q *entryQuery) All(context.Context) ([]*Entry, error) {
 if err := q.checkWindow(); err != nil { return nil, err }
 if len(q.columns) != 2 || !slices.Contains(q.columns, "\"id\"") {
  return nil, fmt.Errorf("unexpected projection %v", q.columns)
 }
 switch {
 case slices.Contains(q.columns, "\"value\""):
  return []*Entry{{Id: 7, Value: 11}}, nil
 case slices.Contains(q.columns, "\"other\""):
  return []*Entry{{Id: 7, Other: 13}}, nil
 default:
  return nil, fmt.Errorf("unexpected projection %v", q.columns)
 }
}

func (q *entryQuery) updatePrepared(context.Context, ...lux.SetField) (int64, error) {
 if err := q.checkWindow(); err != nil { return 0, err }
 if len(q.columns) != 0 { return 0, fmt.Errorf("read columns escaped to the write: %v", q.columns) }
 return 1, nil
}

func TestFindAliasWindow(t *testing.T) {
 for _, sample := range []struct {
  name string
  run func(*App, context.Context) (int64,error)
 }{{"sync", (*App).syncFind}, {"await", (*App).awaitFind}} {
  t.Run(sample.name, func(t *testing.T) {
   app := &App{Entry: &entryClient{}}
   if got, err := sample.run(app, t.Context()); err != nil || got != 25 {
    t.Fatalf("result = %d, error = %v; want both projections and one bounded write", got, err)
   }
  })
 }
}
`)
}
