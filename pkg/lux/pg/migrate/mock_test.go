package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// mockDB implements DB for unit testing error paths without a real database.
type mockDB struct {
	execErr     error
	execSQL     func(string) error
	queryResult *mockRows
	queryErr    error
	queryRowVal Row
	beginTx     Tx
	beginErr    error
	lockErr     error
	closed      bool
}

func (m *mockDB) Exec(ctx context.Context, sql string, args ...any) error {
	if m.execSQL != nil {
		return m.execSQL(sql)
	}
	return m.execErr
}
func (m *mockDB) Query(ctx context.Context, sql string, args ...any) (Rows, error) {
	if m.queryErr != nil {
		return nil, m.queryErr
	}
	return m.queryResult, nil
}
func (m *mockDB) QueryRow(ctx context.Context, sql string, args ...any) Row {
	if m.queryRowVal != nil {
		return m.queryRowVal
	}
	return &mockRow{history: true}
}
func (m *mockDB) Begin(ctx context.Context) (Tx, error) {
	if m.beginErr != nil {
		return nil, m.beginErr
	}
	return m.beginTx, nil
}
func (m *mockDB) AcquireLock(ctx context.Context) error { return m.lockErr }
func (m *mockDB) ReleaseLock(ctx context.Context)       {}
func (m *mockDB) Close()                                { m.closed = true }

// mockRows simulates query results.
type mockRows struct {
	data    [][]any
	pos     int
	scanErr error
	closed  bool
}

func (r *mockRows) Next() bool {
	if r.pos < len(r.data) {
		r.pos++
		return true
	}
	return false
}

func (r *mockRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	row := r.data[r.pos-1]
	for i, d := range dest {
		if i < len(row) {
			switch v := d.(type) {
			case *string:
				*v = row[i].(string)
			case *bool:
				*v = row[i].(bool)
			case *int64:
				*v = row[i].(int64)
			case **string:
				if checksum, ok := row[i].(string); ok {
					*v = &checksum
				}
			case *time.Time:
				if t, ok := row[i].(time.Time); ok {
					*v = t
				}
			}
		}
	}
	return nil
}

func (r *mockRows) Close() { r.closed = true }

// mockTx simulates a transaction.
type mockTx struct {
	execErr   error
	execSQL   func(string) error
	commitErr error
}

func (t *mockTx) Exec(ctx context.Context, sql string, args ...any) error {
	if t.execSQL != nil {
		return t.execSQL(sql)
	}
	return t.execErr
}
func (t *mockTx) Commit(ctx context.Context) error   { return t.commitErr }
func (t *mockTx) Rollback(ctx context.Context) error { return nil }

// mockRow simulates a single row result.
type mockRow struct {
	scanErr       error
	history       bool
	legacyStrings bool
}

func (r *mockRow) Scan(dest ...any) error {
	if len(dest) == 5 {
		*dest[0].(*string) = "public"
		*dest[1].(*bool) = r.history
		*dest[2].(*bool) = false
		*dest[3].(*bool) = true
		*dest[4].(*bool) = !r.legacyStrings
	} else if len(dest) == 1 {
		if exists, ok := dest[0].(*bool); ok {
			*exists = r.history
		}
	}
	return r.scanErr
}

// --- Tests ---

func TestNewFromDBAndClose(t *testing.T) {
	db := &mockDB{}
	r := NewFromDB(db, "/tmp")
	r.Close()
	if !db.closed {
		t.Error("Close should close the DB")
	}
}

func TestInitError(t *testing.T) {
	db := &mockDB{execErr: fmt.Errorf("init fail")}
	r := NewFromDB(db, t.TempDir())
	err := r.Init(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestUpAcquireLockError(t *testing.T) {
	db := &mockDB{lockErr: fmt.Errorf("lock fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Up(context.Background())
	if err == nil || err.Error() != "acquire lock: lock fail" {
		t.Fatalf("expected lock error, got: %v", err)
	}
}

func TestUpHistoryErrors(t *testing.T) {
	failed := errors.New("migration history unavailable")
	cases := []struct {
		name string
		db   *mockDB
	}{
		{name: "read", db: &mockDB{queryRowVal: &mockRow{scanErr: failed}}},
		{name: "create", db: &mockDB{queryRowVal: &mockRow{}, execErr: failed}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := NewFromDB(tc.db, t.TempDir())
			names, err := runner.Up(t.Context())
			if len(names) != 0 || !errors.Is(err, failed) {
				t.Fatalf("history failure: names=%v err=%v", names, err)
			}
		})
	}
}

func TestAutocommitHistoryDiagnosticsUnwrapOriginalCause(t *testing.T) {
	cause := context.Canceled
	for _, sample := range []struct {
		name string
		db   *mockDB
		want string
	}{
		{"statement", &mockDB{execSQL: func(query string) error {
			if strings.HasPrefix(query, "CREATE INDEX CONCURRENTLY") {
				return cause
			}
			return nil
		}}, "autocommit statement success is unconfirmed"},
		{"begin", &mockDB{beginErr: cause}, "migration history remains uncommitted"},
		{"record", &mockDB{beginTx: &mockTx{execErr: cause}}, "migration history remains uncommitted"},
		{"commit", &mockDB{beginTx: &mockTx{commitErr: cause}}, "migration history commit is unconfirmed"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			runner := NewFromDB(sample.db, t.TempDir())
			err := runner.execMigration(t.Context(), plannedMigration{
				name: "001_idx.sql", sql: "CREATE INDEX CONCURRENTLY idx ON t (col);",
				mode: migrationMode{autocommit: true},
			})
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), sample.want) {
				t.Fatalf("migration diagnosis lost its original cause: %v", err)
			}
		})
	}
}

