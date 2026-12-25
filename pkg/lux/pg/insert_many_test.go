package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux/api"
)

const batchParameterTable = "batch_parameter_rows"

type batchParameterRow struct{ id, last int64 }

func scanBatchParameterRow(rows Rows) (*batchParameterRow, error) {
	var row batchParameterRow
	err := rows.Scan(&row.id, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &row.last)
	return &row, err
}

func batchParameterFixture(t *testing.T) (*DB, []string) {
	t.Helper()
	db := testDB(t)
	cols := []string{"id"}
	definitions := []string{"id bigint PRIMARY KEY"}
	for i := 1; i < 16; i++ {
		col := fmt.Sprintf("v%d", i)
		cols = append(cols, col)
		definitions = append(definitions, col+" bigint NOT NULL DEFAULT -1")
	}
	if _, err := Exec(t.Context(), db, "CREATE TABLE "+batchParameterTable+" ("+strings.Join(definitions, ", ")+")"); err != nil {
		t.Fatal(err)
	}
	return db, cols
}

func batchParameterInputs(count, width int) [][]any {
	rows := make([][]any, count)
	for i := range rows {
		row := make([]any, width)
		row[0] = int64(count - i)
		for j := 1; j < width; j++ {
			row[j] = int64(i*width + j)
		}
		rows[i] = row
	}
	return rows
}

func assertBatchParameterCount(t *testing.T, db *DB, want int64) {
	t.Helper()
	count, err := QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM "+batchParameterTable)
	if err != nil || count != want {
		t.Fatalf("stored rows = %d, want %d: %v", count, want, err)
	}
}

func TestInsertManyParameterLimit(t *testing.T) {
	db, cols := batchParameterFixture(t)
	for _, tc := range []struct {
		name                     string
		count, width, statements int
		insert                   func(context.Context, *DB, ScanFunc[batchParameterRow], string, []string, [][]any) ([]*batchParameterRow, error)
	}{
		{"SixteenColumnsBelowLimit", 4095, 16, 1, InsertManyReturning[batchParameterRow]},
		{"SixteenColumnsOverLimit", 4096, 16, 2, InsertManyReturning[batchParameterRow]},
		{"Exactly65535Parameters", 4369, 15, 1, InsertManyReturning[batchParameterRow]},
		{"MultipleFullChunks", 8191, 16, 3, InsertManyReturning[batchParameterRow]},
		{"CheckedOverLimit", 4096, 16, 2, InsertManyCheckedReturning[batchParameterRow]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Exec(t.Context(), db, "TRUNCATE "+batchParameterTable); err != nil {
				t.Fatal(err)
			}
			input := batchParameterInputs(tc.count, tc.width)
			ctx, trace := api.WithDebugTrace(t.Context(), "batch-parameter-limit")
			out, err := tc.insert(ctx, db, scanBatchParameterRow, batchParameterTable, cols[:tc.width], input)
			if err != nil || len(out) != tc.count {
				t.Fatalf("returned rows = %d, want %d: %v", len(out), tc.count, err)
			}
			for i, row := range out {
				want := batchParameterRow{id: input[i][0].(int64), last: -1}
				if tc.width == len(cols) {
					want.last = input[i][tc.width-1].(int64)
				}
				if *row != want {
					t.Fatalf("returned row %d = %+v, want %+v", i, *row, want)
				}
			}
			assertBatchInsertStatements(t, trace, tc.statements)
			assertBatchParameterCount(t, db, int64(tc.count))
		})
	}
}

func TestInsertManyParameterLimitSimpleProtocol(t *testing.T) {
	db, cols := batchParameterFixture(t)
	config := db.pool.Config()
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	simple := NewDBFromPool(pool)
	input := batchParameterInputs(4096, len(cols))

	for _, mode := range []string{"Pool", "Transaction", "Savepoint"} {
		t.Run(mode, func(t *testing.T) {
			if _, err := Exec(t.Context(), db, "TRUNCATE "+batchParameterTable); err != nil {
				t.Fatal(err)
			}
			ctx, trace := api.WithDebugTrace(t.Context(), "simple-batch")
			insert := func(target *DB) error {
				out, err := InsertManyReturning(ctx, target, scanBatchParameterRow, batchParameterTable, cols, input)
				if err != nil || len(out) != len(input) {
					t.Fatalf("returned %d rows: %v", len(out), err)
				}
				return nil
			}
			var err error
			switch mode {
			case "Pool":
				err = insert(simple)
			case "Transaction":
				err = simple.Tx(ctx, insert)
			case "Savepoint":
				err = simple.Tx(ctx, func(tx *DB) error { return tx.Tx(ctx, insert) })
			}
			if err != nil {
				t.Fatal(err)
			}
			assertBatchInsertStatements(t, trace, 1)
		})
	}
}

