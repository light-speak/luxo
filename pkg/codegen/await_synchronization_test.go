package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestAwaitStablePointerPairUsesAnUngatedGroupWhenDistinct(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn increase(item: Entry): Int { item.value += 1 return item.value }
fn writePair(left: Entry, right: Entry): Int {
 val (first, second) = await { increase(left) increase(right) }
 return first + second
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}}
	out, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	handler := string(out.Files["handler.gen.go"])
	if !strings.Contains(handler, "if left == right {") ||
		strings.Count(handler, "api.NewTaskGroup(ctx)") != 1 ||
		strings.Count(handler, "api.NewTaskPhase()") != 1 ||
		strings.Count(handler, "app.increase(") != 3 {
		t.Fatalf("expected one task group with conditional synchronization, got:\n%s", handler)
	}
}

func TestGeneratedAwaitPreservesChannelHandoffs(t *testing.T) {
	runGeneratedFixture(t, awaitHandoffs, awaitHandoffAssertions,
		StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}

func TestGeneratedAwaitPreservesForwardedNativeSnapshot(t *testing.T) {
	runGeneratedFixture(t, awaitHandoffs, awaitHandoffAssertions+awaitForwardedSnapshotAssertions,
		StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}

const awaitHandoffs = `model Entry @noTime { id: Int @id value: Int }
fn readValue(item: Entry): Int { return item.value }
fn increase(item: Entry): Int { item.value += 1 return item.value }
fn receiveAndUpdate(items: Channel<Entry>, offset: Int): Int {
 val received = <-items
 received.value += 1
 return received.value + offset
}
fn writeToChannel(items: Channel<Entry>, item: Entry, offset: Int): Int {
 val before = item.value
 items <- item
 return before + offset
}
fn forward(items: Channel<Entry>, item: Entry, offset: Int): Int {
 return writeToChannel(items, item, offset)
}
fn receiveByRange(items: Channel<Entry>): Int {
 var value = 0
 for item in items { item.value += 1 value = item.value }
 return value
}
fn sendAndClose(items: Channel<Entry>, item: Entry): Int {
 val value = writeToChannel(items, item, 0)
 items.close()
 return value
}
fn ranged(item: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 val (updated, sent) = await { receiveByRange(items) sendAndClose(items, item) }
 return updated * 10 + sent
}
fn meet(side: Int): Result<Int> @native
fn waitForCancel(item: Entry?): Result<Int> @native
fn waitForCancelValue(value: Int): Result<Int> @native
fn closeOnFailure(value: Int, signal: Channel<Int>): Result<Int> @native
fn awaitPeerSignal(signal: Channel<Int>): Int {
 val result = <-signal
 return result
}
fn receiveAfterFailure(item: Entry, other: Entry, signal: Channel<Int>): Int {
 val (first, second, third) = await { failAfterWrite(item) closeOnFailure(other.value, signal)? awaitPeerSignal(signal) }
 return first + second + third
}
fn cancelWaitingField(item: Entry): Int {
 val (first, second) = await { waitForCancelValue(item.id)? failAfterWrite(item) }
 return first + second
}
fn cancelWaitingDistinctModel(item: Entry, other: Entry): Int {
 val (first, second) = await { waitForCancelValue(other.value)? failAfterWrite(item) }
 return first + second
}
fn forwardWaitingScalar(other: Entry): Int {
 val value = other.value
 return waitForCancelValue(value)?
}
fn relayWaitingScalar(other: Entry): Int { return forwardWaitingScalar(other) + 1 }
fn cancelWaitingThroughFunction(item: Entry, other: Entry): Int {
 val (first, second) = await { relayWaitingScalar(other) failAfterWrite(item) }
 return first + second
}
fn computeWithForwardedSnapshot(item: Entry): Int {
 val (before, after) = await { relayWaitingScalar(item) increase(item) }
 return before * 10 + after
}
fn waitForModelSnapshot(item: Entry, tag: Int = 9): Result<Int> @native
fn cancelAfterNamedSnapshot(item: Entry): Int {
 val (first, second) = await { waitForModelSnapshot(tag: 2, item: item)? failAfterWrite(item) }
 return first + second
}
fn cancelAfterDefaultSnapshot(item: Entry): Int {
 val (first, second) = await { waitForModelSnapshot(item)? failAfterWrite(item) }
 return first + second
}
fn cancelWaitingInStandalone(item: Entry, other: Entry): Int {
 await {
  val _ = waitForCancelValue(other.value)?
  val _ = failAfterWrite(item)
 }
 return 0
}
fn readAfterSignal(signal: Channel<Int>, item: Entry): Int {
 val _ = <-signal
 return item.value
}
fn writeThenSignal(signal: Channel<Int>, item: Entry): Int {
 item.value += 1
 signal <- 1
 return 1
}
fn orderedHandoff(item: Entry, capacity: Int): Int {
 val signal: Channel<Int> = Channel(capacity)
 val (seen, sent) = await { readAfterSignal(signal, item) writeThenSignal(signal, item) }
 return seen * 10 + sent
}
fn sharedCaptureWithClock(): Int {
 var value = 1
 val (before, after) = await {
  when { true -> { val _ = now() value } else -> 0 }
  when { true -> { val _ = now() value += 1 value } else -> 0 }
 }
 return before * 10 + after
}
fn skipNativeInUnreachableBranches(item: Entry): Int {
 val (before, after) = await {
  when { false -> waitForCancel(item)? else -> item.value }
  when { true -> { item.value += 1 item.value } else -> waitForCancel(item)? }
 }
 return before * 10 + after
}
fn readAddressableModel(): Int {
 val item = Entry { id: 1, value: 1 }
 val (before, after) = await { item.value increase(item) }
 return before * 10 + after
}
fn failAfterWrite(item: Entry): Int {
 item.value += 1
 throw error.NotFound
}
fn writeIndependentEntries(item: Entry, other: Entry): Int {
 val (first, second) = await { increase(item) increase(other) }
 return first + second
}
fn failWhileIndependentPeerWrites(item: Entry, other: Entry): Int {
 val (first, second) = await { failAfterWrite(item) increase(other) }
 return first + second
}
fn cancelWaitingPeer(item: Entry): Int {
 val (first, second) = await { waitForCancel(item)? failAfterWrite(item) }
 return first + second
}
fn throughNative(): Int {
 var value = 1
 val (updated, sent) = await {
  when { true -> { meet(2)? value += 1 value } else -> 0 }
  when { true -> { val before = value meet(1)? before } else -> 0 }
 }
 return updated * 10 + sent
}
fn direct(item: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 val (updated, sent) = await { receiveAndUpdate(items, 0) writeToChannel(items, item, 0) }
 return updated * 10 + sent
}
fn aliased(item: Entry, capacity: Int): Int {
 val selected: Channel<Entry> = Channel(capacity)
 val items = selected
 val (updated, sent) = await { receiveAndUpdate(items, 0) forward(items, item, 0) }
 return updated * 10 + sent
}
fn inline(item: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 val (updated, sent) = await {
  when { true -> { val received = <-items received.value += 1 received.value } else -> 0 }
  when { true -> { val before = item.value items <- item before } else -> 0 }
 }
 return updated * 10 + sent
}
fn layered(item: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 var result = 0
 await {
  val old = readValue(item)
  val next = increase(item)
  val sent = forward(items, item, next)
  val updated = receiveAndUpdate(items, old)
  result = updated * 10 + sent
 }
 return result
}
fn resultLayerSnapshot(item: Entry): Int {
 val items: Channel<Entry> = Channel(0)
 var result = 0
 await {
  val initial = readValue(item)
  val updated = receiveAndUpdate(items, initial)
  val next = readValue(item)
  val sent = forward(items, item, next)
  val snapshot = readValue(item)
  result = updated * 100 + sent * 10 + snapshot
 }
 return result
}`

const awaitHandoffAssertions = `package generated

import (
 "context"
 "sync"
 "testing"
 "time"
)

type synchronizedResolver struct {
 ready chan struct{}
 seen chan int64
 completes bool
 closeSignal sync.Once
}
func (r *synchronizedResolver) CloseOnFailure(ctx context.Context, _ int64, signal chan int64) (int64, error) {
 <-ctx.Done()
 r.closeSignal.Do(func(){ close(signal) })
 return 0, ctx.Err()
}

func TestFailureStillReleasesChannelPeer(t *testing.T) {
 for _, capacity := range []int{0, 1} {
  ctx, cancel := context.WithTimeout(t.Context(), time.Second)
  resolver := &synchronizedResolver{}
  app := &App{Resolver: resolver}
  signal := make(chan int64, capacity)
  done := make(chan error, 1)
  item := &Entry{Id: 1, Value: 1}
  go func(){
   _, err := app.receiveAfterFailure(ctx, item, &Entry{Id: 2, Value: 10}, signal)
   done <- err
  }()
  select {
  case err := <-done:
   if err == nil || err.Error() != "NotFound" || item.Value != 2 {
    t.Errorf("capacity %d: failure = %v, final value %d", capacity, err, item.Value)
   }
  case <-ctx.Done():
   resolver.closeSignal.Do(func(){ close(signal) })
   <-done
   t.Errorf("capacity %d: native peer never released the receiver", capacity)
  }
  cancel()
 }
}

func (r *synchronizedResolver) Meet(ctx context.Context, side int64) (int64, error) {
 if side == 1 {
  close(r.ready)
  return 0, nil
 }
 select {
 case <-r.ready:
  return 0, nil
 case <-ctx.Done():
  return 0, ctx.Err()
 }
}

func (r *synchronizedResolver) WaitForCancel(ctx context.Context, _ *Entry) (int64, error) {
 <-ctx.Done()
 return 0, ctx.Err()
}

func (r *synchronizedResolver) WaitForCancelValue(ctx context.Context, value int64) (int64, error) {
 if r.seen != nil { r.seen <- value }
 if r.completes { return value + 10, nil }
 <-ctx.Done()
 return 0, ctx.Err()
}

func (r *synchronizedResolver) WaitForModelSnapshot(ctx context.Context, item Entry, tag int64) (int64, error) {
 r.seen <- item.Value * 10 + tag
 <-ctx.Done()
 return 0, ctx.Err()
}

func TestCancellationWithSeparateStorage(t *testing.T) {
 app := &App{Resolver: &synchronizedResolver{}}
 for _, test := range []struct {
  name string
  call func(context.Context, *Entry) (int64, error)
 }{
  {"different field", app.cancelWaitingField},
  {"different instance", func(ctx context.Context, item *Entry) (int64, error) {
   return app.cancelWaitingDistinctModel(ctx, item, &Entry{Id: 2, Value: 10})
  }},
  {"through ordinary forwarding function", func(ctx context.Context, item *Entry) (int64, error) {
   return app.cancelWaitingThroughFunction(ctx, item, &Entry{Id: 2, Value: 10})
  }},
  {"standalone declaration", func(ctx context.Context, item *Entry) (int64, error) {
   return app.cancelWaitingInStandalone(ctx, item, &Entry{Id: 2, Value: 10})
  }},
 } {
  t.Run(test.name, func(t *testing.T) {
   ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
   defer cancel()
   item := &Entry{Id: 1, Value: 1}
   if _, err := test.call(ctx, item); err == nil || err.Error() != "NotFound" || item.Value != 2 {
    t.Fatalf("peer failure = %v, final value %d; want NotFound, 2", err, item.Value)
   }
  })
 }
}

func TestBuiltinDoesNotSuppressCaptureOrdering(t *testing.T) {
 for range 16 {
  if got, err := (&App{}).sharedCaptureWithClock(t.Context()); err != nil || got != 12 {
   t.Fatalf("clock and capture = %d, %v; want 12, nil", got, err)
  }
 }
}

func TestSiblingFailureCancelsWaitingResolver(t *testing.T) {
 ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
 defer cancel()
 app := &App{Resolver: &synchronizedResolver{}}
 item := &Entry{Id: 1, Value: 1}
 if _, err := app.cancelWaitingPeer(ctx, item); err == nil || err.Error() != "NotFound" || item.Value != 2 {
  t.Fatalf("peer failure = %v, final value %d; want NotFound, 2", err, item.Value)
 }
}

func TestUnreachableNativeCalls(t *testing.T) {
 app := &App{}
 for range 16 {
  item := &Entry{Id: 1, Value: 1}
  if got, err := app.skipNativeInUnreachableBranches(t.Context(), item); err != nil || got != 12 || item.Value != 2 {
   t.Fatalf("unreachable native calls = %d, %v, %d; want 12, nil, 2", got, err, item.Value)
  }
 }
}

func TestAddressableModelCapture(t *testing.T) {
 for range 16 {
  if got, err := (&App{}).readAddressableModel(t.Context()); err != nil || got != 12 {
   t.Fatalf("model capture = %d, %v; want 12, nil", got, err)
  }
 }
}

func BenchmarkAwaitIndependentObjectWrites(b *testing.B) {
 app := &App{}
 first, second := &Entry{Id: 1}, &Entry{Id: 2}
 b.ReportAllocs()
 for b.Loop() {
  first.Value, second.Value = 1, 10
  got, err := app.writeIndependentEntries(b.Context(), first, second)
  if err != nil || got != 13 || first.Value != 2 || second.Value != 11 {
   b.Fatalf("independent writes = %d, %v, values %d and %d", got, err, first.Value, second.Value)
  }
 }
}

func TestAwaitRuntimeAliasStillOrdersWrites(t *testing.T) {
 app := &App{}
 for range 16 {
  item := &Entry{Id: 1, Value: 1}
  got, err := app.writeIndependentEntries(t.Context(), item, item)
  if err != nil || got != 5 || item.Value != 3 {
   t.Fatalf("aliased writes = %d, %v, final %d; want 5, nil, 3", got, err, item.Value)
  }
 }
}

func TestFailureDoesNotSkipIndependentWrite(t *testing.T) {
 app := &App{}
 for range 16 {
  item, other := &Entry{Id: 1, Value: 1}, &Entry{Id: 2, Value: 10}
  if _, err := app.failWhileIndependentPeerWrites(t.Context(), item, other); err == nil || err.Error() != "NotFound" || item.Value != 2 || other.Value != 11 {
   t.Fatalf("failure = %v, final values %d, %d; want NotFound, 2, 11", err, item.Value, other.Value)
  }
 }
}

func TestNativeHandoff(t *testing.T) {
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 app := &App{Resolver: &synchronizedResolver{ready: make(chan struct{})}}
 if got, err := app.throughNative(ctx); err != nil || got != 21 {
  t.Fatalf("native handoff = %d, %v; want 21, nil", got, err)
 }
}

func TestHandoffs(t *testing.T) {
 app := &App{}
 for _, test := range []struct{
  name string
  run func(context.Context, *Entry) (int64, error)
  want, final int64
 }{
  {"direct", app.direct, 21, 2},
  {"same object read after unbuffered signal", func(ctx context.Context, item *Entry) (int64, error) { return app.orderedHandoff(ctx, item, 0) }, 21, 2},
  {"same object read after buffered signal", func(ctx context.Context, item *Entry) (int64, error) { return app.orderedHandoff(ctx, item, 1) }, 21, 2},
  {"range-and-close", app.ranged, 21, 2},
  {"aliased-unbuffered", func(ctx context.Context, item *Entry) (int64, error){ return app.aliased(ctx, item, 0) }, 21, 2},
  {"aliased-buffered", func(ctx context.Context, item *Entry) (int64, error){ return app.aliased(ctx, item, 1) }, 21, 2},
  {"inline", app.inline, 21, 2},
  {"result-layers", app.layered, 44, 3},
  {"independent-snapshot-before-result-layer", app.resultLayerSnapshot, 321, 2},
 } {
  t.Run(test.name, func(t *testing.T) {
   item := &Entry{Id: 1, Value: 1}
   done := make(chan struct{})
   var got int64
   var err error
   go func(){
    got, err = test.run(t.Context(), item)
    close(done)
   }()
   select {
   case <-done:
    if err != nil || got != test.want || item.Value != test.final {
     t.Fatalf("handoff = %d, %v, %d; want %d, nil, %d", got, err, item.Value, test.want, test.final)
    }
   case <-time.After(3 * time.Second):
    t.Fatal("sender and receiver could not advance together")
   }
  })
 }
}
`

func BenchmarkGenerateAwaitChannelHandoffs(b *testing.B) {
	benchmarkBindingGeneration(b, []struct{ name, source string }{
		{"value-and-result-layers", awaitHandoffs},
	})
}

const awaitForwardedSnapshotAssertions = `
func TestSuccessfulForwardedNativeArithmetic(t *testing.T) {
 resolver := &synchronizedResolver{seen: make(chan int64, 1), completes: true}
 app := &App{Resolver: resolver}
 item := &Entry{Id: 1, Value: 1}
 got, err := app.computeWithForwardedSnapshot(t.Context(), item)
 if err != nil || got != 122 || item.Value != 2 {
  t.Fatalf("arithmetical forwarding = %d, %v, final %d; want 122, nil, 2", got, err, item.Value)
 }
 if seen := <-resolver.seen; seen != 1 {
  t.Fatalf("arithmetical forwarding read %d; want 1", seen)
 }
}

func TestForwardedNativeSnapshot(t *testing.T) {
 for _, tc := range []struct {
  name string
  run func(*App, context.Context, *Entry) (int64, error)
  want int64
 }{
  {"ordinary forwarding", func(app *App, ctx context.Context, item *Entry) (int64, error) {
   return app.cancelWaitingThroughFunction(ctx, item, item)
  }, 1},
  {"native model copy with named arguments", (*App).cancelAfterNamedSnapshot, 12},
  {"native model copy with a default argument", (*App).cancelAfterDefaultSnapshot, 19},
 } {
  t.Run(tc.name, func(t *testing.T) {
   for range 16 {
    resolver := &synchronizedResolver{seen: make(chan int64, 1)}
    app := &App{Resolver: resolver}
    item := &Entry{Id: 1, Value: 1}
    ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
    _, err := tc.run(app, ctx, item)
    cancel()
    if err == nil || err.Error() != "NotFound" || item.Value != 2 {
     t.Fatalf("peer failure = %v, final value %d", err, item.Value)
    }
    select {
    case seen := <-resolver.seen:
     if seen != tc.want { t.Fatalf("native saw %d; want snapshot %d", seen, tc.want) }
    default:
     t.Fatal("native resolver did not run")
    }
   }
  })
 }
}
`

func TestAwaitPrefixRequiresNonblockingArguments(t *testing.T) {
	native := &ast.FnDecl{Name: "nativeValue", Params: []*ast.ParamDecl{{Name: "input", Default: &ast.CallExpr{}}}}
	ignored := &ast.FnDecl{Name: "discard", Body: &ast.Block{}}
	throwing := &ast.FnDecl{
		Name: "throwing", ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{&ast.ThrowStmt{}}},
	}
	c := compiler{functions: map[string]*ast.FnDecl{"nativeValue": native, "discard": ignored, "throwing": throwing},
		nativeFunctions: map[string]bool{"nativeValue": true}}
	for _, item := range []struct {
		name  string
		value ast.Expr
	}{
		{"ordinary unary", &ast.UnaryExpr{Op: "-"}},
		{"call without a local declaration", &ast.CallExpr{Func: &ast.Ident{Name: "now"}}},
		{"concatenation", &ast.BinaryExpr{Op: "+", TypeTagged: ast.TypeTagged{TypeTag: "String"}}},
		{"nonliteral default", &ast.UnaryExpr{Op: "?", Value: &ast.CallExpr{Func: &ast.Ident{Name: native.Name}}}},
		{"non-native result", &ast.UnaryExpr{Op: "?", Value: &ast.CallExpr{Func: &ast.Ident{Name: "other"}}}},
		{"ordinary member", &ast.MemberExpr{Object: &ast.Ident{Name: "entry"}, Field: "amount", DeclaredField: true}},
		{"two effectful operands", &ast.BinaryExpr{Op: "+", Left: &ast.CallExpr{}, Right: &ast.CallExpr{}, TypeTagged: ast.TypeTagged{TypeTag: "Int"}}},
		{"void function", &ast.CallExpr{Func: &ast.Ident{Name: ignored.Name}}},
		{"function ending in a throw", &ast.CallExpr{Func: &ast.Ident{Name: throwing.Name}}},
	} {
		t.Run(item.name, func(t *testing.T) {
			if c.awaitPrefixFor(item.value) != nil {
				t.Fatal("inferred a completion point without a verified prefix")
			}
		})
	}
}

func TestAwaitForwardingRejectsIncompleteValueArmWithOpaqueCall(t *testing.T) {
	c := compiler{}
	arm := &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "value", Value: &ast.CallExpr{Func: &ast.Ident{Name: "opaque"}}},
	}}}
	sites := awaitForwardingSites{}
	if status := c.awaitForwardingWhenBody(arm, &sites, false, true); status != awaitForwardingBlocked || sites.hasSuspensions() {
		t.Fatalf("incomplete value arm produced a forwarding plan: status %d, sites %+v", status, sites)
	}
}

