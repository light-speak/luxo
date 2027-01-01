// Package pg provides the PostgreSQL runtime for Luxo-generated code.
// It wraps pgx/v5 for zero-abstraction database access.
package pg

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/pg/internal/pgdsn"
)

// Rows is a type alias for pgx.Rows, so generated code does not import pgx directly.
type Rows = pgx.Rows

// ScanFunc scans the current row into a T. Generated per-model with zero reflection.
type ScanFunc[T any] func(rows Rows) (*T, error)

// conn is the query surface shared by the pool, root transactions and savepoints.
type conn interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type transaction interface {
	conn
	Commit(context.Context) error
	Rollback(context.Context) error
}

// DB wraps a pgx connection pool or transaction.
type DB struct {
	pool *pgxpool.Pool
	conn conn // pool or tx — all queries go through this
}

const transactionCleanupTimeout = 5 * time.Second

// NewDB creates a new DB from a connection string (reads config from env).
func NewDB(ctx context.Context, connString string) (*DB, error) {
	return NewDBWithConfig(ctx, connString, ConfigFromEnv())
}

// NewDBWithConfig creates a new DB with explicit configuration.
func NewDBWithConfig(ctx context.Context, connString string, cfg lux.DBConfig) (*DB, error) {
	poolCfg, err := pgxpool.ParseConfig(pgdsn.NormalizeURI(connString))
	if err != nil {
		return nil, fmt.Errorf("pg: parse config: %w", err)
	}
	if cfg.Pool < 0 || cfg.Pool > math.MaxInt32 {
		return nil, fmt.Errorf("pg: pool size out of range: %d", cfg.Pool)
	}
	if cfg.Idle < 0 || cfg.Idle > math.MaxInt32 {
		return nil, fmt.Errorf("pg: idle connections out of range: %d", cfg.Idle)
	}
	poolCfg.MaxConns = int32(cfg.Pool)
	poolCfg.MinConns = int32(cfg.Idle)
	if cfg.Timeout > 0 {
		poolCfg.ConnConfig.ConnectTimeout = cfg.Timeout
	}
	poolCfg.ConnConfig.Tracer = &pgxTracer{database: poolCfg.ConnConfig.Database, debugSQL: cfg.DebugSQL}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("pg: connect to database: %w", err)
	}
	if cfg.DebugSQL {
		return NewDBFromPool(pool), nil
	}
	// An owned pool has a fixed execution mode. Exec and simple protocol
	// send values without a server-provided parameter type.
	switch poolCfg.ConnConfig.DefaultQueryExecMode {
	case pgx.QueryExecModeCacheStatement, pgx.QueryExecModeCacheDescribe, pgx.QueryExecModeDescribeExec:
		return &DB{pool: pool, conn: pool}, nil
	default:
		return &DB{pool: pool, conn: untypedPool{pool}}, nil
	}
}

// NewDBFromPool creates a DB from an existing pgxpool.Pool.
func NewDBFromPool(pool *pgxpool.Pool) *DB {
	// Preserve query-level hooks on caller-owned pools and debug connections.
	return &DB{pool: pool, conn: observedPool{pool}}
}

type observedPool struct{ *pgxpool.Pool }

// Like an ordinary owned pool, untypedPool supports independent queries.
// Keep it distinct from observedPool, which must preserve per-query hooks.
type untypedPool struct{ *pgxpool.Pool }

func (db *DB) ownedPool() (*pgxpool.Pool, bool) {
	switch pool := db.conn.(type) {
	case *pgxpool.Pool:
		return pool, true
	case untypedPool:
		return pool.Pool, true
	default:
		return nil, false
	}
}

// Close closes the underlying connection pool.
func (db *DB) Close() {
	db.pool.Close()
}

// Pool returns the underlying pgxpool.Pool for advanced usage.
func (db *DB) Pool() *pgxpool.Pool {
	return db.pool
}

