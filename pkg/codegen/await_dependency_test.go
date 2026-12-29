package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestAwaitDependencyCreatesOrderedBatches(t *testing.T) {
	source := `fn compute(): Int {
 var result = 0
 await { val first = 40 val second = first + 1 val third = second + 1 result = third }
 return result
}`
	input := analyzePermissionFixture(t, source)
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(output.Files["handler.gen.go"]), "api.NewTaskGroup(ctx)"); got != 3 {
		t.Fatalf("dependent tasks need three ordered batches, got %d", got)
	}
}

func TestGeneratedAwaitDependencyResults(t *testing.T) {
	runGeneratedFixture(t, awaitDependencySource, awaitDependencyAssertions,
		StableIDs{ModelFields: map[string]map[string]int{"Counter": {"id": 1, "value": 2}}})
}

func TestGeneratedAwaitCapturedBindings(t *testing.T) {
	runGeneratedFixture(t, awaitCapturedBindings, awaitCapturedAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Outcome":              {"Ready": 1, "Pending": 2},
		"Outcome.Ready":        {"value": 1},
		"Gauge":                {"value": 1},
		"Item":                 {"id": 1, "value": 2},
		"LeftRef":              {"node": 1, "next": 2},
		"RightRef":             {"node": 1},
		"InlineRecord":         {"gauge": 1},
		"WrappedItem":          {"WithNode": 1, "Empty": 2},
		"WrappedItem.WithNode": {"node": 1},
		"GaugeReading":         {"Ready": 1, "Missing": 2},
		"GaugeReading.Ready":   {"gauge": 1},
	}})
}

func TestGeneratedAwaitOrdinaryFunctionEffects(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id value: Int }
type LeftRef { node: Item }
type RightRef { node: Item }
fn readValue(item: Item): Int { return item.value }
fn increase(item: Item): Int { item.value += 1 return item.value }
fn failIncrease(item: Item): Int { item.value += 1 throw error.NotFound }
fn failAfterRecursing(item: Item, depth: Int): Int {
 if depth == 0 { return failIncrease(item) }
 return failAfterRecursing(item, depth - 1)
}
fn throughItem(item: Item): Item { return item }
fn throughWrapper(wrap: RightRef): Int { return readValue(wrap.node) }
fn throughTwoArguments(first: Item, second: Item): Int {
 increase(first)
 return readValue(second)
}
fn increaseReceived(items: Channel<Item>): Int {
 val item = <-items
 return increase(item)
}
fn throughChannel(items: Channel<Item>): Int { return increaseReceived(items) }
fn cycleLeft(wrap: LeftRef, depth: Int): Int {
 if depth == 0 {
  val alias = throughItem(wrap.node)
  return increase(alias)
 }
 return cycleRight(wrap, depth - 1)
}
fn cycleRight(wrap: LeftRef, depth: Int): Int {
 return cycleLeft(wrap, depth)
}
fn readScalar(input: Int?): Int { return input ?: 0 }
fn increaseScalar(input: Int?): Int {
 var alias = input
 if alias != null { alias += 1 return alias ?: 0 }
 return 0
}
fn readThenWrite(item: Item): Int {
 val alias = item
 val (before, after) = await { readValue(item) increase(alias) }
 return before * 10 + after
}
fn writeThenRead(item: Item): Int {
 var result = 0
 await {
  val after = increase(item)
  val observed = readValue(item)
  readValue(item)
  result = after * 10 + observed
 }
 return result
}
fn mixedAwait(item: Item): Int {
 val result = await {
  val before = readValue(item)
  val after = increase(item)
  before * 10 + after
 }
 return result
}
fn throughReferences(left: LeftRef, right: RightRef): Int {
 val (before, after) = await { throughWrapper(right) cycleRight(left, 2) }
 return before * 10 + after
}
fn throughAliasedArguments(item: Item): Int {
 val alias = item
 val (before, after) = await { readValue(item) throughTwoArguments(item, alias) }
 return before * 10 + after
}
fn throughReceivedAlias(item: Item, items: Channel<Item>): Int {
 val (before, after) = await { readValue(item) throughChannel(items) }
 return before * 10 + after
}
fn standaloneSingle(input: Int): Int {
 var result = input
 await { val _ = readScalar(null) }
 return result
}
fn scalarPointee(input: Int?): Int {
 val alias = input
 val (before, after) = await { readScalar(input) increaseScalar(alias) }
 return before * 10 + after
}
fn stopLaterWrite(item: Item): Int {
 var result = 0
 await {
  val first = failAfterRecursing(item, 2)
  val second = increase(item) + first
  result = second
 }
 return result
}
`, `package generated

import (
 "context"
 "testing"
)