func TestGuardedConcurrentIndexPropagatesCatalogError(t *testing.T) {
	unavailable := errors.New("catalog read failed")
	runner := NewFromDB(&mockDB{queryRowVal: &mockRow{scanErr: unavailable}}, t.TempDir())
	migration := plannedMigration{
		name: "001_idx.sql",
		sql:  "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx ON t (col);",
		mode: migrationMode{autocommit: true, index: "idx", table: "t"},
	}
	err := runner.execMigration(t.Context(), migration)
	if !errors.Is(err, unavailable) || !strings.Contains(err.Error(), "verify index idx on t") {
		t.Fatalf("guarded index catalog error: %v", err)
	}
}

func TestUpVerifyChecksumQueryError(t *testing.T) {
	// Init succeeds, lock succeeds, verifyChecksums query fails
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Up(context.Background())
	if err == nil {
		t.Fatal("expected error from verifyChecksums")
	}
}

func TestDownAcquireLockError(t *testing.T) {
	db := &mockDB{lockErr: fmt.Errorf("lock fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Down(context.Background(), 1)
	if err == nil {
		t.Fatal("expected lock error")
	}
}

func TestInitPropagatesHistoryMetadataError(t *testing.T) {
	probe := errors.New("history metadata unavailable")
	runner := NewFromDB(&mockDB{queryRowVal: &mockRow{scanErr: probe}}, t.TempDir())
	if err := runner.Init(t.Context()); !errors.Is(err, probe) {
		t.Fatalf("initialize history: %v", err)
	}
}

func TestDownReadsOnlyBoundHistory(t *testing.T) {
	missing := &pgconn.PgError{Code: "42P01", Message: "undefined table"}
	probeFailed := errors.New("history read failed")
	for _, tc := range []struct {
		name      string
		queryErr  error
		catalog   mockRow
		wantQuery error
	}{
		{name: "normal query", catalog: mockRow{history: true}},
		{name: "missing history", queryErr: missing},
		{name: "existing history", queryErr: missing, catalog: mockRow{history: true}, wantQuery: missing},
		{name: "failed metadata read", queryErr: missing, catalog: mockRow{scanErr: probeFailed}, wantQuery: probeFailed},
		{name: "disabled standard string mode", catalog: mockRow{legacyStrings: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &mockDB{queryResult: &mockRows{}, queryErr: tc.queryErr, queryRowVal: &tc.catalog}
			runner := NewFromDB(db, t.TempDir())
			rolled, err := runner.Down(t.Context(), 1)
			if len(rolled) != 0 {
				t.Fatalf("unexpected rollbacks: %v", rolled)
			}
			if tc.catalog.legacyStrings {
				if !errors.Is(err, errMigrationStringMode) {
					t.Fatalf("legacy string mode: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantQuery) {
				t.Fatalf("Down returned %v, want %v", err, tc.wantQuery)
			}
		})
	}
}

func TestDownQueryError(t *testing.T) {
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Down(context.Background(), 1)
	if err == nil {
		t.Fatal("expected query error")
	}
}

func TestDownScanError(t *testing.T) {
	rows := &mockRows{data: [][]any{{"migration1"}}, scanErr: fmt.Errorf("scan fail")}
	db := &mockDB{queryResult: rows}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Down(context.Background(), 1)
	if err == nil {
		t.Fatal("expected scan error")
	}
}

func TestStatusInitError(t *testing.T) {
	db := &mockDB{execErr: fmt.Errorf("init fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Status(context.Background())
	if err == nil {
		t.Fatal("expected init error")
	}
}

func TestStatusQueryError(t *testing.T) {
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Status(context.Background())
	if err == nil {
		t.Fatal("expected query error")
	}
}

func TestDryRunHistoryReadError(t *testing.T) {
	db := &mockDB{queryRowVal: &mockRow{scanErr: fmt.Errorf("history read failed")}}
	r := NewFromDB(db, t.TempDir())
	_, _, err := r.DryRun(context.Background())
	if err == nil || !strings.Contains(err.Error(), "history read failed") {
		t.Fatalf("expected history read error, got %v", err)
	}
}

func TestDryRunAppliedSetError(t *testing.T) {
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	_, _, err := r.DryRun(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestDryRunParseSectionError(t *testing.T) {
	dir := t.TempDir()
	// Write a file without UP section
	os.WriteFile(filepath.Join(dir, "001_bad.sql"), []byte("no sections"), 0644)
	rows := &mockRows{data: [][]any{}} // empty applied
	db := &mockDB{queryResult: rows}
	r := NewFromDB(db, dir)
	_, _, err := r.DryRun(context.Background())
	if err == nil {
		t.Fatal("expected parse error")
	}
}

func TestVerifyInitError(t *testing.T) {
	db := &mockDB{execErr: fmt.Errorf("init fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Verify(context.Background())
	if err == nil {
		t.Fatal("expected init error")
	}
}

func TestExecMigrationBeginError(t *testing.T) {
	db := &mockDB{beginErr: fmt.Errorf("begin fail")}
	r := NewFromDB(db, t.TempDir())
	err := r.execMigration(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;", checksum: "abc"})
	if err == nil {
		t.Fatal("expected begin error")
	}
}

func TestExecMigrationNonTxError(t *testing.T) {
	db := &mockDB{execErr: fmt.Errorf("exec fail")}
	r := NewFromDB(db, t.TempDir())
	// SQL with CONCURRENTLY triggers non-tx path
	err := r.execMigration(context.Background(), plannedMigration{name: "test", sql: "CREATE INDEX CONCURRENTLY idx ON t (c);", checksum: "abc", mode: migrationMode{autocommit: true}})
	if err == nil {
		t.Fatal("expected non-tx exec error")
	}
}

func TestExecMigrationCommitError(t *testing.T) {
	tx := &mockTx{commitErr: fmt.Errorf("commit fail")}
	db := &mockDB{beginTx: tx}
	r := NewFromDB(db, t.TempDir())
	err := r.execMigration(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;", checksum: "abc"})
	if err == nil {
		t.Fatal("expected commit error")
	}
}

func TestExecMigrationTxExecError(t *testing.T) {
	tx := &mockTx{execErr: fmt.Errorf("tx exec fail")}
	db := &mockDB{beginTx: tx}
	r := NewFromDB(db, t.TempDir())
	err := r.execMigration(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;", checksum: "abc"})
	if err == nil {
		t.Fatal("expected tx exec error")
	}
}

func TestExecRollbackBeginError(t *testing.T) {
	db := &mockDB{beginErr: fmt.Errorf("begin fail")}
	r := NewFromDB(db, t.TempDir())
	err := r.execRollback(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;"})
	if err == nil {
		t.Fatal("expected begin error")
	}
}

func TestExecRollbackNonTxError(t *testing.T) {
	db := &mockDB{execErr: fmt.Errorf("exec fail")}
	r := NewFromDB(db, t.TempDir())
	err := r.execRollback(context.Background(), plannedMigration{name: "test", sql: "DROP INDEX CONCURRENTLY idx;", mode: migrationMode{autocommit: true}})
	if err == nil {
		t.Fatal("expected non-tx exec error")
	}
}

func TestExecRollbackTxExecError(t *testing.T) {
	tx := &mockTx{execErr: fmt.Errorf("tx exec fail")}
	db := &mockDB{beginTx: tx}
	r := NewFromDB(db, t.TempDir())
	err := r.execRollback(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;"})
	if err == nil {
		t.Fatal("expected tx exec error")
	}
}

func TestExecRollbackCommitError(t *testing.T) {
	tx := &mockTx{commitErr: fmt.Errorf("commit fail")}
	db := &mockDB{beginTx: tx}
	r := NewFromDB(db, t.TempDir())
	err := r.execRollback(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;"})
	if err == nil {
		t.Fatal("expected commit error")
	}
}

func TestVerifyChecksumsScanError(t *testing.T) {
	rows := &mockRows{data: [][]any{{"m1", "abc"}}, scanErr: fmt.Errorf("scan fail")}
	db := &mockDB{queryResult: rows}
	r := NewFromDB(db, t.TempDir())
	err := r.verifyChecksums(context.Background())
	if err == nil {
		t.Fatal("expected scan error")
	}
}

func TestAppliedMapScanError(t *testing.T) {
	rows := &mockRows{data: [][]any{{"m1"}}, scanErr: fmt.Errorf("scan fail")}
	db := &mockDB{queryResult: rows}
	r := NewFromDB(db, t.TempDir())
	_, err := r.appliedMap(context.Background())
	if err == nil {
		t.Fatal("expected scan error")
	}
}

type interruptedMigrationRows struct {
	*mockRows
	cause error
}

func (r interruptedMigrationRows) Err() error { return r.cause }

func TestMigrationAbortsWhenRowStreamEndsWithError(t *testing.T) {
	broken := errors.New("row stream interrupted after one result")
	for _, operation := range []string{"up-checksum", "up-applied", "down", "status", "verify", "dry-run"} {
		t.Run(operation, func(t *testing.T) {
			dir := t.TempDir()
			const firstFile = "001_existing.sql"
			writeMigration(t, dir, firstFile, "CREATE TABLE existing (id bigint)", "DROP TABLE existing")
			writeMigration(t, dir, "002_pending.sql", "CREATE TABLE pending (id bigint)", "DROP TABLE pending")
			rows := interruptedMigrationRows{mockRows: &mockRows{data: [][]any{{firstFile, time.Time{}}}}, cause: broken}
			if operation == "up-checksum" {
				rows.data[0][1] = fileChecksum(filepath.Join(dir, firstFile))
			}
			db := &queryFuncDB{queryFunc: func(_ context.Context, statement string, _ ...any) (Rows, error) {
				if operation == "up-applied" && strings.Contains(statement, "SELECT name, checksum") {
					return &mockRows{}, nil
				}
				if rows.pos == 0 {
					return rows, nil
				}
				return &mockRows{}, nil
			}}
			r := NewFromDB(db, dir)
			var err error
			var changed []string
			switch operation {
			case "up-checksum", "up-applied":
				changed, err = r.Up(t.Context())
			case "down":
				changed, err = r.Down(t.Context(), 2)
			case "status":
				_, err = r.Status(t.Context())
			case "verify":
				_, err = r.Verify(t.Context())
			case "dry-run":
				changed, _, err = r.DryRun(t.Context())
			}
			if !errors.Is(err, broken) || len(changed) != 0 || !rows.closed {
				t.Fatalf("migration returned changes %v, error %v, rows closed=%t", changed, err, rows.closed)
			}
		})
	}
}

func TestRollbackLegacyMissingChecksumQueryFallback(t *testing.T) {
	missing := &pgconn.PgError{Code: "42703", Message: "checksum column unavailable"}
	cases := []struct {
		name       string
		initial    Rows
		queryErr   error
		scanLegacy bool
	}{
		{name: "before query", queryErr: missing, scanLegacy: true},
		{name: "before first row", initial: interruptedMigrationRows{mockRows: &mockRows{}, cause: missing}, scanLegacy: true},
		{name: "after first row", initial: interruptedMigrationRows{mockRows: &mockRows{data: [][]any{{"001.sql", "sum"}}}, cause: missing}},
		{name: "other server error", queryErr: &pgconn.PgError{Code: "42501"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			queryCount := 0
			db := &queryFuncDB{queryFunc: func(_ context.Context, query string, _ ...any) (Rows, error) {
				queryCount++
				if queryCount == 1 {
					if !strings.Contains(query, "name, checksum") {
						t.Fatalf("missing checksum projection: %s", query)
					}
					return tc.initial, tc.queryErr
				}
				if strings.Contains(query, "checksum") {
					t.Fatalf("legacy projection unexpectedly includes checksum: %s", query)
				}
				return &mockRows{data: [][]any{{"001.sql"}}}, nil
			}}
			dir := t.TempDir()
			runner := NewFromDB(db, dir)
			operation, err := runner.bindMetadata(t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			files, err := operation.rollbackFiles(t.Context(), 2)
			if tc.scanLegacy {
				if err != nil || queryCount != 2 || len(files) != 1 || files[0].path != filepath.Join(dir, "001.sql") || files[0].checksum != nil {
					t.Fatalf("legacy rollback selection: %v %v, queries=%d", files, err, queryCount)
				}
			} else if err == nil || queryCount != 1 || len(files) != 0 {
				t.Fatalf("unexpected legacy retry: %v %v, queries=%d", files, err, queryCount)
			}
		})
	}
}

func TestListTablesScanError(t *testing.T) {
	rows := &mockRows{data: [][]any{{"table1"}}, scanErr: fmt.Errorf("scan fail")}
	db := &mockDB{queryResult: rows}
	r := NewFromDB(db, t.TempDir())
	_, err := r.listTables(context.Background())
	if err == nil {
		t.Fatal("expected scan error")
	}
}

func TestListTablesQueryError(t *testing.T) {
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.listTables(context.Background())
	if err == nil {
		t.Fatal("expected query error")
	}
}

func TestVerifyTablesReportsCatalogFailures(t *testing.T) {
	failure := errors.New("catalog read interrupted")
	for _, sample := range []struct {
		name string
		rows Rows
		err  error
	}{
		{name: "query", err: failure},
		{name: "scan", rows: &mockRows{data: [][]any{{"accounts"}}, scanErr: failure}},
		{name: "stream", rows: interruptedMigrationRows{
			mockRows: &mockRows{data: [][]any{{"accounts", "id", "bigint", false}}}, cause: failure,
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			db := &queryFuncDB{queryFunc: func(_ context.Context, sql string, args ...any) (Rows, error) {
				if !strings.Contains(sql, "pg_catalog.pg_attribute") {
					return &mockRows{}, nil
				}
				if len(args) != 3 || args[0] != "public" || args[1] != migrationHistoryTable || args[2] != migrationAttemptTable {
					t.Fatalf("wrong catalog scope: %v", args)
				}
				return sample.rows, sample.err
			}}
			drifts, err := NewFromDB(db, t.TempDir()).VerifyTables(t.Context(), nil)
			if !errors.Is(err, failure) || drifts != nil {
				t.Fatalf("verify reported a partial catalog result: drifts=%v err=%v", drifts, err)
			}
		})
	}
}

func TestVerifyTablesReportsMigrationMetadataFailures(t *testing.T) {
	failure := errors.New("migration metadata interrupted")
	for _, sample := range []struct {
		name, statement, diagnostic string
		metadata                    migrationMetadata
	}{
		{name: "schema", diagnostic: "no schema to verify"},
		{name: "attempt", diagnostic: "read migration reconciliation state",
			metadata: migrationMetadata{schema: "public", attemptExists: true}},
		{name: "checksum", statement: "SELECT name, checksum", diagnostic: "check applied migrations",
			metadata: migrationMetadata{schema: "public", historyExists: true}},
		{name: "pending", statement: "SELECT name, applied_at", diagnostic: "check pending migrations",
			metadata: migrationMetadata{schema: "public", historyExists: true}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			var db migrationQueries
			if sample.statement == "" {
				db = &mockDB{queryRowVal: &mockRow{scanErr: failure}}
			} else {
				db = &queryFuncDB{queryFunc: func(_ context.Context, sql string, _ ...any) (Rows, error) {
					if strings.Contains(sql, sample.statement) {
						return nil, failure
					}
					return &mockRows{}, nil
				}}
			}
			operation := migrationOperation{db: db, dir: t.TempDir(), metadata: sample.metadata}
			drifts, err := operation.verifySchema(t.Context(), nil, nil)
			if err == nil || !strings.Contains(err.Error(), sample.diagnostic) || drifts != nil {
				t.Fatalf("verify reported incomplete metadata as healthy: drifts=%v err=%v", drifts, err)
			}
			if sample.metadata.schema != "" && !errors.Is(err, failure) {
				t.Fatalf("verification lost the underlying failure: %v", err)
			}
		})
	}
}

func TestCheckPendingQueryError(t *testing.T) {
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	drifts, err := r.checkPending(context.Background())
	if !errors.Is(err, db.queryErr) || drifts != nil {
		t.Errorf("expected query error, got: drifts=%v err=%v", drifts, err)
	}
}

func TestVerifyPropagatesPendingErrors(t *testing.T) {
	queryErr := errors.New("migration catalog unavailable")
	for _, tc := range []struct {
		name     string
		dir      string
		queryErr error
		want     error
	}{
		{"catalog", t.TempDir(), queryErr, queryErr},
		{"files", filepath.Join(t.TempDir(), "[invalid"), nil, filepath.ErrBadPattern},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &queryFuncDB{queryFunc: func(_ context.Context, sql string, _ ...any) (Rows, error) {
				if strings.Contains(sql, "SELECT name, applied_at") && tc.queryErr != nil {
					return nil, tc.queryErr
				}
				return &mockRows{}, nil
			}}
			drifts, err := NewFromDB(db, tc.dir).Verify(t.Context())
			if !errors.Is(err, tc.want) || drifts != nil {
				t.Fatalf("verification concealed pending error: drifts=%v err=%v", drifts, err)
			}
		})
	}
}

func TestLoadExpectedTablesInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".state.json"), []byte("{invalid"), 0644)
	db := &mockDB{}
	r := NewFromDB(db, dir)
	tables := r.loadExpectedTables()
	if tables != nil {
		t.Errorf("expected nil on invalid JSON, got: %v", tables)
	}
}

func TestLoadExpectedTablesNoFile(t *testing.T) {
	db := &mockDB{}
	r := NewFromDB(db, t.TempDir())
	tables := r.loadExpectedTables()
	if tables != nil {
		t.Errorf("expected nil when no state file, got: %v", tables)
	}
}

func TestLoadExpectedTablesValid(t *testing.T) {
	dir := t.TempDir()
	state := map[string]any{
		"models": map[string]any{
			"User": map[string]any{"table": "users"},
			"Post": map[string]any{"table": "posts"},
		},
	}
	data, _ := json.Marshal(state)
	os.WriteFile(filepath.Join(dir, ".state.json"), data, 0644)
	db := &mockDB{}
	r := NewFromDB(db, dir)
	tables := r.loadExpectedTables()
	if len(tables) != 2 {
		t.Errorf("expected 2 tables, got %d: %v", len(tables), tables)
	}
}

func TestUpParseSectionError(t *testing.T) {
	dir := t.TempDir()
	emptyRows := &mockRows{data: [][]any{}}
	db := &mockDB{queryResult: emptyRows}
	r := NewFromDB(db, dir)
	os.WriteFile(filepath.Join(dir, "001_bad.sql"), []byte("no section"), 0644)
	_, err := r.Up(context.Background())
	if err == nil {
		t.Fatal("expected parse error in Up")
	}
}

func TestExecMigrationEmptyTxSQL(t *testing.T) {
	// All CONCURRENTLY - txSQL is empty, only non-tx runs
	tx := &mockTx{}
	db := &mockDB{beginTx: tx}
	r := NewFromDB(db, t.TempDir())
	err := r.execMigration(context.Background(), plannedMigration{name: "test", sql: "CREATE INDEX CONCURRENTLY idx ON t(c);", checksum: "abc", mode: migrationMode{autocommit: true}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExecRollbackEmptyTxSQL(t *testing.T) {
	tx := &mockTx{}
	db := &mockDB{beginTx: tx}
	r := NewFromDB(db, t.TempDir())
	err := r.execRollback(context.Background(), plannedMigration{name: "test", sql: "DROP INDEX CONCURRENTLY idx;", mode: migrationMode{autocommit: true}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExecMigrationInsertError(t *testing.T) {
	// tx.Exec succeeds first (SQL), fails second (INSERT into _migrations)
	callCount := 0
	tx := &mockTx{}
	// Override Exec to fail on second call
	origExec := tx.execErr
	_ = origExec
	failOnSecond := &countingTx{failAt: 2}
	db := &mockDB{beginTx: failOnSecond}
	r := NewFromDB(db, t.TempDir())
	_ = callCount
	err := r.execMigration(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;", checksum: "abc"})
	if err == nil {
		t.Fatal("expected INSERT error")
	}
}

func TestExecRollbackDeleteError(t *testing.T) {
	failOnSecond := &countingTx{failAt: 2}
	db := &mockDB{beginTx: failOnSecond}
	r := NewFromDB(db, t.TempDir())
	err := r.execRollback(context.Background(), plannedMigration{name: "test", sql: "SELECT 1;"})
	if err == nil {
		t.Fatal("expected DELETE error")
	}
}

// countingTx fails on the Nth Exec call.
type countingTx struct {
	count  int
	failAt int
}

func (t *countingTx) Exec(ctx context.Context, sql string, args ...any) error {
	t.count++
	if t.count >= t.failAt {
		return fmt.Errorf("exec #%d failed", t.count)
	}
	return nil
}
func (t *countingTx) Commit(ctx context.Context) error   { return nil }
func (t *countingTx) Rollback(ctx context.Context) error { return nil }

func TestPendingFilesGlobError(t *testing.T) {
	// Use invalid glob pattern via a dir path with bad characters
	db := &mockDB{}
	r := NewFromDB(db, "/nonexistent/[invalid")
	_, err := r.pendingFiles(map[string]bool{})
	// filepath.Glob returns error for bad patterns
	if err == nil {
		t.Fatal("expected glob error")
	}
}

func TestNewSuccess(t *testing.T) {
	// Test the New function success path with real DB
	if os.Getenv("DATABASE_USER") == "" {
		t.Skip("DATABASE_USER not set")
	}
	ctx := context.Background()
	r, err := New(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close()
}

func TestStatusGlobError(t *testing.T) {
	emptyRows := &mockRows{data: [][]any{}}
	db := &mockDB{queryResult: emptyRows}
	r := NewFromDB(db, "/nonexistent/[invalid")
	_, err := r.Status(context.Background())
	if err == nil {
		t.Fatal("expected glob error")
	}
}

// --- multiQueryDB allows returning different results per query call ---

type multiQueryDB struct {
	execErr  error
	queries  []*mockRows
	queryIdx int
	beginTx  Tx
	beginErr error
	lockErr  error
	closed   bool
}

func (m *multiQueryDB) Exec(ctx context.Context, sql string, args ...any) error { return m.execErr }
func (m *multiQueryDB) Query(ctx context.Context, sql string, args ...any) (Rows, error) {
	if m.queryIdx >= len(m.queries) {
		return &mockRows{data: [][]any{}}, nil
	}
	r := m.queries[m.queryIdx]
	m.queryIdx++
	return r, nil
}
func (m *multiQueryDB) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return &mockRow{history: true}
}
func (m *multiQueryDB) Begin(ctx context.Context) (Tx, error) {
	if m.beginErr != nil {
		return nil, m.beginErr
	}
	return m.beginTx, nil
}
func (m *multiQueryDB) AcquireLock(ctx context.Context) error { return m.lockErr }
func (m *multiQueryDB) ReleaseLock(ctx context.Context)       {}
func (m *multiQueryDB) Close()                                { m.closed = true }

// --- Up success path ---

func TestUpSuccess(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	tx := &mockTx{}
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // verifyChecksums: no applied migrations
			{data: [][]any{}}, // appliedMap: no applied migrations
		},
		beginTx: tx,
	}
	r := NewFromDB(db, dir)
	executed, err := r.Up(context.Background())
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if len(executed) != 1 || executed[0] != "001_test.sql" {
		t.Errorf("executed = %v", executed)
	}
}

func TestUpExecMigrationError(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	tx := &mockTx{execErr: fmt.Errorf("sql error")}
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // verifyChecksums
			{data: [][]any{}}, // appliedMap
		},
		beginTx: tx,
	}
	r := NewFromDB(db, dir)
	_, err := r.Up(context.Background())
	if err == nil {
		t.Fatal("expected exec error")
	}
}

// --- Down success path ---

func TestDownSuccess(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	tx := &mockTx{}
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"001_test.sql"}}}, // DOWN query returns name
		},
		beginTx: tx,
	}
	r := NewFromDB(db, dir)
	rolled, err := r.Down(context.Background(), 1)
	if err != nil {
		t.Fatalf("Down: %v", err)
	}
	if len(rolled) != 1 {
		t.Errorf("rolled = %v", rolled)
	}
}

func TestDownDefaultN(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	tx := &mockTx{}
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"001_test.sql"}}},
		},
		beginTx: tx,
	}
	r := NewFromDB(db, dir)
	rolled, err := r.Down(context.Background(), 0) // n<=0 defaults to 1
	if err != nil {
		t.Fatalf("Down: %v", err)
	}
	if len(rolled) != 1 {
		t.Errorf("rolled = %v", rolled)
	}
}

func TestDownParseSectionError(t *testing.T) {
	dir := t.TempDir()
	// File without DOWN section
	os.WriteFile(filepath.Join(dir, "001_bad.sql"), []byte("-- ====== UP ======\nSELECT 1;"), 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"001_bad.sql"}}},
		},
	}
	r := NewFromDB(db, dir)
	_, err := r.Down(context.Background(), 1)
	if err == nil {
		t.Fatal("expected parse error")
	}
}

