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
}

func TestAwaitWholeWriterOrdersPassiveReaderWithoutBlockingPeers(t *testing.T) {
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
	} {
		t.Run(sample.name, func(t *testing.T) {
			tasks := []awaitTask{
				{source: &ast.CallExpr{}},
				{source: &ast.Ident{Name: "item"}},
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
	reader := awaitTask{source: &ast.Ident{Name: "item"}}
	logger := awaitTask{source: &ast.MemberExpr{Field: "i"}}
	tasks := []awaitTask{reader, reader, logger, reader}
	phases := []awaitTaskPhase{
		{signal: "first"},
		{signal: "second", waitFor: []string{"first"}},
		{resumeAfter: []string{"second"}},
		{},
	}
	progress := (&compiler{}).awaitProgressPrerequisites(tasks, phases, make([]awaitTaskEffects, len(tasks)), nil)
	if !progress[0] || !progress[1] || !progress[2] || progress[3] {
		t.Fatalf("progress prerequisites = %v; only dependencies of the logger should stay runnable", progress)
	}
}

func TestAwaitPassiveObserverRejectsEffectfulCalls(t *testing.T) {
	if !(&compiler{}).awaitPassiveObserver(&ast.Literal{Kind: token.Int, Value: "1"}) {
		t.Fatal("a literal cannot be required for another task to make progress")
	}
	id := &ast.Ident{Name: "item"}
	field := &ast.MemberExpr{Object: id, Field: "value", DeclaredField: true}
	fn := &ast.FnDecl{
		Name:       "observe",
		ReturnType: &ast.TypeRef{Name: "Int"},
		Params:     []*ast.ParamDecl{{Name: "item"}},
		Body:       &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: field}}},
	}
	c := &compiler{functions: map[string]*ast.FnDecl{fn.Name: fn}}
	call := &ast.CallExpr{Func: &ast.Ident{Name: fn.Name}, Args: []*ast.NamedArg{{Value: id}}}
	if !c.awaitPassiveObserver(call) {
		t.Fatal("a helper that only returns a field should be passive")
	}
	native := &ast.CallExpr{Func: &ast.Ident{Name: "native"}}
	call.Args[0].Value = native
	if c.awaitPassiveObserver(call) {
		t.Fatal("an effectful argument must stay runnable")
	}
	call.Args = nil
	fn.Params[0].Default = native
	if c.awaitPassiveObserver(call) {
		t.Fatal("an effectful default must stay runnable")
	}
	fn.Params[0].Default = nil
	fn.Body.Stmts[0] = &ast.ExprStmt{Expr: native}
	if c.awaitPassiveObserver(call) {
		t.Fatal("a statement that may perform I/O must stay runnable")
	}
}

func TestGeneratedAwaitWholeWriterAndDiagnosticNativeHandoff(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn waitForSignal(gate: Channel<Int>): Result<Int> @native
fn opaqueWriter(entry: Entry, gate: Channel<Int>, early: Boolean): Int {
 if early { return entry.value }
 val _ = waitForSignal(gate)?
 entry.value += 1
 return entry.value
}
fn signalOnly(gate: Channel<Int>): Int { gate <- 1 return 1 }
fn observeValue(entry: Entry): Int { return entry.value }
fn waitAfterLogging(entry: Entry, gate: Channel<Int>): Int { entry.i return waitForSignal(gate)? }
fn writeThenSignal(entry: Entry, gate: Channel<Int>): Int { entry.value += 1 gate <- 1 return entry.value }
fn useOpaqueWriter(entry: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (changed, direct, observed, sent) = await { opaqueWriter(entry, gate, false) entry.value observeValue(entry) signalOnly(gate) }
 return changed * 1000 + direct * 100 + observed * 10 + sent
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
 }{{"opaque writer", app.useOpaqueWriter, 2221}, {"diagnostic followed by native wait", app.useLoggingTail, 12}} {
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
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}
