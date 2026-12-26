package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// ===== Scenario: First migration — empty DB, create all tables =====

func TestScenarioFirstMigration(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "user.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}, {Name: "serial"}}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "varchar", Args: []*ast.NamedArg{{Value: &ast.Literal{Value: "100"}}}}}},
					{Name: "email", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "unique"}}},
				},
			}},
		}},
	}

	d := pgDialect()
	desired, err := ComputeState(result, nil, d)
	if err != nil {
		t.Fatal(err)
	}
	current := &SchemaState{Models: map[string]*ModelState{}}

	ops := mustMigrationDiff(t, current, desired, nil)
	if len(ops) != 1 || ops[0].Kind != CreateTable {
		t.Fatalf("expected 1 CreateTable, got %d ops", len(ops))
	}

	up, down, migrationSQLFailure1 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure1 != nil {
		t.Fatal(migrationSQLFailure1)
	}

	// UP checks
	checks := []string{"CREATE TABLE \"users\"", "SERIAL", "PRIMARY KEY", "VARCHAR(100)", "UNIQUE", "created_at", "updated_at"}
	for _, c := range checks {
		if !strings.Contains(up, c) {
			t.Errorf("UP missing %q:\n%s", c, up)
		}
	}

	// DOWN checks
	if !strings.Contains(down, "DROP TABLE IF EXISTS \"users\"") {
		t.Errorf("DOWN missing DROP TABLE:\n%s", down)
	}

	// Name
	name := AutoMigrationName(ops)
	if name != "create_users" {
		t.Errorf("name = %q, want create_users", name)
	}
}

// ===== Scenario: Add column to existing table =====