// Tx runs fn inside a database transaction. The *DB passed to fn uses the
// transaction for all queries. It commits when fn returns nil with an active
// context and rolls back on error, cancellation, panic, or Goexit. Panics propagate.
// A nested call uses a savepoint on the current connection, not a new pool
// transaction, so releasing it never commits independently of its parent.
func (db *DB) Tx(ctx context.Context, fn func(tx *DB) error) error {
	var tx pgx.Tx
	var err error
	switch current := db.conn.(type) {
	case pgx.Tx:
		return db.runSavepoint(ctx, current, fn)
	case *savepoint:
		if current.closed {
			return fmt.Errorf("pg: begin tx: %w", pgx.ErrTxClosed)
		}
		return db.runSavepoint(ctx, current.tx, fn)
	case *pgxpool.Conn:
		tx, err = current.Begin(ctx)
	default:
		tx, err = db.pool.Begin(ctx)
	}
	if err != nil {
		return fmt.Errorf("pg: begin tx: %w", err)
	}
	return db.runTransaction(ctx, tx, fn)
}

func (db *DB) runTransaction(ctx context.Context, tx transaction, fn func(*DB) error) (err error) {
	txDB := &DB{pool: db.pool, conn: tx}
	returned := false
	defer func() {
		if returned && err == nil {
			err = ctx.Err()
		}
		if !returned || err != nil {
			err = rollbackTransaction(ctx, tx, err)
			return
		}
		err = tx.Commit(ctx)
		if err != nil {
			if sp, nested := tx.(*savepoint); nested {
				cleanupCtx, cancel := transactionCleanupContext(ctx)
				defer cancel()
				err = discardTxConnection(cleanupCtx, sp.tx, err)
			}
		}
	}()

	err = fn(txDB)
	returned = true
	return
}

func rollbackTransaction(ctx context.Context, tx transaction, cause error) error {
	// A savepoint must remain recoverable if the operation is canceled while
	// rolling back. For a root transaction pgx discards the connection on failure.
	sp, nested := tx.(*savepoint)
	if nested || ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = transactionCleanupContext(ctx)
		defer cancel()
	}
	if err := tx.Rollback(ctx); err != nil {
		cause = errors.Join(cause, fmt.Errorf("pg: rollback tx: %w", err))
		if nested {
			return discardTxConnection(ctx, sp.tx, cause)
		}
	}
	return cause
}

func transactionCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), transactionCleanupTimeout)
}

// QueryRows executes a SELECT and scans all rows using the provided scan function.
func QueryRows[T any](ctx context.Context, db *DB, scan ScanFunc[T], query string, args ...any) ([]*T, error) {
	return queryValues(ctx, db, scan, query, args...)
}

// queryValues supports both model pointers and plain projection values without
// a dynamic row map or an intermediate result conversion.
func queryValues[T any](ctx context.Context, db *DB, scan func(Rows) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.queryBound(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return appendQueryValues(nil, scan, rows)
}

func appendQueryValues[T any](results []T, scan func(Rows) (T, error), rows Rows) ([]T, error) {
	defer rows.Close()

	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, item)
	}
	return results, rows.Err()
}

// QueryRows executes a SELECT on this pool or transaction using a concrete scanner.
func (db *DB) QueryRows[T any](ctx context.Context, scan ScanFunc[T], query string, args ...any) ([]*T, error) {
	return QueryRows(ctx, db, scan, query, args...)
}

