package api

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

type hostileTaskPanic struct{}

func (hostileTaskPanic) Error() string  { panic("must not format panic payload") }
func (hostileTaskPanic) String() string { panic("must not format panic payload") }

func TestChannelSendValueUsesTheChannelElement(t *testing.T) {
	type identifier int64
	var identifiers chan<- identifier
	if got := ChannelSendValue(identifiers, 1<<40); got != 1<<40 {
		t.Fatalf("identifier = %d", got)
	}
	var optional chan *identifier
	if got := ChannelSendValue(optional, nil); got != nil {
		t.Fatalf("optional identifier = %v", got)
	}
}

func TestChannelRangeReceiveDistinguishesNilAndClosed(t *testing.T) {
	channel := make(chan *int64, 1)
	channel <- nil
	close(channel)
	if value, open, err := ChannelRangeReceive(t.Context(), channel); value != nil || !open || err != nil {
		t.Fatalf("nil element = %v, %v, %v", value, open, err)
	}
	if value, open, err := ChannelRangeReceive(t.Context(), channel); value != nil || open || err != nil {
		t.Fatalf("closed channel = %v, %v, %v", value, open, err)
	}
}

func TestChannelRangeReceivePreservesCancellationCause(t *testing.T) {
	cause := errors.New("range canceled")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	channel := make(chan int64, 1)
	channel <- 17
	if value, open, err := ChannelRangeReceive(ctx, channel); value != 0 || open || err != cause || len(channel) != 1 {
		t.Fatalf("previously canceled range = %d, %v, %v, remaining = %d", value, open, err, len(channel))
	}

	ctx, cancel = context.WithCancelCause(t.Context())
	waiting := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, _, err := ChannelRangeReceive(channelRangeObservedContext{Context: ctx, waiting: waiting}, make(chan int64))
		result <- err
	}()
	<-waiting
	cancel(cause)
	if err := <-result; err != cause {
		t.Fatalf("cancellation while waiting = %v", err)
	}
}

type channelRangeObservedContext struct {
	context.Context
	waiting chan struct{}
}

func (c channelRangeObservedContext) Done() <-chan struct{} {
	close(c.waiting)
	return c.Context.Done()
}

func TestTaskGroupSuccessAndContext(t *testing.T) {
	type key struct{}
	parent := context.WithValue(t.Context(), key{}, int64(9007199254740993))
	group, ctx := NewTaskGroup(parent)
	if ctx.Value(key{}) != int64(9007199254740993) || ctx.Err() != nil {
		t.Fatal("parent values changed")
	}
	var count atomic.Int64
	for range 64 {
		group.Go(func() error { count.Add(1); return nil })
	}
	if err := group.Wait(); err != nil || count.Load() != 64 {
		t.Fatal(count.Load(), err)
	}
	if ctx.Err() != context.Canceled || parent.Err() != nil {
		t.Fatal("wrong cancellation boundary", ctx.Err(), parent.Err())
	}
	if err := group.Wait(); err != nil {
		t.Fatal("repeat wait changed result", err)
	}
}

func TestTaskGroupAbnormalExit(t *testing.T) {
	for _, sample := range []struct {
		name string
		task func() error
	}{
		{"string-panic", func() error { panic("private native panic") }},
		{"opaque-panic", func() error { panic(hostileTaskPanic{}) }},
		{"nil-panic", func() error { panic(nil) }},
		{"goexit", func() error { runtime.Goexit(); return nil }},
		{"nil-handler", nil},
	} {
		t.Run(sample.name, func(t *testing.T) {
			group, ctx := NewTaskGroup(t.Context())
			group.Go(sample.task)
			err := group.Wait()
			failure, ok := errors.AsType[*luxerrors.AppError](err)
			if !ok || failure.Code != 500 || !failure.Internal {
				t.Fatal("abnormal exit was not private failure", err)
			}
			if context.Cause(ctx) != err {
				t.Fatal("lost cancellation cause")
			}
		})
	}
}

