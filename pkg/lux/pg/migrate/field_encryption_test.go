package migrate

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const fixtureEnvelope = "fixture:enc:"

// The PG runner sees only typed converter results. The real authenticated
// encryption and reserved envelope format are exercised separately by the CLI.
type fixtureFieldConverter string

func (f fixtureFieldConverter) seal(binding, value string) string {
	return fixtureEnvelope + string(f) + ":" + binding + ":" + value
}

func (f fixtureFieldConverter) open(binding, stored string) (string, error) {
	if value, ok := strings.CutPrefix(stored, f.seal(binding, "")); ok {
		return value, nil
	}
	return "", errors.New("private converter detail: " + stored)
}

func (f fixtureFieldConverter) convert(binding, stored string, apply bool) (string, bool, error) {
	if strings.HasPrefix(stored, fixtureEnvelope) {
		_, err := f.open(binding, stored)
		return "", false, err
	}
	if apply {
		return f.seal(binding, stored), true, nil
	}
	return "", true, nil
}

func conversionDB(t *testing.T) (*pgx.Conn, *Runner) {
	t.Helper()
	conn := conversionConnection(t, nil)
	db, err := NewPGDB(t.Context(), os.Getenv("LUXO_ENCRYPT_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("could not open conversion runner")
	}
	runner := NewFromDB(db, t.TempDir())
	t.Cleanup(runner.Close)
	return conn, runner
}

func conversionConnection(t *testing.T, tracer pgx.QueryTracer) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("LUXO_ENCRYPT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LUXO_ENCRYPT_TEST_DATABASE_URL is unset")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil || config.Database != "luxo_encrypt_convert" || config.Host != "127.0.0.1" {
		t.Fatal("requires the dedicated conversion test database")
	}
	config.Tracer = tracer
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal("could not open dedicated conversion test database")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func execConversionSQL(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptColumnsValidatesInputBeforeDatabaseAccess(t *testing.T) {
	var runner Runner
	if counts, err := runner.EncryptColumns(t.Context(), nil, nil, false); err != nil || len(counts) != 0 {
		t.Fatalf("no targets: %v %v", counts, err)
	}
	column := EncryptionColumn{Table: "records", Column: "name"}
	if _, err := runner.EncryptColumns(t.Context(), []EncryptionColumn{column}, nil, false); err == nil {
		t.Fatal("accepted a missing key")
	}
	key := fixtureFieldConverter("test")
	for _, columns := range [][]EncryptionColumn{
		{column, {Table: "quoted.invalid", Column: "name"}},
		{column, column},
	} {
		if _, err := runner.EncryptColumns(t.Context(), columns, key.convert, false); err == nil {
			t.Fatalf("accepted invalid physical columns: %+v", columns)
		}
	}
}

func TestEncryptColumnsHandlesMultipleTablesAndUnsupportedDatabase(t *testing.T) {
	input := []EncryptionColumn{{Table: "z", Column: "a"}, {Table: "a", Column: "z"}, {Table: "a", Column: "a"}}
	sorted, err := sortedEncryptionColumns(input)
	if err != nil || sorted[0] != input[2] || sorted[1] != input[1] || sorted[2] != input[0] {
		t.Fatalf("unexpected table lock order: %v %v", sorted, err)
	}
	runner := NewFromDB(&mockDB{}, t.TempDir())
	convert := fixtureFieldConverter("test").convert
	if _, err := runner.EncryptColumns(t.Context(), input, convert, false); err == nil || !strings.Contains(err.Error(), "requires a PostgreSQL migration schema") {
		t.Fatalf("expected an unsupported backend failure: %v", err)
	}
}

func TestEncryptColumnsRedactsLockFailures(t *testing.T) {
	const detail = "postgres://sensitive-lock-diagnostic"
	runner := NewFromDB(&mockDB{lockErr: errors.New(detail)}, t.TempDir())
	columns := []EncryptionColumn{{Table: "vaults", Column: "token"}}
	convert := fixtureFieldConverter("test").convert
	if _, err := runner.EncryptColumns(t.Context(), columns, convert, false); err == nil ||
		!strings.Contains(err.Error(), "could not lock or resolve") || strings.Contains(err.Error(), detail) {
		t.Fatalf("unexpected lock failure: %v", err)
	}
}

func TestEncryptColumnsRejectsInvalidHistoryAndPlan(t *testing.T) {
	const detail = "private-migration-storage-error"
	for _, test := range []struct {
		name string
		meta migrationMetadata
		want string
	}{
		{"attempt", migrationMetadata{attemptExists: true}, "resolve the migration attempt"},
		{"checksums", migrationMetadata{historyExists: true}, "could not verify the migration history"},
		{"plan", migrationMetadata{}, "could not check for pending schema migrations"},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := migrationOperation{
				db:  &mockDB{queryRowVal: &mockRow{scanErr: errors.New(detail)}, queryErr: errors.New(detail)},
				dir: t.TempDir(), metadata: test.meta,
			}
			if test.name == "plan" {
				if err := os.Mkdir(filepath.Join(op.dir, "001_unreadable.sql"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := op.checkEncryptionMigrationHistory(t.Context()); err == nil ||
				!strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), detail) {
				t.Fatalf("unexpected migration history failure: %v", err)
			}
		})
	}
}

func TestEncryptColumnsRejectsLegacyConverterFailures(t *testing.T) {
	const stored = "private-legacy-value"
	for _, test := range []struct {
		name, converted, message string
		err                      error
	}{
		{"seal-failure", "", "could not encrypt", errors.New(stored)},
		{"unchanged", stored, "did not replace", nil},
		{"blank", "", "did not replace", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			convert := func(string, string, bool) (string, bool, error) { return test.converted, true, test.err }
			count := EncryptionCount{Column: EncryptionColumn{Table: "vaults", Column: "token"}}
			var batch fieldEncryptionBatch
			err := classifyEncryptionValue(&count, &batch, convert, "vaults.token", pgtype.Text{String: stored, Valid: true}, pgtype.TID{Valid: true}, true)
			if err == nil || !strings.Contains(err.Error(), test.message) || strings.Contains(err.Error(), stored) || batch.size != 0 {
				t.Fatalf("unexpected converter failure, batch=%d: %v", batch.size, err)
			}
		})
	}
}

