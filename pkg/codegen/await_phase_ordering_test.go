package codegen

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestAwaitTerminalNativeKeepsItsOwnSuspension(t *testing.T) {
	call := &ast.CallExpr{Func: &ast.Ident{Name: "wait"}}
	expr := &ast.UnaryExpr{Op: "?", Value: call}
	c := &compiler{
		functions:       map[string]*ast.FnDecl{"wait": {Name: "wait"}},
		nativeFunctions: map[string]bool{"wait": true},
	}
	if prefix := c.awaitUnaryPrefix(expr, awaitForwardingSites{}, nil); prefix == nil || prefix.cut.kind != awaitNativeBoundary || prefix.call != call {
		t.Fatal("a lone terminal call must keep its single native boundary")
	}
	diagnostic := &ast.MemberExpr{Field: "i"}
	sites := awaitForwardingSites{diagnostics: []*ast.MemberExpr{diagnostic}}
	prefix := c.awaitUnaryPrefix(expr, sites, nil)
	if prefix == nil || prefix.cut.kind != awaitResumableBoundary || !prefix.splitsDiagnostic(diagnostic) || !prefix.splitsNative(call) {
		t.Fatal("the diagnostic and the terminal native wait must each release the task's memory guard")
	}
	forward := &ast.FnDecl{Name: "forward", ReturnType: &ast.TypeRef{Name: "Int"}, Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "value", Value: expr},
		&ast.ReturnStmt{Value: &ast.Ident{Name: "value"}},
	}}}
	if completion, next := c.planAwaitFunctionCompletion(forward, nil, false); completion != nil || next != nil {
		t.Fatal("a native wait must keep its suspension instead of becoming a checked completion prefix")
	}
}

func TestAwaitWholeWriterOrdersReaderWithoutBlockingPeers(t *testing.T) {
	shared := awaitRegion{name: "Row", object: true}
	writer := awaitAccess{region: shared, write: true}
	read := awaitAccess{region: shared}
	for _, sample := range []struct {
		name    string
		effects []awaitTaskEffects
		wait    bool
	}{
		{"independent source of progress", []awaitTaskEffects{{synchronizes: true}}, true},
		{"source of progress needs the reader's phase", []awaitTaskEffects{{accesses: []awaitAccess{writer}, synchronizes: true}}, false},
		{"detached work needs the reader's phase", []awaitTaskEffects{{accesses: []awaitAccess{writer}, advancesPeer: true}}, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			tasks := []awaitTask{
				{source: &ast.CallExpr{}},
				{source: &ast.BinaryExpr{
					Left:  &ast.Ident{Name: "item"},
					Op:    "+",
					Right: &ast.Literal{Kind: token.Int, Value: "1"},
				}},
				{source: &ast.CallExpr{}},
			}
			effects := append([]awaitTaskEffects{{accesses: []awaitAccess{writer}, synchronizes: true}, {accesses: []awaitAccess{read}}}, sample.effects...)
			phases := (&compiler{}).planAwaitPhases(tasks, effects)
			if len(phases) != len(tasks) {
				t.Fatal("the planner did not record the required phase")
			}
			if sample.wait {
				if len(phases[1].waitFor) != 1 || phases[1].waitFor[0] != phases[0].signal || phases[0].cut.kind != awaitWholeTask || len(phases[2].waitFor) != 0 {
					t.Fatalf("the reader must wait for writer completion while the independent peer stays runnable: %+v", phases)
				}
			} else if len(phases[1].waitFor) != 0 || len(phases[2].waitFor) != 1 || phases[2].waitFor[0] != phases[1].signal {
				t.Fatalf("a synchronizing peer's prerequisite cannot wait for the opaque writer: %+v", phases)
			}
		})
	}
}

func TestAwaitProgressPrerequisitesIncludeDiagnosticContinuations(t *testing.T) {
	phases := []awaitTaskPhase{
		{signal: "first"},
		{signal: "second", waitFor: []string{"first"}},
		{resumeAfter: []string{"second"}},
		{},
	}
	effects := []awaitTaskEffects{{}, {}, {diagnostic: true}, {}}
	progress := awaitProgressPrerequisites(phases, effects, nil)
	if !progress[0] || !progress[1] || !progress[2] || progress[3] {
		t.Fatalf("progress prerequisites = %v; only dependencies of the logger should stay runnable", progress)
	}
}

func TestAwaitCompletionPreludeKeepsReboundArgumentsBehindTheirWait(t *testing.T) {
	argument := awaitRegion{name: "denominator"}
	shared := awaitRegion{name: "Entry", object: true}
	prefix := &awaitPhasePrefix{completion: &awaitCompletionPrelude{after: &ast.ValStmt{}}}
	reader := awaitTask{body: "already prepared"}
	effects := []awaitTaskEffects{
		{accesses: []awaitAccess{{region: shared, write: true}}, synchronizes: true},
		{accesses: []awaitAccess{{region: argument}, {region: shared}}, cut: &awaitPhaseCut{prefix: prefix}},
		{accesses: []awaitAccess{{region: argument, write: true, rebound: true}}},
	}
	c := &compiler{}
	if got := c.awaitCompletionPreludeAt(reader, effects, 1, false); got != nil {
		t.Fatal("an argument reassigned by a peer cannot be part of the independent prefix")
	}
	effects[2].accesses[0].region.name = "independent"
	if got := c.awaitCompletionPreludeAt(reader, effects, 1, false); got != prefix {
		t.Fatal("an unrelated reassignment blocked the independent prefix")
	}
}

