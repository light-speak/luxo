package lux

import (
	"strconv"
	"strings"
	"time"
)

// AggregateFunction is a database-independent scalar aggregate operation.
// Backend packages translate it into their native query language.
type AggregateFunction string

const (
	AggregateCount AggregateFunction = "COUNT"
	AggregateSum   AggregateFunction = "SUM"
	AggregateAvg   AggregateFunction = "AVG"
	AggregateMin   AggregateFunction = "MIN"
	AggregateMax   AggregateFunction = "MAX"
)

// AggregateSpec describes one scalar result in a fused aggregate query.
// Conditions are additional to the common conditions already held by Query.
type AggregateSpec struct {
	Function   AggregateFunction
	Column     string
	Conditions []Condition
}

// --- SQL builder functions (shared by PG, MySQL, SQLite) ---

// BuildSelectSQL builds a SELECT query string with args.
func BuildSelectSQL(table string, fields []string, conds []Condition, orderBy []string, limit, offset int) (string, []any) {
	return BuildSelectSQLStartingAt(1, table, fields, conds, orderBy, limit, offset)
}

// BuildSelectSQLStartingAt builds a SELECT fragment using the given first bound
// parameter index so it can follow parameters in an enclosing statement.
func BuildSelectSQLStartingAt(argIdx int, table string, fields []string, conds []Condition, orderBy []string, limit, offset int) (string, []any) {
	var b strings.Builder
	size := selectPrefixSize(table, fields)
	// A window alone has a known minimum width. Include it in the first
	// allocation without inspecting bindings or evaluating a condition.
	plain := len(conds) == 0 && len(orderBy) == 0
	if plain {
		if limit > 0 {
			size += len(" LIMIT $1")
		}
		if offset > 0 {
			size += len(" OFFSET $1")
		}
	}
	b.Grow(size)
	if len(fields) == 0 {
		b.WriteString("SELECT *")
	} else {
		b.WriteString("SELECT ")
		b.WriteString(fields[0])
		for _, field := range fields[1:] {
			b.WriteString(", ")
			b.WriteString(field)
		}
	}
	b.WriteString(" FROM ")
	b.WriteString(table)
	if plain && limit <= 0 && offset <= 0 {
		return b.String(), nil
	}
	args := appendSelectClauses(&b, nil, argIdx, conds, orderBy, limit, offset)
	return b.String(), args
}

// AppendSelectFrom adds FROM and the remaining query clauses after a SELECT
// list. Bound parameters continue after those already present in args.
func AppendSelectFrom(b *strings.Builder, args []any, table string, conds []Condition, orderBy []string, limit, offset int) []any {
	b.WriteString(" FROM ")
	b.WriteString(table)
	if len(conds) == 0 && len(orderBy) == 0 && limit <= 0 && offset <= 0 {
		return args
	}
	return appendSelectClauses(b, args, len(args)+1, conds, orderBy, limit, offset)
}

func appendSelectClauses(b *strings.Builder, args []any, argIdx int, conds []Condition, orderBy []string, limit, offset int) []any {
	if len(conds) == 0 && len(orderBy) == 0 {
		if args == nil && limit > 0 && offset > 0 {
			args = make([]any, 0, 2)
		}
	} else {
		if args == nil {
			args = selectBindings(conds, limit, offset)
		}
		argIdx, args = appendWhere(b, argIdx, args, conds)
		appendOrderBy(b, orderBy)
	}
	appendLimitOffset(b, &argIdx, &args, limit, offset)

	return args
}

// Reserve only known bindings. Other conditions can bind any number of
// parameters, including none. Do not evaluate them to estimate their size.
func selectBindings(conditions []Condition, limit, offset int) []any {
	n := 0
	if limit > 0 {
		n++
	}
	if offset > 0 {
		n++
	}
	for _, condition := range conditions {
		if _, ok := condition.(*cmpCond); !ok {
			break
		}
		n++
	}
	if n < 2 {
		return nil
	}
	return make([]any, 0, n)
}

func selectPrefixSize(table string, fields []string) int {
	size := len("SELECT  FROM ") + len(table)
	if len(fields) == 0 {
		return size + 1
	}
	size += (len(fields) - 1) * len(", ")
	for _, field := range fields {
		size += len(field)
	}
	return size
}

