package codegen

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestAwaitMutationBoundaryRejectsUnprovenReceivers(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	c.vars["entry"] = valType{name: "Entry", isModel: true}
	for _, test := range []struct {
		name     string
		receiver ast.Expr
		safeCall bool
		want     bool
	}{
		{"known model", &ast.Ident{Name: "entry"}, false, true},
		{"safe mutation", &ast.Ident{Name: "entry"}, true, false},
		{"opaque receiver", &ast.CallExpr{Func: &ast.Ident{Name: "lookup"}}, false, false},
		{"unknown variable", &ast.Ident{Name: "unknown"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			call := &ast.CallExpr{Func: &ast.MemberExpr{Object: test.receiver, Field: "delete", SafeCall: test.safeCall}}
			if got := c.awaitQueryTerminal(call); got != test.want {
				t.Fatalf("awaitQueryTerminal = %t, want %t", got, test.want)
			}
		})
	}
}

func TestGeneratedAwaitMutationPreparesQueriesAndSetters(t *testing.T) {
	const source = `model Entry @noTime { id: Int @id value: Int }
model HiddenEntry @noTime @soft { id: Int @id }
fn writeMutationPeer(item: Entry, signal: Channel<Int>): Int {
 item.id += 1
 item.value += 1
 val updated = item.value
 signal <- 1
 return updated
}
fn mutateThenRead(item: Entry): Int {
 Entry.where(id: item.value).update(value: item.value)
 return item.value
}
fn updateThis(entry: Entry): Int {
 return entry.update(value: entry.value)
}
fn waitForSetter(value: Int, signal: Channel<Int>): Result<Int> @native
fn checkedMutation(left: Entry, right: Entry, signal: Channel<Int>): Int {
 val (rows, written) = await {
  Entry.where(id: left.value).update(value: -left.value)
  writeMutationPeer(right, signal)
 }
 return rows * 10 + written
}
`
	tests := []struct {
		name, prefix, mutation  string
		resultValue, conditions string
		setter, result          int
		operation               string
		waitsForSetter          bool
	}{
		{"conditionUpdate", "", "Entry.where(id: left.value).update(value: left.value)", "rows * 10 + written", "3", 3, 3034, "update", false},
		{"aliasUpdate", "val query = Entry.where(id: 1)", "query.where(id: left.value).update(value: left.value)", "rows * 10 + written", "1, 3", 3, 3034, "update", false},
		{"aliasSuspendedWhere", "val query = Entry.where(id: 1)", "query.where(id: left.value).where(id: waitForSetter(left.value, signal)?).update(value: left.value)", "rows * 10 + written", "1, 3, 3", 4, 3044, "update", true},
		{"instanceUpdate", "", "left.update(value: left.value)", "rows * 10 + written", "3", 3, 3034, "update", false},
		{"forwardedInstance", "", "updateThis(left)", "rows * 10 + written", "3", 3, 3034, "update", false},
		{"modelUpdateMany", "", "Entry.updateMany(where: it.id == left.value, value: left.value)", "rows * 10 + written", "3", 3, 3034, "update", false},
		{"functionUpdateMany", "", "updateMany(Entry, where: it.id == left.value, value: left.value)", "rows * 10 + written", "3", 3, 3034, "update", false},
		{"aliasUpdateMany", "val base = Entry.where(id: 1) val query = base.where(id: 2)", "query.updateMany(value: left.value, where: it.id == left.value)", "rows * 10 + written", "1, 2, 3", 3, 3034, "update", false},
		{"conditionDelete", "", "Entry.where(id: left.value).delete()", "written", "3", 0, 4, "delete", false},
		{"instanceDelete", "", "left.delete()", "rows * 10 + written", "3", 0, 3004, "delete", false},
		{"functionDeleteMany", "", "deleteMany(Entry, where: it.id == left.value)", "rows * 10 + written", "3", 0, 3004, "delete", false},
		{"softDeleteMany", "", "HiddenEntry.where(id: 1).deleteMany(where: it.id == left.value)", "rows * 10 + written", "1, 3", 0, 3004, "softDelete", false},
		{"forwardedMutation", "", "mutateThenRead(left)", "rows * 10 + written", "3", 3, 44, "update", false},
		{"suspendedSetter", "", "Entry.where(id: left.value).update(value: waitForSetter(left.value, signal)?)", "rows * 10 + written", "3", 3, 3034, "update", true},
		{"bulkWhereFirst", "", "Entry.updateMany(where: it.id == left.value, value: waitForSetter(left.value, signal)?)", "rows * 10 + written", "3", 3, 3034, "update", true},
		{"setterFirst", "", "Entry.updateMany(value: waitForSetter(left.value, signal)?, where: it.id == left.value)", "rows * 10 + written", "4", 3, 4034, "update", true},
		{"bulkWithoutWhere", "", "Entry.updateMany(value: left.value)", "rows * 10 + written", "", 3, 34, "update", false},
	}
	var luxoSource, assertions strings.Builder
	luxoSource.WriteString(source)
	assertions.WriteString(awaitMutationAssertions)
	for _, test := range tests {
		fmt.Fprintf(&luxoSource, `
fn %s(left: Entry, right: Entry, signal: Channel<Int>): Int {
 %s
 val (rows, written) = await { %s writeMutationPeer(right, signal) }
 return %s
}
`, test.name, test.prefix, test.mutation, test.resultValue)
		fmt.Fprintf(&assertions, `
func Test_%s(t *testing.T) {
 checkMutation(t, (*App).%s, []int64{%s}, %d, %d, %q, %t)
}
`, test.name, test.name, test.conditions, test.setter, test.result, test.operation, test.waitsForSetter)
	}
	input := analyzePermissionFixture(t, luxoSource.String())
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}, "HiddenEntry": {"id": 1}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("LUXO_TRANSACTION_RACE") == "1" {
		t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -race")
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), assertions.String())
}