func TestAwaitFunctionEffectsRetainCompletedCalleeWrites(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn update(entry: Entry): Int { entry.value += 1 return entry.value }
fn forward(entry: Entry): Int { return update(entry) }`)
	if len(input.Errors) > 0 {
		t.Fatal(input.Errors)
	}
	file := input.Files[0]
	model := file.Models[0]
	c := compiler{
		models:    map[string]*ast.ModelDecl{model.Name: model},
		functions: map[string]*ast.FnDecl{"update": file.Functions[0], "forward": file.Functions[1]},
	}
	effects := c.newAwaitFunctionEffects()
	if !effects.summary(c.functions["update"]).writes || !effects.summary(c.functions["forward"]).writes {
		t.Fatal("a previously analyzed callee lost its write effect")
	}

	statement := file.Functions[0].Body.Stmts[0]
	lambda := &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{statement}}}
	if writes, _ := (&compiler{}).awaitTaskWrites([]ast.Stmt{
		&ast.ValStmt{Value: lambda}, &ast.ValStmt{Value: &ast.Literal{}},
	}, false); writes != awaitSharedWrites {
		t.Fatal("inline writes must be identified without callable analysis")
	}
}

func TestAwaitCaptureDistinguishesFreshStorageAndStringMethods(t *testing.T) {
	var captures awaitObjectCaptures
	if captures.shared(&ast.ObjectExpr{}, nil) {
		t.Fatal("a fresh object literal cannot alias an existing slot")
	}
	receiver := &ast.Ident{TypeTagged: ast.TypeTagged{TypeTag: "String"}}
	member := &ast.MemberExpr{Object: receiver, Field: "trim"}
	if !awaitLocalBuiltinMethod(member) {
		t.Fatal("generated string methods cannot wait for another task")
	}
	member.Field = "external"
	if awaitLocalBuiltinMethod(member) {
		t.Fatal("an unknown method cannot publish an early completion point")
	}
}

func TestAwaitCaptureUnifiesConvertibleScalarStorage(t *testing.T) {
	capture := awaitObjectCaptures{types: generationTypes{enums: map[string]bool{"Status": true}}}
	for _, pair := range [][2]string{{"Int", "Duration"}, {"String", "Status"}, {"Bytes", "JSON"}} {
		clear(capture.access)
		capture.recordAccess(pair[0], awaitObjectAccess{root: "row", write: true, inline: true})
		capture.record(pair[1], false)
		if len(capture.access) != 1 || capture.access[pair[0]] != (awaitObjectAccess{write: true}) {
			t.Fatalf("alias effects for %v: %+v", pair, capture.access)
		}
	}
}

func TestAwaitDiagnosticDependsOnTheWholeReachableGraph(t *testing.T) {
	capture := awaitObjectCaptures{types: generationTypes{enums: map[string]bool{"Status": true}}}
	fields := []*ast.FieldDecl{{Type: &ast.TypeRef{Name: "Status"}}}
	if !capture.inlineDiagnosticFields(fields) {
		t.Fatal("an inline enum has no mutable reference storage")
	}
	fields = append(fields, &ast.FieldDecl{Type: &ast.TypeRef{Name: "JSON"}})
	if capture.inlineDiagnosticFields(fields) {
		t.Fatal("a diagnostic can read a shared JSON backing buffer")
	}
}

func TestAwaitNativeArgumentMetadataRejectsMissingParameters(t *testing.T) {
	params := []*ast.ParamDecl{{Name: "first"}}
	position := 0
	if awaitParameter(params, "unknown", &position) != nil || position != 0 {
		t.Fatal("an unknown named argument must leave the positional cursor intact")
	}
	if parameter := awaitParameter(params, "", &position); parameter != params[0] {
		t.Fatal("the valid positional argument did not match its declaration")
	}
	if awaitParameter(params, "", &position) != nil {
		t.Fatal("an argument beyond the declaration has no capture metadata")
	}
}

func TestAwaitAggregateFusionPreservesAwaitEdges(t *testing.T) {
	group := awaitAggregateGroup{tasks: []awaitAggregate{{taskIndex: 0}, {taskIndex: 2}}}
	phases := make([]awaitTaskPhase, 3)
	phases[1].signal = "_ready"
	if !group.canFuseAwaitPhases(phases) {
		t.Fatal("an unrelated task's signal must not disable query fusion")
	}
	phases[2].waitFor = []string{"_ready"}
	if group.canFuseAwaitPhases(phases) {
		t.Fatal("query fusion must preserve the task's dependency")
	}
}

func TestAwaitDiagnosticResumesWithoutWaitingForAnUnrelatedWriter(t *testing.T) {
	read := awaitRegion{name: "Item", object: true}
	unrelated := awaitRegion{name: "Other", object: true}
	cuts := []awaitPhaseCut{{kind: awaitDiagnosticBoundary}, {}}
	phases := []awaitTaskPhase{{signal: "_ready", cut: cuts[0]}, {}}
	effects := []awaitTaskEffects{
		{accesses: []awaitAccess{{region: read}}},
		{accesses: []awaitAccess{{region: unrelated, write: true}}},
	}
	(&compiler{}).awaitDiagnosticContinuations(phases, cuts, effects)
	if len(phases[0].resumeAfter) != 0 || phases[1].signal != "" {
		t.Fatalf("unrelated writer became a continuation prerequisite: %+v", phases)
	}
}

func TestAwaitChannelSendWithEffectfulOperandDoesNotAdvertiseCompletion(t *testing.T) {
	input := analyzePermissionFixture(t, `
fn fetch(): Result<Int> @native
fn send(slot: Channel<Int>): Int {
 slot <- fetch()?
 return 0
}
fn call(slot: Channel<Int>): Int { return send(slot) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	file := input.Files[0]
	functions := make(map[string]*ast.FnDecl)
	for _, fn := range file.Functions {
		functions[fn.Name] = fn
	}
	c := compiler{functions: functions, nativeFunctions: map[string]bool{"fetch": true}}
	call := functions["call"].Body.Stmts[0].(*ast.ReturnStmt).Value
	if c.awaitPrefixFor(call) != nil {
		t.Fatal("a send with a blocking operand must retain its original evaluation and suspension points")
	}
}

func TestAwaitNativePhaseRejectsAnAbsentMarker(t *testing.T) {
	defer func() {
		if _, caught := recover().(*InternalCompilerError); !caught {
			t.Fatal("an unmarked native phase must fail as an internal compiler error")
		}
	}()
	(&compiler{}).emitAwaitSplitBody("", awaitTaskPhase{signal: "_ready"}, awaitPhaseCut{kind: awaitNativeBoundary})
}

func TestAwaitSuspensionRejectsInvalidGeneratedOffsets(t *testing.T) {
	for _, sample := range []struct {
		name  string
		sites []awaitSuspension
	}{
		{"missing", nil},
		{"outside body", []awaitSuspension{{beforeIO: 1, afterIO: 6}}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			defer func() {
				if _, ok := recover().(*InternalCompilerError); !ok {
					t.Fatal("an invalid suspension must fail as an internal compiler error")
				}
			}()
			(&compiler{}).emitAwaitSuspendingBody("stub", awaitTaskPhase{}, sample.sites)
		})
	}
}

