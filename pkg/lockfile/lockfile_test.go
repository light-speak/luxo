package lockfile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func pos() token.Position {
	return token.Position{File: "test.luxo", Line: 1, Col: 1}
}

func TestInheritedFieldsKeepChildStableIDs(t *testing.T) {
	base := &ast.ModelDecl{Name: "Base", Fields: []*ast.FieldDecl{field("id", "Int")}}
	child := &ast.ModelDecl{Name: "Child", Fields: []*ast.FieldDecl{field("name", "String")}}
	input := files([]*ast.ModelDecl{base, child}, nil)
	lf := New()
	mustUpdate(t, lf, input)
	nameID := lf.FieldID("Child", "name")
	child.Parents = []string{"Base"}
	mustUpdate(t, lf, input)
	id := lf.FieldID("Child", "id")
	if id <= nameID || lf.FieldID("Child", "name") != nameID {
		t.Fatal("inherited field missing or existing child field renumbered")
	}
	mustUpdate(t, lf, input)
	if lf.FieldID("Child", "id") != id || len(child.Fields) != 1 {
		t.Fatal("unstable inherited ID or modified source AST")
	}
	if changes := lf.BreakingChanges(input); len(changes) != 0 {
		t.Fatalf("unchanged inheritance reported as breaking: %v", changes)
	}
	base.Fields[0].Type.Name = "String"
	changes := lf.BreakingChanges(input)
	if len(changes) != 2 || changes[1].Path != "model Child.id" || changes[1].Before != "Int" || changes[1].After != "String" {
		t.Fatalf("parent type change did not reach the child wire contract: %v", changes)
	}
	base.Fields = nil
	mustUpdate(t, lf, input)
	if lf.FieldID("Child", "id") != 0 || len(lf.Models["Child"].Reserved) != 1 || lf.Models["Child"].Reserved[0] != id {
		t.Fatal("removed inherited field ID must remain reserved")
	}
}

func TestInferredAPIParametersReceiveStableIDs(t *testing.T) {
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{field("id", "Int"), field("name", "String"), field("age", "Int")}}
	for _, test := range []struct {
		name   string
		params []string
	}{
		{"getUserByName", []string{"name"}},
		{"listUsersByAgeBetween", []string{"ageFrom", "ageTo", "page", "pageSize"}},
		{"listTop5UsersByName", []string{"name"}},
		{"existsUserByIdIn", []string{"ids"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := files([]*ast.ModelDecl{model}, []*ast.ApiDecl{{Name: test.name}})
			lf := New()
			mustUpdate(t, lf, input)
			assigned := make(map[string]int)
			for _, name := range test.params {
				id := lf.APIParamID(test.name, name)
				if id <= 0 {
					t.Errorf("inferred parameter %s.%s has no stable ID", test.name, name)
				}
				assigned[name] = id
			}
			mustUpdate(t, lf, input)
			for name, id := range assigned {
				if lf.APIParamID(test.name, name) != id {
					t.Errorf("parameter %s was renumbered", name)
				}
			}
			if len(input[0].APIs[0].Params) != 0 {
				t.Fatal("lock update mutated the parsed declaration")
			}
		})
	}
}

func field(name, typeName string) *ast.FieldDecl {
	return &ast.FieldDecl{
		Pos:  pos(),
		Name: name,
		Type: &ast.TypeRef{Name: typeName},
	}
}

func computed(name string) *ast.FieldDecl {
	return &ast.FieldDecl{
		Pos:      pos(),
		Name:     name,
		Computed: &ast.ComputedField{},
	}
}

func TestLockFileMaintenanceCoversExistingReservedIDs(t *testing.T) {
	lf := New()
	lf.APIs["search"] = &APILock{
		ID:       4,
		Params:   map[string]int{"query": 1, "page": 2, "cursor": 3},
		Reserved: []int{2},
	}
	lf.ensureAPIID("search", []string{"query"})
	if _, exists := lf.APIs["search"].Params["page"]; exists {
		t.Fatal("removed API parameter was retained")
	}
	if len(lf.APIs["search"].Reserved) != 2 || lf.APIs["search"].Reserved[0] != 2 || lf.APIs["search"].Reserved[1] != 3 {
		t.Fatalf("reserved params = %v", lf.APIs["search"].Reserved)
	}

	lf.ReservedAPI = []int{7}
	lf.APIs["removed"] = &APILock{ID: 7}
	lf.reserveRemovedAPIs(map[string]bool{"search": true})
	if _, exists := lf.APIs["removed"]; exists {
		t.Fatal("removed API was retained")
	}
	lf.computeNextAPI()
	if lf.nextAPI != 7 {
		t.Fatalf("next API ID = %d, want 7", lf.nextAPI)
	}

	lf.Models["User"] = &ModelLock{Reserved: []int{3, 1}}
	lf.Types = make(map[string]*ModelLock)
	lf.Events = make(map[string]*ModelLock)
	lf.Types["Payload"] = &ModelLock{Reserved: []int{4, 2}}
	lf.Events["Changed"] = &ModelLock{Reserved: []int{6, 5}}
	lf.APIs["search"].Reserved = []int{9, 8}
	lf.sortReserved()
	if lf.Models["User"].Reserved[0] != 1 || lf.Types["Payload"].Reserved[0] != 2 ||
		lf.Events["Changed"].Reserved[0] != 5 || lf.APIs["search"].Reserved[0] != 8 {
		t.Fatalf("reserved IDs were not sorted: %#v", lf)
	}
}

func TestUpdateFieldMetadataReusesCollectedFieldTypes(t *testing.T) {
	locked := map[string]*ModelLock{"Item": {Fields: map[string]int{"id": 1}}}
	current := map[string]map[string]string{"Item": {"id": "Int", "retired": "String"}}
	allocations := testing.AllocsPerRun(20, func() { updateFieldMetadata(locked, current) })
	if allocations != 0 {
		t.Fatalf("updating an existing declaration allocated %.0f objects per call", allocations)
	}
	got := locked["Item"].FieldTypes
	if len(got) != 1 || got["id"] != "Int" {
		t.Fatalf("field metadata = %v", got)
	}
}

func TestUpdateContractMetadataToleratesMissingRegisteredAPI(t *testing.T) {
	lf := New()
	lf.updateContractMetadata([]*ast.File{{APIs: []*ast.ApiDecl{{
		Name:       "missing",
		ReturnType: &ast.TypeRef{Name: "String"},
	}}}})
	if len(lf.APIs) != 0 {
		t.Fatalf("contract metadata registered an API: %#v", lf.APIs)
	}
}

func model(name string, fields ...*ast.FieldDecl) *ast.ModelDecl {
	return &ast.ModelDecl{
		Pos:    pos(),
		Name:   name,
		Fields: fields,
	}
}

func api(name string) *ast.ApiDecl {
	return &ast.ApiDecl{
		Pos:  pos(),
		Name: name,
	}
}

func files(models []*ast.ModelDecl, apis []*ast.ApiDecl) []*ast.File {
	return []*ast.File{{
		Name:   "test.luxo",
		Models: models,
		APIs:   apis,
	}}
}

func TestNew(t *testing.T) {
	lf := New()
	if lf.Version != 2 {
		t.Errorf("Version = %d, want 2", lf.Version)
	}
	if len(lf.Models) != 0 {
		t.Error("Models should be empty")
	}
	if len(lf.APIs) != 0 {
		t.Error("APIs should be empty")
	}
}

func TestLoadNonExistent(t *testing.T) {
	lf, err := Load(filepath.Join(t.TempDir(), "missing", "nested", "luxo.lock"))
	if err != nil {
		t.Fatalf("Load non-existent should not error: %v", err)
	}
	if lf.Version != 2 {
		t.Error("Should return empty lock file")
	}
}

func TestLoadInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	os.WriteFile(path, []byte("not json"), 0644)

	_, err := Load(path)
	if err == nil {
		t.Fatal("Expected error for invalid JSON")
	}
}

func TestLoadUnreadable(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "subdir")
	// Create subdir as a file so reading a path inside it fails.
	if err := os.WriteFile(parent, []byte("file"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(parent, "luxo.lock"),
		filepath.Join(parent, "nested", "luxo.lock"),
	} {
		if _, err := Load(path); err == nil {
			t.Fatalf("Load(%q) accepted a file as a parent directory", path)
		}
	}
}

func TestSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")

	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID:   4,
		Fields:   map[string]int{"id": 1, "name": 2, "email": 3},
		Reserved: []int{},
	}
	lf.APIs["getUser"] = &APILock{ID: 1}

	if err := lf.Save(path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Version != 2 {
		t.Errorf("Version = %d, want 2", loaded.Version)
	}
	if loaded.Models["User"].NextID != 4 {
		t.Errorf("NextID = %d, want 4", loaded.Models["User"].NextID)
	}
	if loaded.Models["User"].Fields["name"] != 2 {
		t.Error("Field name should have ID 2")
	}
	if loaded.APIs["getUser"].ID != 1 {
		t.Error("API getUser should have ID 1")
	}
}

func TestEncodeUsesStableLockFormat(t *testing.T) {
	lf := New()
	lf.ReservedAPI = []int{9, 4}
	data, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"version\": 2,\n  \"models\": {},\n  \"apis\": {},\n  \"reserved_api_ids\": [\n    4,\n    9\n  ]\n}\n"
	if string(data) != want {
		t.Fatalf("encoded lock = %q, want %q", data, want)
	}
	lf.ReservedAPI = []int{4, 4}
	if data, err := lf.Encode(); err == nil || data != nil {
		t.Fatalf("invalid lock encoded as %q with error %v", data, err)
	}
}

func TestUpdateNewModel(t *testing.T) {
	lf := New()
	f := files(
		[]*ast.ModelDecl{model("User",
			field("id", "Int"),
			field("name", "String"),
			field("email", "String"),
		)},
		nil,
	)

	mustUpdate(t, lf, f)

	ml := lf.Models["User"]
	if ml == nil {
		t.Fatal("User model should exist in lock")
	}
	if ml.NextID != 4 {
		t.Errorf("NextID = %d, want 4", ml.NextID)
	}
	if ml.Fields["id"] != 1 || ml.Fields["name"] != 2 || ml.Fields["email"] != 3 {
		t.Errorf("Fields = %v, want id:1, name:2, email:3", ml.Fields)
	}
}

func TestUpdateExistingModelKeepsIDs(t *testing.T) {
	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID: 4,
		Fields: map[string]int{"id": 1, "name": 2, "email": 3},
	}

	f := files(
		[]*ast.ModelDecl{model("User",
			field("id", "Int"),
			field("name", "String"),
			field("email", "String"),
			field("phone", "String"),
		)},
		nil,
	)

	mustUpdate(t, lf, f)

	ml := lf.Models["User"]
	if ml.Fields["id"] != 1 || ml.Fields["name"] != 2 || ml.Fields["email"] != 3 {
		t.Error("Existing field IDs should not change")
	}
	if ml.Fields["phone"] != 4 {
		t.Errorf("phone = %d, want 4", ml.Fields["phone"])
	}
	if ml.NextID != 5 {
		t.Errorf("NextID = %d, want 5", ml.NextID)
	}
}

func TestBreakingChangesProtectWireContracts(t *testing.T) {
	base := files(
		[]*ast.ModelDecl{model("User", field("id", "Int"), field("name", "String"))},
		[]*ast.ApiDecl{{
			Name:       "getProfile",
			Params:     []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
			ReturnType: &ast.TypeRef{Name: "User"},
		}},
	)
	lf := New()
	mustUpdate(t, lf, base)

	compatible := files(
		[]*ast.ModelDecl{model("User", field("id", "Int"), field("name", "String"), field("avatar", "String"))},
		[]*ast.ApiDecl{{
			Name: "getProfile",
			Params: []*ast.ParamDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "locale", Type: &ast.TypeRef{Name: "String", Nullable: true}, Default: &ast.Literal{Kind: token.Null, Value: "null"}},
			},
			ReturnType: &ast.TypeRef{Name: "User"},
		}},
	)
	if changes := lf.BreakingChanges(compatible); len(changes) != 0 {
		t.Fatalf("additive fields and optional params must be compatible: %v", changes)
	}

	breaking := files(
		[]*ast.ModelDecl{model("User", field("id", "String"))},
		[]*ast.ApiDecl{{
			Name:       "getProfile",
			Params:     []*ast.ParamDecl{{Name: "tenant", Type: &ast.TypeRef{Name: "String"}}},
			ReturnType: &ast.TypeRef{Name: "String"},
		}},
	)
	changes := lf.BreakingChanges(breaking)
	for _, path := range []string{"model User.id", "model User.name", "api getProfile.id", "api getProfile.tenant", "api getProfile return"} {
		if !hasBreakingPath(changes, path) {
			t.Errorf("missing breaking change for %q: %v", path, changes)
		}
	}
}

func TestBreakingChangesDetectRemovedAPIDefaultAfterReload(t *testing.T) {
	for _, name := range []string{"required", "nullable"} {
		t.Run(name, func(t *testing.T) {
			nullable := name == "nullable"
			input := func(fallback ast.Expr) []*ast.File {
				return files(nil, []*ast.ApiDecl{{Name: "search", Params: []*ast.ParamDecl{{
					Name: "limit", Type: &ast.TypeRef{Name: "Int", Nullable: nullable}, Default: fallback,
				}}}})
			}
			lf := New()
			mustUpdate(t, lf, input(&ast.Literal{Kind: token.Int, Value: "5"}))
			path := filepath.Join(t.TempDir(), "luxo.lock")
			if err := lf.Save(path); err != nil {
				t.Fatal(err)
			}
			loaded, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			changes := loaded.BreakingChanges(input(nil))
			if !hasBreakingPath(changes, "api search.limit default") {
				t.Fatalf("unexpected default change: %v", changes)
			}
			if changes := loaded.BreakingChanges(input(&ast.Literal{Kind: token.Int, Value: "10"})); len(changes) != 0 {
				t.Fatalf("changing an existing default should keep the wire contract: %v", changes)
			}
		})
	}
}

func TestBreakingChangesRejectsAddingRequiredNullableAPIParameter(t *testing.T) {
	lf := New()
	mustUpdate(t, lf, files(nil, []*ast.ApiDecl{{Name: "search"}}))
	added := files(nil, []*ast.ApiDecl{{Name: "search", Params: []*ast.ParamDecl{{
		Name: "limit", Type: &ast.TypeRef{Name: "Int", Nullable: true},
	}}}})
	if changes := lf.BreakingChanges(added); !hasBreakingPath(changes, "api search.limit") {
		t.Fatalf("nullable parameter without a default was treated as optional: %v", changes)
	}
}

func TestUpdateReservesRemovedAPIIDs(t *testing.T) {
	lf := New()
	mustUpdate(t, lf, files(nil, []*ast.ApiDecl{api("oldAPI")}))
	oldID := lf.APIID("oldAPI")

	mustUpdate(t, lf, files(nil, []*ast.ApiDecl{api("newAPI")}))
	if lf.APIID("oldAPI") != 0 {
		t.Fatal("removed API must not remain active")
	}
	if lf.APIID("newAPI") <= oldID {
		t.Fatalf("new API ID %d reused reserved ID %d", lf.APIID("newAPI"), oldID)
	}
	if changes := lf.BreakingChanges(files(nil, []*ast.ApiDecl{api("newAPI")})); len(changes) != 0 {
		t.Fatalf("accepted removal must not be reported forever: %v", changes)
	}
}

func TestAPIContractMetadataSurvivesJSONRoundTrip(t *testing.T) {
	lf := New()
	mustUpdate(t, lf, files(nil, []*ast.ApiDecl{{Name: "health", ReturnType: &ast.TypeRef{Name: "String"}}}))
	data, err := json.Marshal(lf)
	if err != nil {
		t.Fatal(err)
	}
	loaded := New()
	if err := json.Unmarshal(data, loaded); err != nil {
		t.Fatal(err)
	}
	changed := files(nil, []*ast.ApiDecl{{Name: "health", ReturnType: &ast.TypeRef{Name: "Int"}}})
	if changes := loaded.BreakingChanges(changed); !hasBreakingPath(changes, "api health return") {
		t.Fatalf("return contract was lost after JSON round trip: %v", changes)
	}
}