func TestDownRollbackExecError(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	tx := &mockTx{execErr: fmt.Errorf("rollback fail")}
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"001_test.sql"}}},
		},
		beginTx: tx,
	}
	r := NewFromDB(db, dir)
	_, err := r.Down(context.Background(), 1)
	if err == nil {
		t.Fatal("expected rollback error")
	}
}

// --- Status success path ---

func TestStatusSuccess(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)
	os.WriteFile(filepath.Join(dir, "002_test.sql"), []byte(content), 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // appliedMap returns empty
		},
	}
	r := NewFromDB(db, dir)
	statuses, err := r.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(statuses) != 2 {
		t.Errorf("expected 2 statuses, got %d", len(statuses))
	}
	if statuses[0].Applied {
		t.Error("should not be applied")
	}
}

// --- Verify ---

func TestVerifySuccess(t *testing.T) {
	dir := t.TempDir()

	// Write state file
	state := map[string]any{
		"models": map[string]any{
			"User": map[string]any{"table": "users"},
		},
	}
	data, _ := json.Marshal(state)
	os.WriteFile(filepath.Join(dir, ".state.json"), data, 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"users"}}}, // listTables
			{data: [][]any{}},          // appliedMap for checkPending
			// pendingFiles will find no sql files
		},
	}
	r := NewFromDB(db, dir)
	drifts, err := r.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	// users exists in both → no drift
	if len(drifts) != 0 {
		t.Errorf("expected 0 drifts, got: %v", drifts)
	}
}

