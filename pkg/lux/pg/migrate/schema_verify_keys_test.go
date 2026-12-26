package migrate

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux"
	pgdialect "github.com/light-speak/luxo/pkg/lux/dialect/pg"
)

func TestIntegrationVerifySchemaQuotedIdentifiers(t *testing.T) {
	fixture := migrationAuditRunner(t)
	const table, id, search, unique = "Case.Sensitive", "Id", "select", `Mix"ed`
	indexes := []lux.IndexInfo{
		{Name: `Search"Index`, Columns: []string{search}, Kind: lux.SearchIndex},
		{Name: "order", Columns: []string{unique, search}, Kind: lux.CompositeIndex},
		{Name: `Pair"Key`, Columns: []string{search, unique}, Kind: lux.CompositeUnique},
	}
	dialect := pgdialect.Dialect{}
	sql := dialect.CreateTable(table, []lux.ColumnEntry{
		{Name: id, Info: lux.ColumnInfo{Type: "BIGINT", PK: true}},
		{Name: search, Info: lux.ColumnInfo{Type: "VARCHAR(40)", Nullable: true}},
		{Name: unique, Info: lux.ColumnInfo{Type: "TEXT", Unique: true}},
	}, indexes)
	auditExec(t, fixture.db, "DROP TABLE audit_users;"+sql)
	columns := TableColumns{table: {
		id: {Type: "BIGINT"}, search: {Type: "VARCHAR(40)", Nullable: true}, unique: {Type: "TEXT"},
	}}
	keys := map[string]TableKeys{table: {PrimaryKey: id, UniqueColumns: []string{unique}, Indexes: indexes}}
	drifts, err := fixture.VerifySchema(t.Context(), columns, keys)
	if err != nil || len(drifts) != 0 {
		t.Fatalf("quoted identifiers did not match: drifts=%v, error=%v", drifts, err)
	}
	if indexes[2].Kind != lux.CompositeUnique {
		t.Fatal("verification mutated the caller's declaration")
	}
}

func TestVerifySchemaReportsKeyCatalogFailures(t *testing.T) {
	failure := errors.New("key catalog interrupted")
	for _, sample := range []struct {
		name string
		rows Rows
		err  error
	}{
		{name: "query", err: failure},
		{name: "scan", rows: &mockRows{data: [][]any{{"accounts"}}, scanErr: failure}},
		{name: "stream", rows: interruptedMigrationRows{mockRows: &mockRows{}, cause: failure}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			db := &queryFuncDB{queryFunc: func(_ context.Context, statement string, args ...any) (Rows, error) {
				if statement != schemaIndexesSQL {
					return &mockRows{data: [][]any{{"accounts", "id", "bigint", false}}}, nil
				}
				if args[0] != "public" || !slices.Equal(args[1].([]string), []string{"accounts"}) || len(args[2].([]string)) != 0 {
					t.Fatalf("unexpected index query scope: %v", args)
				}
				return sample.rows, sample.err
			}}
			op := migrationOperation{db: db, dir: t.TempDir(), metadata: migrationMetadata{schema: "public"}}
			columns := TableColumns{"accounts": {"id": {Type: "BIGINT"}}}
			keys := map[string]TableKeys{"accounts": {PrimaryKey: "id"}, "elsewhere": {PrimaryKey: "id"}}
			drifts, err := op.verifySchema(t.Context(), columns, keys)
			if drifts != nil || !errors.Is(err, failure) || !strings.Contains(err.Error(), "read PostgreSQL keys and indexes") {
				t.Fatalf("verify ignored key catalog failure: drifts=%v, error=%v", drifts, err)
			}
		})
	}
}

func TestVerifySchemaSkipsMissingTableKeys(t *testing.T) {
	db := &queryFuncDB{queryFunc: func(_ context.Context, sql string, _ ...any) (Rows, error) {
		if sql == schemaIndexesSQL {
			t.Fatal("attempted to read keys for a missing table")
		}
		return &mockRows{}, nil
	}}
	op := migrationOperation{db: db, dir: t.TempDir(), metadata: migrationMetadata{schema: "public"}}
	drifts, err := op.verifySchema(t.Context(), TableColumns{"accounts": nil}, map[string]TableKeys{"accounts": {PrimaryKey: "id"}})
	if err != nil || !slices.Equal(drifts, []string{"missing table: accounts (expected by schema)"}) {
		t.Fatalf("verify missing table: drifts=%v, error=%v", drifts, err)
	}
}