func TestExtensionBeforeModelPreservesWireContract(t *testing.T) {
	modelFile := &ast.File{
		Name:   "origin/project/model.luxo",
		Models: []*ast.ModelDecl{model("Project", field("id", "Int"))},
	}
	extensionFile := &ast.File{
		Name: "origin/alert/rule.luxo",
		Extends: []*ast.ExtendDecl{{
			Name:   "Project",
			Fields: []*ast.FieldDecl{field("alertRules", "AlertRule")},
		}},
	}
	lf := New()
	mustUpdate(t, lf, []*ast.File{modelFile, extensionFile})
	extensionID := lf.Models["Project"].Fields["alertRules"]

	reordered := []*ast.File{extensionFile, modelFile}
	if changes := lf.BreakingChanges(reordered); hasBreakingPath(changes, "model Project.alertRules") {
		t.Fatalf("file order produced a false breaking change: %v", changes)
	}
	mustUpdate(t, lf, reordered)
	if got := lf.Models["Project"].Fields["alertRules"]; got != extensionID {
		t.Fatalf("extension field ID changed from %d to %d", extensionID, got)
	}
	for _, reserved := range lf.Models["Project"].Reserved {
		if reserved == extensionID {
			t.Fatalf("live extension field ID %d was reserved", extensionID)
		}
	}
}

func TestBreakingChangeString(t *testing.T) {
	tests := []struct {
		name   string
		change BreakingChange
		want   string
	}{
		{name: "removed", change: BreakingChange{Path: "model User.name", Before: "String"}, want: "model User.name was removed (was String)"},
		{name: "required addition", change: BreakingChange{Path: "api load.id", After: "Int"}, want: "api load.id was added as required (Int)"},
		{name: "changed", change: BreakingChange{Path: "event Changed.id", Before: "Int", After: "String"}, want: "event Changed.id changed from Int to String"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.change.String(); got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBreakingChangesCoverAllWireEntities(t *testing.T) {
	service := &ast.Directive{Name: "service"}
	base := []*ast.File{{
		Name:   "contracts.luxo",
		Models: []*ast.ModelDecl{model("User", field("id", "Int"))},
		Extends: []*ast.ExtendDecl{{
			Name:   "User",
			Fields: []*ast.FieldDecl{field("nickname", "String")},
		}},
		Types: []*ast.TypeDecl{{
			Name:   "Payload",
			Fields: []*ast.FieldDecl{field("data", "JSON")},
		}},
		Events: []*ast.EventDecl{{
			Name:   "Published",
			Params: []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
		}},
		Functions: []*ast.FnDecl{{
			Name:       "syncUser",
			Params:     []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
			ReturnType: &ast.TypeRef{Name: "String"},
			Directives: []*ast.Directive{service},
		}},
	}}
	lf := New()
	mustUpdate(t, lf, base)

	changed := []*ast.File{{
		Name:   "contracts.luxo",
		Models: []*ast.ModelDecl{model("User", field("id", "Int"))},
		Extends: []*ast.ExtendDecl{{
			Name:   "User",
			Fields: []*ast.FieldDecl{field("nickname", "Int")},
		}},
		Types: []*ast.TypeDecl{{
			Name:   "Payload",
			Fields: []*ast.FieldDecl{field("data", "String"), field("extra", "Boolean")},
		}},
		Events: []*ast.EventDecl{{
			Name: "Published",
			Params: []*ast.ParamDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "source", Type: &ast.TypeRef{Name: "String"}},
			},
		}},
		Functions: []*ast.FnDecl{{
			Name:       "syncUser",
			Params:     []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "String"}}},
			ReturnType: &ast.TypeRef{Name: "Int"},
			Directives: []*ast.Directive{service},
		}},
	}}
	changes := lf.BreakingChanges(changed)
	for _, path := range []string{
		"model User.nickname",
		"type Payload.data",
		"event Published.source",
		"api svc:syncUser.id",
		"api svc:syncUser return",
	} {
		if !hasBreakingPath(changes, path) {
			t.Errorf("missing breaking change for %q: %v", path, changes)
		}
	}
	if hasBreakingPath(changes, "type Payload.extra") {
		t.Error("additive response type fields must remain compatible")
	}

	removed := lf.BreakingChanges(nil)
	if !hasBreakingPath(removed, "api svc:syncUser") {
		t.Errorf("removed service API must be reported: %v", removed)
	}

	legacy := New()
	legacy.Models["Old"] = &ModelLock{NextID: 8, Fields: map[string]int{"id": 7}}
	legacyChanges := legacy.BreakingChanges(nil)
	if len(legacyChanges) != 1 || legacyChanges[0].String() != "model Old.id was removed (was field ID 7)" {
		t.Fatalf("legacy field contract should fall back to its stable ID: %v", legacyChanges)
	}
}