func TestOrdinaryFunctionEffects(t *testing.T) {
 app := &App{}
 for _, tc := range []struct {
  name string
  call func(context.Context, *Item) (int64, error)
  want int64
 }{
  {"valued read then write", app.readThenWrite, 12},
  {"statement write then read", app.writeThenRead, 22},
  {"mixed", app.mixedAwait, 12},
  {"multiple arguments share storage", app.throughAliasedArguments, 12},
  {"channel payload aliases another argument", func(ctx context.Context, item *Item) (int64, error) {
   items := make(chan *Item, 1)
   items <- item
   return app.throughReceivedAlias(ctx, item, items)
  }, 12},
  {"wrapped aliases and recursive calls", func(ctx context.Context, item *Item) (int64, error) {
   return app.throughReferences(ctx, LeftRef{Node: item}, RightRef{Node: item})
  }, 12},
 } {
  t.Run(tc.name, func(t *testing.T) {
   for range 16 {
    item := &Item{Id: 1, Value: 1}
    got, err := tc.call(t.Context(), item)
    if err != nil || got != tc.want || item.Value != 2 {
     t.Fatalf("got %d, %v, final %d; want %d, nil, 2", got, err, item.Value, tc.want)
    }
   }
  })
 }
 if got, err := app.standaloneSingle(t.Context(), 42); err != nil || got != 42 {
  t.Fatalf("single task = %d, %v; want 42, nil", got, err)
 }
 for range 16 {
  input := int64(1)
  got, err := app.scalarPointee(t.Context(), &input)
  if err != nil || got != 12 || input != 2 {
   t.Fatalf("scalar pointee = %d, %v, final %d; want 12, nil, 2", got, err, input)
  }
  item := &Item{Id: 1, Value: 1}
  if _, err := app.stopLaterWrite(t.Context(), item); err == nil || item.Value != 2 {
   t.Fatalf("failed writer state = %d, %v; want final 2 and an error", item.Value, err)
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Item": {"id": 1, "value": 2}, "LeftRef": {"node": 1}, "RightRef": {"node": 1},
	}})
}

func TestAwaitIndependentOrdinaryFunctionEffectsUseOneGroup(t *testing.T) {
	source := `model LeftItem @noTime { id: Int @id value: Int }
model RightItem @noTime { id: Int @id value: Int }
fn plus(input: Int): Int { return input + 1 }
fn nativeRead(item: LeftItem): Result<Int> @native
fn nativeWrapper(item: LeftItem): Int { return nativeRead(item)? }
fn unused(item: LeftItem): Int { item.value += 1 return item.value }
fn bumpLeft(item: LeftItem): Int { item.value += 1 return item.value }
fn bumpRight(item: RightItem): Int { item.value += 1 return item.value }
fn independent(left: LeftItem, right: RightItem): Int {
 val (one, two, a, b) = await { plus(1) plus(2) bumpLeft(left) bumpRight(right) }
 return one + two + a + b
}
fn opaqueNative(left: LeftItem, right: RightItem): Int {
 val (a, b, c) = await { nativeWrapper(left) left.value bumpRight(right) }
 return a + b + c
}`
	input := analyzePermissionFixture(t, source)
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: StableIDs{ModelFields: map[string]map[string]int{
		"LeftItem": {"id": 1, "value": 2}, "RightItem": {"id": 1, "value": 2},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if groups := strings.Count(string(output.Files["handler.gen.go"]), "api.NewTaskGroup(ctx)"); groups != 2 {
		t.Fatalf("each of the two independent awaits should use one group, got %d groups", groups)
	}
}

func TestAwaitSkippedOrdinaryCallKeepsOneGroup(t *testing.T) {
	source := `model Item @noTime { id: Int @id value: Int }
fn bump(item: Item): Int { item.value += 1 return item.value }
fn readOnly(item: Item): Int {
 if false { val ignored = bump(item) }
 return item.value
}
fn independent(item: Item): Int {
 val (one, two, three) = await { readOnly(item) true || bump(item) > 0 item.value }
 return when { two -> one + three else -> 0 }
}`
	input := analyzePermissionFixture(t, source)
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Item": {"id": 1, "value": 2},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if groups := strings.Count(string(output.Files["handler.gen.go"]), "api.NewTaskGroup(ctx)"); groups != 1 {
		t.Fatalf("skipped writes should leave one parallel group, got %d", groups)
	}
}

func TestGeneratedAwaitTransfersModelOwnershipThroughChannel(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id value: Int }
fn receiveAndUpdate(items: Channel<Item>): Int {
 val received = <-items
 received.value += 1
 return received.value
}
fn transfer(items: Channel<Item>, item: Item): Int {
 items <- item
 return 1
}
fn handoff(item: Item): Int {
 val items: Channel<Item> = Channel(0)
 val (updated, sent) = await { receiveAndUpdate(items) transfer(items, item) }
 return updated * 10 + sent
}`, `package generated

import (
 "testing"
 "time"
)

func TestHandoff(t *testing.T) {
 item := &Item{Id: 1, Value: 1}
 done := make(chan struct{})
 var got int64
 var err error
 go func() {
  got, err = (&App{}).handoff(t.Context(), item)
  close(done)
 }()
 select {
 case <-done:
  if err != nil || got != 21 || item.Value != 2 {
   t.Fatalf("handoff = %d, %v, %d; want 21, nil, 2", got, err, item.Value)
  }
 case <-time.After(time.Second):
  t.Fatal("independent sender and receiver did not overlap")
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2}}})
}

