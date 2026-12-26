package codegen

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux"
)

const membershipColumns = " { id: Int @id @auto accountId: Int teamId: Int? }"
const membershipKey = "@unique(fields: [accountId, teamId])"
const addMembershipKey = `ALTER TABLE "memberships" ADD CONSTRAINT "uq_memberships_account_id_team_id" UNIQUE ("account_id", "team_id");` + "\n"
const dropMembershipKey = `ALTER TABLE "memberships" DROP CONSTRAINT "uq_memberships_account_id_team_id";` + "\n"

func membershipState(t *testing.T, declaration string) *SchemaState {
	t.Helper()
	result := analyzePermissionFixture(t, "model Membership @noTime "+declaration)
	s, err := ComputeState(result, nil, pgDialect())
	if err != nil {
		t.Fatalf("ComputeState: %v, diagnostics: %v", err, result.Errors)
	}
	return s
}

func TestCompositeUniqueMigration(t *testing.T) {
	base := membershipState(t, membershipColumns)
	desired := membershipState(t, membershipKey+membershipColumns)
	m := desired.Models["Membership"]
	if len(m.Indexes) != 1 || m.Indexes[0].Name != "uq_memberships_account_id_team_id" ||
		!slices.Equal(m.Indexes[0].Columns, []string{"account_id", "team_id"}) ||
		m.Columns["account_id"].Unique || m.Columns["team_id"].Unique {
		t.Fatalf("expected one constraint on the pair: %+v", m)
	}
	up, _, err := GenerateMigrationSQL(mustMigrationDiff(t, &SchemaState{}, desired, nil), desired, pgDialect())
	if err != nil || strings.Count(up, "UNIQUE") != 1 || !strings.HasSuffix(up, addMembershipKey) {
		t.Fatalf("create: %v\n%s", err, up)
	}
	for _, tc := range []struct {
		before, after     *SchemaState
		up, down, warning string
	}{
		{base, desired, addMembershipKey, dropMembershipKey, "duplicate"},
		{desired, base, dropMembershipKey, addMembershipKey, "allows duplicate"},
	} {
		ops := mustMigrationDiff(t, tc.before, tc.after, nil)
		if len(ops) != 1 || !strings.Contains(ops[0].Warning, tc.warning) {
			t.Fatalf("missing constraint warning: %+v", ops)
		}
		up, down, err := GenerateMigrationSQL(ops, tc.after, pgDialect())
		if err != nil || up != tc.up || down != tc.down {
			t.Fatalf("unexpected migration %v, up %q, down %q", err, up, down)
		}
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := SaveState(path, desired); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	quoted := membershipState(t, `@unique(fields: ["accountId", "teamId"])`+membershipColumns)
	if ops := mustMigrationDiff(t, saved, quoted, nil); len(ops) != 0 {
		t.Fatalf("round-trip changed the key: %+v", ops)
	}
}

func TestCompositeUniqueOrderAndRenames(t *testing.T) {
	start := membershipState(t, membershipKey+membershipColumns)
	reverse := membershipState(t, "@unique(fields: [teamId, accountId])"+membershipColumns)
	up, down, err := GenerateMigrationSQL(mustMigrationDiff(t, start, reverse, nil), reverse, pgDialect())
	if err != nil || !strings.HasPrefix(up, dropMembershipKey) || !strings.Contains(up, `UNIQUE ("team_id", "account_id")`) ||
		!strings.HasSuffix(down, addMembershipKey) || !strings.HasPrefix(down, `ALTER TABLE "memberships" DROP CONSTRAINT "uq_memberships_team_id_account_id"`) {
		t.Fatalf("reordered pair: %v, up %q, down %q", err, up, down)
	}
	renamed := membershipState(t, strings.ReplaceAll(membershipKey+membershipColumns, "teamId", "groupId"))
	ids := map[string]*FieldIDMap{"Membership": {OldByID: map[int]string{3: "team_id"}, NewByID: map[int]string{3: "group_id"}}}
	up, down, err = GenerateMigrationSQL(mustMigrationDiff(t, start, renamed, ids), renamed, pgDialect())
	if err != nil || up != dropMembershipKey+`ALTER TABLE "memberships" RENAME COLUMN "team_id" TO "group_id";`+"\n"+strings.ReplaceAll(addMembershipKey, "team_id", "group_id") ||
		down != strings.ReplaceAll(dropMembershipKey, "team_id", "group_id")+`ALTER TABLE "memberships" RENAME COLUMN "group_id" TO "team_id";`+"\n"+addMembershipKey {
		t.Fatalf("renamed column: %v, up %q, down %q", err, up, down)
	}
}

func TestCompositeUniqueRejectsCorruptMigrationMetadata(t *testing.T) {
	state := membershipState(t, membershipKey+membershipColumns)
	keys := state.Models["Membership"].Indexes
	if len(keys) != 1 {
		t.Fatalf("missing key: %v", keys)
	}
	for _, damage := range []func(*lux.IndexInfo){
		func(k *lux.IndexInfo) { k.Name = "memberships_pkey" },
		func(k *lux.IndexInfo) { k.Columns = []string{"account_id"} },
		func(k *lux.IndexInfo) {
			k.Columns = []string{"account_id", "account_id"}
			k.Name = "uq_memberships_account_id_account_id"
		},
		func(k *lux.IndexInfo) { k.Lang = "english" },
	} {
		key := keys[0]
		damage(&key)
		for _, kind := range []DiffKind{AddIndex, DropIndex} {
			op := DiffOp{Kind: kind, Table: "memberships", Model: "Membership", Index: &key}
			if up, down, err := GenerateMigrationSQL([]DiffOp{op}, state, pgDialect()); err == nil || up != "" || down != "" {
				t.Fatalf("accepted corrupt metadata: %+v, %q %q %v", key, up, down, err)
			}
		}
	}
}

func TestIndexColumnUsesStoredType(t *testing.T) {
	for _, declaration := range []string{
		"@unique(fields: [id, location]) { id: Int @id location: String @point }",
		"@index(fields: [id, location]) { id: Int @id location: String @point }",
		"{ id: Int @id location: String @point @unique }",
		"{ id: Int @id location: String @point @index }",
		"{ location: String @point @id }",
	} {
		input := analyzePermissionFixture(t, "model Place @noTime "+declaration)
		_, err := ComputeState(input, nil, pgDialect())
		if err == nil || !strings.Contains(err.Error(), "POINT") || !strings.Contains(err.Error(), "location") {
			t.Errorf("expected a POINT key diagnostic for %s, got %v", declaration, err)
		}
	}
	membershipState(t, "{ id: Int @id location: String @point }")
	state := membershipState(t, "@unique(fields: [id, location]) { id: Int @id location: String @point @varchar(20) }")
	if typ := state.Models["Membership"].Columns["location"].Type; typ != "VARCHAR(20)" {
		t.Fatalf("expected varchar precedence, got %s", typ)
	}
}

func TestCompositeUniqueMigrationRejectsInvalidPhysicalType(t *testing.T) {
	state := membershipState(t, membershipKey+membershipColumns)
	m := state.Models["Membership"]
	m.Columns["team_id"].Type = "POINT"
	for _, kind := range []DiffKind{CreateTable, AddIndex} {
		op := DiffOp{Kind: kind, Model: "Membership", Table: m.Table, Index: &m.Indexes[0]}
		if up, down, err := GenerateMigrationSQL([]DiffOp{op}, state, pgDialect()); err == nil || !strings.Contains(err.Error(), "POINT") || up != "" || down != "" {
			t.Errorf("generated DDL for POINT in %v: %q %q %v", kind, up, down, err)
		}
	}
	m.Columns["team_id"].Unique = true
	op := DiffOp{Kind: AddColumn, Table: m.Table, Column: "team_id", NewColumn: m.Columns["team_id"]}
	if _, _, err := GenerateMigrationSQL([]DiffOp{op}, state, pgDialect()); err == nil || !strings.Contains(err.Error(), "POINT") {
		t.Fatalf("unique field must reject POINT: %v", err)
	}
}

func TestCompositeUniqueColumnLimit(t *testing.T) {
	var names, fields []string
	for i := 1; i <= 33; i++ {
		column := fmt.Sprintf("columnNumber%d", i)
		names = append(names, column)
		fields = append(fields, column+": Int")
	}
	model := func(n int) string {
		return "@unique(fields: [" + strings.Join(names[:n], ", ") + "]) {id: Int @id " + strings.Join(fields, " ") + "}"
	}
	state := membershipState(t, model(32))
	key := state.Models["Membership"].Indexes[0]
	if len(key.Name) > 63 || len(key.Columns) != 32 {
		t.Fatalf("invalid bounded name or truncated field list: %+v", key)
	}
	input := analyzePermissionFixture(t, "model Membership @noTime "+model(33))
	if _, err := ComputeState(input, nil, pgDialect()); err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("expected a PostgreSQL key width diagnostic, got %v", err)
	}
	key.Columns = append(key.Columns, "column_number33")
	op := DiffOp{Kind: AddIndex, Table: "memberships", Index: &key}
	if _, _, err := GenerateMigrationSQL([]DiffOp{op}, state, pgDialect()); err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatalf("invalid direct migration operation: %v", err)
	}
}

