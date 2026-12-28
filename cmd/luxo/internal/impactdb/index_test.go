package impactdb

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lux/dialect/pg"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

const probeSource = `
enum Progress { WAITING DONE }
interface Assigned { ownerID: Int }
model WorkItem : Assigned @soft {
    id: Int @id
    status: Progress @index
    aliases: [String]
    comments: [Comment] @by(id -> itemId)
    val commentCount: Int get @count(comments)
}
model Comment @noTime {
    id: Int @id
    itemId: Int
    status: String
}`

func checked(t testing.TB, source string) *semantic.Result {
	t.Helper()
	return checkedFiles(t, parseModelFile(t, "origin/tasks/probe.luxo", source))
}

func parseModelFile(t testing.TB, path, source string) *ast.File {
	t.Helper()
	tokens, errors := lexer.New(source, path).Tokenize()
	if len(errors) != 0 {
		t.Fatal(errors)
	}
	file, errs := parser.New(tokens).Parse(path)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	return file
}

func checkedFiles(t testing.TB, files ...*ast.File) *semantic.Result {
	t.Helper()
	result := semantic.AnalyzeModules(files)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	return result
}

func generatedMigration(t testing.TB, result *semantic.Result) string {
	t.Helper()
	dialect := pg.Dialect{}
	state, err := codegen.ComputeState(result, codegen.CollectEnumsFromResult(result), dialect)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := codegen.Diff(&codegen.SchemaState{}, state, nil)
	if err != nil {
		t.Fatal(err)
	}
	up, down, err := codegen.GenerateMigrationSQL(ops, state, dialect)
	if err != nil {
		t.Fatal(err)
	}
	return "-- ====== UP ======\n" + up + "\n-- ====== DOWN ======\n" + down
}

func TestCurrentStorageAndGeneratedMigration(t *testing.T) {
	result := checked(t, probeSource)
	size := len(result.Files[0].Models[0].Fields)
	path := "migrations/001_initial.sql"
	sql := generatedMigration(t, result)
	index := New(result, map[string]string{path: sql})
	if len(result.Files[0].Models[0].Fields) != size {
		t.Fatal("index changed the source model")
	}
	for _, pair := range [][2]string{
		{"ownerID", "owner_id"},
		{"aliases", "aliases"},
		{"status", "status"},
		{"createdAt", "created_at"},
		{"updatedAt", "updated_at"},
		{"deletedAt", "deleted_at"},
	} {
		got, exists := index.Lookup("tasks", "WorkItem", pair[0])
		if !exists || got.Table != "work_items" || got.Column != pair[1] || len(got.Unknown) != 0 {
			t.Fatalf("Lookup(%q) = %+v, %t", pair[0], got, exists)
		}
		want := []Site{
			{File: path, Line: sqlLine(t, sql, `  "`+pair[1]+`" `, "work_items"), Direction: "up"},
		}
		if pair[0] == "status" {
			want = append(want, Site{File: path, Line: sqlLine(t, sql, `CREATE INDEX "idx_work_items_status"`, ""), Direction: "up"})
		}
		want = append(want, Site{File: path, Line: sqlLine(t, sql, `DROP TABLE IF EXISTS "work_items"`, ""), Direction: "down"})
		if !slices.Equal(got.Migrations, want) {
			t.Fatalf("Lookup(%q) = %+v, want migration sites %+v", pair[0], got, want)
		}
	}
	for _, key := range [][3]string{
		{"tasks", "WorkItem", "comments"}, {"tasks", "WorkItem", "commentCount"},
		{"tasks", "Comment", "createdAt"}, {"tasks", "Comment", "deletedAt"},
		{"wrong", "WorkItem", "status"}, {"tasks", "WorkItem", "missing"}, {"tasks", "Missing", "id"},
	} {
		if got, exists := index.Lookup(key[0], key[1], key[2]); exists {
			t.Fatalf("non-stored field %v = %+v", key, got)
		}
	}
}

