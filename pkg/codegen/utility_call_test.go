package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
)

func TestUtilityImportsFollowGeneratedReferences(t *testing.T) {
	const body = "func read(){ _ = math.Sqrt(1); _ = strconv.Itoa(2); _ = convert.IntToString(3) }"
	for _, stream := range []bool{true, false} {
		var imports strings.Builder
		if stream {
			defaultGenerator().writeStreamImports(&imports, nil, body)
		} else {
			writeEventBodyImports(&imports, body, false)
		}
		for _, path := range []string{"math", "strconv", "github.com/light-speak/luxo/pkg/lux/convert"} {
			if strings.Count(imports.String(), `"`+path+`"`) != 1 {
				t.Fatalf("stream=%v, missing or duplicated %s in %s", stream, path, imports.String())
			}
		}
	}
	member := &ast.MemberExpr{Object: &ast.Ident{Name: "math"}, Field: "pi"}
	if !fieldExpressionMayFail(member) {
		t.Fatal("math constant needs typed field lowering")
	}
}

func TestTransactionBodyAndScopeLetKeepExpressionTypes(t *testing.T) {
	block := &ast.Block{}
	if transactionExpressionBody(&ast.TransactionExpr{Body: block}) != block {
		t.Fatal("lost transaction block")
	}
	expression := &ast.Ident{Name: "box"}
	ref := &ast.TypeRef{Name: "Box"}
	c := newCompiler(nil)
	g := *c.generator
	g.genericExprTypes = map[ast.Expr]*ast.TypeRef{expression: ref}
	c.generator = &g
	if c.valueTypeRef(expression) != ref {
		t.Fatal("lost resolved generic let type")
	}
}

func TestUtilityCompilerRejectsUntypedCalls(t *testing.T) {
	call := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "math"}, Field: "missing"}}
	c := &compiler{vars: map[string]valType{"math": {}}}
	if _, handled := c.compileUtilityCall(call); handled {
		t.Fatal("lexical binding was treated as math namespace")
	}
	delete(c.vars, "math")
	for name, run := range map[string]func(){
		"method":      func() { c.compileUtilityCall(call) },
		"result":      func() { c.utilityConversion("unknown", builtin.UtilityCall{}, "", "v") },
		"operand":     func() { c.utilityToString("Invalid", "v") },
		"transaction": func() { c.compileExpr(&ast.TransactionExpr{Body: &ast.Block{}}) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if err := recover(); err == nil {
					t.Fatal("expected internal diagnostic")
				} else if _, ok := err.(*InternalCompilerError); !ok {
					t.Fatalf("unexpected panic %v", err)
				}
			}()
			run()
		})
	}
}

func TestInvalidInlineJSONArgument(t *testing.T) {
	for _, args := range [][]*ast.NamedArg{nil, {nil}, {{Value: &ast.TransactionExpr{}}}} {
		if result := compileFieldJSONCall(&ast.CallExpr{Args: args}, "valid", "v"); result != "" {
			t.Fatalf("unsupported expression emitted %s", result)
		}
	}
}

func TestGeneratedUtilityArgumentOrderOnError(t *testing.T) {
	runGeneratedFixture(t, `
fn divide(ch: Channel<Int>, denominator: Int): Float { return math.max(<-ch, 1 / denominator) }
fn negate(ch: Channel<Int>, number: Int): Float { return math.max(<-ch, -number) }
fn duration(ch: Channel<Duration>, units: Int): Boolean { return (<-ch) == units.days }
fn repeat(ch: Channel<String>, denominator: Int): String { return (<-ch).repeat(1 / denominator) }
`, `package generated

import (
  "context"
  "math"
  "testing"
  "time"
)

func TestArgumentOrderOnError(t *testing.T) {
  app := &App{}
  for _, test := range []struct {
    name string
    call func(context.Context, chan int64, int64) (float64, error)
    input int64
  }{{"divide", app.divide, 0}, {"negate", app.negate, math.MinInt64}} {
    t.Run(test.name, func(t *testing.T) {
      ch := make(chan int64, 1)
      ch <- 42
      if _, err := test.call(t.Context(), ch, test.input); err == nil { t.Fatal("expected checked arithmetic error") }
      if len(ch) != 0 { t.Fatal("first argument was not evaluated") }
    })
  }
  durations := make(chan time.Duration, 1)
  durations <- time.Second
  if _, err := app.duration(t.Context(), durations, math.MaxInt64); err == nil { t.Fatal("expected duration overflow") }
  if len(durations) != 0 { t.Fatal("left operand was not evaluated") }
  strings := make(chan string, 1)
  strings <- "Ada"
  if _, err := app.repeat(t.Context(), strings, 0); err == nil { t.Fatal("expected checked arithmetic error") }
  if len(strings) != 0 { t.Fatal("string receiver was not evaluated") }
}
`, StableIDs{})
}

