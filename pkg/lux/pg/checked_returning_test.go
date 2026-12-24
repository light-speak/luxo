package pg

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/api"
)

const checkedTable = "protected_rows"

func TestCheckedReturningPreservesConfiguredSQLLogging(t *testing.T) {
	db, err := NewDBWithConfig(t.Context(), "postgres://127.0.0.1/unused", lux.DBConfig{Pool: 1, DebugSQL: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if pool, ok := db.conn.(observedPool); !ok || pool.Pool != db.Pool() {
		t.Fatal("debug statements must use query-level tracing")
	}
}

func TestCheckedReturning(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *DB)
	}{
		{"CommitAndRollback", checkCommitAndRollback},
		{"VerifiesEveryBatchRow", checkVerifiesEveryBatchRow},
		{"RollbackOnExit", checkRollbackOnExit},
		{"NestedTransactions", checkNestedTransactions},
		{"InputAndStatementErrors", checkInputAndStatementErrors},
		{"ObservedStatements", checkObservedStatements},
		{"CommitFailure", checkCommitFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			createCheckedTable(t, db)
			tc.run(t, db)
		})
	}
}

func createCheckedTable(t testing.TB, db *DB) {
	t.Helper()
	_, err := db.pool.Exec(t.Context(), "CREATE TABLE protected_rows (id bigint PRIMARY KEY, body text NOT NULL DEFAULT 'default')")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := db.pool.Exec(ctx, "DROP TABLE protected_rows"); err != nil {
			t.Error(err)
		}
	})
}

func scanCheckedValue(rows Rows) (*string, error) {
	var value string
	if err := rows.Scan(nil, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func checkedCreate(db *DB, id int64, body string) CreateBase[string] {
	return CreateBase[string]{Db: db, Scan: scanCheckedValue, Table: checkedTable, Cols: []string{"id", "body"}, Vals: []any{id, body}}
}

func checkedUpdate(db *DB, body string) UpdateBase[string, int64] {
	return UpdateBase[string, int64]{Db: db, Scan: scanCheckedValue, Table: checkedTable, ID: 1, Sets: []lux.SetField{{Col: "body", Val: body}}}
}

func assertCheckedState(t *testing.T, db *DB, want string) {
	t.Helper()
	var got string
	if err := db.Pool().QueryRow(t.Context(), "SELECT coalesce(string_agg(body, ',' ORDER BY id),'') FROM protected_rows").Scan(&got); err != nil || got != want {
		t.Fatalf("expected %q, got %q: %v", want, got, err)
	}
}

func checkCommitAndRollback(t *testing.T, db *DB) {
	ctx := t.Context()
	reject := errors.New("rejected protected value")
	corrupt := func(Rows) (*string, error) { v := "invalid"; return &v, reject }
	create := checkedCreate(db, 1, "one")
	create.Scan = corrupt
	if row, err := create.ExecChecked(ctx); row != nil || !errors.Is(err, reject) {
		t.Fatal(row, err)
	}
	assertCheckedState(t, db, "")
	create.Scan = scanCheckedValue
	if row, err := create.ExecChecked(ctx); err != nil || row == nil || *row != "one" {
		t.Fatal(row, err)
	}
	if row, err := create.ExecChecked(ctx); err == nil || row != nil {
		t.Fatal("duplicate accepted", row)
	}
	u := checkedUpdate(db, "two")
	if row, err := u.ExecChecked(ctx, lux.NewStringField("body").Eq("other")); err != nil || row != nil {
		t.Fatal(row, err)
	}
	assertCheckedState(t, db, "one")
	if row, err := u.ExecChecked(ctx, lux.NewStringField("body").Eq("one")); err != nil || row == nil || *row != "two" {
		t.Fatal(row, err)
	}
	u.Scan = corrupt
	u.Sets[0].Val = "three"
	if row, err := u.ExecChecked(ctx); row != nil || !errors.Is(err, reject) {
		t.Fatal(row, err)
	}
	assertCheckedState(t, db, "two")
	u.Scan = scanCheckedValue
	u.IDColumn = "id"
	if row, err := u.ExecChecked(ctx); err != nil || row == nil || *row != "three" {
		t.Fatal(row, err)
	}
	assertCheckedState(t, db, "three")
}

func checkVerifiesEveryBatchRow(t *testing.T, db *DB) {
	ctx := t.Context()
	cols := []string{"id", "body"}
	values := [][]any{{int64(1), "first"}, {int64(2), "second"}}
	rejected := errors.New("invalid second value")
	verify := func(rows Rows) (*string, error) {
		value, err := scanCheckedValue(rows)
		if err == nil && *value == "second" {
			return nil, rejected
		}
		return value, err
	}
	if out, err := InsertManyCheckedReturning(ctx, db, verify, checkedTable, cols, values); out != nil || !errors.Is(err, rejected) {
		t.Fatal(out, err)
	}
	assertCheckedState(t, db, "")
	if out, err := InsertManyCheckedReturning(ctx, db, scanCheckedValue, checkedTable, cols, values); err != nil || len(out) != 2 || *out[0] != "first" || *out[1] != "second" {
		t.Fatal(out, err)
	}
	assertCheckedState(t, db, "first,second")
	if out, err := InsertManyCheckedReturning(ctx, db, scanCheckedValue, checkedTable, cols, nil); err != nil || out != nil {
		t.Fatal(out, err)
	}
	if out, err := InsertManyCheckedReturning(ctx, db, scanCheckedValue, checkedTable, cols, [][]any{{1}}); err == nil || out != nil {
		t.Fatal("unequal batch fields")
	}
}

func checkRollbackOnExit(t *testing.T, db *DB) {
	for i, kind := range []string{"panic", "goexit", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			create := checkedCreate(db, int64(i+1), "discard")
			create.Scan = func(rows Rows) (*string, error) {
				switch kind {
				case "panic":
					panic("scanner")
				case "goexit":
					runtime.Goexit()
				default:
					cancel()
				}
				return scanCheckedValue(rows)
			}
			done := make(chan struct{})
			var recovered any
			var err error
			returned := false
			go func() {
				defer close(done)
				defer func() { recovered = recover() }()
				_, err = create.ExecChecked(ctx)
				returned = true
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("scanner cleanup stalled")
			}
			if kind == "panic" && recovered != "scanner" || kind == "goexit" && (returned || recovered != nil) || kind == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("returned=%t panic=%v err=%v", returned, recovered, err)
			}
			assertCheckedState(t, db, "")
		})
	}
}

