package codegen

import "testing"

func TestGeneratedTimeVisibleField(t *testing.T) {
	runGeneratedFixture(t, `type Report {
  note: String? @visible(time.now().year > 0)
  privateNote: String? @visible(today().year < 0)
  parsedNote: String? @visible(time.parse("2024-02-29", "2006-01-02").day == 29)
}`, `package generated

import (
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestTimeVisibility(t *testing.T) {
 text := "included"
 value := Report{Note: &text, PrivateNote: &text, ParsedNote: &text}
 mask, err := codec.AppendSelectionMask(nil, []byte{7}, nil)
 if err != nil { t.Fatal(err) }
 check := func(row Report) {
  t.Helper()
  if row.Note == nil || *row.Note != text || row.PrivateNote != nil || row.ParsedNote == nil || *row.ParsedNote != text {
   t.Fatalf("unexpected visible flags: %+v", row)
  }
 }
 out := new(api.ResponseBuf)
 if err := value.WriteLuxo(out, mask); err != nil { t.Fatal(err) }
 decoder := codec.NewDecoder(out.B)
 var row Report
 row.ReadLuxo(decoder)
 if err := decoder.Finish(); err != nil { t.Fatal(err) }
 check(row)
 out = new(api.ResponseBuf)
 if err := WriteColumnarReport(out, []Report{value}, mask); err != nil { t.Fatal(err) }
 rows, err := ReadColumnarReport(out.B)
 if err != nil || len(rows) != 1 { t.Fatal(rows, err) }
 check(rows[0])
}
`, StableIDs{ModelFields: map[string]map[string]int{"Report": {"note": 1, "privateNote": 2, "parsedNote": 3}}})
}

func TestGeneratedTimeTransformField(t *testing.T) {
	runGeneratedFixture(t, `type Clock {
  shifted: DateTime @transform { it.add(1s) }
  parsed: DateTime @transform { time.parse("2024-02-29T03:00:00.123456789+03:00", "2006-01-02T15:04:05.999999999Z07:00") }
  utcDay: DateTime @transform { today() }
}
type InvalidClock { value: DateTime @transform { time.parse("bad", "2006") } }`, `package generated

import (
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestTimeTransform(t *testing.T) {
 original := time.Unix(5, 987654321)
 value := Clock{Shifted: original, Parsed: original, UtcDay: original}
 before := time.Now().UTC().Truncate(24 * time.Hour)
 expected := time.Date(2024, time.February, 29, 0, 0, 0, 123456789, time.UTC)
 mask, err := codec.AppendSelectionMask(nil, []byte{7}, nil)
 if err != nil { t.Fatal(err) }
 check := func(row Clock) {
  t.Helper()
  if !row.Shifted.Equal(original.Add(time.Second)) || !row.Parsed.Equal(expected) ||
   row.UtcDay.Before(before) || row.UtcDay.After(time.Now().UTC().Truncate(24 * time.Hour)) ||
   !row.UtcDay.Equal(row.UtcDay.Truncate(24 * time.Hour)) {
   t.Fatalf("unexpected dates: %+v", row)
  }
 }
 out := new(api.ResponseBuf)
 if err := value.WriteLuxo(out, mask); err != nil { t.Fatal(err) }
 decoder := codec.NewDecoder(out.B)
 var row Clock
 row.ReadLuxo(decoder)
 if err := decoder.Finish(); err != nil { t.Fatal(err) }
 check(row)
 out = new(api.ResponseBuf)
 if err := WriteColumnarClock(out, []Clock{value}, mask); err != nil { t.Fatal(err) }
 rows, err := ReadColumnarClock(out.B)
 if err != nil || len(rows) != 1 { t.Fatal(rows, err) }
 check(rows[0])
 if !value.Shifted.Equal(original) || !value.Parsed.Equal(original) { t.Fatal("transform mutated input") }
 if err := (InvalidClock{Value: original}).WriteLuxo(new(api.ResponseBuf), nil); err == nil {
  t.Fatal("row writer lost the parse error")
 }
 if err := WriteColumnarInvalidClock(new(api.ResponseBuf), []InvalidClock{{Value: original}}, nil); err == nil {
  t.Fatal("column writer lost the parse error")
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Clock": {"shifted": 1, "parsed": 2, "utcDay": 3}, "InvalidClock": {"value": 1}}})
}

func TestGeneratedTimeBeforeSave(t *testing.T) {
	runGeneratedFixture(t, `
model Job @noTime @crud {
  id: Int @id
  shifted: DateTime @beforeSave { it = it.add(1h).sub(15m) }
  normalized: DateTime? @beforeSave { time.parse(layout: "2006-01-02", str: it.format("2006-01-02")) }
}
model InvalidJob @noTime @crud {
  id: Int @id
  dueAt: DateTime @beforeSave { time.parse("2025-02-29", "2006-01-02") }
}`, `package generated

import (
 "encoding/json"
 "errors"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux/api"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

func TestTimeSavePreparation(t *testing.T) {
 input := time.Date(2024, 2, 29, 2, 3, 4, 123456789, time.FixedZone("east", 3*60*60))
 builder := (&JobClient{}).Create().SetShifted(input)
 shifted, ok := builder.Vals[0].(time.Time)
 if !ok || !shifted.Equal(input.Add(45*time.Minute)) {
  t.Fatalf("create did not preserve the instant at nanosecond precision: %v", builder.Vals)
 }

 original := input
 update := newJobUpdateBuilder(nil, "jobs", 1).SetNormalized(&input)
 normalized, ok := update.Sets[0].Val.(*time.Time)
 want := time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)
 if !ok || normalized == nil || normalized == &input || *normalized != want || input != original {
  t.Fatalf("update did not store an independent UTC value: %v, input %v", update.Sets, input)
 }
 if value, err := prepareSave3JobNormalized(nil); err != nil || value != nil {
  t.Fatalf("null reached the time conversion: %v, %v", value, err)
 }
}

func TestTimeSaveRejectsInvalidDate(t *testing.T) {
 handler := handleCreateInvalidJob(&App{InvalidJob: &InvalidJobClient{}})
 request := &api.Request{
  Params: map[string]json.RawMessage{"id": json.RawMessage("1"), "dueAt": json.RawMessage("\"2024-02-29T00:00:00Z\"")},
  Buf: &api.ResponseBuf{},
 }
 err := handler(t.Context(), request)
 var failure *luxerrors.AppError
 var cause *time.ParseError
 if !errors.As(err, &failure) || failure.Name != luxerrors.BadRequest.Name ||
   failure.Code != 400 || !errors.As(err, &cause) {
  t.Fatalf("create did not return the parse error as BadRequest: %v", err)
 }
 if len(request.Buf.B) != 0 {
  t.Fatal("failed preparation wrote a success response")
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Job":        {"id": 1, "shifted": 2, "normalized": 3},
		"InvalidJob": {"id": 1, "dueAt": 2},
	}})
}
