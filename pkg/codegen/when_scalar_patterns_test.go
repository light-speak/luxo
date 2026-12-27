package codegen

import "testing"

func TestGeneratedBeforeSaveWithExhaustiveWhen(t *testing.T) {
	runGeneratedFixture(t, `
model Sample @noTime {
  id: Int @id
  flag: Boolean @beforeSave {
    when (it) {
      true -> convert.toBool("false")
      false -> true
    }
  }
}
`, `package generated
import "testing"

func TestSaveWhen(t *testing.T) {
 for _, input := range []bool{false, true} {
  got, err := prepareSave6SampleFlag(input)
  if err != nil || got == input {
   t.Fatalf("prepare(%t) = %t, %v", input, got, err)
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Sample": {"id": 1, "flag": 2}}})
}

func TestGeneratedScalarWhenTypePatterns(t *testing.T) {
	runGeneratedFixture(t, `
fn optional(value: Int): Result<Int?> @native
fn record(value: Int): Result<Int> @native

fn choose(value: Int): Int {
  return when (optional(value)?) {
    is String -> record(1)?
    is Int -> record(2)?
    record(3)? -> record(4)?
    null -> record(5)?
    else -> record(6)?
  }
}

fn statement(value: Int?): Int {
  var result = 0
  when (value) {
    is Int -> { result = 7 }
    null -> { result = 8 }
    else -> { result = 9 }
  }
  return result
}

fn firstInt(values: [Int]): Int? {
  return for value in values {
    when (value) {
      is Int -> yield value
      else -> null
    }
  }
}
`, `package generated
import ("context"; "errors"; "slices"; "testing")

type scalarWhenResolver struct { calls []int64 }
var failedSubject = errors.New("subject failed")

func (r *scalarWhenResolver) Optional(_ context.Context, value int64) (*int64, error) {
 r.calls = append(r.calls, value)
 if value < 0 { return nil, failedSubject }
 if value == 0 { return nil, nil }
 return &value, nil
}

func (r *scalarWhenResolver) Record(_ context.Context, value int64) (int64, error) {
 r.calls = append(r.calls, value)
 return value, nil
}

func TestScalarWhen(t *testing.T) {
 r := &scalarWhenResolver{}
 app := &App{Resolver: r}
 ctx := t.Context()
 for _, sample := range []struct{
  input, want int64
  calls []int64
 }{{10, 2, []int64{10, 2}}, {0, 5, []int64{0, 3, 5}}} {
  r.calls = nil
  got, err := app.choose(ctx, sample.input)
  if got != sample.want || err != nil || !slices.Equal(r.calls, sample.calls) {
   t.Fatalf("choose(%d) = %d, %v, calls %v", sample.input, got, err, r.calls)
  }
 }
 r.calls = nil
 if _, err := app.choose(ctx, -1); !errors.Is(err, failedSubject) || !slices.Equal(r.calls, []int64{-1}) {
  t.Fatalf("failed subject: %v, calls %v", err, r.calls)
 }
 if got, err := app.statement(ctx, new(int64(0))); err != nil || got != 7 { t.Fatal(got, err) }
 if got, err := app.statement(ctx, nil); err != nil || got != 8 { t.Fatal(got, err) }
 if got, err := app.firstInt(ctx, []int64{11, 12}); err != nil || got == nil || *got != 11 { t.Fatal(got, err) }
}
`, StableIDs{})
}