func TestAwaitSealedCopySkipsAnUnknownOrNonInlinePayload(t *testing.T) {
	target := &ast.MemberExpr{Object: &ast.MemberExpr{
		Object: &ast.Ident{Name: "value"}, Field: "data", DeclaredField: true,
	}, Field: "id"}
	vars := map[string]valType{"value": {name: "Variant", sealedTag: 1}}
	generator := defaultGenerator()
	if binding, _ := sealedAssignmentCopy(target, vars, generator); binding != nil {
		t.Fatal("cannot copy a payload without its owner")
	}
	generator.sealed = &sealedPlan{declarations: map[string]*ast.SealedDecl{
		"Variant": {Name: "Variant", Variants: []*ast.SealedVariant{{
			Name: "Ready", Fields: []*ast.ParamDecl{{Name: "data", Type: &ast.TypeRef{Name: "Ref", Nullable: true}}},
		}}},
	}}
	generator.ids = StableIDs{ModelFields: map[string]map[string]int{"Variant": {"Ready": 1}}}
	if binding, _ := sealedAssignmentCopy(target, vars, generator); binding != nil {
		t.Fatal("a referenced payload does not create a copy of the sealed binding")
	}
}

func TestGeneratedAwaitChecksStorageBehindModelPointers(t *testing.T) {
	runGeneratedFixture(t, awaitModelAliasBoundaries, awaitModelAliasAssertions,
		StableIDs{ModelFields: map[string]map[string]int{
			"Node": {"id": 1, "parentId": 2, "parent": 3, "value": 4, "other": 5, "optional": 6, "elapsed": 7},
		}})
}