func TestFormatTypeRef(t *testing.T) {
	tests := []struct {
		name string
		ref  *ast.TypeRef
		want string
	}{
		{name: "void", want: "Void"},
		{name: "scalar", ref: &ast.TypeRef{Name: "String"}, want: "String"},
		{name: "nullable list", ref: &ast.TypeRef{Name: "User", IsList: true, Nullable: true}, want: "[User]?"},
		{name: "generic", ref: &ast.TypeRef{Name: "Page", TypeArgs: []*ast.TypeRef{{Name: "User"}}}, want: "Page<User>"},
		{name: "tuple", ref: &ast.TypeRef{Tuple: []*ast.TypeRef{{Name: "Post"}, {Name: "Video"}}}, want: "(Post,Video)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatTypeRef(tt.ref); got != tt.want {
				t.Fatalf("formatTypeRef() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadVersionCompatibility(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "legacy.lock")
	legacy := `{"version":1,"models":{},"apis":{"health":{"id":3}}}`
	if err := os.WriteFile(legacyPath, []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != currentVersion || loaded.APIID("health") != 3 {
		t.Fatalf("legacy lock was not upgraded safely: %+v", loaded)
	}
	if changes := loaded.BreakingChanges(files(nil, []*ast.ApiDecl{api("health")})); len(changes) != 0 {
		t.Fatalf("legacy lock without contract metadata must not report false positives: %v", changes)
	}

	futurePath := filepath.Join(dir, "future.lock")
	future := `{"version":3,"models":{},"apis":{}}`
	if err := os.WriteFile(futurePath, []byte(future), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(futurePath); err == nil {
		t.Fatal("newer lock version must be rejected")
	}
}

func hasBreakingPath(changes []BreakingChange, path string) bool {
	for _, change := range changes {
		if change.Path == path {
			return true
		}
	}
	return false
}

func TestUpdateRemovedFieldReserved(t *testing.T) {
	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID: 4,
		Fields: map[string]int{"id": 1, "name": 2, "avatar": 3},
	}

	// avatar removed, profileImage added
	f := files(
		[]*ast.ModelDecl{model("User",
			field("id", "Int"),
			field("name", "String"),
			field("profileImage", "String"),
		)},
		nil,
	)

	mustUpdate(t, lf, f)

	ml := lf.Models["User"]
	if _, ok := ml.Fields["avatar"]; ok {
		t.Error("avatar should be removed from fields")
	}
	if len(ml.Reserved) != 1 || ml.Reserved[0] != 3 {
		t.Errorf("Reserved = %v, want [3]", ml.Reserved)
	}
	if ml.Fields["profileImage"] != 4 {
		t.Errorf("profileImage = %d, want 4", ml.Fields["profileImage"])
	}
	if ml.NextID != 5 {
		t.Errorf("NextID = %d, want 5", ml.NextID)
	}
}

func TestUpdateModelRemovedEntirely(t *testing.T) {
	lf := New()
	lf.Models["OldModel"] = &ModelLock{
		NextID: 3,
		Fields: map[string]int{"a": 1, "b": 2},
	}

	// No models in AST
	f := files(nil, nil)
	mustUpdate(t, lf, f)

	ml := lf.Models["OldModel"]
	if len(ml.Fields) != 0 {
		t.Errorf("Fields should be empty, got %v", ml.Fields)
	}
	if len(ml.Reserved) != 2 {
		t.Errorf("Reserved = %v, want 2 entries", ml.Reserved)
	}
}

func TestUpdateComputedFieldsReceiveStableIDs(t *testing.T) {
	lf := New()
	f := files(
		[]*ast.ModelDecl{model("Post",
			field("title", "String"),
			computed("totalLikes"),
		)},
		nil,
	)

	mustUpdate(t, lf, f)

	ml := lf.Models["Post"]
	if ml.Fields["totalLikes"] != 2 {
		t.Errorf("computed field ID = %d, want 2", ml.Fields["totalLikes"])
	}
	if ml.NextID != 3 {
		t.Errorf("NextID = %d, want 3", ml.NextID)
	}
}

func TestUpdateAPIs(t *testing.T) {
	lf := New()
	f := files(nil, []*ast.ApiDecl{
		api("getUser"),
		api("listUsers"),
	})

	mustUpdate(t, lf, f)

	if lf.APIs["getUser"].ID != 1 {
		t.Errorf("getUser = %d, want 1", lf.APIs["getUser"].ID)
	}
	if lf.APIs["listUsers"].ID != 2 {
		t.Errorf("listUsers = %d, want 2", lf.APIs["listUsers"].ID)
	}
}

func TestUpdateAPIsPreservesExisting(t *testing.T) {
	lf := New()
	lf.APIs["getUser"] = &APILock{ID: 5}
	lf.nextAPI = 5

	f := files(nil, []*ast.ApiDecl{
		api("getUser"),
		api("createUser"),
	})

	mustUpdate(t, lf, f)

	if lf.APIs["getUser"].ID != 5 {
		t.Errorf("getUser = %d, want 5 (preserved)", lf.APIs["getUser"].ID)
	}
	if lf.APIs["createUser"].ID != 6 {
		t.Errorf("createUser = %d, want 6", lf.APIs["createUser"].ID)
	}
}

func TestFieldID(t *testing.T) {
	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID: 3,
		Fields: map[string]int{"id": 1, "name": 2},
	}

	if id := lf.FieldID("User", "name"); id != 2 {
		t.Errorf("FieldID = %d, want 2", id)
	}
	if id := lf.FieldID("User", "missing"); id != 0 {
		t.Errorf("FieldID = %d, want 0 for missing", id)
	}
	if id := lf.FieldID("NoModel", "x"); id != 0 {
		t.Errorf("FieldID = %d, want 0 for missing model", id)
	}
}

func TestAPIID(t *testing.T) {
	lf := New()
	lf.APIs["getUser"] = &APILock{ID: 3}

	if id := lf.APIID("getUser"); id != 3 {
		t.Errorf("APIID = %d, want 3", id)
	}
	if id := lf.APIID("missing"); id != 0 {
		t.Errorf("APIID = %d, want 0 for missing", id)
	}
}

func TestSortReserved(t *testing.T) {
	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID:   5,
		Fields:   map[string]int{"id": 1},
		Reserved: []int{4, 2, 3},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	lf.Save(path)

	data, _ := os.ReadFile(path)
	var loaded LockFile
	json.Unmarshal(data, &loaded)

	r := loaded.Models["User"].Reserved
	if len(r) != 3 || r[0] != 2 || r[1] != 3 || r[2] != 4 {
		t.Errorf("Reserved should be sorted: %v", r)
	}
}

func TestUpdateRejectsReservedFieldCollision(t *testing.T) {
	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID:   4,
		Fields:   map[string]int{"id": 1, "name": 2, "avatar": 3},
		Reserved: []int{3}, // avatar already reserved
	}

	// avatar removed again (was already in reserved)
	f := files(
		[]*ast.ModelDecl{model("User",
			field("id", "Int"),
			field("name", "String"),
		)},
		nil,
	)

	before := lockJSON(t, lf)
	if err := lf.Update(f); err == nil || lockJSON(t, lf) != before {
		t.Fatalf("active/reserved collision was silently repaired: %v", err)
	}
}

func TestRemovedModelDoesNotRepairReservedCollision(t *testing.T) {
	lf := New()
	lf.Models["Old"] = &ModelLock{
		NextID:   3,
		Fields:   map[string]int{"a": 1, "b": 2},
		Reserved: []int{1}, // a already reserved
	}

	f := files(nil, nil) // model removed
	before := lockJSON(t, lf)
	if err := lf.Update(f); err == nil || lockJSON(t, lf) != before {
		t.Fatalf("removed model hid active/reserved collision: %v", err)
	}
}

func TestMultipleFilesMultipleModels(t *testing.T) {
	lf := New()
	ff := []*ast.File{
		{
			Name: "user.luxo",
			Models: []*ast.ModelDecl{model("User",
				field("id", "Int"),
				field("name", "String"),
			)},
			APIs: []*ast.ApiDecl{api("getUser")},
		},
		{
			Name: "post.luxo",
			Models: []*ast.ModelDecl{model("Post",
				field("id", "Int"),
				field("title", "String"),
			)},
			APIs: []*ast.ApiDecl{api("getPost")},
		},
	}

	mustUpdate(t, lf, ff)

	if lf.Models["User"].Fields["id"] != 1 {
		t.Error("User.id should be 1")
	}
	if lf.Models["Post"].Fields["id"] != 1 {
		t.Error("Post.id should be 1 (per-model numbering)")
	}
	if lf.APIs["getUser"].ID != 1 {
		t.Error("getUser should be 1")
	}
	if lf.APIs["getPost"].ID != 2 {
		t.Error("getPost should be 2")
	}
}

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")

	// First gen: create User with 3 fields
	lf, _ := Load(path)
	mustUpdate(t, lf, files(
		[]*ast.ModelDecl{model("User",
			field("id", "Int"),
			field("name", "String"),
			field("avatar", "String"),
		)},
		[]*ast.ApiDecl{api("getUser")},
	))
	lf.Save(path)

	// Second gen: remove avatar, add phone
	lf2, _ := Load(path)
	mustUpdate(t, lf2, files(
		[]*ast.ModelDecl{model("User",
			field("id", "Int"),
			field("name", "String"),
			field("phone", "String"),
		)},
		[]*ast.ApiDecl{api("getUser"), api("listUsers")},
	))
	lf2.Save(path)

	// Verify
	lf3, _ := Load(path)
	ml := lf3.Models["User"]
	if ml.Fields["id"] != 1 || ml.Fields["name"] != 2 {
		t.Error("Original IDs should be preserved")
	}
	if ml.Fields["phone"] != 4 {
		t.Errorf("phone = %d, want 4 (after avatar's 3)", ml.Fields["phone"])
	}
	if len(ml.Reserved) != 1 || ml.Reserved[0] != 3 {
		t.Errorf("Reserved = %v, want [3]", ml.Reserved)
	}
	if lf3.APIs["getUser"].ID != 1 || lf3.APIs["listUsers"].ID != 2 {
		t.Error("API IDs should be preserved across rounds")
	}
}

func TestSaveError(t *testing.T) {
	lf := New()
	err := lf.Save("/nonexistent/dir/luxo.lock")
	if err == nil {
		t.Fatal("Expected error for invalid path")
	}
}

// --- APIParamID ---

func TestAPIParamID(t *testing.T) {
	lf := New()
	lf.APIs["getUser"] = &APILock{
		ID:     1,
		Params: map[string]int{"id": 1, "name": 2},
	}

	if id := lf.APIParamID("getUser", "id"); id != 1 {
		t.Errorf("APIParamID = %d, want 1", id)
	}
	if id := lf.APIParamID("getUser", "name"); id != 2 {
		t.Errorf("APIParamID = %d, want 2", id)
	}
	if id := lf.APIParamID("getUser", "missing"); id != 0 {
		t.Errorf("APIParamID = %d, want 0 for missing param", id)
	}
	if id := lf.APIParamID("noAPI", "x"); id != 0 {
		t.Errorf("APIParamID = %d, want 0 for missing API", id)
	}
	// API with nil Params
	lf.APIs["noParams"] = &APILock{ID: 2}
	if id := lf.APIParamID("noParams", "x"); id != 0 {
		t.Errorf("APIParamID = %d, want 0 for nil params", id)
	}
}

// --- EventFieldID ---

func TestEventFieldID(t *testing.T) {
	lf := New()
	lf.Events["UserCreated"] = &ModelLock{
		NextID: 3,
		Fields: map[string]int{"userId": 1, "email": 2},
	}

	if id := lf.EventFieldID("UserCreated", "userId"); id != 1 {
		t.Errorf("EventFieldID = %d, want 1", id)
	}
	if id := lf.EventFieldID("UserCreated", "missing"); id != 0 {
		t.Errorf("EventFieldID = %d, want 0", id)
	}
	if id := lf.EventFieldID("NoEvent", "x"); id != 0 {
		t.Errorf("EventFieldID = %d, want 0 for missing event", id)
	}

	// nil Events map
	lf2 := New()
	lf2.Events = nil
	if id := lf2.EventFieldID("X", "Y"); id != 0 {
		t.Errorf("EventFieldID = %d, want 0 for nil events", id)
	}
}

// --- updateEvents ---

func TestUpdateEventsNewEvent(t *testing.T) {
	lf := New()
	ff := []*ast.File{{
		Name: "test.luxo",
		Events: []*ast.EventDecl{{
			Pos:  pos(),
			Name: "OrderPlaced",
			Params: []*ast.ParamDecl{
				{Name: "orderId", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "total", Type: &ast.TypeRef{Name: "Float"}},
			},
		}},
	}}

	mustUpdate(t, lf, ff)

	el := lf.Events["OrderPlaced"]
	if el == nil {
		t.Fatal("event should exist")
	}
	if el.Fields["orderId"] != 1 || el.Fields["total"] != 2 {
		t.Errorf("Fields = %v", el.Fields)
	}
	if el.NextID != 3 {
		t.Errorf("NextID = %d, want 3", el.NextID)
	}
}

func TestUpdateEventsPreservesExisting(t *testing.T) {
	lf := New()
	lf.Events["OrderPlaced"] = &ModelLock{
		NextID: 3,
		Fields: map[string]int{"orderId": 1, "total": 2},
	}

	ff := []*ast.File{{
		Name: "test.luxo",
		Events: []*ast.EventDecl{{
			Pos:  pos(),
			Name: "OrderPlaced",
			Params: []*ast.ParamDecl{
				{Name: "orderId", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "total", Type: &ast.TypeRef{Name: "Float"}},
				{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			},
		}},
	}}

	mustUpdate(t, lf, ff)

	el := lf.Events["OrderPlaced"]
	if el.Fields["orderId"] != 1 || el.Fields["total"] != 2 {
		t.Error("existing IDs should be preserved")
	}
	if el.Fields["userId"] != 3 {
		t.Errorf("userId = %d, want 3", el.Fields["userId"])
	}
}

func TestUpdateEventsRemovedParam(t *testing.T) {
	lf := New()
	lf.Events["OrderPlaced"] = &ModelLock{
		NextID: 3,
		Fields: map[string]int{"orderId": 1, "total": 2},
	}

	// Remove "total"
	ff := []*ast.File{{
		Name: "test.luxo",
		Events: []*ast.EventDecl{{
			Pos:  pos(),
			Name: "OrderPlaced",
			Params: []*ast.ParamDecl{
				{Name: "orderId", Type: &ast.TypeRef{Name: "Int"}},
			},
		}},
	}}

	mustUpdate(t, lf, ff)

	el := lf.Events["OrderPlaced"]
	if _, ok := el.Fields["total"]; ok {
		t.Error("total should be removed")
	}
	if len(el.Reserved) != 1 || el.Reserved[0] != 2 {
		t.Errorf("Reserved = %v, want [2]", el.Reserved)
	}
}

func TestUpdateEventsRemovedEntirely(t *testing.T) {
	lf := New()
	lf.Events["OldEvent"] = &ModelLock{
		NextID: 3,
		Fields: map[string]int{"a": 1, "b": 2},
	}

	ff := []*ast.File{{Name: "test.luxo"}}
	mustUpdate(t, lf, ff)

	el := lf.Events["OldEvent"]
	if len(el.Fields) != 0 {
		t.Errorf("Fields should be empty, got %v", el.Fields)
	}
	if len(el.Reserved) != 2 {
		t.Errorf("Reserved = %v, want 2 entries", el.Reserved)
	}
}

func TestUpdateEventsNilEventsMap(t *testing.T) {
	lf := New()
	lf.Events = nil

	ff := []*ast.File{{
		Name: "test.luxo",
		Events: []*ast.EventDecl{{
			Pos:  pos(),
			Name: "TestEvent",
			Params: []*ast.ParamDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			},
		}},
	}}

	mustUpdate(t, lf, ff)

	if lf.Events == nil {
		t.Fatal("Events should be initialized")
	}
	if lf.Events["TestEvent"].Fields["id"] != 1 {
		t.Error("field id should be 1")
	}
}

// --- updateAPIs with @crud ---

func TestCRUDPluralNamesMatchGeneratedRoutes(t *testing.T) {
	for name, plural := range map[string]string{
		"TimeEntry": "TimeEntries", "Address": "Addresses", "Box": "Boxes", "Quiz": "Quizes", "Gateway": "Gateways",
	} {
		t.Run(name, func(t *testing.T) {
			lf := New()
			m := model(name, field("id", "Int"))
			m.Directives = []*ast.Directive{{Name: "crud"}}
			files := []*ast.File{{Name: "model.luxo", Models: []*ast.ModelDecl{m}}}
			mustUpdate(t, lf, files)
			for _, api := range []string{"list" + plural, "delete" + plural} {
				if lf.APIs[api] == nil {
					t.Fatalf("generated API %s has no stable ID", api)
				}
				id := lf.APIs[api].ID
				mustUpdate(t, lf, files)
				if lf.APIs[api].ID != id {
					t.Fatalf("repeated update changed %s ID", api)
				}
			}
		})
	}
}

func TestCRUDPluralCorrectionReservesOldIDs(t *testing.T) {
	lf := New()
	lf.APIs["listTimeEntrys"] = &APILock{ID: 1}
	lf.APIs["deleteTimeEntrys"] = &APILock{ID: 2}
	m := model("TimeEntry", field("id", "Int"))
	m.Directives = []*ast.Directive{{Name: "crud"}}
	mustUpdate(t, lf, []*ast.File{{Name: "model.luxo", Models: []*ast.ModelDecl{m}}})
	if lf.APIs["listTimeEntrys"] != nil || lf.APIs["deleteTimeEntrys"] != nil || len(lf.ReservedAPI) != 2 {
		t.Fatal("obsolete spellings were not retired")
	}
	for _, api := range lf.APIs {
		if api.ID <= 2 {
			t.Fatal("retired ID reused")
		}
	}
}

func TestUpdateAPIsWithCrud(t *testing.T) {
	lf := New()
	m := model("Post",
		field("title", "String"),
		field("body", "String"),
	)
	m.Directives = []*ast.Directive{{
		Pos:  pos(),
		Name: "crud",
	}}

	ff := []*ast.File{{
		Name:   "test.luxo",
		Models: []*ast.ModelDecl{m},
	}}

	mustUpdate(t, lf, ff)

	// CRUD generates: getPost, listPosts, createPost, updatePost, deletePost, deletePosts
	expectedAPIs := []string{"getPost", "listPosts", "createPost", "updatePost", "deletePost", "deletePosts"}
	for _, name := range expectedAPIs {
		if lf.APIs[name] == nil {
			t.Errorf("API %s should exist", name)
		}
		if lf.APIs[name].ID == 0 {
			t.Errorf("API %s should have an ID", name)
		}
	}

	// Check params: getPost should have "id"
	if lf.APIs["getPost"].Params["id"] != 1 {
		t.Errorf("getPost params = %v", lf.APIs["getPost"].Params)
	}
	// listPosts should have "page" and "pageSize"
	if lf.APIs["listPosts"].Params["page"] == 0 || lf.APIs["listPosts"].Params["pageSize"] == 0 {
		t.Errorf("listPosts params = %v", lf.APIs["listPosts"].Params)
	}
	// createPost should have field names
	if lf.APIs["createPost"].Params["title"] == 0 || lf.APIs["createPost"].Params["body"] == 0 {
		t.Errorf("createPost params = %v", lf.APIs["createPost"].Params)
	}
	// updatePost should have "id" + field names
	if lf.APIs["updatePost"].Params["id"] == 0 {
		t.Errorf("updatePost should have id param")
	}
}

func TestUpdateAPIsHonorsCrudOperationsAndExplicitOverrides(t *testing.T) {
	m := model("AlertRule", field("name", "String"))
	m.Directives = []*ast.Directive{{
		Name: "crud",
		Args: []*ast.NamedArg{{
			Name:  "only",
			Value: &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "get"}, &ast.Ident{Name: "list"}}},
		}},
	}}
	file := &ast.File{
		Name:   "alert.luxo",
		Models: []*ast.ModelDecl{m},
		APIs: []*ast.ApiDecl{
			{Name: "updateAlertRule", Params: []*ast.ParamDecl{{Name: "ruleId", Type: &ast.TypeRef{Name: "Int"}}, {Name: "name", Type: &ast.TypeRef{Name: "String"}}}},
			{Name: "deleteAlertRule", Params: []*ast.ParamDecl{{Name: "ruleId", Type: &ast.TypeRef{Name: "Int"}}}},
		},
	}
	lf := New()
	mustUpdate(t, lf, []*ast.File{file})
	updateRuleID := lf.APIParamID("updateAlertRule", "ruleId")
	deleteRuleID := lf.APIParamID("deleteAlertRule", "ruleId")

	mustUpdate(t, lf, []*ast.File{file})
	if got := lf.APIParamID("updateAlertRule", "ruleId"); got != updateRuleID {
		t.Fatalf("update override param ID changed from %d to %d", updateRuleID, got)
	}
	if got := lf.APIParamID("deleteAlertRule", "ruleId"); got != deleteRuleID {
		t.Fatalf("delete override param ID changed from %d to %d", deleteRuleID, got)
	}
	for _, name := range []string{"createAlertRule", "deleteAlertRules"} {
		if lf.APIs[name] != nil {
			t.Errorf("disabled CRUD API %s was registered", name)
		}
	}
	if len(lf.APIs["updateAlertRule"].Reserved) != 0 || len(lf.APIs["deleteAlertRule"].Reserved) != 0 {
		t.Fatalf("explicit overrides accumulated reserved params: update=%v delete=%v", lf.APIs["updateAlertRule"].Reserved, lf.APIs["deleteAlertRule"].Reserved)
	}
}