func TestAwaitIndependentWhenRejectionKeepsProgressDependencies(t *testing.T) {
	c := newCompiler(nil)
	c.vars["reject"] = valType{name: "Boolean"}
	flag := &ast.Ident{Name: "reject"}
	flag.SetTypeTag("Boolean")
	pattern := &ast.Literal{Kind: token.True}
	pattern.SetTypeTag("Boolean")
	shared := &ast.MemberExpr{Object: &ast.Ident{Name: "entry"}, Field: "value"}
	shared.SetTypeTag("Int")
	failure := &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "NotFound"}}
	branch := &ast.WhenExpr{Subject: flag, Branches: []*ast.WhenBranch{{Condition: pattern, Body: failure}}, Else: shared}
	for _, sample := range []struct {
		name   string
		phases []awaitTaskPhase
		wait   bool
		prefix bool
	}{
		{"independent reader", []awaitTaskPhase{{signal: "read"}, {}}, true, true},
		{"completion prerequisite", []awaitTaskPhase{{signal: "read"}, {waitFor: []string{"read"}}}, false, false},
		{"continuation prerequisite", []awaitTaskPhase{{signal: "read"}, {resumeAfter: []string{"read"}}}, false, false},
		{"existing memory guard", []awaitTaskPhase{{memoryLock: 1}, {}}, false, false},
		{"an already planned rejection can wait for another writer", []awaitTaskPhase{{cut: awaitPhaseCut{
			prefix: &awaitPhasePrefix{completion: &awaitCompletionPrelude{independentRejection: true}},
		}}, {}}, true, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			prefix, mayWait := c.awaitWriterObserver(awaitTask{source: branch}, sample.phases, []awaitTaskEffects{{advancesPeer: true}, {}}, 0, true)
			if mayWait != sample.wait || (prefix != nil) != sample.prefix {
				t.Fatalf("prefix present = %t, may wait = %t; want %t, %t", prefix != nil, mayWait, sample.prefix, sample.wait)
			}
		})
	}
	branch.Else = pattern
	if prefix := c.planAwaitIndependentWhenRejection(branch); prefix != nil {
		t.Fatal("a private result requires no shared-read continuation")
	}
	branch.Branches[0].Condition = shared
	if prefix := c.planAwaitIndependentWhenRejection(branch); prefix != nil {
		t.Fatal("a branch condition cannot read shared fields before the writer")
	}
	branch.Branches[0].Condition = pattern
	branch.Else = &ast.AsyncExpr{Body: &ast.Block{}}
	if prefix := c.planAwaitIndependentWhenRejection(branch); prefix != nil {
		t.Fatal("detached work might be required to complete the writer")
	}
	branch.Subject = shared
	if prefix := c.planAwaitIndependentWhenRejection(branch); prefix != nil {
		t.Fatal("branch selection cannot read shared fields before the writer")
	}
	failure.Value = &ast.MemberExpr{Object: &ast.Ident{Name: "entry"}, Field: "failure"}
	if c.awaitIndependentThrow(failure, nil) {
		t.Fatal("a rejection that reads a model field cannot precede the writer")
	}
}

