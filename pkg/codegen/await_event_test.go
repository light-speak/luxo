package codegen

import "testing"

func TestGeneratedScalarEventListenerUsesAwaitImports(t *testing.T) {
	runGeneratedFixture(t, `event Started(value: Int)
event Completed(value: Int)
on Started {
 await {
  val before = it.value
  val after = it.value + 1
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
func TestAwaitedEvent(t *testing.T) {
 bus := &listenerBus{}
 app := &App{EventBus: bus}
 if err := RegisterEvents(bus, app); err != nil { t.Fatal(err) }
 if err := bus.callback(t.Context(), StartedEvent{Value: 1}); err != nil || bus.result != 12 { t.Fatal(err, bus.result) }
}
`, StableIDs{
		EventFields: map[string]map[string]int{"Started": {"value": 1}, "Completed": {"value": 1}},
	})
}