func TestScenarioAddColumn(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"id":   {Type: "SERIAL", PK: true, Serial: true},
			"name": {Type: "TEXT"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"id":     {Type: "SERIAL", PK: true, Serial: true},
			"name":   {Type: "TEXT"},
			"avatar": {Type: "TEXT", Nullable: true},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, down, migrationSQLFailure2 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure2 != nil {
		t.Fatal(migrationSQLFailure2)
	}

	if !strings.Contains(up, "ADD COLUMN \"avatar\" TEXT") {
		t.Errorf("UP missing ADD COLUMN:\n%s", up)
	}
	// Nullable → no NOT NULL
	if strings.Contains(up, "\"avatar\" TEXT NOT NULL") {
		t.Error("nullable column should not have NOT NULL")
	}
	if !strings.Contains(down, "DROP COLUMN \"avatar\"") {
		t.Errorf("DOWN missing DROP COLUMN:\n%s", down)
	}

	name := AutoMigrationName(ops)
	if name != "add_avatar_to_users" {
		t.Errorf("name = %q", name)
	}
}

// ===== Scenario: Drop column (dangerous, commented out) =====

func TestScenarioDropColumn(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"id":        {Type: "SERIAL", PK: true},
			"old_field": {Type: "TEXT"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"id": {Type: "SERIAL", PK: true},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, _, migrationSQLFailure3 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure3 != nil {
		t.Fatal(migrationSQLFailure3)
	}

	// Should be commented out
	if !strings.Contains(up, "-- ALTER TABLE \"users\" DROP COLUMN \"old_field\"") {
		t.Errorf("DROP COLUMN should be commented out:\n%s", up)
	}
}

// ===== Scenario: Change column type =====

func TestScenarioAlterColumnType(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"name": {Type: "VARCHAR(50)"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"name": {Type: "TEXT"},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, down, migrationSQLFailure4 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure4 != nil {
		t.Fatal(migrationSQLFailure4)
	}

	if !strings.Contains(up, "ALTER COLUMN \"name\" TYPE TEXT") {
		t.Errorf("UP missing type change:\n%s", up)
	}
	if !strings.Contains(down, "ALTER COLUMN \"name\" TYPE VARCHAR(50)") {
		t.Errorf("DOWN missing reverse type change:\n%s", down)
	}
}

// ===== Scenario: Change nullable =====

func TestScenarioChangeNullable(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"bio": {Type: "TEXT", Nullable: false},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"bio": {Type: "TEXT", Nullable: true},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, down, migrationSQLFailure5 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure5 != nil {
		t.Fatal(migrationSQLFailure5)
	}

	if !strings.Contains(up, "DROP NOT NULL") {
		t.Errorf("UP should drop NOT NULL:\n%s", up)
	}
	if !strings.Contains(down, "SET NOT NULL") {
		t.Errorf("DOWN should set NOT NULL:\n%s", down)
	}
}

// ===== Scenario: Add unique constraint =====

func TestScenarioAddUnique(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"email": {Type: "TEXT"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"email": {Type: "TEXT", Unique: true},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, down, migrationSQLFailure6 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure6 != nil {
		t.Fatal(migrationSQLFailure6)
	}

	if !strings.Contains(up, "ADD CONSTRAINT \"users_email_key\" UNIQUE") {
		t.Errorf("UP should add unique:\n%s", up)
	}
	if !strings.Contains(down, "DROP CONSTRAINT \"users_email_key\"") {
		t.Errorf("DOWN should drop unique:\n%s", down)
	}
}

// ===== Scenario: Remove unique constraint =====

func TestScenarioRemoveUnique(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"email": {Type: "TEXT", Unique: true},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"email": {Type: "TEXT", Unique: false},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, down, migrationSQLFailure7 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure7 != nil {
		t.Fatal(migrationSQLFailure7)
	}

	if !strings.Contains(up, "DROP CONSTRAINT \"users_email_key\"") {
		t.Errorf("UP should drop unique:\n%s", up)
	}
	if !strings.Contains(down, "ADD CONSTRAINT \"users_email_key\" UNIQUE") {
		t.Errorf("DOWN should add unique:\n%s", down)
	}
}

// ===== Scenario: Add and drop index =====

func TestScenarioIndexChanges(t *testing.T) {
	d := pgDialect()
	columns := map[string]*ColumnState{"name": {Type: "TEXT"}, "email": {Type: "TEXT"}}
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: columns, Indexes: []lux.IndexInfo{{Name: "idx_users_name", Kind: lux.BTreeIndex, Columns: []string{"name"}}}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: columns, Indexes: []lux.IndexInfo{{Name: "idx_users_email", Kind: lux.BTreeIndex, Columns: []string{"email"}}}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, down, migrationSQLFailure8 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure8 != nil {
		t.Fatal(migrationSQLFailure8)
	}

	if !strings.Contains(up, "CREATE INDEX \"idx_users_email\" ON \"users\" (\"email\")") {
		t.Errorf("UP should create index:\n%s", up)
	}
	if !strings.Contains(up, "DROP INDEX IF EXISTS \"idx_users_name\"") {
		t.Errorf("UP should drop old index:\n%s", up)
	}
	if !strings.Contains(down, "DROP INDEX IF EXISTS \"idx_users_email\"") {
		t.Errorf("DOWN should drop new index:\n%s", down)
	}
	if !strings.Contains(down, "CREATE INDEX \"idx_users_name\" ON \"users\" (\"name\")") {
		t.Errorf("DOWN should recreate old index:\n%s", down)
	}
	desired.Models["User"].Columns = map[string]*ColumnState{}
	up, down, err := GenerateMigrationSQL(ops, desired, d)
	if err == nil || !strings.Contains(err.Error(), `missing column "email"`) || up != "" || down != "" {
		t.Fatalf("missing index target must reject the entire migration: %q %q %v", up, down, err)
	}
}

// ===== Scenario: Drop table (dangerous, commented out) =====

func TestScenarioDropTable(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"OldModel": {Table: "old_models", Columns: map[string]*ColumnState{}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{}}

	ops := mustMigrationDiff(t, current, desired, nil)
	up, _, migrationSQLFailure9 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure9 != nil {
		t.Fatal(migrationSQLFailure9)
	}

	if !strings.Contains(up, "-- DROP TABLE IF EXISTS \"old_models\"") {
		t.Errorf("DROP TABLE should be commented out:\n%s", up)
	}
}

// ===== Scenario: Multiple changes at once =====

func TestScenarioMultipleChanges(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"id":   {Type: "SERIAL", PK: true},
			"name": {Type: "VARCHAR(50)"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"id":     {Type: "SERIAL", PK: true},
			"name":   {Type: "TEXT"},                 // changed type
			"avatar": {Type: "TEXT", Nullable: true}, // new column
		}, Indexes: []lux.IndexInfo{{Name: "idx_users_name", Kind: lux.BTreeIndex, Columns: []string{"name"}}}}, // new index
		"Post": {Table: "posts", Columns: map[string]*ColumnState{ // new table
			"id":    {Type: "SERIAL", PK: true},
			"title": {Type: "TEXT"},
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)

	// Should have: CreateTable(Post) + AddColumn(avatar) + AlterColumn(name) + AddIndex
	kinds := map[DiffKind]int{}
	for _, op := range ops {
		kinds[op.Kind]++
	}
	if kinds[CreateTable] != 1 {
		t.Errorf("expected 1 CreateTable, got %d", kinds[CreateTable])
	}
	if kinds[AddColumn] != 1 {
		t.Errorf("expected 1 AddColumn, got %d", kinds[AddColumn])
	}
	if kinds[AlterColumn] != 1 {
		t.Errorf("expected 1 AlterColumn, got %d", kinds[AlterColumn])
	}
	if kinds[AddIndex] != 1 {
		t.Errorf("expected 1 AddIndex, got %d", kinds[AddIndex])
	}

	up, _, migrationSQLFailure10 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure10 != nil {
		t.Fatal(migrationSQLFailure10)
	}
	if !strings.Contains(up, "CREATE TABLE \"posts\"") {
		t.Error("UP should create posts table")
	}
	if !strings.Contains(up, "ADD COLUMN \"avatar\"") {
		t.Error("UP should add avatar column")
	}
	if !strings.Contains(up, "ALTER COLUMN \"name\" TYPE TEXT") {
		t.Error("UP should alter name type")
	}
}

// ===== Scenario: Soft delete model =====

func TestScenarioSoftDeleteModel(t *testing.T) {
	d := pgDialect()
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name:       "Post",
				Directives: []*ast.Directive{{Name: "soft"}},
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
					{Name: "title", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
		}},
	}

	desired, err := ComputeState(result, nil, d)

	if err != nil {
		t.Fatal(err)
	}
	ms := desired.Models["Post"]

	if _, ok := ms.Columns["deleted_at"]; !ok {
		t.Error("@soft model should have deleted_at column")
	}
	if !ms.Columns["deleted_at"].Nullable {
		t.Error("deleted_at should be nullable")
	}
}

// ===== Scenario: @noTime model =====

func TestScenarioNoTimeModel(t *testing.T) {
	d := pgDialect()
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name:       "Config",
				Directives: []*ast.Directive{{Name: "noTime"}},
				Fields: []*ast.FieldDecl{
					{Name: "key", Type: &ast.TypeRef{Name: "String"}},
					{Name: "value", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
		}},
	}

	desired, err := ComputeState(result, nil, d)

	if err != nil {
		t.Fatal(err)
	}
	ms := desired.Models["Config"]

	if _, ok := ms.Columns["created_at"]; ok {
		t.Error("@noTime should not have created_at")
	}
	if _, ok := ms.Columns["updated_at"]; ok {
		t.Error("@noTime should not have updated_at")
	}
}

// ===== Scenario: Idempotent diff =====

func TestScenarioIdempotent(t *testing.T) {
	d := pgDialect()
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}, {Name: "serial"}}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
		}},
	}

	state, err := ComputeState(result, nil, d)

	if err != nil {
		t.Fatal(err)
	}
	ops := mustMigrationDiff(t, state, state, nil)

	if len(ops) != 0 {
		t.Errorf("diff of same state should be empty, got %d ops", len(ops))
	}
}

