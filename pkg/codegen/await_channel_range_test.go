package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestGeneratedAwaitChannelRange(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn drain(items: Channel<Entry>): Int {
 var result = 0
 for item in items {
  item.value += 1
  val updated = item.value
  result += updated
 }
 return result
}
fn paired(items: Channel<Entry>, row: Entry): Int {
 val (updated, read) = await { drain(items) row.value }
 return updated * 10 + read
}
fn drainConditional(items: Channel<Entry>, enabled: Boolean): Int {
 if enabled { for item in items { item.value += 1 } }
 return 0
}
fn pairedConditional(items: Channel<Entry>, row: Entry, enabled: Boolean): Int {
 val (ignored, read) = await { drainConditional(items, enabled) row.value }
 return read
}
fn drainLimited(items: Channel<Entry>): Int {
 var result = 0
 for item in items {
  if item.id == 1 { continue }
  item.value += 1
  result += item.value
  if item.id == 3 { break }
 }
 return result
}
fn pairedLimited(items: Channel<Entry>, row: Entry): Int {
 val (updated, read) = await { drainLimited(items) row.value }
 return updated * 10 + read
}
fn produce(items: Channel<Entry>, row: Entry): Int {
 row.value += 1
 items <- row
 items.close()
 return 1
}
fn siblingProducer(row: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 val (updated, sent) = await { drain(items) produce(items, row) }
 return updated * 10 + sent
}
fn failSibling(row: Entry): Int {
 row.value += 1
 throw error.NotFound
}
fn canceledRange(items: Channel<Entry>, row: Entry): Int {
 val (updated, failed) = await { drain(items) failSibling(row) }
 return updated + failed
}
fn failInBody(items: Channel<Entry>): Int {
 for item in items {
  item.value += 1
  throw error.NotFound
 }
 return 0
}
fn pairedFailure(items: Channel<Entry>, row: Entry): Int {
 val (updated, read) = await { failInBody(items) row.value }
 return updated + read
}
fn produceTwice(items: Channel<Entry>, row: Entry): Int {
 row.value += 1
 items <- row
 items <- row
 items.close()
 return 1
}
fn bodyFailureCancelsProducer(row: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 val (updated, sent) = await { failInBody(items) produceTwice(items, row) }
 return updated + sent
}
fn declarationFailureCancelsProducer(row: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 await {
  val _ = failInBody(items)
  val _ = produceTwice(items, row)
 }
 return 0
}
`, `package generated

import (
 "context"
 "errors"
 "testing"
 "time"

 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

func TestRangeReadsAndWritesSharedModels(t *testing.T) {
 app := &App{}
 for range 64 {
  row := &Entry{Value:1}
  items := make(chan *Entry,1)
  items <- row
  close(items)
  got,err := app.paired(t.Context(),items,row)
  if (got!=21&&got!=22)||row.Value!=2||err!=nil {
   t.Fatalf("paired = %d, model = %+v, err = %v",got,row,err)
  }
 }
}

func TestRangeClosedChannelHasNoZeroIteration(t *testing.T) {
 app := &App{}
 items := make(chan *Entry)
 close(items)
 row := &Entry{Value:1}
 if got,err:=app.paired(t.Context(),items,row);got!=1||err!=nil {
  t.Fatalf("paired on closed channel = %d, %v",got,err)
 }
}

func TestRangeRetainsConditionalPhase(t *testing.T) {
 app := &App{}
 for _,enabled:=range []bool{false,true}{
  row := &Entry{Value:1}
  items := make(chan *Entry,1)
  items <- row
  close(items)
  got,err := app.pairedConditional(t.Context(),items,row,enabled)
  want:=int64(1)
  if enabled { want=2 }
  if err!=nil||row.Value!=want||(got!=1&&got!=want) {
   t.Fatalf("conditional range enabled=%v returned %d, model=%+v, error=%v",enabled,got,row,err)
  }
 }
}

func TestRangePreservesContinueAndBreak(t *testing.T) {
 app := &App{}
 skip, second, stop, leftover := &Entry{Id:1,Value:10}, &Entry{Id:2,Value:20}, &Entry{Id:3,Value:30}, &Entry{Id:4,Value:40}
 items := make(chan *Entry,4)
 for _,row:=range []*Entry{skip,second,stop,leftover} { items <- row }
 got,err := awaitRangeResult(t, func(ctx context.Context) (int64,error) { return app.pairedLimited(ctx,items,second) })
 if (got!=540&&got!=541)||skip.Value!=10||second.Value!=21||stop.Value!=31||leftover.Value!=40||len(items)!=1||err!=nil {
  t.Fatalf("limited range = %d, %v; values = %d,%d,%d,%d; remaining = %d",got,err,skip.Value,second.Value,stop.Value,leftover.Value,len(items))
 }
}

func TestRangeAllowsSiblingToProduceAndClose(t *testing.T) {
 app := &App{}
 row := &Entry{Value:1}
 got,err := awaitRangeResult(t, func(ctx context.Context) (int64,error) { return app.siblingProducer(ctx,row) })
 if got!=31||row.Value!=3||err!=nil {t.Fatalf("produced = %d, model = %+v, err = %v",got,row,err)}
}

func TestRangeStopsWaitingAfterSiblingError(t *testing.T) {
 app := &App{}
 row := &Entry{Value:1}
 items := make(chan *Entry)
 _,err := awaitRangeResult(t, func(ctx context.Context) (int64,error) { return app.canceledRange(ctx,items,row) })
 if !errors.Is(err,luxerrors.NotFound)||row.Value!=2 {t.Fatalf("canceled range: model = %+v, err = %v",row,err)}
}

func TestRangePreservesLoopBodyError(t *testing.T) {
 app := &App{}
 row := &Entry{Value:1}
 items := make(chan *Entry,1)
 items <- row
 _,err := awaitRangeResult(t, func(ctx context.Context) (int64,error) { return app.pairedFailure(ctx,items,row) })
 if !errors.Is(err,luxerrors.NotFound)||row.Value!=2 {t.Fatalf("loop error: model = %+v, err = %v",row,err)}
}

func TestRangeBodyFailureReleasesBlockedProducer(t *testing.T) {
 app := &App{}
 for _,run := range []func(context.Context,*Entry) (int64,error){app.bodyFailureCancelsProducer,app.declarationFailureCancelsProducer}{
  row := &Entry{Value:1}
  _,err := awaitRangeResult(t, func(ctx context.Context) (int64,error) { return run(ctx,row) })
  if !errors.Is(err,luxerrors.NotFound)||row.Value!=3 {t.Fatalf("producer cancellation: model = %+v, err = %v",row,err)}
 }
}

func awaitRangeResult(t *testing.T, run func(context.Context) (int64,error)) (int64,error) {
 t.Helper()
 ctx,cancel := context.WithTimeout(t.Context(),2*time.Second)
 defer cancel()
 type result struct { value int64; err error }
 done := make(chan result,1)
 go func() { value,err:=run(ctx); done<-result{value,err} }()
 select {
 case got:=<-done:
  return got.value,got.err
 case <-ctx.Done():
  t.Fatal("range and its sibling did not finish")
  return 0,nil
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}

func TestAwaitChannelRangeLeavesOpaqueBodyUnphased(t *testing.T) {
	result := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn observe(item: Entry): Result<Int> @native
fn drain(items: Channel<Entry>): Int {
 for item in items {
  item.value += 1
  val _ = observe(item)?
 }
 return 0
}

fn paired(items: Channel<Entry>, row: Entry): Int {
 val (updated, read) = await { drain(items) row.value }
 return updated + read
}
fn forwardOpaque(item: Entry): Int { return observe(item)? }
fn drainWithOpaqueTail(items: Channel<Entry>, row: Entry): Int {
 for item in items { item.value += 1 }
 val _ = forwardOpaque(row)
 return 0
}
fn drainVerified(items: Channel<Entry>): Int {
 for item in items { item.value += 1 }
 return 0
}
fn pairedWithOpaqueTail(left: Channel<Entry>, right: Channel<Entry>, row: Entry): Int {
 val (first, second) = await { drainVerified(left) drainWithOpaqueTail(right, row) }
 return first + second
}
`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	config := GeneratorConfig{Driver: DriverPG, IDs: StableIDs{
		ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}},
	}}
	generated, err := Generate(result, "generated", config)
	if err != nil {
		t.Fatal(err)
	}
	handler := string(generated.Files["handler.gen.go"])
	if !strings.Contains(handler, "for item := range items {") || strings.Contains(handler, "api.ChannelRangeReceive") {
		t.Fatal("opaque range must keep ordinary lowering")
	}
}

func TestAwaitChannelRangeEffectChecksRequireCompleteSyntax(t *testing.T) {
	if awaitNonblockingLoopBody(nil) {
		t.Fatal("missing loop body was treated as safe while holding the lock")
	}
	ordinary := &ast.Ident{Name: "item"}
	if awaitNonblockingChannelClose(ordinary) {
		t.Fatal("an identifier was accepted as a channel close")
	}
	closeCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: ordinary, Field: "close"},
		Args: []*ast.NamedArg{{Value: ordinary}},
	}
	if awaitNonblockingChannelClose(closeCall) {
		t.Fatal("a close with an argument was treated as a known channel operation")
	}
}