func sqlLine(t *testing.T, sql, prefix, table string) int {
	t.Helper()
	matches := table == ""
	for i, line := range strings.Split(sql, "\n") {
		if strings.HasPrefix(line, "CREATE TABLE ") && table != "" {
			matches = strings.HasPrefix(line, `CREATE TABLE "`+table+`" `)
		}
		if matches && strings.HasPrefix(line, prefix) {
			return i + 1
		}
	}
	t.Fatalf("could not locate %q in %s", prefix, sql)
	return 0
}

func TestMigrationEvidenceUsesSQLTokensAndModule(t *testing.T) {
	index := New(checked(t, probeSource), map[string]string{
		"migrations/03_manual.sql": "-- ====== UP ======\r\nDO $tag$BEGIN\nALTER TABLE work_items ADD COLUMN status TEXT;\nEND$tag$;\r\nALTER TABLE archive.work_items ADD COLUMN status TEXT;",
		"migrations/02_changes.sql": `-- ====== UP ======
-- ALTER TABLE work_items ALTER COLUMN status SET DEFAULT 'ignored';
/* Ignore /* CREATE TABLE work_items (status TEXT); */ this too. */
ALTER TABLE comments ADD COLUMN status TEXT;
ALTER TABLE Work_Items ALTER COLUMN status SET DEFAULT E'fake ALTER TABLE Work_Items ADD status;\'';
ALTER TABLE "work_items" ADD COLUMN note TEXT DEFAULT $$ALTER TABLE work_items ADD COLUMN status TEXT$$;
ALTER TABLE "work_items" DROP COLUMN old_status, ADD COLUMN amount DECIMAL(10, 2);
ALTER TABLE "work_items" RENAME COLUMN status TO prior_status;
ALTER TABLE "work_items" RENAME COLUMN prior_status TO status;
CREATE INDEX idx_status ON work_items USING gin(to_tsvector('status', status));
CREATE INDEX idx_note ON work_items USING gin(to_tsvector('status', note));
ALTER TABLE work_items ADD CONSTRAINT work_items_status_key UNIQUE (status);
-- ====== DOWN ======
ALTER TABLE work_items DROP COLUMN status;
`,
		"migrations/04_unrelated_rename.sql":   migrationUpHeader + "ALTER TABLE archive_items RENAME COLUMN status TO old_status;",
		"migrations/other/05_wrong_module.sql": "ALTER TABLE work_items ADD COLUMN status TEXT;",
		"migrations/tasks/06_local.sql":        "ALTER TABLE work_items ADD COLUMN status TEXT;",
		"origin/04_ignored.sql":                "ALTER TABLE work_items ADD COLUMN status TEXT;",
	})
	value, ok := index.Lookup("tasks", "WorkItem", "status")
	if !ok {
		t.Fatal("status column mapping missing")
	}
	want := []Site{
		{"migrations/02_changes.sql", 5, "up"},
		{"migrations/02_changes.sql", 8, "up"},
		{"migrations/02_changes.sql", 9, "up"},
		{"migrations/02_changes.sql", 10, "up"},
		{"migrations/02_changes.sql", 12, "up"},
		{"migrations/02_changes.sql", 14, "down"},
	}
	if !reflect.DeepEqual(value.Migrations, want) {
		t.Fatalf("migration sites = %+v, want %+v", value.Migrations, want)
	}
	if want := ([]Site{{"migrations/tasks/06_local.sql", 1, ""}}); !slices.Equal(value.ModuleReferences, want) {
		t.Fatalf("module references = %+v, want %+v", value.ModuleReferences, want)
	}
	for _, location := range []string{"migrations/03_manual.sql:2", "migrations/03_manual.sql:5"} {
		if !strings.Contains(strings.Join(value.Unknown, "\n"), location) {
			t.Fatalf("unknown SQL at %s missing from %v", location, value.Unknown)
		}
	}
}