func TestVerifyMissingTable(t *testing.T) {
	dir := t.TempDir()

	state := map[string]any{
		"models": map[string]any{
			"User": map[string]any{"table": "users"},
			"Post": map[string]any{"table": "posts"},
		},
	}
	data, _ := json.Marshal(state)
	os.WriteFile(filepath.Join(dir, ".state.json"), data, 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"users"}}}, // listTables: only users
			{data: [][]any{}},          // appliedMap
		},
	}
	r := NewFromDB(db, dir)
	drifts, err := r.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	foundMissing := false
	for _, d := range drifts {
		if strings.Contains(d, "missing table: posts") {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Errorf("expected missing table drift, got: %v", drifts)
	}
}

func TestVerifyUnexpectedTable(t *testing.T) {
	dir := t.TempDir()

	// Empty state file (no expected tables)
	os.WriteFile(filepath.Join(dir, ".state.json"), []byte(`{"models":{}}`), 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"orphan_table"}}}, // listTables: found unexpected
			{data: [][]any{}},                 // appliedMap
		},
	}
	r := NewFromDB(db, dir)
	drifts, err := r.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	foundUnexpected := false
	for _, d := range drifts {
		if strings.Contains(d, "unexpected table") {
			foundUnexpected = true
		}
	}
	if !foundUnexpected {
		t.Errorf("expected unexpected table drift, got: %v", drifts)
	}
}

