package pg

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/errors"
)

// Query is a generic chainable query builder for PostgreSQL.
// Holds *pg.DB directly — zero interface, zero any.
type Query[T any] struct {
	queryReader[T]
}

// queryReader promotes read terminals to nominal generated query types. The
// raw PostgreSQL mutation and chaining methods belong to Query itself.
type queryReader[T any] struct {
	db           *DB
	table        string
	fields       []string
	conds        []lux.Condition
	orderBy      []string
	limit        int
	offset       int
	scan         ScanFunc[T]
	limitSet     bool
	offsetSet    bool
	idPrimaryKey bool
}

// NewQuery creates a Query for the given table.
func NewQuery[T any](db *DB, table string, scan ScanFunc[T], conds []lux.Condition) *Query[T] {
	return &Query[T]{queryReader: queryReader[T]{db: db, table: table, scan: scan, conds: conds}}
}

// NewIDQuery creates a Query for a table whose primary key is the id column.
func NewIDQuery[T any](db *DB, table string, scan ScanFunc[T], conds []lux.Condition) *Query[T] {
	q := NewQuery(db, table, scan, conds)
	q.idPrimaryKey = true
	return q
}

// Where appends additional conditions to the query (chainable).
func (q *Query[T]) Where(conds ...lux.Condition) *Query[T] {
	q.conds = append(q.conds, conds...)
	return q
}

// Select sets the fields to retrieve.
func (q *Query[T]) Select(fields ...string) *Query[T] {
	q.fields = fields
	return q
}

// All returns all matching records.
func (q *queryReader[T]) All(ctx context.Context) ([]*T, error) {
	if q.skipRead() {
		return nil, q.emptyReadError(ctx)
	}
	query, args := lux.BuildSelectSQL(q.table, q.fields, q.conds, q.orderBy, q.limit, q.offset)
	return q.db.QueryRows(ctx, q.scan, query, args...)
}

// AllWithCount returns matching records and total count.
// Pool queries run concurrently. A transaction owns one connection and must
// finish reading its rows before executing the count on that same connection.
func (q *queryReader[T]) AllWithCount(ctx context.Context) ([]*T, int64, error) {
	if q.skipRead() {
		if err := q.emptyReadError(ctx); err != nil {
			return nil, 0, err
		}
		total, err := q.totalCount(ctx)
		return nil, total, err
	}
	return q.allWithCount(ctx, q.limit, q.offset)
}

func (q *queryReader[T]) allWithCount(ctx context.Context, limit, offset int) ([]*T, int64, error) {
	selectSQL, selectArgs := lux.BuildSelectSQL(q.table, q.fields, q.conds, q.orderBy, limit, offset)
	countSQL, countArgs := lux.BuildCountSQL(q.table, q.conds)
	switch q.db.conn.(type) {
	case *pgxpool.Pool:
		// Only explicitly pooled connections may execute independent queries.
	default:
		return q.allWithCountInTransaction(ctx, selectSQL, selectArgs, countSQL, countArgs)
	}
	return q.allWithCountFromPool(ctx, selectSQL, selectArgs, countSQL, countArgs)
}

func (q *queryReader[T]) allWithCountFromPool(ctx context.Context, selectSQL string, selectArgs []any, countSQL string, countArgs []any) ([]*T, int64, error) {
	type countResult struct {
		n   int64
		err error
	}
	ch := make(chan countResult, 1)
	go func() {
		n, err := q.db.QueryScalar[int64](ctx, countSQL, countArgs...)
		ch <- countResult{n, err}
	}()

	results, err := q.db.QueryRows(ctx, q.scan, selectSQL, selectArgs...)
	cr := <-ch
	if err != nil {
		return nil, 0, err
	}

	if cr.err != nil {
		return nil, 0, cr.err
	}

	return results, cr.n, nil
}