func TestGeneratedAwaitWholeWriterAndDiagnosticNativeHandoff(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
error Rejected(detail: Int) { code: 422 message: "rejected" }
fn waitForSignal(gate: Channel<Int>): Result<Int> @native
fn opaqueWriter(entry: Entry, gate: Channel<Int>, early: Boolean): Int {
 if early { return entry.value }
 val _ = waitForSignal(gate)?
 entry.value += 1
 return entry.value
}
fn signalOnly(gate: Channel<Int>): Int { gate <- 1 return 1 }
fn observeValue(entry: Entry): Int {
 val observed = entry.value + 2
 return observed
}
fn startSignal(entry: Entry, gate: Channel<Int>): Int {
 val before = entry.value
 async { gate <- before }
 return before
}
fn forwardSignal(entry: Entry, gate: Channel<Int>): Int { return startSignal(entry, gate) }
fn cancelAfterReading(entry: Entry): Int {
 if entry.value == 1 { throw error.NotFound }
 return entry.value
}
fn cancelWithGuard(entry: Entry): Int {
 if entry.value == 1 { throw error.NotFound }
 return entry.value
}
fn waitAfterLogging(entry: Entry, gate: Channel<Int>): Int { entry.i return waitForSignal(gate)? }
fn writeThenSignal(entry: Entry, gate: Channel<Int>): Int { entry.value += 1 gate <- 1 return entry.value }
fn useOpaqueWriter(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, direct, observed, sent) = await { opaqueWriter(entry, gate, false) entry.value + 1 observeValue(entry) signalOnly(gate) }
 return changed * 1000 + direct * 100 + observed * 10 + sent
}
fn useOpaqueWriterWithConstantBranch(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when true {
   false -> { throw error.NotFound }
   else -> entry.value + 1
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useOpaqueWriterWithMatchingBranch(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  when false {
   false -> { throw error.NotFound }
   else -> entry.value + 1
  }
 }
 return changed + read
}
fn useOpaqueWriterWithScalarBranches(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, readInt, readString, readFloat, readDuration, sent) = await {
  opaqueWriter(entry, gate, false)
  when 01 { 2 -> { throw error.NotFound } else -> entry.value + 1 }
  when "in" { "out" -> { throw error.NotFound } else -> entry.value + 1 }
  when 1.25 { 2.25 -> { throw error.NotFound } else -> entry.value + 1 }
  when 1m { 30s -> { throw error.NotFound } else -> entry.value + 1 }
  signalOnly(gate)
 }
 return changed * 100000 + readInt * 10000 + readString * 1000 + readFloat * 100 + readDuration * 10 + sent
}
fn useOpaqueWriterWithConditionalRejection(entry: Entry, reject: Boolean): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when reject { true -> { throw error.NotFound } else -> entry.value + 1 }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useOpaqueWriterWithBoundConditionalRejection(entry: Entry, reject: Boolean): Int {
 val gate: Channel<Int> = Channel(0)
 var result = 0
 await {
  val changed = opaqueWriter(entry, gate, false)
  val read = when reject { true -> throw Rejected(detail: 1) else -> entry.value + 1 }
  val sent = signalOnly(gate)
  result = changed * 100 + read * 10 + sent
 }
 return result
}
fn useOpaqueWriterWithEarlyRejection(entry: Entry, reject: Boolean): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  when reject { true -> { throw error.NotFound } else -> entry.value + 1 }
 }
 return changed + read
}
fn readOrReject(entry: Entry, reject: Boolean): Int {
 val allowed = !reject
 return when allowed { false -> { throw error.NotFound } else -> entry.value + 1 }
}
fn forwardReadOrReject(entry: Entry, reject: Boolean): Int { return readOrReject(entry, reject) }
fn useForwardedConditionalRejection(entry: Entry, reject: Boolean): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  forwardReadOrReject(entry, reject)
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useForwardedEarlyRejection(entry: Entry, reject: Boolean): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) forwardReadOrReject(entry, reject) }
 return changed + read
}
fn useNullSubjectRejection(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when null {
   1 -> { throw error.NotFound }
   is Entry -> { throw error.NotFound }
   else -> entry.value + 1
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useOpaqueWriterWithDetachedPeer(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, before) = await { opaqueWriter(entry, gate, false) forwardSignal(entry, gate) }
 return changed * 10 + before
}
fn useOpaqueWriterWithCancelingPeer(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, before) = await { opaqueWriter(entry, gate, false) cancelAfterReading(entry) }
 return changed * 10 + before
}
fn useOpaqueWriterWithRejectingGuard(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, before) = await { opaqueWriter(entry, gate, false) cancelWithGuard(entry) }
 return changed * 10 + before
}
fn useLoggingTail(entry: Entry): Int {
 val gate: Channel<Int> = Channel(1)
 val (received, changed) = await { waitAfterLogging(entry, gate) writeThenSignal(entry, gate) }
 return received * 10 + changed
}`, `package generated

import (
 "context"
 "testing"
 "time"
)

type phaseOrderingResolver struct{}

func (phaseOrderingResolver) WaitForSignal(ctx context.Context, gate chan int64) (int64, error) {
 select {
 case value := <-gate: return value, nil
 case <-ctx.Done(): return 0, ctx.Err()
 }
}