func TestVerifyListTablesError(t *testing.T) {
	db := &mockDB{queryErr: fmt.Errorf("query fail")}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Verify(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyWithPendingMigrations(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // listTables
			{data: [][]any{}}, // appliedMap for checkPending
		},
	}
	r := NewFromDB(db, dir)
	drifts, err := r.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	foundPending := false
	for _, d := range drifts {
		if strings.Contains(d, "pending migration") {
			foundPending = true
		}
	}
	if !foundPending {
		t.Errorf("expected pending migration drift, got: %v", drifts)
	}
}

func TestStatusWithApplied(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	now := time.Now()
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{{"001_test.sql", now}}}, // appliedMap returns one applied
		},
	}
	r := NewFromDB(db, dir)
	statuses, err := r.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(statuses) != 1 {
		t.Fatalf("expected 1 status, got %d", len(statuses))
	}
	if !statuses[0].Applied {
		t.Error("should be applied")
	}
	if statuses[0].AppliedAt.IsZero() {
		t.Error("AppliedAt should be set")
	}
}

// --- verifyChecksums ---

func TestVerifyChecksumsSuccess(t *testing.T) {
	dir := t.TempDir()
	content := "test content"
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)
	cs := fileChecksum(filepath.Join(dir, "001_test.sql"))

	db := &mockDB{queryResult: &mockRows{data: [][]any{{"001_test.sql", cs}}}}
	r := NewFromDB(db, dir)
	err := r.verifyChecksums(context.Background())
	if err != nil {
		t.Fatalf("verifyChecksums: %v", err)
	}
}

