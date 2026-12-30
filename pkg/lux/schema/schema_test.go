package schema

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestNew(t *testing.T) {
	s := New()
	if s.Models == nil {
		t.Fatal("Models map should be initialized")
	}
	if s.APIs == nil {
		t.Fatal("APIs map should be initialized")
	}
	if len(s.Models) != 0 {
		t.Error("Models should be empty")
	}
	if len(s.APIs) != 0 {
		t.Error("APIs should be empty")
	}
}

func TestComputedSourcesSurviveSchemaRoundTrip(t *testing.T) {
	var source Schema
	err := json.Unmarshal([]byte(`{"models":{"User":{"name":"User","fields":[{"id":2,"name":"postCount","type":"Int","computed":true}],"computedSources":{"postCount":{"model":"Post","module":"blog"}}}}}`), &source)
	if err != nil {
		t.Fatal(err)
	}
	s := New()
	s.RegisterModel(source.Models["User"])
	s.RegisterModel(&Model{Name: "User", Fields: []Field{{ID: 3, Name: "name", Type: FieldString}}})
	encoded, err := s.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"computedSources":{"postCount":{"model":"Post","module":"blog"}}`) {
		t.Fatalf("schema dropped aggregate dependency: %s", encoded)
	}
}

func TestComputedSourceMergeTracksFieldReplacement(t *testing.T) {
	for _, test := range []struct {
		name   string
		field  Field
		source ComputedSource
		want   bool
	}{
		{"same name new ID", Field{ID: 7, Name: "count", Type: FieldInt, Computed: true}, ComputedSource{Model: "Comment", Module: "blog"}, true},
		{"same ID new name", Field{ID: 2, Name: "other", Type: FieldInt, Computed: true}, ComputedSource{Model: "Comment", Module: "blog"}, true},
		{"scalar replaces aggregate", Field{ID: 2, Name: "count", Type: FieldInt}, ComputedSource{Model: "Comment"}, false},
		{"missing source replaces aggregate", Field{ID: 2, Name: "count", Type: FieldInt, Computed: true}, ComputedSource{}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			old := &Model{Name: "User", Fields: []Field{{ID: 2, Name: "count", Type: FieldInt, Computed: true}},
				ComputedSources: map[string]ComputedSource{"count": {Model: "Post", Module: "blog"}}}
			incoming := &Model{Name: "User", Module: "blog", Fields: []Field{test.field}}
			if test.source.Model != "" {
				incoming.ComputedSources = map[string]ComputedSource{test.field.Name: test.source}
			}
			s := New()
			s.RegisterModel(old)
			s.RegisterModel(incoming)
			got, ok := s.Models["User"].ComputedSources[test.field.Name]
			wantCount := 0
			if test.want {
				wantCount = 1
			}
			if ok != test.want || (ok && got != test.source) || len(s.Models["User"].ComputedSources) != wantCount {
				t.Fatalf("stale aggregate source: %v", s.Models["User"].ComputedSources)
			}
			if old.ComputedSources["count"].Model != "Post" {
				t.Fatal("merging mutated an earlier schema snapshot")
			}
		})
	}
}

func TestComputedSourceMergeAddsFirstAggregate(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{Name: "User", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}}})
	s.RegisterModel(&Model{Name: "User", Fields: []Field{{ID: 2, Name: "count", Type: FieldInt, Computed: true}},
		ComputedSources: map[string]ComputedSource{"count": {Model: "Post"}}})
	if s.Models["User"].ComputedSources["count"].Model != "Post" {
		t.Fatal("new aggregate dependency was not registered")
	}
}

func TestRegisterModel(t *testing.T) {
	s := New()
	m := &Model{
		Name: "User",
		Fields: []Field{
			{ID: 1, Name: "id", Type: FieldInt},
			{ID: 2, Name: "name", Type: FieldString},
			{ID: 5, Name: "email", Type: FieldString},
		},
	}
	s.RegisterModel(m)

	// Model is registered
	got := s.Models["User"]
	if got == nil {
		t.Fatal("User model should be registered")
	}

	// byID index works
	f := got.FieldByID(1)
	if f == nil || f.Name != "id" {
		t.Errorf("FieldByID(1) = %v, want id", f)
	}
	f = got.FieldByID(5)
	if f == nil || f.Name != "email" {
		t.Errorf("FieldByID(5) = %v, want email", f)
	}

	// byName index works
	f = got.FieldByName("name")
	if f == nil || f.ID != 2 {
		t.Errorf("FieldByName(name) = %v, want ID 2", f)
	}

	// Non-existent returns nil
	if got.FieldByID(999) != nil {
		t.Error("FieldByID(999) should be nil")
	}
	if got.FieldByName("missing") != nil {
		t.Error("FieldByName(missing) should be nil")
	}

	// JSONPrefix pre-computed
	f = got.FieldByName("id")
	if string(f.JSONPrefix) != `"id":` {
		t.Errorf("JSONPrefix = %q, want %q", f.JSONPrefix, `"id":`)
	}
	f = got.FieldByName("email")
	if string(f.JSONPrefix) != `"email":` {
		t.Errorf("JSONPrefix = %q, want %q", f.JSONPrefix, `"email":`)
	}
}

func TestRegisterModelOverwrite(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{Name: "A", Fields: []Field{{ID: 1, Name: "x", Type: FieldInt}}})
	s.RegisterModel(&Model{Name: "A", Fields: []Field{{ID: 1, Name: "y", Type: FieldString}}})
	if s.Models["A"].FieldByName("y") == nil {
		t.Error("second registration should overwrite first")
	}
}

func TestRegisterModelMergesFederationStub(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{
		Name:   "User",
		Module: "user",
		Fields: []Field{
			{ID: 1, Name: "key", Type: FieldUUID, PrimaryKey: true},
			{ID: 2, Name: "name", Type: FieldString},
		},
	})
	s.RegisterModel(&Model{
		Name: "User",
		Fields: []Field{{
			ID: 10, Name: "posts", Type: FieldModel, TypeName: "Post",
			Relation: true, IsList: true, Module: "post", ForeignKey: "userKey",
		}},
	})

	model := s.Models["User"]
	if model.Module != "user" || len(model.Fields) != 3 {
		t.Fatalf("merged model = %#v", model)
	}
	if model.PrimaryKeyField() == nil || model.PrimaryKeyField().Name != "key" {
		t.Fatalf("merged primary key = %#v", model.PrimaryKeyField())
	}
	if model.FieldByName("posts") == nil || model.FieldByName("name") == nil {
		t.Fatalf("merged fields = %#v", model.Fields)
	}
}

func TestRegisterModelMergesIncomingMetadata(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{
		Name:        "User",
		Module:      "user",
		Description: "Original description",
		Directives:  []string{"cache"},
	})
	s.RegisterModel(&Model{
		Name:        "User",
		Description: "Merged description",
		Directives:  []string{"auth"},
	})

	model := s.Models["User"]
	if model.Module != "user" || model.Description != "Merged description" {
		t.Fatalf("merged metadata = %#v", model)
	}
	if len(model.Directives) != 1 || model.Directives[0] != "auth" {
		t.Fatalf("merged directives = %#v", model.Directives)
	}
}

func TestRegisterAPI(t *testing.T) {
	s := New()
	a := &API{ID: 1, Name: "getUser", Module: "user", ReturnType: "User"}
	s.RegisterAPI(a)

	got := s.APIs["getUser"]
	if got == nil {
		t.Fatal("API should be registered")
	}
	if got.ID != 1 || got.Module != "user" || got.ReturnType != "User" {
		t.Errorf("API fields mismatch: %+v", got)
	}
}

func TestFieldTypeMarshalJSON(t *testing.T) {
	tests := []struct {
		ft   FieldType
		want string
	}{
		{FieldInt, `"Int"`},
		{FieldFloat, `"Float"`},
		{FieldString, `"String"`},
		{FieldBool, `"Boolean"`},
		{FieldDateTime, `"DateTime"`},
		{FieldDuration, `"Duration"`},
		{FieldBytes, `"Bytes"`},
		{FieldEnum, `"Enum"`},
		{FieldModel, `"Model"`},
		{FieldUUID, `"UUID"`},
		{FieldDecimal, `"Decimal"`},
		{FieldJSON, `"JSON"`},
	}
	for _, tt := range tests {
		b, err := tt.ft.MarshalJSON()
		if err != nil {
			t.Errorf("FieldType(%d).MarshalJSON() error: %v", tt.ft, err)
		}
		if string(b) != tt.want {
			t.Errorf("FieldType(%d).MarshalJSON() = %s, want %s", tt.ft, b, tt.want)
		}
	}
}

func TestFieldTypeMarshalJSON_Unknown(t *testing.T) {
	// Out-of-range FieldType must not be exported as a supported wire type.
	ft := FieldType(999)
	b, err := ft.MarshalJSON()
	if err == nil || b != nil {
		t.Fatalf("invalid type exported: %s / %v", b, err)
	}
}

func TestFieldTypeUnmarshalJSON(t *testing.T) {
	for _, want := range []FieldType{
		FieldInt, FieldFloat, FieldString, FieldBool, FieldDateTime, FieldDuration,
		FieldBytes, FieldEnum, FieldModel, FieldUUID, FieldDecimal, FieldJSON,
	} {
		var got FieldType
		data, _ := want.MarshalJSON()
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("Unmarshal(%s): %v", data, err)
		}
		if got != want {
			t.Fatalf("Unmarshal(%s) = %v, want %v", data, got, want)
		}
	}
	var unknown FieldType
	if err := json.Unmarshal([]byte(`"Bogus"`), &unknown); err == nil {
		t.Fatal("unknown field type should fail")
	}
	for _, data := range []string{`42`, `true`, `{}`, `[]`, `"unterminated`} {
		got := FieldUUID
		if err := got.UnmarshalJSON([]byte(data)); err == nil || got != FieldUUID {
			t.Fatalf("invalid field type %s accepted or changed prior value: %v", data, got)
		}
	}
}

