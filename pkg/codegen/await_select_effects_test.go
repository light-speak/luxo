package codegen

import "testing"

func TestGeneratedAwaitSelectEffects(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn increase(row: Entry): Int { row.value += 1 return row.value }
fn repeatRead(row: Entry): Int {
 var total = 0
 for n in 1..20 { total += row.value }
 return total
}
fn repeatWrite(row: Entry): Int {
 for n in 1..20 { row.value += 1 }
 return row.value
}
fn nonblockingSelect(gate: Channel<Int>, row: Entry): Int {
 val (first, second) = await {
  when { <-gate -> { row.value } else -> row.value }
  increase(row)
 }
 return first * 10 + second
}
fn loopControl(row: Entry): Int {
 val (first, second) = await { repeatRead(row) repeatWrite(row) }
 return first * 100 + second
}
fn increaseAndSignal(gate: Channel<Int>, row: Entry): Int {
 row.value += 1
 gate <- 1
 return 1
}
fn blockingSelect(row: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (seen, signaled) = await {
  when { <-gate -> { row.value } }
  increaseAndSignal(gate, row)
 }
 return seen * 10 + signaled
}
fn channelAfterSignal(gate: Channel<Int>, ready: Channel<Int>): Channel<Int> {
 val _ = <-gate
 return ready
}
fn defaultWithBlockingOperand(ready: Channel<Int>, row: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (seen, signaled) = await {
  when { <-channelAfterSignal(gate, ready) -> { row.value } else -> row.value }
  increaseAndSignal(gate, row)
 }
 return seen * 10 + signaled
}
fn defaultWithBlockingBody(ready: Channel<Int>, row: Entry): Int {
 val gate: Channel<Int> = Channel(0)
 val (seen, signaled) = await {
  when { <-ready -> { val _ = <-gate row.value } else -> 0 }
  increaseAndSignal(gate, row)
 }
 return seen * 10 + signaled
}
fn selectNullable(queue: Channel<Entry?>): Entry? {
 val result: Entry? = await { when { <-queue -> { received -> received } else -> null } }
 return result
}
fn selectNestedScalar(queue: Channel<Entry?>): Int? {
 return when { <-queue -> { received -> val value: Int? = await { received?.value } value } else -> null }
}
`, `package generated
import (
 "context"
 "testing"
 "time"
)

func TestDefaultSelectSharedStorage(t *testing.T) {
 app := &App{}
 for _, ready := range []bool{false, true} {
  for i:=0; i<100; i++ {
   cho := make(chan int64, 1)
   if ready { cho <- 1 }
   row := &Entry{Value:1}
   got, err := app.nonblockingSelect(t.Context(), cho, row)
   if got != 12 || err != nil || len(cho) != 0 {
    t.Fatalf("select ready=%t got %d (%v), remaining=%d; want 12 with an empty channel", ready, got, err, len(cho))
   }
  }
 }
}

func TestOrdinaryLoopControl(t *testing.T) {
 app := &App{}
 row := &Entry{Value:1}
 if got,err:=app.loopControl(t.Context(),row);got!=2021||err!=nil {
  t.Fatalf("loop got %d (%v), want 2021",got,err)
 }
}

func TestBlockingSelectCanReachSibling(t *testing.T) {
 app := &App{}
 for _, sample := range []struct {
  name string
  run func(context.Context,*Entry) (int64,error)
 }{
  {"no else", app.blockingSelect},
  {"blocking operand with else", func(ctx context.Context,row *Entry) (int64,error) { return app.defaultWithBlockingOperand(ctx,make(chan int64),row) }},
  {"blocking selected body with else", func(ctx context.Context,row *Entry) (int64,error) {
   ready := make(chan int64,1)
   ready <- 1
   return app.defaultWithBlockingBody(ctx,ready,row)
  }},
 } {
  t.Run(sample.name,func(t *testing.T) {
   ctx,cancel := context.WithTimeout(t.Context(),2*time.Second)
   defer cancel()
   type result struct { value int64; err error }
   done := make(chan result,1)
   go func() { value,err:=sample.run(ctx,&Entry{Value:1}); done<-result{value,err} }()
   select {
   case got:=<-done:
    if got.value!=21||got.err!=nil {t.Fatalf("select got %d (%v), want 21",got.value,got.err)}
   case <-ctx.Done():
    t.Fatal("select and signaling sibling cannot make progress in the same await group")
   }
  })
 }
}

func TestOptionalModelAndScalarSelect(t *testing.T) {
 app := &App{}
 queue := make(chan *Entry,1)
 row := &Entry{Id:1,Value:7}
 for _, sent:=range []*Entry{nil,row}{
  queue<-sent
  if got,err:=app.selectNullable(t.Context(),queue);got!=sent||err!=nil {
   t.Fatalf("select got %p (%v), want %p",got,err,sent)
  }
  queue<-sent
  got,err:=app.selectNestedScalar(t.Context(),queue)
  if err!=nil||sent==nil&&got!=nil||sent!=nil&&(got==nil||*got!=7) {t.Fatalf("scalar got %v (%v), sent %v",got,err,sent)}
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}