func TestVerifyChecksumsMismatch(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte("current content"), 0644)

	db := &mockDB{queryResult: &mockRows{data: [][]any{{"001_test.sql", "wrong_checksum"}}}}
	r := NewFromDB(db, dir)
	err := r.verifyChecksums(context.Background())
	if err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestVerifyChecksumsMissingFile(t *testing.T) {
	dir := t.TempDir()
	// No file exists, checksum will be "", which should not error
	db := &mockDB{queryResult: &mockRows{data: [][]any{{"001_missing.sql", "some_checksum"}}}}
	r := NewFromDB(db, dir)
	err := r.verifyChecksums(context.Background())
	if err != nil {
		t.Fatalf("should not error for missing file: %v", err)
	}
}

// --- DryRun success ---

func TestDryRunSuccess(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
CREATE TABLE test (id INT);
-- ====== DOWN ======
DROP TABLE test;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // appliedMap
		},
	}
	r := NewFromDB(db, dir)
	names, sqls, err := r.DryRun(context.Background())
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if len(names) != 1 || names[0] != "001_test.sql" {
		t.Errorf("names = %v", names)
	}
	if len(sqls) != 1 || !strings.Contains(sqls[0], "CREATE TABLE") {
		t.Errorf("sqls = %v", sqls)
	}
}