func TestGeneratedPhaseOrdering(t *testing.T) {
 app := &App{Resolver: phaseOrderingResolver{}}
 for _, sample := range []struct {
  name string
  run func(context.Context, *Entry) (int64, error)
  want int64
 }{
  {"opaque writer", app.useOpaqueWriter, 2341},
  {"an unreachable literal branch cannot advance a peer", app.useOpaqueWriterWithConstantBranch, 231},
  {"unreachable Int, String, Float, and Duration arms preserve completion waits", app.useOpaqueWriterWithScalarBranches, 233331},
  {"a conditional rejection leaves the value arm ordered", func(ctx context.Context, e *Entry) (int64, error) { return app.useOpaqueWriterWithConditionalRejection(ctx, e, false) }, 231},
  {"a conditional rejection leaves the bound value arm ordered", func(ctx context.Context, e *Entry) (int64, error) { return app.useOpaqueWriterWithBoundConditionalRejection(ctx, e, false) }, 231},
  {"a forwarded conditional rejection leaves the value arm ordered", func(ctx context.Context, e *Entry) (int64, error) { return app.useForwardedConditionalRejection(ctx, e, false) }, 231},
  {"a null subject cannot reach non-null arms", app.useNullSubjectRejection, 231},
  {"opaque writer with detached peer", app.useOpaqueWriterWithDetachedPeer, 21},
  {"diagnostic followed by native wait", app.useLoggingTail, 12},
 } {
  t.Run(sample.name, func(t *testing.T) {
   for range 8 {
    ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
    entry := &Entry{Id: 1, Value: 1}
    got, err := sample.run(ctx, entry)
    cancel()
    if err != nil || got != sample.want || entry.Value != 2 {
     t.Fatalf("result = %d, %v, final field = %d; want %d, nil, 2", got, err, entry.Value, sample.want)
    }
   }
  })
 }
 for _, sample := range []struct {
  name string
  run func(context.Context, *Entry) (int64, error)
 }{
  {"opaque writer with canceling peer", app.useOpaqueWriterWithCancelingPeer},
  {"a matching literal branch cancels the blocked writer", app.useOpaqueWriterWithMatchingBranch},
  {"a private conditional rejection cancels the blocked writer", func(ctx context.Context, e *Entry) (int64, error) { return app.useOpaqueWriterWithEarlyRejection(ctx, e, true) }},
  {"a forwarded conditional rejection cancels a writer with no sender", func(ctx context.Context, e *Entry) (int64, error) { return app.useForwardedEarlyRejection(ctx, e, true) }},
  {"opaque writer with rejecting guard", app.useOpaqueWriterWithRejectingGuard},
 } {
  t.Run(sample.name, func(t *testing.T) {
   ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
   defer cancel()
   entry := &Entry{Id: 1, Value: 1}
   got, err := sample.run(ctx, entry)
   if err == nil || err.Error() != "NotFound" || entry.Value != 1 {
    t.Fatalf("result = %d, %v, final field = %d; want NotFound and unchanged field", got, err, entry.Value)
   }
  })
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}

func TestGeneratedAwaitCheckedPrefixFailureCancelsPeer(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn waitForSignal(gate: Channel<Int>): Result<Int> @native
fn opaqueWriter(entry: Entry, gate: Channel<Int>, early: Boolean): Int {
 if early { return entry.value }
 val _ = waitForSignal(gate)?
 entry.value += 1
 return entry.value
}
fn signalOnly(gate: Channel<Int>): Int { gate <- 1 return 1 }
fn checkedPart(denominator: Int): Int { return 1 / denominator }
fn checkedRead(entry: Entry, denominator: Int = 0): Int {
 val part = checkedPart(denominator)
 return entry.value + part
}
fn checkedInlineRead(entry: Entry, denominator: Int = 0): Int {
 return checkedPart(denominator) + entry.value
}
fn aliasCheckedReader(entry: Entry, denominator: Int): Int {
 return checkedInlineRead(entry, denominator)
}
fn aliasCheckedWithDefault(entry: Entry): Int {
 return aliasCheckedReader(entry: entry, denominator: 0)
}
fn aliasCheckedDeclaration(entry: Entry, denominator: Int): Int {
 return checkedRead(entry, denominator)
}
fn useAliasCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) aliasCheckedWithDefault(entry) }
 return changed + read
}
fn useAliasCheckedDeclaration(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) aliasCheckedDeclaration(entry, denominator) }
 return changed + read
}
fn useAliasCheckedWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) aliasCheckedReader(entry, denominator) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useCheckedInlinePeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedInlineRead(entry, denominator) }
 return changed + read
}
fn useCheckedInlineDefault(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedInlineRead(entry: entry) }
 return changed + read
}
fn plainInlineRead(entry: Entry): Int { return entry.value + 1 }
fn usePlainInlineWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) plainInlineRead(entry) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useCheckedInlineWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedInlineRead(entry, denominator: denominator) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedRead(entry, denominator) }
 return changed * 10 + read
}
fn useComputedArgumentPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedRead(entry, denominator + 0) }
 return changed + read
}
fn useNestedOperandPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) + entry.value + 1 }
 return changed + read
}
fn checkedSignedDefault(entry: Entry, denominator: Int = -0): Int {
 val part = checkedPart(denominator)
 return entry.value + part
}
fn useCheckedSignedDefault(entry: Entry, ignored: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedSignedDefault(entry: entry) }
 return changed + read
}
fn useCheckedWhenLogicalCondition(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  when {
   checkedPart(denominator) > 0 && entry.value > 0 -> entry.value
   else -> 0
  }
 }
 return changed + read
}
fn useCheckedLogicalRight(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  denominator == 0 && (checkedPart(denominator) + entry.value > 0)
 }
 if read { return changed }
 return 0
}
fn useCheckedStringPrefix(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  "x".repeat(denominator - 1) == "x" && entry.value > 0
 }
 if read { return changed }
 return 0
}
fn isZeroSeconds(value: Int): Boolean { return value.seconds == 0s }
fn useCheckedDurationPrefix(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  isZeroSeconds(-denominator + 9223372036854775807) && entry.value > 0
 }
 if read { return changed }
 return 0
}
fn useBothCheckedOperands(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  !(checkedPart(1) > 0 || entry.value > 0) != (checkedPart(denominator) + entry.value > 2)
 }
 if read { return changed }
 return 0
}
fn useBothOperandsWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  !(checkedPart(1) > 0 || entry.value > 0) != (checkedPart(denominator) + entry.value > 2)
  signalOnly(gate)
 }
 if read { return changed * 100 + 30 + sent }
 return 0
}
fn usePrivateFinalOperand(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  !(checkedPart(denominator) > 0 || entry.value > 1) == false
 }
 if read { return changed }
 return 0
}
fn useNestedSubjectPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  when checkedPart(denominator) + entry.value {
   3 -> 3
   else -> 0
  }
 }
 return changed * 10 + read
}
fn useNestedSubjectWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when checkedPart(denominator) + entry.value {
   3 -> 3
   else -> 0
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useUnprovenSubjectWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when entry.value {
   2 -> 3
   else -> 0
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useSharedArgumentWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedRead(entry, entry.value - 1) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn variadicRead(entry: Entry, ...values: Int): Int {
 val part = checkedPart(entry.value - 1)
 return entry.value + part
}
fn useVariadicReadWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) variadicRead(entry, denominator) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useStatementBodyWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when true {
   true -> entry.value + 1
   else -> 0
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useNullableWhenWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val missing: Int? = null
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when missing {
   null -> entry.value + 1
   else -> 0
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn privateStatementPrefix(denominator: Int): Int {
 var value = checkedPart(denominator)
 value += 1
 return value
}
fn useUnprovenCallWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) privateStatementPrefix(entry.value - 1) + 1 signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useCheckedDeclaration(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 await {
  val changed = opaqueWriter(entry, gate, false)
  val denominator: Int = checkedRead(entry, denominator)
 }
 return entry.value
}
fn useCheckedDefault(entry: Entry, ignored: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedRead(entry: entry) }
 return changed * 10 + read
}
fn useDirectCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) + entry.value }
 return changed * 10 + read
}
fn useLogicalAndCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) > 0 && entry.value > 0 }
 if read { return changed }
 return 0
}
fn useLogicalOrCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) < 0 || entry.value > 0 }
 if read { return changed }
 return 0
}
fn useCheckedReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedRead(entry, denominator) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useDirectReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) + entry.value signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}
fn useLogicalReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) > 0 && entry.value > 1 signalOnly(gate) }
 if read { return changed * 100 + 30 + sent }
 return 0
}
fn useShortCircuitReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) > 0 || checkedPart(entry.value - 2) > 0 signalOnly(gate) }
 if read { return changed * 100 + 30 + sent }
 return 0
}
fn useNestedShortCircuitReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  !(checkedPart(denominator) > 0 || entry.value == 1) == (entry.value != 2)
  signalOnly(gate)
 }
 if read { return changed * 100 + 30 + sent }
 return 0
}
fn useMembershipCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) in 0..entry.value }
 if read { return changed }
 return 0
}
fn useMembershipReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) checkedPart(denominator) in entry.value - 2..entry.value - 1 signalOnly(gate) }
 if read { return changed * 100 + 30 + sent }
 return 0
}
fn useWhenCheckedPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  when {
   checkedPart(1) < 0 -> entry.value
   checkedPart(denominator) > 0 -> entry.value
   else -> 0
  }
 }
 return changed * 100 + read
}
fn useWhenSubjectPeer(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read) = await {
  opaqueWriter(entry, gate, false)
  when checkedPart(denominator) {
   1 -> entry.value
   else -> 0
  }
 }
 return changed * 100 + read
}
fn useWhenReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when {
   checkedPart(denominator) < 0 -> 0
   entry.value == 1 -> 0
   else -> entry.value + checkedPart(denominator)
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useWhenElseReaderWithSender(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when {
   checkedPart(denominator) < 0 -> 0
   else -> entry.value + checkedPart(denominator)
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn useWhenAfterSkippedRead(entry: Entry, denominator: Int): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await {
  opaqueWriter(entry, gate, false)
  when {
   checkedPart(denominator) < 0 && entry.value > 0 -> 0
   else -> entry.value + checkedPart(denominator)
  }
  signalOnly(gate)
 }
 return changed * 100 + read * 10 + sent
}
fn readWithSharedDenominator(entry: Entry): Int {
 val part = 10 / entry.value
 return entry.value + part
}
fn useSharedDenominator(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, read, sent) = await { opaqueWriter(entry, gate, false) readWithSharedDenominator(entry) signalOnly(gate) }
 return changed * 100 + read * 10 + sent
}`, `package generated

import (
 "context"
 "errors"
 "testing"
 "time"

 apperrors "github.com/light-speak/luxo/pkg/lux/errors"
)

type phaseOrderingResolver struct{}
func (phaseOrderingResolver) WaitForSignal(ctx context.Context, gate chan int64) (int64, error) {
 select {
 case value := <-gate: return value, nil
 case <-ctx.Done(): return 0, ctx.Err()
 }
}

func TestCheckedAwaitPrefix(t *testing.T) {
 app := &App{Resolver: phaseOrderingResolver{}}
 for _, sample := range []struct {
  name string
  run func(context.Context, *Entry, int64) (int64, error)
 }{
  {"forwarding through two helpers keeps the inner checked prefix", app.useAliasCheckedPeer},
  {"a forwarded checked declaration waits in its own scope", app.useAliasCheckedDeclaration},
  {"checked single-return reader cancels the blocked writer", app.useCheckedInlinePeer},
  {"checked single-return reader uses its default before waiting", app.useCheckedInlineDefault},
  {"value failure cancels the blocked writer", app.useCheckedPeer},
  {"the skipped left read does not delay the checked right operand", app.useBothCheckedOperands},
  {"an outer private operand keeps its nested check", app.usePrivateFinalOperand},
  {"a nested checked when subject can reject before reading", app.useNestedSubjectPeer},
  {"value failure for computed helper argument", app.useComputedArgumentPeer},
  {"value failure in nested left operand", app.useNestedOperandPeer},
  {"signed constant default preserves the checked failure", app.useCheckedSignedDefault},
  {"composed when condition preserves the checked failure", app.useCheckedWhenLogicalCondition},
  {"checked right operand still runs before the shared read", app.useCheckedLogicalRight},
  {"string bound failure runs before the shared read", app.useCheckedStringPrefix},
  {"duration overflow runs before the shared read", app.useCheckedDurationPrefix},
  {"typed declaration still reads the original binding", app.useCheckedDeclaration},
  {"named call uses its literal default before waiting", app.useCheckedDefault},
  {"direct checked operand can reject before reading", app.useDirectCheckedPeer},
  {"left operand of logical and can reject before reading", app.useLogicalAndCheckedPeer},
  {"left operand of logical or can reject before reading", app.useLogicalOrCheckedPeer},
  {"membership element can reject before reading the range", app.useMembershipCheckedPeer},
  {"later private when predicate can reject before reading", app.useWhenCheckedPeer},
  {"when subject can reject before reading", app.useWhenSubjectPeer},
 } {
  t.Run(sample.name, func(t *testing.T) {
   ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
   defer cancel()
   entry := &Entry{Id: 1, Value: 1}
   _, err := sample.run(ctx, entry, 0)
   appErr, ok := errors.AsType[*apperrors.AppError](err)
   if !ok || appErr.Code != 400 || entry.Value != 1 {
    t.Fatalf("checked prefix returned %v (deadline=%v), field=%d; want arithmetic BadRequest before shared read", err, errors.Is(err, context.DeadlineExceeded), entry.Value)
   }
  })
 }
 for _, sample := range []struct {
  name string
  run func(context.Context, *Entry, int64) (int64, error)
 }{
  {"a plain single-return reader waits before it starts", app.usePlainInlineWithSender},
  {"a successful forwarded check waits for the write", app.useAliasCheckedWithSender},
  {"a successful checked single-return reader waits for the write", app.useCheckedInlineWithSender},
  {"successful helper prefix reads the written value", app.useCheckedReaderWithSender},
  {"computed arguments that read shared fields wait for the writer", app.useSharedArgumentWithSender},
  {"variadic helpers keep the ordinary call boundary", app.useVariadicReadWithSender},
  {"a when without a checked prefix waits for the writer", app.useStatementBodyWithSender},
  {"a nullable when subject preserves ordinary ordering", app.useNullableWhenWithSender},
  {"an unproven function argument cannot read before the write", app.useUnprovenCallWithSender},
  {"both guarded operands preserve result order", app.useBothOperandsWithSender},
  {"a checked when subject observes the completed write", app.useNestedSubjectWithSender},
  {"an unproven when subject waits before any shared read", app.useUnprovenSubjectWithSender},
  {"successful direct operand reads the written value", app.useDirectReaderWithSender},
  {"evaluated logical operand reads the written value", app.useLogicalReaderWithSender},
  {"skipped logical operand does not read or reject", app.useShortCircuitReaderWithSender},
  {"operator after a skipped operand still reads the written value", app.useNestedShortCircuitReaderWithSender},
  {"membership range includes the written value", app.useMembershipReaderWithSender},
  {"when predicate reads the written value", app.useWhenReaderWithSender},
  {"when else reads the written value", app.useWhenElseReaderWithSender},
  {"when else waits after a condition skipped its shared read", app.useWhenAfterSkippedRead},
 } {
  t.Run(sample.name, func(t *testing.T) {
   for range 8 {
    ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
    entry := &Entry{Id: 1, Value: 1}
    got, err := sample.run(ctx, entry, 1)
    cancel()
    if err != nil || got != 231 || entry.Value != 2 {
     t.Fatalf("checked reader result = %d, %v, field=%d; want 231 and updated field", got, err, entry.Value)
    }
   }
  })
 }
 t.Run("shared divisor is checked after the write", func(t *testing.T) {
  for range 8 {
   ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
   entry := &Entry{Id: 1, Value: 0}
   got, err := app.useSharedDenominator(ctx, entry)
   cancel()
   if err != nil || got != 211 || entry.Value != 1 {
    t.Fatalf("shared divisor result = %d, %v, field=%d; want 211 and updated field", got, err, entry.Value)
   }
  }
 })
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}

func TestAwaitCompletionDoesNotInlineRecursiveForwarders(t *testing.T) {
	c := newCompiler(nil)
	first := &ast.CallExpr{Func: &ast.Ident{Name: "first"}}
	second := &ast.CallExpr{Func: &ast.Ident{Name: "second"}}
	integer := &ast.TypeRef{Name: "Int"}
	c.functions = map[string]*ast.FnDecl{
		"first":  {Name: "first", ReturnType: integer, Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: second}}}},
		"second": {Name: "second", ReturnType: integer, Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: first}}}},
	}
	if prefix := c.planAwaitCompletionPrelude(first); prefix != nil {
		t.Fatal("recursive forwarding received a checked prefix")
	}
	if prefix := c.planAwaitIndependentWhenRejection(first); prefix != nil {
		t.Fatal("recursive forwarding received an independent rejection phase")
	}
}