type conversionQueryCancellation struct {
	prefix  string
	matched bool
}

func (c *conversionQueryCancellation) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(strings.TrimSpace(data.SQL), c.prefix) {
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		c.matched = true
		return stopped
	}
	return ctx
}

func (*conversionQueryCancellation) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestConvertEncryptedColumnHandlesTransactionCancellation(t *testing.T) {
	conn := conversionConnection(t, nil)
	execConversionSQL(t, conn, `CREATE TABLE conversion_cancel (content text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_cancel`) })
	execConversionSQL(t, conn, `INSERT INTO conversion_cancel VALUES ('legacy-cancel')`)
	columns := []EncryptionColumn{{Table: "conversion_cancel", Column: "content"}}
	convert := fixtureFieldConverter("test").convert
	for _, test := range []struct{ command, message string }{
		{"begin", "could not start"},
		{"SET LOCAL row_security", "could not enforce"},
		{"FETCH FORWARD", "could not read"},
		{"CLOSE luxo_encrypt_cursor", "could not close"},
	} {
		t.Run(test.command, func(t *testing.T) {
			trace := &conversionQueryCancellation{prefix: test.command}
			connection := conversionConnection(t, trace)
			if _, err := runEncryptionTransaction(t.Context(), connection, "public", columns, convert, true); err == nil ||
				!strings.Contains(err.Error(), test.message) || !trace.matched || strings.Contains(err.Error(), "legacy-cancel") {
				t.Fatalf("unexpected transaction cancellation for %q: %v", test.command, err)
			}
		})
	}
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_cancel`, "legacy-cancel")
}

func TestConvertEncryptedColumnReportsCancelledMigrationLock(t *testing.T) {
	_, runner := conversionDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	columns := []EncryptionColumn{{Table: "vaults", Column: "token"}}
	if _, err := runner.EncryptColumns(ctx, columns, fixtureFieldConverter("test").convert, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the context cancellation: %v", err)
	}
}

func TestConvertEncryptedColumnRollsBackFailedCommit(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_commit (id int, content text NOT NULL UNIQUE DEFERRABLE INITIALLY DEFERRED)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_commit`) })
	execConversionSQL(t, conn, `INSERT INTO conversion_commit VALUES (1,'legacy-first'), (2,'legacy-second')`)
	columns := []EncryptionColumn{{Table: "conversion_commit", Column: "content"}}
	convert := func(string, string, bool) (string, bool, error) { return "synthetic-reused-converted-value", true, nil }
	if _, err := runner.EncryptColumns(t.Context(), columns, convert, true); err == nil ||
		!strings.Contains(err.Error(), "could not confirm the field encryption commit") || strings.Contains(err.Error(), "synthetic-reused") {
		t.Fatalf("unexpected commit failure: %v", err)
	}
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_commit WHERE id=1`, "legacy-first")
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_commit WHERE id=2`, "legacy-second")
}

