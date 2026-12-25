package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux"
)

// ExecChecked commits the INSERT only after its returned row passes the scanner.
func (b *CreateBase[T]) ExecChecked(ctx context.Context) (*T, error) {
	query, err := insertReturningSQL(b.Table, b.Cols, b.Vals)
	if err != nil {
		return nil, err
	}
	return checkedRow(ctx, b.Db, b.Scan, query, b.Vals)
}

// ExecChecked applies optional conditions in the same UPDATE. A missing or
// unauthorized record returns nil. A scan error rolls back the statement.
func (b *UpdateBase[T, ID]) ExecChecked(ctx context.Context, conditions ...lux.Condition) (*T, error) {
	var query string
	var args []any
	if len(conditions) == 0 {
		query, args = updateReturningSQL(b.Table, b.IDColumn, b.ID, b.Sets)
	} else {
		query, args = b.returningWhereSQL(conditions)
	}
	return checkedRow(ctx, b.Db, b.Scan, query, args)
}

func checkedRow[T any](ctx context.Context, db *DB, scan ScanFunc[T], query string, args []any) (*T, error) {
	var row *T
	err := db.checkedReturning(ctx, query, args, func(rows Rows) error {
		if !rows.Next() {
			return rows.Err()
		}
		var err error
		row, err = scan(rows)
		if err != nil {
			return err
		}
		if rows.Next() {
			return errors.New("pg: expected at most one RETURNING row")
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}

// InsertManyCheckedReturning verifies all rows before committing the batch.
// A failed scan never publishes a partial result.
func InsertManyCheckedReturning[T any](ctx context.Context, db *DB, scan ScanFunc[T], table string, cols []string, rows [][]any) ([]*T, error) {
	return insertManyReturning(ctx, db, scan, table, cols, rows, true)
}

func checkedInsertMany[T any](ctx context.Context, db *DB, scan ScanFunc[T], query string, args []any, count int) ([]*T, error) {
	var result []*T
	err := db.checkedReturning(ctx, query, args, func(returned Rows) error {
		result = make([]*T, 0, count)
		for returned.Next() {
			item, err := scan(returned)
			if err != nil {
				return err
			}
			result = append(result, item)
		}
		return returned.Err()
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// The first round trip sends BEGIN together with the write. COMMIT stays
// separate: even valid SQL can return a row that fails authentication.
func (db *DB) checkedReturning(ctx context.Context, query string, args []any, check func(Rows) error) error {
	bound, err := bindArguments(args)
	if err != nil {
		return err
	}
	pool, owned := db.conn.(*pgxpool.Pool)
	if !owned || lux.DatabaseTraceSinkFromContext(ctx) != nil {
		// Preserve nested savepoints and individual SQL traces.
		return db.Tx(ctx, func(tx *DB) error {
			rows, err := tx.conn.Query(ctx, query, bound...)
			if err != nil {
				return err
			}
			defer rows.Close()
			return check(rows)
		})
	}
	// One allocation holds the batch and both slots. No query state is reused.
	var batch struct {
		pgx.Batch
		slots [2]*pgx.QueuedQuery
	}
	batch.QueuedQueries = batch.slots[:0]
	batch.BeginTx(pgx.TxOptions{})
	batch.Queue(query, bound...)
	results := pool.SendBatch(ctx, &batch.Batch)
	return db.runTransaction(ctx, results.Tx(), func(*DB) error {
		return checkBatchResult(results, check)
	})
}

func checkBatchResult(results pgx.BatchResults, check func(Rows) error) (err error) {
	// Drain the batch before Tx commits or rolls back, including on panic.
	defer func() {
		if closeErr := results.Close(); err == nil {
			err = closeErr
		}
	}()
	if _, err := results.Exec(); err != nil {
		return err
	}
	rows, err := results.Query()
	if err != nil {
		return err
	}
	defer rows.Close()
	return check(rows)
}