func TestAwaitIndependentRejectionPreservesHelperEffects(t *testing.T) {
	c := newCompiler(nil)
	flag := &ast.Ident{Name: "reject"}
	flag.SetTypeTag("Boolean")
	pattern := &ast.Literal{Kind: token.True}
	pattern.SetTypeTag("Boolean")
	shared := &ast.MemberExpr{Object: &ast.Ident{Name: "entry"}, Field: "value"}
	shared.SetTypeTag("Int")
	failure := &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "NotFound"}}
	result := &ast.ReturnStmt{Value: &ast.WhenExpr{
		Subject: flag, Branches: []*ast.WhenBranch{{Condition: pattern, Body: failure}}, Else: shared,
	}}
	fn := &ast.FnDecl{Name: "read", Params: []*ast.ParamDecl{{Name: "reject", Type: &ast.TypeRef{Name: "Boolean"}}},
		ReturnType: &ast.TypeRef{Name: "Int"}, Body: &ast.Block{Stmts: []ast.Stmt{result}}}
	c.functions = map[string]*ast.FnDecl{fn.Name: fn}
	call := &ast.CallExpr{Func: &ast.Ident{Name: fn.Name}, Args: []*ast.NamedArg{{Value: pattern}}}
	if prefix := c.planAwaitIndependentWhenRejection(call); prefix == nil {
		t.Fatal("a helper that chooses between a private error and a shared read should preserve cancellation")
	}
	testShared := &ast.BinaryExpr{Op: "==", Left: shared, Right: &ast.Literal{Kind: token.Int, Value: "1"}}
	testShared.SetTypeTag("Boolean")
	call.Args[0].Value = testShared
	if prefix := c.planAwaitIndependentWhenRejection(call); prefix != nil {
		t.Fatal("a forwarded argument cannot read a shared value before the writer")
	}
	alias := &ast.FnDecl{Name: "alias", ReturnType: fn.ReturnType, Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: call}}}}
	c.functions[alias.Name] = alias
	if prefix := c.planAwaitIndependentWhenRejection(&ast.CallExpr{Func: &ast.Ident{Name: alias.Name}}); prefix != nil {
		t.Fatal("an intermediate helper cannot evaluate a shared argument before the writer")
	}
	call.Args[0].Value = pattern
	fn.Body.Stmts = []ast.Stmt{&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "signal"}}}, result}
	if prefix := c.planAwaitIndependentWhenRejection(call); prefix != nil {
		t.Fatal("an opaque operation can be a prerequisite of the writer")
	}
}

