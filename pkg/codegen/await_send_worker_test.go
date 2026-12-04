package codegen

import (
	"strings"
	"testing"
)

func TestAwaitSendWorkerUsesPrivateModuleLocalName(t *testing.T) {
	const declarations = `type _luxoAwaitSend0 { id: Int }
model Entry @noTime { id: Int @id value: Int }
fn _luxoAwaitSend1(): Int { return 77 }
fn produce(signal: Channel<Int>, row: Entry): Int {
 row.value += 1
 val updated = row.value
 signal <- 1
 return updated
}

fn ordinary(signal: Channel<Int>, row: Entry): Int { return produce(signal, row) }
fn first(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (read, written) = await { Entry.where(id: left.value).count() produce(signal, right) }
 return read + written
}
`
	const apiCaller = `api fromAPI(): Int {
 val row = Entry { id: 1 value: 3 }
 val signal: Channel<Int> = Channel(1)
 val (read, written) = await { Entry.where(id: row.value).count() produce(signal, row) }
 return read + written
}`
	const secondCaller = `fn second(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val _luxoAwaitSend2 = 1
 val (read, written) = await { Entry.where(id: left.value).count() produce(signal, right) }
 return read + written + _luxoAwaitSend2
}`
	ids := StableIDs{ModelFields: map[string]map[string]int{
		"_luxoAwaitSend0": {"id": 1}, "Entry": {"id": 1, "value": 2},
	}, APIs: map[string]int{"fromAPI": 1}}
	generator := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
	repeated := declarations + secondCaller
	for _, sample := range []struct {
		pkg, source string
		worker      bool
	}{
		{"firstmodule", repeated, true},
		{"secondmodule", declarations, false},
		{"thirdmodule", strings.Replace(repeated, "signal <- 1", "signal <- 9", 1), true},
		{"querymodule", strings.Replace(repeated, "row.value += 1", "val query = Entry.where(id: row.value)\n row.value += 1", 1), false},
		{"receiver", strings.Replace(repeated, "signal <- 1\n return updated", "val received = <-signal\n return updated + received", 1), false},
		{"localname", strings.ReplaceAll(repeated, "updated", "ctxValue"), false},
		{"apicaller", declarations + apiCaller, true},
		{"namedcaller", strings.ReplaceAll(repeated, "produce(signal, right)", "produce(row: right, signal: signal)"), true},
	} {
		result := analyzePermissionFixture(t, sample.source)
		if len(result.Errors) != 0 {
			t.Fatal(result.Errors)
		}
		output, err := generator.Generate(result, sample.pkg, nil)
		if err != nil {
			t.Fatal(err)
		}
		handler := string(output.Files["handler.gen.go"])
		if !strings.Contains(handler, "func (app *App) produce(ctx context.Context, signal chan int64, row *Entry) (_value int64, err error)") {
			t.Fatal("ordinary function signature changed")
		}
		if strings.Contains(handler, "func _luxoAwaitSend0(") || strings.Contains(handler, "func _luxoAwaitSend1(") {
			t.Fatal("generated worker name collides with a declaration")
		}
		if sample.worker {
			if strings.Count(handler, "_luxoAwaitSend2(") != 3 || strings.Count(handler, "func _luxoAwaitSend2(") != 1 {
				t.Fatalf("expected one worker and two calls in %s", sample.pkg)
			}
			if sample.pkg == "firstmodule" && strings.Count(handler, "_luxoAwaitSend2(signal, right, &_awaitGuard)") != 2 {
				t.Fatal("positional worker calls should use the existing local arguments")
			}
			if sample.pkg == "thirdmodule" {
				_, worker, _ := strings.Cut(handler, "func _luxoAwaitSend2(")
				worker, _, _ = strings.Cut(worker, "\n}\n")
				_, send, _ := strings.Cut(worker, "api.ChannelSendValue(")
				operands, _, _ := strings.Cut(send, ")")
				if !strings.HasSuffix(operands, ", 9") {
					t.Fatalf("expected the regenerated worker to send 9, got %q", operands)
				}
			}
			if sample.pkg == "namedcaller" && strings.Count(handler, "_luxoAwaitSend2(_argument") != 2 {
				t.Fatal("named worker calls must materialize source-ordered arguments before reordering")
			}
		} else if strings.Contains(handler, "_luxoAwaitSend2(") {
			t.Fatal("an unrelated handler retained a worker from another module")
		}
	}
}