func (q *queryReader[T]) allWithCountInTransaction(ctx context.Context, selectSQL string, selectArgs []any, countSQL string, countArgs []any) ([]*T, int64, error) {
	results, err := q.db.QueryRows(ctx, q.scan, selectSQL, selectArgs...)
	if err != nil {
		return nil, 0, err
	}
	count, err := q.db.QueryScalar[int64](ctx, countSQL, countArgs...)
	if err != nil {
		return nil, 0, err
	}
	return results, count, nil
}

// First returns the first matching record, or nil.
func (q *queryReader[T]) First(ctx context.Context) (*T, error) {
	if q.skipRead() {
		return nil, q.emptyReadError(ctx)
	}
	query, args := lux.BuildSelectSQL(q.table, q.fields, q.conds, q.orderBy, 1, q.offset)
	return q.db.QueryRow(ctx, q.scan, query, args...)
}

// FirstRequired returns the first record, reporting NotFound only for a
// successful empty query. Database and scanner errors retain their identity.
func (q *queryReader[T]) FirstRequired(ctx context.Context) (*T, error) {
	value, err := q.First(ctx)
	if err != nil {
		return nil, err
	}
	if value == nil {
		return nil, errors.NotFound
	}
	return value, nil
}

// Count returns the number of matching rows left after Offset and Limit.
func (q *queryReader[T]) Count(ctx context.Context) (int64, error) {
	if !q.hasWindow() {
		return q.totalCount(ctx)
	}
	if q.skipRead() {
		return 0, q.emptyReadError(ctx)
	}
	// Reordering a fixed number of rows cannot affect cardinality.
	rows, args := lux.BuildSelectSQL(q.table, []string{"1"}, q.conds, nil, q.limit, q.offset)
	return q.db.QueryScalar[int64](ctx, "SELECT COUNT(*) FROM ("+rows+") AS _window", args...)
}

// AggregateBatch computes aggregates over one shared query window.
// Per-aggregate filters apply to the rows left in that window.
func (q *queryReader[T]) AggregateBatch(ctx context.Context, specs ...lux.AggregateSpec) ([]int64, error) {
	query, args, err := q.aggregateBatchSQL(specs)
	if err != nil {
		return nil, err
	}
	values := make([]int64, len(specs))
	destinations := make([]any, len(values))
	for index := range values {
		if specs[index].Function == lux.AggregateAvg {
			return nil, errInvalidScanValue
		}
		destinations[index] = &values[index]
	}
	if err := q.db.queryRowBound(ctx, query, args...).Scan(destinations...); err != nil {
		return nil, err
	}
	return values, nil
}

func buildAggregateBatchSQL(table string, common []lux.Condition, specs []lux.AggregateSpec) (string, []any, error) {
	return buildAggregateBatchSQLWithBindings(table, common, specs, nil)
}

func buildAggregateBatchSQLWithBindings(table string, common []lux.Condition, specs []lux.AggregateSpec, bindings []any) (string, []any, error) {
	if len(specs) == 0 {
		return "", nil, fmt.Errorf("pg: aggregate batch requires at least one result")
	}
	var commonScratch, filterScratch [128]byte
	commonSQL, args := appendAggregateConditionsSQL(commonScratch[:0], common, bindings)
	filterSQL := filterScratch[:0]
	var query strings.Builder
	query.WriteString("SELECT ")
	for index, spec := range specs {
		if index > 0 {
			query.WriteString(", ")
		}
		filterSQL, args = appendAggregateConditionsSQL(filterSQL[:0], spec.Conditions, args)
		if err := appendPostgresAggregateExpression(&query, spec, filterSQL); err != nil {
			return "", nil, err
		}
	}
	query.WriteString(" FROM ")
	query.WriteString(table)
	if len(commonSQL) != 0 {
		query.WriteString(" WHERE ")
		query.Write(commonSQL)
	}
	return query.String(), args, nil
}

