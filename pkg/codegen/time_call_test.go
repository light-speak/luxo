package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestTimeCompilerRequiresBoundCalls(t *testing.T) {
	c := &compiler{}
	stamp := &ast.Ident{Name: "stamp"}
	stamp.SetTypeTag("DateTime")
	ns := &ast.Ident{Name: "time"}
	for _, tc := range []struct {
		receiver   *ast.Ident
		name, want string
	}{
		{ns, "today", "unvalidated time.today"},
		{ns, "parse", "invalid time.parse arguments"},
		{stamp, "format", "invalid DateTime.format arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				err, ok := recover().(*InternalCompilerError)
				if !ok || !strings.Contains(err.Detail, tc.want) {
					t.Errorf("expected internal compiler error containing %q, got %v", tc.want, err)
				}
			}()
			call := &ast.CallExpr{Func: &ast.MemberExpr{Object: tc.receiver, Field: tc.name}}
			c.compileBuiltinCall(call)
		})
	}
	if value := c.compileBuiltinCall(&ast.CallExpr{Func: &ast.Ident{Name: "now"}}); value != "time.Now()" {
		t.Errorf("now() compiled as %q", value)
	}
	property := &ast.MemberExpr{Object: stamp, Field: "year"}
	method := &ast.MemberExpr{Object: stamp, Field: "format"}
	if c.compileDateTimeCall(&ast.CallExpr{Func: property}) != "" || c.compileDateTimeProperty(method) != "" {
		t.Fatal("a property cannot be called or a method read as a property")
	}
}

func TestGeneratedTimeAndDateTime(t *testing.T) {
	runGeneratedFixture(t, `
type Clock { now: String }
fn step(index: Int): Result<String> @native
fn current(): DateTime { return time.now() }
fn dateToday(): DateTime { return today() }
fn parsed(text: String, layout: String): DateTime { return time.parse(text, layout) }
fn parseOrdered(): DateTime { return time.parse(layout: step(1)?, str: step(2)?) }
fn parsePositional(): DateTime { return time.parse(step(2)?, step(1)?) }
fn parseAndDiscard(text: String): Boolean {
 time.parse(text, "2006-01-02")
 return true
}
fn formatted(stamp: DateTime): String { return stamp.format("2006-01-02T15:04:05.999999999Z07:00") }
fn components(stamp: DateTime): [Int] { return [stamp.year, stamp.month, stamp.day, stamp.hour, stamp.minute, stamp.second, stamp.unix] }
fn offset(stamp: DateTime, offset: Duration): DateTime { return stamp.add(offset) }
fn literalOffset(stamp: DateTime): DateTime { return stamp.add(1.days + 20.milliseconds) }
fn optionalUnits(units: Int?): Duration? { return units?.minutes }
fn namedLikeInt(Int: Int): Duration { return Int.milliseconds }
fn durationOrder(a: Duration, b: Duration): [Boolean] { return [a < b, a <= b, a > b, a >= b, a == b] }
fn difference(stamp: DateTime, offset: Duration): DateTime { return stamp.sub(duration: offset) }
fn overflow(stamp: DateTime, units: Int): DateTime { return stamp.add(units.days) }
fn dateOrdered(stamp: DateTime, other: DateTime): Boolean { return stamp.before(other) && other.after(stamp) }
fn since(t: DateTime): Duration { return time.since(t: t) }
fn until(t: DateTime): Duration { return time.until(t) }
fn optionalFormatted(stamp: DateTime?): String? { return stamp?.format(step(3)?) }
fn optionalYear(stamp: DateTime?): Int? { return stamp?.year }
fn shadow(time: Clock): String { return time.now }
api parseRequest(text: String): DateTime { return time.parse(text, "2006-01-02T15:04:05.999999999Z07:00") }
`, generatedTimeAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{"Clock": {"now": 1}}})
}