func TestFieldTypeGeneratedJSON(t *testing.T) {
	for kind := FieldInt; kind <= FieldSealed; kind++ {
		raw, err := kind.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		var got FieldType
		if allocs := testing.AllocsPerRun(100, func() {
			if err := got.UnmarshalJSON(raw); err != nil || got != kind {
				t.Fatalf("generated token %s decoded as %v: %v", raw, got, err)
			}
		}); allocs != 0 {
			t.Fatalf("generated token %s took %v allocations", raw, allocs)
		}
	}
	for _, input := range []string{`"\u0053tring"`, " \t\"String\"\n"} {
		var got FieldType
		if err := got.UnmarshalJSON([]byte(input)); err != nil || got != FieldString {
			t.Fatalf("valid JSON %q decoded as %v: %v", input, got, err)
		}
	}
	for _, input := range []string{`"String" "Int"`, `"Str\ing"`, `"Unknown"`, `"Int'`, `'Int"`, `null`, ""} {
		got := FieldSealed
		if err := got.UnmarshalJSON([]byte(input)); err == nil || got != FieldSealed {
			t.Fatalf("invalid JSON field type %q accepted or changed receiver", input)
		}
	}
}

func TestModelPrimaryKeyFallbackAndExtendMetadata(t *testing.T) {
	s := New()
	for _, model := range []*Model{
		{Name: "Fallback", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}}},
		{Name: "NoKey", Fields: []Field{{ID: 1, Name: "name", Type: FieldString}}},
		{Name: "Extended", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}, {ID: 2, Name: "name", Type: FieldString, Module: "profile"}}},
	} {
		if err := s.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
	}
	if model := s.Models["Fallback"]; model.PrimaryKeyField() != model.FieldByName("id") || model.PrimaryKeyField() == nil {
		t.Fatal("conventional id was not returned as the fallback key")
	}
	if s.Models["NoKey"].PrimaryKeyField() != nil {
		t.Fatal("model without a key returned an unrelated field")
	}
	if s.Models["Fallback"].HasExtendFields() || !s.Models["Extended"].HasExtendFields() || (&Model{}).HasExtendFields() {
		t.Fatal("incorrect extension ownership metadata")
	}
}