func TestGeneratedAwaitReadsSealedComparisonPayload(t *testing.T) {
	runGeneratedFixture(t, `sealed Metric { Value(value: Int?) }
fn equal(left: Metric, right: Metric): Boolean { return left == right }
fn increase(input: Int?): Int {
 var alias = input
 if alias != null { alias += 1 return alias ?: 0 }
 return 0
}
fn compareAndChange(input: Int?): Int {
 val actual = Metric.Value(input)
 val expected = Metric.Value(1)
 val (matches, changed) = await { equal(actual, expected) increase(input) }
 return when { matches -> 10 + changed else -> changed }
}`, `package generated

import "testing"

func TestSealedPayload(t *testing.T) {
 for range 16 {
  input := int64(1)
  got, err := (&App{}).compareAndChange(t.Context(), &input)
  if err != nil || got != 12 || input != 2 {
   t.Fatalf("compare and write = %d, %v, %d; want 12, nil, 2", got, err, input)
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Metric": {"Value": 1}, "Metric.Value": {"value": 1}}})
}

func TestAwaitDependencyKeepsQueryFusionWithinBatch(t *testing.T) {
	source := `model Counter @noTime { id: Int @id value: Int }
fn compute(): Int { var result = 0 await {
 val first = 41
 val second = Counter.where(value: first).count()
 val third = Counter.where(value: first).count()
 result = second + third
} return result }`
	input := analyzePermissionFixture(t, source)
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG,
		IDs: StableIDs{ModelFields: map[string]map[string]int{"Counter": {"id": 1, "value": 2}}}})
	if err != nil {
		t.Fatal(err)
	}
	body := string(output.Files["handler.gen.go"])
	if strings.Count(body, "api.NewTaskGroup(ctx)") != 2 || !strings.Contains(body, ".AggregateBatch(gctx,") {
		t.Fatal("query dependency or same-batch aggregate fusion was lost", body)
	}
}

func BenchmarkGenerateAwaitDependencies(b *testing.B) {
	benchmarkBindingGeneration(b, []struct{ name, source string }{
		{"control", bindingGenerationControls[0].source},
		{"chain", `fn compute(): Int { var result = 0 await { val first = 40 val second = first + 1 val third = second + 1 result = third } return result }`},
		{"closure", `fn compute(): Int { var result = 0 await { val first = 41 val values = [1].map { first + it } for value in values { result = value } } return result }`},
		{"ordered", `fn compute(): Int { var result = 0 await { val first = 41 result = first val second = result + 1 result = second } return result }`},
		{"captured-write", `fn compute(): Int {
  var count = 1
  val (before, after) = await { count when { true -> { count += 1 count } else -> 0 } }
  return before + after
}`},
		{"captured-member-write", `model Entry @noTime { id: Int @id value: Int }
fn compute(item: Entry): Int {
  val alias = item
  val (before, after) = await { item.value when { true -> { alias.value += 1 alias.value } else -> 0 } }
  return before + after
}`},
		{"captured-pointee-write", `fn compute(input: Int?): Int {
  var alias = input
  if input != null && alias != null {
   val (before, after) = await { input when { true -> { alias += 1 alias ?: 0 } else -> 0 } }
   return before + after
  }
  return 0
}`},
	})
}

func BenchmarkGenerateAwaitFunctionEffects(b *testing.B) {
	benchmarkBindingGeneration(b, []struct{ name, source string }{
		{"no-await", `fn step(value: Int): Int { return value + 1 }
fn compute(value: Int): Int { return step(value) + step(value) }`},
		{"pure", `fn step(value: Int): Int { return value + 1 }
fn compute(value: Int): Int {
 val (one, two) = await { step(value) step(value) }
 return one + two
}`},
		{"shared", `model Entry @noTime { id: Int @id value: Int }
fn read(entry: Entry): Int { return entry.value }
fn bump(entry: Entry): Int { entry.value += 1 return entry.value }
fn compute(entry: Entry): Int {
 val alias = entry
 val (before, after) = await { read(entry) bump(alias) }
 return before + after
}`},
		{"recursive", `model Entry @noTime { id: Int @id value: Int }
fn read(entry: Entry): Int { return entry.value }
fn bump(entry: Entry, depth: Int): Int {
 if depth == 0 { entry.value += 1 return entry.value }
 return bump(entry, depth - 1)
}
fn compute(entry: Entry): Int {
 val (before, after) = await { read(entry) bump(entry, 4) }
 return before + after
}`},
		{"nullable", `fn read(input: Int?): Int { return input ?: 0 }
fn bump(input: Int?): Int {
 var alias = input
 if alias != null { alias += 1 return alias ?: 0 }
 return 0
}
fn compute(input: Int?): Int {
 val (before, after) = await { read(input) bump(input) }
 return before + after
}`},
	})
}

const awaitDependencySource = `
model Counter @noTime { id: Int @id value: Int }
fn rendezvous(index: Int): Result<Int> @native
fn first(mode: Int): Result<Int> @native
fn next(value: Int): Result<Int> @native
fn chain(): Int { var result = 0 await { val first = 40 val second = first + 1 val third = second + 1 result = third } return result }
fn shadow(value: Int): Int { var result = 0 await { val value = value + 1 val second = value + 1 result = second } return result }
fn nullable(): Int { var result = 0 await { val first: Int? = 41 val second = (first ?: 0) + 1 result = second } return result }
fn closure(): Int { var result = 0 await { val first = 41 val values = [1].map { first + it } for value in values { result = value } } return result }
fn ordered(): Int { var result = 0 await { val first = 41 result = first val second = result + 1 result = second } return result }
fn guarded(mode: Int): Int { var result = 0 await { val value = first(mode)? val second = next(value)? result = second } return result }
fn parallel(): Int { var result = 0 await { val first = rendezvous(1)? val second = first + 1 val third = rendezvous(2)? result = first + second + third } return result }
fn independent(value: Int): Int { var result = 0 await { val first = value + 1 val second = value + 2 result = first + second } return result }
fn objectValue(): Int { var result = 0 await { val item = Counter { id: 1, value: 41 } val second = item.value + 1 result = second } return result }
`

const awaitDependencyAssertions = `package generated
import("context";"errors";"runtime";"sync/atomic";"testing";"time")
var dependencyFailure=errors.New("dependency failed")
type dependencyResolver struct{ entered chan struct{}; release chan struct{}; calls atomic.Int32 }
func(r *dependencyResolver)Rendezvous(ctx context.Context,index int64)(int64,error){r.entered<-struct{}{};select{case <-r.release:return index,nil;case <-ctx.Done():return 0,ctx.Err()}}
func(r *dependencyResolver)First(ctx context.Context,mode int64)(int64,error){switch mode{case -1:return 0,dependencyFailure;case -2:panic("native dependency panic");case -3:runtime.Goexit()};return 41,nil}
func(r *dependencyResolver)Next(ctx context.Context,value int64)(int64,error){r.calls.Add(1);if err:=ctx.Err();err!=nil{return 0,err};return value+1,nil}
func TestDependencyValues(t *testing.T){
 old:=runtime.GOMAXPROCS(1);defer runtime.GOMAXPROCS(old)
 app:=&App{Resolver:&dependencyResolver{}}
 for name,call:=range map[string]func(context.Context)(int64,error){"chain":app.chain,"nullable":app.nullable,"closure":app.closure,"ordered":app.ordered,"object":app.objectValue}{
  t.Run(name,func(t *testing.T){for range 32{if got,err:=call(t.Context());err!=nil||got!=42{t.Fatalf("got %d, %v; want 42",got,err)}}})
 }
 if got,err:=app.shadow(t.Context(),40);err!=nil||got!=42{t.Fatal("shadow dependency",got,err)}
 if got,err:=app.independent(t.Context(),40);err!=nil||got!=83{t.Fatal("outer parameter created a false dependency",got,err)}
}
func TestDependentFailureStopsLaterBatches(t *testing.T){
 r:=&dependencyResolver{};app:=&App{Resolver:r}
 if _,err:=app.guarded(t.Context(),-1);!errors.Is(err,dependencyFailure){t.Fatal("failure lost",err)}
 if got:=r.calls.Load();got!=0{t.Fatal("dependent native call started after failed prerequisite",got)}
 for _,mode:=range []int64{-2,-3}{if _,err:=app.guarded(t.Context(),mode);err==nil||r.calls.Load()!=0{t.Fatal("abnormal prerequisite started a dependent task",mode,err)}}
 if got,err:=app.guarded(t.Context(),0);err!=nil||got!=42{t.Fatal("later batch reused canceled context",got,err)}
}
func TestIndependentTasksStayParallelAcrossDependencies(t *testing.T){
 ctx,cancel:=context.WithTimeout(t.Context(),2*time.Second);defer cancel()
 r:=&dependencyResolver{entered:make(chan struct{},2),release:make(chan struct{})};app:=&App{Resolver:r};done:=make(chan error,1)
 go func(){value,err:=app.parallel(ctx);if err==nil&&value!=5{err=errors.New("incorrect dependency result")};done<-err}()
 for range 2{select{case <-r.entered:case <-ctx.Done():t.Fatal("independent tasks were serialized",ctx.Err())}}
 close(r.release);if err:=<-done;err!=nil{t.Fatal(err)}
}
func BenchmarkAwaitIndependent(b *testing.B){app:=&App{};ctx:=b.Context();b.ReportAllocs();for b.Loop(){if value,err:=app.independent(ctx,40);err!=nil||value!=83{b.Fatal(value,err)}}}
func BenchmarkAwaitDependencyChain(b *testing.B){app:=&App{};ctx:=b.Context();b.ReportAllocs();for b.Loop(){if value,err:=app.chain(ctx);err!=nil||value!=42{b.Fatal(value,err)}}}
`

const awaitCapturedBindings = `
sealed Outcome { Ready(value: Int) Pending }
type Gauge { value: Int }
model Item @noTime { id: Int @id value: Int }
type LeftRef { node: Item? next: LeftRef? }
type RightRef { node: Item? }
type InlineRecord { gauge: Gauge }
sealed WrappedItem { WithNode(node: Item) Empty }
sealed GaugeReading { Ready(gauge: Gauge) Missing }
fn meet(value: Int): Result<Int> @native
fn readLeaf(item: Item): Int { return item.value }
fn forward(item: Item): Item { return item }
fn readLeft(ref: LeftRef): Int { return ref.node?.value ?: 0 }
fn readGauge(gauge: Gauge): Int { return gauge.value }
fn readWrapped(box: WrappedItem): Int {
 return when(box) { is WithNode -> box.node.value is Empty -> 0 }
}
fn payload(input: Outcome): Int {
 var current = input
 return when(current) {
  is Ready -> {
   val (amount, extra) = await {
    current.value
    when {
     true -> {
      current = Outcome.Pending()
      1
     }
     else -> 0
    }
   }
   amount + extra
  }
  is Pending -> 0
 }
}
fn declarations(): Int {
 var state = 10
 var total = 0
 await {
  val before = state
  val replacement = 5
  val write = when { true -> { state = replacement 1 } else -> 0 }
  val current = state
  val second = when { true -> { state += 2 3 } else -> 0 }
  total = before * 100 + write * 10 + current + second + state
 }
 return total
}
fn mixed(): Int {
 var state = 10
 val (first, second) = await {
  val replacement = 3
  when { true -> { state = replacement state } else -> 0 }
  state
 }
 return first * 10 + second
}
fn member(): Int {
 var gauge = Gauge { value: 1 }
 val (before, after) = await {
  gauge.value
  when { true -> { gauge.value = 2 gauge.value } else -> 0 }
 }
 return before * 10 + after
}
fn parameterAlias(item: Item): Int {
 val alias = item
 val (before, after) = await {
  item.value
  when { true -> { alias.value = 2 alias.value } else -> 0 }
 }
 return before * 10 + after
}
fn branchAlias(item: Item, other: Item, choose: Boolean): Int {
 val alias = when { choose -> item else -> other }
 val (before, after) = await {
  readLeaf(forward(item))
  when { true -> { alias.value = 2 alias.value } else -> 0 }
 }
 return before * 10 + after
}
fn localAlias(item: Item): Int {
 val (before, after) = await {
  item.value
  when { true -> { val alias = item alias.value = 2 alias.value } else -> 0 }
 }
 return before * 10 + after
}
fn shallowCopy(left: LeftRef): Int {
 val copy = left
 val (before, after) = await {
  left.node?.value ?: 0
  when {
   true -> {
    val alias = copy.node ?: throw error.NotFound
    alias.value = 2
    alias.value
   }
   else -> 0
  }
 }
 return before * 10 + after
}
fn commonLeaf(left: LeftRef, right: RightRef): Int {
 val (before, after) = await {
  readLeft(left)
  when {
   true -> {
    val alias = right.node ?: throw error.NotFound
    alias.value = 2
    alias.value
   }
   else -> 0
  }
 }
 return before * 10 + after
}
fn sealedLeaf(box: WrappedItem, item: Item): Int {
 val (before, after) = await {
  readWrapped(box)
  when { true -> { item.value = 2 item.value } else -> 0 }
 }
 return before * 10 + after
}
fn collectionLeaf(items: [Item], item: Item): Int {
 val (before, after) = await {
  items.map { it.value }.sumOf { it }
  when { true -> { item.value = 2 item.value } else -> 0 }
 }
 return before * 10 + after
}
fn inlineCopy(record: InlineRecord): Int {
 val alias = record
 val (before, after) = await {
  record.gauge
  when { true -> { alias.gauge.value = 2 alias.gauge.value } else -> 0 }
 }
 return before.value * 10 + after
}
fn assignPointee(record: InlineRecord): Int {
 val alias = record
 val (before, after) = await {
  record.gauge.value
  when { true -> { alias.gauge = Gauge { value: 2 } alias.gauge.value } else -> 0 }
 }
 return before * 10 + after
}
fn snapshotBeforeWrite(left: LeftRef, right: RightRef, out: Channel<Int>): Int {
 val (_, after) = await {
  when {
   true -> {
    async { out <- (left.node?.value ?: 0) }
    0
   }
   else -> 0
  }
  when {
   true -> {
    val alias = right.node ?: throw error.NotFound
    alias.value = 2
    alias.value
   }
   else -> 0
  }
 }
 return after
}
fn valueCopies(original: Gauge): Int {
 var copy = original
 val (before, after) = await {
  meet(readGauge(original) + readGauge(Gauge { value: 1 }) - 1)?
  when { true -> { copy.value = 2 meet(copy.value)? } else -> 0 }
 }
 return before + after
}
fn sealedValueCopies(input: GaugeReading): Int {
 return when(input) {
  is Ready -> {
   var alias = input
   val (before, after) = await {
    meet(input.gauge.value)?
    when { true -> { alias.gauge.value = 2 meet(alias.gauge.value)? } else -> 0 }
   }
   before + after
  }
  is Missing -> 0
 }
}
fn nullableSealedAlias(input: GaugeReading?): Int {
 val alias = input
 return when(input) {
  null -> 0
  is Ready -> {
   val (before, after) = await {
    input.gauge.value
    when(alias) {
     null -> 0
     is Ready -> { alias.gauge.value = 2 alias.gauge.value }
     is Missing -> 0
    }
   }
   before * 10 + after
  }
  is Missing -> 0
 }
}
fn concurrent(): Int {
 var state = 6
 val (before, changed, independent) = await {
  meet(state)?
  when { true -> { state += 1 1 } else -> 0 }
  meet(3)?
 }
 return before + changed + independent + state
}
fn shadowed(): Int {
 var state = 6
 val (first, second) = await {
  meet(state)?
  when { true -> { var state = 3 state += 1 meet(state)? } else -> 0 }
 }
 return first + second + state
}
fn failedWrite(): Int {
 var state = 6
 var result = 0
 await {
  val changed = when { true -> { state += 1 throw error.NotFound } else -> 0 }
  val observed = meet(state + changed)?
  result = observed
 }
 return result
}
fn nullableValue(input: Int?): Int { return input ?: 0 }
fn narrowedScalar(input: Int?): Int {
 var alias = input
 if input != null && alias != null {
  val (before, after) = await {
   input
   when { true -> { alias += 1 alias ?: 0 } else -> 0 }
  }
  return before * 10 + after
 }
 return 0
}
fn scalarPointerArgument(input: Int?): Int {
 var alias = input
 val (before, after) = await {
  nullableValue(input)
  when { true -> { if alias != null { alias += 1 return alias ?: 0 } 0 } else -> 0 }
 }
 return before * 10 + after
}
fn localScalarAlias(input: Int?): Int {
 val (before, after) = await {
  input ?: 0
  when {
   true -> {
    var alias = input
    if alias != null { alias += 1 return alias ?: 0 }
    0
   }
   else -> 0
  }
 }
 return before * 10 + after
}
fn compareNullableScalar(input: Int?): Int {
 var alias = input
 val (matched, after) = await {
  input == 1 && (when(input) { 1 -> true else -> false })
  when { true -> { if alias != null { alias += 1 return alias ?: 0 } 0 } else -> 0 }
 }
 return when { matched -> 10 + after else -> after }
}
fn scalarSnapshot(input: Int?, out: Channel<Int>): Int {
 var alias = input
 val (_, after) = await {
  when { true -> { async { out <- (input ?: 0) } 0 } else -> 0 }
  when { true -> { if alias != null { alias += 1 return alias ?: 0 } 0 } else -> 0 }
 }
 return after
}
fn scalarRebinding(input: Int?): Int {
 var alias = input
 val (changed, reset) = await {
  when {
   true -> {
    var result = 0
    if input != null {
     input += 1
     result = input ?: 0
    }
    meet(result)?
   }
   else -> 0
  }
  when { true -> { alias = 9 meet(9)? } else -> 0 }
 }
 return changed + reset
}
`

const awaitCapturedAssertions = `package generated
import (
 "context"
 "errors"
 "testing"
 "time"
)

type captureResolver struct { entered chan struct{}; release chan struct{} }
func (r *captureResolver) Meet(ctx context.Context, value int64) (int64, error) {
 r.entered <- struct{}{}
 select {
 case <-r.release:
  return value, nil
 case <-ctx.Done():
  return 0, ctx.Err()
 }
}

func TestAwaitCaptureValues(t *testing.T) {
 var input Outcome
 if err := input.ReadJSONInput([]byte("{\"Ready\":{\"value\":7}}")); err != nil {
  t.Fatal(err)
 }
 app := &App{}
 for _, tc := range []struct {
  name string
  call func(context.Context) (int64, error)
  want int64
 }{
  {"payload", func(ctx context.Context) (int64, error) { return app.payload(ctx, input) }, 8},
  {"declarations", app.declarations, 1028},
  {"mixed", app.mixed, 40},
  {"member", app.member, 12},
 } {
  t.Run(tc.name, func(t *testing.T) {
   for range 16 {
    if got, err := tc.call(t.Context()); err != nil || got != tc.want {
     t.Fatalf("got %d, %v; want %d", got, err, tc.want)
    }
   }
  })
 }
}

func TestIndependentCapturedTasksOverlap(t *testing.T) {
 for _, tc := range []struct {
  name string
  call func(*App, context.Context) (int64, error)
  want int64
 }{
  {"independent task after a writer", (*App).concurrent, 17},
  {"write under a local shadow", (*App).shadowed, 16},
  {"independent value copies", func(app *App, ctx context.Context) (int64, error) { return app.valueCopies(ctx, Gauge{Value: 1}) }, 3},
  {"sealed copy-on-write keeps values independent", func(app *App, ctx context.Context) (int64, error) {
   return app.sealedValueCopies(ctx, (GaugeReading{}).NewVariant1(Gauge{Value: 1}))
  }, 3},
  {"rebinding a nullable alias keeps tasks independent", func(app *App, ctx context.Context) (int64, error) {
   value := int64(1)
   return app.scalarRebinding(ctx, &value)
  }, 11},
 } {
  t.Run(tc.name, func(t *testing.T) {
   ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
   defer cancel()
   resolver := &captureResolver{entered: make(chan struct{}, 2), release: make(chan struct{})}
   done := make(chan error, 1)
   go func() {
    value, err := tc.call(&App{Resolver: resolver}, ctx)
    if err == nil && value != tc.want {
     err = errors.New("incorrect independent task result")
    }
    done <- err
   }()
   for range 2 {
    select {
    case <-resolver.entered:
    case <-ctx.Done():
     t.Fatal("independent task did not start", ctx.Err())
    }
   }
   close(resolver.release)
   if err := <-done; err != nil { t.Fatal(err) }
  })
 }
}

func TestAwaitAliasValues(t *testing.T) {
 for _, tc := range []struct {
  name string
  call func(*App, context.Context, *Item) (int64, error)
 }{
  {"model parameter alias", (*App).parameterAlias},
  {"merged and passed references", func(app *App, ctx context.Context, item *Item) (int64, error) {
   return app.branchAlias(ctx, item, &Item{Id: 2, Value: 9}, true)
  }},
  {"task-local alias", (*App).localAlias},
  {"shared leaf under shallow struct copy", func(app *App, ctx context.Context, item *Item) (int64, error) {
   return app.shallowCopy(ctx, LeftRef{Node: item})
  }},
  {"common leaf reached through different types", func(app *App, ctx context.Context, item *Item) (int64, error) {
   return app.commonLeaf(ctx, LeftRef{Node: item}, RightRef{Node: item})
  }},
  {"alias through a sealed payload", func(app *App, ctx context.Context, item *Item) (int64, error) {
   return app.sealedLeaf(ctx, (WrappedItem{}).NewVariant1(item), item)
  }},
  {"alias in a collection method receiver", func(app *App, ctx context.Context, item *Item) (int64, error) {
   return app.collectionLeaf(ctx, []*Item{item}, item)
  }},
 } {
  t.Run(tc.name, func(t *testing.T) {
   for range 16 {
    item := &Item{Id: 1, Value: 1}
    if got, err := tc.call(&App{}, t.Context(), item); err != nil || got != 12 || item.Value != 2 {
     t.Fatalf("read/write = %d, %v, %d; want 12, nil, 2", got, err, item.Value)
    }
   }
  })
 }
 for _, call := range []func(*App, context.Context, InlineRecord) (int64, error){(*App).inlineCopy, (*App).assignPointee} {
  record := InlineRecord{Gauge: &Gauge{Value: 1}}
  if got, err := call(&App{}, t.Context(), record); err != nil || got != 12 || record.Gauge.Value != 2 {
   t.Errorf("non-null pointer field = %d, %v, %d; want 12, nil, 2", got, err, record.Gauge.Value)
  }
 }
 reading := (GaugeReading{}).NewVariant1(Gauge{Value: 1})
 if got, err := (&App{}).nullableSealedAlias(t.Context(), &reading); err != nil || got != 12 || reading.AsVariant1().F1.Value != 2 {
  t.Fatalf("nullable sealed holder = %d, %v, %d; want 12, nil, 2", got, err, reading.AsVariant1().F1.Value)
 }
}

func TestAwaitSnapshotReadsReachableObjectBeforeWrite(t *testing.T) {
 item := &Item{Id: 1, Value: 1}
 out := make(chan int64, 1)
 ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
 defer cancel()
 got, err := (&App{}).snapshotBeforeWrite(ctx, LeftRef{Node: item}, RightRef{Node: item}, out)
 if err != nil || got != 2 {
  t.Fatalf("writer returned %d, %v; want 2, nil", got, err)
 }
 select {
 case original := <-out:
  if original != 1 { t.Fatalf("snapshot value = %d; want 1", original) }
 case <-ctx.Done():
  t.Fatal(ctx.Err())
 }
}

func TestFailedCapturedWriteStopsLaterRead(t *testing.T) {
 resolver := &captureResolver{entered: make(chan struct{}, 1), release: make(chan struct{})}
 close(resolver.release)
 if _, err := (&App{Resolver: resolver}).failedWrite(t.Context()); err == nil {
  t.Fatal("failed write did not report its error")
 }
 if len(resolver.entered) != 0 {
  t.Fatal("the dependent read started after a failed write")
 }
}

func TestAwaitNullableScalarAliases(t *testing.T) {
 app := &App{}
 for _, tc := range []struct {
  name string
  call func(context.Context, *int64) (int64, error)
 }{
  {"narrowed read", app.narrowedScalar},
  {"whole pointer argument", app.scalarPointerArgument},
  {"task-local alias and Elvis read", app.localScalarAlias},
  {"nullable comparison and match", app.compareNullableScalar},
 } {
  t.Run(tc.name, func(t *testing.T) {
   for range 16 {
    value := int64(1)
    got, err := tc.call(t.Context(), &value)
    if err != nil || got != 12 || value != 2 {
     t.Fatalf("got %d, %v, final %d; want 12, nil, 2", got, err, value)
    }
   }
  })
 }
 value := int64(1)
 out := make(chan int64, 1)
 ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
 defer cancel()
 got, err := app.scalarSnapshot(ctx, &value, out)
 if err != nil || got != 2 || value != 2 {
  t.Fatalf("writer got %d, %v, final %d; want 2, nil, 2", got, err, value)
 }
 select {
 case snapshot := <-out:
  if snapshot != 1 { t.Fatalf("got snapshot %d; want 1", snapshot) }
 case <-ctx.Done():
  t.Fatal(ctx.Err())
 }
}
`

func TestAwaitCanObserveScheduling(t *testing.T) {
	const header = `fn work(value: Int): Int { if value == 1 { throw error.NotFound } return value }
fn inspect(): Int {
`
	cases := []struct {
		name, body    string
		results, want bool
	}{
		{"empty", "await {} return 0", false, false},
		{"single", "return await { work(1) }", true, false},
		{"pure", "val (left, right) = await { 1 2 } return left + right", true, false},
		{"later effects", "val (left, right) = await { 0 work(1) } return left + right", true, true},
		{"first effects", "val (left, right) = await { work(1) 0 } return left + right", true, true},
		{"parallel statements", "await { val first = work(1) val second = work(2) } return 0", false, true},
		{"one dependency", "await { val first = work(1) val second = work(first) } return 0", false, false},
		{"plain calls", "await { work(1) work(2) } return 0", false, false},
		{"call barrier", "await { val first = work(1) work(first) val second = work(2) } return 0", false, false},
		{"assignment barrier", "var total = 0 await { val first = work(1) total = first val second = work(2) } return total", false, false},
		{"mixed independent", "return await { val first = work(1) work(2) }", true, true},
		{"mixed dependent", "return await { val first = work(1) work(first) }", true, false},
		{"destructured dependency", "await { val (_, first) = await { work(1) } val second = work(first) } return 0", false, false},
		{"discarded result", "await { val _ = work(1) val second = work(2) } return 0", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, header+tc.body+"\n}")
			var first *ast.AwaitExpr
			ast.WalkExprs(input.Files[0].Functions[1].Body, func(expr ast.Expr) {
				if first == nil {
					first, _ = expr.(*ast.AwaitExpr)
				}
			})
			if first == nil {
				t.Fatal("fixture has no await")
			}
			if got := AwaitCanObserveScheduling(first, tc.results); got != tc.want {
				t.Fatalf("scheduler sensitivity = %t, want %t", got, tc.want)
			}
		})
	}
	if AwaitCanObserveScheduling(nil, false) || AwaitCanObserveScheduling(&ast.AwaitExpr{}, false) {
		t.Fatal("await without a body has no parallel work")
	}
}