func TestMissingEvidenceAndJSON(t *testing.T) {
	result := checked(t, probeSource)
	column, ok := New(result, nil).Lookup("tasks", "WorkItem", "status")
	if !ok || column.Column != "status" || len(column.Migrations) != 0 || len(column.Unknown) == 0 {
		t.Fatalf("missing evidence = %+v, %t", column, ok)
	}
	encoded, err := json.Marshal(column)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(encoded), `{"table":"work_items","column":"status","unknown":`) {
		t.Fatalf("column JSON = %s", encoded)
	}
	if _, exists := New(nil, nil).Lookup("tasks", "WorkItem", "status"); exists {
		t.Fatal("indexed a missing semantic result")
	}
	result.Errors = []semantic.Error{{Message: "fixture semantic failure"}}
	column, ok = New(result, nil).Lookup("tasks", "WorkItem", "status")
	if !ok || column.Column != "" || len(column.Unknown) == 0 {
		t.Fatalf("unavailable schema evidence = %+v, %t", column, ok)
	}
}

func TestUnresolvedMigrationShapes(t *testing.T) {
	input := checked(t, probeSource)
	for name, sql := range map[string]string{
		"qualified table":         `CREATE TABLE archive.work_items (status text);`,
		"invalid table":           `; ALTER TABLE 'work_items' ADD COLUMN status text;`,
		"no column type":          `CREATE TABLE work_items (status);`,
		"derived table":           `CREATE TABLE work_items (LIKE other_table INCLUDING DEFAULTS);`,
		"cascade":                 `DROP TABLE work_items CASCADE;`,
		"untracked table removal": `DROP TABLE work_items;`,
		"literal drop column":     `ALTER TABLE work_items DROP COLUMN 'status';`,
		"rename to same column":   `ALTER TABLE work_items RENAME COLUMN status TO status;`,
		"other index":             `DROP INDEX IF EXISTS status;`,
		"no index name":           `CREATE INDEX ON work_items (status);`,
		"qualified index":         `CREATE INDEX idx ON archive.work_items (status);`,
		"index method":            `CREATE INDEX idx ON work_items USING 'gist' (status);`,
		"index expression":        `CREATE INDEX idx ON work_items (lower(status));`,
		"index literal":           `CREATE INDEX idx ON work_items ('status');`,
		"column identity":         `ALTER TABLE work_items ALTER COLUMN status RESTART;`,
		"literal identifier":      `ALTER TABLE work_items ALTER COLUMN 'status' TYPE text;`,
		"no alter target":         `ALTER TABLE;`,
		"no alter actions":        `ALTER TABLE work_items;`,
		"table storage":           `ALTER TABLE work_items SET LOGGED;`,
		"empty part":              `CREATE TABLE work_items (, status text);`,
		"missing array end":       `CREATE TABLE work_items (status text ARRAY[);`,
		"stray array end":         `CREATE TABLE work_items (status ]text);`,
		"incomplete":              `CREATE TABLE "work_items`,
	} {
		t.Run(name, func(t *testing.T) {
			column, ok := New(input, map[string]string{"migrations/001.sql": migrationUpHeader + sql}).Lookup("tasks", "WorkItem", "status")
			if !ok || len(column.Migrations) != 0 || len(column.Unknown) != 2 || !strings.HasPrefix(column.Unknown[0], "migrations/001.sql:2:") {
				t.Fatalf("unexpected evidence for %q: %+v, %t", sql, column, ok)
			}
		})
	}
}