func TestSchemaToJSON(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{
		Name: "Post",
		Fields: []Field{
			{ID: 1, Name: "id", Type: FieldInt},
			{ID: 2, Name: "title", Type: FieldString},
		},
	})
	s.RegisterAPI(&API{ID: 10, Name: "listPosts", Module: "post", ReturnType: "Post", ReturnList: true, Paginated: true, DefaultPageSize: 50})

	data, err := s.ToJSON()
	if err != nil {
		t.Fatal(err)
	}

	// Parse back to verify structure
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Check models
	models := parsed["models"].(map[string]any)
	post := models["Post"].(map[string]any)
	if post["name"] != "Post" {
		t.Errorf("model name = %v", post["name"])
	}

	// Check APIs
	apis := parsed["apis"].(map[string]any)
	listPosts := apis["listPosts"].(map[string]any)
	if listPosts["paginated"] != true {
		t.Errorf("paginated = %v", listPosts["paginated"])
	}
	if listPosts["defaultPageSize"] != float64(50) {
		t.Errorf("defaultPageSize = %v", listPosts["defaultPageSize"])
	}
	if listPosts["returnList"] != true {
		t.Errorf("returnList = %v", listPosts["returnList"])
	}
}

func TestSchemaToJSON_FieldTypesInJSON(t *testing.T) {
	// Verify FieldType serializes as string names in JSON output
	s := New()
	s.RegisterModel(&Model{
		Name: "M",
		Fields: []Field{
			{ID: 1, Name: "a", Type: FieldDateTime},
			{ID: 2, Name: "b", Type: FieldBool, Nullable: true},
		},
	})
	data, _ := s.ToJSON()

	var parsed map[string]any
	json.Unmarshal(data, &parsed)
	models := parsed["models"].(map[string]any)
	fields := models["M"].(map[string]any)["fields"].([]any)

	f0 := fields[0].(map[string]any)
	if f0["type"] != "DateTime" {
		t.Errorf("field type = %v, want DateTime", f0["type"])
	}
	f1 := fields[1].(map[string]any)
	if f1["type"] != "Boolean" {
		t.Errorf("field type = %v, want Boolean", f1["type"])
	}
	if f1["nullable"] != true {
		t.Errorf("nullable = %v, want true", f1["nullable"])
	}
}

