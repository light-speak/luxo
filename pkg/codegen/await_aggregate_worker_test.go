package codegen

import (
	"fmt"
	"strings"
	"testing"
)

func TestSubtractAggregateConditionsReusesUnchangedPredicates(t *testing.T) {
	predicates := []string{"status", "priority"}
	remaining := subtractAggregateConditions(predicates, nil)
	if len(remaining) != len(predicates) || &remaining[0] != &predicates[0] {
		t.Fatalf("unchanged aggregate predicates were copied: %v", remaining)
	}
}

func TestAwaitFunctionStyleCountRemainsAnIndependentTask(t *testing.T) {
	input := analyzePermissionFixture(t, `model Ledger @noTime { id: Int @id }
fn counts(id: Int): Int {
 val (first, second) = await { count(Ledger, where: it.id == id) Ledger.where(id: id).count() }
 return first + second
}`)
	ids := StableIDs{ModelFields: map[string]map[string]int{"Ledger": {"id": 1}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	handler := string(output.Files["handler.gen.go"])
	if strings.Count(handler, ".Count(ctx)") != 2 || strings.Contains(handler, ".AggregateBatch(") {
		t.Fatalf("function-style count did not retain independent tasks:\n%s", handler)
	}
}

func TestGeneratedAwaitPreparesAggregatesInsideTask(t *testing.T) {
	const header = `
model Ledger @noTime { id: Int @id }
fn record(): Result<Int> @native
`
	const single = `
fn query(value: Int): Int {
 val (total, side) = await { Ledger.where(id: -value).count() record()? }
 return total + side
}
`
	const fused = `
fn query(value: Int): Int {
 var result = 0
 await {
  val first = Ledger.where(id: -value).count()
  val second = Ledger.where(id: value).count()
  val value = value + 1
  val side = record()?
  result = first + second + side + value
 }
 return result
}
`
	const mixed = `
fn query(ctxValue: Int): Float {
 val (count, average, side) = await {
  Ledger.where(id: -ctxValue).count()
  Ledger.where(id: ctxValue).avg { it.id }
  record()?
 }
 return average
}
`
	for _, test := range []struct {
		name, source, expectedArgs, result string
		batches                            int
	}{
		{"single", single, "-5", "3", 0},
		{"fused", fused, "-5, 5", "10", 1},
		{"mixed", mixed, "-5, 5", "1.5", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, header+test.source)
			ids := StableIDs{ModelFields: map[string]map[string]int{"Ledger": {"id": 1}}}
			generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
			if err != nil {
				t.Fatal(err)
			}
			assertions := fmt.Sprintf(awaitAggregateWorkerAssertions, test.expectedArgs, test.batches, test.result)
			runGeneratedProtocolPackage(t, string(generated.Files["handler.gen.go"]), assertions)
		})
	}
}

const awaitAggregateWorkerAssertions = `package generated

import (
 "context"
 "errors"
 "math"
 "slices"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

type App struct {
 Ledger *ledgerClient
 Resolver *recorder
}

type recorder struct { ctx context.Context; calls int }
func (r *recorder) Record(ctx context.Context) (int64, error) {
 r.ctx = ctx
 r.calls++
 return 2, nil
}

type ledgerClient struct { args []int64; batchCalls int }
type ledgerQuery struct { client *ledgerClient; conditions []lux.Condition }
var LedgerWhere = struct { Id lux.IntField }{lux.NewIntField("id")}

func (c *ledgerClient) Where(conditions ...lux.Condition) *ledgerQuery {
 return &ledgerQuery{client: c, conditions: conditions}
}
func (q *ledgerQuery) record(conditions []lux.Condition) {
 for _, cond := range conditions {
  _, args := cond.ToSQL(1)
  q.client.args = append(q.client.args, args[0].(int64))
 }
}
func (q *ledgerQuery) Count(context.Context) (int64, error) {
 q.record(q.conditions)
 return 1, nil
}
func (q *ledgerQuery) AggregateBatch(_ context.Context, specs ...lux.AggregateSpec) ([]int64, error) {
 q.client.batchCalls++
 q.record(q.conditions)
 for _, spec := range specs { q.record(spec.Conditions) }
 return []int64{1, 1}, nil
}
func (q *ledgerQuery) AggregateBatchTo(ctx context.Context, targets []pg.AggregateDestination, specs ...lux.AggregateSpec) error {
 if _, err := q.AggregateBatch(ctx, specs...); err != nil { return err }
 *targets[0].Int = 1
 *targets[1].Float = 1.5
 return nil
}

func TestAggregateTaskBoundary(t *testing.T) {
 args, batches := []int64{%s}, %d
 client, native := &ledgerClient{}, &recorder{}
 app := &App{Ledger: client, Resolver: native}
 if got, err := app.query(t.Context(), 5); err != nil || got != %s ||
    !slices.Equal(client.args, args) || client.batchCalls != batches || native.calls != 1 {
  t.Fatalf("successful await: result=%%v err=%%v args=%%v batches=%%d siblings=%%d", got, err, client.args, client.batchCalls, native.calls)
 }
 client, native = &ledgerClient{}, &recorder{}
 app = &App{Ledger: client, Resolver: native}
 _, err := app.query(t.Context(), math.MinInt64)
 failure, badRequest := errors.AsType[*luxerrors.AppError](err)
 if !badRequest || failure.Code != 400 || native.calls != 1 || context.Cause(native.ctx) != err ||
    len(client.args) != 0 || client.batchCalls != 0 {
  t.Fatalf("failed await: err=%%v args=%%v batches=%%d siblings=%%d", err, client.args, client.batchCalls, native.calls)
 }
}
`