const awaitModelAliasBoundaries = `model Node @noTime {
 id: Int @id
 parentId: Int?
 parent: Node? @by(id, parentId)
 value: Int
 other: Int
 optional: Int?
 elapsed: Duration
}
fn persist(node: Node): Node { return node.save() }
fn readParent(node: Node): Int {
 val parent = node.parent ?: throw error.NotFound
 return parent.value
}
fn bumpParent(node: Node): Int {
 val parent = node.parent ?: throw error.NotFound
 parent.value += 1
 return parent.value
}
fn sharedParent(left: Node, right: Node): Int {
 val (before, after) = await { readParent(left) bumpParent(right) }
 return before * 10 + after
}
fn advance(node: Node, amount: Int): Int {
 node.value += amount
 return node.value
}
fn rebindParameter(node: Node, replacement: Node): Int {
 node = replacement
 node.value += 1
 return node.value
}
fn incrementRebound(node: Node): Int {
 node.value += 1
 return node.value
}
fn rebindForwardedParameter(node: Node, replacement: Node): Int {
 node = replacement
 return incrementRebound(node)
}
fn writeReboundParameter(left: Node, right: Node): Int {
 val (first, second) = await { rebindParameter(left, right) advance(right, 1) }
 return first * 10 + second
}
fn writeForwardedParameter(left: Node, right: Node): Int {
 val (first, second) = await { rebindForwardedParameter(left, right) advance(right, 1) }
 return first * 10 + second
}
fn optionalValue(node: Node): Int { return node.optional ?: 0 }
fn readOptionalAcrossObjects(left: Node, right: Node): Int {
 val (before, after) = await { optionalValue(right) advance(left, 1) }
 return before * 10 + after
}
fn scalarInputValue(value: Int?): Int { return value ?: 0 }
fn readAliasedScalarParameter(node: Node, value: Int?): Int {
 val (before, after) = await { scalarInputValue(value) advance(node, 1) }
 return before * 10 + after
}
fn incrementOptional(value: Int?): Int {
 var pointer = value
 if pointer != null { pointer += 1 return pointer ?: 0 }
 return 0
}
fn writeAliasedScalarParameter(node: Node, value: Int?): Int {
 val (before, after) = await { node.value incrementOptional(value) }
 return before * 10 + after
}
fn advanceElapsed(node: Node): Int {
 node.elapsed = 1ms
 return node.id
}
fn readDurationAsInt(node: Node, value: Int?): Int {
 val (before, id) = await { scalarInputValue(value) advanceElapsed(node) }
 return before * 10 + id
}
fn logNode(node: Node): Int { node.i return node.id }
fn logAliasingObject(left: Node, right: Node): Int {
 val (id, after) = await { logNode(right) advance(left, 1) }
 return id * 10 + after
}
fn advancePair(left: Node, right: Node): Int {
 val (first, second) = await { advance(amount: 1, node: left) advance(node: right, amount: 1) }
 return first + second
}
fn advanceThree(left: Node, middle: Node, right: Node): Int {
 val (first, second, third) = await { advance(left, 1) advance(middle, 1) advance(right, 1) }
 return first + second + third
}
fn writeAfterRebind(left: Node, right: Node): Int {
 var current = right
 val (ignored, first, second) = await {
  when { true -> { current = left 0 } else -> 0 }
  advance(current, 1)
  advance(left, 1)
 }
 return first + second
}
fn bindAfterMarker(left: Node, marker: Int): Node { return left }
fn advanceAfterValue(left: Node, dependency: Node): Int { return advance(left, 1) }
fn writeLayerAlias(left: Node, alias: Node): Int {
 var result = 0
 await {
  val marker = alias.value
  val alias = bindAfterMarker(left, marker)
  val first = advance(alias, 1)
  val second = advanceAfterValue(left, alias)
  result = first + second
 }
 return result
}
fn writeShadow(left: Node, right: Node): Int {
 val (first, second) = await {
  advance(left, 1)
  when { true -> { val right = left advance(right, 1) } else -> 0 }
 }
 return first + second
}
fn setSecondField(node: Node): Int {
 node.other = 42
 return node.other
}
fn writeTwoSaveFields(left: Node, right: Node): Int {
 val (first, second) = await { advance(left, 1) setSecondField(right) }
 return first + second
}`

