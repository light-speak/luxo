package pg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/light-speak/luxo/internal/testutil"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// testDB uses an explicitly configured test database when available and falls
// back to an isolated PostgreSQL container for local development.
func testDB(t testing.TB) *DB {
	t.Helper()
	ctx := context.Background()
	if connString := os.Getenv("LUXO_TEST_DATABASE_URL"); connString != "" {
		return externalTestDB(t, ctx, connString)
	}
	return containerTestDB(t, ctx)
}

func containerTestDB(t testing.TB, ctx context.Context) *DB {
	t.Helper()
	container, err := postgres.Run(ctx, testutil.PostgresImage(),
		postgres.WithDatabase("luxo_test"),
		postgres.WithUsername("test"),
		postgres.WithPassword("test"),
		postgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}

	connStr, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("get connection string: %v", err)
	}
	return connectedTestDB(t, ctx, connStr, nil)
}

func externalTestDB(t testing.TB, ctx context.Context, connString string) *DB {
	t.Helper()
	admin, err := pgx.Connect(ctx, connString)
	if err != nil {
		t.Fatalf("connect to external test database: %v", err)
	}
	schemaName := "luxo_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	schemaIdentifier := pgx.Identifier{schemaName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schemaIdentifier); err != nil {
		admin.Close(ctx)
		t.Fatalf("create isolated test schema: %v", err)
	}

	parsed, err := url.Parse(connString)
	if err != nil {
		admin.Exec(ctx, "DROP SCHEMA "+schemaIdentifier+" CASCADE")
		admin.Close(ctx)
		t.Fatalf("parse external test database URL: %v", err)
	}
	query := parsed.Query()
	query.Set("search_path", schemaName)
	parsed.RawQuery = query.Encode()
	return connectedTestDB(t, ctx, parsed.String(), func(cleanupCtx context.Context) {
		if _, err := admin.Exec(cleanupCtx, "DROP SCHEMA "+schemaIdentifier+" CASCADE"); err != nil {
			t.Errorf("drop isolated test schema: %v", err)
		}
		admin.Close(cleanupCtx)
	})
}

func connectedTestDB(t testing.TB, ctx context.Context, connString string, cleanup func(context.Context)) *DB {
	t.Helper()
	db, err := NewDB(ctx, connString)
	if err != nil {
		if cleanup != nil {
			cleanup(ctx)
		}
		t.Fatalf("connect to database: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		if cleanup != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cleanup(cleanupCtx)
		}
	})

	// Create test table
	_, execErr := db.pool.Exec(ctx, `
		CREATE TABLE users (
			id UUID PRIMARY KEY,
			name TEXT NOT NULL,
			email TEXT NOT NULL UNIQUE,
			age INT NOT NULL DEFAULT 0,
			score NUMERIC,
			active BOOLEAN NOT NULL DEFAULT true,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)
	`)
	if execErr != nil {
		t.Fatalf("create table: %v", execErr)
	}

	return db
}

// scanUser is a test scanner for the users table.
func scanUser(rows Rows) (*testUser, error) {
	var u testUser
	fds := rows.FieldDescriptions()
	dests := make([]any, len(fds))
	for i, fd := range fds {
		switch string(fd.Name) {
		case "id":
			dests[i] = &u.ID
		case "name":
			dests[i] = &u.Name
		case "email":
			dests[i] = &u.Email
		case "age":
			dests[i] = &u.Age
		case "score":
			dests[i] = &u.Score
		case "active":
			dests[i] = &u.Active
		case "created_at":
			dests[i] = &u.CreatedAt
		case "updated_at":
			dests[i] = &u.UpdatedAt
		default:
			dests[i] = new(any)
		}
	}
	return &u, rows.Scan(dests...)
}

