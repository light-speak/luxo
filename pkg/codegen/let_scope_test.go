package codegen

import "testing"

func TestGeneratedLetReceiverReturn(t *testing.T) {
	runGeneratedFixture(t, `
fn read(stop: Boolean): Int {
  val size = (await { if stop { return 7 } "abc" }).let { it.length }
  return size + 10
}
fn nested(stop: Boolean): Int {
  val value = "outer".let {
    val size = (await { if stop { return 7 } "abc" }).let { it.length }
    size + 10
  }
  return value + 100
}
fn safe(stop: Boolean, text: String?): Int {
  val size = (await { if stop { return 7 } text })?.let { it.length } ?: -1
  return size + 10
}
`, `package generated

import "testing"

func TestLetReceiverReturn(t *testing.T) {
  app := &App{}
  for _, test := range []struct{
    stop bool
    read, nested int64
  }{{true, 7, 107}, {false, 13, 113}} {
    if got, err := app.read(t.Context(), test.stop); err != nil || got != test.read { t.Fatal(got, err) }
    if got, err := app.nested(t.Context(), test.stop); err != nil || got != test.nested { t.Fatal(got, err) }
    if got, err := app.safe(t.Context(), test.stop, new("abc")); err != nil || got != test.read { t.Fatal(got, err) }
  }
  if got, err := app.safe(t.Context(), false, nil); err != nil || got != 9 { t.Fatal(got, err) }
}
`, StableIDs{})
}

