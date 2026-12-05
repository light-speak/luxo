package codegen

import "testing"

func TestGeneratedAwaitIndependentRangeSenderCancellation(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn receiveValues(items: Channel<Int>, row: Entry): Int {
 for value in items { row.value += value }
 return row.value
}
fn sendValue(items: Channel<Int>): Int {
 items <- 1
 items.close()
 return 1
}
fn independentlyPaired(row: Entry): Int {
 val items: Channel<Int> = Channel(0)
 val (drained, read, sent) = await { receiveValues(items, row) row.value sendValue(items) }
 return drained * 10 + read + sent
}
fn sendFromList(items: Channel<Int>): Int {
 for value in [1] { items <- value }
 items.close()
 return 1
}
fn pairedWithOrdinarySender(row: Entry): Int {
 val items: Channel<Int> = Channel(0)
 val (drained, read, sent) = await { receiveValues(items, row) row.value sendFromList(items) }
 return drained * 10 + read + sent
}
`, `package generated

import (
 "context"
 "errors"
 "testing"
 "time"
)

func TestRangeAndOrdinaryProducerDoNotStrandEachOther(t *testing.T) {
 ctx, cancel := context.WithCancelCause(t.Context())
 cause := errors.New("parent canceled before raw handoff")
 cancel(cause)
 app := &App{}
 row := &Entry{Value: 7}
 done := make(chan error, 1)
 go func() { _, err := app.pairedWithOrdinarySender(ctx,row); done <- err }()
 select {
 case err := <-done:
  if err != nil && !errors.Is(err,cause) { t.Fatalf("unexpected cancellation error: %v",err) }
  if row.Value != 8 { t.Fatalf("ordinary channel handoff did not finish: %+v",row) }
 case <-time.After(2*time.Second):
  t.Fatal("range exited while an ordinary generated producer was still blocked")
 }
}

func TestIndependentProducerCanCompleteAndCancel(t *testing.T) {
 app := &App{}
 for _, canceled := range []bool{false, true} {
  row := &Entry{Value: 7}
  cause := errors.New("range parent canceled")
  ctx, cancel := context.WithCancelCause(t.Context())
  if canceled { cancel(cause) }
  type result struct { value int64; err error }
  done := make(chan result, 1)
  go func() {
   value,err := app.independentlyPaired(ctx,row)
   done <- result{value,err}
  }()
  timer := time.NewTimer(2*time.Second)
  select {
  case result := <-done:
   timer.Stop()
   cancel(nil)
   if canceled {
    if !errors.Is(result.err,cause) || row.Value != 7 {
     t.Fatalf("canceled send returned %v, model value %d", result.err,row.Value)
    }
   } else if result.err != nil || (result.value != 88 && result.value != 89) || row.Value != 8 {
    t.Fatalf("live send returned %d, %v, model value %d",result.value,result.err,row.Value)
   }
  case <-timer.C:
   cancel(nil)
   t.Fatalf("independent producer blocked with canceled=%t", canceled)
  }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}