// BuildExistsSQL builds a SELECT EXISTS(SELECT 1 FROM ... WHERE ... LIMIT 1) query.
func BuildExistsSQL(table string, conds []Condition) (string, []any) {
	var b strings.Builder
	var args []any
	argIdx := 1
	b.WriteString("SELECT EXISTS(SELECT 1 FROM ")
	b.WriteString(table)
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	_ = argIdx
	b.WriteString(" LIMIT 1)")
	return b.String(), args
}

// BuildCountSQL builds a SELECT COUNT(*) query.
func BuildCountSQL(table string, conds []Condition) (string, []any) {
	const prefix = "SELECT COUNT(*) FROM "
	var b strings.Builder
	var args []any
	argIdx := 1
	b.Grow(len(prefix) + len(table))
	b.WriteString(prefix)
	b.WriteString(table)
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	_ = argIdx
	return b.String(), args
}

// BuildAggregateSQL builds a SELECT AGG(col) query (e.g., SUM, AVG, MIN, MAX).
func BuildAggregateSQL(table, fn, col string, conds []Condition) (string, []any) {
	var b strings.Builder
	var args []any
	argIdx := 1
	b.Grow(len("SELECT COALESCE((), 0) FROM ") + len(fn) + len(col) + len(table))
	b.WriteString("SELECT COALESCE(")
	b.WriteString(fn)
	b.WriteByte('(')
	b.WriteString(col)
	b.WriteString("), 0) FROM ")
	b.WriteString(table)
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	_ = argIdx
	return b.String(), args
}

// BuildDeleteSQL builds a DELETE query.
func BuildDeleteSQL(table string, conds []Condition) (string, []any) {
	var b strings.Builder
	var args []any
	argIdx := 1
	b.WriteString("DELETE FROM ")
	b.WriteString(table)
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	_ = argIdx
	return b.String(), args
}

// BuildDeleteWindowConditionSQL selects primary keys in the statement snapshot
// and includes the same predicate for DELETE to recheck on the target row.
func BuildDeleteWindowConditionSQL(argIdx int, table, key string, conds []Condition, orderBy []string, limit, offset int) (string, []any) {
	var b strings.Builder
	var args []any
	b.Grow(len(" IN (SELECT  FROM )") + 2*len(key) + len(table))
	b.WriteString(key)
	b.WriteString(" IN (SELECT ")
	b.WriteString(key)
	b.WriteString(" FROM ")
	b.WriteString(table)
	whereStart := b.Len()
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	whereEnd := b.Len()
	appendOrderBy(&b, orderBy)
	appendLimitOffset(&b, &argIdx, &args, limit, offset)
	b.WriteByte(')')
	if whereEnd != whereStart {
		predicate := b.String()[whereStart+len(" WHERE ") : whereEnd]
		b.WriteString(" AND (")
		b.WriteString(predicate)
		b.WriteByte(')')
	}
	return b.String(), args
}

// BuildUpdateSQL builds an UPDATE query.
func BuildUpdateSQL(table string, sets []SetField, conds []Condition) (string, []any) {
	var b strings.Builder
	var args []any
	argIdx := 1
	b.WriteString("UPDATE ")
	b.WriteString(table)
	b.WriteString(" SET ")
	var tmp [20]byte
	for i, s := range sets {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(s.Col)
		if s.Atomic != "" {
			// Atomic: col = col + $N
			b.WriteString(" = ")
			b.WriteString(s.Col)
			b.WriteByte(' ')
			b.WriteString(s.Atomic)
			b.WriteString(" $")
		} else {
			b.WriteString(" = $")
		}
		b.Write(strconv.AppendInt(tmp[:0], int64(argIdx), 10))
		args = append(args, s.Val)
		argIdx++
	}
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	_ = argIdx
	return b.String(), args
}

// BuildSoftDeleteSQL builds an UPDATE that marks matching live rows as deleted.
func BuildSoftDeleteSQL(table string, deletedAt time.Time, conds []Condition) (string, []any) {
	const assignment = " SET deleted_at = $1"
	const guard = "deleted_at IS NULL"
	var b strings.Builder
	b.Grow(len("UPDATE ") + len(table) + len(assignment) + len(" WHERE ") + len(guard))
	b.WriteString("UPDATE ")
	b.WriteString(table)
	b.WriteString(assignment)
	args := []any{deletedAt}
	if len(conds) == 0 {
		b.WriteString(" WHERE ")
	} else {
		_, args = appendWhere(&b, 2, args, conds)
		b.WriteString(" AND ")
	}
	b.WriteString(guard)
	return b.String(), args
}

