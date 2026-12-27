package dataloader

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

type invoice struct{ total int }

func TestResolveRowsKeepsSourcePrivate(t *testing.T) {
	ctx := testScope(t, t.Context())
	input := map[int]*invoice{1: {}, 2: {}, 3: nil}
	cfg := Config{Wait: time.Second, MaxBatch: 1}
	var batches, resolutions int
	source := New(func(_ context.Context, _ []int, _ []*selection.Field) (map[int]*invoice, error) {
		batches++
		return input, nil
	}, cfg)
	loader := ResolveRows(source, func(_ context.Context, rows []*invoice, fields []*selection.Field) error {
		resolutions++
		if len(rows) != 2 {
			t.Errorf("resolved %d rows", len(rows))
		}
		for _, row := range rows {
			row.total = 7
		}
		return nil
	}, ComputedColumn{Name: "total"})
	if loader == source || loader.wait != cfg.Wait || loader.maxBatch != 1 {
		t.Fatal("resolving must preserve the original batching configuration")
	}
	for i, fields := range [][]*selection.Field{nil, {{Name: "id"}, {Name: "total"}}, {}, {{Name: "id"}}} {
		got, err := loader.LoadAll(ctx, []int{1, 2, 3}, fields)
		want := []int{7, 7, 0, 0}[i]
		if err != nil || got[1].total != want || got[2].total != want || got[3] != nil || len(got) != 3 {
			t.Fatalf("fields %v: %v, %v", fields, got, err)
		}
		if input[1].total != 0 || input[2].total != 0 {
			t.Fatal("resolver mutated a shared source row")
		}
	}
	if batches != 4 || resolutions != 2 {
		t.Fatalf("batches %d resolutions %d", batches, resolutions)
	}
}

func TestResolveRowsAddsOnlySelectedDependencies(t *testing.T) {
	id := &selection.Field{Name: "id"}
	total := &selection.Field{Name: "total"}
	quantity := &selection.Field{Name: "quantity"}
	archivedTotal := &selection.Field{Name: "archivedTotal"}
	archiveRef := &selection.Field{Name: "archiveRef"}
	explicitRef := &selection.Field{Name: "ref"}
	sentinel := &selection.Field{Name: "sentinel"}
	for _, test := range []struct {
		name   string
		prefix []*selection.Field
		want   []*selection.Field
	}{
		{"add shared dependency", []*selection.Field{id, nil, total, quantity}, []*selection.Field{id, nil, total, quantity, explicitRef}},
		{"keep explicit dependency", []*selection.Field{id, explicitRef, total}, []*selection.Field{id, explicitRef, total}},
		{"add both selected dependencies", []*selection.Field{total, archivedTotal}, []*selection.Field{total, archivedTotal, explicitRef, archiveRef}},
	} {
		t.Run(test.name, func(t *testing.T) {
			backing := append(slices.Clone(test.prefix), sentinel)
			fields := backing[:len(test.prefix)]
			source := New(func(_ context.Context, _ []int, received []*selection.Field) (map[int]*invoice, error) {
				if !slices.EqualFunc(received, test.want, func(a, b *selection.Field) bool {
					return a == b || (a != nil && b != nil && a.Name == b.Name)
				}) {
					t.Errorf("callback received %v, want %v", received, test.want)
				}
				return map[int]*invoice{1: {}}, nil
			}, Config{MaxBatch: 1})
			loader := ResolveRows(source, func(_ context.Context, _ []*invoice, received []*selection.Field) error {
				if !slices.Equal(received, test.prefix) {
					t.Errorf("resolver received an augmented selection: %v", received)
				}
				return nil
			}, ComputedColumn{Name: "total", Dependency: "ref"},
				ComputedColumn{Name: "quantity", Dependency: "ref"},
				ComputedColumn{Name: "archivedTotal", Dependency: "archiveRef"})
			if _, err := loader.Load(t.Context(), 1, fields); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(fields, test.prefix) || backing[len(fields)] != sentinel {
				t.Fatal("caller selection storage was modified")
			}
		})
	}
}

func TestResolveGroupsPreservesKeysAndOrder(t *testing.T) {
	input := map[int][]*invoice{1: {{total: 1}, nil, {total: 3}}, 2: nil, 3: {}, 4: {{total: 4}}}
	source := New(func(_ context.Context, _ []int, _ []*selection.Field) (map[int][]*invoice, error) {
		return input, nil
	}, DefaultConfig())
	calls := 0
	loader := ResolveGroups(source, func(_ context.Context, rows []*invoice, _ []*selection.Field) error {
		calls++
		var totals []int
		for _, row := range rows {
			totals = append(totals, row.total)
			row.total *= 2
		}
		slices.Sort(totals)
		if !slices.Equal(totals, []int{1, 3, 4}) {
			t.Fatalf("missing grouped rows: %v", totals)
		}
		return nil
	}, ComputedColumn{Name: "quantity"}, ComputedColumn{Name: "total"})
	rows, err := loader.LoadAll(testScope(t, t.Context()), []int{1, 2, 3, 4}, []*selection.Field{{Name: "total"}})
	if err != nil || calls != 1 || len(rows) != 4 || rows[1][0].total != 2 || rows[1][1] != nil ||
		rows[1][2].total != 6 || rows[2] != nil || rows[3] == nil || rows[4][0].total != 8 || input[1][0].total != 1 {
		t.Fatalf("resolved groups %v, calls %d, err %v", rows, calls, err)
	}
}