func TestEncryptColumnsRejectsInvalidCursorResults(t *testing.T) {
	conn := conversionConnection(t, nil)
	for _, test := range []struct{ name, selectSQL, message string }{
		{"wrong row type", "SELECT 'not-a-row-id'::text, 'legacy'::text", "could not scan"},
		{"null row id", "SELECT NULL::tid, 'legacy'::text", "could not scan"},
		{"iteration failed", `SELECT '(0,1)'::tid, (1 / value)::text FROM generate_series(0,1) value`, "could not read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := conn.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), `DECLARE luxo_encrypt_cursor NO SCROLL CURSOR FOR `+test.selectSQL); err != nil {
				t.Fatal(err)
			}
			count := EncryptionCount{Column: EncryptionColumn{Table: "vaults", Column: "token"}}
			var batch fieldEncryptionBatch
			found, err := readEncryptionBatch(t.Context(), tx, &count, &batch, fixtureFieldConverter("test").convert, false)
			if err == nil || !strings.Contains(err.Error(), test.message) || found != 0 || batch.size != 0 {
				t.Fatalf("unexpected cursor result: %d batch=%d, %v", found, batch.size, err)
			}
		})
	}
}

func assertConversionValueRetained(t *testing.T, conn *pgx.Conn, query, expected string) {
	t.Helper()
	var stored string
	if err := conn.QueryRow(t.Context(), query).Scan(&stored); err != nil || stored != expected {
		t.Fatal("conversion did not preserve the original stored value")
	}
}

func TestConvertEncryptedColumnRejectsSchemaDriftAndPendingMigrations(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_drift (wrong_type varchar(20), wrong_nullability text NOT NULL, content text)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_drift`) })
	key := fixtureFieldConverter("test")
	for _, column := range []string{"wrong_type", "wrong_nullability", "missing"} {
		columns := []EncryptionColumn{{Table: "conversion_drift", Column: column, Nullable: true}}
		if _, err := runner.EncryptColumns(t.Context(), columns, key.convert, true); err == nil || !strings.Contains(err.Error(), "TEXT column") {
			t.Fatalf("failed to reject schema drift on %s: %v", column, err)
		}
	}
	missingTable := []EncryptionColumn{{Table: "conversion_missing", Column: "content"}}
	if _, err := runner.EncryptColumns(t.Context(), missingTable, key.convert, false); err == nil || !strings.Contains(err.Error(), "could not lock") {
		t.Fatalf("failed to reject missing table: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runner.dir, "999_encrypt_pending.sql"), []byte("-- ====== UP ======\nSELECT 1;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	good := []EncryptionColumn{{Table: "conversion_drift", Column: "content", Nullable: true}}
	if _, err := runner.EncryptColumns(t.Context(), good, key.convert, false); err == nil || !strings.Contains(err.Error(), "pending schema migrations") {
		t.Fatalf("failed to reject a pending schema migration: %v", err)
	}
}

func TestConvertEncryptedColumnPostgreSQL(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_records (id integer PRIMARY KEY, content text)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_records`) })
	key := fixtureFieldConverter("test")
	envelope := key.seal("conversion_records.content", "previous")
	execConversionSQL(t, conn, `INSERT INTO conversion_records SELECT id, 'legacy-' || id FROM generate_series(1, 600) id`)
	execConversionSQL(t, conn, `INSERT INTO conversion_records VALUES (601, ''), (602, NULL), (603, $1)`, envelope)
	columns := []EncryptionColumn{{Table: "conversion_records", Column: "content", Nullable: true}}
	want := EncryptionCount{Column: columns[0], Plaintext: 601, Encrypted: 1, Null: 1}
	preview, err := runner.EncryptColumns(t.Context(), columns, key.convert, false)
	if err != nil || len(preview) != 1 || preview[0] != want {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	var plaintext int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM conversion_records WHERE content NOT LIKE 'fixture:enc:%'`).Scan(&plaintext); err != nil || plaintext != 601 {
		t.Fatalf("preview changed storage: count=%d, err=%v", plaintext, err)
	}
	applied, err := runner.EncryptColumns(t.Context(), columns, key.convert, true)
	if err != nil || len(applied) != 1 || applied[0] != want {
		t.Fatalf("apply: %+v, %v", applied, err)
	}
	checkConvertedRows(t, conn, key, envelope)
	second, err := runner.EncryptColumns(t.Context(), columns, key.convert, true)
	if err != nil || len(second) != 1 || second[0].Plaintext != 0 || second[0].Encrypted != 602 || second[0].Null != 1 {
		t.Fatalf("repeat: %+v, %v", second, err)
	}
	checkConvertedRows(t, conn, key, envelope)
}

func checkConvertedRows(t *testing.T, conn *pgx.Conn, key fixtureFieldConverter, original string) {
	t.Helper()
	var empty, existing string
	var null *string
	if err := conn.QueryRow(t.Context(), `SELECT a.content, b.content, c.content FROM conversion_records a, conversion_records b, conversion_records c WHERE a.id=601 AND b.id=602 AND c.id=603`).Scan(&empty, &null, &existing); err != nil {
		t.Fatal(err)
	}
	if value, err := key.open("conversion_records.content", empty); err != nil || value != "" || null != nil || existing != original {
		t.Fatal("conversion changed empty, NULL, or an authenticated existing value")
	}
	rows, err := conn.Query(t.Context(), `SELECT id, content FROM conversion_records WHERE id <= 600 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id int
		var stored string
		if err := rows.Scan(&id, &stored); err != nil {
			t.Fatal(err)
		}
		if value, err := key.open("conversion_records.content", stored); err != nil || value != "legacy-"+strconv.Itoa(id) {
			t.Fatalf("row %d did not preserve the logical value", id)
		}
		count++
	}
	if err := rows.Err(); err != nil || count != 600 {
		t.Fatalf("verified %d rows: %v", count, err)
	}
}

