package pg

import (
	"context"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/errors"
)

// PageWithCount reads an API page and returns the filtered total.
// A zero page size requests all matching rows.
func (q *queryReader[T]) PageWithCount(ctx context.Context, page, pageSize int) ([]*T, int64, error) {
	if q.limitSet || q.offsetSet {
		return nil, 0, readWindowError("page", "cannot combine pagination with an explicit limit or offset")
	}
	if page < 1 {
		return nil, 0, readWindowError("page", "must be positive")
	}
	if pageSize < 0 {
		return nil, 0, readWindowError("pageSize", "must be non-negative")
	}
	high, offset := bits.Mul(uint(page-1), uint(pageSize))
	if high != 0 || offset > math.MaxInt {
		return q.pageBeyondOffset(ctx, page, pageSize)
	}
	return q.allWithCount(ctx, pageSize, int(offset))
}

// PostgreSQL counts are 64-bit even on a 32-bit client. Only return an empty
// page when the count proves that the requested offset is past the last row.
func (q *queryReader[T]) pageBeyondOffset(ctx context.Context, page, pageSize int) ([]*T, int64, error) {
	total, err := q.totalCount(ctx)
	if err == nil && int64(page-1) <= (total-1)/int64(pageSize) {
		return nil, 0, readWindowError("page", "offset exceeds platform range")
	}
	return nil, total, err
}

func readWindowError(param, message string) error {
	return errors.BadRequest.WithData(&errors.ParamError{Param: param, Error: message})
}

func (q *queryReader[T]) hasWindow() bool {
	return q.limitSet || q.offset != 0
}

// An explicit zero and an omitted limit both store 0. Only the former
// suppresses the read. Invalid input must never reach an unbounded builder.
func (q *queryReader[T]) skipRead() bool {
	return q.limitSet && q.limit <= 0 || q.offset < 0
}

func (q *queryReader[T]) emptyReadError(ctx context.Context) error {
	if err := q.validateBounds(); err != nil {
		return err
	}
	return ctx.Err()
}

func (q *queryReader[T]) validateBounds() error {
	if q.limit < 0 {
		return readWindowError("limit", "must be non-negative")
	}
	if q.offset < 0 {
		return readWindowError("offset", "must be non-negative")
	}
	return nil
}

func (q *queryReader[T]) totalCount(ctx context.Context) (int64, error) {
	query, args := lux.BuildCountSQL(q.table, q.conds)
	return q.db.QueryScalar[int64](ctx, query, args...)
}

func (q *queryReader[T]) intAggregate(ctx context.Context, operation, col string) (int64, error) {
	query, args, err := q.aggregateSQL(operation, col)
	if err != nil {
		return 0, err
	}
	return q.db.QueryScalar[int64](ctx, query, args...)
}

func (q *queryReader[T]) aggregateSQL(operation, col string) (string, []any, error) {
	if !q.hasWindow() {
		query, args := lux.BuildAggregateSQL(q.table, operation, col, q.conds)
		return query, args, nil
	}
	// The column may be a qualified identifier. Use a stable alias outside
	// the subquery and preserve the original numeric type through the driver.
	source, args, err := q.windowSource(1, col, q.conds)
	if err != nil {
		return "", nil, err
	}
	return "SELECT COALESCE(" + operation + "(_value), 0) FROM (" + source + ") AS _window(_value)", args, nil
}

func (q *queryReader[T]) aggregateBatchSQL(specs []lux.AggregateSpec) (string, []any, error) {
	if !q.hasWindow() || len(specs) == 0 {
		return buildAggregateBatchSQL(q.table, q.conds, specs)
	}
	// Project inputs and predicate values where table-qualified references
	// are still in scope. Apply FILTER only after the common row window.
	var query strings.Builder
	var projection windowProjection
	var args []any
	var scratch [128]byte
	filter := scratch[:0]
	query.WriteString("SELECT ")
	for i, spec := range specs {
		if i != 0 {
			query.WriteString(", ")
		}
		suffix := strconv.Itoa(i)
		if spec.Column != "" {
			spec.Column = projection.add(spec.Column, "_v"+suffix)
		}
		filter, args = appendAggregateConditionsSQL(filter[:0], spec.Conditions, args)
		if len(filter) != 0 {
			name := projection.add(string(filter), "_f"+suffix)
			filter = append(filter[:0], name...)
		}
		if err := appendPostgresAggregateExpression(&query, spec, filter); err != nil {
			return "", nil, err
		}
	}
	if projection.fields.Len() == 0 {
		projection.add("1", "_row")
	}
	// Like the unbounded batch, allow omitted conditions without rewriting
	// the query or a caller-owned slice in place.
	common := q.conds
	if slices.Contains(common, nil) {
		common = slices.DeleteFunc(slices.Clone(common), func(c lux.Condition) bool { return c == nil })
	}
	source, bindings, err := q.windowSource(len(args)+1, projection.fields.String(), common)
	if err != nil {
		return "", nil, err
	}
	query.WriteString(" FROM (")
	query.WriteString(source)
	query.WriteString(") AS _window(")
	query.WriteString(projection.names.String())
	query.WriteByte(')')
	if len(args) == 0 {
		return query.String(), bindings, nil
	}
	return query.String(), append(args, bindings...), nil
}

// Alias columns outside the subquery. Inside it, an alias could silently
// change ORDER BY when a table column happens to have the same name.
type windowProjection struct {
	fields, names strings.Builder
}

func (p *windowProjection) add(expression, name string) string {
	if p.fields.Len() != 0 {
		p.fields.WriteString(", ")
		p.names.WriteString(", ")
	}
	p.fields.WriteByte('(')
	p.fields.WriteString(expression)
	p.fields.WriteByte(')')
	p.names.WriteString(name)
	return name
}

func (q *queryReader[T]) windowSource(start int, fields string, conditions []lux.Condition) (string, []any, error) {
	if err := q.validateBounds(); err != nil {
		return "", nil, err
	}
	if q.limitSet && q.limit == 0 {
		// Retain the column types for aggregates over an empty input.
		rows, args := lux.BuildSelectSQLStartingAt(start, q.table, []string{fields}, conditions, nil, 0, 0)
		return rows + " LIMIT 0", args, nil
	}
	rows, args := lux.BuildSelectSQLStartingAt(start, q.table, []string{fields}, conditions, q.orderBy, q.limit, q.offset)
	return rows, args, nil
}
