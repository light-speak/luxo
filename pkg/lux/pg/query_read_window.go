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
	// Keep positional references bound to the original projection. For a named
	// order, project only the aggregate input and alias it outside the SELECT.
	projection, input, alias := col, "_value", "_window(_value)"
	if q.windowOrderUsesProjection() {
		if !q.retainsAggregateColumn(col) || !q.canRetainProjection() {
			return "", nil, aggregateProjectionError()
		}
		projection, input, alias = q.retainedColumns(), col, q.table
	}
	var query strings.Builder
	query.Grow(128 + len(q.table) + len(col))
	query.WriteString("SELECT COALESCE(")
	query.WriteString(operation)
	query.WriteByte('(')
	query.WriteString(input)
	query.WriteString("), 0) FROM (")
	args, err := q.appendWindowSource(&query, nil, projection, q.conds)
	if err != nil {
		return "", nil, err
	}
	query.WriteString(") AS ")
	query.WriteString(alias)
	return query.String(), args, nil
}

func (q *queryReader[T]) aggregateBatchSQL(specs []lux.AggregateSpec) (string, []any, error) {
	if !q.hasWindow() || len(specs) == 0 {
		return buildAggregateBatchSQL(q.table, q.conds, specs)
	}
	if q.windowOrderUsesProjection() {
		return q.aggregateBatchWithProjection(specs)
	}
	// Project inputs and predicate values where table-qualified references
	// are still in scope. Apply FILTER only after the common row window.
	var query strings.Builder
	query.Grow(112 + len(q.table) + 32*len(specs))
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
	query.WriteString(" FROM (")
	args, err := q.appendWindowSource(&query, args, projection.fields.String(), aggregateCommonConditions(q.conds))
	if err != nil {
		return "", nil, err
	}
	query.WriteString(") AS _window(")
	query.WriteString(projection.names.String())
	query.WriteByte(')')
	return query.String(), args, nil
}

func aggregateCommonConditions(conditions []lux.Condition) []lux.Condition {
	if slices.Contains(conditions, nil) {
		return slices.DeleteFunc(slices.Clone(conditions), func(c lux.Condition) bool { return c == nil })
	}
	return conditions
}

func (q *queryReader[T]) aggregateBatchWithProjection(specs []lux.AggregateSpec) (string, []any, error) {
	for _, spec := range specs {
		if spec.Column != "" && !q.retainsAggregateColumn(spec.Column) {
			return "", nil, aggregateProjectionError()
		}
		if !q.selectsAllColumns() && slices.ContainsFunc(spec.Conditions, func(c lux.Condition) bool { return c != nil }) {
			return "", nil, readWindowError("orderBy", "aggregate filters require all columns to preserve this ordering")
		}
	}
	if !q.canRetainProjection() {
		return "", nil, aggregateProjectionError()
	}
	var source strings.Builder
	source.Grow(96 + len(q.table))
	source.WriteByte('(')
	args, err := q.appendWindowSource(&source, nil, q.retainedColumns(), aggregateCommonConditions(q.conds))
	if err != nil {
		return "", nil, err
	}
	source.WriteString(") AS ")
	source.WriteString(q.table)
	return buildAggregateBatchSQLWithBindings(source.String(), nil, specs, args)
}

// Preserve the original target list when ORDER BY could refer to it.
// Appending inputs would change which positions are valid in SQL.
func (q *queryReader[T]) canRetainProjection() bool {
	return windowColumnOnly(q.table) && q.windowProjectionHasOnlyColumns(false)
}

func (q *queryReader[T]) retainedColumns() string {
	if len(q.fields) == 0 {
		return "*"
	}
	return strings.Join(q.fields, ", ")
}

func aggregateProjectionError() error {
	return readWindowError("orderBy", "cannot preserve the ordered aggregate window with this projection")
}

func (q *queryReader[T]) retainsAggregateColumn(column string) bool {
	name, rest := windowIdentifier(column)
	if qualifier, found := strings.CutPrefix(rest, "."); found && windowColumnName(name) == windowColumnName(strings.TrimSpace(q.table)) {
		name, rest = windowIdentifier(qualifier)
	}
	if name == "" || rest != "" {
		return false
	}
	if q.selectsAllColumns() {
		return true
	}
	for _, field := range q.fields {
		if field == name {
			return true
		}
		selected, _, _ := windowQualifiedIdentifier(field)
		if selected == name || windowColumnName(selected) == windowColumnName(name) {
			return true
		}
	}
	return false
}

func (q *queryReader[T]) selectsAllColumns() bool {
	return len(q.fields) == 0 || len(q.fields) == 1 && strings.TrimSpace(q.fields[0]) == "*"
}

