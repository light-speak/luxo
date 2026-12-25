package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	pgdialect "github.com/light-speak/luxo/pkg/lux/dialect/pg"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/pg/migrate"
)

const migrationVerifySuccess = "Tables, columns, primary keys, unique constraints and declared indexes match origin, with no pending migrations"

func TestMigrateVerifyDeclaredKeysAndIndexes(t *testing.T) {
	db, schema := newMigrateVerifyKeysFixture(t)
	writeCoverageFile(t, "origin/account.luxo", `model Account @noTime @index(fields: [region, label]) {
		id: Int @id @auto
		email: String? @unique
		region: String @index
		label: String @search @varchar(40)
		rank: Int @brin
	}
	model Ledger @noTime {
		id: Int @id @unique
	}`)
	cmd := newMigrationCLICommand(t)
	if err := runMigrateDiff(cmd, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 1)
	t.Setenv("PGOPTIONS", "-c search_path="+schema+" -c default_transaction_read_only=on")
	assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1, migrationVerifySuccess)
	t.Run("quoted_catalog", func(t *testing.T) {
		t.Setenv("PGOPTIONS", os.Getenv("PGOPTIONS")+" -c quote_all_identifiers=on")
		assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1, migrationVerifySuccess)
	})
	t.Run("lost_email_protection", func(t *testing.T) {
		const insert = "INSERT INTO accounts(email, region, label, rank) VALUES ('a@example.test', 'a', 'Same', 3)"
		migrationVerifyExec(t, db, insert)
		_, err := pg.Exec(t.Context(), db, insert)
		if cause, ok := errors.AsType[*pgconn.PgError](err); !ok || cause.Code != "23505" {
			t.Fatalf("duplicate email should violate the unique constraint: %v", err)
		}
		migrationVerifyExec(t, db, "ALTER TABLE accounts DROP CONSTRAINT accounts_email_key; DROP INDEX idx_accounts_region")
		assertMigrationCLIVerifyDrift(t, cmd, "missing unique constraint: accounts.accounts_email_key", "missing index: accounts.idx_accounts_region")
		migrationVerifyExec(t, db, insert)
		assertMigrationCLIHistory(t, db, 1)
		migrationVerifyExec(t, db, "DELETE FROM accounts; ALTER TABLE accounts ADD CONSTRAINT accounts_email_key UNIQUE(email); CREATE INDEX idx_accounts_region ON accounts(region)")
	})
	migrationVerifyExec(t, db, `INSERT INTO accounts(email, region, label, rank) VALUES (NULL, 'a', 'First', 1), (NULL, 'a', 'Second', 2);
		CREATE INDEX dba_accounts_covering ON accounts(label) INCLUDE (email) WHERE email IS NOT NULL;
		ALTER TABLE accounts RENAME CONSTRAINT accounts_pkey TO dba_accounts_pk;`)
	assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1)
	for _, sample := range migrateVerifyKeyChanges {
		t.Run(sample.name, func(t *testing.T) {
			migrationVerifyExec(t, db, sample.change)
			assertMigrationCLIVerifyDrift(t, cmd, sample.want)
			assertMigrationCLIHistory(t, db, 1)
			migrationVerifyExec(t, db, sample.restore)
			assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1)
		})
	}
	t.Run("custom_search_function", func(t *testing.T) {
		migrationVerifyExec(t, db, `DROP INDEX idx_accounts_label_search;
			CREATE FUNCTION to_tsvector(regconfig, varchar) RETURNS tsvector IMMUTABLE LANGUAGE sql AS $$ SELECT ''::tsvector $$;
			CREATE INDEX idx_accounts_label_search ON accounts USING gin(to_tsvector('simple', label));`)
		assertMigrationCLIVerifyDrift(t, cmd, "index definition: accounts.idx_accounts_label_search")
		migrationVerifyExec(t, db, `DROP INDEX idx_accounts_label_search;
			DROP FUNCTION to_tsvector(regconfig, varchar);
			CREATE INDEX idx_accounts_label_search ON accounts USING gin(to_tsvector('simple', label));`)
		assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1)
	})
	t.Run("invalid_index", func(t *testing.T) {
		migrationVerifyExec(t, db, "DROP INDEX idx_accounts_region")
		if _, err := pg.Exec(t.Context(), db, "CREATE UNIQUE INDEX CONCURRENTLY idx_accounts_region ON accounts(region)"); err == nil {
			t.Fatal("expected duplicate values to leave an invalid index")
		}
		assertMigrationCLIVerifyDrift(t, cmd, "invalid index: accounts.idx_accounts_region")
		assertMigrationCLIHistory(t, db, 1)
	})
}