type testUser struct {
	ID        uuid.UUID
	Name      string
	Email     string
	Age       int64
	Score     *float64
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

func TestNewDBAndClose(t *testing.T) {
	db := testDB(t)
	if db.Pool() == nil {
		t.Fatal("pool should not be nil")
	}
}

func TestNewDBPreservesURIQuerySpaces(t *testing.T) {
	query := url.Values{
		"sslmode":          {"disable"},
		"application_name": {"backup worker+blue"},
		"search_path":      {`"Tenant ""blue""",public`},
	}
	dsn := &url.URL{
		Scheme: "postgresql", User: url.UserPassword("user+test", "password+test"),
		Host: "127.0.0.1:5432", Path: "/shared+db", RawQuery: query.Encode(),
	}
	db, err := NewDBWithConfig(t.Context(), dsn.String(), lux.DBConfig{Pool: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	config := db.Pool().Config().ConnConfig
	for _, name := range []string{"application_name", "search_path"} {
		if got, want := config.RuntimeParams[name], query.Get(name); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	if config.User != "user+test" || config.Password != "password+test" || config.Database != "shared+db" {
		t.Fatal("URI query handling changed credentials or the database name")
	}
}

func TestNewDBIgnoresURIFragment(t *testing.T) {
	for _, tc := range []struct{ name, dsn, want string }{
		{"query spaces", "postgresql://test@127.0.0.1:5432/test?application_name=backup+worker%2Bblue&sslmode=disable#run", "backup worker+blue"},
		{"escaped hash", "postgres://test@127.0.0.1:5432/test?application_name=backup%23blue&sslmode=disable#run", "backup#blue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewDBWithConfig(t.Context(), tc.dsn, lux.DBConfig{Pool: 1})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(db.Close)
			if got := db.Pool().Config().ConnConfig.RuntimeParams["application_name"]; got != tc.want {
				t.Fatalf("application_name = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewDBFromPool(t *testing.T) {
	db := testDB(t)
	db2 := NewDBFromPool(db.Pool())
	if db2.Pool() == nil {
		t.Fatal("pool should not be nil")
	}
}

func TestNewDBInvalidConnStr(t *testing.T) {
	ctx := context.Background()
	// Completely invalid connection string format triggers parse error.
	_, err := NewDB(ctx, "not-a-valid-url://:::")
	if err == nil {
		t.Fatal("expected error for invalid connection string")
	}
}

func TestNewDBInvalidPoolSize(t *testing.T) {
	db, err := NewDBWithConfig(t.Context(), "postgres://localhost/unused", lux.DBConfig{Pool: 0})
	if db != nil {
		db.Close()
		t.Fatal("invalid pool size produced a database")
	}
	if err == nil || !strings.Contains(err.Error(), "pg: connect to database") {
		t.Fatalf("pool construction failure not propagated: %v", err)
	}
}

func TestNewDBRejectsPoolConfigNarrowing(t *testing.T) {
	for _, tc := range []struct {
		name string
		pool int
		idle int
	}{
		{"wrapped-positive-pool", 1<<32 + 1, 0},
		{"negative-pool-wraps-positive", -(1 << 32) + 1, 0},
		{"wrapped-zero-idle", 20, 1 << 32},
		{"negative-idle", 20, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewDBWithConfig(t.Context(), "postgres://localhost/unused", lux.DBConfig{
				Pool: tc.pool, Idle: tc.idle,
			})
			if db != nil {
				db.Close()
				t.Fatal("invalid pool configuration was silently accepted")
			}
			if err == nil {
				t.Fatal("invalid pool configuration did not return an error")
			}
		})
	}
}

func TestQueryRowsError(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	_, err := QueryRows(ctx, db, scanUser, "SELECT * FROM nonexistent_table")
	if err == nil {
		t.Fatal("expected error for nonexistent table")
	}
}

func TestQueryRowPreservesLateServerError(t *testing.T) {
	db := testDB(t)
	scanned := false
	_, err := db.QueryRow(t.Context(), func(rows Rows) (*int64, error) {
		var value, quotient int64
		err := rows.Scan(&value, &quotient)
		scanned = err == nil && value == 1 && quotient == 10
		return &value, err
	}, "SELECT value, 10 / (2 - value) FROM generate_series(1, 2) AS value")
	var pgErr *pgconn.PgError
	if !scanned || !errors.As(err, &pgErr) || pgErr.Code != "22012" {
		t.Fatalf("lost late division-by-zero error: scanned=%t err=%v", scanned, err)
	}
}

func TestQueryRowError(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	_, err := QueryRow(ctx, db, scanUser, "SELECT * FROM nonexistent_table")
	if err == nil {
		t.Fatal("expected error for nonexistent table")
	}
}

func TestExecError(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	_, err := Exec(ctx, db, "DELETE FROM nonexistent_table")
	if err == nil {
		t.Fatal("expected error for nonexistent table")
	}
}

func TestInsertAndQueryRow(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	id := uuid.Must(uuid.NewV7())
	user, err := InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email", "age"},
		[]any{id, "lin", "lin@test.com", int64(25)},
	)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if user.Name != "lin" {
		t.Errorf("name = %q, want lin", user.Name)
	}
	if user.ID != id {
		t.Errorf("id mismatch")
	}
}

func TestQueryRows(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Insert 3 users
	for i, name := range []string{"alice", "bob", "charlie"} {
		_, err := InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), name, name + "@test.com"},
		)
		if err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}

	users, err := QueryRows(ctx, db, scanUser, "SELECT * FROM users ORDER BY name")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("len = %d, want 3", len(users))
	}
	if users[0].Name != "alice" {
		t.Errorf("first = %q, want alice", users[0].Name)
	}
}

func TestQueryRowNotFound(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	user, err := QueryRow(ctx, db, scanUser,
		"SELECT * FROM users WHERE id = $1", uuid.Must(uuid.NewV7()))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if user != nil {
		t.Errorf("expected nil for not found")
	}
}

func TestQueryScalar(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Insert 2 users
	for _, name := range []string{"a", "b"} {
		_, _ = InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), name, name + "@test.com"},
		)
	}

	count, err := QueryScalar[int64](ctx, db, "SELECT COUNT(*) FROM users")
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 2 {
		t.Errorf("count = %d, want 2", count)
	}
}

func TestQueryRaw(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	rows, err := QueryRaw(ctx, db, "SELECT $1::bigint", int64(42))
	if err != nil {
		t.Fatalf("query raw: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("expected one row")
	}
	var value int64
	if err := rows.Scan(&value); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if value != 42 {
		t.Fatalf("value = %d, want 42", value)
	}
}

func TestExec(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	id := uuid.Must(uuid.NewV7())
	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[]any{id, "del", "del@test.com"},
	)

	affected, err := Exec(ctx, db, "DELETE FROM users WHERE id = $1", id)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d, want 1", affected)
	}
}

func TestInsertManyReturning(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	users, err := InsertManyReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[][]any{
			{uuid.Must(uuid.NewV7()), "x", "x@test.com"},
			{uuid.Must(uuid.NewV7()), "y", "y@test.com"},
		},
	)
	if err != nil {
		t.Fatalf("insert many: %v", err)
	}
	if len(users) != 2 {
		t.Errorf("len = %d, want 2", len(users))
	}
}

func TestInsertManyEmpty(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	users, err := InsertManyReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		nil,
	)
	if err != nil {
		t.Fatalf("insert many empty: %v", err)
	}
	if users != nil {
		t.Errorf("expected nil for empty insert")
	}
}

func TestUpdateReturning(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	id := uuid.Must(uuid.NewV7())
	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[]any{id, "old", "old@test.com"},
	)

	updated, err := UpdateReturning(ctx, db, scanUser, "users", id,
		[]lux.SetField{
			{Col: "name", Val: "new"},
			{Col: "email", Val: "new@test.com"},
		},
	)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Name != "new" {
		t.Errorf("name = %q, want new", updated.Name)
	}
}

func TestUpdateReturningAtomicWithoutCache(t *testing.T) {
	db := testDB(t)
	id := uuid.New()
	if _, err := InsertReturning(t.Context(), db, scanUser, "users", []string{"id", "name", "email", "age"}, []any{id, "before", "atomic@test.com", int64(3)}); err != nil {
		t.Fatal(err)
	}
	updated, err := UpdateReturningBy(t.Context(), db, scanUser, "users", "", id, []lux.SetField{
		{Col: "age", Val: int64(4), Atomic: "+"}, {Col: "name", Val: "after"},
	})
	if err != nil || updated == nil || updated.Age != 7 || updated.Name != "after" {
		t.Fatalf("atomic update=%+v error=%v", updated, err)
	}
}

