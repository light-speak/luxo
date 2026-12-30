package dataloader

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestBySelectionBatchesOnlyEqualReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := testScope(t, t.Context())
		var calls atomic.Int32
		rejected := errors.New("required relation missing")
		loader := NewBySelection(func(_ context.Context, keys []int, fields []*selection.Field) (map[int]int, error) {
			calls.Add(1)
			switch {
			case fields == nil:
				return nil, rejected
			case len(fields) == 0:
				return map[int]int{3: 30}, nil
			case fields[0].Children == nil:
				return map[int]int{1: 11}, nil
			default:
				if !slices.Equal(keys, []int{1, 2}) {
					t.Errorf("keys %v, expected deduplicated nested keys 1 and 2", keys)
				}
				return map[int]int{1: 10, 2: 20}, nil
			}
		}, Config{Wait: time.Hour, MaxBatch: 6})
		var completed atomic.Int32
		read := func(k int, f []*selection.Field, expected int, expectedErr error) {
			go func() {
				got, err := loader.Load(ctx, k, f)
				if got != expected || !errors.Is(err, expectedErr) {
					t.Errorf("key %d: %d, %v; expected %d, %v", k, got, err, expected, expectedErr)
				}
				completed.Add(1)
			}()
			synctest.Wait()
		}
		nested := func() []*selection.Field {
			return []*selection.Field{{Name: "author", Children: []*selection.Field{{Name: "id"}}}}
		}
		read(1, nil, 0, rejected)
		read(1, nested(), 10, nil)
		read(1, []*selection.Field{{Name: "author"}}, 11, nil)
		read(2, nested(), 20, nil)
		read(3, []*selection.Field{}, 30, nil)
		if calls.Load() != 0 {
			t.Fatal("batch dispatched before the shared threshold")
		}
		read(1, nested(), 10, nil)
		if calls.Load() != 4 || completed.Load() != 6 {
			t.Fatalf("calls=%d completed=%d", calls.Load(), completed.Load())
		}
	})
}

func TestBySelectionCancelQueuedGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		scope := testScope(t, ctx)
		loader := NewBySelection(func(context.Context, []int, []*selection.Field) (map[int]int, error) {
			t.Error("canceled batch dispatched")
			return nil, nil
		}, Config{Wait: time.Minute})
		errorsSeen := make(chan error, 2)
		for _, fields := range [][]*selection.Field{nil, {{Name: "id"}}} {
			go func() { _, err := loader.Load(scope, 1, fields); errorsSeen <- err }()
			synctest.Wait()
		}
		loader.mu.Lock()
		var pending *batch[int, int]
		for _, b := range loader.batches {
			pending = b
		}
		loader.mu.Unlock()
		if pending == nil || pending.next == nil {
			t.Fatal("missing pending groups")
		}
		cancel()
		synctest.Wait()
		// Stop cannot retract a timer callback already queued by the runtime.
		pending.run()
		for b := pending; b != nil; b = b.next {
			select {
			case <-b.done:
				if !errors.Is(b.err, context.Canceled) {
					t.Errorf("group error %v", b.err)
				}
			default:
				t.Fatal("group did not complete")
			}
			if err := <-errorsSeen; !errors.Is(err, context.Canceled) {
				t.Errorf("Load returned %v", err)
			}
		}
	})
}

func TestBySelectionTimerKeepsCallbackFailuresLocal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scope := testScope(t, t.Context())
		loader := NewBySelection(func(_ context.Context, keys []int, fields []*selection.Field) (map[int]int, error) {
			if fields == nil {
				runtime.Goexit()
			}
			return map[int]int{keys[0]: 42}, nil
		}, Config{Wait: time.Second})
		done := make(chan error, 1)
		go func() { _, err := loader.Load(scope, 1, nil); done <- err }()
		synctest.Wait()
		got, err := loader.Load(scope, 1, []*selection.Field{{Name: "id"}})
		if got != 42 || err != nil {
			t.Fatalf("independent group got %d, %v", got, err)
		}
		if err := <-done; !errors.Is(err, errBatchInterrupted) {
			t.Fatalf("callback returned %v", err)
		}
	})
}

func TestBySelectionSurvivesResolverDecoration(t *testing.T) {
	cfg := Config{Wait: time.Hour, MaxBatch: 2}
	missing := errors.New("required relation missing")
	column := ComputedColumn{Name: "required", Dependency: "key"}
	resolve := func(_ context.Context, rows []*int, _ []*selection.Field) error {
		for _, row := range rows {
			if *row == 2 {
				return missing
			}
		}
		return nil
	}
	rows := NewBySelection(func(_ context.Context, keys []int, _ []*selection.Field) (map[int]*int, error) {
		m := make(map[int]*int)
		for _, key := range keys {
			m[key] = &key
		}
		return m, nil
	}, cfg)
	groups := NewBySelection(func(_ context.Context, keys []int, _ []*selection.Field) (map[int][]*int, error) {
		m := make(map[int][]*int)
		for _, key := range keys {
			m[key] = []*int{&key}
		}
		return m, nil
	}, cfg)
	t.Run("rows", func(t *testing.T) { checkProjectedResolver(t, ResolveRows(rows, resolve, column), missing) })
	t.Run("groups", func(t *testing.T) { checkProjectedResolver(t, ResolveGroups(groups, resolve, column), missing) })
}

func checkProjectedResolver[V any](t *testing.T, loader *Loader[int, V], missing error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx := testScope(t, t.Context())
		done := make(chan error, 1)
		go func() { _, err := loader.Load(ctx, 2, []*selection.Field{{Name: "id"}}); done <- err }()
		synctest.Wait()
		required := []*selection.Field{{Name: "required"}}
		if _, err := loader.Load(ctx, 1, required); err != nil {
			t.Errorf("unrelated row entered resolver: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("unselected field failed: %v", err)
		}
		if _, err := loader.LoadAll(ctx, []int{2}, required); !errors.Is(err, missing) {
			t.Fatalf("missing selected field got %v", err)
		}
	})
}