// ===== Scenario: Rename column via field ID =====

func TestScenarioRenameColumn(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"name": {Type: "TEXT"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"display_name": {Type: "TEXT"},
		}},
	}}

	// Field ID 2 was "name", now "display_name"
	fieldIDs := map[string]*FieldIDMap{
		"User": {
			OldByID: map[int]string{2: "name"},
			NewByID: map[int]string{2: "display_name"},
		},
	}

	ops := mustMigrationDiff(t, current, desired, fieldIDs)

	foundRename := false
	for _, op := range ops {
		if op.Kind == RenameColumn && op.OldName == "name" && op.Column == "display_name" {
			foundRename = true
		}
	}
	if !foundRename {
		t.Error("should detect rename via field ID")
	}

	// Should NOT have DROP + ADD
	for _, op := range ops {
		if op.Kind == DropColumn && op.Column == "name" {
			t.Error("should NOT drop old column when rename detected")
		}
		if op.Kind == AddColumn && op.Column == "display_name" {
			t.Error("should NOT add new column when rename detected")
		}
	}

	up, _, migrationSQLFailure11 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure11 != nil {
		t.Fatal(migrationSQLFailure11)
	}
	if !strings.Contains(up, "RENAME COLUMN \"name\" TO \"display_name\"") {
		t.Errorf("UP should have RENAME COLUMN:\n%s", up)
	}
}

