package api

import (
	"context"
	"sync"

	"github.com/light-speak/luxo/internal/panicerror"
	"github.com/light-speak/luxo/pkg/lux/errors"
)

// TaskPhase lets a generated task publish completion of its initial memory
// accesses before a blocking operation. Each phase has one publishing task.
type TaskPhase struct {
	done chan struct{}
}

// NewTaskPhase creates a completion signal for one task's initial phase.
func NewTaskPhase() TaskPhase {
	return TaskPhase{done: make(chan struct{})}
}

// Publish releases waiters. Only the task owning the phase may publish it.
func (p TaskPhase) Publish() {
	if p.done == nil {
		return
	}
	select {
	case <-p.done:
	default:
		close(p.done)
	}
}

// Wait waits for publication of an initialized phase.
func (p TaskPhase) Wait() {
	<-p.done
}

// WaitIfEnabled waits for a phase that was created conditionally.
func (p TaskPhase) WaitIfEnabled() {
	if p.done != nil {
		p.Wait()
	}
}

// TaskMemoryGuard tracks one task's ownership of its shared-memory mutex
// across suspension and cleanup. Its zero value has no mutex to acquire.
type TaskMemoryGuard struct {
	mutex *sync.Mutex
	held  bool
}

// AcquireTaskMemory acquires the shared-memory mutex for the current task.
func AcquireTaskMemory(mutex *sync.Mutex) TaskMemoryGuard {
	guard := TaskMemoryGuard{mutex: mutex}
	guard.Acquire()
	return guard
}

// Acquire returns whether the task acquired the mutex on this call.
func (guard *TaskMemoryGuard) Acquire() bool {
	if guard.mutex == nil || guard.held {
		return false
	}
	guard.mutex.Lock()
	guard.held = true
	return true
}

// Release unlocks the mutex if this task still owns it.
func (guard *TaskMemoryGuard) Release() {
	if guard.held {
		guard.held = false
		guard.mutex.Unlock()
	}
}

// ChannelSendValue evaluates a send operand with the channel's element type.
// Generated tasks use it before releasing their memory lock and sending.
func ChannelSendValue[T any](_ chan<- T, value T) T {
	return value
}

// ChannelRangeReceive waits for one iteration of a generated await range.
func ChannelRangeReceive[T any](ctx context.Context, channel <-chan T) (T, bool, error) {
	if ctx.Err() == nil {
		select {
		case value, open := <-channel:
			return value, open, nil
		case <-ctx.Done():
		}
	}
	var zero T
	return zero, false, context.Cause(ctx)
}

// GoPhase starts a task that may publish its initial phase before blocking.
// If the task exits first, the group records its outcome before publishing.
func (g *TaskGroup) GoPhase(phase TaskPhase, task func() error) {
	if task == nil {
		g.fail(errors.InternalError.WithCause(errTaskHandlerMissing))
		phase.Publish()
		return
	}
	g.pending.Add(1)
	go g.runPhaseTask(task, phase)
}

func (g *TaskGroup) runPhaseTask(task func() error, phase TaskPhase) {
	returned := false
	defer func() {
		if !returned {
			cause := errTaskDidNotReturn
			if value := recover(); value != nil {
				cause = panicerror.New("panic: ", value)
			}
			g.fail(errors.InternalError.WithCause(cause))
		}
		phase.Publish()
		g.pending.Done()
	}()
	err := task()
	returned = true
	if err != nil {
		g.fail(err)
	}
}