const awaitMutationAssertions = `package generated

import (
 "context"
 "errors"
 "math"
 "slices"
 "testing"
 "time"

 "github.com/light-speak/luxo/pkg/lux"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

type Entry struct { Id, Value int64 }
type App struct {
 Entry *mutationClient
 HiddenEntry *mutationClient
 Resolver mutationResolver
}
type mutationResolver struct{}
func (mutationResolver) WaitForSetter(ctx context.Context, value int64, signal chan int64) (int64, error) {
 select {
 case <-signal:
  return value, nil
 case <-ctx.Done():
  return 0, ctx.Err()
 }
}

type mutationClient struct {
 release chan int64
 calls int
 conditions []int64
 setter int64
 operation string
 failure error
}
type mutationQuery struct {
 client *mutationClient
 conditions []lux.Condition
}
var EntryWhere = struct{ Id lux.IntField }{lux.NewIntField("id")}
var HiddenEntryWhere = EntryWhere
func (c *mutationClient) Where(conditions ...lux.Condition) *mutationQuery {
 return &mutationQuery{client: c, conditions: conditions}
}
func (q *mutationQuery) Where(conditions ...lux.Condition) *mutationQuery {
 return q.client.Where(append(q.conditions, conditions...)...)
}
func (q *mutationQuery) updatePrepared(ctx context.Context, setters ...lux.SetField) (int64, error) {
 return q.run(ctx, "update", setters[0].Val.(int64))
}
func (q *mutationQuery) Delete(ctx context.Context) (int64, error) {
 return q.run(ctx, "delete", 0)
}
func (q *mutationQuery) SoftDelete(ctx context.Context) (int64, error) {
 return q.run(ctx, "softDelete", 0)
}
func (q *mutationQuery) run(ctx context.Context, operation string, setter int64) (int64, error) {
 if q.client.release != nil {
  select {
  case <-q.client.release:
  case <-ctx.Done():
   return 0, ctx.Err()
  }
 }
 q.client.calls++
 q.client.operation = operation
 q.client.setter = setter
 for _, condition := range q.conditions {
  _, arguments := condition.ToSQL(1)
  q.client.conditions = append(q.client.conditions, arguments[0].(int64))
 }
 if q.client.failure != nil {
  return 0, q.client.failure
 }
 last := int64(0)
 if len(q.client.conditions) > 0 {
  last = q.client.conditions[len(q.client.conditions)-1]
 }
 return last*100 + setter, nil
}

func checkMutation(t *testing.T, run func(*App, context.Context, *Entry, *Entry, chan int64) (int64, error), conditions []int64, setter, result int64, operation string, waitsForSetter bool) {
 t.Helper()
 for _, fail := range []bool{false, true} {
  for range 12 {
   release := make(chan int64, 1)
   client := &mutationClient{release: release}
   if waitsForSetter {
    client.release = nil
   }
   if fail {
    client.failure = errors.New("database operation failed")
   }
   app := &App{Entry: client, HiddenEntry: client}
   item := &Entry{Id: 3, Value: 3}
   ctx, cancel := context.WithTimeout(t.Context(), time.Second)
   value, err := run(app, ctx, item, item, release)
   cancel()
   if err != client.failure || !fail && value != result || item.Id != 4 || item.Value != 4 || client.calls != 1 ||
      !slices.Equal(client.conditions, conditions) || client.setter != setter || client.operation != operation {
    t.Fatalf("fail=%v, value=%d err=%v item=%d db=%+v; expected result=%d conditions=%v setter=%d operation=%s",
     fail, value, err, item.Value, client, result, conditions, setter, operation)
   }
  }
 }
}

func TestCheckedSetterErrorPrecedesDatabaseCall(t *testing.T) {
 signal := make(chan int64, 1)
 client := &mutationClient{release: signal}
 item := &Entry{Id: 3, Value: math.MinInt64}
 ctx, cancel := context.WithTimeout(t.Context(), time.Second)
 defer cancel()
 _, err := (&App{Entry: client}).checkedMutation(ctx, item, item, signal)
 rejected, ok := errors.AsType[*luxerrors.AppError](err)
 if !ok || rejected.Code != 400 || client.calls != 0 || item.Id != 4 || item.Value != math.MinInt64+1 {
  t.Fatalf("err=%v calls=%d item=%+v", err, client.calls, item)
 }
}
`