func TestTaskGroupFirstErrorCancelsSibling(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	group, ctx := NewTaskGroup(parent)
	ready, stopped := make(chan struct{}), make(chan struct{})
	group.Go(func() error { close(ready); <-ctx.Done(); close(stopped); return ctx.Err() })
	failure := errors.New("business failure")
	group.Go(func() error { <-ready; return failure })
	if err := group.Wait(); err != failure {
		t.Fatal("business error identity changed", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("returned before sibling stopped")
	}
	if parent.Err() != nil || context.Cause(ctx) != failure {
		t.Fatal("lost cancellation isolation")
	}
}

func TestTaskGroupZeroAndEmpty(t *testing.T) {
	var zero TaskGroup
	zero.Go(func() error { return nil })
	if err := zero.Wait(); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("without context")
	var failed TaskGroup
	failed.Go(func() error { return failure })
	if err := failed.Wait(); err != failure {
		t.Fatal(err)
	}
	group, ctx := NewTaskGroup(t.Context())
	if err := group.Wait(); err != nil || ctx.Err() != context.Canceled {
		t.Fatal(err, ctx.Err())
	}
}

func TestTaskGroupAbnormalExitCancelsSibling(t *testing.T) {
	for _, sample := range []struct {
		name string
		fail func()
	}{
		{"panic", func() { panic("private task") }},
		{"goexit", runtime.Goexit},
	} {
		t.Run(sample.name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			group, ctx := NewTaskGroup(parent)
			ready, stopped := make(chan struct{}), make(chan struct{})
			group.Go(func() error { close(ready); <-ctx.Done(); close(stopped); return ctx.Err() })
			group.Go(func() error { <-ready; sample.fail(); return nil })
			err := group.Wait()
			failure, ok := errors.AsType[*luxerrors.AppError](err)
			if !ok || failure.Code != 500 || !failure.Internal || parent.Err() != nil {
				t.Fatal("abnormal task did not cancel sibling", err, parent.Err())
			}
			select {
			case <-stopped:
			default:
				t.Fatal("wait returned before sibling cleanup")
			}
		})
	}
}

func TestTaskPhaseKeepsItsFirstPublication(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	group, ctx := NewTaskGroup(parent)
	phase := NewTaskPhase()
	resumed := make(chan struct{})
	failure := errors.New("failed after memory publication")
	group.GoPhase(phase, func() error {
		phase.Publish()
		select {
		case <-resumed:
			return failure
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	group.Go(func() error {
		phase.Wait()
		close(resumed)
		return nil
	})
	if err := group.Wait(); err != failure {
		t.Fatalf("completion = %v", err)
	}
}

func TestTaskMemoryGuardTracksCleanupAcrossSuspension(t *testing.T) {
	var mutex sync.Mutex
	guard := AcquireTaskMemory(&mutex)
	defer guard.Release()
	if mutex.TryLock() || guard.Acquire() {
		t.Fatal("task released or reacquired a mutex it still owns")
	}
	guard.Release()
	guard.Release()
	if !mutex.TryLock() {
		t.Fatal("a suspended task retained its mutex")
	}
	mutex.Unlock()
	if !guard.Acquire() {
		t.Fatal("the task could not reacquire its mutex")
	}
	guard.Release()
	var optional TaskMemoryGuard
	if optional.Acquire() {
		t.Fatal("a disabled guard reported ownership")
	}
	optional.Release()
}

func TestTaskPhaseWaitIfEnabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var phase TaskPhase
		if enabled {
			phase = NewTaskPhase()
		}
		phase.Publish()
		done := make(chan struct{})
		go func() {
			phase.WaitIfEnabled()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("phase retained a waiter with enabled=%v", enabled)
		}
	}
}

func TestTaskPhaseFailedWaitObservesCancellation(t *testing.T) {
	for _, cause := range []struct {
		name string
		task func() error
	}{
		{"ordinary error", func() error { return errors.New("task failed") }},
		{"panic", func() error { panic("task failed") }},
		{"goexit", func() error { runtime.Goexit(); return nil }},
		{"nil task", nil},
	} {
		t.Run(cause.name, func(t *testing.T) {
			group, ctx := NewTaskGroup(t.Context())
			phase := NewTaskPhase()
			var observed error
			group.GoPhase(phase, cause.task)
			group.Go(func() error { phase.Wait(); observed = context.Cause(ctx); return nil })
			if err := group.Wait(); err == nil || observed != err {
				t.Fatalf("task = %v, peer = %v", err, observed)
			}
		})
	}
}