func TestDeferredResolutionKeepsSourcePrivate(t *testing.T) {
	project := selection.ReadProjection{
		Stored: []*selection.Field{{Name: "id"}, {Name: "ref"}},
		Keys:   map[string]*selection.Field{"total": {Name: "ref"}},
	}
	box := selection.ReadProjection{Children: map[string]selection.ReadProjection{"invoice": project}}
	for _, test := range []struct {
		name                  string
		fields                []*selection.Field
		stored                string
		deferResolution, copy bool
	}{
		{"deferred", project.Select([]*selection.Field{{Name: "total"}}), "ref", true, true},
		{"explicit dependency", project.Select([]*selection.Field{{Name: "ref"}, {Name: "total"}}), "ref", true, true},
		{"all", project.Select(nil), "id,ref", true, true},
		{"nested", selection.At(box.Select([]*selection.Field{{Name: "invoice"}}), "invoice"), "id,ref", true, true},
		{"stored only", project.Select([]*selection.Field{{Name: "id"}, {Name: "ref"}}), "id,ref", false, false},
		{"empty", project.Select([]*selection.Field{}), "", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cached := &invoice{total: 7}
			group := []*invoice{nil, cached}
			cfg := Config{MaxBatch: 2}
			ctx := WithDeferredResolution[struct{}](testScope(t, t.Context()))
			if test.deferResolution {
				ctx = WithDeferredResolution[invoice](ctx)
			}
			ctx, cancel := context.WithCancel(testScope(t, ctx))
			defer cancel()
			checkSelection := func(fields []*selection.Field) {
				if fields == nil || selection.Format(fields) != test.stored {
					t.Errorf("batch got %v, want %q", fields, test.stored)
				}
			}
			one := New(func(_ context.Context, _ []int, fields []*selection.Field) (map[int]*invoice, error) {
				checkSelection(fields)
				return map[int]*invoice{1: cached}, nil
			}, cfg)
			many := New(func(_ context.Context, _ []int, fields []*selection.Field) (map[int][]*invoice, error) {
				checkSelection(fields)
				return map[int][]*invoice{1: group}, nil
			}, cfg)
			resolve := func(context.Context, []*invoice, []*selection.Field) error {
				t.Fatal("load attempted to resolve a deferred or unselected aggregate")
				return nil
			}
			column := ComputedColumn{Name: "total", Dependency: "ref"}
			single, err := ResolveRows(one, resolve, column).Load(ctx, 1, test.fields)
			if err != nil || single == nil || single.total != 7 || (single != cached) != test.copy {
				t.Errorf("single = %p, source = %p, err = %v", single, cached, err)
			}
			list, err := ResolveGroups(many, resolve, column).Load(ctx, 1, test.fields)
			if err != nil || len(list) != 2 || list[0] != nil || list[1].total != 7 || (list[1] != cached) != test.copy {
				t.Fatalf("list = %v, source = %p, err = %v", list, cached, err)
			}
			if test.copy {
				single.total = 0
				list[1].total = 0
				list[1] = nil
				if cached.total != 7 || group[1] != cached {
					t.Fatal("deferred resolution modified the retained batch")
				}
			}
		})
	}
}

func TestResolveRowsFailures(t *testing.T) {
	failure := errors.New("resolve")
	source := New(func(_ context.Context, keys []int, _ []*selection.Field) (map[int]*invoice, error) {
		if keys[0] == 0 {
			return nil, failure
		}
		if keys[0] == 1 {
			return nil, nil
		}
		return map[int]*invoice{2: {}}, nil
	}, Config{MaxBatch: 1})
	calls := 0
	resolve := func(context.Context, []*invoice, []*selection.Field) error {
		calls++
		return failure
	}
	loader := ResolveRows(source, resolve, ComputedColumn{Name: "total"})
	ctx := testScope(t, t.Context())
	for key, want := range []error{failure, nil, failure} {
		if got, err := loader.Load(ctx, key, nil); got != nil || err != want {
			t.Fatalf("key %d returned %v %v", key, got, err)
		}
	}
	empty := New[int, *invoice](nil, Config{MaxBatch: 1})
	if _, err := ResolveRows(empty, resolve, ComputedColumn{Name: "total"}).Load(ctx, 2, nil); err != errNilBatchFunction || calls != 1 {
		t.Fatalf("empty batch %v; calls %d", err, calls)
	}
}

func TestResolutionStopsWhenSourceCancels(t *testing.T) {
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := New(func(context.Context, []int, []*selection.Field) (map[int]*invoice, error) {
		cancel()
		return map[int]*invoice{1: {}}, nil
	}, Config{MaxBatch: 1})
	resolved := ResolveRows(source, func(context.Context, []*invoice, []*selection.Field) error {
		t.Fatal("started a second query after cancellation")
		return nil
	}, ComputedColumn{Name: "total"})
	if _, err := resolved.Load(testScope(t, request), 1, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
