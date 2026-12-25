package codegen

import "testing"

func TestGeneratedEnumWhenRejectsUnknownGoValue(t *testing.T) {
	runGeneratedFixture(t, `
enum Mode { READY BLOCKED }
fn describe(value: Mode): String {
  return when value { Mode.READY -> "ready" Mode.BLOCKED -> "blocked" }
}
fn dynamicPattern(reject: Boolean): Mode {
  if reject { throw error.Conflict }
  return Mode.READY
}
fn describeFallible(value: Mode, reject: Boolean): String {
  return when value {
    dynamicPattern(reject) -> "dynamic"
    Mode.READY -> "ready"
    Mode.BLOCKED -> "blocked"
  }
}
fn describeYield(value: Mode): String? {
  val result = for item in [value] {
    val fallback = when item { Mode.READY -> yield "ready" Mode.BLOCKED -> "blocked" }
    yield fallback
  }
  return result
}
`, `package generated
import (
  "testing"
  "errors"
  "strings"
  luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)
func TestUnexpectedEnum(t *testing.T) {
 app := &App{}
 for _, sample := range []struct{ mode Mode; want string }{{ModeREADY, "dynamic"}, {ModeBLOCKED, "blocked"}} {
  if got,err:=app.describeFallible(t.Context(),sample.mode,false);err!=nil||got!=sample.want {t.Fatal(got,err)}
  if _,err:=app.describeFallible(t.Context(),sample.mode,true);!errors.Is(err,luxerrors.Conflict){t.Fatalf("branch error hidden: %v",err)}
 }
 if got, err := app.describeFallible(t.Context(),Mode("unknown"),false); err == nil || !strings.Contains(err.Error(),"unmatched when subject") {t.Fatal(got,err)}
 if got, err := app.describe(t.Context(), Mode("unknown")); err == nil {
  t.Fatalf("an out-of-contract enum value returned success: %q", got)
 }
 for _, sample := range []struct{ mode Mode; want string }{{ModeREADY, "ready"}, {ModeBLOCKED, "blocked"}} {
  got, err := app.describeYield(t.Context(), sample.mode)
  if err != nil || got == nil || *got != sample.want { t.Fatal(got, err) }
 }
 if got, err := app.describeYield(t.Context(), Mode("unknown")); err == nil || got != nil {
  t.Fatalf("a yielding when accepted an out-of-contract enum value: %v (%v)", got, err)
 }
}
`, StableIDs{})
}

func TestGeneratedExhaustiveWhenDoesNotReturnAnImplicitDefault(t *testing.T) {
	runGeneratedFixture(t, `
enum Mode { READY BLOCKED }
fn choose(value: Boolean): Mode { return when value { true -> Mode.READY false -> Mode.BLOCKED } }
fn describe(value: Mode?): String {
  return when value { Mode.READY -> "ready" Mode.BLOCKED -> "blocked" null -> "none" }
}
`, `package generated
import "testing"
func TestFiniteWhen(t *testing.T) {
 app := &App{}
 for _, sample := range []struct{ value bool; want Mode }{{true, ModeREADY}, {false, ModeBLOCKED}} {
  got, err := app.choose(t.Context(), sample.value)
  if err != nil || got != sample.want { t.Fatal(got, err) }
 }
 for _, sample := range []struct{ value *Mode; want string }{{nil, "none"}, {new(ModeREADY), "ready"}, {new(ModeBLOCKED), "blocked"}} {
  got, err := app.describe(t.Context(), sample.value)
  if err != nil || got != sample.want { t.Fatal(got, err) }
 }
 if _, err := app.describe(t.Context(), new(Mode("unknown"))); err == nil {
  t.Fatal("an out-of-contract enum value returned success")
 }
}
`, StableIDs{})
}
