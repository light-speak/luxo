package codegen

import (
	_ "embed"
	"strconv"
	"strings"
	"testing"
)

const encryptedFixture = `
model Secret @crud {
  id: Int @id
  ssn: String @encrypt
  avatar: String
}
model Vault @noTime @crud {
  id: Int @id
  token: String = "example-default" @encrypt @beforeSave { it + "!" }
  note: String? = "default-note" @encrypt
  memo: String?
}
model PrivateRecord @noTime {
  id: Int @id
  pin: String = "server-default" @internal @encrypt
}
fn validateText(value: String): String { if value == "blocked" { throw error.NotFound } return value }
model Validated @noTime {
  id: Int @id
  content: String @encrypt @beforeSave { validateText(it) }
}
fn vaultCreate(id: Int, input: String?, value: String): Vault { return Vault.create(id: id, token: value, note: input) }
fn vaultUpdate(id: Int, input: String?): Int { return Vault.where(id: id).update(note: input) }
fn vaultPatch(value: Vault, input: String): Int { return value.update(token: input) }
fn vaultSave(value: Vault): Vault { return value.save() }
fn vaultBatch(records: [Vault]): [Vault] { return Vault.createMany(records) }
fn validatedBatch(records: [Validated]): [Validated] { return createMany(Validated, records) }
api readProtected(id: Int): Secret @auth(role: "admin") { return Secret.find(id: id) }
`

func TestGeneratedEncryptedPostgres(t *testing.T) {
	result := analyzePermissionFixture(t, encryptedFixture)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	state, err := ComputeState(result, nil, pgDialect())
	if err != nil {
		t.Fatal(err)
	}
	sql, _, err := GenerateMigrationSQL(mustMigrationDiff(t, &SchemaState{Models: map[string]*ModelState{}}, state, nil), state, pgDialect())
	if err != nil {
		t.Fatal(err)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{}}
	for _, model := range result.Files[0].Models {
		fields := map[string]int{}
		for i, field := range model.Fields {
			fields[field.Name] = i + 1
		}
		ids.ModelFields[model.Name] = fields
	}
	if strings.Contains(sql, "example-default") || strings.Contains(sql, "default-note") || strings.Contains(sql, "server-default") {
		t.Error("plaintext default leaked into DDL")
	}
	t.Setenv("LUXO_FIELD_ENCRYPTION_KEY_FILE", "")
	runGeneratedFixture(t, encryptedFixture, encryptedAssertions+"\nconst encryptedSQL = "+strconv.Quote(sql), ids)
}

//go:embed testdata/encryption/contract_test.go
var encryptedAssertions string

func TestEncryptedModulePreflight(t *testing.T) {
	result := analyzePermissionFixture(t, encryptedFixture)
	modules := collectModules(result)
	if len(modules) != 1 || !modules[0].hasFieldEncryption {
		t.Fatal("encrypted module lacks preflight")
	}
	state, err := ComputeState(result, nil, pgDialect())
	if err != nil || !state.Models["Secret"].Columns["ssn"].Encrypted || state.Models["Secret"].Columns["avatar"].Encrypted {
		t.Fatal("incorrect encryption migration metadata", err)
	}
	app, err := GenerateEntryFileChecked(result, "example.org/service")
	if err != nil {
		t.Fatal(err)
	}
	services, err := GenerateModuleEntryFilesChecked(result, "example.org/service")
	if err != nil {
		t.Fatal(err)
	}
	if len(services) < 1 {
		t.Fatal("missing generated service")
	}
	services["embedded"] = app
	for name, source := range services {
		code := string(source)
		start := strings.Index(code, "CheckFieldEncryption()")
		load := strings.Index(code, "env.LoadOptional(")
		migrate := strings.Index(code, "migrate.EnsureDatabase(")
		if load < 0 || start < load || start >= migrate || strings.Count(code, "CheckFieldEncryption()") != 1 {
			t.Errorf("%s: validate key once after dotenv and before opening the database, got %d/%d/%d", name, load, start, migrate)
		}
	}
}

func TestEncryptedColumnMigration(t *testing.T) {
	state := func(name string, c *ColumnState) *SchemaState {
		return &SchemaState{Models: map[string]*ModelState{"Record": {Table: "records", Columns: map[string]*ColumnState{name: c}}}}
	}
	target := &ColumnState{Type: "TEXT", Encrypted: true}
	desired := state("note", target)
	if ops := mustMigrationDiff(t, desired, desired, nil); len(ops) != 0 {
		t.Fatal("unchanged protected column", ops)
	}
	for _, old := range []*ColumnState{{Type: "TEXT"}, {Type: "TEXT", Default: "'previous-literal'"}, {Type: "TEXT", Nullable: true}} {
		legacy := state("note", old)
		ops := mustMigrationDiff(t, legacy, desired, nil)
		if len(ops) != 1 || ops[0].Kind != AlterColumn {
			t.Errorf("missed protection change: %#v", ops)
			continue
		}
		if !strings.Contains(ops[0].Warning, "luxo migrate encrypt") || !strings.Contains(ops[0].Warning, "before") ||
			(old.Nullable && !strings.Contains(ops[0].Warning, "NOT NULL")) {
			t.Errorf("missing adoption or nullability warning: %v", ops[0].Warning)
		}
		up, down, err := GenerateMigrationSQL(ops, desired, pgDialect())
		if err != nil || strings.Count(up, "DROP DEFAULT") != 1 || strings.Contains(up, "previous-literal") || down != "" {
			t.Errorf("unsafe adoption: %q %q %v", up, down, err)
		}
		if ops, err := Diff(desired, legacy, nil); err == nil || ops != nil || !strings.Contains(err.Error(), "@encrypt") {
			t.Error("implicit plaintext downgrade accepted")
		}
	}
	ids := map[string]*FieldIDMap{"Record": {OldByID: map[int]string{7: "note"}, NewByID: map[int]string{7: "memo"}}}
	if ops, err := Diff(desired, state("memo", target), ids); err == nil || ops != nil || !strings.Contains(err.Error(), "@encrypt") {
		t.Error("automatic rename changed authenticated column identity")
	}
	if ops, err := Diff(state("note", &ColumnState{Type: "TEXT"}), state("memo", target), ids); err == nil || ops != nil || !strings.Contains(err.Error(), "@encrypt") {
		t.Error("simultaneous rename and encryption was accepted", err)
	}
}