func TestAwaitForwarderBindsPositionalArgumentsTogether(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int amount: Int? }
fn findCount(left: Entry, right: Entry): Int {
 val found = Entry.where(id: left.value, value: right.value).count()
 return found
}
fn updateAndSignal(signal: Channel<Int>, item: Entry): Int {
 item.value += 1
 signal <- 1
 return item.value
}
fn queryWithSwappedArguments(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (found, written) = await { findCount(right, left) updateAndSignal(signal, right) }
 return found * 10 + written
}
fn queryWithReservedResult(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (ctx, written) = await { findCount(right, left) updateAndSignal(signal, right) }
 return ctx * 10 + written
}
fn fixedCount(): Int {
 return Entry.where(id: 1, value: 0).count()
}
fn snapshotAndCount(row: Entry): Int {
 val before = row.value
 return before + fixedCount()
}
fn queryWithNoArgumentForwarder(row: Entry, signal: Channel<Int>): Int {
 val (found, written) = await { snapshotAndCount(row) updateAndSignal(signal, row) }
 return found * 10 + written
}
fn addAndSignal(signal: Channel<Int>, row: Entry, delta: Int? = null): Int {
 row.amount = delta
 row.value += 1
 val updated = row.value
 signal <- 1
 return updated
}
fn queryWithDefault(row: Entry, signal: Channel<Int>): Int {
 val (found, written) = await { Entry.where(id: 1, value: row.value).count() addAndSignal(signal, row) }
 return found * 10 + written
}
fn queryWithConvertedArgument(row: Entry, signal: Channel<Int>, delta: Int): Int {
 val (found, written) = await { Entry.where(id: 1, value: row.value).count() addAndSignal(signal, row, delta) }
 return found * 10 + written
}
fn queryWithNamedArgument(ctxEntry: Entry, signal: Channel<Int>, delta: Int): Int {
 val (found, written) = await { Entry.where(id: 1, value: ctxEntry.value).count() addAndSignal(row: ctxEntry, signal: signal, delta: delta) }
 return found * 10 + written
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2, "amount": 3}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	handler := string(output.Files["handler.gen.go"])
	if !strings.Contains(handler, "left, right := right, left") {
		t.Fatal("forwarded positional arguments must read the caller bindings together")
	}
	if !strings.Contains(handler, "found = _luxoParam") {
		t.Fatal("the forwarder should assign the caller's result slot outside its renamed local result")
	}
	if strings.Count(handler, "func _luxoAwaitSend") != 2 {
		t.Fatalf("expected distinct workers for fixed-arity and defaulted calls:\n%s", handler)
	}
	runGeneratedProtocolPackage(t, handler, `package generated

import (
 "context"
 "testing"
 "time"
)

type App struct { Entry *entryClient }
type Entry struct { Value int64; Amount *int64 }
type entryClient struct { release <-chan int64 }
type entryQuery struct { value int64; release <-chan int64 }
type intField struct{}
var EntryWhere struct { Id, Value intField }

func (intField) Eq(value int64) int64 { return value }
func (c *entryClient) Where(id, value int64) *entryQuery {
 return &entryQuery{value: id * 10 + value, release: c.release}
}
func (q *entryQuery) Count(ctx context.Context) (int64, error) {
 select {
 case <-q.release: return q.value, nil
 case <-ctx.Done(): return 0, ctx.Err()
 }
}
func TestSwappedArguments(t *testing.T) {
 for _, run := range []func(*App, context.Context, *Entry, *Entry, chan int64) (int64, error){
  (*App).queryWithSwappedArguments, (*App).queryWithReservedResult,
 } {
  for range 32 {
   signal := make(chan int64, 1)
   app := &App{Entry: &entryClient{release: signal}}
   left, right := &Entry{Value: 3}, &Entry{Value: 7}
   ctx, cancel := context.WithTimeout(t.Context(), time.Second)
   got, err := run(app, ctx, left, right, signal)
   cancel()
   if err != nil || got != 738 || left.Value != 3 || right.Value != 8 {
    t.Fatalf("swapped arguments yielded %d, %v with fields %d, %d", got, err, left.Value, right.Value)
   }
  }
 }
}
func TestArgumentFallbacks(t *testing.T) {
 for _, sample := range []struct {
  name string
  run func(*App, context.Context, *Entry, chan int64) (int64, error)
  amount int64
 }{
  {"default", (*App).queryWithDefault, 0},
  {"parameterless forwarder", (*App).queryWithNoArgumentForwarder, 99},
  {"conversion", func(app *App, ctx context.Context, row *Entry, signal chan int64) (int64, error) {
   return app.queryWithConvertedArgument(ctx, row, signal, 5)
  }, 5},
  {"named", func(app *App, ctx context.Context, row *Entry, signal chan int64) (int64, error) {
   return app.queryWithNamedArgument(ctx, row, signal, 5)
  }, 5},
 } {
  t.Run(sample.name, func(t *testing.T) {
   for range 32 {
    signal := make(chan int64, 1)
    app := &App{Entry: &entryClient{release: signal}}
    initialAmount := int64(99)
    row := &Entry{Value: 3, Amount: &initialAmount}
    ctx, cancel := context.WithTimeout(t.Context(), time.Second)
    got, err := sample.run(app, ctx, row, signal)
    cancel()
    if err != nil || got != 134 || row.Value != 4 {
     t.Fatalf("worker returned %d, %v and left value %d", got, err, row.Value)
    }
    if sample.amount == 0 && row.Amount != nil || sample.amount != 0 && (row.Amount == nil || *row.Amount != sample.amount) {
     t.Fatalf("worker stored %v, want amount %d (zero means NULL)", row.Amount, sample.amount)
    }
   }
  })
 }
}
`)
}
