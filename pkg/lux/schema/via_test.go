package schema

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestViaPathMetadataSurvivesSchemaRoundTrip(t *testing.T) {
	const input = `{"models":{"User":{"name":"User","module":"accounts","fields":[{"id":3,"name":"teams","type":"Model","typeName":"Team","isList":true,"relation":true,"relationKind":"via","localKey":"id"}],"viaPaths":{"teams":{"collection":"memberships","member":"team"}}}}}`
	var decoded Schema
	if err := json.Unmarshal([]byte(input), &decoded); err != nil {
		t.Fatal(err)
	}
	s := New()
	if err := s.RegisterModel(decoded.Models["User"]); err != nil {
		t.Fatal(err)
	}
	encoded, err := s.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	model := s.Models["User"]
	if model.Fields[0].RelationKind != RelationVia || model.ViaPaths["teams"] != (ViaPath{Collection: "memberships", Member: "team"}) ||
		!strings.Contains(string(encoded), `"viaPaths":{"teams":{"collection":"memberships","member":"team"}}`) {
		t.Fatalf("schema lost the via path: %s", encoded)
	}
}

func viaTestSchema(t testing.TB) *Schema {
	t.Helper()
	s := New()
	for _, model := range []*Model{
		{Name: "User", Module: "accounts", ViaPaths: map[string]ViaPath{"teams": {Collection: "memberships", Member: "team"}}, Fields: []Field{
			{ID: 1, Name: "external", Type: FieldString},
			{ID: 2, Name: "memberships", Type: FieldModel, TypeName: "Membership", Relation: true, IsList: true, RelationKind: RelationHasMany, LocalKey: "external", RemoteKey: "account", Directives: []string{"by"}},
			{ID: 3, Name: "teams", Type: FieldModel, TypeName: "Team", Relation: true, IsList: true, RelationKind: RelationVia, LocalKey: "external"},
		}},
		{Name: "Membership", Module: "accounts", Fields: []Field{
			{ID: 1, Name: "account", Type: FieldString},
			{ID: 2, Name: "teamKey", Type: FieldUUID},
			{ID: 3, Name: "team", Type: FieldModel, TypeName: "Team", Relation: true, Nullable: true, RelationKind: RelationBelongsTo, LocalKey: "teamKey", RemoteKey: "id"},
			{ID: 4, Name: "note", Type: FieldModel, TypeName: "Note", Relation: true, RelationKind: RelationHasOne, LocalKey: "id", RemoteKey: "membership"},
		}},
		{Name: "Team", Module: "accounts", Fields: []Field{
			{ID: 1, Name: "id", Type: FieldUUID},
			{ID: 2, Name: "manager", Type: FieldModel, TypeName: "Manager", Relation: true, RelationKind: RelationBelongsTo, LocalKey: "managerId", RemoteKey: "id"},
		}},
		{Name: "Manager", Module: "accounts", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}}},
		{Name: "Note", Module: "accounts", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}}},
	} {
		if err := s.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RegisterType(&TypeDecl{Name: "UserResult", Fields: []Field{{ID: 1, Name: "account", Type: FieldModel, TypeName: "User"}}}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestViaSelectionCollectsOnlySelectedJoins(t *testing.T) {
	s := viaTestSchema(t)
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		root, fields string
		models       []string
	}{
		{"User", "external", nil},
		{"User", "teams { id }", []string{"Membership", "Team"}},
		{"User", "teams { manager { id } }", []string{"Membership", "Team", "Manager"}},
		{"User", "teams", []string{"Membership", "Team", "Manager"}},
		{"User", "memberships { team { id } }, teams { id }", []string{"Membership", "Team"}},
		{"UserResult", "account { teams { id } }", []string{"Membership", "Team"}},
	} {
		t.Run(tc.root+"/"+tc.fields, func(t *testing.T) {
			plan, err := s.PrepareSelectionDependencies(tc.root)
			if err != nil {
				t.Fatal(err)
			}
			selected, err := selection.Parse(tc.fields)
			if err != nil {
				t.Fatal(err)
			}
			got, err := plan.AppendSources(nil, selected)
			want := make([]ComputedSource, 0, len(tc.models))
			for _, model := range tc.models {
				want = append(want, ComputedSource{Model: model, Module: "accounts"})
			}
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("got %v / %v, want %v", got, err, want)
			}
		})
	}
}