func TestInferTypeUsageFollowsInputAndOutputGraphs(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{
		Name:   "User",
		Fields: []Field{{ID: 1, Name: "profile", Type: FieldModel, TypeName: "Profile"}},
	})
	s.RegisterType(&TypeDecl{
		Name:   "CreateInput",
		Fields: []Field{{ID: 1, Name: "profile", Type: FieldModel, TypeName: "Profile"}},
	})
	s.RegisterType(&TypeDecl{Name: "Profile", Fields: []Field{{ID: 1, Name: "name", Type: FieldString}}})
	s.RegisterType(&TypeDecl{Name: "Unused"})
	s.RegisterAPI(&API{
		ID: 1, Name: "createUser", ReturnType: "User",
		Params: []Param{{ID: 1, Name: "input", Type: FieldJSON, TypeName: "CreateInput"}},
	})
	s.RegisterAPI(&API{
		ID: 2, Name: "updateProfile", ReturnType: "Profile",
		Params: []Param{{ID: 1, Name: "profile", Type: FieldJSON, TypeName: "Profile"}},
	})

	s.InferTypeUsage()

	if got := s.Models["User"].Usage; got != TypeUsageOutput {
		t.Fatalf("User usage = %q, want output", got)
	}
	if got := s.Types["CreateInput"].Usage; got != TypeUsageInput {
		t.Fatalf("CreateInput usage = %q, want input", got)
	}
	if got := s.Types["Profile"].Usage; got != TypeUsageInputOutput {
		t.Fatalf("Profile usage = %q, want inputOutput", got)
	}
	if got := s.Types["Unused"].Usage; got != TypeUsageUnused {
		t.Fatalf("Unused usage = %q, want unused", got)
	}
}

func TestMergeTypeUsage(t *testing.T) {
	tests := []struct {
		current TypeUsage
		next    TypeUsage
		want    TypeUsage
	}{
		{current: "", next: TypeUsageInput, want: TypeUsageInput},
		{current: TypeUsageUnused, next: TypeUsageOutput, want: TypeUsageOutput},
		{current: TypeUsageInput, next: TypeUsageInput, want: TypeUsageInput},
		{current: TypeUsageInputOutput, next: TypeUsageOutput, want: TypeUsageInputOutput},
		{current: TypeUsageInput, next: TypeUsageOutput, want: TypeUsageInputOutput},
	}
	for _, test := range tests {
		if got := mergeTypeUsage(test.current, test.next); got != test.want {
			t.Errorf("mergeTypeUsage(%q, %q) = %q, want %q", test.current, test.next, got, test.want)
		}
	}
}

