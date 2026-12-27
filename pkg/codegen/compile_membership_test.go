package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestWhenMembershipChecksEffectsOfList(t *testing.T) {
	pattern := &ast.BinaryExpr{Op: "in", Right: &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "value"}}}}
	if expressionMayHaveEffects(pattern) {
		t.Fatal("a membership pattern with an unchanged local has no effects")
	}
	pattern.Right = &ast.CallExpr{Func: &ast.Ident{Name: "readValues"}}
	if !expressionMayHaveEffects(pattern) {
		t.Fatal("a membership pattern may call a list-producing function")
	}
}

// Exercise the lowerer directly. Normal scope analysis now annotates these
// expressions before code generation, including empty list literals.
func TestMembershipWithoutExpressionMetadata(t *testing.T) {
	decimal := &ast.TypeRef{Name: "Decimal"}
	fields := []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}, {Name: "amount", Type: decimal}}
	call := func(name string) *ast.CallExpr { return &ast.CallExpr{Func: &ast.Ident{Name: name}} }
	query := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Balance"}, Field: "find"}}
	for _, tc := range []struct {
		name string
		expr ast.Expr
	}{
		{"function", call("amount")},
		{"model field", &ast.MemberExpr{Object: query, Field: "amount"}},
		{"object field", &ast.MemberExpr{Object: call("box"), Field: "amount"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCompiler(map[string]*ast.ModelDecl{"Balance": {Name: "Balance", Fields: fields}})
			c.generator.typeDeclarations = map[string]*ast.TypeDecl{"Box": {Name: "Box", Fields: fields}}
			c.functions = map[string]*ast.FnDecl{
				"amount": {ReturnType: decimal},
				"box":    {ReturnType: &ast.TypeRef{Name: "Box"}},
			}
			list := &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "first"}, &ast.Ident{Name: "second"}}}
			result := c.compileValueMembership(tc.expr, "readAmount()", list, false)
			setup := compilerOut(c)
			if strings.Count(result, ".Equal(") != 2 || !strings.Contains(result, " || ") ||
				strings.Count(setup, "readAmount()") != 1 || strings.Count(setup, "first") != 1 || strings.Count(setup, "second") != 1 ||
				strings.Index(setup, "readAmount()") > strings.Index(setup, "first") || strings.Index(setup, "second") < strings.Index(setup, "first") {
				t.Fatalf("expected eager, ordered decimal comparisons: %s%s", setup, result)
			}
		})
	}
}

func TestMembershipWithoutElementMetadata(t *testing.T) {
	element := &ast.Ident{Name: "untyped"}
	empty := newCompiler(nil)
	result := empty.compileValueMembership(element, "next()", &ast.ListExpr{}, false)
	if result != "false" || strings.Count(compilerOut(empty), "next()") != 1 || !strings.Contains(compilerOut(empty), "_ = ") {
		t.Fatalf("empty membership must still evaluate its subject once: %s%s", compilerOut(empty), result)
	}
	for _, values := range []ast.Expr{
		&ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "stamp"}}},
		&ast.Ident{Name: "stamps"},
	} {
		c := newCompiler(nil)
		c.vars["stamp"] = valType{name: "DateTime"}
		c.vars["stamps"] = valType{name: "DateTime", isList: true}
		result := c.compileValueMembership(element, "current", values, false)
		if code := compilerOut(c) + result; !strings.Contains(code, ".Equal(") || strings.Contains(code, " == ") {
			t.Fatalf("collection should supply the time comparison type: %s", code)
		}
	}
}

func TestWhereEmptyMembershipUsesDeclaredColumnType(t *testing.T) {
	model := &ast.ModelDecl{
		Name:   "Record",
		Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
	}
	c := newCompiler(map[string]*ast.ModelDecl{model.Name: model})
	predicate := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
		Op:    "in",
		Right: &ast.ListExpr{},
	}
	if got := c.compileWhereArg(model.Name, predicate); got != "RecordWhere.Id.In([]int64{}...)" {
		t.Fatalf("untyped empty membership = %q", got)
	}
}