func appendPostgresAggregateExpression(query *strings.Builder, spec lux.AggregateSpec, filter []byte) error {
	switch spec.Function {
	case lux.AggregateCount:
		if spec.Column != "" {
			return fmt.Errorf("pg: COUNT aggregate must not specify a column")
		}
		query.WriteString("COUNT(*)")
	case lux.AggregateSum, lux.AggregateAvg, lux.AggregateMin, lux.AggregateMax:
		if spec.Column == "" {
			return fmt.Errorf("pg: %s aggregate requires a column", spec.Function)
		}
		query.WriteString("COALESCE(")
		query.WriteString(string(spec.Function))
		query.WriteByte('(')
		query.WriteString(spec.Column)
		query.WriteByte(')')
	default:
		return fmt.Errorf("pg: unsupported aggregate function %q", spec.Function)
	}
	if len(filter) != 0 {
		query.WriteString(" FILTER (WHERE ")
		query.Write(filter)
		query.WriteByte(')')
	}
	if spec.Function != lux.AggregateCount {
		query.WriteString(", 0)")
	}
	return nil
}

func appendAggregateConditionsSQL(query []byte, conditions []lux.Condition, args []any) ([]byte, []any) {
	written := false
	for _, condition := range conditions {
		if condition == nil {
			continue
		}
		if written {
			query = append(query, " AND "...)
		}
		query, args = lux.AppendConditionSQL(query, args, condition, len(args)+1)
		written = true
	}
	return query, args
}

// Sum returns an Int sum and reports overflow or a non-integral result.
func (q *queryReader[T]) Sum(ctx context.Context, col string) (int64, error) {
	return q.intAggregate(ctx, "SUM", col)
}

// Avg returns a finite floating-point average without integer truncation.
func (q *queryReader[T]) Avg(ctx context.Context, col string) (float64, error) {
	return q.floatAggregate(ctx, "AVG", col)
}

// Max returns the maximum of an Int column without floating-point conversion.
func (q *queryReader[T]) Max(ctx context.Context, col string) (int64, error) {
	return q.intAggregate(ctx, "MAX", col)
}

// Min returns the minimum of an Int column without floating-point conversion.
func (q *queryReader[T]) Min(ctx context.Context, col string) (int64, error) {
	return q.intAggregate(ctx, "MIN", col)
}

// Exists returns true if any matching record exists.
// Uses SELECT EXISTS(SELECT 1 ... LIMIT 1) — short-circuits on first match.
func (q *queryReader[T]) Exists(ctx context.Context) (bool, error) {
	if q.skipRead() {
		return false, q.emptyReadError(ctx)
	}
	if q.offset != 0 {
		rows, args := lux.BuildSelectSQL(q.table, []string{"1"}, q.conds, nil, 1, q.offset)
		return q.db.QueryScalar[bool](ctx, "SELECT EXISTS("+rows+")", args...)
	}
	query, args := lux.BuildExistsSQL(q.table, q.conds)
	return q.db.QueryScalar[bool](ctx, query, args...)
}

// OrderBy adds ORDER BY clauses.
// A window aggregate with a projection-dependent sort, such as ORDER BY 1,
// requires a simple table name and selects the aggregate columns by name or *.
func (q *Query[T]) OrderBy(clauses ...string) *Query[T] {
	q.orderBy = append(q.orderBy, clauses...)
	return q
}

// Limit sets the maximum row count. Zero requests an empty read.
// Writes require a strictly positive limit when set.
func (q *Query[T]) Limit(n int) *Query[T] {
	q.limit = n
	q.limitSet = true
	return q
}

// Offset sets the number of records to skip.
func (q *Query[T]) Offset(n int) *Query[T] {
	q.offset = n
	q.offsetSet = true
	return q
}

// GroupBy reads an explicit projection with a concrete result scanner.
// The query retains its current pool or transaction connection.
func (q *queryReader[T]) GroupBy[R any](ctx context.Context, groupCols []string, columns []lux.GroupAgg, scan func(Rows) (R, error), having ...lux.Condition) ([]R, error) {
	if q.skipRead() {
		return nil, q.emptyReadError(ctx)
	}
	query, args := lux.BuildGroupBySQL(q.table, groupCols, columns, q.conds, q.orderBy, q.limit, q.offset, having...)
	return queryValues(ctx, q.db, scan, query, args...)
}

