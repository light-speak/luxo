package compilerdiag

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestCompiledSchemaRejectsAnInvalidatedID(t *testing.T) {
	source := map[string]string{contractShop: "api listOrders(): Int { return 1 }"}
	lock := contractBaseline(t, source)
	compiled, err := CompileSnapshot(contractAnalysis(t, source), lock)
	if err != nil {
		t.Fatal(err)
	}
	// A caller may reuse a mutable lock between snapshot and Schema export.
	lock.APIs["listOrders"].ID = 0
	if doc, err := compiled.Schema(); err == nil || doc != nil {
		t.Fatal("invalidated ID escaped Schema validation")
	}
}

func TestContractSnapshotRequiresTheExactEffectiveLock(t *testing.T) {
	const old = `api listOrders(limit: Int = 20): Int { return limit }`
	const current = `api listOrders(limit: Int): Int { return limit }`
	previous := contractBaseline(t, map[string]string{contractShop: old})
	sources := map[string]string{contractShop: current}
	snapshot := contractBaseline(t, sources)
	encoded, err := snapshot.Encode()
	if err != nil {
		t.Fatal(err)
	}
	issues, err := ContractSnapshot(contractAnalysis(t, sources), sources, previous, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	issue := contractIssue(t, issues, "api listOrders.limit default")
	if issue.File != contractShop || issue.Change.Incomplete {
		t.Fatalf("verified snapshot lost its source: %+v", issue)
	}
	after, err := snapshot.Encode()
	if err != nil || !bytes.Equal(after, encoded) {
		t.Fatalf("comparison altered the snapshot: %v", err)
	}
	if issues, err := ContractSnapshot(contractAnalysis(t, sources), sources, previous, previous); !errors.Is(err, ErrSnapshotContractMismatch) || len(issues) != 0 {
		t.Fatalf("stale snapshot should not yield locations: %+v / %v", issues, err)
	}
}

func TestContractSnapshotCanVerifyWithoutHistoricalComparison(t *testing.T) {
	sources := map[string]string{contractShop: `api listOrders(): Int { return 1 }`}
	snapshot := contractBaseline(t, sources)
	result := contractAnalysis(t, sources)
	if issues, err := ContractSnapshot(result, sources, nil, snapshot); err != nil || len(issues) != 0 {
		t.Fatalf("unexpected history without a baseline: %+v / %v", issues, err)
	}
	for _, tc := range []struct {
		name     string
		snapshot *lockfile.LockFile
	}{
		{"missing", nil},
		{"invalid", &lockfile.LockFile{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issues, err := ContractSnapshot(result, sources, nil, tc.snapshot); err == nil || len(issues) != 0 {
				t.Fatalf("unusable snapshot accepted: %+v / %v", issues, err)
			}
		})
	}
	if issues, err := ContractSnapshot(nil, sources, nil, snapshot); err == nil || len(issues) != 0 {
		t.Fatalf("invalid analysis accepted: %+v / %v", issues, err)
	}
}

func TestSnapshotContractRejectsInvalidCatalogOrEncoding(t *testing.T) {
	lf := lockfile.New()
	encoded, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		methods  map[string]*wire.Method
		mismatch bool
	}{
		{"unassignable", map[string]*wire.Method{"missing": nil}, true},
		{"invalid UTF-8 name", map[string]*wire.Method{
			"bad\xff": {Service: "shop", Access: "public", Mode: "unary", Result: "Int", Params: map[string]wire.Field{}},
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := wire.Catalog{Models: map[string]*wire.Object{}, APIs: tc.methods}
			err := checkSnapshotContract(lf, encoded, catalog)
			if err == nil || errors.Is(err, ErrSnapshotContractMismatch) != tc.mismatch {
				t.Fatalf("invalid compiled contract accepted or misclassified: %v", err)
			}
		})
	}
}

func TestCompiledSnapshotReconstructsRelationMetadataAbsentFromWire(t *testing.T) {
	const source = `
model User @noTime {
    id: UUID @id
    teams: [Team] @via(links.team)
    links: [Membership] @by(id -> owner)
}model Membership @noTime {
    id: Int @id
    owner: UUID
    teamId: Int
    team: Team @by(teamId -> id)
}
model Team @noTime { id: Int @id }
api lookup(id: UUID): User? { return User.find(id) }
`
	sources := map[string]string{contractShop: source}
	baseline := contractBaseline(t, sources)
	compiled, err := CompileSnapshot(contractAnalysis(t, sources), baseline)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := compiled.Schema()
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Prepare(); err != nil {
		t.Fatal(err)
	}
	user := doc.Models["User"]
	if user.ViaPaths["teams"] != (schema.ViaPath{Collection: "links", Member: "team"}) ||
		user.FieldByName("teams").RemoteKey != "" || user.FieldByName("links").RemoteKey != "owner" {
		t.Fatalf("reconstructed wrong mapping: %+v", user)
	}
	if issues, err := compiled.Compare(&lockfile.LockFile{}, sources); err == nil || issues != nil {
		t.Fatalf("invalid historical baseline accepted: %+v / %v", issues, err)
	}
}

func TestCompileSnapshotPropagatesWireAndSchemaValidation(t *testing.T) {
	duplicate := map[string]string{contractShop: "api duplicate(): Int {return 1}\napi duplicate(): Int {return 2}"}
	if compiled, err := CompileSnapshot(contractAnalysis(t, duplicate), lockfile.New()); err == nil || compiled != nil ||
		errors.Is(err, ErrSnapshotContractMismatch) {
		t.Fatalf("wire generation failure lost: %+v / %v", compiled, err)
	}
	source := "model Record @noTime { id: Int @id " + strings.Repeat("a", 64) + ": String }"
	files := map[string]string{contractShop: source}
	compiled, err := CompileSnapshot(contractAnalysis(t, files), contractBaseline(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if doc, err := compiled.Schema(); err == nil || doc != nil {
		t.Fatalf("invalid PostgreSQL name produced public Schema: %+v / %v", doc, err)
	}
}

func TestStoredStringsOnlyIncludesEffectivePersistedScalars(t *testing.T) {
	source := map[string]string{contractShop: `
type Input { note: String }
model Record @noTime {
  id: Int @id
  note: String? @hidden @encrypt
  label: String @immutable
  tags: [String]
  links: [Link] @by(id -> recordId)
  val computed: Int get @count(links)
}
model Link @noTime { id: Int @id recordId: Int }
model Archive : Record @noTime {}
`}
	compiled, err := CompileSnapshot(contractAnalysis(t, source), contractBaseline(t, source))
	if err != nil {
		t.Fatal(err)
	}
	fields := compiled.StoredStrings()
	if len(fields) != 4 {
		t.Fatalf("unexpected stored fields: %+v", fields)
	}
	for _, field := range fields {
		if field.Module != "shop" || field.Declaration.File != contractShop || (field.Field != "note" && field.Field != "label") ||
			(field.Encrypt.File != "") != (field.Field == "note") {
			t.Fatalf("invalid field or source: %+v", field)
		}
	}
}