func TestConvertEncryptedColumnsRollBackOnUnsafeData(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_atomic (early text NOT NULL, later text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_atomic`) })
	key := fixtureFieldConverter("test")
	wrong := fixtureFieldConverter("unrelated").seal("conversion_atomic.later", "test")
	columns := []EncryptionColumn{{Table: "conversion_atomic", Column: "early"}, {Table: "conversion_atomic", Column: "later"}}
	const secretFixture = "fixture-plaintext-must-not-appear-in-error"
	for _, storage := range []string{wrong, fixtureEnvelope + secretFixture} {
		execConversionSQL(t, conn, `TRUNCATE conversion_atomic`)
		execConversionSQL(t, conn, `INSERT INTO conversion_atomic VALUES ($1, $2)`, secretFixture, storage)
		if _, err := runner.EncryptColumns(t.Context(), columns, key.convert, true); err == nil ||
			!strings.Contains(err.Error(), "authenticate") || strings.Contains(err.Error(), secretFixture) || strings.Contains(err.Error(), storage) {
			t.Fatalf("unexpected safe failure: %v", err)
		}
		var early, later string
		if err := conn.QueryRow(t.Context(), `SELECT early, later FROM conversion_atomic`).Scan(&early, &later); err != nil || early != secretFixture || later != storage {
			t.Fatal("failed conversion changed stored data")
		}
	}
	execConversionSQL(t, conn, `ALTER TABLE conversion_atomic ALTER COLUMN later SET DEFAULT 'fixture-plaintext-must-not-appear-in-error'`)
	if _, err := runner.EncryptColumns(t.Context(), columns, key.convert, false); err == nil ||
		!strings.Contains(err.Error(), "DEFAULT") || strings.Contains(err.Error(), secretFixture) {
		t.Fatalf("unexpected default check: %v", err)
	}
}

func TestConvertEncryptedColumnsRedactsPostgreSQLWriteErrors(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_constraint (early text NOT NULL, later text NOT NULL CHECK (later NOT LIKE 'fixture:enc:%'))`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_constraint`) })
	const plaintext = "protected-plaintext-fixture"
	execConversionSQL(t, conn, `INSERT INTO conversion_constraint VALUES ($1, $1)`, plaintext)
	columns := []EncryptionColumn{{Table: "conversion_constraint", Column: "early"}, {Table: "conversion_constraint", Column: "later"}}
	if _, err := runner.EncryptColumns(t.Context(), columns, fixtureFieldConverter("test").convert, true); err == nil ||
		!strings.Contains(err.Error(), "could not safely update") || strings.Contains(err.Error(), plaintext) || strings.Contains(err.Error(), fixtureEnvelope) {
		t.Fatalf("unexpected safe write failure: %v", err)
	}
	var retained bool
	if err := conn.QueryRow(t.Context(), `SELECT early = $1 AND later = $1 FROM conversion_constraint`, plaintext).Scan(&retained); err != nil || !retained {
		t.Fatal("a failed PostgreSQL write partially converted the table")
	}
}

func TestConvertEncryptedColumnRejectsSuppressedWrites(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_suppressed (content text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_suppressed`) })
	execConversionSQL(t, conn, `CREATE FUNCTION conversion_skip_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP TRIGGER IF EXISTS skip_updates ON conversion_suppressed; DROP FUNCTION conversion_skip_update()`)
	})
	execConversionSQL(t, conn, `CREATE TRIGGER skip_updates BEFORE UPDATE ON conversion_suppressed FOR EACH ROW EXECUTE FUNCTION conversion_skip_update()`)
	execConversionSQL(t, conn, `INSERT INTO conversion_suppressed VALUES ('legacy-retained')`)
	columns := []EncryptionColumn{{Table: "conversion_suppressed", Column: "content"}}
	if _, err := runner.EncryptColumns(t.Context(), columns, fixtureFieldConverter("test").convert, true); err == nil ||
		!strings.Contains(err.Error(), "enabled UPDATE trigger") {
		t.Fatalf("a suppressed update should fail conversion: %v", err)
	}
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_suppressed`, "legacy-retained")
}

func TestConvertEncryptedColumnRejectsAfterUpdateRewrite(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_after (id int PRIMARY KEY, content text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_after`) })
	execConversionSQL(t, conn, `CREATE FUNCTION conversion_after_update() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.content LIKE 'fixture:enc:%' THEN
				UPDATE conversion_after SET content = 'rewritten-to-plaintext' WHERE id = NEW.id;
			END IF;
			RETURN NULL;
		END $$`)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP TRIGGER IF EXISTS rewrite_after_update ON conversion_after; DROP FUNCTION conversion_after_update()`)
	})
	execConversionSQL(t, conn, `CREATE TRIGGER rewrite_after_update AFTER UPDATE ON conversion_after FOR EACH ROW EXECUTE FUNCTION conversion_after_update()`)
	execConversionSQL(t, conn, `INSERT INTO conversion_after VALUES (1, 'original-plaintext')`)
	assertConversionRejectedBeforeReading(t, runner, EncryptionColumn{Table: "conversion_after", Column: "content"}, "enabled UPDATE trigger")
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_after`, "original-plaintext")
	execConversionSQL(t, conn, `ALTER TABLE conversion_after DISABLE TRIGGER rewrite_after_update`)
	key := fixtureFieldConverter("test")
	columns := []EncryptionColumn{{Table: "conversion_after", Column: "content"}}
	if counts, err := runner.EncryptColumns(t.Context(), columns, key.convert, true); err != nil ||
		len(counts) != 1 || counts[0].Plaintext != 1 {
		t.Fatalf("disabled trigger blocked conversion: %v %v", counts, err)
	}
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_after`, key.seal("conversion_after.content", "original-plaintext"))
}

func TestConvertEncryptedColumnRejectsUpdateRules(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_rule_effect (content text)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_rule_effect`) })
	execConversionSQL(t, conn, `CREATE TABLE conversion_rule_source (content text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_rule_source`) })
	execConversionSQL(t, conn, `CREATE RULE conversion_update_rule AS ON UPDATE TO conversion_rule_source DO ALSO INSERT INTO conversion_rule_effect VALUES (NEW.content)`)
	assertConversionRejectedBeforeReading(t, runner, EncryptionColumn{Table: "conversion_rule_source", Column: "content"}, "enabled UPDATE rule")
}