func TestMigrationSectionsAndOpaqueSQL(t *testing.T) {
	const path = "migrations/001.sql"
	sql := `ALTER TABLE work_items ALTER COLUMN status TYPE text;
-- ====== CUSTOM ======
ALTER TABLE work_items ALTER COLUMN status TYPE text;
  -- ====== UP ======
CREATE PROCEDURE migration() LANGUAGE SQL BEGIN ATOMIC
  SELECT 1;
  ALTER TABLE work_items ALTER COLUMN status TYPE text;
END;
ALTER TABLE work_items ALTER COLUMN status TYPE text;
-- ====== DOWN ======
ALTER TABLE work_items ALTER COLUMN status TYPE text; -- ====== UP ======
ALTER TABLE work_items ALTER COLUMN status SET DEFAULT '-- ====== UP ======';
-- ====== MANUAL DOWN ======
ALTER TABLE work_items ALTER COLUMN status TYPE text;
`
	column, ok := New(checked(t, probeSource), map[string]string{path: sql}).Lookup("tasks", "WorkItem", "status")
	want := []Site{{path, 11, "down"}, {path, 12, "down"}}
	if !ok || !slices.Equal(column.Migrations, want) {
		t.Fatalf("evidence = %+v, %t, want sites %+v", column, ok, want)
	}
	if len(column.Unknown) != 5 || !slices.Contains(column.Unknown, "no forward migration statement located for this column") {
		t.Fatalf("unknown sections = %v", column.Unknown)
	}
	// A header-shaped comment inside a literal must not end the UP section.
	raw := migrationUpHeader + `ALTER TABLE work_items ALTER COLUMN status SET DEFAULT $name$
-- ====== UP ======
$name$;`
	column, _ = New(checked(t, probeSource), map[string]string{path: raw}).Lookup("tasks", "WorkItem", "status")
	if want := ([]Site{{path, 2, "up"}}); !slices.Equal(column.Migrations, want) || len(column.Unknown) != 0 {
		t.Fatalf("literal body was treated as a section: %+v", column)
	}
	manual := migrationUpHeader + "ALTER TABLE work_items ALTER COLUMN status TYPE text;\n" +
		"-- ====== MANUAL DOWN ======\nALTER TABLE work_items DROP COLUMN status;"
	column, _ = New(checked(t, probeSource), map[string]string{path: manual}).Lookup("tasks", "WorkItem", "status")
	if want := ([]Site{{path, 2, "up"}}); !slices.Equal(column.Migrations, want) || len(column.Unknown) != 1 ||
		!strings.Contains(column.Unknown[0], path+":3: migration requires manual rollback") {
		t.Fatalf("manual DOWN section: %+v", column)
	}
}

func TestLastMigrationStatementMayOmitSemicolon(t *testing.T) {
	input := checked(t, probeSource)
	const path = "migrations/001.sql"
	const sql = migrationUpHeader + `CREATE TABLE work_items (id bigint, status text);
ALTER TABLE work_items ALTER COLUMN status SET DEFAULT 'queued' -- no semicolon
-- ====== DOWN ======
ALTER TABLE work_items DROP COLUMN status
`
	evidence, ok := New(input, map[string]string{path: sql}).Lookup("tasks", "WorkItem", "status")
	want := []Site{{path, 2, "up"}, {path, 3, "up"}, {path, 5, "down"}}
	if !ok || !slices.Equal(evidence.Migrations, want) || len(evidence.Unknown) != 0 {
		t.Fatalf("migration sites = %+v, %t, want %+v", evidence, ok, want)
	}
}

func TestIncompleteLastMigrationStatementStaysUnknown(t *testing.T) {
	input := checked(t, probeSource)
	for name, sql := range map[string]string{
		"parenthesis": `ALTER TABLE work_items ALTER COLUMN status SET DEFAULT upper('queued'`,
		"literal":     `ALTER TABLE work_items ALTER COLUMN status SET DEFAULT 'queued''`,
		"escape":      `ALTER TABLE work_items ALTER COLUMN status SET DEFAULT E'queued\'`,
		"dollar":      `ALTER TABLE work_items ALTER COLUMN status SET DEFAULT $tag$queued`,
		"quoted name": `ALTER TABLE work_items ALTER COLUMN status TYPE "text""`,
		"block":       `ALTER TABLE work_items ALTER COLUMN status TYPE text /* outer /* inner */`,
	} {
		t.Run(name, func(t *testing.T) {
			const path = "migrations/001.sql"
			evidence, ok := New(input, map[string]string{path: migrationUpHeader + sql}).Lookup("tasks", "WorkItem", "status")
			if !ok || len(evidence.Migrations) != 0 || len(evidence.Unknown) != 2 ||
				!strings.Contains(evidence.Unknown[0], "incomplete migration statement") {
				t.Fatalf("unexpected evidence for %q: %+v, %t", sql, evidence, ok)
			}
		})
	}
}