func TestUpdateAPIsNeverReusesReservedParamIDs(t *testing.T) {
	lf := New()
	withParams := func(names ...string) []*ast.File {
		params := make([]*ast.ParamDecl, 0, len(names))
		for _, name := range names {
			params = append(params, &ast.ParamDecl{Name: name, Type: &ast.TypeRef{Name: "String"}})
		}
		return files(nil, []*ast.ApiDecl{{Name: "search", Params: params}})
	}
	mustUpdate(t, lf, withParams("query", "cursor"))
	removedID := lf.APIParamID("search", "cursor")
	mustUpdate(t, lf, withParams("query"))
	data, err := json.Marshal(lf)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := New()
	if err := json.Unmarshal(data, reloaded); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, reloaded, withParams("query", "limit"))
	if got := reloaded.APIParamID("search", "limit"); got <= removedID {
		t.Fatalf("new param ID %d reused or preceded reserved ID %d", got, removedID)
	}
}

func TestUpdateAPIsInjectsPaginateParamIDs(t *testing.T) {
	lf := New()
	files := []*ast.File{{APIs: []*ast.ApiDecl{{
		Name:   "browsePosts",
		Params: []*ast.ParamDecl{{Name: "status", Type: &ast.TypeRef{Name: "String"}}},
		Directives: []*ast.Directive{{Name: "paginate", Args: []*ast.NamedArg{{
			Name:  "defaultPageSize",
			Value: &ast.Literal{Kind: token.Int, Value: "50"},
		}}}},
	}}}}

	mustUpdate(t, lf, files)
	params := lf.APIs["browsePosts"].Params
	if params["status"] != 1 || params["page"] != 2 || params["pageSize"] != 3 {
		t.Fatalf("paginated API params = %v", params)
	}
	paramTypes := lf.APIs["browsePosts"].ParamTypes
	if paramTypes["page"] != "Int" || paramTypes["pageSize"] != "Int" {
		t.Fatalf("paginated API param types = %v", paramTypes)
	}
	if changes := lf.BreakingChanges(files); len(changes) != 0 {
		t.Fatalf("injected pagination params reported as breaking: %+v", changes)
	}
}