func TestConvertEncryptedColumnRejectsForeignKeysThatUseIt(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_fk_parent (content text NOT NULL UNIQUE)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_fk_parent`) })
	execConversionSQL(t, conn, `CREATE TABLE conversion_fk_child (content text NOT NULL REFERENCES conversion_fk_parent(content) ON UPDATE CASCADE, other text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_fk_child`) })
	for _, table := range []string{"conversion_fk_parent", "conversion_fk_child"} {
		assertConversionRejectedBeforeReading(t, runner, EncryptionColumn{Table: table, Column: "content"}, "foreign key")
	}
	execConversionSQL(t, conn, `INSERT INTO conversion_fk_parent VALUES ('key'); INSERT INTO conversion_fk_child VALUES ('key', 'legacy')`)
	columns := []EncryptionColumn{{Table: "conversion_fk_child", Column: "other"}}
	if counts, err := runner.EncryptColumns(t.Context(), columns, fixtureFieldConverter("test").convert, true); err != nil ||
		len(counts) != 1 || counts[0].Plaintext != 1 {
		t.Fatalf("unrelated foreign key blocked conversion: %v %v", counts, err)
	}
	assertConversionValueRetained(t, conn, `SELECT content FROM conversion_fk_child`, "key")
}

func assertConversionRejectedBeforeReading(t *testing.T, runner *Runner, column EncryptionColumn, expected string) {
	t.Helper()
	for _, apply := range []bool{false, true} {
		converted := false
		convert := func(binding, stored string, apply bool) (string, bool, error) {
			converted = true
			return fixtureFieldConverter("test").convert(binding, stored, apply)
		}
		counts, err := runner.EncryptColumns(t.Context(), []EncryptionColumn{column}, convert, apply)
		if err == nil || !strings.Contains(err.Error(), expected) || converted || len(counts) != 0 {
			t.Errorf("unsupported physical write path not rejected before reading, apply=%t: %v %v", apply, counts, err)
		}
	}
}

func TestConvertEncryptedColumnRejectsFilteredRows(t *testing.T) {
	conn, _ := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_rls (content text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_rls`) })
	execConversionSQL(t, conn, `INSERT INTO conversion_rls VALUES ('hidden fixture')`)
	execConversionSQL(t, conn, `ALTER TABLE conversion_rls ENABLE ROW LEVEL SECURITY`)
	connection, err := url.Parse(os.Getenv("LUXO_ENCRYPT_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("could not prepare the dedicated conversion database")
	}
	query := connection.Query()
	query.Set("options", "-c role=pg_read_all_data")
	connection.RawQuery = query.Encode()
	restricted, err := NewPGDB(t.Context(), connection.String())
	if err != nil {
		t.Fatal("could not open the restricted conversion runner")
	}
	t.Cleanup(restricted.Close)
	runner := NewFromDB(restricted, t.TempDir())
	columns := []EncryptionColumn{{Table: "conversion_rls", Column: "content"}}
	if _, err := runner.EncryptColumns(t.Context(), columns, fixtureFieldConverter("test").convert, false); err == nil ||
		!strings.Contains(err.Error(), "could not open a cursor") || strings.Contains(err.Error(), "hidden fixture") {
		t.Fatalf("row-level security must not produce a partial preview: %v", err)
	}
}