func TestMigrationWholeTableAndColumnLocations(t *testing.T) {
	const path = "migrations/001.sql"
	sql := strings.Join([]string{
		"-- ====== UP ======",
		`CREATE TABLE "WORK_ITEMS" (status text);`,
		`CREATE TABLE work_items (status text DEFAULT E'row\'s; value', aliases text[], created_at timestamptz);`,
		`CREATE INDEX status_and_aliases ON work_items USING btree (status, aliases);`,
		`CREATE INDEX aliases_stored ON work_items USING brin(aliases);`,
		`ALTER TABLE work_items ADD COLUMN "quoted""status" text, ADD COLUMN note text;`,
		"-- ====== DOWN ======",
		"DROP TABLE IF EXISTS unrelated;",
		"DROP TABLE IF EXISTS work_items;",
	}, "\n")
	index := New(checked(t, probeSource), map[string]string{path: sql})
	for _, sample := range []struct {
		field string
		want  []Site
	}{
		{"status", []Site{{path, 3, "up"}, {path, 4, "up"}, {path, 9, "down"}}},
		{"aliases", []Site{{path, 3, "up"}, {path, 4, "up"}, {path, 5, "up"}, {path, 9, "down"}}},
		{"createdAt", []Site{{path, 3, "up"}, {path, 9, "down"}}},
	} {
		value, ok := index.Lookup("tasks", "WorkItem", sample.field)
		if !ok || len(value.Unknown) != 0 || !slices.Equal(value.Migrations, sample.want) {
			t.Errorf("Lookup(%q) = %+v, %t, want %+v", sample.field, value, ok, sample.want)
		}
	}
}

func BenchmarkIndex(b *testing.B) {
	input := checked(b, probeSource)
	sql := generatedMigration(b, input)
	files := make(map[string]string, 32)
	for number := range 32 {
		files[fmt.Sprintf("migrations/%03d.sql", number)] = sql
	}
	b.Run("build", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = New(input, files)
		}
	})
	index := New(input, files)
	b.Run("lookup", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = index.Lookup("tasks", "WorkItem", "status")
		}
	})
}

func TestMigrationColumnIdentityAcrossRenameAndReuse(t *testing.T) {
	result := checked(t, `model WorkItem @noTime { id: Int @id status: String archivedStatus: String }`)
	const initial = "migrations/001_initial.sql"
	const rename = "migrations/002_rename.sql"
	const finish = "migrations/003_finish.sql"
	const reuse = "migrations/004_reuse.sql"
	index := New(result, map[string]string{
		initial: "-- ====== UP ======\nCREATE TABLE work_items (status text, id bigint);\n" +
			"-- ====== DOWN ======\nDROP TABLE IF EXISTS work_items;",
		rename: "-- ====== UP ======\nALTER TABLE work_items RENAME COLUMN status TO prior_status;\n" +
			"-- ====== DOWN ======\nALTER TABLE work_items RENAME COLUMN prior_status TO status;",
		finish: "-- ====== UP ======\nALTER TABLE work_items RENAME COLUMN prior_status TO archived_status;\n" +
			"-- ====== DOWN ======\nALTER TABLE work_items RENAME COLUMN archived_status TO prior_status;\n" +
			"ALTER TABLE work_items ALTER COLUMN prior_status TYPE text;",
		reuse: "-- ====== UP ======\nALTER TABLE work_items ADD COLUMN status text;\n" +
			"-- ====== DOWN ======\nALTER TABLE work_items DROP COLUMN status;",
	})
	for _, sample := range []struct {
		field string
		want  []Site
	}{
		{"status", []Site{{reuse, 2, "up"}, {reuse, 4, "down"}}},
		{"archivedStatus", []Site{{initial, 2, "up"}, {initial, 4, "down"}, {rename, 2, "up"}, {rename, 4, "down"},
			{finish, 2, "up"}, {finish, 4, "down"}, {finish, 5, "down"}}},
	} {
		value, ok := index.Lookup("tasks", "WorkItem", sample.field)
		if !ok || len(value.Unknown) != 0 || !slices.Equal(value.Migrations, sample.want) {
			t.Errorf("Lookup(%q) = %+v, %t, want migration sites %+v", sample.field, value, ok, sample.want)
		}
	}
}