// --- checkPending with pending files ---

func TestCheckPendingWithFiles(t *testing.T) {
	dir := t.TempDir()
	content := `-- ====== UP ======
SELECT 1;
-- ====== DOWN ======
SELECT 1;
`
	os.WriteFile(filepath.Join(dir, "001_test.sql"), []byte(content), 0644)

	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // appliedMap: nothing applied
		},
	}
	r := NewFromDB(db, dir)
	drifts, err := r.checkPending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(drifts) != 1 {
		t.Errorf("expected 1 pending drift, got %d: %v", len(drifts), drifts)
	}
}

// --- appliedSet error ---

func TestUpAppliedSetError(t *testing.T) {
	// verifyChecksums succeeds (empty rows), then appliedSet fails
	calls := 0
	db := &queryFuncDB{
		queryFunc: func(ctx context.Context, sql string, args ...any) (Rows, error) {
			calls++
			if calls == 1 {
				// verifyChecksums query succeeds with empty results
				return &mockRows{data: [][]any{}}, nil
			}
			// appliedMap query fails
			return nil, fmt.Errorf("applied set fail")
		},
	}
	r := NewFromDB(db, t.TempDir())
	_, err := r.Up(context.Background())
	if err == nil {
		t.Fatal("expected error from appliedSet")
	}
}