func TestViaSelectionSupportsSameModelInBothHops(t *testing.T) {
	s := viaTestSchema(t)
	user := s.Models["User"]
	user.Fields[1].TypeName = "User"
	user.Fields[2].TypeName = "User"
	user.Fields = append(user.Fields, Field{ID: 4, Name: "team", Type: FieldModel, TypeName: "User", Relation: true,
		RelationKind: RelationHasOne, LocalKey: "external", RemoteKey: "external"})
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	plan, err := s.PrepareSelectionDependencies("User")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := selection.Parse("teams { teams { external } }")
	if err != nil {
		t.Fatal(err)
	}
	want := []ComputedSource{{Model: "User", Module: "accounts"}}
	found, err := plan.AppendSources(nil, fields)
	if err != nil || !slices.Equal(found, want) {
		t.Fatalf("duplicate or missing self read: %v / %v", found, err)
	}
	cycle := &selection.Field{Name: "teams"}
	cycle.Children = []*selection.Field{cycle}
	if _, err := plan.AppendSources(nil, []*selection.Field{cycle}); err == nil || !strings.Contains(err.Error(), "depth exceeds 32") {
		t.Fatalf("accepted cyclic via selection: %v", err)
	}
}

func TestViaSelectionRejectsMalformedChildrenAndRollsBack(t *testing.T) {
	s := viaTestSchema(t)
	plan, err := s.PrepareSelectionDependencies("User")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		child   *selection.Field
		message string
	}{
		{nil, "nil cache dependency selection on Team"},
		{&selection.Field{Name: "absent"}, "unknown cache dependency selection Team.absent"},
		{&selection.Field{Name: "id", Children: []*selection.Field{{Name: "absent"}}}, "scalar id has children"},
	} {
		dst := make([]ComputedSource, 1, 4)
		dst[0] = ComputedSource{Model: "Existing"}
		fields := []*selection.Field{{Name: "teams", Children: []*selection.Field{tc.child}}}
		got, err := plan.AppendSources(dst, fields)
		if err == nil || !strings.Contains(err.Error(), tc.message) || !slices.Equal(got, dst) {
			t.Fatalf("did not restore previous sources: %v / %v", got, err)
		}
	}
}

func TestViaPathRejectsInvalidRegistrationMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		edit         func(*Schema)
	}{
		{"missing path", "missing", func(s *Schema) { s.Models["User"].ViaPaths = nil }},
		{"orphan path", "absent", func(s *Schema) { s.Models["User"].ViaPaths["absent"] = ViaPath{} }},
		{"path on scalar", "external", func(s *Schema) { s.Models["User"].ViaPaths["external"] = ViaPath{} }},
		{"invalid output", "list relation", func(s *Schema) { s.Models["User"].Fields[2].IsList = false }},
		{"nullable output", "list relation", func(s *Schema) { s.Models["User"].Fields[2].Nullable = true }},
		{"computed output", "list relation", func(s *Schema) { s.Models["User"].Fields[2].Computed = true }},
		{"foreign output owner", "module", func(s *Schema) { s.Models["User"].Fields[2].Module = "other" }},
		{"wrong output target module", "module", func(s *Schema) { s.Models["User"].Fields[2].TargetModule = "other" }},
		{"unexpected direct remote key", "remote key", func(s *Schema) { s.Models["User"].Fields[2].RemoteKey = "id" }},
		{"wrong output local key", "local key", func(s *Schema) { s.Models["User"].Fields[2].LocalKey = "unused" }},
		{"missing collection", "collection", func(s *Schema) { s.Models["User"].ViaPaths["teams"] = ViaPath{Collection: "unknown", Member: "team"} }},
		{"collection is scalar", "direct list", func(s *Schema) { s.Models["User"].Fields[1].IsList = false }},
		{"inaccessible collection", "direct list", func(s *Schema) { s.Models["User"].Fields[1].Directives = []string{"hidden"} }},
		{"collection is a projection", "direct list", func(s *Schema) {
			fields := s.Models["User"].Fields
			fields[1].RelationKind = RelationVia
			fields[1], fields[2] = fields[2], fields[1]
		}},
		{"intermediate model missing", "Membership", func(s *Schema) { delete(s.Models, "Membership") }},
		{"intermediate foreign", "module", func(s *Schema) { s.Models["Membership"].Module = "outside" }},
		{"collection declaration foreign", "module", func(s *Schema) { s.Models["User"].Fields[1].Module = "outside" }},
		{"collection has no key metadata", "key", func(s *Schema) { s.Models["User"].Fields[1].LocalKey = "" }},
		{"missing member", "member", func(s *Schema) {
			s.Models["User"].ViaPaths["teams"] = ViaPath{Collection: "memberships", Member: "unknown"}
		}},
		{"member is a list", "direct single", func(s *Schema) { s.Models["Membership"].Fields[2].IsList = true }},
		{"internal member", "direct single", func(s *Schema) { s.Models["Membership"].Fields[2].Directives = []string{"internal"} }},
		{"conditionally visible member", "direct single", func(s *Schema) { s.Models["Membership"].Fields[2].Directives = []string{"visible"} }},
		{"member is a projection", "direct single", func(s *Schema) { s.Models["Membership"].Fields[2].RelationKind = RelationVia }},
		{"member has no key metadata", "key", func(s *Schema) { s.Models["Membership"].Fields[2].RemoteKey = "" }},
		{"wrong target", "Team", func(s *Schema) { s.Models["Membership"].Fields[2].TypeName = "Manager" }},
		{"unregistered target", "Team", func(s *Schema) { delete(s.Models, "Team") }},
		{"foreign target", "module", func(s *Schema) { s.Models["Team"].Module = "outside" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := viaTestSchema(t)
			tc.edit(s)
			plan, err := s.PrepareSelectionDependencies("User")
			if err == nil || plan != nil || !strings.Contains(err.Error(), "User.") || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("cache startup accepted %s: %v / %v", tc.name, plan, err)
			}
			err = s.Prepare()
			if tc.name == "member is a projection" && err != nil && strings.Contains(err.Error(), "Membership.team") && strings.Contains(err.Error(), "list relation") {
				return
			}
			if err == nil || !strings.Contains(err.Error(), "User.") || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("schema startup accepted %s: %v", tc.name, err)
			}
		})
	}
}