func appendWhere(b *strings.Builder, argIdx int, args []any, conds []Condition) (int, []any) {
	if len(conds) == 0 {
		return argIdx, args
	}
	b.WriteString(" WHERE ")
	var scratch [32]byte
	for i, c := range conds {
		if i > 0 {
			b.WriteString(" AND ")
		}
		if comparison, ok := c.(*cmpCond); ok {
			b.Write(comparison.appendSQL(scratch[:0], argIdx))
			args = append(args, comparison.val)
			argIdx++
			continue
		}
		frag, cArgs := c.ToSQL(argIdx)
		b.WriteString(frag)
		args = append(args, cArgs...)
		argIdx += len(cArgs)
	}
	return argIdx, args
}

func appendOrderBy(b *strings.Builder, orderBy []string) {
	if len(orderBy) == 0 {
		return
	}
	b.WriteString(" ORDER BY ")
	b.WriteString(strings.Join(orderBy, ", "))
}

// GroupAgg represents one explicitly selected column in a GROUP BY query.
type GroupAgg struct {
	Fn    string // "SUM", "AVG", "COUNT", "MAX", "MIN", or empty for a grouping key
	Col   string // column to aggregate, empty for COUNT(*)
	Alias string // result alias in output
}

// SQLExpression shares aggregate spelling between SELECT and checked HAVING.
// Column/function identifiers must originate from the trusted schema, not input.
func (a GroupAgg) SQLExpression() string {
	var b strings.Builder
	appendGroupExpression(&b, a)
	return b.String()
}

func appendGroupExpression(b *strings.Builder, agg GroupAgg) {
	if agg.Fn == "" {
		b.WriteString(agg.Col)
		return
	}
	if agg.Col == "" {
		b.WriteString(agg.Fn)
		b.WriteString("(*)")
		return
	}
	coalesce := agg.Fn == "SUM" || agg.Fn == "AVG"
	if coalesce {
		b.WriteString("COALESCE(")
	}
	b.WriteString(agg.Fn)
	b.WriteByte('(')
	b.WriteString(agg.Col)
	b.WriteByte(')')
	if coalesce {
		b.WriteString(", 0)")
	}
}

// BuildGroupBySQL selects only the requested columns, in projection order.
// Grouping keys need not be returned, and may be renamed by the projection.
func BuildGroupBySQL(table string, groupCols []string, aggs []GroupAgg, conds []Condition, orderBy []string, limit, offset int, having ...Condition) (string, []any) {
	var b strings.Builder
	var args []any
	argIdx := 1

	b.WriteString("SELECT ")
	for i, agg := range aggs {
		if i > 0 {
			b.WriteString(", ")
		}
		appendGroupExpression(&b, agg)
		if agg.Alias != "" {
			b.WriteString(" AS ")
			b.WriteString(agg.Alias)
		}
	}
	b.WriteString(" FROM ")
	b.WriteString(table)
	argIdx, args = appendWhere(&b, argIdx, args, conds)
	b.WriteString(" GROUP BY ")
	b.WriteString(strings.Join(groupCols, ", "))
	if len(having) != 0 {
		group := conditionGroup{operator: " AND ", emptySQL: "TRUE", conditions: having}
		fragment, values := group.ToSQL(argIdx)
		b.WriteString(" HAVING ")
		b.WriteString(fragment)
		args = append(args, values...)
		argIdx += len(values)
	}
	appendOrderBy(&b, orderBy)
	appendLimitOffset(&b, &argIdx, &args, limit, offset)

	return b.String(), args
}

func appendLimitOffset(b *strings.Builder, argIdx *int, args *[]any, limit, offset int) {
	var tmp [20]byte
	if limit > 0 {
		b.WriteString(" LIMIT $")
		b.Write(strconv.AppendInt(tmp[:0], int64(*argIdx), 10))
		*args = append(*args, limit)
		*argIdx++
	}
	if offset > 0 {
		b.WriteString(" OFFSET $")
		b.Write(strconv.AppendInt(tmp[:0], int64(*argIdx), 10))
		*args = append(*args, offset)
		*argIdx++
	}
}