// ===== Scenario: Rename + type change =====

func TestScenarioRenameAndTypeChange(t *testing.T) {
	d := pgDialect()
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"status": {Type: "TEXT"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"state": {Type: "BIGINT"},
		}},
	}}

	fieldIDs := map[string]*FieldIDMap{
		"User": {
			OldByID: map[int]string{3: "status"},
			NewByID: map[int]string{3: "state"},
		},
	}

	ops := mustMigrationDiff(t, current, desired, fieldIDs)

	hasRename, hasAlter := false, false
	for _, op := range ops {
		if op.Kind == RenameColumn {
			hasRename = true
		}
		if op.Kind == AlterColumn {
			hasAlter = true
		}
	}
	if !hasRename {
		t.Error("should detect rename")
	}
	if !hasAlter {
		t.Error("should detect type change after rename")
	}

	up, _, migrationSQLFailure12 := GenerateMigrationSQL(ops, desired, d)
	if migrationSQLFailure12 != nil {
		t.Fatal(migrationSQLFailure12)
	}
	if !strings.Contains(up, "RENAME COLUMN \"status\" TO \"state\"") {
		t.Errorf("UP missing RENAME:\n%s", up)
	}
	if !strings.Contains(up, "TYPE BIGINT") {
		t.Errorf("UP missing TYPE change:\n%s", up)
	}
}

// ===== Scenario: Safety warnings =====

func TestScenarioSafetyWarnings(t *testing.T) {
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"name": {Type: "TEXT"},
			"old":  {Type: "TEXT"},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"name": {Type: "BIGINT"}, // TEXT → BIGINT = dangerous
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)

	// Should have warnings
	for _, op := range ops {
		if op.Kind == AlterColumn && op.Column == "name" && op.Warning == "" {
			t.Error("type change TEXT → BIGINT should have a warning")
		}
		if op.Kind == DropColumn && op.Column == "old" && op.Warning == "" {
			t.Error("DROP COLUMN should have a warning")
		}
	}
}

// ===== Scenario: NOT NULL without default warning =====

func TestScenarioNotNullWithoutDefault(t *testing.T) {
	current := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"bio": {Type: "TEXT", Nullable: true},
		}},
	}}
	desired := &SchemaState{Models: map[string]*ModelState{
		"User": {Table: "users", Columns: map[string]*ColumnState{
			"bio": {Type: "TEXT", Nullable: false}, // nullable → NOT NULL, no default
		}},
	}}

	ops := mustMigrationDiff(t, current, desired, nil)

	for _, op := range ops {
		if op.Kind == AlterColumn && op.Warning == "" {
			t.Error("setting NOT NULL without DEFAULT should warn")
		}
	}
}