func TestSoftDeleteWithoutCache(t *testing.T) {
	db := testDB(t)
	if _, err := Exec(t.Context(), db, "ALTER TABLE users ADD COLUMN deleted_at TIMESTAMPTZ"); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if _, err := InsertReturning(t.Context(), db, scanUser, "users", []string{"id", "name", "email"}, []any{id, "delete", "delete@test.com"}); err != nil {
		t.Fatal(err)
	}
	q := NewQuery(db, "users", scanUser, []lux.Condition{lux.NewUUIDField("id").Eq(id)})
	for _, want := range []int64{1, 0} {
		if count, err := q.SoftDelete(t.Context()); err != nil || count != want {
			t.Fatalf("soft delete count=%d error=%v; want %d", count, err, want)
		}
	}
	if row, err := q.First(t.Context()); err != nil || row == nil || row.ID != id {
		t.Fatalf("reused query returned row=%v error=%v; want the retained deleted row", row, err)
	}
	if count, err := QueryScalar[int64](t.Context(), db, "SELECT COUNT(*) FROM users WHERE id=$1 AND deleted_at IS NOT NULL", id); err != nil || count != 1 {
		t.Fatalf("retained deleted row count=%d error=%v", count, err)
	}
	if _, err := NewQuery(db, "missing_table", scanUser, nil).SoftDelete(t.Context()); err == nil {
		t.Fatal("soft delete lost database error")
	}
}

func TestQueryGeneric(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Insert a user
	id := uuid.Must(uuid.NewV7())
	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email", "age"},
		[]any{id, "test", "test@test.com", int64(30)},
	)

	// Test Query[T] via NewQuery
	q := NewQuery(db, "users", scanUser, []lux.Condition{
		lux.NewUUIDField("id").Eq(id),
	})

	user, err := q.First(ctx)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if user == nil {
		t.Fatal("expected user, got nil")
	}
	if user.Name != "test" {
		t.Errorf("name = %q", user.Name)
	}
}

func TestQueryAll(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	for _, name := range []string{"a", "b", "c"} {
		_, _ = InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), name, name + "@test.com"},
		)
	}

	q := NewQuery[testUser](db, "users", scanUser, nil).OrderBy("name ASC")
	if first, err := q.First(ctx); err != nil || first == nil || first.Name != "a" {
		t.Fatalf("first = %v, error = %v; want a", first, err)
	}
	users, err := q.All(ctx)
	if err != nil {
		t.Fatalf("all: %v", err)
	}
	if len(users) != 3 {
		t.Errorf("len = %d, want 3", len(users))
	}
}

func TestQuerySelectFields(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[]any{uuid.Must(uuid.NewV7()), "sel", "sel@test.com"},
	)

	// Select only name — should still work (scanner handles partial fields)
	q := NewQuery[testUser](db, "users", scanUser, nil)
	users, err := q.Select("name").All(ctx)
	if err != nil {
		t.Fatalf("select fields: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("len = %d, want 1", len(users))
	}
	if users[0].Name != "sel" {
		t.Errorf("name = %q, want sel", users[0].Name)
	}
}

func TestQueryCountAndExists(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	q := NewQuery[testUser](db, "users", scanUser, nil)
	count, err := q.Count(ctx)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Errorf("count = %d, want 0", count)
	}

	exists, err := q.Exists(ctx)
	if err != nil {
		t.Fatalf("exists: %v", err)
	}
	if exists {
		t.Error("should not exist")
	}
}

func TestQueryLimitOffset(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		_, _ = InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), name, name + "@test.com"},
		)
	}

	q := NewQuery[testUser](db, "users", scanUser, nil)
	users, err := q.OrderBy("name ASC").Limit(2).Offset(1).All(ctx)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(users) != 2 {
		t.Errorf("len = %d, want 2", len(users))
	}
	if users[0].Name != "b" {
		t.Errorf("first = %q, want b", users[0].Name)
	}
}

func TestQueryDelete(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[]any{uuid.Must(uuid.NewV7()), "del", "del@test.com"},
	)

	q := NewQuery[testUser](db, "users", scanUser, []lux.Condition{
		lux.NewStringField("name").Eq("del"),
	})
	affected, err := q.Delete(ctx)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d", affected)
	}
}

func TestQueryUpdate(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[]any{uuid.Must(uuid.NewV7()), "upd", "upd@test.com"},
	)

	q := NewQuery[testUser](db, "users", scanUser, []lux.Condition{
		lux.NewStringField("name").Eq("upd"),
	})
	affected, err := q.Update(ctx, lux.SetField{Col: "name", Val: "updated"})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d", affected)
	}
}