// Delete deletes all matching records.
func (q *Query[T]) Delete(ctx context.Context) (int64, error) {
	return q.DeleteWindow(ctx, "")
}

// DeleteWindow deletes matching rows in the query window. A bounded
// query requires the unquoted name of its table's primary key column.
// Candidate order and membership come from the statement snapshot. DELETE
// checks the predicate and row policy on each target, so rejected or vanished
// candidates can leave the window partly empty. A volatile SQL predicate can
// produce different results during candidate selection and target matching.
func (q *Query[T]) DeleteWindow(ctx context.Context, primaryKey string) (int64, error) {
	conditions, err := q.mutationConditions(primaryKey, deleteMutation)
	if err != nil {
		return 0, err
	}
	query, args := lux.BuildDeleteSQL(q.table, conditions)
	return Exec(ctx, q.db, query, args...)
}

// SoftDelete marks matching records as deleted by setting deleted_at = NOW().
// Only affects records where deleted_at IS NULL.
func (q *Query[T]) SoftDelete(ctx context.Context) (int64, error) {
	return q.SoftDeleteWindow(ctx, "")
}

// SoftDeleteWindow applies the query window to matching live rows.
// A bounded query requires the unquoted name of its table's primary key column.
func (q *Query[T]) SoftDeleteWindow(ctx context.Context, primaryKey string) (int64, error) {
	conditions, err := q.mutationConditions(primaryKey, softDeleteMutation)
	if err != nil {
		return 0, err
	}
	query, args := lux.BuildSoftDeleteSQL(q.table, time.Now(), conditions)
	return Exec(ctx, q.db, query, args...)
}

// Update updates all matching records with the given fields.
func (q *Query[T]) Update(ctx context.Context, sets ...lux.SetField) (int64, error) {
	return q.UpdateWindow(ctx, "", sets...)
}

// UpdateWindow updates matching rows in the query window. A bounded
// query requires the unquoted name of its table's primary key column.
func (q *Query[T]) UpdateWindow(ctx context.Context, primaryKey string, sets ...lux.SetField) (int64, error) {
	conditions, err := q.mutationConditions(primaryKey, updateMutation)
	if err != nil {
		return 0, err
	}
	query, args := lux.BuildUpdateSQL(q.table, sets, conditions)
	return Exec(ctx, q.db, query, args...)
}

type mutationKind uint8

const (
	updateMutation mutationKind = iota
	deleteMutation
	softDeleteMutation
)

func (q *Query[T]) mutationConditions(primaryKey string, kind mutationKind) ([]lux.Condition, error) {
	if q.limitSet && q.limit <= 0 {
		return nil, errors.BadRequest.WithData(&errors.ParamError{Param: "limit", Error: "must be positive for mutations"})
	}
	if q.offset < 0 {
		return nil, errors.BadRequest.WithData(&errors.ParamError{Param: "offset", Error: "must be non-negative for mutations"})
	}
	if q.limit == 0 && q.offset == 0 {
		return q.conds, nil
	}
	key := `"id"`
	if primaryKey != "" {
		key = pgx.Identifier{primaryKey}.Sanitize()
	} else if !q.idPrimaryKey {
		return nil, errors.BadRequest.WithData(&errors.ParamError{Param: "query", Error: "a primary key is required for bounded mutations"})
	}
	conditions := q.conds
	if kind == softDeleteMutation {
		conditions = append(slices.Clone(conditions), lux.NewTimeField("deleted_at").IsNull())
	}
	window := mutationWindow{
		table: q.table, key: key,
		conditions: conditions, orderBy: q.orderBy, limit: q.limit, offset: q.offset,
	}
	if kind == deleteMutation {
		return []lux.Condition{deleteWindow(window)}, nil
	}
	return []lux.Condition{window}, nil
}

type mutationWindow struct {
	table, key    string
	conditions    []lux.Condition
	orderBy       []string
	limit, offset int
}

func (window mutationWindow) ToSQL(argOffset int) (string, []any) {
	query, args := lux.BuildSelectSQLStartingAt(argOffset, window.table, []string{window.key},
		window.conditions, window.orderBy, window.limit, window.offset)
	return window.key + " IN (" + query + " FOR UPDATE)", args
}