func TestTypeUsageIsSerializedInIntrospection(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{Name: "User"})
	s.RegisterType(&TypeDecl{Name: "Input"})
	s.RegisterAPI(&API{
		ID: 1, Name: "create", ReturnType: "User",
		Params: []Param{{ID: 1, Name: "input", Type: FieldJSON, TypeName: "Input"}},
	})
	s.InferTypeUsage()

	data, err := s.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Models map[string]Model    `json:"models"`
		Types  map[string]TypeDecl `json:"types"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Models["User"].Usage != TypeUsageOutput {
		t.Fatalf("model usage was not serialized: %s", data)
	}
	if decoded.Types["Input"].Usage != TypeUsageInput {
		t.Fatalf("type usage was not serialized: %s", data)
	}
}

func TestSelectToFieldMaskRejectsInvalidIDs(t *testing.T) {
	for _, id := range []int{-1, 0, codec.MaxSelectionFieldID + 1} {
		model := &Model{Name: "Broken", Fields: []Field{{ID: id, Name: "value", Type: FieldInt}}}
		s := New()
		// Bypass startup validation to exercise the conversion boundary itself.
		initializeModel(model)
		s.Models[model.Name] = model
		out, err := SelectToFieldMask([]*selection.Field{{Name: "value"}}, model, s)
		if err != codec.ErrInvalidSelectionField || out != nil {
			t.Fatalf("invalid Schema field %d produced a selection: %x / %v", id, out, err)
		}
	}
}

func TestSelectToFieldMask_Empty(t *testing.T) {
	m := &Model{Name: "Test"}
	mask, err := SelectToFieldMask(nil, m, New())
	if err != nil {
		t.Fatal(err)
	}
	if mask != nil {
		t.Error("nil fields should return nil mask (select all)")
	}
	mask, err = SelectToFieldMask([]*selection.Field{}, m, New())
	if err != nil {
		t.Fatal(err)
	}
	if mask != nil {
		t.Error("empty fields should return nil mask")
	}
}

func TestPrepareRequestFieldMaskRejectsBareRelationWithoutScalarFields(t *testing.T) {
	s := New()
	parent := &Model{Name: "Parent", Fields: []Field{{ID: 1, Name: "child", Type: FieldModel, TypeName: "Child", Relation: true}}}
	child := &Model{Name: "Child", Fields: []Field{{ID: 1, Name: "total", Type: FieldInt, Computed: true}}}
	if err := s.RegisterModel(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareRequestFieldMask([]*selection.Field{{Name: "child"}}, parent); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("bare relation without its registered model returned %v", err)
	}
	if err := s.RegisterModel(child); err != nil {
		t.Fatal(err)
	}
	bare := []*selection.Field{{Name: "child", Children: []*selection.Field{}}}
	if _, err := s.PrepareRequestFieldMask(bare, parent); err == nil || !strings.Contains(err.Error(), "requires explicit subfields") {
		t.Fatalf("bare relation without scalar fields returned %v", err)
	}
	explicit := []*selection.Field{{Name: "child", Children: []*selection.Field{{Name: "total"}}}}
	if _, err := s.PrepareRequestFieldMask(explicit, parent); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRequestFieldMaskCountsBareFieldsInDepthBudget(t *testing.T) {
	s := New()
	model := &Model{Name: "Node", Fields: []Field{
		{ID: 1, Name: "id", Type: FieldInt},
		{ID: 2, Name: "next", Type: FieldModel, TypeName: "Node", Relation: true},
	}}
	if err := s.RegisterModel(model); err != nil {
		t.Fatal(err)
	}
	for _, depth := range []int{codec.MaxSelectionDepth - 1, codec.MaxSelectionDepth} {
		fields := []*selection.Field{{Name: "next"}}
		for range depth - 1 {
			fields = []*selection.Field{{Name: "next", Children: fields}}
		}
		_, err := s.PrepareRequestFieldMask(fields, model)
		if (err != nil) != (depth == codec.MaxSelectionDepth) {
			t.Fatalf("bare selection at depth %d returned %v", depth, err)
		}
	}
}

func TestPrepareJSONFieldMasksRetainsOnlyBareWireSelection(t *testing.T) {
	s := New()
	parent := &Model{Name: "Post", Fields: []Field{{ID: 1, Name: "author", Type: FieldModel, TypeName: "Author", Relation: true}}}
	if err := s.RegisterModel(parent); err != nil {
		t.Fatal(err)
	}
	bare := []*selection.Field{{Name: "author"}}
	full := []*selection.Field{{Name: "author", Children: []*selection.Field{{Name: "id"}, {Name: "name"}}}}
	expected := func(fields []*selection.Field) []byte {
		mask, err := SelectToFieldMask(fields, parent, s)
		if err != nil {
			t.Fatal(err)
		}
		return mask
	}
	defaults := RemoteDefaults{"Author": {1, 2}}
	if _, err := defaults.SelectToFieldMask(full, parent, s); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("missing owner model accepted: %v", err)
	}
	if _, _, err := s.PrepareJSONFieldMasks(bare, parent); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("missing bare model accepted: %v", err)
	}
	child := &Model{Name: "Author", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}, {ID: 2, Name: "name", Type: FieldString}}}
	if err := s.RegisterModel(child); err != nil {
		t.Fatal(err)
	}
	wantWire, wantFull := expected(bare), expected(full)
	effective, wire, err := s.PrepareJSONFieldMasks(bare, parent)
	if err != nil || string(effective) != string(wantFull) || string(wire) != string(wantWire) {
		t.Fatalf("bare got (%x,%x,%v), want (%x,%x,nil)", effective, wire, err, wantFull, wantWire)
	}
	effective, wire, err = s.PrepareJSONFieldMasks(full, parent)
	if err != nil || string(effective) != string(wantFull) || wire != nil {
		t.Fatalf("explicit got (%x,%x,%v), want (%x,nil,nil)", effective, wire, err, wantFull)
	}
	if _, wire, err := s.PrepareJSONFieldMasks([]*selection.Field{{Name: "noField"}}, parent); err == nil || wire != nil {
		t.Fatalf("unexpected mask or error on unknown field: %x, %v", wire, err)
	}
}

func TestRemoteDefaultMaskUsesTheOwnerStoredFields(t *testing.T) {
	s := New()
	child := &Model{Name: "Author", Fields: []Field{
		{ID: 1, Name: "id", Type: FieldInt},
		{ID: 32768, Name: "name", Type: FieldString},
		{ID: 2, Name: "total", Type: FieldInt, Computed: true},
		{ID: 3, Name: "peer", Type: FieldModel, TypeName: "Author", Relation: true},
	}}
	parent := &Model{Name: "Post", Fields: []Field{
		{ID: 1, Name: "author", Type: FieldModel, TypeName: "Author", Relation: true},
	}}
	for _, model := range []*Model{child, parent} {
		if err := s.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
	}

	full := RemoteDefaults{"Author": {1, 32768}}
	partial := RemoteDefaults{"Author": {1, 4, 32768}}
	for _, test := range []struct {
		name     string
		defaults RemoteDefaults
		parent   *Model
		children []*selection.Field
		compact  bool
	}{
		{"owner", full, parent, []*selection.Field{{Name: "id"}, {Name: "name"}}, true},
		{"different order", full, parent, []*selection.Field{{Name: "name"}, {Name: "id"}}, true},
		{"missing ID", RemoteDefaults{"Author": {1, 3}}, parent, []*selection.Field{{Name: "id"}, {Name: "name"}}, false},
		{"duplicate ID", RemoteDefaults{"Author": {1, 1}}, parent, []*selection.Field{{Name: "id"}, {Name: "name"}}, false},
		{"unsorted IDs", RemoteDefaults{"Author": {32768, 1}}, parent, []*selection.Field{{Name: "id"}, {Name: "name"}}, false},
		{"partial", full, parent, []*selection.Field{{Name: "id"}}, false},
		{"owner has other columns", partial, parent, []*selection.Field{{Name: "id"}, {Name: "name"}}, false},
		{"same size other set", full, parent, []*selection.Field{{Name: "id"}, {Name: "total"}}, false},
		{"nested", full, parent, []*selection.Field{{Name: "id"}, {Name: "peer", Children: []*selection.Field{{Name: "id"}}}}, false},
		{"already bare", full, parent, nil, false},
		{"non storage parent", full, &Model{Name: "Report", Fields: parent.Fields}, []*selection.Field{{Name: "id"}, {Name: "name"}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.parent != parent {
				initializeModel(test.parent)
			}
			fields := []*selection.Field{{Name: "author", Children: test.children}}
			before := selection.Format(fields)
			got, err := test.defaults.SelectToFieldMask(fields, test.parent, s)
			if err != nil {
				t.Fatal(err)
			}
			if selection.Format(fields) != before {
				t.Fatal("changed shared load selection")
			}
			if test.compact {
				fields = []*selection.Field{{Name: "author"}}
			}
			want, err := SelectToFieldMask(fields, test.parent, s)
			if err != nil || string(got) != string(want) {
				t.Fatalf("got %d bytes, expected %d, err=%v", len(got), len(want), err)
			}
		})
	}
	for _, invalid := range [][]*selection.Field{
		{{Name: "id"}, {Name: "id"}},
		{{Name: "id"}, {Name: "omitted"}},
		{{Name: "id"}, {Name: "name", Children: []*selection.Field{{Name: "x"}}}},
	} {
		if _, err := full.SelectToFieldMask([]*selection.Field{{Name: "author", Children: invalid}}, parent, s); err == nil {
			t.Fatalf("accepted %s", selection.Format(invalid))
		}
	}
}

func TestRemoteDefaultMaskStaysWithinReceiver(t *testing.T) {
	for _, tc := range []struct {
		name, parent, module, target, root string
	}{
		{"external target", "posts", "", "authors", "posts"},
		{"external relation", "authors", "other", "authors", "authors"},
		{"different declaration", "authors", "", "other", "authors"},
		{"foreign ancestor", "authors", "", "authors", "reader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New()
			root := &Model{Name: "Root", Module: tc.root, Fields: []Field{
				{ID: 1, Name: "post", Type: FieldModel, TypeName: "Post", Relation: true, TargetModule: tc.parent},
			}}
			parent := &Model{Name: "Post", Module: tc.parent, Fields: []Field{
				{ID: 1, Name: "author", Type: FieldModel, TypeName: "Author", Relation: true, Module: tc.module, TargetModule: tc.target},
			}}
			child := &Model{Name: "Author", Module: "authors", Fields: []Field{
				{ID: 1, Name: "id", Type: FieldInt}, {ID: 2, Name: "email", Type: FieldString},
			}}
			for _, m := range []*Model{root, parent, child} {
				if err := s.RegisterModel(m); err != nil {
					t.Fatal(err)
				}
			}
			fields, err := selection.Parse("post{author{id,email}}")
			if err != nil {
				t.Fatal(err)
			}
			defaults := RemoteDefaults{"Author": {1, 2}}
			want, err := SelectToFieldMask(fields, root, s)
			if err != nil {
				t.Fatal(err)
			}
			got, err := defaults.SelectToFieldMask(fields, root, s)
			if err != nil || string(got) != string(want) {
				t.Fatalf("explicit cross-module fields lost: got %x, want %x, err=%v", got, want, err)
			}
		})
	}
}

func TestRemoteDefaultsPreserveDepthAndRoot(t *testing.T) {
	s := New()
	m := &Model{Name: "Node", Fields: []Field{
		{ID: 1, Name: "id", Type: FieldInt},
		{ID: 2, Name: "next", Type: FieldModel, TypeName: "Node", Relation: true},
	}}
	if err := s.RegisterModel(m); err != nil {
		t.Fatal(err)
	}
	defaults := RemoteDefaults{"Node": {1}}
	fields := []*selection.Field{{Name: "id"}}
	before, err := defaults.SelectToFieldMask(fields, m, s)
	if err != nil || len(before) == 0 {
		t.Fatal("dropped root selection", err)
	}
	for range codec.MaxSelectionDepth - 1 {
		fields = []*selection.Field{{Name: "next", Children: fields}}
	}
	if _, err := defaults.SelectToFieldMask(fields, m, s); err != nil {
		t.Fatal(err)
	}
	if _, err := defaults.SelectToFieldMask([]*selection.Field{{Name: "next", Children: fields}}, m, s); err == nil {
		t.Fatal("remote compact selection bypassed the depth check")
	}
}

func TestSelectToFieldMask_ScalarFields(t *testing.T) {
	s := New()
	m := &Model{
		Name: "User",
		Fields: []Field{
			{ID: 1, Name: "id", Type: FieldInt},
			{ID: 2, Name: "name", Type: FieldString},
			{ID: 10, Name: "email", Type: FieldString},
		},
	}
	s.RegisterModel(m)

	fields := []*selection.Field{
		{Name: "id"},
		{Name: "email"},
	}
	mask, err := SelectToFieldMask(fields, m, s)
	if err != nil {
		t.Fatal(err)
	}
	mask = codec.SelectionMaskFields(mask)

	// Should include field IDs 1 and 10
	if !codec.FieldMaskHas(mask, 1) {
		t.Error("mask should include field ID 1 (id)")
	}
	if codec.FieldMaskHas(mask, 2) {
		t.Error("mask should NOT include field ID 2 (name)")
	}
	if !codec.FieldMaskHas(mask, 10) {
		t.Error("mask should include field ID 10 (email)")
	}
}

func TestSelectToFieldMask_EncodesRelationsRecursively(t *testing.T) {
	s := New()
	posts := &Model{
		Name: "Post",
		Fields: []Field{
			{ID: 1, Name: "id", Type: FieldInt},
			{ID: 2, Name: "title", Type: FieldString},
		},
	}
	m := &Model{
		Name: "User",
		Fields: []Field{
			{ID: 1, Name: "id", Type: FieldInt},
			{ID: 4, Name: "posts", Type: FieldModel, TypeName: "Post", IsList: true, Relation: true},
		},
	}
	s.RegisterModel(posts)
	s.RegisterModel(m)

	fields := []*selection.Field{
		{Name: "id"},
		{Name: "posts", Children: []*selection.Field{{Name: "title"}}}, // relation
	}
	mask, err := SelectToFieldMask(fields, m, s)
	if err != nil {
		t.Fatal(err)
	}
	root := codec.SelectionMaskFields(mask)
	if !codec.FieldMaskHas(root, 1) || !codec.FieldMaskHas(root, 4) {
		t.Fatalf("root mask should include id and posts: %v", root)
	}
	child, ok := codec.SelectionMaskNested(mask, 4)
	if !ok || !codec.FieldMaskHas(codec.SelectionMaskFields(child), 2) {
		t.Fatalf("posts mask should include title: %v", child)
	}
}

func TestSelectToFieldMask_RejectsInvalidSelections(t *testing.T) {
	s := New()
	m := &Model{
		Name: "User",
		Fields: []Field{
			{ID: 1, Name: "id", Type: FieldInt},
		},
	}
	s.RegisterModel(m)

	fields := []*selection.Field{
		{Name: "id"},
		{Name: "nonexistent"},
	}
	if _, err := SelectToFieldMask(fields, m, s); err == nil {
		t.Fatal("unknown fields must be rejected")
	}
	if _, err := SelectToFieldMask([]*selection.Field{{Name: "id", Children: []*selection.Field{{Name: "x"}}}}, m, s); err == nil {
		t.Fatal("nested selection on scalar field must be rejected")
	}
	if _, err := SelectToFieldMask([]*selection.Field{{Name: "id"}, {Name: "id"}}, m, s); err == nil {
		t.Fatal("duplicate fields must be rejected")
	}
	if _, err := SelectToFieldMask([]*selection.Field{{Name: "id"}}, nil, s); err == nil {
		t.Fatal("selection without a return model must be rejected")
	}
}

func TestSelectToFieldMaskSupportsTypeDeclarationsAndSelectAllRelations(t *testing.T) {
	s := New()
	s.RegisterType(&TypeDecl{Name: "Payload", Fields: []Field{{ID: 1, Name: "value", Type: FieldString}}})
	root := &Model{Name: "Root", Fields: []Field{{ID: 1, Name: "payload", Type: FieldModel, TypeName: "Payload", Relation: true}}}
	s.RegisterModel(root)
	mask, err := SelectToFieldMask([]*selection.Field{{Name: "payload", Children: []*selection.Field{}}}, root, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := codec.SelectionMaskNested(mask, 1); found {
		t.Fatal("empty child selection should use the omitted-node select-all representation")
	}
}

func TestSelectToFieldMaskRejectsMissingNestedMetadataAndExcessiveDepth(t *testing.T) {
	s := New()
	root := &Model{Name: "Node", Fields: []Field{{ID: 1, Name: "child", Type: FieldModel, TypeName: "Node", Relation: true}}}
	s.RegisterModel(root)
	selectionRoot := &selection.Field{Name: "child"}
	cursor := selectionRoot
	for range 33 {
		child := &selection.Field{Name: "child"}
		cursor.Children = []*selection.Field{child}
		cursor = child
	}
	if _, err := SelectToFieldMask([]*selection.Field{selectionRoot}, root, s); err == nil {
		t.Fatal("selection deeper than 32 must be rejected")
	}

	missing := &Model{Name: "MissingRoot", Fields: []Field{{ID: 1, Name: "child", Type: FieldModel, TypeName: "Missing", Relation: true}}}
	s.RegisterModel(missing)
	fields := []*selection.Field{{Name: "child", Children: []*selection.Field{{Name: "value"}}}}
	if _, err := SelectToFieldMask(fields, missing, s); err == nil {
		t.Fatal("missing nested type must be rejected")
	}
	if _, err := SelectToFieldMask(fields, missing, nil); err == nil {
		t.Fatal("nested selection without schema must be rejected")
	}
}

func TestRegisterModelPreservesEmptyFieldArrays(t *testing.T) {
	s := New()
	for i, m := range []*Model{
		{Name: "Hidden"},
		{Name: "Hidden", Module: "extension", Fields: []Field{}},
	} {
		if err := s.RegisterModel(m); err != nil {
			t.Fatal(err)
		}
		raw, err := s.ToJSON()
		if err != nil {
			t.Fatal(err)
		}
		var snapshot Schema
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			t.Fatal(err)
		}
		if got := snapshot.Models["Hidden"]; got == nil || got.Fields == nil || len(got.Fields) != 0 {
			t.Fatalf("registration %d must expose an empty field array: %s", i, raw)
		}
	}
}

func TestRegisterModelNoFields(t *testing.T) {
	s := New()
	m := &Model{Name: "Empty", Fields: []Field{}}
	s.RegisterModel(m)

	got := s.Models["Empty"]
	if got == nil {
		t.Fatal("empty model should be registered")
	}
	if got.FieldByID(1) != nil {
		t.Error("empty model should have no fields")
	}
}

func TestRegisterEnum(t *testing.T) {
	s := New()
	s.RegisterEnum(&Enum{Name: "Status", Values: []string{"ACTIVE", "INACTIVE"}})

	if s.Enums["Status"] == nil {
		t.Fatal("enum should be registered")
	}
	if len(s.Enums["Status"].Values) != 2 {
		t.Errorf("expected 2 values, got %d", len(s.Enums["Status"].Values))
	}
}

func TestRegisterType(t *testing.T) {
	s := New()
	s.RegisterType(&TypeDecl{
		Name: "AuthPayload",
		Fields: []Field{
			{ID: 1, Name: "token", Type: FieldString},
			{ID: 2, Name: "userId", Type: FieldInt},
		},
	})

	if s.Types["AuthPayload"] == nil {
		t.Fatal("type should be registered")
	}
	if len(s.Types["AuthPayload"].Fields) != 2 {
		t.Errorf("expected 2 fields, got %d", len(s.Types["AuthPayload"].Fields))
	}
}

func TestSchemaToJSONWithEnumsAndTypes(t *testing.T) {
	s := New()
	s.RegisterModel(&Model{Name: "User", Fields: []Field{{ID: 1, Name: "id", Type: FieldInt}}})
	s.RegisterEnum(&Enum{Name: "Role", Values: []string{"ADMIN", "USER"}})
	s.RegisterType(&TypeDecl{Name: "Token", Fields: []Field{{ID: 1, Name: "value", Type: FieldString}}})

	data, err := s.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	j := string(data)
	if !strings.Contains(j, `"Role"`) {
		t.Error("JSON should contain enum")
	}
	if !strings.Contains(j, `"ADMIN"`) {
		t.Error("JSON should contain enum value")
	}
	if !strings.Contains(j, `"Token"`) {
		t.Error("JSON should contain type")
	}
}

func TestFieldTypeString(t *testing.T) {
	if FieldInt.String() != "Int" {
		t.Errorf("FieldInt.String() = %q", FieldInt.String())
	}
	if FieldString.String() != "String" {
		t.Errorf("FieldString.String() = %q", FieldString.String())
	}
	if FieldEnum.String() != "Enum" {
		t.Errorf("FieldEnum.String() = %q", FieldEnum.String())
	}
}

func TestInvalidNegativeFieldTypeIsUnknown(t *testing.T) {
	if got := FieldType(-1).String(); got != "Unknown" {
		t.Fatalf("String() = %q", got)
	}
	data, err := FieldType(-1).MarshalJSON()
	if err == nil || data != nil {
		t.Fatalf("invalid type exported: %s / %v", data, err)
	}
}

func TestRegisterModelExtensionKeepsOwnerAndNewRelations(t *testing.T) {
	for _, ownerFirst := range []bool{true, false} {
		s := New()
		owner := &Model{Name: "Article", Module: "news", Description: "Article",
			Fields:          []Field{{ID: 1, Name: "score", Type: FieldInt, Computed: true}, {ID: 2, Name: "key", PrimaryKey: true, Type: FieldUUID}},
			ComputedSources: map[string]ComputedSource{"score": {Model: "Vote", Module: "news"}},
		}
		projection := &Model{Name: "Article", Module: "news", Fields: []Field{
			{ID: 1, Name: "score", Type: FieldInt},
			{ID: 3, Name: "tags", Type: FieldModel, TypeName: "Tag", IsList: true, Relation: true, Module: "tags", ForeignKey: "articleKey"},
		}}
		if ownerFirst {
			if err := s.RegisterModel(owner); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.RegisterModelExtension(projection); err != nil {
			t.Fatal(err)
		}
		if !ownerFirst {
			if s.Models["Article"].FieldByName("score") == nil {
				t.Fatal("projection must work without the owner")
			}
			if err := s.RegisterModel(owner); err != nil {
				t.Fatal(err)
			}
		}
		article := s.Models["Article"]
		if len(article.Fields) != 3 || article.Description != "Article" || !article.FieldByName("score").Computed ||
			article.ComputedSources["score"].Model != "Vote" || article.PrimaryKeyField().Name != "key" ||
			article.FieldByName("tags").Module != "tags" {
			t.Fatalf("owner first = %v: %+v", ownerFirst, article)
		}
		if err := s.RegisterModelExtension(&Model{Name: "Article", Fields: []Field{{ID: 0, Name: "bad", Type: FieldInt}}}); err == nil || s.Models["Article"] != article {
			t.Fatal("invalid projection was accepted or modified the registered model")
		}
	}
}