func TestRejectUnsafeEncryptedColumnSQL(t *testing.T) {
	target := &ColumnState{Type: "TEXT", Encrypted: true}
	desired := &SchemaState{Models: map[string]*ModelState{"Record": {Table: "records", Columns: map[string]*ColumnState{"note": target}}}}
	bad := []DiffOp{
		{Kind: RenameColumn, Table: "records", Column: "memo", OldName: "note", OldColumn: target, NewColumn: target},
		{Kind: AlterColumn, Table: "records", Column: "note", OldColumn: target, NewColumn: &ColumnState{Type: "TEXT"}},
		{Kind: AddColumn, Table: "records", Column: "note", NewColumn: &ColumnState{Type: "TEXT", Encrypted: true, Default: "'default'"}},
	}
	for _, op := range bad {
		if up, down, err := GenerateMigrationSQL([]DiffOp{op}, desired, pgDialect()); err == nil || up != "" || down != "" {
			t.Errorf("unsafe SQL accepted: %v", op.Kind)
		}
	}
}

func TestProtectedColumnsRequireExplicitStorageMigration(t *testing.T) {
	before := &SchemaState{Models: map[string]*ModelState{"Record": {Table: "records", Columns: map[string]*ColumnState{"note": {Type: "TEXT", Encrypted: true}}}}}
	for _, after := range []*SchemaState{{}, {Models: map[string]*ModelState{"Record": {Table: "records", Columns: map[string]*ColumnState{}}}}} {
		if ops, err := Diff(before, after, nil); err == nil || ops != nil || !strings.Contains(err.Error(), "@encrypt") {
			t.Fatalf("forgot encrypted metadata: %v %v", ops, err)
		}
	}
}

func TestPersistedEncryptionPolicy(t *testing.T) {
	plain := &ColumnState{Type: "TEXT"}
	encrypted := &ColumnState{Type: "TEXT", Encrypted: true}
	record := &ModelState{Table: "records", Columns: map[string]*ColumnState{"title": plain}}
	before := &SchemaState{Models: map[string]*ModelState{"Record": record}}
	if before.HasEncryptedColumns() {
		t.Fatal("unprotected schema requires an encryption check")
	}
	record.Columns["note"] = encrypted
	record.Columns["body"] = encrypted
	before.Models["Entry"] = &ModelState{Table: "entries", Columns: map[string]*ColumnState{"text": encrypted}}
	if !before.HasEncryptedColumns() {
		t.Fatal("missed persisted protected columns")
	}
	after := &SchemaState{Models: map[string]*ModelState{"Entry": {Table: "renamed", Columns: map[string]*ColumnState{"text": encrypted}}}}
	for i, field := range []string{"entries.text", "records.body", "records.note"} {
		if err := before.CheckEncryptedColumns(after); err == nil || !strings.HasPrefix(err.Error(), field+" ") {
			t.Fatalf("first invalid field should be %s, got %v", field, err)
		}
		after.Models["Entry"] = before.Models["Entry"]
		if i == 1 {
			after.Models["Record"] = &ModelState{Table: "records", Columns: map[string]*ColumnState{"body": encrypted}}
		}
	}
}

func TestEncryptedBuilderStorageBoundary(t *testing.T) {
	for _, tc := range []struct {
		tag                         string
		create, update, declaration string
	}{
		{"", "CreateBase", "UpdateBase", ""},
		{"@encrypt", "storage", "storage", "storage "},
	} {
		input := analyzePermissionFixture(t, "model Card @noTime { sku: String @id code: String "+tc.tag+" }")
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		var b strings.Builder
		defaultGenerator().generateQueryBuilder(&b, input.Files[0].Models[0], nil)
		if checked := strings.Contains(b.String(), ".ExecChecked(ctx)") && strings.Contains(b.String(), ".ExecChecked(ctx, conditions...)") && strings.Contains(b.String(), "pg.InsertManyCheckedReturning("); checked != (tc.tag != "") {
			t.Fatalf("%q: checked writes=%t", tc.tag, checked)
		}
		for _, want := range []string{
			"CardCreateBuilder{" + tc.create + ": pg.CreateBase[Card]{Db: c.db, Table: \"\\\"cards\\\"\", Scan: scanCard}}",
			"CardUpdateBuilder{" + tc.update + ": pg.UpdateBase[Card, string]{Db: db, Table: table, IDColumn: \"\\\"sku\\\"\", ID: id, Scan: scanCard}}",
			"\t" + tc.declaration + "pg.CreateBase[Card]\n",
			"\t" + tc.declaration + "pg.UpdateBase[Card, string]\n",
		} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("%q missing storage fragment %q", tc.tag, want)
			}
		}
	}
}