func TestGeneratedUtilityCalls(t *testing.T) {
	runGeneratedFixture(t, `
type Price { amount: Float }
enum Color { RED BLUE }
model Sample @noTime {
 id: Int @id
 code: String @beforeSave { convert.toString(convert.toInt(it)) }
 value: Float @transform { math.clamp(it, 0, 4) }
}
fn parseInt(value: String): Int { return convert.toInt(value) }
fn readLimit(raw: String?): Int {
  val number = raw?.let { convert.tryInt(it) } ?: 10
  return math.clampInt(number, 1, 100)
}
fn parseFloat(value: String): Float { return convert.toFloat(value) }
fn parseBool(value: String): Boolean { return convert.toBool(value) }
fn tryInt(value: String): Int? { return convert.tryInt(value) }
fn tryFloat(value: String): Float? { return convert.tryFloat(value) }
fn formatInt(value: Int): String { return convert.toString(value) }
fn formatInts(values: [Int]): String { return convert.toString(values) }
fn formatFloats(values: [Float]): String { return convert.toString(values) }
fn formatBytes(values: Bytes): String { return convert.toString(values) }
fn formatBlobs(values: [Bytes]): String { return convert.toString(values) }
fn formatStrings(values: [String]): String { return convert.toString(values) }
fn transaction(n: Int): Int { return n + 1 }
fn useTransaction(): Int { transaction(1) return transaction(2) }
fn roundInt(value: Float): Int { return convert.toInt(value) }
fn finite(value: Float): Float { return convert.toFloat(value) }
fn boolFloat(value: Boolean): Float { return convert.toFloat(value) }
fn safeInteger(value: Int): Int? { return convert.tryInt(value) }
fn clampValue(value: Float, min: Float, max: Float): Float { return math.clamp(value, min, max) }
fn compare(value: Float): Float { return math.max(value, math.pi) }
fn maximumInt(): Int { return math.maxInt64 }
fn fused(value: Float): Float { return math.FMA(value, 2, 3) }
fn fusedLower(value: Float): Float { return math.fma(value, 2, 3) }
fn notNumber(): Boolean { return math.isNaN(math.nan()) }
fn logExponent(n: Int): Int { return math.ilogb(math.ldexp(1, n)) }
fn roundTrip(value: String): String { return convert.intToString(convert.stringToInt(value)) }
fn convertBoth(value: Boolean): Float { return convert.toFloat(convert.toInt(value)) }
fn convertBack(number: Int): Boolean { return convert.toBool(convert.toBool(number)) }
fn describe(flag: Boolean, n: Float): String { return convert.toString(flag) + convert.toString(n) }
fn describeEnum(c: Color): String { return convert.toString(c) }
fn describeDuration(d: Duration): String { return convert.toString(d) }
fn scoped(math: Price, convert: String): Float { return math.amount + convert.toFloat()? }
fn masked(input: String): Boolean { return false && convert.toInt(input) > 0 }
fn lower(sample: Sample): Float { sample.value = 9.0 return 0.0 }
fn ordered(sample: Sample): Float { return math.clamp(sample.value, lower(sample), 12.0) }
fn bounded(value: Float, limit: Int): Float {
  val abs = math.abs(value)
  val clamped = math.clamp(value, 0, limit)
  return math.round(abs) + math.sqrt(math.pow(clamped, 2))
}
`, `package generated

import (
 "math"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestUtilityCalls(t *testing.T) {
 ctx := t.Context()
 app := &App{}
 if got,err:=app.formatInts(ctx,[]int64{3,4});err!=nil||got!="[3 4]" {t.Fatal(got,err)}
 if got,err:=app.formatFloats(ctx,[]float64{2.5,1000000});err!=nil||got!="[2.5 1e+06]" {t.Fatal(got,err)}
 if got,err:=app.readLimit(ctx,nil);err!=nil||got!=10 {t.Fatal(got,err)}
 for raw,want:=range map[string]int64{"x":10,"0":1,"5":5,"200":100} {
  if got,err:=app.readLimit(ctx,&raw);err!=nil||got!=want {t.Fatal(raw,got,err)}
 }
 if got,err:=app.formatBytes(ctx,[]byte{5,6});err!=nil||got!="[5 6]" {t.Fatal(got,err)}
 if got,err:=app.formatBlobs(ctx,[][]byte{{7,8},{9}});err!=nil||got!="[[7 8] [9]]" {t.Fatal(got,err)}
 if got,err:=app.formatStrings(ctx,[]string{"a","b"});err!=nil||got!="[a b]" {t.Fatal(got,err)}
 if got,err:=app.useTransaction(ctx);err!=nil||got!=3 {t.Fatal(got,err)}
 if got, err := app.parseInt(ctx, "9223372036854775807"); err != nil || got != math.MaxInt64 {
  t.Fatalf("toInt=%v, %v", got, err)
 }
 for _, input := range []string{"bad", "9223372036854775808", "-9223372036854775809"} {
  if _, err := app.parseInt(ctx, input); err == nil { t.Errorf("accepted invalid Int %q", input) }
  if got, err := app.tryInt(ctx, input); err != nil || got != nil { t.Errorf("tryInt(%q)=%v, %v", input, got, err) }
 }
 if got, err := app.tryInt(ctx, "0"); err != nil || got == nil || *got != 0 { t.Errorf("tryInt zero=%v, %v", got, err) }
 if got, err := app.parseFloat(ctx, "-0"); err != nil || !math.Signbit(got) { t.Errorf("toFloat negative zero=%v, %v", got, err) }
 for _, input := range []string{"bad", "NaN", "+Inf", "1e1000"} {
  if _, err := app.parseFloat(ctx, input); err == nil { t.Errorf("accepted invalid Float %q", input) }
  if got, err := app.tryFloat(ctx, input); err != nil || got != nil { t.Errorf("tryFloat(%q)=%v, %v", input, got, err) }
 }
 if got, err := app.tryFloat(ctx, "5e-324"); err != nil || got == nil || *got != math.SmallestNonzeroFloat64 {
  t.Errorf("tryFloat subnormal=%v, %v", got, err)
 }
 if got, err := app.parseBool(ctx, "true"); err != nil || !got { t.Errorf("toBool=%v, %v", got, err) }
 if _, err := app.parseBool(ctx, "maybe"); err == nil { t.Error("accepted invalid Boolean") }
 if got, err := app.formatInt(ctx, math.MinInt64); err != nil || got != "-9223372036854775808" {
  t.Errorf("toString=%v, %v", got, err)
 }
 if got, err := app.bounded(ctx, -9.25, 6); err != nil || got != 9 { t.Errorf("math=%v, %v", got, err) }
 if got, err := app.bounded(ctx, 3.75, 6); err != nil || got != 7.75 { t.Errorf("math=%v, %v", got, err) }
}

func TestUtilityTypes(t *testing.T) {
 ctx := t.Context()
 app := &App{}
 if got,err:=app.fusedLower(ctx,7);err!=nil||got!=17 {t.Fatal(got,err)}
 if got,err:=app.notNumber(ctx);err!=nil||!got {t.Fatal(got,err)}
 if got,err:=app.logExponent(ctx,6);err!=nil||got!=6 {t.Fatal(got,err)}
 if got,err:=app.roundTrip(ctx,"-08");err!=nil||got!="-8" {t.Fatal(got,err)}
 if got,err:=app.convertBoth(ctx,true);err!=nil||got!=1 {t.Fatal(got,err)}
 if got,err:=app.convertBack(ctx,-1);err!=nil||!got {t.Fatal(got,err)}
 if got,err:=app.describe(ctx,true,3.25);err!=nil||got!="true3.25" {t.Fatal(got,err)}
 if got,err:=app.describeEnum(ctx,Color("RED"));err!=nil||got!="RED" {t.Fatal(got,err)}
 if got,err:=app.describeDuration(ctx,1_000_000_000);err!=nil||got!="1s" {t.Fatal(got,err)}
 if got, err := app.roundInt(ctx, -1.5); err != nil || got != -2 { t.Errorf("rounded=%v, %v", got, err) }
 if got, err := app.roundInt(ctx, -0x1p63); err != nil || got != math.MinInt64 { t.Errorf("minimum=%v, %v", got, err) }
 for _, value := range []float64{0x1p63, math.Inf(1), math.NaN()} {
  if _, err := app.roundInt(ctx, value); err == nil { t.Errorf("accepted Float %v as Int", value) }
 }
 if _, err := app.finite(ctx, math.Inf(1)); err == nil { t.Error("accepted infinite Float") }
 if got, err := app.boolFloat(ctx, true); err != nil || got != 1 { t.Errorf("true as Float=%v, %v", got, err) }
 if got, err := app.safeInteger(ctx, math.MaxInt64); err != nil || got == nil || *got != math.MaxInt64 {
  t.Errorf("tryInt exact=%v, %v", got, err)
 }
 for _, row := range [][4]float64{{-10, 0, 8, 0}, {10, 0, 8, 8}, {4, 0, 8, 4}, {4, 7, 1, 7}} {
  if got, err := app.clampValue(ctx, row[0], row[1], row[2]); err != nil || got != row[3] {
   t.Errorf("math.clamp(%v)=%v, %v", row[:3], got, err)
  }
 }
 if got, err := app.compare(ctx, 2); err != nil || got != math.Pi { t.Errorf("math.max=%v, %v", got, err) }
 if got, err := app.maximumInt(ctx); err != nil || got != math.MaxInt64 { t.Errorf("math.maxInt64=%v, %v", got, err) }
 if got, err := app.fused(ctx, 2); err != nil || got != 7 { t.Errorf("math.FMA=%v, %v", got, err) }
 if got, err := app.scoped(ctx, Price{Amount: 1}, "2"); err != nil || got != 3 { t.Errorf("shadowed namespaces=%v, %v", got, err) }
 if got, err := app.masked(ctx,"bad"); err != nil || got { t.Errorf("short circuit=%v, %v", got, err) }
 snapshot := &Sample{Value: 3}
 if got, err := app.ordered(ctx, snapshot); err != nil || got != 3 || snapshot.Value != 9 {
  t.Errorf("argument evaluation order=%v, %v, %v", got, err, snapshot.Value)
 }
}

func TestUtilityFieldBodies(t *testing.T) {
 if got, err := prepareSave6SampleCode("0042"); err != nil || got != "42" { t.Fatalf("beforeSave=%v, %v", got, err) }
 if _, err := prepareSave6SampleCode("bad"); err == nil { t.Fatal("beforeSave accepted bad input") }
 mask, err := codec.AppendSelectionMask(nil, []byte{4}, nil)
 if err != nil { t.Fatal(err) }
 source := Sample{Id: 1, Value: 6}
 out := &api.ResponseBuf{}
 if err := source.WriteLuxo(out, mask); err != nil { t.Fatal(err) }
 decoder := codec.NewDecoder(out.B)
 var got Sample
 got.ReadLuxo(decoder)
 if err := decoder.Finish(); err != nil || got.Value != 4 || source.Value != 6 { t.Fatalf("transform=%v, %v", got, err) }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Price": {"amount": 1}, "Sample": {"id": 1, "code": 2, "value": 3},
	}})
}