func (q *queryReader[T]) windowProjectionHasOnlyColumns(allowAlias bool) bool {
	if q.selectsAllColumns() {
		return true
	}
	for _, field := range q.fields {
		name, rest, qualified := windowQualifiedIdentifier(field)
		// With multiple sources, an unqualified ORDER BY may resolve to the
		// projected column name instead of the aggregate input of the same name.
		if qualified && !allowAlias && !windowColumnOnly(q.table) {
			return false
		}
		if name == "" || rest != "" && (!allowAlias || !windowColumnAlias(rest)) {
			return false
		}
	}
	return true
}

// Only the ordinary named-column sort needs no projection to resolve it.
// Let PostgreSQL interpret all other order expressions in their original SELECT.
func (q *queryReader[T]) windowOrderUsesProjection() bool {
	if len(q.orderBy) == 0 || q.limitSet && q.limit == 0 {
		return false
	}
	qualifiedOnly := true
	for _, order := range q.orderBy {
		qualified, named := windowNamedOrder(order)
		if !named {
			return true
		}
		qualifiedOnly = qualifiedOnly && qualified
	}
	// A qualified ORDER BY cannot refer to an output alias. A direct column
	// alias leaves cardinality unchanged, unlike a projection expression.
	return !q.windowProjectionHasOnlyColumns(qualifiedOnly)
}

func windowNamedOrder(order string) (qualifiedOnly, named bool) {
	qualifiedOnly = true
	for {
		qualified, rest, ok := windowNamedOrderTerm(order)
		if !ok {
			return false, false
		}
		qualifiedOnly = qualifiedOnly && qualified
		if rest == "" {
			return qualifiedOnly, true
		}
		var comma bool
		if order, comma = strings.CutPrefix(rest, ","); !comma {
			return false, false
		}
	}
}

func windowNamedOrderTerm(order string) (qualified bool, rest string, ok bool) {
	name, rest, qualified := windowQualifiedIdentifier(order)
	if name == "" {
		return false, "", false
	}
	if rest == "" || rest == "ASC" || rest == "DESC" {
		return qualified, "", true
	}
	word, next := windowIdentifier(rest)
	if strings.EqualFold(word, "ASC") || strings.EqualFold(word, "DESC") {
		rest = next
		word, next = windowIdentifier(rest)
	}
	if strings.EqualFold(word, "NULLS") {
		firstOrLast, end := windowIdentifier(next)
		if strings.EqualFold(firstOrLast, "FIRST") || strings.EqualFold(firstOrLast, "LAST") {
			rest = end
		}
	}
	return qualified, rest, true
}

func windowColumnAlias(rest string) bool {
	kind, alias := windowIdentifier(rest)
	return strings.EqualFold(kind, "AS") && windowColumnOnly(alias)
}

func windowColumnOnly(column string) bool {
	name, rest := windowIdentifier(column)
	return name != "" && rest == ""
}

func windowQualifiedIdentifier(sql string) (name, rest string, qualified bool) {
	name, rest = windowIdentifier(sql)
	for strings.HasPrefix(rest, ".") && name != "" {
		qualified = true
		name, rest = windowIdentifier(rest[1:])
	}
	return name, rest, qualified
}

func windowColumnName(identifier string) string {
	if len(identifier) >= 2 && identifier[0] == '"' {
		return strings.ReplaceAll(identifier[1:len(identifier)-1], `""`, `"`)
	}
	return strings.ToLower(identifier)
}

// Recognize a single ordinary or double-quoted SQL identifier. Expressions
// are deliberately opaque because the PostgreSQL parser decides their meaning.
func windowIdentifier(sql string) (string, string) {
	sql = strings.TrimSpace(sql)
	if sql == "" {
		return "", ""
	}
	if sql[0] == '"' {
		for index := 1; index < len(sql); index++ {
			if sql[index] != '"' {
				continue
			}
			if index+1 < len(sql) && sql[index+1] == '"' {
				index++
				continue
			}
			return sql[:index+1], strings.TrimSpace(sql[index+1:])
		}
		return "", sql
	}
	if !isSQLIdentifier(sql[0]) || isSQLDigit(sql[0]) {
		return "", sql
	}
	end := 1
	for end < len(sql) && (isSQLIdentifier(sql[end]) || sql[end] == '$') {
		end++
	}
	if end == len(sql) {
		return sql, ""
	}
	return sql[:end], strings.TrimSpace(sql[end:])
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

func (q *queryReader[T]) appendWindowSource(query *strings.Builder, args []any, projection string, conditions []lux.Condition) ([]any, error) {
	if err := q.validateBounds(); err != nil {
		return nil, err
	}
	query.WriteString("SELECT ")
	query.WriteString(projection)
	if q.limitSet && q.limit == 0 {
		// Retain the column types for aggregates over an empty input.
		args = lux.AppendSelectFrom(query, args, q.table, conditions, nil, 0, 0)
		query.WriteString(" LIMIT 0")
		return args, nil
	}
	return lux.AppendSelectFrom(query, args, q.table, conditions, q.orderBy, q.limit, q.offset), nil
}