func TestConstantWhenMatch(t *testing.T) {
	literal := func(kind token.Type, value string) *ast.Literal { return &ast.Literal{Kind: kind, Value: value} }
	falseValue := &ast.Literal{Kind: token.False}
	nullValue := literal(token.Null, "null")
	nullAwait := &ast.AwaitExpr{}
	nullAwait.SetTypeTag("null")
	if matched, known := constantWhenMatch(nil, falseValue); matched || !known {
		t.Fatal("a subjectless false condition must be unreachable")
	}
	for _, sample := range []struct {
		name               string
		subject, condition ast.Expr
		match, known       bool
	}{
		{"decimal integer spelling", literal(token.Int, "01"), literal(token.Int, "1"), true, true},
		{"float64 rounding", literal(token.Float, "1.00000000000000001"), literal(token.Float, "1.0"), true, true},
		{"duration unit conversion", literal(token.Duration, "060s"), literal(token.Duration, "1m"), true, true},
		{"dynamic subject", &ast.Ident{Name: "subject"}, falseValue, false, false},
		{"dynamic pattern", falseValue, &ast.Ident{Name: "condition"}, false, false},
		{"non-Boolean subjectless pattern", nil, literal(token.Int, "1"), false, false},
		{"different literal kinds", literal(token.Int, "1"), literal(token.String, "1"), false, false},
		{"literal null subject matches null", nullValue, nullValue, true, true},
		{"awaited null subject does not match a non-null literal", nullAwait, falseValue, false, true},
		{"null subject with dynamic pattern", nullValue, &ast.Ident{Name: "condition"}, false, false},
		{"unsupported pattern", literal(token.Illegal, ""), literal(token.Illegal, ""), false, false},
		{"invalid float", literal(token.Float, "1.0"), literal(token.Float, "bad"), false, false},
		{"invalid duration", literal(token.Duration, "1s"), literal(token.Duration, "bad"), false, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			matched, known := constantWhenMatch(sample.subject, sample.condition)
			if known != sample.known || known && matched != sample.match {
				t.Fatalf("match = %t, known = %t; want %t, %t", matched, known, sample.match, sample.known)
			}
		})
	}
}