func TestUpPendingFilesError(t *testing.T) {
	calls := 0
	db := &queryFuncDB{
		queryFunc: func(ctx context.Context, sql string, args ...any) (Rows, error) {
			calls++
			return &mockRows{data: [][]any{}}, nil
		},
	}
	r := NewFromDB(db, "/nonexistent/[invalid") // bad glob pattern
	_, err := r.Up(context.Background())
	if err == nil {
		t.Fatal("expected pending files error")
	}
}

func TestDryRunPendingFilesError(t *testing.T) {
	db := &multiQueryDB{
		queries: []*mockRows{
			{data: [][]any{}}, // appliedMap
		},
	}
	r := NewFromDB(db, "/nonexistent/[invalid")
	_, _, err := r.DryRun(context.Background())
	if err == nil {
		t.Fatal("expected pending files error")
	}
}

func TestAppliedSetSuccess(t *testing.T) {
	now := time.Now()
	db := &mockDB{queryResult: &mockRows{data: [][]any{{"m1", now}, {"m2", now}}}}
	r := NewFromDB(db, t.TempDir())
	set, err := r.appliedSet(context.Background())
	if err != nil {
		t.Fatalf("appliedSet: %v", err)
	}
	if len(set) != 2 || !set["m1"] || !set["m2"] {
		t.Errorf("set = %v", set)
	}
}

type queryFuncDB struct {
	queryFunc func(ctx context.Context, sql string, args ...any) (Rows, error)
}

func (m *queryFuncDB) Exec(ctx context.Context, sql string, args ...any) error { return nil }
func (m *queryFuncDB) Query(ctx context.Context, sql string, args ...any) (Rows, error) {
	return m.queryFunc(ctx, sql, args...)
}
func (m *queryFuncDB) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return &mockRow{history: true}
}
func (m *queryFuncDB) Begin(ctx context.Context) (Tx, error) { return &mockTx{}, nil }
func (m *queryFuncDB) AcquireLock(ctx context.Context) error { return nil }
func (m *queryFuncDB) ReleaseLock(ctx context.Context)       {}
func (m *queryFuncDB) Close()                                {}