func TestUpdateAPIsWithCrudUsesOnlyHandlerParams(t *testing.T) {
	lf := New()
	relation := field("author", "User")
	autoID := field("id", "UUID")
	autoID.Directives = []*ast.Directive{{Pos: pos(), Name: "auto"}}
	internal := field("secret", "String")
	internal.Directives = []*ast.Directive{{Pos: pos(), Name: "internal"}}
	immutable := field("slug", "String")
	immutable.Directives = []*ast.Directive{{Pos: pos(), Name: "immutable"}}
	m := model("Post", autoID, field("title", "String"), immutable, internal, relation)
	m.Directives = []*ast.Directive{{Pos: pos(), Name: "crud"}}

	mustUpdate(t, lf, []*ast.File{{
		Name:   "test.luxo",
		Models: []*ast.ModelDecl{m, model("User", field("id", "UUID"))},
	}})

	create := lf.APIs["createPost"].Params
	update := lf.APIs["updatePost"].Params
	if len(create) != 2 || create["title"] == 0 || create["slug"] == 0 {
		t.Fatalf("create params = %v", create)
	}
	if len(update) != 2 || update["id"] == 0 || update["title"] == 0 {
		t.Fatalf("update params = %v", update)
	}
}

func TestUpdateAPIsWithParams(t *testing.T) {
	lf := New()
	ff := []*ast.File{{
		Name: "test.luxo",
		APIs: []*ast.ApiDecl{{
			Pos:  pos(),
			Name: "search",
			Params: []*ast.ParamDecl{
				{Name: "query", Type: &ast.TypeRef{Name: "String"}},
				{Name: "limit", Type: &ast.TypeRef{Name: "Int"}},
			},
		}},
	}}

	mustUpdate(t, lf, ff)

	al := lf.APIs["search"]
	if al == nil {
		t.Fatal("search API should exist")
	}
	if al.Params["query"] != 1 || al.Params["limit"] != 2 {
		t.Errorf("params = %v", al.Params)
	}
}

func TestEnsureAPIIDExistingWithNewParam(t *testing.T) {
	lf := New()
	lf.APIs["getUser"] = &APILock{
		ID:     5,
		Params: map[string]int{"id": 1},
	}
	lf.nextAPI = 5

	// Add a new param to existing API
	lf.ensureAPIID("getUser", []string{"id", "includeProfile"})

	al := lf.APIs["getUser"]
	if al.ID != 5 {
		t.Error("ID should be preserved")
	}
	if al.Params["id"] != 1 {
		t.Error("existing param should keep its ID")
	}
	if al.Params["includeProfile"] != 2 {
		t.Errorf("new param = %d, want 2", al.Params["includeProfile"])
	}
}

func TestHasCrudDirective(t *testing.T) {
	// with @crud
	m := model("User")
	m.Directives = []*ast.Directive{{Pos: pos(), Name: "crud"}}
	if !hasCrudDirective(m) {
		t.Error("should detect @crud")
	}

	// without @crud
	m2 := model("Post")
	if hasCrudDirective(m2) {
		t.Error("should not detect @crud on empty directives")
	}

	// with other directive
	m3 := model("Tag")
	m3.Directives = []*ast.Directive{{Pos: pos(), Name: "withAuth"}}
	if hasCrudDirective(m3) {
		t.Error("should not detect @crud for @withAuth")
	}
}

func TestCollectFieldNames(t *testing.T) {
	m := model("User",
		field("id", "Int"),
		field("name", "String"),
		computed("fullName"),
	)

	names := collectFieldNames(m)
	if len(names) != 3 {
		t.Fatalf("expected 3 names, got %d: %v", len(names), names)
	}
	if names[0] != "id" || names[1] != "name" || names[2] != "fullName" {
		t.Errorf("names = %v", names)
	}
}

// --- updateExtends ---