func TestQueryWindowMutations(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	if _, err := Exec(ctx, db, `CREATE TABLE work_items ("ticket no" bigint PRIMARY KEY, state text NOT NULL, deleted_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	seed := func(t *testing.T) *Query[int64] {
		t.Helper()
		if _, err := Exec(t.Context(), db, `TRUNCATE work_items; INSERT INTO work_items VALUES
			(30,'queued',NULL),(20,'queued',NULL),(10,'queued','2000-01-01T00:00:00Z'),(40,'done',NULL)`); err != nil {
			t.Fatal(err)
		}
		return NewQuery[int64](db, "work_items", nil, []lux.Condition{lux.NewStringField("state").Eq("queued")})
	}
	assertKeys := func(t *testing.T, sql string, want []int64) {
		t.Helper()
		keys, err := QueryScalar[[]int64](t.Context(), db, sql)
		if err != nil || !slices.Equal(keys, want) {
			t.Fatalf("keys %v, error %v; want %v", keys, err, want)
		}
	}
	t.Run("hard delete", func(t *testing.T) {
		query := seed(t).OrderBy(`"ticket no" ASC`).Offset(1).Limit(1)
		deleted, err := query.DeleteWindow(t.Context(), "ticket no")
		if err != nil || deleted != 1 {
			t.Fatal(deleted, err)
		}
		assertKeys(t, `SELECT ARRAY(SELECT "ticket no" FROM work_items ORDER BY "ticket no")`, []int64{10, 30, 40})
	})
	t.Run("soft delete windows only live rows", func(t *testing.T) {
		query := seed(t).OrderBy(`"ticket no" ASC`).Limit(1)
		deleted, err := query.SoftDeleteWindow(t.Context(), "ticket no")
		if err != nil || deleted != 1 {
			t.Fatal(deleted, err)
		}
		assertKeys(t, `SELECT ARRAY(SELECT "ticket no" FROM work_items WHERE deleted_at IS NOT NULL ORDER BY "ticket no")`, []int64{10, 20})
	})
	t.Run("offset without limit", func(t *testing.T) {
		query := seed(t).OrderBy(`"ticket no" DESC`).Offset(1)
		updated, err := query.UpdateWindow(t.Context(), "ticket no", lux.SetField{Col: "state", Val: "running"})
		if err != nil || updated != 2 {
			t.Fatal(updated, err)
		}
		assertKeys(t, `SELECT ARRAY(SELECT "ticket no" FROM work_items WHERE state='running' ORDER BY "ticket no")`, []int64{10, 20})
	})
}

func TestQueryWindowMutationRechecksLockedRows(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := Exec(ctx, db, `CREATE TABLE work_queue (job_key bigint PRIMARY KEY, state text NOT NULL);
		INSERT INTO work_queue VALUES (1,'queued'),(2,'queued'),(3,'queued')`); err != nil {
		t.Fatal(err)
	}
	claim := func(tx *DB) error {
		query := NewQuery[int64](tx, "work_queue", nil, []lux.Condition{lux.NewStringField("state").Eq("queued")})
		changed, err := query.OrderBy("job_key ASC").Limit(1).
			UpdateWindow(ctx, "job_key", lux.SetField{Col: "state", Val: "running"})
		if err != nil || changed != 1 {
			return fmt.Errorf("claim changed %d rows: %v", changed, err)
		}
		return nil
	}
	waiter := make(chan int32, 1)
	finished := make(chan error, 1)
	err := db.Tx(ctx, func(first *DB) error {
		if err := claim(first); err != nil {
			return err
		}
		go func() {
			finished <- db.Tx(ctx, func(second *DB) error {
				pid, err := QueryScalar[int32](ctx, second, "SELECT pg_backend_pid()")
				if err != nil {
					return err
				}
				waiter <- pid
				return claim(second)
			})
		}()
		return waitForWindowMutationLock(ctx, db, waiter, finished)
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	keys, err := QueryScalar[[]int64](ctx, db, "SELECT ARRAY(SELECT job_key FROM work_queue WHERE state='running' ORDER BY job_key)")
	if err != nil || !slices.Equal(keys, []int64{1, 2}) {
		t.Fatal("concurrent claims", keys, err)
	}
}

func waitForWindowMutationLock(ctx context.Context, db *DB, waiter <-chan int32, finished <-chan error) error {
	var pid int32
	select {
	case pid = <-waiter:
	case err := <-finished:
		return fmt.Errorf("mutation exited before publishing its backend: %v", err)
	case <-ctx.Done():
		return ctx.Err()
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			blocked, err := QueryScalar[bool](ctx, db, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = $1 AND wait_event_type = 'Lock')", pid)
			if err != nil || blocked {
				return err
			}
		case err := <-finished:
			return fmt.Errorf("mutation completed before the first transaction committed: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestQueryWindowDeletePermissions(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	schema, err := QueryScalar[string](ctx, db, "SELECT current_schema()")
	if err != nil {
		t.Fatal(err)
	}
	schema = pgx.Identifier{schema}.Sanitize()
	rollback := errors.New("roll back temporary role and grants")
	for _, useRLS := range []bool{false, true} {
		name := "column SELECT and DELETE"
		if useRLS {
			name = "DELETE policy independent of UPDATE policy"
		}
		t.Run(name, func(t *testing.T) {
			err := db.Tx(ctx, func(tx *DB) error {
				role := pgx.Identifier{"luxo_window_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
				if _, err := Exec(ctx, tx, `CREATE TABLE delete_queue (id bigint PRIMARY KEY, state text, private text);
					INSERT INTO delete_queue VALUES (1,'hidden','a'),(2,'retained','b'),(3,'queued','c'),(4,'queued','d');
					CREATE ROLE `+role+` NOLOGIN;
					GRANT USAGE ON SCHEMA `+schema+` TO `+role+`;
					GRANT SELECT (id,state), DELETE ON delete_queue TO `+role); err != nil {
					return err
				}
				if useRLS {
					if _, err := Exec(ctx, tx, `GRANT UPDATE (state) ON delete_queue TO `+role+`;
						ALTER TABLE delete_queue ENABLE ROW LEVEL SECURITY;
						CREATE POLICY queue_read ON delete_queue FOR SELECT TO `+role+` USING (state <> 'hidden');
						CREATE POLICY queue_delete ON delete_queue FOR DELETE TO `+role+` USING (state = 'queued');
						CREATE POLICY queue_update ON delete_queue FOR UPDATE TO `+role+` USING (false) WITH CHECK (false)`); err != nil {
						return err
					}
				}
				if _, err := Exec(ctx, tx, "SET LOCAL ROLE "+role); err != nil {
					return err
				}
				query := NewIDQuery[int64](tx, "delete_queue", nil, nil).OrderBy("id ASC").Limit(1)
				expected := []int64{1, 3, 4}
				if useRLS {
					denied, err := NewIDQuery[int64](tx, "delete_queue", nil, nil).OrderBy("id ASC").Limit(1).Delete(ctx)
					if err != nil || denied != 0 {
						return fmt.Errorf("disallowed candidate must not backfill: %d, %v", denied, err)
					}
					expected = []int64{1, 2, 4}
					query.Offset(1)
				} else {
					query.Where(lux.NewStringField("state").Neq("hidden"))
				}
				deleted, err := query.Delete(ctx)
				if err != nil || deleted != 1 {
					return fmt.Errorf("expected one permitted deletion: %d, %v", deleted, err)
				}
				if _, err := Exec(ctx, tx, "RESET ROLE"); err != nil {
					return err
				}
				rows, err := QueryScalar[[]int64](ctx, tx, "SELECT ARRAY(SELECT id FROM delete_queue ORDER BY id)")
				if err != nil || !slices.Equal(rows, expected) {
					return fmt.Errorf("rows %v, error %v; want %v", rows, err, expected)
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatalf("expected the role and table setup to roll back: %v", err)
			}
		})
	}
}

func TestQueryWindowDeleteRechecksCandidate(t *testing.T) {
	db := testDB(t)
	for _, sample := range []struct {
		name, change string
		deleted      int64
		remaining    []int64
	}{
		{"predicate changed", "UPDATE concurrent_delete SET state='done' WHERE id=1", 0, []int64{1, 2}},
		{"sort key changed", "UPDATE concurrent_delete SET rank=3 WHERE id=1", 1, []int64{2}},
		{"row deleted", "DELETE FROM concurrent_delete WHERE id=1", 0, []int64{2}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := Exec(ctx, db, `DROP TABLE IF EXISTS concurrent_delete;
				CREATE TABLE concurrent_delete (id bigint PRIMARY KEY, state text, rank int);
				INSERT INTO concurrent_delete VALUES (1,'queued',1),(2,'queued',2)`); err != nil {
				t.Fatal(err)
			}
			waiter := make(chan int32, 1)
			finished := make(chan error, 1)
			err := db.Tx(ctx, func(first *DB) error {
				if _, err := Exec(ctx, first, sample.change); err != nil {
					return err
				}
				go func() {
					finished <- db.Tx(ctx, func(second *DB) error {
						pid, err := QueryScalar[int32](ctx, second, "SELECT pg_backend_pid()")
						if err != nil {
							return err
						}
						waiter <- pid
						query := NewIDQuery[int64](second, "concurrent_delete", nil, []lux.Condition{lux.NewStringField("state").Eq("queued")})
						count, err := query.OrderBy("rank ASC").Limit(1).Delete(ctx)
						if err != nil || count != sample.deleted {
							return fmt.Errorf("deleted %d, error %v; want %d", count, err, sample.deleted)
						}
						return nil
					})
				}()
				return waitForWindowMutationLock(ctx, db, waiter, finished)
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			remaining, err := QueryScalar[[]int64](ctx, db, "SELECT ARRAY(SELECT id FROM concurrent_delete ORDER BY id)")
			if err != nil || !slices.Equal(remaining, sample.remaining) {
				t.Fatal(remaining, err)
			}
		})
	}
}

func TestQueryIDWindowUsesDeclaredColumn(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	if _, err := Exec(ctx, db, `CREATE TABLE default_key_items (id bigint PRIMARY KEY, state text NOT NULL);
		INSERT INTO default_key_items VALUES (1,'queued'),(2,'queued'),(3,'queued')`); err != nil {
		t.Fatal(err)
	}
	query := NewIDQuery[int64](db, "default_key_items", nil, nil).OrderBy("id ASC").Limit(1).Offset(1)
	changed, err := query.Update(ctx, lux.SetField{Col: "state", Val: "running"})
	if err != nil || changed != 1 {
		t.Fatal(changed, err)
	}
	keys, err := QueryScalar[[]int64](ctx, db, "SELECT ARRAY(SELECT id FROM default_key_items WHERE state = 'running')")
	if err != nil || !slices.Equal(keys, []int64{2}) {
		t.Fatal(keys, err)
	}
}

func TestQueryWindowMutationsRejectInvalidBounds(t *testing.T) {
	ctx := t.Context()
	set := lux.SetField{Col: "state", Val: "running"}
	for _, sample := range []struct {
		name string
		exec func(*Query[int64]) (int64, error)
	}{
		{"raw update without key", func(q *Query[int64]) (int64, error) { return q.Limit(1).Update(ctx, set) }},
		{"raw delete without key", func(q *Query[int64]) (int64, error) { return q.Offset(1).Delete(ctx) }},
		{"raw soft delete without key", func(q *Query[int64]) (int64, error) { return q.Limit(1).SoftDelete(ctx) }},
		{"zero limit", func(q *Query[int64]) (int64, error) { return q.Limit(0).UpdateWindow(ctx, "id", set) }},
		{"negative limit", func(q *Query[int64]) (int64, error) { return q.Limit(-1).DeleteWindow(ctx, "id") }},
		{"negative offset", func(q *Query[int64]) (int64, error) { return q.Offset(-1).SoftDeleteWindow(ctx, "id") }},
	} {
		t.Run(sample.name, func(t *testing.T) {
			query := NewQuery[int64](nil, "work_items", nil, nil)
			if count, err := sample.exec(query); count != 0 || err == nil {
				t.Fatal(count, err)
			}
		})
	}
}

func TestCreateBaseAndUpdateBase(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// CreateBase
	cb := &CreateBase[testUser]{
		Db:    db,
		Table: "users",
		Scan:  scanUser,
	}
	id := uuid.Must(uuid.NewV7())
	var createNameSlot int
	cb.Set("id", id)
	SetCreateSlot(cb, &createNameSlot, "name", "first-name")
	cb.Set("email", "cb@test.com")
	SetCreateSlot(cb, &createNameSlot, "name", "create-base")
	if createNameSlot != 2 || !slices.Equal(cb.Cols, []string{"id", "name", "email"}) {
		t.Fatalf("create slot %d, columns %v", createNameSlot, cb.Cols)
	}

	user, err := cb.Exec(ctx)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if user.Name != "create-base" {
		t.Errorf("name = %q", user.Name)
	}

	// UpdateBase
	ub := &UpdateBase[testUser, uuid.UUID]{
		Db:    db,
		Table: "users",
		ID:    id,
		Scan:  scanUser,
	}
	var updateNameSlot int
	ub.Set("email", "updated@test.com")
	SetUpdateSlot(&ub.Sets, &updateNameSlot, "name", "first-update")
	SetUpdateSlot(&ub.Sets, &updateNameSlot, "name", "update-base")
	if updateNameSlot != 2 || len(ub.Sets) != 2 || ub.Sets[1].Col != "name" {
		t.Fatalf("update slot %d, assignments %v", updateNameSlot, ub.Sets)
	}

	updated, err := ub.Exec(ctx)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Name != "update-base" || updated.Email != "updated@test.com" {
		t.Errorf("name = %q, email = %q", updated.Name, updated.Email)
	}
}

func TestTxCommit(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	err := db.Tx(ctx, func(tx *DB) error {
		_, err := InsertReturning(ctx, tx, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), "tx-user", "tx@test.com"},
		)
		return err
	})
	if err != nil {
		t.Fatalf("tx commit: %v", err)
	}

	// Verify committed
	count, _ := QueryScalar[int64](ctx, db, "SELECT COUNT(*) FROM users WHERE name = 'tx-user'")
	if count != 1 {
		t.Errorf("count = %d, want 1", count)
	}
}

func TestTxRollback(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	testErr := errors.New("rollback me")
	err := db.Tx(ctx, func(tx *DB) error {
		_, _ = InsertReturning(ctx, tx, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), "rollback-user", "rb@test.com"},
		)
		return testErr
	})
	if !errors.Is(err, testErr) {
		t.Fatalf("expected testErr, got %v", err)
	}

	// Verify rolled back
	count, _ := QueryScalar[int64](ctx, db, "SELECT COUNT(*) FROM users WHERE name = 'rollback-user'")
	if count != 0 {
		t.Errorf("count = %d, want 0 (should be rolled back)", count)
	}
}

func TestTxPanicRollback(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	defer func() {
		p := recover()
		if p == nil {
			t.Fatal("expected panic")
		}
		if p != "boom" {
			t.Fatalf("panic = %v, want boom", p)
		}
		// Verify rolled back
		count, _ := QueryScalar[int64](ctx, db, "SELECT COUNT(*) FROM users WHERE name = 'panic-user'")
		if count != 0 {
			t.Errorf("count = %d, want 0 (should be rolled back)", count)
		}
	}()

	_ = db.Tx(ctx, func(tx *DB) error {
		_, _ = InsertReturning(ctx, tx, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), "panic-user", "panic@test.com"},
		)
		panic("boom")
	})
}

func TestTxBeginError(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Close the pool to force Begin to fail
	db.Close()

	err := db.Tx(ctx, func(tx *DB) error {
		return nil
	})
	if err == nil {
		t.Fatal("expected error when pool is closed")
	}
}

func TestTxNestedQuery(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Insert outside tx
	id := uuid.Must(uuid.NewV7())
	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email"},
		[]any{id, "existing", "exist@test.com"},
	)

	err := db.Tx(ctx, func(tx *DB) error {
		// Query inside tx should see existing data
		q := NewQuery(tx, "users", scanUser, []lux.Condition{
			lux.NewUUIDField("id").Eq(id),
		})
		user, err := q.First(ctx)
		if err != nil {
			return err
		}
		if user == nil {
			t.Error("should see existing user in tx")
		}

		// Insert + query within same tx
		newID := uuid.Must(uuid.NewV7())
		_, err = InsertReturning(ctx, tx, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{newID, "in-tx", "intx@test.com"},
		)
		if err != nil {
			return err
		}

		count, err := QueryScalar[int64](ctx, tx, "SELECT COUNT(*) FROM users")
		if err != nil {
			return err
		}
		if count != 2 {
			t.Errorf("count in tx = %d, want 2", count)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx: %v", err)
	}
}

func TestQueryAllWithCount(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	for _, name := range []string{"x", "y", "z"} {
		_, _ = InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email"},
			[]any{uuid.Must(uuid.NewV7()), name, name + "_awc@test.com"},
		)
	}

	q := NewQuery[testUser](db, "users", scanUser, nil)
	results, total, err := q.Limit(2).AllWithCount(ctx)
	if err != nil {
		t.Fatalf("AllWithCount: %v", err)
	}
	if len(results) != 2 {
		t.Errorf("results = %d, want 2", len(results))
	}
	if total < 3 {
		t.Errorf("total = %d, want >= 3", total)
	}
}

// ===== pgxTracer unit tests (pure — no DB required) =====

func TestTraceQueryEndMissingContextKey(t *testing.T) {
	// TraceQueryEnd should return early without panic when the context
	// does not contain the traceStartKey value (type assertion fails, ok=false).
	tr := &pgxTracer{}
	ctx := context.Background() // no traceStartData stored
	// Must not panic.
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
}

func TestTraceQueryStartStoresData(t *testing.T) {
	tr := &pgxTracer{debugSQL: true}
	ctx := context.Background()
	startData := pgx.TraceQueryStartData{
		SQL:  "SELECT 1",
		Args: []any{42},
	}
	ctx2 := tr.TraceQueryStart(ctx, nil, startData)
	sd, ok := ctx2.Value(debugSQLTraceKey{}).(debugSQLTrace)
	if !ok {
		t.Fatal("expected debugSQLTrace to be stored in context")
	}
	if sd.statement != "SELECT ?" {
		t.Errorf("sql = %q, want sanitized SELECT ?", sd.statement)
	}
	if sd.argumentCount != 1 {
		t.Errorf("argument count = %d", sd.argumentCount)
	}
}

func TestQueryGroupBy(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Insert test data
	for _, d := range []struct {
		name, email string
		age         int64
	}{
		{"Alice", "alice@t.com", 25},
		{"Bob", "bob@t.com", 30},
		{"Alice", "alice2@t.com", 35},
	} {
		_, _ = InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email", "age"},
			[]any{uuid.Must(uuid.NewV7()), d.name, d.email, d.age},
		)
	}

	q := NewQuery[testUser](db, "users", scanUser, nil)
	type summary struct {
		Name            string
		Count, TotalAge int64
	}
	results, err := q.GroupBy(ctx, []string{"name"}, []lux.GroupAgg{
		{Col: "name"},
		{Fn: "COUNT", Alias: "cnt"},
		{Fn: "SUM", Col: "age", Alias: "total_age"},
	}, func(rows Rows) (*summary, error) {
		var value summary
		if err := rows.Scan(&value.Name, &value.Count, &value.TotalAge); err != nil {
			return nil, err
		}
		return &value, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) < 2 {
		t.Fatalf("expected at least 2 groups, got %d", len(results))
	}
	for _, r := range results {
		if r.Name == "Alice" {
			if r.Count != 2 || r.TotalAge != 60 {
				t.Errorf("Alice summary = %+v", r)
			}
		}
	}
}

func TestQueryGroupByValueProjection(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	if _, err := Exec(ctx, db, `CREATE TABLE grouped_values(owner_id bigint, state text, points bigint);
		INSERT INTO grouped_values VALUES (1,'open',4),(1,'open',6),(2,'open',3),(3,'closed',8)`); err != nil {
		t.Fatal(err)
	}
	type summary struct {
		Total int64
		Owner int64
		Mean  float64
	}
	columns := []lux.GroupAgg{{Fn: "COUNT", Alias: "total"}, {Col: "owner_id", Alias: "owner"}, {Fn: "AVG", Col: "points", Alias: "mean"}}
	scan := func(rows Rows) (summary, error) {
		var value summary
		err := rows.Scan(&value.Total, &value.Owner, &value.Mean)
		return value, err
	}
	for _, tc := range []struct {
		name   string
		offset int
		state  string
		want   []summary
		having []lux.Condition
	}{
		{"all", 0, "open", []summary{{2, 1, 5}, {1, 2, 3}}, nil},
		{"offset", 1, "open", []summary{{1, 2, 3}}, nil},
		{"empty", 0, "missing", nil, nil},
		{"having before limit", 0, "open", []summary{{1, 2, 3}}, []lux.Condition{lux.NewIntField("COUNT(*)").Eq(1)}},
		{"having empty", 0, "open", nil, []lux.Condition{lux.NewIntField("COUNT(*)").Gt(5)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := NewQuery(db, "grouped_values", scanUser, []lux.Condition{lux.NewStringField("state").Eq(tc.state)}).OrderBy("owner_id").Limit(2).Offset(tc.offset)
			if len(tc.having) != 0 {
				query.Limit(1)
			}
			values, err := query.GroupBy(ctx, []string{"state", "owner_id"}, columns, scan, tc.having...)
			if err != nil || !slices.Equal(values, tc.want) {
				t.Fatalf("projection = %+v, err=%v, want=%+v", values, err, tc.want)
			}
		})
	}
	counts, err := NewQuery(db, "grouped_values", scanUser, nil).OrderBy("owner_id").GroupBy(ctx, []string{"owner_id"}, []lux.GroupAgg{{Fn: "COUNT"}}, func(rows Rows) (int64, error) {
		var count int64
		err := rows.Scan(&count)
		return count, err
	})
	if err != nil || !slices.Equal(counts, []int64{2, 1, 1}) {
		t.Fatalf("unselected keys leaked into count projection: %v, %v", counts, err)
	}
}

func TestQueryGroupByRejectsAggregateOverflow(t *testing.T) {
	db := testDB(t)
	if _, err := Exec(t.Context(), db, `CREATE TABLE grouped_overflow(owner_id bigint, points bigint);
		INSERT INTO grouped_overflow VALUES(1,9223372036854775807),(1,1)`); err != nil {
		t.Fatal(err)
	}
	values, err := NewQuery(db, "grouped_overflow", scanUser, nil).GroupBy(t.Context(), []string{"owner_id"}, []lux.GroupAgg{{Fn: "SUM", Col: "points"}}, func(rows Rows) (int64, error) {
		var value int64
		err := rows.Scan(&value)
		return value, err
	})
	if err == nil || values != nil {
		t.Fatalf("Int64 aggregate overflow accepted: %v, %v", values, err)
	}
	if _, err := db.QueryScalar[int64](t.Context(), "SELECT 1"); err != nil {
		t.Fatalf("scan failure retained connection: %v", err)
	}
}

func TestQuerySumAvgMinMax(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	for _, age := range []int64{10, 20, 30} {
		_, _ = InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email", "age"},
			[]any{uuid.Must(uuid.NewV7()), "u", fmt.Sprintf("u%d@t.com", age), age},
		)
	}

	q := NewQuery[testUser](db, "users", scanUser, nil)

	sum, err := q.Sum(ctx, "age")
	if err != nil {
		t.Fatal(err)
	}
	if sum != 60 {
		t.Errorf("Sum = %d, want 60", sum)
	}

	avg, err := q.Avg(ctx, "age")
	if err != nil {
		t.Fatal(err)
	}
	if avg != 20 {
		t.Errorf("Avg = %g, want 20", avg)
	}

	max, err := q.Max(ctx, "age")
	if err != nil {
		t.Fatal(err)
	}
	if max != 30 {
		t.Errorf("Max = %d, want 30", max)
	}

	min, err := q.Min(ctx, "age")
	if err != nil {
		t.Fatal(err)
	}
	if min != 10 {
		t.Errorf("Min = %d, want 10", min)
	}
}

func TestBuildAggregateBatchSQL(t *testing.T) {
	query, args, err := buildAggregateBatchSQL("tasks",
		[]lux.Condition{lux.NewIntField("project_id").Eq(42)},
		[]lux.AggregateSpec{
			{Function: lux.AggregateCount},
			{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.NewStringField("status").Eq("DONE")}},
			{Function: lux.AggregateSum, Column: "story_points", Conditions: []lux.Condition{lux.NewStringField("status").Neq("CANCELLED")}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT COUNT(*), COUNT(*) FILTER (WHERE status = $2), COALESCE(SUM(story_points) FILTER (WHERE status != $3), 0) FROM tasks WHERE project_id = $1"
	if query != want {
		t.Fatalf("aggregate batch SQL = %q, want %q", query, want)
	}
	if fmt.Sprint(args) != "[42 DONE CANCELLED]" {
		t.Fatalf("aggregate batch args = %v", args)
	}
}

func TestBuildAggregateBatchSQLValidatesPlan(t *testing.T) {
	tests := []struct {
		name string
		spec []lux.AggregateSpec
	}{
		{name: "empty"},
		{name: "invalid function", spec: []lux.AggregateSpec{{Function: lux.AggregateFunction("DROP TABLE")}}},
		{name: "count column", spec: []lux.AggregateSpec{{Function: lux.AggregateCount, Column: "id"}}},
		{name: "missing column", spec: []lux.AggregateSpec{{Function: lux.AggregateSum}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := buildAggregateBatchSQL("tasks", nil, test.spec); err == nil {
				t.Fatal("invalid aggregate plan was accepted")
			}
		})
	}
}

func TestBuildAggregateBatchSQLSkipsNilConditions(t *testing.T) {
	query, args, err := buildAggregateBatchSQL("tasks",
		[]lux.Condition{nil, lux.NewIntField("project_id").Eq(42)},
		[]lux.AggregateSpec{{
			Function:   lux.AggregateCount,
			Conditions: []lux.Condition{nil, lux.NewStringField("status").Eq("DONE"), lux.NewIntField("priority").Gte(4)},
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT COUNT(*) FILTER (WHERE status = $2 AND priority >= $3) FROM tasks WHERE project_id = $1"
	if query != want || fmt.Sprint(args) != "[42 DONE 4]" {
		t.Fatalf("aggregate SQL with nil conditions = %q, %v", query, args)
	}
}

func TestBuildAggregateBatchSQLPreservesPlaceholderOrderAcrossSets(t *testing.T) {
	query, args, err := buildAggregateBatchSQL("tasks",
		[]lux.Condition{nil, lux.NewIntField("project_id").In(1, 2)},
		[]lux.AggregateSpec{
			{Function: lux.AggregateCount},
			{Function: lux.AggregateSum, Column: "quantity", Conditions: []lux.Condition{lux.NewIntField("priority").Between(10, 20)}},
			{Function: lux.AggregateMin, Column: "priority", Conditions: []lux.Condition{nil, nil}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT COUNT(*), COALESCE(SUM(quantity) FILTER (WHERE priority BETWEEN $3 AND $4), 0), COALESCE(MIN(priority), 0) FROM tasks WHERE project_id IN ($1, $2)"
	wantArgs := []any{int64(1), int64(2), int64(10), int64(20)}
	if query != want || !slices.Equal(args, wantArgs) {
		t.Fatalf("aggregate batch = %q, %v", query, args)
	}
}

func TestBuildAggregateBatchSQLPreservesRawFilterBindings(t *testing.T) {
	query, args, err := buildAggregateBatchSQL("tasks",
		[]lux.Condition{lux.NewIntField("project_id").Eq(42)},
		[]lux.AggregateSpec{{
			Function: lux.AggregateMax,
			Column:   "quantity",
			Conditions: []lux.Condition{
				lux.RawCondition("lower_bound <= $1 AND upper_bound >= $1", int64(25)), nil,
				lux.NewStringField("status").Neq("DONE"),
			},
		}},
	)
	want := "SELECT COALESCE(MAX(quantity) FILTER (WHERE (lower_bound <= $2 AND upper_bound >= $2) AND status != $3), 0) FROM tasks WHERE project_id = $1"
	if err != nil || query != want || !slices.Equal(args, []any{int64(42), int64(25), "DONE"}) {
		t.Fatalf("aggregate batch = %q, %v, %v", query, args, err)
	}
}

func TestQueryAggregateBatch(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for _, age := range []int64{10, 20, 30} {
		_, err := InsertReturning(ctx, db, scanUser, "users",
			[]string{"id", "name", "email", "age"},
			[]any{uuid.Must(uuid.NewV7()), "batch", fmt.Sprintf("batch%d@t.com", age), age},
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	values, err := NewQuery[testUser](db, "users", scanUser, []lux.Condition{lux.NewStringField("name").Eq("batch")}).AggregateBatch(ctx,
		lux.AggregateSpec{Function: lux.AggregateCount},
		lux.AggregateSpec{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.NewIntField("age").Gte(20)}},
		lux.AggregateSpec{Function: lux.AggregateSum, Column: "age"},
		lux.AggregateSpec{Function: lux.AggregateMin, Column: "age"},
		lux.AggregateSpec{Function: lux.AggregateMax, Column: "age"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(values) != "[3 2 60 10 30]" {
		t.Fatalf("aggregate batch values = %v", values)
	}
}

func TestQueryAggregateBatchErrors(t *testing.T) {
	ctx := context.Background()
	query := NewQuery[testUser](nil, "users", scanUser, nil)
	if _, err := query.AggregateBatch(ctx); err == nil {
		t.Fatal("empty aggregate batch was accepted")
	}

	db := testDB(t)
	query = NewQuery[testUser](db, "missing_aggregate_table", scanUser, nil)
	if _, err := query.AggregateBatch(ctx, lux.AggregateSpec{Function: lux.AggregateCount}); err == nil {
		t.Fatal("database aggregate error was not returned")
	}
}

func BenchmarkBuildAggregateBatchSQL(b *testing.B) {
	common := []lux.Condition{lux.NewIntField("project_id").Eq(42)}
	specs := []lux.AggregateSpec{
		{Function: lux.AggregateCount},
		{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.NewStringField("status").Eq("DONE")}},
		{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.NewStringField("status").Eq("CANCELLED")}},
		{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.NewStringField("status").Eq("IN_REVIEW")}},
		{Function: lux.AggregateCount, Conditions: []lux.Condition{lux.NewStringField("priority").Eq("CRITICAL"), lux.NewStringField("status").Neq("DONE")}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := buildAggregateBatchSQL("tasks", common, specs); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildSeparateAggregateSQL(b *testing.B) {
	queries := [][]lux.Condition{
		{lux.NewIntField("project_id").Eq(42)},
		{lux.NewIntField("project_id").Eq(42), lux.NewStringField("status").Eq("DONE")},
		{lux.NewIntField("project_id").Eq(42), lux.NewStringField("status").Eq("CANCELLED")},
		{lux.NewIntField("project_id").Eq(42), lux.NewStringField("status").Eq("IN_REVIEW")},
		{lux.NewIntField("project_id").Eq(42), lux.NewStringField("priority").Eq("CRITICAL"), lux.NewStringField("status").Neq("DONE")},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, conditions := range queries {
			lux.BuildCountSQL("tasks", conditions)
		}
	}
}

func TestQueryWhere(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email", "age"},
		[]any{uuid.Must(uuid.NewV7()), "alice", "a@t.com", int64(25)},
	)
	_, _ = InsertReturning(ctx, db, scanUser, "users",
		[]string{"id", "name", "email", "age"},
		[]any{uuid.Must(uuid.NewV7()), "bob", "b@t.com", int64(30)},
	)

	q := NewQuery[testUser](db, "users", scanUser, nil).Where(lux.NewStringField("name").Eq("alice"))
	results, err := q.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Name != "alice" {
		t.Errorf("Where filter failed: got %d results", len(results))
	}
}

func TestRequiredTLSRejectsServerDeclineWithoutStartup(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	observed := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			observed <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		observed <- rejectPostgresTLS(conn)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	db, err := NewDBWithConfig(ctx, "postgres://test:test@"+listener.Addr().String()+"/test?sslmode=require",
		lux.DBConfig{Pool: 1, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Pool().Ping(ctx); err == nil {
		t.Fatal("TLS refusal became a successful connection")
	}
	select {
	case err := <-observed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TLS probe did not finish")
	}
}

func rejectPostgresTLS(conn net.Conn) error {
	expected, err := (&pgproto3.SSLRequest{}).Encode(nil)
	if err != nil {
		return err
	}
	request := make([]byte, len(expected))
	if _, err := io.ReadFull(conn, request); err != nil {
		return err
	}
	if !bytes.Equal(request, expected) {
		return fmt.Errorf("expected SSLRequest, got %x", request)
	}
	if _, err := conn.Write([]byte{'N'}); err != nil {
		return err
	}
	var next [1]byte
	n, err := conn.Read(next[:])
	if n != 0 || !errors.Is(err, io.EOF) {
		return fmt.Errorf("client did not close after TLS refusal: bytes=%d err=%v", n, err)
	}
	return nil
}