func TestMigrationGeneratedSearchIndexWithQualifiedFunctions(t *testing.T) {
	result := checked(t, `model Article @noTime { id: Int @id title: String @search }`)
	const automatic = "migrations/001_initial.sql"
	const forms = "migrations/002_index_forms.sql"
	sql := generatedMigration(t, result)
	index := New(result, map[string]string{
		automatic: sql,
		forms: migrationUpHeader + `CREATE INDEX idx_old ON articles USING gin(to_tsvector('simple', title));
CREATE INDEX idx_cast ON articles USING gin(pg_catalog.to_tsvector('pg_catalog.simple'::pg_catalog.regconfig, title));
CREATE INDEX idx_other ON articles USING gin(custom.to_tsvector('simple', title));
CREATE INDEX idx_expression ON articles USING gin(pg_catalog.to_tsvector('simple', coalesce(title, '')));
CREATE INDEX idx_config_expr ON articles USING gin(pg_catalog.to_tsvector(language_config, title));
CREATE INDEX idx_custom_cast ON articles USING gin(pg_catalog.to_tsvector('simple'::custom.regconfig, title));
`,
	})
	value, ok := index.Lookup("tasks", "Article", "title")
	want := []Site{
		{automatic, sqlLine(t, sql, `  "title" `, "articles"), "up"},
		{automatic, sqlLine(t, sql, `CREATE INDEX "idx_articles_title_search"`, ""), "up"},
		{automatic, sqlLine(t, sql, `DROP TABLE IF EXISTS "articles"`, ""), "down"},
		{forms, 2, "up"}, {forms, 3, "up"},
	}
	if !ok || !slices.Equal(value.Migrations, want) {
		t.Errorf("search index sites = %+v, %t, want %+v", value, ok, want)
	}
	if len(value.Unknown) != 4 {
		t.Fatalf("unknown expressions = %v", value.Unknown)
	}
	for i, unknown := range value.Unknown {
		if !strings.HasPrefix(unknown, fmt.Sprintf("%s:%d:", forms, i+4)) {
			t.Errorf("unknown expression = %q, missing line %d", unknown, i+4)
		}
	}
}