func TestAwaitCompletionDeclinesUnprovenInputs(t *testing.T) {
	c := newCompiler(nil)
	integer := &ast.TypeRef{Name: "Int"}
	value := &ast.Literal{Kind: token.Int, Value: "1"}
	value.SetTypeTag("Int")
	fn := &ast.FnDecl{Params: []*ast.ParamDecl{{Name: "value", Type: integer}}}
	for _, sample := range []struct {
		name string
		args []*ast.NamedArg
	}{
		{"unknown named parameter", []*ast.NamedArg{{Name: "unknown", Value: value}}},
		{"duplicate parameter", []*ast.NamedArg{{Name: "value", Value: value}, {Name: "value", Value: value}}},
		{"missing required parameter", nil},
		{"unknown lexical binding", []*ast.NamedArg{{Name: "value", Value: &ast.Ident{Name: "unknown"}}}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if c.awaitCompletionArguments(&ast.CallExpr{Args: sample.args}, fn) {
				t.Fatal("an unproven argument can move ahead of its writer")
			}
		})
	}
	fn.Params[0].Spread = true
	if c.awaitCompletionArguments(&ast.CallExpr{Args: []*ast.NamedArg{{Value: value}}}, fn) {
		t.Fatal("a variadic argument cannot enter a fixed completion scope")
	}
	if c.planAwaitWhenBranches(&ast.WhenExpr{}, nil, &awaitWhenProgress{}, nil, nil) {
		t.Fatal("the planner inserted a wait into a missing else")
	}
	receive := &ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "signal"}}
	selection := &ast.WhenExpr{Branches: []*ast.WhenBranch{{Condition: receive, Body: value}}}
	if plan := c.planAwaitWhenCompletion(selection, nil, nil, false); plan != nil {
		t.Fatal("a channel select received a value-branch completion plan")
	}
	for _, op := range []string{"is", "<-"} {
		expr := &ast.BinaryExpr{Op: op, Left: value, Right: value}
		if plan, waited := c.planAwaitBinaryCompletion(expr, nil, nil); plan != nil || waited {
			t.Fatalf("%s received a value-operand completion plan", op)
		}
	}
	pattern := &ast.BinaryExpr{Op: "in", Right: value}
	if safe, _ := c.awaitPrivateCompletionBinary(pattern, nil, nil); safe {
		t.Fatal("a membership pattern classified its missing left operand as a private value")
	}
}

