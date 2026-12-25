package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/shopspring/decimal"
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

func TestInsertManyParameterLimitPoolHook(t *testing.T) {
	db := testDB(t)
	const table, count = "batch_parameter_nodes", 32768
	if _, err := Exec(t.Context(), db, "CREATE TABLE "+table+" (id bigint PRIMARY KEY, parent bigint REFERENCES "+table+"(id))"); err != nil {
		t.Fatal(err)
	}
	input := make([][]any, count)
	for i := range input {
		input[i] = []any{int64(i + 1), nil}
	}
	input[0][1] = int64(count)
	for _, sample := range []struct {
		name         string
		initial, use pgx.QueryExecMode
	}{
		{"SimpleWithHook", pgx.QueryExecModeSimpleProtocol, pgx.QueryExecModeSimpleProtocol},
		{"HookSelectsSimple", pgx.QueryExecModeCacheStatement, pgx.QueryExecModeSimpleProtocol},
		{"HookSelectsExtended", pgx.QueryExecModeSimpleProtocol, pgx.QueryExecModeCacheStatement},
	} {
		t.Run(sample.name, func(t *testing.T) {
			config := db.pool.Config()
			config.ConnConfig.DefaultQueryExecMode = sample.initial
			config.MaxConns, config.MinConns = 1, 0
			config.BeforeConnect = func(_ context.Context, connection *pgx.ConnConfig) error {
				connection.DefaultQueryExecMode = sample.use
				return nil
			}
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			assertBatchParameterHook(t, db, NewDBFromPool(pool), table, input, sample.use)
		})
	}
}