type deleteWindow mutationWindow

func (window deleteWindow) ToSQL(argOffset int) (string, []any) {
	return lux.BuildDeleteWindowConditionSQL(argOffset, window.table, window.key, window.conditions,
		window.orderBy, window.limit, window.offset)
}

// --- CreateBase[T] ---

// CreateBase provides the common create builder logic for PostgreSQL.
// Holds *pg.DB directly — zero any.
type CreateBase[T any] struct {
	Db    *DB
	Table string
	Cols  []string
	Vals  []any
	Scan  ScanFunc[T]
}

// Set appends a column=value pair. Called by generated Set methods.
func (b *CreateBase[T]) Set(col string, val any) {
	b.Cols = append(b.Cols, col)
	b.Vals = append(b.Vals, val)
}

// SetCreateSlot assigns a generated field in first-set order. The builder's
// private slot starts at zero and records the one-based position in Vals.
func SetCreateSlot[T any](b *CreateBase[T], slot *int, col string, val any) {
	if *slot != 0 {
		b.Vals[*slot-1] = val
		return
	}
	b.Set(col, val)
	*slot = len(b.Cols)
}

// Exec inserts the record and returns it via RETURNING *.
func (b *CreateBase[T]) Exec(ctx context.Context) (*T, error) {
	return InsertReturning(ctx, b.Db, b.Scan, b.Table, b.Cols, b.Vals)
}

// --- UpdateBase[T] ---

// UpdateBase provides the common update builder logic for PostgreSQL.
// Two type params: T is the model, ID is the primary key type (int64 or uuid.UUID).
type UpdateBase[T any, ID comparable] struct {
	Db    *DB
	Table string
	// IDColumn is the schema-declared primary-key column. Empty defaults to "id".
	IDColumn string
	ID       ID
	Sets     []lux.SetField
	Scan     ScanFunc[T]
}

// Set appends a column=value pair. Called by generated Set methods.
func (b *UpdateBase[T, ID]) Set(col string, val any) {
	b.Sets = append(b.Sets, lux.SetField{Col: col, Val: val})
}

// SetUpdateSlot assigns a generated field in first-set order. The builder's
// private slot starts at zero and records the one-based position in Sets.
func SetUpdateSlot(sets *[]lux.SetField, slot *int, col string, val any) {
	field := lux.SetField{Col: col, Val: val}
	if index := *slot; index != 0 {
		(*sets)[index-1] = field
		return
	}
	*sets = append(*sets, field)
	*slot = len(*sets)
}

// Exec updates the record and returns it via RETURNING *.
func (b *UpdateBase[T, ID]) Exec(ctx context.Context) (*T, error) {
	return UpdateReturningBy(ctx, b.Db, b.Scan, b.Table, b.IDColumn, b.ID, b.Sets)
}

// ExecWhere applies additional record constraints in the same UPDATE statement.
// A missing or unauthorized row returns nil, just like QueryRow. The primary key
// is always retained; callers cannot replace it with their own conditions.
func (b *UpdateBase[T, ID]) ExecWhere(ctx context.Context, conditions ...lux.Condition) (*T, error) {
	if len(conditions) == 0 {
		return b.Exec(ctx)
	}
	query, args := b.returningWhereSQL(conditions)
	row, err := QueryRow(ctx, b.Db, b.Scan, query, args...)
	if err != nil {
		return nil, err
	}
	return row, nil
}

func (b *UpdateBase[T, ID]) returningWhereSQL(conditions []lux.Condition) (string, []any) {
	column := b.IDColumn
	if column == "" {
		column = "id"
	}
	constraints := make([]lux.Condition, 1, len(conditions)+1)
	constraints[0] = lux.RawCondition(column+" = $1", b.ID)
	constraints = append(constraints, conditions...)
	query, args := lux.BuildUpdateSQL(b.Table, b.Sets, constraints)
	return query + " RETURNING *", args
}