func TestGeneratedFieldLet(t *testing.T) {
	runGeneratedFixture(t, `
model Probe @noTime {
  id: Int @id
  label: String @transform { it.let { it.uppercase() } }
  input: String @beforeSave { it.let { it.trim() } }
}
`, `package generated

import (
  "testing"

  "github.com/light-speak/luxo/pkg/lux/api"
  "github.com/light-speak/luxo/pkg/lux/codec"
)

func TestFieldLet(t *testing.T) {
  if got, err := prepareSave5ProbeInput(" Ada "); err != nil || got != "Ada" { t.Fatal(got, err) }
  source := Probe{Id: 1, Label: "Ada"}
  mask, err := codec.AppendSelectionMask(nil, []byte{2}, nil)
  if err != nil { t.Fatal(err) }
  out := &api.ResponseBuf{}
  if err := source.WriteLuxo(out, mask); err != nil { t.Fatal(err) }
  decoder := codec.NewDecoder(out.B)
  var got Probe
  got.ReadLuxo(decoder)
  if err := decoder.Finish(); err != nil || got.Label != "ADA" || source.Label != "Ada" { t.Fatal(got.Label, source.Label, err) }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Probe": {"id": 1, "label": 2, "input": 3}}})
}

func TestGeneratedLetScope(t *testing.T) {
	runGeneratedFixture(t, `
type Profile { name: String }
model LetRow @noTime { id: Int @id }
fn receiver(mode: Int): Result<Profile?> @native
fn transform(value: String): Result<String> @native
fn fallback(): Result<String> @native
fn nativeChannel(present: Boolean): Result<Channel<LetRow>?> @native
fn readOptional(ch: Channel<Int>?): Result<Int> @native
fn readAbsent(): Int { return readOptional(null)? }
fn readMaybe(ch: Channel<Int>?): Int { return readOptional(ch)? }
fn readPresent(ch: Channel<Int>): Int { return readOptional(ch)? }
fn preview(value: Profile?): String { return value?.let { it.name } ?: "" }
fn lazy(mode: Int): String { return (receiver(mode)?)?.let { transform(it.name)? } ?: fallback()? }
fn control(it: String): String {
  return "prefix".let { name ->
    if name == "prefix" { return name + it }
    ""
  }
}
fn measure(values: [Int]?): Int { return values?.let { it.size } ?: -1 }
fn nested(value: Profile?): String { return value?.let { "prefix".let { it } + it.name } ?: "" }
fn nullableResult(value: Profile?, name: String?): String { return value?.let { name } ?: "default" }
fn nullableScalar(value: Int?): Int? { return value?.let { it + 1 } }
fn nullableChannel(value: Channel<Int>?): Int { return value?.let { <-it } ?: -1 }
fn channelResult(value: String?): Channel<Int>? {
  val ch: Channel<Int> = Channel(1)
  ch <- 42
  return value?.let { ch }
}
fn defaultChannel(value: String?): Int {
  val source: Channel<Int> = Channel(1)
  source <- 17
  val selected = value?.let { source } ?: source
  return <-selected
}
fn nativeChannelValue(present: Boolean): Int { return (nativeChannel(present)?)?.let { (<-it).id } ?: -1 }
fn asyncChannel(value: Channel<LetRow>?): Int {
  return value?.let {
    async { it <- LetRow { id: 23 } }
    val row = <-it
    row.id
  } ?: -1
}
fn letAwaitReturn(value: String?): Int {
  return value?.let { await { return 11 } 22 } ?: -1
}
fn nestedLetAwaitReturn(): Int {
  return (1).let { count ->
    val text = "outer".let { await { return "inner" } "unreached" }
    count + text.length
  }
}
fn typedNull(): String {
  val absent: Profile? = null
  return absent?.let { it.name } ?: "absent"
}
`, generatedLetAssertions, StableIDs{ModelFields: map[string]map[string]int{"Profile": {"name": 1}, "LetRow": {"id": 1}}})
}

const generatedLetAssertions = `package generated

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type letResolver struct { calls []string; cause error }

func (r *letResolver) ReadOptional(_ context.Context, ch *chan int64) (int64, error) {
	if ch == nil { return -1, nil }
	if *ch == nil { return -2, nil }
	select {
	case val := <-*ch: return val, nil
	default: return -3, nil
	}
}

func (r *letResolver) Receiver(ctx context.Context, mode int64) (*Profile, error) {
	r.calls = append(r.calls, "receiver")
	if mode < 0 { return nil, r.cause }
	if mode == 0 { return nil, nil }
	return &Profile{Name: "Ada"}, nil
}
func (r *letResolver) Transform(ctx context.Context, value string) (string, error) {
	r.calls = append(r.calls, "transform")
	return value, r.cause
}
func (r *letResolver) Fallback(context.Context) (string, error) {
	r.calls = append(r.calls, "fallback")
	return "default", r.cause
}
func (r *letResolver) NativeChannel(_ context.Context, present bool) (*chan LetRow, error) {
	r.calls = append(r.calls, "channel")
	if !present { return nil, r.cause }
	ch := make(chan LetRow, 1)
	ch <- LetRow{Id: 19}
	return &ch, r.cause
}

func TestLetEvaluatesOnlyTheNeededPath(t *testing.T) {
	failure := errors.New("native failure")
	for _, sample := range []struct{
		name string
		mode int64
		failure error
		want string
		calls []string
	}{
		{"absent", 0, nil, "default", []string{"receiver", "fallback"}},
		{"present", 1, nil, "Ada", []string{"receiver", "transform"}},
		{"receiver error", -1, failure, "", []string{"receiver"}},
		{"transform error", 1, failure, "", []string{"receiver", "transform"}},
		{"fallback error", 0, failure, "", []string{"receiver", "fallback"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			resolver := &letResolver{cause: sample.failure}
			actual, err := (&App{Resolver: resolver}).lazy(t.Context(), sample.mode)
			if actual != sample.want || !errors.Is(err, sample.failure) || !slices.Equal(resolver.calls, sample.calls) {
				t.Fatalf("value=%q err=%v calls=%v", actual, err, resolver.calls)
			}
		})
	}
}

func TestLetPreservesScopeAndTypes(t *testing.T) {
	ctx := t.Context()
	app := &App{}
	if value, err := app.preview(ctx, &Profile{Name: "Ada"}); value != "Ada" || err != nil { t.Fatal(value, err) }
	if value, err := app.preview(ctx, nil); value != "" || err != nil { t.Fatal(value, err) }
	if value, err := app.control(ctx, "outer"); value != "prefixouter" || err != nil { t.Fatal(value, err) }
	if value, err := app.measure(ctx, nil); value != -1 || err != nil { t.Fatal(value, err) }
	if value, err := app.measure(ctx, []int64{}); value != 0 || err != nil { t.Fatal(value, err) }
	if value, err := app.typedNull(ctx); value != "absent" || err != nil { t.Fatal(value, err) }
	if value, err := app.nested(ctx, &Profile{Name: "Ada"}); value != "prefixAda" || err != nil { t.Fatal(value, err) }
	if value, err := app.nullableResult(ctx, &Profile{}, nil); value != "default" || err != nil { t.Fatal(value, err) }
	if value, err := app.nullableScalar(ctx, new(int64(0))); value == nil || *value != 1 || err != nil { t.Fatal(value, err) }
	if value, err := app.nullableScalar(ctx, nil); value != nil || err != nil { t.Fatal(value, err) }
}

func TestLetPreservesChannelAndAwaitBoundaries(t *testing.T) {
	ctx := t.Context()
	app := &App{}
	if value, err := app.nullableChannel(ctx, nil); value != -1 || err != nil { t.Fatal(value, err) }
	ch := make(chan int64, 1)
	ch <- 9
	if value, err := app.nullableChannel(ctx, ch); value != 9 || err != nil { t.Fatal(value, err) }
	if value, err := app.channelResult(ctx, nil); value != nil || err != nil { t.Fatal(value, err) }
	if value, err := app.channelResult(ctx, new("ready")); err != nil || value == nil || <-value != 42 { t.Fatal(value, err) }
	if value, err := app.defaultChannel(ctx, nil); value != 17 || err != nil { t.Fatal(value, err) }
	if value, err := app.defaultChannel(ctx, new("ready")); value != 17 || err != nil { t.Fatal(value, err) }
	rows := make(chan *LetRow)
	if value, err := app.asyncChannel(ctx, rows); value != 23 || err != nil { t.Fatal(value, err) }
	if value, err := app.letAwaitReturn(ctx, new("ready")); value != 11 || err != nil { t.Fatal(value, err) }
	if value, err := app.letAwaitReturn(ctx, nil); value != -1 || err != nil { t.Fatal(value, err) }
	if value, err := app.nestedLetAwaitReturn(ctx); value != 6 || err != nil { t.Fatal(value, err) }
}

func TestLetPreservesNativeChannelValues(t *testing.T) {
	ctx := t.Context()
	resolver := &letResolver{}
	app := &App{Resolver: resolver}
	if got, err := app.readAbsent(ctx); got != -1 || err != nil { t.Fatal(got, err) }
	if got, err := app.readMaybe(ctx, nil); got != -1 || err != nil { t.Fatal(got, err) }
	ch := make(chan int64, 2)
	ch <- 7
	ch <- 9
	if got, err := app.readMaybe(ctx, ch); got != 7 || err != nil { t.Fatal(got, err) }
	if got, err := app.readPresent(ctx, ch); got != 9 || err != nil { t.Fatal(got, err) }
	if len(ch) != 0 { t.Fatal("channel identity lost at the native boundary") }
	if value, err := app.nativeChannelValue(ctx, true); value != 19 || err != nil { t.Fatal(value, err) }
	if value, err := app.nativeChannelValue(ctx, false); value != -1 || err != nil { t.Fatal(value, err) }
	if !slices.Equal(resolver.calls, []string{"channel", "channel"}) { t.Fatal(resolver.calls) }
}
`
