package dataloader

import (
	"context"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

// ResolveRows decorates a custom batch for a single record per key. Resolution
// runs once per batch on shallow row copies so a loader may return cached rows.
func ResolveRows[K comparable, T any](source *Loader[K, *T], resolve func(context.Context, []*T, []*selection.Field) error, columns ...string) *Loader[K, *T] {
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
func ResolveGroups[K comparable, T any](source *Loader[K, []*T], resolve func(context.Context, []*T, []*selection.Field) error, columns ...string) *Loader[K, []*T] {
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

func resolvingLoader[K comparable, V, T any](source *Loader[K, V], resolve func(context.Context, []*T, []*selection.Field) error, columns []string, copyBatch func(map[K]V) (map[K]V, []*T)) *Loader[K, V] {
	if source == nil || source.batchFn == nil {
		return source
	}
	batch := source.batchFn
	return New(func(ctx context.Context, keys []K, fields []*selection.Field) (map[K]V, error) {
		values, err := batch(ctx, keys, fields)
		if err != nil || len(values) == 0 || !selectsColumn(fields, columns) {
			return values, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		results, rows := copyBatch(values)
		if len(rows) > 0 {
			if err := resolve(ctx, rows, fields); err != nil {
				return nil, err
			}
		}
		return results, nil
	}, Config{Wait: source.wait, MaxBatch: source.maxBatch})
}

func selectsColumn(fields []*selection.Field, columns []string) bool {
	for _, field := range fields {
		if field != nil && slices.Contains(columns, field.Name) {
			return true
		}
	}
	return fields == nil
}