const awaitModelAliasAssertions = `package generated

import (
 "context"
 "testing"
 "github.com/light-speak/luxo/pkg/lux/luxolog"
)

func TestStorageBehindPointers(t *testing.T) {
 previous := luxolog.GetLevel()
 defer luxolog.SetLevel(previous)
 if err := luxolog.SetLevel(luxolog.LevelInfo); err != nil { t.Fatal(err) }
 app := &App{}
 for range 16 {
  leaf := &Node{Id: 3, Value: 1}
  left, right := &Node{Id: 1, Value: 1, Parent: leaf}, &Node{Id: 2, Value: 10, Parent: leaf}
  if value, err := app.sharedParent(t.Context(), left, right); value != 12 || err != nil || leaf.Value != 2 {
   t.Fatalf("shared parent = %d, %v, final %d; want 12, nil, 2", value, err, leaf.Value)
  }
  if value, err := app.advancePair(t.Context(), left, right); value != 13 || err != nil || left.Value != 2 || right.Value != 11 {
   t.Fatalf("named distinct arguments = %d, %v", value, err)
  }
  left.Value = 1
  right.Optional = &left.Value
  if value, err := app.readOptionalAcrossObjects(t.Context(), left, right); value != 12 || err != nil || left.Value != 2 {
   t.Fatalf("scalar address inside a different model = %d, %v, final %d; want 12, nil, 2", value, err, left.Value)
  }
  left.Value = 1
  if value, err := app.readAliasedScalarParameter(t.Context(), left, &left.Value); value != 12 || err != nil || left.Value != 2 {
   t.Fatalf("scalar parameter into model storage = %d, %v, final %d; want 12, nil, 2", value, err, left.Value)
  }
  left.Value = 1
  if value, err := app.writeAliasedScalarParameter(t.Context(), left, &left.Value); value != 12 || err != nil || left.Value != 2 {
   t.Fatalf("scalar write followed model storage = %d, %v, final %d; want 12, nil, 2", value, err, left.Value)
  }
  left.Elapsed = 1
  if value, err := app.readDurationAsInt(t.Context(), left, (*int64)(&left.Elapsed)); value != 11 || err != nil || left.Elapsed != 1_000_000 {
   t.Fatalf("converted pointer into a duration field = %d, %v, final %d; want 11, nil, 1000000", value, err, left.Elapsed)
  }
  left.Value = 1
  if value, err := app.logAliasingObject(t.Context(), left, right); value != 22 || err != nil || left.Value != 2 {
   t.Fatalf("log through a shared nullable field = %d, %v, final %d; want 22, nil, 2", value, err, left.Value)
  }
  left.Value, right.Value = 1, 10
  if value, err := app.advanceThree(t.Context(), left, right, left); value != 16 || err != nil || left.Value != 3 || right.Value != 11 {
   t.Fatalf("nonadjacent shared argument = %d, %v", value, err)
  }
  left.Value, right.Value = 1, 10
  if value, err := app.writeAfterRebind(t.Context(), left, right); value != 5 || err != nil || left.Value != 3 || right.Value != 10 {
   t.Fatalf("rebound pointer = %d, %v", value, err)
  }
  for _, write := range []func(*App, context.Context, *Node, *Node) (int64, error){
   (*App).writeReboundParameter, (*App).writeForwardedParameter,
  } {
   left.Value, right.Value = 10, 1
   if value, err := write(app, t.Context(), left, right); value != 23 || err != nil || left.Value != 10 || right.Value != 3 {
    t.Fatalf("rebound parameter = %d, %v, final %d, %d", value, err, left.Value, right.Value)
   }
  }
  left.Value, right.Value = 1, 10
  if value, err := app.writeLayerAlias(t.Context(), left, right); value != 5 || err != nil || left.Value != 3 || right.Value != 10 {
   t.Fatalf("published shadowing result = %d, %v", value, err)
  }
  left.Value, right.Value = 1, 10
  if value, err := app.writeShadow(t.Context(), left, right); value != 5 || err != nil || left.Value != 3 || right.Value != 10 {
   t.Fatalf("shadowed pointer = %d, %v", value, err)
  }
  left.Value = 1
  if value, err := app.writeTwoSaveFields(t.Context(), left, left); value != 44 || err != nil || left.Other != 42 {
   t.Fatalf("same save-state word = %d, %v", value, err)
  }
 }
}
`