func TestUpdateExtendsAssignsFieldIDs(t *testing.T) {
	lf := New()
	ff := []*ast.File{
		{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{model("User",
				field("id", "Int"),
				field("name", "String"),
			)},
		},
		{
			Name: "origin/post.luxo",
			Models: []*ast.ModelDecl{model("Post",
				field("id", "Int"),
				field("title", "String"),
				field("userId", "Int"),
			)},
			Extends: []*ast.ExtendDecl{
				{Pos: pos(), Name: "User", Fields: []*ast.FieldDecl{
					{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
				}},
			},
		},
	}

	mustUpdate(t, lf, ff)

	ml := lf.Models["User"]
	if ml == nil {
		t.Fatal("expected User ModelLock")
	}
	if ml.Fields["id"] == 0 || ml.Fields["name"] == 0 {
		t.Error("model fields should have IDs")
	}
	if ml.Fields["posts"] == 0 {
		t.Error("extend field 'posts' should have an ID")
	}
	// All IDs distinct
	ids := make(map[int]string)
	for name, id := range ml.Fields {
		if prev, exists := ids[id]; exists {
			t.Errorf("duplicate ID %d for %q and %q", id, prev, name)
		}
		ids[id] = name
	}
}

func TestUpdateExtendsMultipleModules(t *testing.T) {
	lf := New()
	ff := []*ast.File{
		{
			Name:   "origin/user.luxo",
			Models: []*ast.ModelDecl{model("User", field("id", "Int"))},
		},
		{
			Name: "origin/post.luxo",
			Extends: []*ast.ExtendDecl{
				{Name: "User", Fields: []*ast.FieldDecl{
					{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
				}},
			},
		},
		{
			Name: "origin/order.luxo",
			Extends: []*ast.ExtendDecl{
				{Name: "User", Fields: []*ast.FieldDecl{
					{Name: "orders", Type: &ast.TypeRef{Name: "Order", IsList: true}},
				}},
			},
		},
	}

	mustUpdate(t, lf, ff)

	ml := lf.Models["User"]
	if len(ml.Fields) != 3 { // id + posts + orders
		t.Fatalf("expected 3 fields, got %d: %v", len(ml.Fields), ml.Fields)
	}
	if ml.Fields["posts"] == 0 || ml.Fields["orders"] == 0 {
		t.Errorf("extend fields missing: %v", ml.Fields)
	}
}

func TestUpdateExtendsIdempotent(t *testing.T) {
	lf := New()
	ff := []*ast.File{
		{
			Name:   "origin/user.luxo",
			Models: []*ast.ModelDecl{model("User", field("id", "Int"))},
		},
		{
			Name: "origin/post.luxo",
			Extends: []*ast.ExtendDecl{
				{Name: "User", Fields: []*ast.FieldDecl{
					{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
				}},
			},
		},
	}

	mustUpdate(t, lf, ff)
	postsID := lf.Models["User"].Fields["posts"]
	nextID := lf.Models["User"].NextID

	mustUpdate(t, lf, ff)
	if lf.Models["User"].Fields["posts"] != postsID {
		t.Error("posts ID changed after second update")
	}
	if lf.Models["User"].NextID != nextID {
		t.Error("NextID changed after second update")
	}
}

func TestUpdateExtendsComputedReceivesStableID(t *testing.T) {
	lf := New()
	ff := []*ast.File{
		{
			Name:   "origin/user.luxo",
			Models: []*ast.ModelDecl{model("User", field("id", "Int"))},
		},
		{
			Name: "origin/post.luxo",
			Extends: []*ast.ExtendDecl{
				{Name: "User", Fields: []*ast.FieldDecl{
					{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
					{Name: "postCount", Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{}},
				}},
			},
		},
	}

	mustUpdate(t, lf, ff)
	ml := lf.Models["User"]
	if ml.Fields["postCount"] == 0 {
		t.Error("computed extend field should get ID")
	}
	if ml.Fields["posts"] == 0 {
		t.Error("non-computed extend field should get ID")
	}
}

func TestUpdateExtendsParentNotDeclared(t *testing.T) {
	// Extend targets a model not defined in current files
	lf := New()
	ff := []*ast.File{
		{
			Name: "origin/post.luxo",
			Extends: []*ast.ExtendDecl{
				{Name: "User", Fields: []*ast.FieldDecl{
					{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
				}},
			},
		},
	}

	mustUpdate(t, lf, ff)

	ml := lf.Models["User"]
	if ml == nil {
		t.Fatal("User ModelLock should be created for extend even without model decl")
	}
	if ml.Fields["posts"] == 0 {
		t.Error("posts should have ID")
	}
}

func TestEmptyReservedOmitted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")

	lf := New()
	lf.Models["User"] = &ModelLock{
		NextID: 2,
		Fields: map[string]int{"id": 1},
	}
	lf.Save(path)

	data, _ := os.ReadFile(path)
	// Empty reserved should be omitted (omitempty)
	var raw map[string]json.RawMessage
	json.Unmarshal(data, &raw)

	var models map[string]json.RawMessage
	json.Unmarshal(raw["models"], &models)

	var userRaw map[string]json.RawMessage
	json.Unmarshal(models["User"], &userRaw)

	if _, ok := userRaw["reserved"]; ok {
		t.Error("Empty reserved should be omitted from JSON")
	}
}

func TestUpdateTypesNewType(t *testing.T) {
	lf := New()
	files := []*ast.File{{
		Name: "origin/auth.luxo",
		Types: []*ast.TypeDecl{{
			Name: "AuthPayload",
			Fields: []*ast.FieldDecl{
				field("token", "String"),
				field("expiresAt", "DateTime"),
			},
		}},
	}}

	lf.updateTypes(files)

	ml, ok := lf.Types["AuthPayload"]
	if !ok {
		t.Fatal("Types should contain AuthPayload")
	}
	if len(ml.Fields) != 2 {
		t.Fatalf("want 2 fields, got %d", len(ml.Fields))
	}
	if ml.Fields["token"] != 1 {
		t.Errorf("token ID = %d, want 1", ml.Fields["token"])
	}
	if ml.Fields["expiresAt"] != 2 {
		t.Errorf("expiresAt ID = %d, want 2", ml.Fields["expiresAt"])
	}
	if ml.NextID != 3 {
		t.Errorf("NextID = %d, want 3", ml.NextID)
	}
}

func TestUpdateTypesPreservesExistingIDs(t *testing.T) {
	lf := New()
	lf.Types = map[string]*ModelLock{
		"AuthPayload": {
			NextID: 3,
			Fields: map[string]int{"token": 1, "expiresAt": 2},
		},
	}

	// Same fields + a new one
	files := []*ast.File{{
		Name: "origin/auth.luxo",
		Types: []*ast.TypeDecl{{
			Name: "AuthPayload",
			Fields: []*ast.FieldDecl{
				field("token", "String"),
				field("expiresAt", "DateTime"),
				field("refreshToken", "String"),
			},
		}},
	}}

	lf.updateTypes(files)

	ml := lf.Types["AuthPayload"]
	if ml.Fields["token"] != 1 {
		t.Errorf("token ID should stay 1, got %d", ml.Fields["token"])
	}
	if ml.Fields["expiresAt"] != 2 {
		t.Errorf("expiresAt ID should stay 2, got %d", ml.Fields["expiresAt"])
	}
	if ml.Fields["refreshToken"] != 3 {
		t.Errorf("refreshToken ID = %d, want 3", ml.Fields["refreshToken"])
	}
	if ml.NextID != 4 {
		t.Errorf("NextID = %d, want 4", ml.NextID)
	}
}

func TestUpdateTypesMultipleTypes(t *testing.T) {
	lf := New()
	files := []*ast.File{{
		Name: "origin/auth.luxo",
		Types: []*ast.TypeDecl{
			{
				Name: "AuthPayload",
				Fields: []*ast.FieldDecl{
					field("token", "String"),
				},
			},
			{
				Name: "PaginationInfo",
				Fields: []*ast.FieldDecl{
					field("total", "Int"),
					field("page", "Int"),
				},
			},
		},
	}}

	lf.updateTypes(files)

	if _, ok := lf.Types["AuthPayload"]; !ok {
		t.Error("missing AuthPayload")
	}
	if _, ok := lf.Types["PaginationInfo"]; !ok {
		t.Error("missing PaginationInfo")
	}
	pi := lf.Types["PaginationInfo"]
	if pi.Fields["total"] != 1 || pi.Fields["page"] != 2 {
		t.Errorf("PaginationInfo fields wrong: %+v", pi.Fields)
	}
}

func TestUpdateTypesNilTypesMap(t *testing.T) {
	lf := New()
	lf.Types = nil // explicitly nil

	files := []*ast.File{{
		Name: "origin/auth.luxo",
		Types: []*ast.TypeDecl{{
			Name: "Token",
			Fields: []*ast.FieldDecl{
				field("value", "String"),
			},
		}},
	}}

	lf.updateTypes(files)

	if lf.Types == nil {
		t.Fatal("Types should be initialized")
	}
	if _, ok := lf.Types["Token"]; !ok {
		t.Fatal("missing Token type")
	}
}

func TestUpdateAPIsIncludesInternalClusterEndpoints(t *testing.T) {
	lf := New()
	user := model("User", field("id", "Int"))
	user.Directives = []*ast.Directive{{Name: "crud"}}
	post := model("Post", field("id", "Int"), field("userId", "Int"))
	post.Directives = []*ast.Directive{{Name: "crud"}}
	allFiles := []*ast.File{
		{Name: "origin/user.luxo", Models: []*ast.ModelDecl{user}},
		{
			Name:   "origin/post.luxo",
			Models: []*ast.ModelDecl{post},
			Extends: []*ast.ExtendDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{{
					Name: "posts",
					Type: &ast.TypeRef{Name: "Post", IsList: true},
				}},
			}},
		},
	}

	lf.updateAPIs(allFiles)
	for _, name := range []string{"svc:batchLoad:User", "svc:batchLoad:Post", "svc:resolve:Post:userId"} {
		entry := lf.APIs[name]
		if entry == nil {
			t.Fatalf("missing internal API %s", name)
		}
		if entry.Params["keys"] != 1 {
			t.Errorf("%s keys field ID = %d, want 1", name, entry.Params["keys"])
		}
	}
	if got := lf.APIs["svc:resolve:Post:userId"].Params["shape"]; got != 2 {
		t.Fatalf("resolver shape field ID = %d, want 2", got)
	}
}

func TestUpdateAPIsIncludesNamedLoadEndpoint(t *testing.T) {
	lf := New()
	files := []*ast.File{{
		Name: "origin/post.luxo",
		APIs: []*ast.ApiDecl{{
			Name: "findAuthors",
			Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
				Args: []*ast.NamedArg{
					{Name: "tenantId", Value: &ast.Ident{Name: "tenantId"}},
					{Name: "email", Value: &ast.Ident{Name: "email"}},
				},
			}}}},
		}},
	}}

	lf.updateAPIs(files)
	entry := lf.APIs["svc:load:User:tenantId:email"]
	if entry == nil {
		t.Fatal("missing named load endpoint")
	}
	if entry.Params["tenantId"] != 1 || entry.Params["email"] != 2 {
		t.Fatalf("named load param IDs = %v", entry.Params)
	}
}

