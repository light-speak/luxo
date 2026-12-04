package codegen

import "testing"

func TestGeneratedScalarEventListenerUsesAwaitMemoryPhases(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
event Started(value: Int)
event Completed(value: Int)
fn readNative(value: Int): Result<Int> @native
fn update(entry: Entry): Int {
 val _ = readNative(entry.value)?
 entry.value += 1
 return entry.value
}
on Started {
 val entry = Entry { id: 1, value: it.value }
 await {
  val before = entry.value
  val after = update(entry)
  emit Completed(value: before * 10 + after)
 }
}
`, `package generated
import (
 "context"
 "testing"
 "github.com/light-speak/luxo/pkg/lux/event"
)
type listenerBus struct {
 event.Bus
 callback event.Handler
 result int64
}
func (b *listenerBus) OnQueue(_ string, _ string, handler event.Handler) error {
 b.callback = handler
 return nil
}
func (b *listenerBus) Emit(_ context.Context, _ string, payload any) error {
 b.result = payload.(*CompletedEvent).Value
 return nil
}
type resolver struct{}
func (resolver) ReadNative(_ context.Context, value int64) (int64, error) { return value, nil }
func TestAwaitedEvent(t *testing.T) {
 bus := &listenerBus{}
 app := &App{EventBus: bus, Resolver: resolver{}}
 if err := RegisterEvents(bus, app); err != nil { t.Fatal(err) }
 if err := bus.callback(t.Context(), StartedEvent{Value: 1}); err != nil || bus.result != 12 { t.Fatal(err, bus.result) }
}
`, StableIDs{
		ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}},
		EventFields: map[string]map[string]int{"Started": {"value": 1}, "Completed": {"value": 1}},
	})
}