func TestMigrationRollbackEvidenceDoesNotReplaceForwardHistory(t *testing.T) {
	result := checked(t, `model WorkItem @noTime { id: Int @id status: String }`)
	const change = "migrations/002_remove.sql"
	const missingForward = "no forward migration statement located for this column"
	for _, sample := range []struct {
		name, up, down string
		want           []Site
		unknown        string
	}{
		{"drop column",
			"ALTER TABLE work_items DROP COLUMN status;",
			"ALTER TABLE work_items ADD COLUMN status text;",
			[]Site{{change, 4, "down"}}, missingForward},
		{"drop table",
			"DROP TABLE work_items;",
			"CREATE TABLE work_items (status text, id bigint);",
			[]Site{{change, 4, "down"}}, missingForward},
		{"rename to a new identity and reconstruct",
			"ALTER TABLE work_items RENAME COLUMN status TO archived_status;",
			"ALTER TABLE work_items DROP COLUMN archived_status;\n" +
				"ALTER TABLE work_items ADD COLUMN restored_status text;\n" +
				"ALTER TABLE work_items RENAME COLUMN restored_status TO status;",
			[]Site{{change, 6, "down"}}, missingForward},
		{"rename back to the original identity",
			"ALTER TABLE work_items RENAME COLUMN status TO archived_status;",
			"ALTER TABLE work_items RENAME COLUMN archived_status TO status;",
			nil, "no migration statement located for this column"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			index := New(result, map[string]string{
				"migrations/001_initial.sql": migrationUpHeader + "CREATE TABLE work_items (status text, id bigint);",
				change:                       migrationUpHeader + sample.up + "\n-- ====== DOWN ======\n" + sample.down,
			})
			column, ok := index.Lookup("tasks", "WorkItem", "status")
			if !ok || !slices.Equal(column.Migrations, sample.want) {
				t.Fatalf("migration evidence = %+v, %t, want %+v", column, ok, sample.want)
			}
			if !slices.Equal(column.Unknown, []string{sample.unknown}) {
				t.Errorf("migration unknowns = %q, want %q", column.Unknown, sample.unknown)
			}
		})
	}
}

func TestMigrationNewColumnDoesNotInheritDroppedColumnEvidence(t *testing.T) {
	result := checked(t, `model WorkItem @noTime { id: Int @id status: String }`)
	index := New(result, map[string]string{
		"migrations/001_initial.sql": migrationUpHeader + "CREATE TABLE work_items (status text, id bigint);",
		"migrations/002_drop.sql": "-- ====== UP ======\nALTER TABLE work_items DROP COLUMN status;\n" +
			"-- ====== DOWN ======\nALTER TABLE work_items ADD COLUMN status text;",
		"migrations/003_add.sql": migrationUpHeader + "ALTER TABLE work_items ADD COLUMN status text;",
	})
	value, ok := index.Lookup("tasks", "WorkItem", "status")
	want := []Site{{"migrations/003_add.sql", 2, "up"}}
	if !ok || len(value.Unknown) != 0 || !slices.Equal(value.Migrations, want) {
		t.Fatalf("Lookup(status) = %+v, %t, want %+v", value, ok, want)
	}
}

const migrationUpHeader = "-- ====== UP ======\n"

func TestDefaultRunnerMigrationEvidenceUsesNumericFileOrder(t *testing.T) {
	result := checked(t, `model WorkItem @noTime { id: Int @id status: String }`)
	const replacement = "migrations/10_restore.sql"
	index := New(result, map[string]string{
		"migrations/001_initial.sql": migrationUpHeader + "CREATE TABLE work_items (status text, id bigint);",
		"migrations/2_remove.sql":    migrationUpHeader + "ALTER TABLE work_items DROP COLUMN status;",
		replacement:                  migrationUpHeader + "ALTER TABLE work_items ADD COLUMN status text;",
	})
	value, ok := index.Lookup("tasks", "WorkItem", "status")
	want := []Site{{replacement, 2, "up"}}
	if !ok || len(value.Unknown) != 0 || !slices.Equal(value.Migrations, want) {
		t.Fatalf("Lookup(status) = %+v, %t, want only the replacement at %+v", value, ok, want)
	}
}

func TestDefaultRunnerMigrationEvidenceUsesFirstUpSection(t *testing.T) {
	result := checked(t, `model WorkItem @noTime { id: Int @id status: String }`)
	const initial = "migrations/001_initial.sql"
	const change = "migrations/002_change.sql"
	const drop = "ALTER TABLE work_items DROP COLUMN status;"
	for _, sample := range []struct {
		name, sql string
		validUp   bool
	}{
		{"no UP section", drop, false},
		{"only DOWN", "-- ====== DOWN ======\n" + drop, false},
		{"second UP is outside the forward section", migrationUpHeader +
			"ALTER TABLE work_items ALTER COLUMN status SET DEFAULT 'queued';\n" + migrationUpHeader + drop, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			index := New(result, map[string]string{
				initial: migrationUpHeader + "CREATE TABLE work_items (status text, id bigint);",
				change:  sample.sql,
			})
			value, ok := index.Lookup("tasks", "WorkItem", "status")
			want := []Site{{initial, 2, "up"}}
			if sample.validUp {
				want = append(want, Site{change, 2, "up"})
			} else if !strings.Contains(strings.Join(value.Unknown, "\n"), change) {
				t.Errorf("missing unresolved migration at %s: %+v", change, value)
			}
			if !ok || !slices.Equal(value.Migrations, want) {
				t.Fatalf("Lookup(status) = %+v, %t, want %+v", value, ok, want)
			}
		})
	}
}