func TestViaSchemaAssemblesFragmentsBeforeResolving(t *testing.T) {
	for _, viaFirst := range []bool{false, true} {
		s := viaTestSchema(t)
		full := s.Models["User"]
		delete(s.Models, full.Name)
		owner := &Model{Name: full.Name, Module: full.Module, Fields: slices.Clone(full.Fields[:2])}
		projected := &Model{Name: full.Name, Fields: slices.Clone(full.Fields[2:]), ViaPaths: full.ViaPaths}
		parts := []*Model{owner, projected}
		if viaFirst {
			slices.Reverse(parts)
		}
		for _, part := range parts {
			if err := s.RegisterModel(part); err != nil {
				t.Fatalf("rejected model fragment before startup, via first %v: %v", viaFirst, err)
			}
		}
		if err := s.RegisterModel(&Model{Name: full.Name, Fields: []Field{{ID: 4, Name: "label", Type: FieldString}}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Prepare(); err != nil {
			t.Fatalf("resolved an incomplete model instead of its merged fields: %v", err)
		}
		got := s.Models[full.Name]
		if got.ViaPaths["teams"] != full.ViaPaths["teams"] || len(got.Fields) != 4 || got.Module != full.Module {
			t.Fatalf("fragments lost via metadata: %+v", got)
		}
	}
}

func TestViaSchemaRejectsMetadataFromWrongDeclaration(t *testing.T) {
	t.Run("orphaned fragment metadata", func(t *testing.T) {
		s := viaTestSchema(t)
		fragment := &Model{Name: "User", ViaPaths: map[string]ViaPath{"absent": {Collection: "memberships", Member: "team"}}}
		if err := s.RegisterModel(fragment); err != nil {
			t.Fatal(err)
		}
		if err := s.Prepare(); err == nil || !strings.Contains(err.Error(), "User.absent does not identify a via field") {
			t.Fatalf("prepare swallowed invalid fragment metadata: %v", err)
		}
	})
	t.Run("type cannot declare via", func(t *testing.T) {
		s := viaTestSchema(t)
		if err := s.RegisterType(&TypeDecl{Name: "Result", Fields: []Field{
			{ID: 1, Name: "teams", Type: FieldModel, TypeName: "Team", IsList: true, Relation: true, RelationKind: RelationVia},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Prepare(); err == nil || !strings.Contains(err.Error(), "Result.teams must declare a model list relation") {
			t.Fatalf("prepare accepted a via relation on a type: %v", err)
		}
		if _, err := s.PrepareSelectionDependencies("Result"); err == nil || !strings.Contains(err.Error(), "Result.teams must declare a model list relation") {
			t.Fatalf("cache startup accepted a via relation on a type: %v", err)
		}
	})
}

func TestViaSelectionWarmReuseAndFieldSize(t *testing.T) {
	type originalField struct {
		sourceID int
		child    *dependencyNode
	}
	if unsafe.Sizeof(dependencyField{}) != unsafe.Sizeof(originalField{}) {
		t.Fatalf("via enlarged the dependency descriptor to %d bytes", unsafe.Sizeof(dependencyField{}))
	}
	s := viaTestSchema(t)
	plan, err := s.PrepareSelectionDependencies("User")
	if err != nil {
		t.Fatal(err)
	}
	// A prepared plan owns its source list and does not reread the schema.
	s.Models["User"].ViaPaths["teams"] = ViaPath{}
	fields, err := selection.Parse("teams { id }")
	if err != nil {
		t.Fatal(err)
	}
	dst := make([]ComputedSource, 0, 2)
	if got := testing.AllocsPerRun(100, func() {
		selected, err := plan.AppendSources(dst, fields)
		if err != nil || len(selected) != 2 || selected[0].Model != "Membership" || selected[1].Model != "Team" {
			t.Fatalf("snapshot plan changed: %v / %v", selected, err)
		}
	}); got != 0 {
		t.Fatalf("warm via dependency collection allocated %g times", got)
	}
}

func TestViaPathMergeTracksFieldReplacement(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field Field
		path  ViaPath
		want  bool
	}{
		{"renamed by ID", Field{ID: 3, Name: "groups", RelationKind: RelationVia}, ViaPath{Collection: "links", Member: "group"}, true},
		{"same name with new ID", Field{ID: 9, Name: "teams", RelationKind: RelationVia}, ViaPath{Collection: "links", Member: "group"}, true},
		{"replacement is direct", Field{ID: 3, Name: "teams", RelationKind: RelationHasMany}, ViaPath{}, false},
		{"new via has no path", Field{ID: 3, Name: "teams", RelationKind: RelationVia}, ViaPath{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := viaTestSchema(t)
			old := s.Models["User"]
			incoming := &Model{Name: "User", Fields: []Field{tc.field}}
			if tc.path.Collection != "" {
				incoming.ViaPaths = map[string]ViaPath{tc.field.Name: tc.path}
			}
			if err := s.RegisterModel(incoming); err != nil {
				t.Fatal(err)
			}
			got := s.Models["User"].ViaPaths
			path, exists := got[tc.field.Name]
			if exists != tc.want || (exists && path != tc.path) || len(got) != len(incoming.ViaPaths) && tc.want {
				t.Fatalf("wrong replacement metadata: %v", got)
			}
			if _, stale := got["teams"]; stale && (!tc.want || tc.field.Name != "teams") {
				t.Fatalf("old field metadata left behind: %v", got)
			}
			if old.ViaPaths["teams"].Member != "team" {
				t.Fatal("merging mutated the prior schema")
			}
		})
	}
}

func TestViaSelectionPreservesSealedCaseLeaves(t *testing.T) {
	s := viaTestSchema(t)
	if err := s.RegisterSealed(&Sealed{Name: "Outcome", Variants: []Variant{
		{ID: 1, Name: "Value", Fields: []Param{{ID: 1, Name: "user", Type: FieldModel, TypeName: "User"}}},
		{ID: 2, Name: "Pending"},
	}}); err != nil {
		t.Fatal(err)
	}
	plan, err := s.PrepareSelectionDependencies("Outcome")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := selection.Parse("Value { user { teams { id } } }")
	if err != nil {
		t.Fatal(err)
	}
	want := []ComputedSource{{Model: "Membership", Module: "accounts"}, {Model: "Team", Module: "accounts"}}
	found, err := plan.AppendSources(nil, fields)
	if err != nil || !slices.Equal(found, want) {
		t.Fatalf("explicit Via under a case lost a source: %v / %v", found, err)
	}
	found, err = plan.AppendSources(nil, []*selection.Field{{Name: "Value"}})
	if err != nil || len(found) != 0 {
		t.Fatalf("case tag loaded payload sources: %v / %v", found, err)
	}
	found, err = plan.AppendSources(nil, nil)
	if err != nil || !slices.Contains(found, want[0]) || !slices.Contains(found, want[1]) {
		t.Fatalf("implicit sealed projection lost via closure: %v / %v", found, err)
	}
}

func TestProjectedViaMetadataCannotOverwriteOwner(t *testing.T) {
	s := viaTestSchema(t)
	owner := s.Models["User"]
	original := owner.ViaPaths["teams"]
	projection := &Model{Name: "User", Fields: []Field{*owner.FieldByName("teams")},
		ViaPaths: map[string]ViaPath{"teams": {Collection: "other", Member: "team"}},
	}
	if err := s.RegisterModelExtension(projection); err != nil {
		t.Fatal(err)
	}
	if err := s.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := s.Models["User"].ViaPaths["teams"]; got != original {
		t.Fatalf("registered projection changed the owner's path from %v to %v", original, got)
	}
}
