package codegen

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestAwaitMutableSetterKeepsUnsupportedInputsInTheTask(t *testing.T) {
	const schema = `model Entry @noTime { id: Int @id value: Int numbers: [Int] data: Bytes }
fn bytesFromLocal(value: Bytes): Bytes { return value }
`
	cases := []struct {
		name, parameters, query string
		prepared                bool
	}{
		{"detached list", "values: [Int]", "Entry.where(id: 1).update(numbers: values)", true},
		{"scalar fallback", "value: Int?", "Entry.where(id: 1).update(value: value ?: 4)", false},
		{"list item fallback", "value: Int?", "Entry.where(id: 1).update(numbers: [value ?: 4])", false},
		{"local call fallback", "value: Bytes", "Entry.where(id: 1).update(data: bytesFromLocal(value))", false},
		{"bulk predicate fallback", "value: Int?", "Entry.updateMany(value: 2, where: it.id == (value ?: 5))", false},
	}
	for _, sample := range cases {
		t.Run(sample.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, schema+"fn checkUpdateEdge("+sample.parameters+"): Int { return "+sample.query+" }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			file := input.Files[0]
			call := file.Functions[1].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
			c := newCompiler(makeModels("Entry"))
			c.functions = map[string]*ast.FnDecl{"bytesFromLocal": file.Functions[0]}
			var sites awaitForwardingSites
			if got := c.recordAwaitQueryBoundary(call, &sites); got != sample.prepared {
				t.Fatalf("query prepared = %v for %s, want %v", got, sample.query, sample.prepared)
			}
		})
	}
}

func TestGeneratedAwaitWideGroupAndLocallyMutableHelper(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn overwrite(row: Entry): Int {
 row.value = 8
 return row.value
}
fn localThenCount(row: Entry): Int {
 var value = row.value
 value += 1
 return count(Entry, where: it.id == value)
}
fn wide(row: Entry): Int {
 var answer = 0
 await {
  val before: Int = count(Entry, where: it.id == row.value)
  val written = overwrite(row)
  val a = 1
  val b = 2
  val c = 3
  val d = 4
  val e = 5
  val f = 6
  val g = 7
  answer = before * 1000 + written * 100 + a + b + c + d + e + f + g
 }
 return answer
}
fn countAfterLocalEdit(row: Entry, peer: Entry): Int {
 val (counted, changed) = await { localThenCount(row) overwrite(peer) }
 return counted * 10 + changed
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}}
	generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedProtocolPackage(t, string(generated.Files["handler.gen.go"]), `package generated
import (
 "context"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
)

type Entry struct { Id, Value int64 }
type App struct { Entry *entryCounter }
type entryCounter struct{}
type entryCountQuery struct { condition lux.Condition }

var EntryWhere = struct{ Id lux.IntField }{lux.NewIntField("id")}

func (*entryCounter) Where(conditions ...lux.Condition) *entryCountQuery {
 return &entryCountQuery{condition: conditions[0]}
}

func (query *entryCountQuery) Count(context.Context) (int64, error) {
 _, arguments := query.condition.ToSQL(1)
 return arguments[0].(int64), nil
}

func TestAwaitPlannerEdges(t *testing.T) {
 app := &App{Entry: &entryCounter{}}
 row := &Entry{Value: 3}
 got, err := app.wide(t.Context(), row)
 if err != nil || got != 3828 || row.Value != 8 {
  t.Fatalf("wide group result = %d, row value = %d, error = %v", got, row.Value, err)
 }
 row.Value = 3
 peer := &Entry{}
 got, err = app.countAfterLocalEdit(t.Context(), row, peer)
 if err != nil || got != 48 || row.Value != 3 || peer.Value != 8 {
  t.Fatalf("local edit result = %d, source = %d, peer = %d, error = %v", got, row.Value, peer.Value, err)
 }
}
`)
}