func checkNestedTransactions(t *testing.T, db *DB) {
	ctx := t.Context()
	reject := errors.New("reject")
	err := db.Tx(ctx, func(tx *DB) error {
		create := checkedCreate(tx, 1, "one")
		create.Scan = func(Rows) (*string, error) { return nil, reject }
		if _, err := create.ExecChecked(ctx); !errors.Is(err, reject) {
			t.Fatalf("lost savepoint failure: %v", err)
		}
		create.Scan = scanCheckedValue
		_, err := create.ExecChecked(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.Tx(ctx, func(tx *DB) error {
		update := checkedUpdate(tx, "discard")
		if _, err := update.ExecChecked(ctx); err != nil {
			return err
		}
		return reject
	})
	if !errors.Is(err, reject) {
		t.Fatal(err)
	}
	assertCheckedState(t, db, "one")
}

func checkInputAndStatementErrors(t *testing.T, db *DB) {
	ctx := t.Context()
	invalid := checkedCreate(db, 1, "invalid")
	invalid.Vals = invalid.Vals[:1]
	if row, err := invalid.ExecChecked(ctx); err == nil || row != nil {
		t.Fatal("column mismatch")
	}
	invalid = checkedCreate(db, 1, "invalid")
	invalid.Vals[1] = time.Nanosecond
	if row, err := invalid.ExecChecked(ctx); row != nil || !errors.Is(err, ErrDurationPrecision) {
		t.Fatal("invalid duration", row, err)
	}
	if row, err := checkedRow(ctx, db, scanCheckedValue, "INSERT INTO protected_rows VALUES (1,'one'),(2,'two') RETURNING *", nil); row != nil || err == nil {
		t.Fatal("ambiguous output", row, err)
	}
	for _, target := range []*DB{db, NewDBFromPool(db.Pool())} {
		b := checkedCreate(target, 1, "invalid")
		b.Table = "missing_checked_table"
		if row, err := b.ExecChecked(ctx); err == nil || row != nil {
			t.Fatal("invalid statement")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	u := checkedUpdate(db, "invalid")
	if row, err := u.ExecChecked(canceled); row != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation", row, err)
	}
	assertCheckedState(t, db, "")
}

func checkObservedStatements(t *testing.T, db *DB) {
	ctx, trace := api.WithDebugTrace(t.Context(), "checked")
	b := checkedCreate(db, 1, "observed-private-value")
	if _, err := b.ExecChecked(ctx); err != nil {
		t.Fatal(err)
	}
	for _, span := range trace.Snapshot().Spans {
		if span.DatabaseOperation == "INSERT" && span.DatabaseResource == checkedTable {
			return
		}
	}
	t.Fatal("missing observed INSERT")
}

func checkCommitFailure(t *testing.T, db *DB) {
	ctx := t.Context()
	if _, err := db.Pool().Exec(ctx, "ALTER TABLE protected_rows ADD CONSTRAINT unique_checked UNIQUE(body) DEFERRABLE INITIALLY DEFERRED"); err != nil {
		t.Fatal(err)
	}
	out, err := InsertManyCheckedReturning(ctx, db, scanCheckedValue, checkedTable, []string{"id", "body"}, [][]any{{1, "same"}, {2, "same"}})
	if err == nil || out != nil {
		t.Fatal("commit returned partial rows", out, err)
	}
	assertCheckedState(t, db, "")
}