func TestAwaitCompletionKeepsUnprovenCallsBehindTheirWait(t *testing.T) {
	c := newCompiler(nil)
	integer := &ast.TypeRef{Name: "Int"}
	one := &ast.Literal{Kind: token.Int, Value: "1"}
	one.SetTypeTag("Int")
	zero := &ast.Literal{Kind: token.Int, Value: "0"}
	zero.SetTypeTag("Int")
	check := &ast.BinaryExpr{Op: "/", Left: one, Right: zero}
	check.SetTypeTag("Int")
	returnOne := &ast.ReturnStmt{Value: one}
	c.functions = map[string]*ast.FnDecl{
		"implicit": {Name: "implicit", ReturnType: integer, Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: one},
		}}},
		"mutable": {Name: "mutable", ReturnType: integer, Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{Name: "local", Value: one, Mutable: true}, returnOne,
		}}},
		"branch": {Name: "branch", ReturnType: integer, Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{Name: "checked", Value: check},
			&ast.IfStmt{Condition: &ast.Literal{Kind: token.True, Value: "true"}, Then: &ast.Block{Stmts: []ast.Stmt{returnOne}}},
		}}},
	}
	for _, name := range []string{"opaque", "implicit", "mutable"} {
		t.Run(name, func(t *testing.T) {
			call := &ast.CallExpr{Func: &ast.Ident{Name: name}}
			call.SetTypeTag("Int")
			if safe, canFail := c.awaitPrivateCompletionValue(call, nil, nil); safe || canFail {
				t.Fatal("the call was considered safe for motion ahead of its writer")
			}
		})
	}
	if plan := c.planAwaitCompletionPrelude(&ast.CallExpr{Func: &ast.Ident{Name: "branch"}}); plan != nil {
		t.Fatal("an unverified return path received a checked prefix")
	}
	shared := &ast.MemberExpr{Object: &ast.Ident{Name: "entry"}, Field: "value"}
	shared.SetTypeTag("Int")
	if plan, waited := c.planAwaitBinaryCompletion(&ast.BinaryExpr{Op: ">", Left: one, Right: shared}, nil, nil); plan != nil || waited {
		t.Fatal("an infallible value cannot justify moving a shared read")
	}
}