func assertBatchInsertStatements(t *testing.T, trace *api.DebugTraceSession, want int) {
	t.Helper()
	var inserts int
	for _, span := range trace.Snapshot().Spans {
		if span.DatabaseOperation == "INSERT" && span.DatabaseResource == batchParameterTable {
			inserts++
		}
	}
	if inserts != want {
		t.Fatalf("executed %d INSERT statements, want %d", inserts, want)
	}
}

func TestInsertManyParameterLimitRollsBack(t *testing.T) {
	db, cols := batchParameterFixture(t)
	input := batchParameterInputs(4096, len(cols))
	t.Run("LaterConstraintFailure", func(t *testing.T) {
		original := input[len(input)-1][0]
		input[len(input)-1][0] = input[0][0]
		defer func() { input[len(input)-1][0] = original }()

		out, err := InsertManyReturning(t.Context(), db, scanBatchParameterRow, batchParameterTable, cols, input)
		constraint, ok := errors.AsType[*pgconn.PgError](err)
		if out != nil || !ok || constraint.Code != "23505" {
			t.Fatalf("returned %d rows with error %v, want unique violation", len(out), err)
		}
		assertBatchParameterCount(t, db, 0)
	})
	t.Run("NestedCheckedScanFailure", func(t *testing.T) {
		assertNestedBatchParameterRollback(t, db, cols, input)
	})
}

func assertNestedBatchParameterRollback(t *testing.T, db *DB, cols []string, input [][]any) {
	t.Helper()
	ctx := t.Context()
	rejected := errors.New("last row failed verification")
	verify := func(rows Rows) (*batchParameterRow, error) {
		row, err := scanBatchParameterRow(rows)
		if err == nil && row.id == 1 {
			return nil, rejected
		}
		return row, err
	}
	rollback := errors.New("discard enclosing transaction")
	err := db.Tx(ctx, func(tx *DB) error {
		if _, err := Exec(ctx, tx, "INSERT INTO "+batchParameterTable+" (id) VALUES (0)"); err != nil {
			return err
		}
		return tx.Tx(ctx, func(nested *DB) error {
			out, err := InsertManyCheckedReturning(ctx, nested, verify, batchParameterTable, cols, input)
			if out != nil || !errors.Is(err, rejected) {
				t.Fatalf("returned %d rows with error %v, want scan failure", len(out), err)
			}
			assertBatchParameterCount(t, nested, 1)
			out, err = InsertManyReturning(ctx, nested, scanBatchParameterRow, batchParameterTable, cols, input)
			if err != nil || len(out) != len(input) {
				t.Fatalf("nested insert returned %d rows: %v", len(out), err)
			}
			assertBatchParameterCount(t, nested, int64(len(input)+1))
			return rollback
		})
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	assertBatchParameterCount(t, db, 0)
}

func TestLargeDefaultBatchUsesOneBoundParameter(t *testing.T) {
	const count = 65536
	connection := &methodTestConn{rows: &methodTestRows{left: 1}}
	db := &DB{conn: connection}
	out, err := InsertManyReturning(t.Context(), db, scanMethodValue, "records", nil, make([][]any, count))
	if err != nil || len(out) != 1 {
		t.Fatal(out, err)
	}
	if connection.sql != "INSERT INTO records SELECT FROM generate_series(1, $1::bigint) RETURNING *" || len(connection.args) != 1 || connection.args[0] != int64(count) {
		t.Fatal(connection.sql, connection.args)
	}
}

func TestLargeBatchRejectsInvalidRowsBeforeTransaction(t *testing.T) {
	connection := &methodTestConn{rows: &methodTestRows{left: 1}}
	db := &DB{conn: connection}
	cols := make([]string, 16)
	rows := make([][]any, 4096)
	valid := make([]any, len(cols))
	for i := range rows[:len(rows)-1] {
		rows[i] = valid
	}
	if out, err := InsertManyReturning(t.Context(), db, scanMethodValue, "records", cols, rows); out != nil || err == nil || err.Error() != "pg: insert row 4095 has 0 values for 16 columns" {
		t.Fatal(out, err)
	}
	if connection.sql != "" {
		t.Fatal("invalid input reached database")
	}
}

func TestBatchRowExceedsParameterLimit(t *testing.T) {
	cols := make([]string, 65536)
	rows := [][]any{make([]any, len(cols))}
	connection := &methodTestConn{rows: &methodTestRows{left: 1}}
	db := &DB{conn: connection}
	if out, err := InsertManyReturning(t.Context(), db, scanMethodValue, "records", cols, rows); out != nil || err == nil {
		t.Fatal(out, err)
	}
	if connection.sql != "" {
		t.Fatal("invalid input reached database")
	}
}