func TestAwaitWhenArgumentRequiresACompletePhaseProof(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
error Rejected(detail: Int) { code: 422 message: "rejected" }
fn sum(a: Int, b: Int): Int { return a + b }
fn opaque(gate: Channel<Int>): Int { val result = <-gate return result }
fn blocked(ready: Channel<Int>, gate: Channel<Int>, pick: Boolean): Int {
 return sum(when { pick -> { val n = <-ready n } else -> 0 }, opaque(gate))
}
fn checked(ready: Channel<Int>, pick: Boolean): Int {
 return sum(when { pick -> { val n = <-ready n } else -> 0 }, 3)
}
fn nested(ready: Channel<Int>, pick: Boolean): Int {
 val total = sum(when { pick -> { val n = <-ready n } else -> 0 }, 3)
 return total
}
fn forwardNested(ready: Channel<Int>, pick: Boolean): Int { return nested(ready, pick) }
fn ranged(items: Channel<Entry>, pick: Boolean): Int {
 return when { pick -> { for item in items { item.value += 1 } 3 } else -> 0 }
}
fn deferred(items: Channel<Entry>, pick: Boolean): Int {
 return sum(when { pick -> { for item in items { item.value += 1 } 3 } else -> 0 }, 4)
}
fn deferredBlocked(items: Channel<Entry>, gate: Channel<Int>, pick: Boolean): Int {
 return sum(when { pick -> { for item in items { item.value += 1 } 3 } else -> 0 }, opaque(gate))
}
fn projected(items: Channel<Entry>, row: Entry, pick: Boolean): Int {
 return sum((when { pick -> <-items else -> row }).id, 4)
}
fn safeProjection(row: Entry?, ready: Channel<Int>, pick: Boolean): Int? {
 return when { pick -> <-ready else -> row?.id }
}
fn blockedSubject(ready: Channel<Int>, gate: Channel<Int>): Int {
 return when (<-ready) { 1 -> <-gate else -> 0 }
}
fn blockedCondition(ready: Channel<Int>, gate: Channel<Int>): Int {
 return when { opaque(ready) == 1 -> <-gate else -> 0 }
}
fn closeThenRead(gate: Channel<Int>, ready: Channel<Int>, pick: Boolean): Int {
 when { pick -> gate.close() else -> {} }
 return <-ready
}
fn forwardClose(gate: Channel<Int>, ready: Channel<Int>, pick: Boolean): Int {
 return closeThenRead(gate, ready, pick)
}
fn blockedThrow(gate: Channel<Int>, ready: Channel<Int>, pick: Boolean): Int {
 return when { pick -> { val _ = <-ready throw Rejected(detail: opaque(gate)) } else -> 0 }
}
fn pure(pick: Boolean): Int { return when { pick -> 10 else -> 0 } }
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	c := newCompiler(makeModels("Entry"))
	c.functions = make(map[string]*ast.FnDecl)
	for _, function := range input.Files[0].Functions {
		c.functions[function.Name] = function
	}
	for _, sample := range []struct {
		name     string
		deferred bool
		resumes  bool
		whens    int
	}{
		{"blocked", false, false, 0},
		{"checked", false, true, 1},
		{"ranged", true, true, 1},
		{"deferred", true, true, 1},
		{"deferredBlocked", true, false, 0},
		{"projected", false, true, 1},
		{"safeProjection", false, false, 0},
		{"blockedSubject", false, false, 0},
		{"blockedCondition", false, false, 0},
		{"forwardClose", false, true, 0},
		{"blockedThrow", false, false, 0},
		{"pure", false, false, 0},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ret := c.functions[sample.name].Body.Stmts[0].(*ast.ReturnStmt).Value
			if got := c.planAwaitPrefix(ret, true) == deferredAwaitRange; got != sample.deferred {
				t.Fatalf("deferred range = %v, want %v", got, sample.deferred)
			}
			prefix := c.awaitPrefixFor(ret)
			if (prefix != nil) != sample.resumes {
				t.Fatalf("resumable prefix = %v, want a phase: %v", prefix, sample.resumes)
			}
			if sample.resumes && (prefix.cut.kind != awaitResumableBoundary ||
				prefix.cut.channelRange != sample.deferred || len(prefix.channels) != 1 || len(prefix.valueWhens) != sample.whens) {
				t.Fatalf("incomplete verified prefix: %+v", prefix)
			}
		})
	}
	value := c.functions["forwardNested"].Body.Stmts[0].(*ast.ReturnStmt).Value
	prefix := c.awaitPrefixFor(value)
	if prefix == nil || len(prefix.valueWhens) != 1 || len(prefix.channels) != 1 || len(prefix.forwarders) != 1 {
		t.Fatalf("forwarded local initializer has no verified phase: %+v", prefix)
	}
}