const generatedTimeAssertions = `package generated

import (
 "bytes"
 "context"
 "encoding/json"
 "math"
 "net/http/httptest"
 "slices"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

type timeResolver struct { calls []int64 }
func (r *timeResolver) Step(_ context.Context, index int64) (string, error) {
 r.calls = append(r.calls, index)
 if index == 2 { return "2026-12-26", nil }
 return "2006-01-02", nil
}

func TestGeneratedTime(t *testing.T) {
 originalLocal := time.Local
 time.Local = time.FixedZone("west", -8*60*60)
 t.Cleanup(func(){ time.Local = originalLocal })
 r := &timeResolver{}
 app := &App{Resolver:r}
 ctx := t.Context()
 zone := time.FixedZone("fixed", 14*60*60)
 stamp := time.Date(2026, 12, 27, 1, 2, 3, 123456789, zone)
 const layout = time.RFC3339Nano
 text := "2026-12-27T01:02:03.123456789+14:00"
 if value, err := app.parsed(ctx, text, layout); err != nil || !value.Equal(stamp) || value.Format(layout) != text { t.Fatalf("parse: %v %v", value,err) }
 if value, err := app.parsed(ctx, "2026-12-26", "2006-01-02"); err != nil || value.Location() != time.UTC || value.Hour() != 0 { t.Fatalf("UTC default: %v %v", value,err) }
 if _, err := app.parsed(ctx, "wrong", layout); err == nil { t.Fatal("invalid date accepted") }
 if value, err := app.parsed(ctx, "2024-02-29", "2006-01-02"); err != nil || value.Day() != 29 { t.Fatalf("leap day: %v %v", value, err) }
 if _, err := app.parsed(ctx, "2025-02-29", "2006-01-02"); err == nil { t.Fatal("invalid leap day accepted") }
 if value, err := app.parsed(ctx, "2026-12-27T01:02:03.1234567899+14:00", layout); err != nil || !value.Equal(stamp) { t.Fatalf("Go layout fractional parsing: %v %v", value, err) }
 if value, err := app.parsePositional(ctx); err != nil || value.Day() != 26 || !slices.Equal(r.calls, []int64{2,1}) { t.Fatalf("positional argument order: %v %v %v", value, err, r.calls) }
 r.calls = nil
 if value, err := app.parseOrdered(ctx); err != nil || value.Day() != 26 || !slices.Equal(r.calls, []int64{1,2}) { t.Fatalf("named argument order: %v %v %v", value, err, r.calls) }
 if _, err := app.parseAndDiscard(ctx, "bad"); err == nil { t.Fatal("discarding the value suppressed a parse error") }
 if value, err := app.parseAndDiscard(ctx, "2026-12-26"); err != nil || !value { t.Fatalf("discarded a valid date: %v %v", value, err) }
 if value, err := app.formatted(ctx, stamp); err != nil || value != text { t.Fatalf("format: %v %v", value,err) }
 if value, err := app.components(ctx, stamp); err != nil || !slices.Equal(value, []int64{2026,12,27,1,2,3,stamp.Unix()}) { t.Fatalf("components: %v %v", value,err) }
 if value, err := app.offset(ctx, stamp, time.Nanosecond); err != nil || !value.Equal(stamp.Add(time.Nanosecond)) { t.Fatalf("offset: %v %v", value,err) }
 if value, err := app.literalOffset(ctx, stamp); err != nil || !value.Equal(stamp.Add(24*time.Hour + 20*time.Millisecond)) { t.Fatalf("literal offset: %v %v", value,err) }
 for _, sample := range []struct { a,b time.Duration; want []bool }{
  {math.MinInt64,math.MaxInt64,[]bool{true,true,false,false,false}},
  {0,0,[]bool{false,true,false,true,true}},
  {1,-1,[]bool{false,false,true,true,false}},
 } {
  if value, err := app.durationOrder(ctx, sample.a, sample.b); err != nil || !slices.Equal(value,sample.want) {t.Fatalf("duration order: %v %v", value,err)}
 }
 if value, err := app.difference(ctx, stamp, math.MinInt64); err != nil || !value.Equal(stamp.Add(math.MaxInt64).Add(time.Nanosecond)) { t.Fatalf("sub: %v %v", value,err) }
 if _, err := app.overflow(ctx, stamp, math.MaxInt64); err == nil { t.Fatal("Duration conversion overflow lost") }
 if value, err := app.optionalUnits(ctx, nil); err != nil || value != nil { t.Fatalf("null Int units: %v %v", value, err) }
 units := int64(-3)
 if value, err := app.optionalUnits(ctx, &units); err != nil || value == nil || *value != -3*time.Minute { t.Fatalf("nullable Int units: %v %v", value, err) }
 if value, err := app.namedLikeInt(ctx, 9); err != nil || value != 9*time.Millisecond { t.Fatalf("Int name shadow: %v %v", value, err) }
 if value, err := app.dateOrdered(ctx, stamp, stamp.Add(time.Nanosecond)); err != nil || !value { t.Fatalf("ordering: %v %v", value,err) }
 if value, err := app.optionalFormatted(ctx, nil); err != nil || value != nil || len(r.calls) != 2 { t.Fatalf("nil guard evaluated an argument: %v %v %v", value,err,r.calls) }
 if value, err := app.optionalFormatted(ctx, &stamp); err != nil || value == nil || *value != "2026-12-27" || !slices.Equal(r.calls, []int64{1,2,3}) { t.Fatalf("safe format: %v %v %v", value,err,r.calls) }
 if value, err := app.optionalYear(ctx, &stamp); err != nil || value == nil || *value != 2026 { t.Fatalf("safe year: %v %v", value,err) }
 if value, err := app.optionalYear(ctx, nil); err != nil || value != nil { t.Fatalf("nil year: %v %v", value,err) }
 if value, err := app.shadow(ctx, Clock{Now:"user field"}); err != nil || value != "user field" { t.Fatalf("shadow: %v %v", value,err) }
 before := time.Now()
 if value, err := app.current(ctx); err != nil || value.Before(before) || value.After(time.Now()) || value.Location() != time.Local { t.Fatalf("now: %v %v", value,err) }
 if value, err := app.dateToday(ctx); err != nil || value.Location() != time.UTC || value.Hour() != 0 || value.Minute() != 0 || value.Before(before.UTC().Truncate(24*time.Hour)) || value.After(time.Now().UTC().Truncate(24*time.Hour)) { t.Fatalf("today: %v %v", value,err) }
 if value, err := app.since(ctx, before.Add(-time.Second)); err != nil || value < time.Second { t.Fatalf("since: %v %v", value,err) }
 if value, err := app.until(ctx, time.Now().Add(-time.Second)); err != nil || value > -time.Second { t.Fatalf("until: %v %v", value,err) }
 if _, err := app.since(ctx, time.Time{}); err == nil { t.Fatal("since silently saturated overflowing Duration") }
 if _, err := app.until(ctx, time.Time{}); err == nil { t.Fatal("until silently saturated overflowing Duration") }
}

func TestGeneratedTimeRoute(t *testing.T) {
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, &App{}); err != nil { t.Fatal(err) }
 text := "2026-12-27T01:02:03.123456789+14:00"
 want, err := time.Parse(time.RFC3339Nano, text)
 if err != nil { t.Fatal(err) }
 for _, binary := range []bool{false,true} {
  response := groupedResponse(t,router,"parseRequest","",nil,binary,map[string]any{"text":text})
  if response.Code != 200 { t.Fatalf("HTTP %d: %s", response.Code,response.Body.String()) }
  var value time.Time
  if binary {
   decoder := codec.NewDecoder(response.Body.Bytes())
   value = decoder.ReadDateTime()
   if err := decoder.Finish(); err != nil { t.Fatal(err) }
  } else {
   var envelope struct { Data time.Time }
   if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
   value = envelope.Data
  }
  if !value.Equal(want) { t.Fatalf("parse response: %v, want %v", value,want) }
  response = groupedResponse(t,router,"parseRequest","",nil,binary,map[string]any{"text":"bad"})
  if response.Code != 400 { t.Fatalf("bad parse HTTP %d: %s", response.Code,response.Body.String()) }
  response = groupedResponse(t,router,"parseRequest","",nil,binary,map[string]any{"text":"0000-01-01T00:00:00+01:00"})
  if response.Code < 400 { t.Fatalf("out-of-range DateTime HTTP %d (binary=%t): %s", response.Code,binary,response.Body.String()) }
 }
}
`

func TestTimeReceiverPrecedesCheckedDurationArgument(t *testing.T) {
	input := analyzePermissionFixture(t, `fn shifted(n: Int): DateTime { return time.now().add(n.seconds) }`)
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range output.Files {
		code := string(source)
		if _, body, ok := strings.Cut(code, "func (app *App) shifted("); ok {
			now := strings.Index(body, "time.Now()")
			units := strings.Index(body, "lux.DurationFromUnits(")
			if now < 0 || units < 0 || now > units {
				t.Fatalf("clock receiver must be evaluated before the checked argument:\n%s", body)
			}
			return
		}
	}
	t.Fatal("missing generated shifted function")
}