func TestVerifySchemaReportsMultipleKeyDrifts(t *testing.T) {
	const table = "accounts"
	dialect := pgdialect.Dialect{}
	unique := dialect.UniqueConstraintName(table, "email")
	catalog := &mockRows{data: [][]any{
		{table, "accounts_pkey", "accounts_pkey", "p", "PRIMARY KEY (email)", "CREATE UNIQUE INDEX accounts_pkey ON accounts(email)", true, true, true},
		{table, unique, unique, "u", "UNIQUE (email) DEFERRABLE", "CREATE UNIQUE INDEX " + unique + " ON accounts(email)", true, false, true},
		{table, "bad", "", "", "", "CREATE INDEX bad ON accounts(id)", false, true, true},
		{table, "swapped", "", "", "", "CREATE INDEX swapped ON accounts(email, id)", true, true, true},
	}}
	db := &queryFuncDB{queryFunc: func(_ context.Context, sql string, _ ...any) (Rows, error) {
		if sql != schemaIndexesSQL {
			t.Fatalf("unexpected key query %q", sql)
		}
		return catalog, nil
	}}
	keys := TableKeys{PrimaryKey: "id", UniqueColumns: []string{"email"}, Indexes: []lux.IndexInfo{
		{Name: "missing", Columns: []string{"email"}, Kind: lux.BTreeIndex},
		{Name: "bad", Columns: []string{"id"}, Kind: lux.BTreeIndex},
		{Name: "swapped", Columns: []string{"id", "email"}, Kind: lux.CompositeIndex},
	}}
	op := migrationOperation{db: db, metadata: migrationMetadata{schema: "public"}}
	drifts, err := op.verifySchemaKeys(t.Context(), map[string]TableKeys{table: keys}, TableColumns{table: nil})
	if err != nil || !catalog.closed || len(drifts) != 5 {
		t.Fatalf("drifts=%v closed=%t err=%v", drifts, catalog.closed, err)
	}
	for _, prefix := range []string{"primary key definition: accounts ", "unique constraint definition: accounts." + unique + " ", "missing index: accounts.missing ", "invalid index: accounts.bad", "index definition: accounts.swapped "} {
		if !slices.ContainsFunc(drifts, func(s string) bool { return strings.HasPrefix(s, prefix) }) {
			t.Errorf("missing diagnostic %q in %v", prefix, drifts)
		}
	}
}

func TestSchemaSearchIndexDefinition(t *testing.T) {
	const expected = `to_tsvector('simple', "user")`
	for _, sample := range []struct {
		key   string
		match bool
	}{
		{`to_tsvector('simple'::regconfig, "user")`, true},
		{`"to_tsvector"('"simple"'::"regconfig", ("user")::"text")`, true},
		{`to_tsvector(simple, "user")`, false},
		{`pg_catalog.to_tsvector('pg_catalog.simple'::pg_catalog.regconfig, ("user")::pg_catalog.text)`, true},
		{`to_tsvector('simple'::regconfig, "other")`, false},
		{`to_tsvector('public.simple'::regconfig, "user")`, false},
		{`to_tsvector('simple'::regconfig, lower("user"))`, false},
		{`to_tsvector('simple'::regconfig, "user" || 'extra')`, false},
		{`to_tsvector('simple'::text, "user")`, false},
		{`to_tsvector('simple'::regconfig, ("user")::varchar)`, false},
		{`to_tsvector('simple'::regconfig, 'user')`, false},
		{`to_tsvector('simple'::regconfig)`, false},
		{`custom.to_tsvector('simple'::regconfig, "user")`, false},
	} {
		if sameSchemaSearchKeys(expected, sample.key) != sample.match {
			t.Errorf("search key %q match should be %v", sample.key, sample.match)
		}
	}
}

func TestSchemaIndexRejectsInvalidDefinitions(t *testing.T) {
	const definition = `CREATE INDEX idx ON accounts(id)`
	key := schemaKeyDefinition{schemaKey{kind: schemaIndex}, lux.IndexInfo{Kind: lux.BTreeIndex}}
	for _, sample := range []struct{ expected, actual string }{
		{"CREATE INDEX idx ON accounts()", definition},
		{definition, "CREATE INDEX idx ON accounts()"},
	} {
		if key.matches(sample.expected, catalogSchemaIndex{definition: sample.actual, immediate: true}) {
			t.Errorf("accepted malformed index definition: %+v", sample)
		}
	}
}