func TestFederationForeignKey(t *testing.T) {
	listField := &ast.FieldDecl{Type: &ast.TypeRef{Name: "Post", IsList: true}}
	if got := federationForeignKey("User", "id", listField); got != "userId" {
		t.Fatalf("list foreign key = %q", got)
	}
	if got := federationForeignKey("User", "id", &ast.FieldDecl{Type: &ast.TypeRef{Name: "Profile"}}); got != "id" {
		t.Fatalf("single foreign key = %q", got)
	}
	explicit := &ast.FieldDecl{
		Type: &ast.TypeRef{Name: "Post", IsList: true},
		Directives: []*ast.Directive{{
			Name: "by",
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "authorId"}}},
		}},
	}
	if got := federationForeignKey("User", "id", explicit); got != "authorId" {
		t.Fatalf("explicit foreign key = %q", got)
	}
	explicit.Directives = append([]*ast.Directive{{Name: "hasMany"}, {Name: "by"}}, explicit.Directives...)
	if got := federationForeignKey("User", "id", explicit); got != "authorId" {
		t.Fatalf("unrelated or empty directives hid the explicit foreign key: %q", got)
	}
	invalidExplicit := &ast.FieldDecl{
		Type:       &ast.TypeRef{Name: "Post", IsList: true},
		Directives: []*ast.Directive{{Name: "by", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "authorId"}}}}},
	}
	if got := federationForeignKey("User", "id", invalidExplicit); got != "userId" {
		t.Fatalf("invalid explicit foreign key fallback = %q", got)
	}
	if got := lowerFirst(""); got != "" {
		t.Fatalf("lowerFirst(empty) = %q", got)
	}
}

func TestInternalAPIHelperBoundaries(t *testing.T) {
	service := &ast.FnDecl{
		Name:       "syncUser",
		Directives: []*ast.Directive{{Name: "deprecated"}, {Name: "service"}},
		Params:     []*ast.ParamDecl{{Name: "id"}},
	}
	regular := &ast.FnDecl{Name: "localOnly"}
	lf := New()
	lf.updateAPIs([]*ast.File{{Functions: []*ast.FnDecl{service, regular}}})
	if entry := lf.APIs["svc:syncUser"]; entry == nil || entry.Params["id"] != 1 {
		t.Fatalf("service API = %#v", entry)
	}
	if lf.APIs["svc:localOnly"] != nil || !hasServiceDirective(service) || hasServiceDirective(regular) {
		t.Fatal("service directive detection failed")
	}

	if namedLoadArgNames([]*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}}) != nil {
		t.Fatal("positional load arguments were accepted")
	}
	if got := modelPrimaryKeyName(&ast.ModelDecl{Fields: []*ast.FieldDecl{{Name: "key", Directives: []*ast.Directive{{Name: "id"}}}}}); got != "key" {
		t.Fatalf("directed primary key = %q", got)
	}
	if got := modelPrimaryKeyName(&ast.ModelDecl{Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "jobKey", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "serial"}}},
	}}); got != "jobKey" {
		t.Fatalf("serial primary key = %q", got)
	}
	if got := modelPrimaryKeyName(&ast.ModelDecl{Fields: []*ast.FieldDecl{{Name: "id"}}}); got != "id" {
		t.Fatalf("conventional primary key = %q", got)
	}
	if got := modelPrimaryKeyName(&ast.ModelDecl{}); got != "id" {
		t.Fatalf("fallback primary key = %q", got)
	}
	listField := &ast.FieldDecl{Type: &ast.TypeRef{Name: "Post", IsList: true}}
	if got := federationForeignKey("User", "", listField); got != "userId" {
		t.Fatalf("empty primary-key fallback = %q", got)
	}
	if upperFirst("") != "" || upperFirst("über") != "Über" || lowerFirst("Üser") != "üser" {
		t.Fatal("identifier case conversion failed")
	}
	if name, params := crudAPIContract("User", "unknown", &ast.ModelDecl{}, nil); name != "" || params != nil {
		t.Fatalf("unknown CRUD contract = %q, %#v", name, params)
	}
}

func TestNamedLoadDiscoveryRejectsInvalidCallsAndDeduplicates(t *testing.T) {
	validCall := func() ast.Expr {
		return &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
			Args: []*ast.NamedArg{{Name: "email", Value: &ast.Ident{Name: "email"}}},
		}
	}
	invalid := []ast.Expr{
		&ast.Literal{},
		&ast.CallExpr{Func: &ast.Ident{Name: "load"}},
		&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"}},
		&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Literal{}, Field: "load"}},
		&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{}, Field: "load"}},
		&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}}},
	}
	statements := make([]ast.Stmt, 0, len(invalid)+2)
	for _, expr := range invalid {
		statements = append(statements, &ast.ExprStmt{Expr: expr})
	}
	statements = append(statements, &ast.ExprStmt{Expr: validCall()}, &ast.ExprStmt{Expr: validCall()})
	lf := New()
	lf.updateNamedLoadAPIs([]*ast.File{
		{APIs: []*ast.ApiDecl{{Body: &ast.Block{Stmts: statements}}}},
		{Functions: []*ast.FnDecl{{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: validCall()}}}}}},
	})
	if len(lf.APIs) != 1 || lf.APIs["svc:load:User:email"] == nil {
		t.Fatalf("named load APIs = %#v", lf.APIs)
	}
}
