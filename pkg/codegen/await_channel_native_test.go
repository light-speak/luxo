package codegen

import "testing"

func TestGeneratedAwaitPreservesNativeChannelElement(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn provide(): Result<Channel<Channel<Entry>>> @native
fn payload(): Result<Channel<Entry>> @native
fn readValue(entry: Entry): Int { return entry.value }
fn sendAndIncrease(entry: Entry): Int {
 val queue = provide()?
 val value = payload()?
 queue <- value
 entry.value += 1
 return entry.value
}
fn execute(left: Entry, right: Entry): Int {
 val (first, second) = await { readValue(left) sendAndIncrease(right) }
 return first * 10 + second
}
fn receiveAndIncrease(entry: Entry): Entry {
 val queue = payload()?
 val received = <-queue
 entry.value += 1
 return received
}
fn executeReceive(entry: Entry): Int {
 val (before, received) = await { readValue(entry) receiveAndIncrease(entry) }
 return before * 10 + received.value
}
fn sendNullableAndIncrease(queue: Channel<Int?>, entry: Entry): Int {
 queue <- null
 queue <- 42
 entry.value += 1
 return entry.value
}
fn executeNullable(queue: Channel<Int?>, left: Entry, right: Entry): Int {
 val (first, second) = await { readValue(left) sendNullableAndIncrease(queue, right) }
 return first * 10 + second
}
`, `package generated
import (
 "context"
 "testing"
)

type nativeQueueResolver struct {
 queue chan chan Entry
 payload chan Entry
}

func (r *nativeQueueResolver) Provide(context.Context) (chan chan Entry, error) {
 return r.queue, nil
}

func (r *nativeQueueResolver) Payload(context.Context) (chan Entry, error) {
 return r.payload, nil
}

func TestNativeChannelElement(t *testing.T) {
 queue := make(chan chan Entry, 1)
 payload := make(chan Entry)
 app := &App{Resolver: &nativeQueueResolver{queue: queue, payload: payload}}
 left, right := &Entry{Id: 1, Value: 1}, &Entry{Id: 2, Value: 1}
 got, err := app.execute(t.Context(), left, right)
 if err != nil || got != 12 || left.Value != 1 || right.Value != 2 {
  t.Fatalf("execute = %d, %v, values %d/%d", got, err, left.Value, right.Value)
 }
 select {
 case value := <-queue:
  if value != payload {
   t.Fatal("send changed the native payload channel")
  }
 default:
  t.Fatal("native channel did not receive the payload")
 }
}

func TestNullableChannelElement(t *testing.T) {
 queue := make(chan *int64, 2)
 app := &App{}
 left, right := &Entry{Id: 1, Value: 1}, &Entry{Id: 2, Value: 1}
 got, err := app.executeNullable(t.Context(), queue, left, right)
 if err != nil || got != 12 || right.Value != 2 {
  t.Fatalf("executeNullable = %d, %v, right value %d", got, err, right.Value)
 }
 if len(queue) != 2 {
  t.Fatalf("queued %d values, want two", len(queue))
 }
 absent, present := <-queue, <-queue
 if absent != nil || present == nil || *present != 42 {
  t.Fatal("send lost the nullable payload values")
 }
}

func TestSuspendedNativeModelReceive(t *testing.T) {
 payload := make(chan Entry, 1)
 payload <- Entry{Id: 2, Value: 7}
 app := &App{Resolver: &nativeQueueResolver{payload: payload}}
 row := &Entry{Id: 1, Value: 1}
 result, err := app.executeReceive(t.Context(), row)
 if result != 17 || err != nil || row.Value != 2 {
  t.Fatalf("receive = %d, error = %v, row = %+v; want 17 and the sibling write", result, err, row)
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}