func TestConvertEncryptedColumnWaitsForExistingWriter(t *testing.T) {
	conn, runner := conversionDB(t)
	execConversionSQL(t, conn, `CREATE TABLE conversion_lock (content text NOT NULL)`)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP TABLE conversion_lock`) })
	writer, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := writer.Exec(t.Context(), `INSERT INTO conversion_lock VALUES ('writer-before-lock')`); err != nil {
		t.Fatal(err)
	}
	key := fixtureFieldConverter("test")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runner.EncryptColumns(ctx, []EncryptionColumn{{Table: "conversion_lock", Column: "content"}}, key.convert, true)
		done <- err
	}()
	waitForEncryptionTableLock(t, ctx, writer, done)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := conn.QueryRow(ctx, `SELECT content FROM conversion_lock`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if decrypted, err := key.open("conversion_lock.content", stored); err != nil || decrypted != "writer-before-lock" {
		t.Fatal("conversion missed the writer's committed value")
	}
}

func waitForEncryptionTableLock(t *testing.T, ctx context.Context, writer pgx.Tx, done <-chan error) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		err := writer.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_catalog.pg_locks WHERE relation = 'conversion_lock'::regclass
			AND mode = 'ShareRowExclusiveLock' AND NOT granted
		)`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("conversion returned before the writer released its lock: %v", err)
		case <-ctx.Done():
			t.Fatal("conversion did not acquire the table lock")
		case <-tick.C:
		}
	}
}