// QueryRow scans the first row, or returns nil, and checks command completion.
// A successful scanner alone does not prove that the statement succeeded.
func QueryRow[T any](ctx context.Context, db *DB, scan ScanFunc[T], query string, args ...any) (*T, error) {
	rows, err := db.queryBound(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	row, err := scan(rows)
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	return row, err
}

// QueryRow scans the first row on this pool or transaction, or returns nil.
func (db *DB) QueryRow[T any](ctx context.Context, scan ScanFunc[T], query string, args ...any) (*T, error) {
	return QueryRow(ctx, db, scan, query, args...)
}

// QueryScalar executes a SELECT and scans a single scalar value.
func QueryScalar[T any](ctx context.Context, db *DB, query string, args ...any) (T, error) {
	var result T
	err := db.queryRowBound(ctx, query, args...).Scan(&result)
	return result, err
}

// QueryScalar scans a scalar value on this pool or transaction.
func (db *DB) QueryScalar[T any](ctx context.Context, query string, args ...any) (T, error) {
	return QueryScalar[T](ctx, db, query, args...)
}

// QueryRaw executes a row query through the active pool or transaction.
// Generated batch resolvers use it when each row contains several aggregate values.
func QueryRaw(ctx context.Context, db *DB, query string, args ...any) (Rows, error) {
	return db.queryBound(ctx, query, args...)
}

// Exec executes a statement and returns rows affected.
func Exec(ctx context.Context, db *DB, query string, args ...any) (int64, error) {
	tag, err := db.execBound(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// InsertReturning inserts a row and scans the RETURNING * result.
func InsertReturning[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, vals []any) (*T, error) {
	query, err := insertReturningSQL(table, cols, vals)
	if err != nil {
		return nil, err
	}
	return QueryRow(ctx, db, scan, query, vals...)
}

func insertReturningSQL(table string, cols []string, vals []any) (string, error) {
	if len(vals) != len(cols) {
		return "", fmt.Errorf("pg: insert has %d values for %d columns", len(vals), len(cols))
	}
	if len(cols) == 0 {
		return "INSERT INTO " + table + " DEFAULT VALUES RETURNING *", nil
	}
	var b strings.Builder
	var tmp [20]byte
	b.WriteString("INSERT INTO ")
	b.WriteString(table)
	b.WriteString(" (")
	b.WriteString(strings.Join(cols, ", "))
	b.WriteString(") VALUES (")
	for i := range cols {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('$')
		b.Write(strconv.AppendInt(tmp[:0], int64(i+1), 10))
	}
	b.WriteString(") RETURNING *")
	return b.String(), nil
}

// InsertManyReturning inserts multiple rows and scans all RETURNING * results.
func InsertManyReturning[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, rows [][]any) ([]*T, error) {
	return insertManyReturning(ctx, db, scan, table, cols, rows, false)
}

func insertManyReturning[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, rows [][]any, checked bool) ([]*T, error) {
	count, width := len(rows), len(cols)
	if count == 0 {
		return nil, nil
	}
	for i, row := range rows {
		if len(row) != width {
			return nil, fmt.Errorf("pg: insert row %d has %d values for %d columns", i, len(row), width)
		}
	}
	// PostgreSQL's extended protocol stores the bind parameter count in 16 bits.
	const maxParameters = math.MaxUint16
	if width > maxParameters {
		return nil, fmt.Errorf("pg: insert row requires %d parameters, exceeding the limit of %d", width, maxParameters)
	}
	if width > 0 && (count > maxParameters || uint64(count)*uint64(width) > maxParameters) {
		return insertManyOverLimit(ctx, db, scan, table, cols, rows, maxParameters/width, checked)
	}
	return insertManyStatement(ctx, db, scan, table, cols, rows, checked)
}

func insertManyStatement[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, rows [][]any, checked bool) ([]*T, error) {
	query, args := insertManyReturningSQL(table, cols, rows)
	if checked {
		return checkedInsertMany(ctx, db, scan, query, args, len(rows))
	}
	return QueryRows(ctx, db, scan, query, args...)
}

func (db *DB) usesSimpleProtocol() (simple, known bool) {
	switch current := db.conn.(type) {
	case *savepoint:
		return current.tx.Conn().Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol, true
	case pgx.Tx:
		return current.Conn().Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol, true
	default:
		config := db.pool.Config()
		// BeforeConnect can override the pool's default per connection.
		return config.ConnConfig.DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol, config.BeforeConnect == nil
	}
}

func insertManyOverLimit[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, rows [][]any, batchSize int, checked bool) ([]*T, error) {
	simple, known := db.usesSimpleProtocol()
	if !known {
		// Inspect and use the same connection even when the pool has one slot.
		held, err := db.pool.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("pg: acquire connection: %w", err)
		}
		defer held.Release()
		db = &DB{pool: db.pool, conn: held}
		simple = held.Conn().Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol
	}
	if simple {
		return insertManyStatement(ctx, db, scan, table, cols, rows, checked)
	}
	result, err := insertManyChunks(ctx, db, scan, table, cols, rows, batchSize)
	if !checked && len(result) == 0 {
		return nil, err
	}
	return result, err
}

// Validate the entire batch before a statement can advance a sequence. A
// chunk needs owned storage only when binding replaces a value (e.g. Decimal).
func prepareInsertChunks(rows [][]any, width, batchSize int) ([][]any, error) {
	chunks := make([][]any, 0, 1+(len(rows)-1)/batchSize)
	for chunk := range slices.Chunk(rows, batchSize) {
		var args []any
		for i, row := range chunk {
			for j, value := range row {
				bound, changed, err := bindArgument(value)
				if err != nil {
					return nil, err
				}
				if changed {
					if args == nil {
						args = insertManyArguments(nil, chunk, width)
					}
					args[i*width+j] = bound
				}
			}
		}
		chunks = append(chunks, args)
	}
	return chunks, nil
}

func insertManyChunks[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, rows [][]any, batchSize int) ([]*T, error) {
	chunks, err := prepareInsertChunks(rows, len(cols), batchSize)
	if err != nil {
		return nil, err
	}
	query := insertManyValuesSQL(table, cols, batchSize)
	var result []*T
	err = db.Tx(ctx, func(tx *DB) error {
		result = make([]*T, 0, len(rows))
		var scratch []any
		for i, args := range chunks {
			tail := rows[i*batchSize:]
			n := min(batchSize, len(tail))
			if n < batchSize {
				query = insertManyValuesSQL(table, cols, n)
			}
			if args == nil {
				scratch = insertManyArguments(scratch[:0], tail[:n], len(cols))
				args = scratch
			}
			returned, err := tx.conn.Query(ctx, query, args...)
			if err != nil {
				return err
			}
			result, err = appendQueryValues(result, scan, returned)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func insertManyReturningSQL(table string, cols []string, rows [][]any) (string, []any) {
	if len(cols) == 0 {
		// The empty target list applies all defaults with one bound row count.
		return "INSERT INTO " + table + " SELECT FROM generate_series(1, $1::bigint) RETURNING *", []any{int64(len(rows))}
	}
	return insertManyValuesSQL(table, cols, len(rows)), insertManyArguments(nil, rows, len(cols))
}

func insertManyArguments(args []any, rows [][]any, width int) []any {
	if args == nil {
		args = make([]any, 0, len(rows)*width)
	}
	for _, row := range rows {
		args = append(args, row...)
	}
	return args
}

func insertManyValuesSQL(table string, cols []string, count int) string {
	var b strings.Builder
	var tmp [20]byte
	// Per row the parentheses replace the final ", ". Count a dollar sign,
	// one digit and two separators per parameter, then the extra digits
	// through $65535. Larger simple-protocol statements can grow further.
	params := count * len(cols)
	size := len("INSERT INTO  () VALUES  RETURNING *") + len(table) + 2*(len(cols)-1) + 2*(count-1)
	size += 4*params + max(0, params-9) + max(0, params-99) + max(0, params-999) + max(0, params-9999)
	for _, col := range cols {
		size += len(col)
	}
	b.Grow(size)
	b.WriteString("INSERT INTO ")
	b.WriteString(table)
	b.WriteString(" (")
	b.WriteString(cols[0])
	for _, col := range cols[1:] {
		b.WriteString(", ")
		b.WriteString(col)
	}
	b.WriteString(") VALUES ")

	argIdx := 1
	for i := range count {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for j := range cols {
			if j > 0 {
				b.WriteString(", ")
			}
			b.WriteByte('$')
			b.Write(strconv.AppendInt(tmp[:0], int64(argIdx), 10))
			argIdx++
		}
		b.WriteByte(')')
	}
	b.WriteString(" RETURNING *")
	return b.String()
}

// UpdateReturning updates a single record by ID and scans the RETURNING * result.
func UpdateReturning[T any, ID comparable](ctx context.Context, db *DB, scan ScanFunc[T], table string, id ID, sets []lux.SetField) (*T, error) {
	return UpdateReturningBy(ctx, db, scan, table, "id", id, sets)
}

// UpdateReturningBy updates one record by a schema-declared primary-key column.
func UpdateReturningBy[T any, ID comparable](ctx context.Context, db *DB, scan ScanFunc[T], table, idColumn string, id ID, sets []lux.SetField) (*T, error) {
	query, args := updateReturningSQL(table, idColumn, id, sets)
	return QueryRow(ctx, db, scan, query, args...)
}

func updateReturningSQL[ID comparable](table, idColumn string, id ID, sets []lux.SetField) (string, []any) {
	if idColumn == "" {
		idColumn = "id"
	}
	var b strings.Builder
	var tmp [20]byte
	args := make([]any, 0, len(sets)+1)
	argIdx := 1

	b.WriteString("UPDATE ")
	b.WriteString(table)
	b.WriteString(" SET ")
	for i, s := range sets {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(s.Col)
		if s.Atomic != "" {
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
	b.WriteString(" WHERE ")
	b.WriteString(idColumn)
	b.WriteString(" = $")
	b.Write(strconv.AppendInt(tmp[:0], int64(argIdx), 10))
	b.WriteString(" RETURNING *")
	args = append(args, id)

	return b.String(), args
}
