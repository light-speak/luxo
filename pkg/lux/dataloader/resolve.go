package dataloader

import (
	"context"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

// ComputedColumn identifies a computed field and the local storage field its
// resolver reads. An empty Dependency means the caller's selection is enough.
type ComputedColumn struct {
	Name       string
	Dependency string
}

type deferredResolutionKey[T any] struct{}

// WithDeferredResolution protects custom loader rows that may be written by a
// response resolver. Establish a request Scope after adding this setting.
func WithDeferredResolution[T any](ctx context.Context) context.Context {
	return context.WithValue(ctx, deferredResolutionKey[T]{}, true)
}

// ResolveRows decorates a custom batch for a single record per key. Resolution
// runs once per batch on shallow row copies so a loader may return cached rows.
func ResolveRows[K comparable, T any](source *Loader[K, *T], resolve func(context.Context, []*T, []*selection.Field) error, columns ...ComputedColumn) *Loader[K, *T] {
	return resolvingLoader(source, resolve, columns, func(values map[K]*T) (map[K]*T, []*T) {
		batch := newRowCopies[T](len(values))
		result := make(map[K]*T, len(values))
		for key, row := range values {
			result[key] = batch.clone(row)
		}
		return result, batch.rows
	})
}

// ResolveGroups is the list-valued form of ResolveRows. It preserves the order
// and nil entries within each key's result, including nil versus empty groups.
func ResolveGroups[K comparable, T any](source *Loader[K, []*T], resolve func(context.Context, []*T, []*selection.Field) error, columns ...ComputedColumn) *Loader[K, []*T] {
	return resolvingLoader(source, resolve, columns, func(values map[K][]*T) (map[K][]*T, []*T) {
		count := 0
		for _, group := range values {
			count += len(group)
		}
		batch := newRowCopies[T](count)
		result := make(map[K][]*T, len(values))
		for key, group := range values {
			items := slices.Clone(group)
			for i, row := range group {
				items[i] = batch.clone(row)
			}
			result[key] = items
		}
		return result, batch.rows
	})
}

// Allocate the batch's model storage once, even when the source repeats a key.
type rowCopies[T any] struct {
	values []T
	rows   []*T
}

func newRowCopies[T any](n int) rowCopies[T] {
	return rowCopies[T]{values: make([]T, n), rows: make([]*T, 0, n)}
}

func (b *rowCopies[T]) clone(row *T) *T {
	if row == nil {
		return nil
	}
	result := &b.values[len(b.rows)]
	*result = *row
	b.rows = append(b.rows, result)
	return result
}

type computedColumn struct {
	name       string
	dependency selection.Field
}

func resolvingLoader[K comparable, V, T any](source *Loader[K, V], resolve func(context.Context, []*T, []*selection.Field) error, columns []ComputedColumn, copyBatch func(map[K]V) (map[K]V, []*T)) *Loader[K, V] {
	if source == nil || source.batchFn == nil {
		return source
	}
	// BatchFn treats selections as immutable, so dependency field nodes can be
	// shared across dispatches and only the augmented slice needs allocation.
	bindings := make([]computedColumn, len(columns))
	for i, column := range columns {
		bindings[i] = computedColumn{name: column.Name, dependency: selection.Field{Name: column.Dependency}}
	}
	batch := source.batchFn
	decorated := New(func(ctx context.Context, keys []K, fields []*selection.Field) (map[K]V, error) {
		batchFields, selected := computedBatchFields(fields, bindings)
		values, err := batch(ctx, keys, batchFields)
		if err != nil || len(values) == 0 {
			return values, err
		}
		if !selected && (len(fields) == 0 || ctx.Value(deferredResolutionKey[T]{}) == nil) {
			return values, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		results, rows := copyBatch(values)
		if selected && len(rows) > 0 {
			if err := resolve(ctx, rows, fields); err != nil {
				return nil, err
			}
		}
		return results, nil
	}, Config{Wait: source.wait, MaxBatch: source.maxBatch})
	decorated.bySelection = source.bySelection
	return decorated
}

// Keep the public selection for resolution and add storage dependencies only
// to the batch callback's view. A nil selection already requests all fields.
func computedBatchFields(fields []*selection.Field, columns []computedColumn) ([]*selection.Field, bool) {
	if fields == nil {
		return nil, true
	}
	batchFields := fields
	selected, copied := false, false
	for _, field := range fields {
		if field == nil {
			continue
		}
		index := slices.IndexFunc(columns, func(column computedColumn) bool { return column.name == field.Name })
		if index < 0 {
			continue
		}
		selected = true
		dependency := &columns[index].dependency
		if dependency.Name == "" || slices.ContainsFunc(batchFields, func(field *selection.Field) bool {
			return field != nil && field.Name == dependency.Name
		}) {
			continue
		}
		if !copied {
			batchFields = make([]*selection.Field, len(fields), len(fields)+min(len(fields), len(columns)))
			copy(batchFields, fields)
			copied = true
		}
		batchFields = append(batchFields, dependency)
	}
	return batchFields, selected
}