func TestGeneratedValueMembership(t *testing.T) {
	runGeneratedFixture(t, `
model Counter @noTime { id: Int @id value: Int }
fn containsInt(value: Int, values: [Int]): Boolean { return value in values }
fn containsTime(value: DateTime, values: [DateTime]): Boolean { return value in values }
fn containsDecimal(value: Decimal, values: [Decimal]): Boolean { return value in values }
fn inRange(value: Int, low: Int, high: Int): Boolean { return value in low..high }
fn chooseRange(value: Int, low: Int, high: Int): Int {
 return when (value) { in low..high -> 7 else -> 0 }
}
fn literalRange(): Int { return when (5) { in 1..10 -> 7 else -> 0 } }
fn membershipGuard(value: Int, values: [Int]): Int {
 return when { value in values -> 7 else -> 0 }
}
fn membershipBooleanPattern(flag: Boolean, value: Int, values: [Int]): Int {
 return when (flag) { value in values -> 7 else -> 0 }
}
fn membershipStatement(value: Int, values: [Int]): Int {
 var result = 0
 when (value) {
  in values -> { result = 7 }
  else -> { result = 9 }
 }
 return result
}
fn membershipYield(values: [Int]): Int? {
 return for item in [3, 4, 5] {
  when (item) {
   in values -> yield item
   else -> null
  }
 }
}
fn needle(counter: Counter): Int { counter.value = 2 return 5 }
fn lower(counter: Counter): Int { counter.value *= 10 return 6 }
fn upper(counter: Counter): Int { counter.value += 7 return 9 }
fn checkedOrder(counter: Counter): Boolean { return needle(counter) in lower(counter)..upper(counter) }
fn emptyMembership(counter: Counter): Boolean { return needle(counter) in [] }
fn membershipShortCircuit(enabled: Boolean, counter: Counter): Boolean {
 return enabled && (needle(counter) in [5])
}
`, `package generated

import (
 "math"
 "testing"
 "time"

 "github.com/shopspring/decimal"
)

func TestMembershipValues(t *testing.T) {
 app := &App{}
 ctx := t.Context()
 for _, sample := range []struct {
  value int64
  values []int64
  want bool
 }{
  {5, []int64{1,2,3}, false},
  {2, []int64{1,2,3}, true},
  {2, nil, false},
 } {
  got, err := app.containsInt(ctx, sample.value, sample.values)
  if err != nil || got != sample.want {
   t.Fatalf("%d in %v = %v, %v", sample.value, sample.values, got, err)
  }
 }
 instant := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
 local := instant.In(time.FixedZone("plus-one", 3600))
 if got, err := app.containsTime(ctx, instant, []time.Time{local}); err != nil || !got {
  t.Fatalf("same DateTime in another location = %v, %v", got, err)
 }
 amount, equivalent := decimal.RequireFromString("1.00"), decimal.RequireFromString("1")
 if got, err := app.containsDecimal(ctx, amount, []decimal.Decimal{equivalent}); err != nil || !got {
  t.Fatalf("same Decimal with another exponent = %v, %v", got, err)
 }
 for _, sample := range []struct { value, low, high int64; want bool }{
  {math.MaxInt64, math.MinInt64, math.MaxInt64, true},
  {math.MinInt64, math.MinInt64, math.MaxInt64, true},
  {5, 5, 5, true},
  {5, 1, 4, false},
  {5, 7, 3, false},
 } {
  got, err := app.inRange(ctx, sample.value, sample.low, sample.high)
  if err != nil || got != sample.want { t.Fatalf("range %+v = %v, %v", sample, got, err) }
  pattern, err := app.chooseRange(ctx, sample.value, sample.low, sample.high)
  if err != nil || (pattern == 7) != sample.want { t.Fatalf("pattern %+v = %d, %v", sample, pattern, err) }
 }
 counter := &Counter{}
 if got, err := app.checkedOrder(ctx, counter); err != nil || got || counter.Value != 27 {
  t.Fatalf("membership evaluation order = %v, %v, counter %d", got, err, counter.Value)
 }
 if got, err := app.emptyMembership(ctx, counter); err != nil || got || counter.Value != 2 {
  t.Fatalf("empty membership = %v, %v, counter %d", got, err, counter.Value)
 }
 if got, err := app.literalRange(ctx); err != nil || got != 7 {
  t.Fatalf("literal range pattern = %d, %v", got, err)
 }
 if got, err := app.membershipGuard(ctx, 5, []int64{5}); err != nil || got != 7 {
  t.Fatalf("membership condition = %d, %v", got, err)
 }
 if got, err := app.membershipBooleanPattern(ctx, false, 5, []int64{6}); err != nil || got != 7 {
  t.Fatalf("membership Boolean pattern = %d, %v", got, err)
 }
 if got, err := app.membershipStatement(ctx, 4, []int64{4,5}); err != nil || got != 7 {
  t.Fatalf("membership when statement = %d, %v", got, err)
 }
 if got, err := app.membershipStatement(ctx, 3, []int64{4,5}); err != nil || got != 9 {
  t.Fatalf("membership when statement else = %d, %v", got, err)
 }
 if got, err := app.membershipYield(ctx, []int64{4,5}); err != nil || got == nil || *got != 4 {
  t.Fatalf("membership when yield = %v, %v", got, err)
 }
 if got, err := app.membershipYield(ctx, nil); err != nil || got != nil {
  t.Fatalf("membership when yield without a match = %v, %v", got, err)
 }
 counter.Value = 0
 if got, err := app.membershipShortCircuit(ctx, false, counter); err != nil || got || counter.Value != 0 {
  t.Fatalf("skipped membership = %v, %v, counter %d", got, err, counter.Value)
 }
 if got, err := app.membershipShortCircuit(ctx, true, counter); err != nil || !got || counter.Value != 2 {
  t.Fatalf("executed membership = %v, %v, counter %d", got, err, counter.Value)
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Counter": {"id": 1, "value": 2}}})
}

func TestGeneratedWhereMembership(t *testing.T) {
	runGeneratedFixture(t, `
enum State { OPEN CLOSED }
type AmountBox { label: String amount: Decimal }
model Balance @noTime { id: Int @id amount: Decimal }
model Probe @noTime {
 id: Int @id
 points: Int
 title: String
 ratio: Float
 flag: Boolean
 stamp: DateTime
 key: UUID
 amount: Decimal
 state: State
 optional: Int?
 scope eligible = where(points >= 6)
 scope listed = where(points in [6, 9])
 scope none = where(points in [])
 scope opened = where(state in [State.OPEN])
 scope ordinary = where(flag: once() in [1])
 scope sameAmount = where(flag: amountFor(2) in [amountFor(3)])
 scope sameAmountField = where(flag: Balance.find(id: 1).amount in [Balance.find(id: 2).amount])
 scope sameBoxAmount = where(flag: boxedAmount(2).amount in [boxedAmount(3).amount])
 scope scalarEmpty = where(flag: once() in [])
 scope literalInList = where(flag: 4 in [3, 4])
 scope literalInCall = where(flag: 4 in selectedPoints())
}
fn once(): Int { return 1 }
fn amountFor(id: Int): Decimal { return Probe.find(id: id).amount }
fn boxedAmount(id: Int): AmountBox { return AmountBox { label: "value" amount: amountFor(id) } }
fn boundedByCount(value: Int): Boolean { return value in 0..Probe.count() }
api byRange(low: Int, high: Int): [Probe] { return Probe.where { it.points in low..high }.orderBy(id.asc).all() }
api byInt(values: [Int]): [Probe] { return Probe.where { it.points in values }.orderBy(id.asc).all() }
api byText(values: [String]): [Probe] { return Probe.where { it.title in values }.orderBy(id.asc).all() }
api byFloat(values: [Float]): [Probe] { return Probe.where { it.ratio in values }.orderBy(id.asc).all() }
api byBool(values: [Boolean]): [Probe] { return Probe.where { it.flag in values }.orderBy(id.asc).all() }
api byTime(values: [DateTime]): [Probe] { return Probe.where { it.stamp in values }.orderBy(id.asc).all() }
api byUUID(values: [UUID]): [Probe] { return Probe.where { it.key in values }.orderBy(id.asc).all() }
api byDecimal(values: [Decimal]): [Probe] { return Probe.where { it.amount in values }.orderBy(id.asc).all() }
api byEnum(values: [State]): [Probe] { return Probe.where { it.state in values }.orderBy(id.asc).all() }
api byEmpty(): [Probe] { return Probe.where { it.points in [] }.all() }
api byLiteral(): [Probe] { return Probe.where { it.points in [4, 6] }.orderBy(id.asc).all() }
api byNullable(): [Probe] { return Probe.where { it.optional in [4] }.orderBy(id.asc).all() }
api byEnumLiteral(): [Probe] { return Probe.where { it.state in [State.OPEN] }.orderBy(id.asc).all() }
fn selectedPoints(): [Int] { return [4, 6] }
api byFunction(): [Probe] { return Probe.where { row -> row.points in selectedPoints() && row.id > 0 }.orderBy(id.asc).all() }
api bySameName(points: [Int]): [Probe] { return Probe.where { it.points in points }.orderBy(id.asc).all() }
api bySameNameNamed(points: [Int]): [Probe] { return Probe.where { row -> row.points in points }.orderBy(id.asc).all() }
api bySameNameShorthand(points: [Int]): [Probe] { return Probe.where(points in points).orderBy(id.asc).all() }
api bySameNameFiltered(points: [Int]): [Probe] { return Probe.where { it.points in points.filter { it > 4 } }.orderBy(id.asc).all() }
api filterLoaded(values: [Int]): [Probe] { return Probe.where { it.points in values }.orderBy(id.asc).all().filter { it.points > 4 } }
api mapLoaded(values: [Int]): [Int] { return Probe.where { it.points in values }.orderBy(id.asc).all().map { it.id } }
api byFind(points: [Int]): [Probe] { return Probe.find(where: it.points in points, order: id.asc) }
api byFindFunction(points: [Int]): [Probe] { return find(Probe, where: it.points in points, order: id.asc) }
api byFindMany(points: [Int]): [Probe] { return Probe.findMany(where: it.points in points, order: id.asc) }
api byContains(title: String): [Probe] { return Probe.where { it.title.contains(title) }.orderBy(id.asc).all() }
api byStarts(title: String): [Probe] { return Probe.where { row -> row.title.startsWith(title) }.orderBy(id.asc).all() }
api byEnds(title: String): [Probe] { return Probe.where(it.title.endsWith(title)).orderBy(id.asc).all() }
api byBareContains(title: String): [Probe] { return Probe.where(title.contains(title)).orderBy(id.asc).all() }
api byFindContains(title: String): [Probe] { return Probe.find(where: it.title.contains(title), order: id.asc) }
api byFindWindow(points: [Int], skip: Int): [Probe] { return Probe.find(where: it.points in points, order: id.desc, limit: 1, offset: skip) }
api byScopedFind(points: [Int]): [Probe] @scope(eligible) { return Probe.find(where: it.points in points, order: id.asc) }
api byScopedList(): [Probe] @scope(listed) { return Probe.orderBy(id.asc).all() }
api byScopedEmpty(): [Probe] @scope(none) { return Probe.orderBy(id.asc).all() }
api byScopedEnum(): [Probe] @scope(opened) { return Probe.orderBy(id.asc).all() }
api byScopedOrdinaryValue(): [Probe] @scope(ordinary) { return Probe.orderBy(id.asc).all() }
api byScopedDecimalValue(): [Probe] @scope(sameAmount) { return Probe.orderBy(id.asc).all() }
api byScopedDecimalField(): [Probe] @scope(sameAmountField) { return Probe.orderBy(id.asc).all() }
api byScopedBoxAmount(): [Probe] @scope(sameBoxAmount) { return Probe.orderBy(id.asc).all() }
api byScopedScalarEmpty(): [Probe] @scope(scalarEmpty) { return Probe.orderBy(id.asc).all() }
api byScopedLiteralList(): [Probe] @scope(literalInList) { return Probe.orderBy(id.asc).all() }
api byScopedLiteralCall(): [Probe] @scope(literalInCall) { return Probe.orderBy(id.asc).all() }
api byGroupedLeft(): [Probe] { return Probe.where { (it.id == 1 || it.id == 2) && it.points > 5 }.orderBy(id.asc).all() }
api byGroupedRight(): [Probe] { return Probe.where { it.points > 5 && (it.id == 1 || it.id == 2) }.orderBy(id.asc).all() }
api byGroupedNegation(): [Probe] { return Probe.where { !(it.id == 1 || it.id == 2) }.orderBy(id.asc).all() }
api byComputedBound(low: Int, high: Int): [Probe] { return Probe.where { it.points == (low + high) * 2 }.orderBy(id.asc).all() }

api updateMatching(points: [Int]): Int { return Probe.updateMany(where: it.points in points && it.id > 100, title: "changed") }
api deleteMatching(points: [Int]): Int { return Probe.deleteMany(where: it.points in points && it.id > 100) }
`, membershipAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Probe":     {"id": 1, "points": 2, "title": 3, "ratio": 4, "flag": 5, "stamp": 6, "key": 7, "amount": 8, "state": 9, "optional": 10},
		"Balance":   {"id": 1, "amount": 2},
		"AmountBox": {"label": 1, "amount": 2},
	}})
}

const membershipAssertions = `package generated
import("bytes";"encoding/json";"fmt";"net/http/httptest";"os";"testing"
"github.com/light-speak/luxo/internal/testutil"
"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec";"github.com/light-speak/luxo/pkg/lux/pg"
"github.com/testcontainers/testcontainers-go";"github.com/testcontainers/testcontainers-go/modules/postgres")
func TestMembershipHTTP(t *testing.T){
 connection:=os.Getenv("LUXO_TEST_DATABASE_URL")
 if connection==""{
  container,err:=postgres.Run(t.Context(),testutil.PostgresImage(),postgres.WithDatabase("luxo_test"),postgres.WithUsername("test"),postgres.WithPassword("test"),postgres.BasicWaitStrategies())
  testcontainers.CleanupContainer(t,container);if err!=nil{t.Fatal(err)}
  connection,err=container.ConnectionString(t.Context(),"sslmode=disable");if err!=nil{t.Fatal(err)}
 }
 db,err:=pg.NewDB(t.Context(),connection);if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE probes(id bigint PRIMARY KEY,points bigint,title text,ratio double precision,flag boolean,stamp timestamptz,key uuid,amount numeric,state text,optional bigint); INSERT INTO probes VALUES(1,4,'你好',1.25,true,'2026-09-24T01:02:03.123456Z','531f2d00-20e5-47f2-b874-22b6fc76328b',12345678901234567890.123456789,'OPEN',4),(2,9,'other',2.5,false,'2026-09-25T01:02:03Z','00000000-0000-0000-0000-000000000000',2.00,'CLOSED',NULL),(3,6,'other',2.5,false,'2026-09-25T01:02:03Z','00000000-0000-0000-0000-000000000000',2,'CLOSED',NULL)");err!=nil{t.Fatal(err)}
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE balances(id bigint PRIMARY KEY, amount numeric); INSERT INTO balances VALUES (1,2.00),(2,2)");err!=nil{t.Fatal(err)}
 router:=api.NewRouter();if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 app:=NewFromDB(db)
 if err:=RegisterHandlers(router,app);err!=nil{t.Fatal(err)}
 if got,err:=app.boundedByCount(t.Context(),3);err!=nil||!got{t.Fatalf("database bound = %v, %v",got,err)}
 for _,binary:=range []bool{false,true}{
  for _,sample:=range []struct{name string;params map[string]any;ids []int64}{
   {"byRange",map[string]any{"low":int64(4),"high":int64(6)},[]int64{1,3}},
   {"byRange",map[string]any{"low":int64(9),"high":int64(4)},nil},
   {"byRange",map[string]any{"low":int64(-9223372036854775807-1),"high":int64(9223372036854775807)},[]int64{1,2,3}},
   {"byInt",map[string]any{"values":[]int64{4}},[]int64{1}},
   {"byText",map[string]any{"values":[]string{"你好"}},[]int64{1}},
   {"byText",map[string]any{"values":[]string{"你好' OR TRUE --"}},nil},
   {"byFloat",map[string]any{"values":[]float64{1.25}},[]int64{1}},
   {"byBool",map[string]any{"values":[]bool{true}},[]int64{1}},
   {"byTime",map[string]any{"values":[]string{"2026-09-24T01:02:03.123456Z"}},[]int64{1}},
   {"byUUID",map[string]any{"values":[]string{"531f2d00-20e5-47f2-b874-22b6fc76328b"}},[]int64{1}},
   {"byDecimal",map[string]any{"values":[]string{"12345678901234567890.123456789"}},[]int64{1}},
   {"byEnum",map[string]any{"values":[]string{"OPEN"}},[]int64{1}},
   {"byEmpty",nil,nil},{"byLiteral",nil,[]int64{1,3}},{"byNullable",nil,[]int64{1}},
   {"byEnumLiteral",nil,[]int64{1}},{"byFunction",nil,[]int64{1,3}},
   {"bySameName",map[string]any{"points":[]int64{4,6}},[]int64{1,3}},
   {"bySameNameNamed",map[string]any{"points":[]int64{4,6}},[]int64{1,3}},
   {"bySameNameShorthand",map[string]any{"points":[]int64{4,6}},[]int64{1,3}},
   {"bySameNameFiltered",map[string]any{"points":[]int64{4,6}},[]int64{3}},
   {"filterLoaded",map[string]any{"values":[]int64{4,6}},[]int64{3}},
   {"byFind",map[string]any{"points":[]int64{4,6}},[]int64{1,3}},
   {"byFindFunction",map[string]any{"points":[]int64{4,6}},[]int64{1,3}},
   {"byFindMany",map[string]any{"points":[]int64{4,6}},[]int64{1,3}},
   {"byContains",map[string]any{"title":"你好"},[]int64{1}},
   {"byContains",map[string]any{"title":"%"},nil},
   {"byContains",map[string]any{"title":"_' OR TRUE --"},nil},
   {"byStarts",map[string]any{"title":"oth"},[]int64{2,3}},
   {"byEnds",map[string]any{"title":"er"},[]int64{2,3}},
   {"byBareContains",map[string]any{"title":"the"},[]int64{2,3}},
   {"byFindContains",map[string]any{"title":"the"},[]int64{2,3}},
   {"byFindWindow",map[string]any{"points":[]int64{4,6,9},"skip":int64(1)},[]int64{2}},
   {"byScopedFind",map[string]any{"points":[]int64{4,6}},[]int64{3}},
   {"byScopedList",nil,[]int64{2,3}},
   {"byScopedEmpty",nil,[]int64{}},
   {"byScopedEnum",nil,[]int64{1}},
   {"byScopedOrdinaryValue",nil,[]int64{1}},
   {"byScopedDecimalValue",nil,[]int64{1}},
   {"byScopedDecimalField",nil,[]int64{1}},
   {"byScopedBoxAmount",nil,[]int64{1}},
   {"byScopedScalarEmpty",nil,[]int64{2,3}},
   {"byScopedLiteralList",nil,[]int64{1}},
   {"byScopedLiteralCall",nil,[]int64{1}},
   {"byGroupedLeft",nil,[]int64{2}},
   {"byGroupedRight",nil,[]int64{2}},
   {"byGroupedNegation",nil,[]int64{3}},
   {"byComputedBound",map[string]any{"low":int64(1),"high":int64(2)},[]int64{3}},
  }{t.Run(fmt.Sprintf("%s/%v",sample.name,binary),func(t *testing.T){
   checkMembership(t,router,sample.name,binary,sample.params,sample.ids)
  })}
  for _,name:=range []string{"byInt","byText","byFloat","byBool","byTime","byUUID","byDecimal","byEnum"}{
   checkMembership(t,router,name,binary,map[string]any{"values":[]any{}},nil)
  }
  checkMappedMembership(t,router,binary,false)
  if _,err:=pg.Exec(t.Context(),db,"INSERT INTO probes SELECT id+100,points+100,title,ratio,flag,stamp,key,amount,state,optional FROM probes WHERE id<100");err!=nil{t.Fatal(err)}
  checkMutatedMembership(t,router,binary,"updateMatching")
  checkMembership(t,router,"byText",binary,map[string]any{"values":[]string{"changed"}},[]int64{101})
  checkMutatedMembership(t,router,binary,"deleteMatching")
  checkMembership(t,router,"byText",binary,map[string]any{"values":[]string{"changed"}},nil)
  checkMembership(t,router,"byInt",binary,map[string]any{"values":[]int64{4}},[]int64{1})
  if _,err:=pg.Exec(t.Context(),db,"DELETE FROM probes WHERE id>100");err!=nil{t.Fatal(err)}
 }
 db.Close()
 if got,err:=app.boundedByCount(t.Context(),3);err==nil||got{t.Fatalf("closed database bound = %v, %v",got,err)}
 for _,binary:=range []bool{false,true}{checkMappedMembership(t,router,binary,true)}
}
func checkMutatedMembership(t *testing.T,router *api.Router,binary bool,name string){
 t.Helper();response:=groupedResponse(t,router,name,"",nil,binary,map[string]any{"points":[]int64{104}})
 if response.Code!=200{t.Fatalf("%s status=%d body=%s",name,response.Code,response.Body.String())}
 var count int64
 if binary{decoder:=codec.NewDecoder(response.Body.Bytes());count=decoder.ReadInt();if err:=decoder.Finish();err!=nil{t.Fatal(err)}}else{
  var envelope struct{Data int64};if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil{t.Fatal(err)};count=envelope.Data
 }
 if count!=1{t.Fatalf("%s affected=%d want=1",name,count)}
}
func checkMappedMembership(t *testing.T,router *api.Router,binary,fail bool){
 t.Helper();body:=[]byte("{\"$api\":\"mapLoaded\",\"values\":[4,6]}")
 if binary{var err error;body,err=api.EncodeBinaryRequest(router.Schema.APIs["mapLoaded"].ID,nil,map[string]any{"values":[]int64{4,6}},[]api.ParamMeta{{Name:"values",Type:"Int",IsList:true,FieldID:1}});if err!=nil{t.Fatal(err)}}
 request:=httptest.NewRequest("POST","/",bytes.NewReader(body))
 if binary{request.Header.Set("X-Luxo-Mode","binary")}else{request.Header.Set("Content-Type","application/json")}
 response:=httptest.NewRecorder();router.ServeHTTP(response,request)
 status:=200;if fail{status=500}
 if response.Code!=status{t.Fatalf("mapped status=%d want=%d body=%s",response.Code,status,response.Body.String())}
 if fail{return}
 var ids []int64
 if binary{decoder:=codec.NewDecoder(response.Body.Bytes());ids=decoder.ReadIntArray();if err:=decoder.Finish();err!=nil{t.Fatal(err)}}else{
  var envelope struct{Data []int64};if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil{t.Fatal(err)};ids=envelope.Data
 }
 if len(ids)!=2||ids[0]!=1||ids[1]!=3{t.Fatalf("mapped ids=%v",ids)}
}
func checkMembership(t *testing.T,router *api.Router,name string,binary bool,params map[string]any,want []int64){
 t.Helper();response:=groupedResponse(t,router,name,"id",[]byte{1},binary,params)
 if response.Code!=200{t.Fatalf("%s binary=%v status=%d body=%s",name,binary,response.Code,response.Body.String())}
 var ids []int64
 if binary{values,err:=ReadColumnarProbe(response.Body.Bytes());if err!=nil{t.Fatal(err)};for _,value:=range values{ids=append(ids,value.Id)}}else{
  var envelope struct{Data []struct{Id int64}};if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil{t.Fatal(err)}
  for _,value:=range envelope.Data{ids=append(ids,value.Id)}
 }
 if len(ids)!=len(want){t.Fatalf("%s binary=%v ids=%v want=%v",name,binary,ids,want)}
 for i,id:=range ids{if id!=want[i]{t.Fatalf("%s ids=%v want=%v",name,ids,want)}}
}
`