func TestMigrateVerifySearchAndLongIdentifiers(t *testing.T) {
	db, schema := newMigrateVerifyKeysFixture(t)
	model, field, unicodeField := strings.Repeat("界", 20)+"AA", strings.Repeat("b", 63), strings.Repeat("界", 21)
	writeCoverageFile(t, "origin/keys.luxo", fmt.Sprintf(`model APIEntry @noTime @index(fields: [User, DisplayName]) {
		id: Int @id
		User: String @search @varchar(40)
		DisplayName: String @index
	}
	model %s @noTime @index(fields: [%s, %s]) {
		id: Int @id
		%s: String @unique @search
		%s: String @index
	}`, model, field, unicodeField, field, unicodeField))
	cmd := newMigrationCLICommand(t)
	if err := runMigrateDiff(cmd, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 1)
	table := strings.ToLower(model) + "s"
	assertMigrateVerifyLongNames(t, db, table, field, unicodeField)
	migrationVerifyExec(t, db, `DROP INDEX idx_api_entrys_display_name;
		CREATE INDEX idx_api_entrys_display_name ON api_entrys(display_name ASC NULLS LAST);
		CREATE INDEX "DBA Search" ON api_entrys USING gin(to_tsvector('english', "user"));
		CREATE INDEX "DBA Extra" ON api_entrys(display_name) WHERE display_name <> '';`)
	t.Setenv("PGOPTIONS", "-c search_path="+schema+" -c default_transaction_read_only=on")
	assertMigrationCLICommand(t, db, cmd, runMigrateVerify, nil, 1, migrationVerifySuccess)
	migrationVerifyExec(t, db, `ALTER TABLE api_entrys RENAME COLUMN "user" TO "User";`)
	assertMigrationCLIVerifyDrift(t, cmd, "missing column: api_entrys.user", "unexpected column: api_entrys.User", "index definition: api_entrys.idx_api_entrys_user_search")
	migrationVerifyExec(t, db, `ALTER TABLE api_entrys RENAME COLUMN "User" TO "user"; DROP INDEX idx_api_entrys_user_search, idx_api_entrys_display_name;`)
	assertMigrateVerifySortedDrifts(t, func() (string, error) {
		return captureCLIResponse(t, func() error { return runMigrateVerify(cmd, nil) })
	})
	writeCoverageFile(t, "origin/too_long.luxo", "model Excess @noTime { id: Int @id "+strings.Repeat("界", 22)+": String @search }")
	before := addProjectSnapshot(t)
	if err := runMigrateDiff(cmd, nil); err == nil || !strings.Contains(err.Error(), "1..63 bytes") {
		t.Fatalf("migration accepted an oversized physical column: %v", err)
	}
	if err := runMigrateVerify(cmd, nil); err == nil || !strings.Contains(err.Error(), "1..63 bytes") {
		t.Fatalf("verify accepted an oversized physical column: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func assertMigrateVerifyLongNames(t *testing.T, db *pg.DB, table, field, unicodeField string) {
	t.Helper()
	dialect := pgdialect.Dialect{}
	names := []string{
		dialect.UniqueConstraintName(table, field),
		dialect.GeneratedIdentifier("idx_" + table + "_" + field + "_search"),
		dialect.GeneratedIdentifier("idx_" + table + "_" + unicodeField),
		dialect.GeneratedIdentifier("idx_" + table + "_" + field + "_" + unicodeField),
	}
	count, err := pg.QueryScalar[int64](t.Context(), db, `SELECT count(*) FROM pg_catalog.pg_index i
		JOIN pg_catalog.pg_class t ON t.oid = i.indrelid
		JOIN pg_catalog.pg_class x ON x.oid = i.indexrelid
		WHERE t.relnamespace = current_schema()::regnamespace AND t.relname::text = $1 AND x.relname::text = ANY($2)
		AND octet_length(t.relname::text) = 63 AND octet_length(x.relname::text) BETWEEN 62 AND 63`, table, names)
	if err != nil || count != int64(len(names)) {
		t.Fatalf("generated identifiers were truncated or missing: count=%d want=%v error=%v", count, names, err)
	}
}

func assertMigrateVerifySortedDrifts(t *testing.T, verify func() (string, error)) {
	t.Helper()
	const first = "missing index: api_entrys.idx_api_entrys_display_name"
	const second = "missing index: api_entrys.idx_api_entrys_user_search"
	var previous string
	for range 3 {
		output, err := verify()
		firstAt, secondAt := strings.Index(output, first), strings.Index(output, second)
		if err == nil || err.Error() != "2 drift(s) found" || firstAt < 0 || secondAt <= firstAt || previous != "" && previous != output {
			t.Fatalf("unexpected drift order or scope: %q, %v", output, err)
		}
		previous = output
	}
}

var migrateVerifyKeyChanges = []struct{ name, change, restore, want string }{
	{"missing_primary_key", "ALTER TABLE accounts DROP CONSTRAINT dba_accounts_pk",
		"ALTER TABLE accounts ADD CONSTRAINT dba_accounts_pk PRIMARY KEY (id)", "missing primary key: accounts (id)"},
	{"different_primary_key", "ALTER TABLE accounts DROP CONSTRAINT dba_accounts_pk, ADD CONSTRAINT dba_accounts_pk PRIMARY KEY (rank)",
		"ALTER TABLE accounts DROP CONSTRAINT dba_accounts_pk, ADD CONSTRAINT dba_accounts_pk PRIMARY KEY (id)", "primary key definition: accounts"},
	{"missing_unique_constraint", "ALTER TABLE accounts DROP CONSTRAINT accounts_email_key; CREATE UNIQUE INDEX accounts_email_key ON accounts(email)",
		"DROP INDEX accounts_email_key; ALTER TABLE accounts ADD CONSTRAINT accounts_email_key UNIQUE (email)", "missing unique constraint: accounts.accounts_email_key"},
	{"different_unique_constraint", "ALTER TABLE accounts DROP CONSTRAINT accounts_email_key, ADD CONSTRAINT accounts_email_key UNIQUE (rank)",
		"ALTER TABLE accounts DROP CONSTRAINT accounts_email_key, ADD CONSTRAINT accounts_email_key UNIQUE (email)", "unique constraint definition: accounts.accounts_email_key"},
	{"deferrable_unique_constraint", "ALTER TABLE accounts DROP CONSTRAINT accounts_email_key, ADD CONSTRAINT accounts_email_key UNIQUE (email) DEFERRABLE",
		"ALTER TABLE accounts DROP CONSTRAINT accounts_email_key, ADD CONSTRAINT accounts_email_key UNIQUE (email)", "unique constraint definition: accounts.accounts_email_key"},
	{"nulls_not_distinct", "UPDATE accounts SET email = rank::text; ALTER TABLE accounts DROP CONSTRAINT accounts_email_key, ADD CONSTRAINT accounts_email_key UNIQUE NULLS NOT DISTINCT (email)",
		"ALTER TABLE accounts DROP CONSTRAINT accounts_email_key, ADD CONSTRAINT accounts_email_key UNIQUE (email); UPDATE accounts SET email = NULL", "unique constraint definition: accounts.accounts_email_key"},
	{"missing_index", "DROP INDEX idx_accounts_region", "CREATE INDEX idx_accounts_region ON accounts(region)", "missing index: accounts.idx_accounts_region"},
	{"index_on_another_table", "DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON ledgers(id)",
		"DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region)", "missing index: accounts.idx_accounts_region"},
	{"column_order", "DROP INDEX idx_accounts_region_label; CREATE INDEX idx_accounts_region_label ON accounts(label, region)",
		"DROP INDEX idx_accounts_region_label; CREATE INDEX idx_accounts_region_label ON accounts(region, label)", "index definition: accounts.idx_accounts_region_label"},
	{"unique_index", "DROP INDEX idx_accounts_region_label; CREATE UNIQUE INDEX idx_accounts_region_label ON accounts(region, label)",
		"DROP INDEX idx_accounts_region_label; CREATE INDEX idx_accounts_region_label ON accounts(region, label)", "index definition: accounts.idx_accounts_region_label"},
	{"constraint_backing_index", "DROP INDEX idx_accounts_region_label; ALTER TABLE accounts ADD CONSTRAINT idx_accounts_region_label UNIQUE (region, label)",
		"ALTER TABLE accounts DROP CONSTRAINT idx_accounts_region_label; CREATE INDEX idx_accounts_region_label ON accounts(region, label)", "index definition: accounts.idx_accounts_region_label"},
	{"partial_index", "DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region) WHERE rank > 0",
		"DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region)", "index definition: accounts.idx_accounts_region"},
	{"expression_index", "DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(lower(region))",
		"DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region)", "index definition: accounts.idx_accounts_region"},
	{"index_key_order", "DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region DESC)",
		"DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region)", "index definition: accounts.idx_accounts_region"},
	{"index_included_column", "DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region) INCLUDE (rank)",
		"DROP INDEX idx_accounts_region; CREATE INDEX idx_accounts_region ON accounts(region)", "index definition: accounts.idx_accounts_region"},
	{"index_method", "DROP INDEX idx_accounts_rank_brin; CREATE INDEX idx_accounts_rank_brin ON accounts(rank)",
		"DROP INDEX idx_accounts_rank_brin; CREATE INDEX idx_accounts_rank_brin ON accounts USING brin(rank)", "index definition: accounts.idx_accounts_rank_brin"},
	{"search_config", "DROP INDEX idx_accounts_label_search; CREATE INDEX idx_accounts_label_search ON accounts USING gin(to_tsvector('english', label))",
		"DROP INDEX idx_accounts_label_search; CREATE INDEX idx_accounts_label_search ON accounts USING gin(to_tsvector('simple', label))", "index definition: accounts.idx_accounts_label_search"},
}

func newMigrateVerifyKeysFixture(t *testing.T) (*pg.DB, string) {
	t.Helper()
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	u, err := url.Parse(connection)
	if err != nil || u.User == nil {
		t.Fatal("invalid test database URL")
	}
	enterCacheGenerationScratch(t)
	password, _ := u.User.Password()
	for key, value := range map[string]string{"DATABASE_HOST": u.Hostname(), "DATABASE_PORT": u.Port(), "DATABASE_USER": u.User.Username(), "DATABASE_PASSWORD": password, "DATABASE_PREFIX": strings.TrimPrefix(u.Path, "/"), "DATABASE_SSL": u.Query().Get("sslmode"), "DATABASE_DRIVER": "pg"} {
		t.Setenv(key, value)
	}
	admin, err := pg.NewDB(t.Context(), connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "luxo_verify_" + strings.ToLower(rand.Text())
	migrationVerifyExec(t, admin, "CREATE SCHEMA "+schema)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pg.Exec(ctx, admin, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("PGOPTIONS", "-c search_path="+schema)
	db, err := pg.NewDB(t.Context(), migrate.BuildDatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, schema
}

func migrationVerifyExec(t *testing.T, db *pg.DB, sql string) {
	t.Helper()
	if _, err := pg.Exec(t.Context(), db, sql); err != nil {
		t.Fatal(err)
	}
}