func TestDefaultRunnerMigrationEvidenceKeepsModuleSQLReferencesSeparate(t *testing.T) {
	result := checkedFiles(t,
		parseModelFile(t, "origin/tasks/model.luxo", `model WorkItem @noTime { id: Int @id status: String }`),
		parseModelFile(t, "origin/billing/model.luxo", `model Receipt @noTime { id: Int @id status: String }`),
	)
	const root = "migrations/001_initial.sql"
	const tasks = "migrations/tasks/002_local.sql"
	const billing = "migrations/billing/002_local.sql"
	index := New(result, map[string]string{
		root: migrationUpHeader + "CREATE TABLE work_items (id bigint, status text);\n" +
			"CREATE TABLE receipts (id bigint, status text);",
		tasks: migrationUpHeader + "ALTER TABLE work_items DROP COLUMN status;\n" +
			"ALTER TABLE receipts DROP COLUMN status;\n" +
			"ALTER TABLE work_items RENAME COLUMN legacy_status TO status;\n" +
			"DROP TABLE work_items;",
		billing: migrationUpHeader + "ALTER TABLE receipts DROP COLUMN status;\n" +
			"ALTER TABLE work_items DROP COLUMN status;",
	})
	for _, sample := range []struct {
		module, model, local, other string
		line                        int
		locations                   []int
	}{
		{"tasks", "WorkItem", tasks, billing, 2, []int{2, 4, 5}},
		{"billing", "Receipt", billing, tasks, 3, []int{2}},
	} {
		value, ok := index.Lookup(sample.module, sample.model, "status")
		want := []Site{{root, sample.line, "up"}}
		if !ok || !slices.Equal(value.Migrations, want) {
			t.Errorf("%s default runner sources = %+v, %t, want %+v", sample.model, value.Migrations, ok, want)
		}
		var refs []Site
		for _, line := range sample.locations {
			refs = append(refs, Site{sample.local, line, "up"})
		}
		if !slices.Equal(value.ModuleReferences, refs) {
			t.Errorf("%s module locations = %+v, want %+v", sample.model, value.ModuleReferences, refs)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), sample.local) || strings.Contains(string(encoded), sample.other) {
			t.Errorf("%s module references = %s, want only its own %s", sample.model, encoded, sample.local)
		}
	}
}

func TestMigrationRenameCollisionRetainsUnknownWithoutMovingIdentity(t *testing.T) {
	result := checked(t, `model WorkItem @noTime { id: Int @id status: String archivedStatus: String }`)
	const path = "migrations/001.sql"
	index := New(result, map[string]string{path: migrationUpHeader + `CREATE TABLE work_items (status text, archived_status text, id bigint);
ALTER TABLE work_items RENAME COLUMN status TO archived_status;
`})
	for _, field := range []string{"status", "archivedStatus"} {
		value, ok := index.Lookup("tasks", "WorkItem", field)
		want := []Site{{path, 2, "up"}}
		if !ok || !slices.Equal(value.Migrations, want) || len(value.Unknown) != 1 ||
			!strings.HasPrefix(value.Unknown[0], path+":3:") {
			t.Errorf("Lookup(%q) = %+v, %t, want %+v and unresolved rename", field, value, ok, want)
		}
	}
}