func assertBatchParameterHook(t *testing.T, admin, target *DB, table string, input [][]any, mode pgx.QueryExecMode) {
	t.Helper()
	scan := func(rows Rows) (*int64, error) {
		var id int64
		return &id, rows.Scan(&id, nil)
	}
	for _, insert := range []func(context.Context, *DB, ScanFunc[int64], string, []string, [][]any) ([]*int64, error){
		InsertManyReturning[int64], InsertManyCheckedReturning[int64],
	} {
		if _, err := Exec(t.Context(), admin, "TRUNCATE "+table); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		out, err := insert(ctx, target, scan, table, []string{"id", "parent"}, input)
		cancel()
		if mode == pgx.QueryExecModeSimpleProtocol {
			if err != nil || len(out) != len(input) || *out[0] != 1 || *out[len(out)-1] != int64(len(input)) {
				t.Fatalf("simple protocol returned %d rows: %v", len(out), err)
			}
		} else if constraint, ok := errors.AsType[*pgconn.PgError](err); out != nil || !ok || constraint.Code != "23503" {
			t.Fatalf("extended protocol should check the foreign key after the first chunk: returned %d rows, %v", len(out), err)
		}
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

func TestInsertManyParameterLimitValidatesBindBeforeWriting(t *testing.T) {
	const table, count = "batch_parameter_intervals", 32768
	db := testDB(t)
	if _, err := Exec(t.Context(), db, "CREATE TABLE "+table+" (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, duration interval, padding bigint)"); err != nil {
		t.Fatal(err)
	}
	input := make([][]any, count)
	for i := range input {
		input[i] = []any{time.Microsecond, int64(0)}
	}
	input[count-1][0] = time.Nanosecond
	for _, insert := range []func(context.Context, *DB, ScanFunc[int64], string, []string, [][]any) ([]*int64, error){
		InsertManyReturning[int64], InsertManyCheckedReturning[int64],
	} {
		if _, err := Exec(t.Context(), db, "TRUNCATE "+table+" RESTART IDENTITY"); err != nil {
			t.Fatal(err)
		}
		ctx, trace := api.WithDebugTrace(t.Context(), "invalid-late-bind")
		scan := func(rows Rows) (*int64, error) {
			var id int64
			return &id, rows.Scan(&id, nil, nil)
		}
		out, err := insert(ctx, db, scan, table, []string{"duration", "padding"}, input)
		if out != nil || !errors.Is(err, ErrDurationPrecision) {
			t.Fatalf("returned %d rows: %v", len(out), err)
		}
		called, err := QueryScalar[bool](t.Context(), db, "SELECT is_called FROM "+table+"_id_seq")
		if err != nil || called {
			t.Errorf("invalid late bind advanced the identity sequence: %v, %v", called, err)
		}
		if spans := trace.Snapshot().Spans; len(spans) != 0 {
			t.Errorf("invalid late bind entered the database: %d spans", len(spans))
		}
	}
}

func TestInsertManyPreparesOnlyConvertedChunks(t *testing.T) {
	price := decimal.New(235, -2)
	rows := [][]any{{1, "plain"}, {2, nil}, {3, price}, {4, &price}, {5, time.Microsecond}}
	bound, err := prepareInsertChunks(rows, 2, 2)
	if err != nil || len(bound) != 3 || bound[0] != nil || bound[2] != nil {
		t.Fatalf("unexpected preflight results: %v %v", bound, err)
	}
	if args := bound[1]; len(args) != 4 || args[0] != 3 || args[2] != 4 {
		t.Fatalf("lost row order: %v", args)
	}
	for _, i := range []int{1, 3} {
		value, ok := bound[1][i].(pgtype.Numeric)
		if !ok || !value.Valid || value.Exp != -2 || value.Int.Int64() != 235 {
			t.Fatalf("incorrect decimal binding at %d: %v", i, bound[1][i])
		}
	}
	if rows[2][1] != price || rows[3][1] != &price {
		t.Fatal("preflight mutated the input")
	}
	rows[4][1] = decimal.New(1, numericIntegerDigitLimit)
	if b, err := prepareInsertChunks(rows, 2, 2); b != nil || !errors.Is(err, ErrDecimalRange) {
		t.Fatalf("expected invalid final decimal to reject the batch, got %v %v", b, err)
	}
}

func TestInsertManyMixedBindingChunks(t *testing.T) {
	db := testDB(t)
	input := [][]any{{1, nil}, {2, decimal.New(235, -2)}, {3, nil}}
	cols := []string{"id", "price"}
	scan := func(rows Rows) (*int64, error) {
		var id int64
		return &id, rows.Scan(&id, nil)
	}
	// Exercise a missing relation during statement preparation, independently
	// of driver errors raised later while consuming RETURNING rows.
	const table = "batch_mixed_bindings"
	out, err := insertManyChunks(t.Context(), db, scan, table, cols, input, 1)
	if cause, ok := errors.AsType[*pgconn.PgError](err); !ok || cause.Code != "42P01" || out != nil {
		t.Fatalf("expected missing relation, got %v, %v", out, err)
	}
	if _, err := Exec(t.Context(), db, "CREATE TABLE "+table+" (id bigint PRIMARY KEY, price numeric)"); err != nil {
		t.Fatal(err)
	}
	out, err = insertManyChunks(t.Context(), db, scan, table, cols, input, 1)
	if err != nil || len(out) != 3 || *out[0] != 1 || *out[1] != 2 || *out[2] != 3 {
		t.Fatalf("unexpected result order: %v, %v", out, err)
	}
	total, err := QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM "+table+" WHERE (id = 2 AND price = 2.35) OR (id <> 2 AND price IS NULL)")
	if err != nil || total != 3 {
		t.Fatalf("stored %d correctly bound rows, want 3: %v", total, err)
	}
}

func TestInsertManyPoolHookAcquireFailure(t *testing.T) {
	db := testDB(t)
	config := db.pool.Config()
	config.BeforeConnect = func(context.Context, *pgx.ConnConfig) error { return nil }
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	out, err := InsertManyReturning(t.Context(), NewDBFromPool(pool), scanMethodValue, "not_used", []string{"a", "b"}, batchParameterInputs(32768, 2))
	if out != nil || err == nil || !strings.Contains(err.Error(), "acquire connection") {
		t.Fatalf("acquiring a closed pool should fail: %v %v", out, err)
	}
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

func TestInsertManySQLBuffer(t *testing.T) {
	cols := []string{"id", `"displayName"`, "code"}
	const single = `INSERT INTO entries (id, "displayName", code) VALUES ($1, $2, $3) RETURNING *`
	if got := insertManyValuesSQL("entries", cols, 1); got != single {
		t.Fatalf("unexpected insert: %s", got)
	}
	for _, n := range []int{1, 4, 34, 334, 3334, 21845} {
		var query string
		allocs := testing.AllocsPerRun(3, func() { query = insertManyValuesSQL("entries", cols, n) })
		if allocs > 1 || strings.Count(query, "$") != n*len(cols) {
			t.Errorf("building %d rows used %.0f allocations or lost parameters", n, allocs)
		}
	}
}