func TestCompositeUniqueRequiresDialectSupport(t *testing.T) {
	// Expose only the base migration methods.
	plain := struct{ lux.Dialect }{pgDialect()}
	input := analyzePermissionFixture(t, "model Membership @noTime "+membershipKey+membershipColumns)
	if _, err := ComputeState(input, nil, plain); err == nil || !strings.Contains(err.Error(), "does not support model @unique") {
		t.Fatalf("unsupported dialect accepted a constraint: %v", err)
	}
	key := membershipState(t, membershipKey+membershipColumns).Models["Membership"].Indexes[0]
	op := DiffOp{Kind: DropIndex, Table: "memberships", Index: &key}
	if up, down, err := GenerateMigrationSQL([]DiffOp{op}, nil, plain); err == nil || up != "" || down != "" {
		t.Fatalf("unsupported dialect dropped a standalone index: %q %q %v", up, down, err)
	}
	key.Kind = lux.CompositeIndex
	key.Name = "idx_memberships_account_id_team_id"
	if up, _, err := GenerateMigrationSQL([]DiffOp{op}, nil, plain); err != nil || up != plain.DropIndex(key.Name) {
		t.Fatalf("ordinary index requires extra dialect support: %q %v", up, err)
	}
}

func TestCompositeUniqueRejectsNameCollision(t *testing.T) {
	input := analyzePermissionFixture(t, `model Membership @noTime
        @unique(fields: [accountId, code]) @unique(fields: [account, idCode]) {
            id: Int @id accountId: Int code: String account: Int idCode: String
        }`)
	if _, err := ComputeState(input, nil, pgDialect()); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("ambiguous constraint names were not rejected: %v", err)
	}
}

func TestCompositeUniqueCannotDisappearFromInvalidMetadata(t *testing.T) {
	input := analyzePermissionFixture(t, "model Membership "+membershipKey+membershipColumns)
	key := input.Files[0].Models[0].Directives[0]
	key.Args = nil
	for _, name := range []string{"unique", "index"} {
		key.Name = name
		if s, err := ComputeState(input, nil, pgDialect()); err == nil || s != nil {
			t.Fatalf("silently omitted a malformed @%s: %+v", name, s)
		}
	}
}
