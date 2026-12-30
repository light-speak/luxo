package codegen

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestBuildSchemaSharesTypedMetadataWithExport(t *testing.T) {
	result := analyzePermissionFixture(t, "model Profile @noTime { id: Int @id bio: String? }\napi find(id: Int): Profile? { return Profile.find(id) }")
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs: map[string]int{"find": 3}, APIParams: map[string]map[string]int{"find": {"id": 2}},
		ModelFields: map[string]map[string]int{"Profile": {"id": 5, "bio": 12}},
	}})
	metadata, err := g.BuildSchema(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.APIs["find"] == nil || metadata.APIs["find"].ID != 3 || len(metadata.Models["Profile"].Fields) != 2 {
		t.Fatal("missing typed contract metadata")
	}
	encoded, err := metadata.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	exported, err := g.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var a, b schema.Schema
	if json.Unmarshal(encoded, &a) != nil || json.Unmarshal(exported, &b) != nil || !reflect.DeepEqual(&a, &b) {
		t.Fatal("typed schema and public export disagree")
	}
}

func TestNestedDefaultsReachBothSchemaFormats(t *testing.T) {
	input := analyzePermissionFixture(t, `type Parcel {
  required: Int?
  units: Int = 9
  waiver: Int? = null
}
model Stock @noTime { id: Int @id count: Int = 9 memo: String? price: Int }
model Shipment @noTime { id: Int @id address: String }
fn persist(row: Shipment): Shipment { return row.save() }
api deliver(row: Shipment): Shipment { return row }
api echo(value: Parcel): Parcel { return value }`)
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs: map[string]int{"echo": 1, "deliver": 2}, APIParams: map[string]map[string]int{"echo": {"value": 1}, "deliver": {"row": 1}},
		ModelFields: map[string]map[string]int{
			"Parcel": {"required": 1, "units": 2, "waiver": 3}, "Stock": {"id": 1, "count": 2, "memo": 3, "price": 4},
			"Shipment": {"id": 1, "address": 2},
		},
	}})
	raw, err := g.BuildSchemaJSON(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	type field struct {
		Name       string
		HasDefault bool
	}
	type declaration struct{ Fields []field }
	var s struct{ Types, Models map[string]declaration }
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	got := append(s.Types["Parcel"].Fields, s.Models["Stock"].Fields...)
	got = append(got, s.Models["Shipment"].Fields...)
	if len(got) != 9 {
		t.Fatalf("incomplete schema: %s", raw)
	}
	generated, err := g.Generate(input, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	source := string(generated.Files["schema.gen.go"])
	for _, f := range got {
		// Saving Shipment elsewhere must not make deliver's address optional.
		want := f.Name == "units" || f.Name == "waiver" || f.Name == "count" || f.Name == "memo"
		if f.HasDefault != want {
			t.Errorf("SDK schema %s: hasDefault=%t, want %t", f.Name, f.HasDefault, want)
		}
		_, after, ok := strings.Cut(source, fmt.Sprintf("Name: %q, Type:", f.Name))
		line, _, _ := strings.Cut(after, "\n")
		if !ok || strings.Contains(line, "HasDefault: true") != want {
			t.Errorf("runtime schema %s: %s", f.Name, line)
		}
	}
}

func TestInputTypeCatalogMatchesGeneratedFields(t *testing.T) {
	input := analyzePermissionFixture(t, `type Leaf { score: Int }
type Packet { leaf: Leaf secret: Int = 5 @hidden localOnly: Int = 7 @internal }
api reflectPacket(value: Packet): Packet { return value }`)
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs: map[string]int{"reflectPacket": 1}, APIParams: map[string]map[string]int{"reflectPacket": {"value": 1}},
		ModelFields: map[string]map[string]int{
			"Leaf": {"score": 1}, "Packet": {"leaf": 6, "secret": 7, "localOnly": 8},
		},
	}})
	export, err := g.BuildSchemaJSON(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	var catalog schema.Schema
	if err := json.Unmarshal(export, &catalog); err != nil {
		t.Fatal(err)
	}
	fields := catalog.Types["Packet"].Fields
	if len(fields) != 1 || fields[0].Name != "leaf" || fields[0].ID != 6 {
		t.Errorf("exported fields differ from the public input: %+v", fields)
	}
	if len(fields) == 0 || !fields[0].Relation || fields[0].Type != schema.FieldModel {
		t.Errorf("export lost the nested object: %+v", fields)
	}
	result, err := g.Generate(input, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	source := string(result.Files["schema.gen.go"])
	for _, field := range []string{"secret", "localOnly"} {
		if strings.Contains(source, fmt.Sprintf("Name: %q", field)) {
			t.Errorf("generated runtime schema advertised %q", field)
		}
	}
	_, after, ok := strings.Cut(source, `Name: "leaf", Type: schema.FieldModel`)
	line, _, _ := strings.Cut(after, "\n")
	if !ok || !strings.Contains(line, "Relation: true") {
		t.Errorf("generated runtime schema lost nested field: %s", line)
	}
}

func TestBuildSchemaJSONModelWithoutPublicFields(t *testing.T) {
	result := analyzePermissionFixture(t, `model InternalRow @noTime { id: Int @id @hidden secret: String @internal }`)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors)
	}
	config := GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{"InternalRow": {"id": 1, "secret": 2}}}}
	raw, err := BuildSchemaJSON(result, nil, config)
	if err != nil {
		t.Fatal(err)
	}
	var exported schema.Schema
	if err := json.Unmarshal(raw, &exported); err != nil {
		t.Fatal(err)
	}
	if m := exported.Models["InternalRow"]; m == nil || m.Fields == nil || len(m.Fields) > 0 {
		t.Fatalf("the public model must have fields: [] with no hidden or internal column: %s", raw)
	}
	if len(result.Files[0].Models[0].Fields) != 2 {
		t.Fatal("schema export mutated the source model")
	}
}

func TestBuildSchemaJSONEmptyEnumValuesAreArray(t *testing.T) {
	input := analyzePermissionFixture(t, "enum Empty {}")
	data, err := BuildSchemaJSON(input, nil, GeneratorConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Enums map[string]struct {
			Values json.RawMessage `json:"values"`
		} `json:"enums"`
	}
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatal(err)
	}
	if got := string(output.Enums["Empty"].Values); got != "[]" {
		t.Fatalf("empty enum must export an array for SDK generators, got %s", got)
	}
	if input.Files[0].Enums[0].Values != nil {
		t.Fatal("schema export mutated the analyzed empty enum")
	}
}

func TestBuildSchemaJSONRejectsMissingCatalogFields(t *testing.T) {
	for _, sample := range []struct{ kind, source, declaration, field string }{
		{"model", "model User @noTime { id: Int @id }", "User", "id"},
		{"type", "type Payload { value: Int }", "Payload", "value"},
	} {
		t.Run(sample.kind, func(t *testing.T) {
			input := analyzePermissionFixture(t, sample.source)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			config := GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{sample.declaration: {sample.field: 1}}}}
			valid := mustNewGenerator(t, config)
			before, err := valid.BuildSchemaJSON(input, nil)
			if err != nil {
				t.Fatal(err)
			}
			assertSchemaCatalogField(t, before, sample.kind, sample.declaration, sample.field)
			missing := mustNewGenerator(t, GeneratorConfig{})
			for name, export := range map[string]func() ([]byte, error){
				"context": func() ([]byte, error) { return missing.BuildSchemaJSON(input, nil) },
				"public":  func() ([]byte, error) { return BuildSchemaJSON(input, nil, GeneratorConfig{}) },
			} {
				t.Run(name, func(t *testing.T) {
					data, err := export()
					expected := "model/type field " + sample.declaration + "." + sample.field + " has no stable ID"
					if data != nil || err == nil || !strings.Contains(err.Error(), expected) {
						t.Fatalf("missing field catalog produced a partial schema or lost its error: data=%s error=%v", data, err)
					}
				})
			}
			after, err := valid.BuildSchemaJSON(input, nil)
			if err != nil || string(after) != string(before) {
				t.Fatalf("rejection affected a valid generator: error=%v schema=%s", err, after)
			}
			public, err := BuildSchemaJSON(input, nil, config)
			if err != nil || string(public) != string(before) {
				t.Fatalf("valid public export differs: error=%v schema=%s", err, public)
			}
			assertSchemaCatalogField(t, public, sample.kind, sample.declaration, sample.field)
		})
	}
}

func assertSchemaCatalogField(t *testing.T, data []byte, kind, declaration, field string) {
	t.Helper()
	var restored schema.Schema
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	var fields []schema.Field
	if kind == "model" {
		if restored.Models[declaration] == nil {
			t.Fatalf("missing exported model %s", declaration)
		}
		fields = restored.Models[declaration].Fields
	} else {
		if restored.Types[declaration] == nil {
			t.Fatalf("missing exported type %s", declaration)
		}
		fields = restored.Types[declaration].Fields
	}
	if len(fields) != 1 || fields[0].ID != 1 || fields[0].Name != field || fields[0].Type != schema.FieldInt {
		t.Fatalf("exported field catalog differs: %+v", fields)
	}
}

func TestBuildSchemaJSONRejectsEmptyDeclarations(t *testing.T) {
	for _, sample := range []struct{ kind, source, declaration, field string }{
		{"model", "model User @noTime { id: Int @id }", "User", "id"},
		{"type", "type Payload { value: Int }", "Payload", "value"},
	} {
		t.Run(sample.kind, func(t *testing.T) {
			input := analyzePermissionFixture(t, sample.source)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			config := GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{sample.declaration: {sample.field: 1}}}}
			generator := mustNewGenerator(t, config)
			before, err := generator.BuildSchemaJSON(input, nil)
			if err != nil {
				t.Fatal(err)
			}
			if sample.kind == "model" {
				input.Files[0].Models[0].Name = ""
				input.Files[0].Models[0].Fields = nil
			} else {
				input.Files[0].Types[0].Name = ""
				input.Files[0].Types[0].Fields = nil
			}
			for name, export := range map[string]func() ([]byte, error){
				"context": func() ([]byte, error) { return generator.BuildSchemaJSON(input, nil) },
				"public":  func() ([]byte, error) { return BuildSchemaJSON(input, nil, config) },
			} {
				t.Run(name, func(t *testing.T) {
					data, err := export()
					if data != nil || err == nil || !strings.Contains(err.Error(), "schema: declaration must have a nonempty name") {
						t.Fatalf("empty %s declaration produced partial JSON or lost its error: data=%s error=%v", sample.kind, data, err)
					}
				})
			}
			after, err := generator.BuildSchemaJSON(analyzePermissionFixture(t, sample.source), nil)
			if err != nil || string(after) != string(before) {
				t.Fatalf("rejected declaration affected valid export: error=%v data=%s", err, after)
			}
			assertSchemaCatalogField(t, after, sample.kind, sample.declaration, sample.field)
		})
	}
}

func TestTypeRegistrationSkipsIncompleteFields(t *testing.T) {
	g := defaultGenerator()
	var output strings.Builder
	g.writeTypeRegistration(&output, &ast.TypeDecl{Name: "Snapshot", Fields: []*ast.FieldDecl{
		{Name: "missingType"},
		{Name: "missingID", Type: &ast.TypeRef{Name: "String"}},
	}}, "example", nil)
	if strings.Contains(output.String(), "missingType") || strings.Contains(output.String(), "missingID") {
		t.Fatalf("incomplete fields leaked into schema:\n%s", output.String())
	}
	if got := g.inferForeignKey(&ast.ModelDecl{Name: "User"}, &ast.FieldDecl{
		Type: &ast.TypeRef{Name: "Post", IsList: true},
	}, nil); got != "userId" {
		t.Fatalf("list relation foreign key = %q", got)
	}
}

func TestAPIDeprecationSchema(t *testing.T) {
	for _, test := range []struct {
		name string
		args []*ast.NamedArg
		want string
	}{
		{name: "auth"},
		{name: "deprecated", want: "\t\tDeprecated: true,\n"},
		{name: "deprecated", args: []*ast.NamedArg{{Value: &ast.Ident{Name: "reason"}}}, want: "\t\tDeprecated: true,\n"},
		{name: "deprecated", args: []*ast.NamedArg{{Value: &ast.Literal{Value: "use replacement"}}}, want: "\t\tDeprecated: true,\n\t\tDeprecatedReason: \"use replacement\",\n"},
	} {
		var source strings.Builder
		writeAPIDeprecationSchema(&source, []*ast.Directive{{Name: test.name, Args: test.args}})
		if got := source.String(); got != test.want {
			t.Fatalf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

func TestSchemaPreservesNullableRoot(t *testing.T) {
	for _, nullable := range []bool{false, true} {
		for _, list := range []bool{false, true} {
			t.Run(fmt.Sprintf("nullable=%v/list=%v", nullable, list), func(t *testing.T) {
				generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"read": 1, "svc:readInternal": 2}}})
				ret := &ast.TypeRef{Name: "Int", Nullable: nullable, IsList: list}
				result := &semantic.Result{Files: []*ast.File{{Name: "origin/example.luxo",
					APIs:      []*ast.ApiDecl{{Name: "read", ReturnType: ret}},
					Functions: []*ast.FnDecl{{Name: "readInternal", ReturnType: ret, Directives: []*ast.Directive{{Name: "service"}}}},
				}}}
				data, err := generator.BuildSchemaJSON(result, nil)
				if err != nil {
					t.Fatal(err)
				}
				var exported struct {
					APIs map[string]struct {
						ReturnList     bool `json:"returnList"`
						ReturnNullable bool `json:"returnNullable"`
					} `json:"apis"`
				}
				if err := json.Unmarshal(data, &exported); err != nil {
					t.Fatal(err)
				}
				if api, ok := exported.APIs["read"]; !ok || api.ReturnNullable != nullable || api.ReturnList != list || len(exported.APIs) != 1 {
					t.Fatalf("lost public API shape or exported an internal method: %s", data)
				}
				code := string(generator.generateSchemaFile(result, "generated", nil))
				want := `ReturnType: "Int",`
				if list {
					want += " ReturnList: true,"
				}
				if nullable {
					want += " ReturnNullable: true,"
				}
				if strings.Count(code, want+"\n") != 2 || strings.Count(code, "Internal: true,") != 1 ||
					strings.Contains(code, "Internal: false") || strings.Contains(code, "ReturnList: false") || strings.Contains(code, "ReturnNullable: false") {
					t.Fatalf("public/internal metadata mismatch: %s", code)
				}
			})
		}
	}
}

func TestLuxoTypeToSchemaType(t *testing.T) {
	tests := []struct {
		typeName string
		enums    map[string]bool
		want     string
	}{
		{"Int", nil, "FieldInt"},
		{"Float", nil, "FieldFloat"},
		{"String", nil, "FieldString"},
		{"Boolean", nil, "FieldBool"},
		{"DateTime", nil, "FieldDateTime"},
		{"Duration", nil, "FieldDuration"},
		{"Bytes", nil, "FieldBytes"},
		{"Decimal", nil, "FieldDecimal"},
		{"JSON", nil, "FieldJSON"},
		{"UnknownType", nil, "FieldModel"}, // nested model/type
		{"Status", map[string]bool{"Status": true}, "FieldEnum"},
		{"Status", nil, "FieldModel"}, // not in enums: nested model/type
	}
	for _, tt := range tests {
		got := luxoTypeToSchemaType(tt.typeName, tt.enums)
		if got != tt.want {
			t.Errorf("luxoTypeToSchemaType(%q) = %q, want %q", tt.typeName, got, tt.want)
		}
	}
}

func TestSchemaMetadataHelperBoundaries(t *testing.T) {
	if got := schemaRelationKind(HasOne); got != schema.RelationHasOne {
		t.Fatalf("has-one relation kind = %v", got)
	}
	field := &ast.FieldDecl{Doc: "Public display name.", Directives: []*ast.Directive{{Name: "index"}}}
	var b strings.Builder
	writeInlineFieldMetadata(&b, field)
	if got := b.String(); !strings.Contains(got, `Description: "Public display name."`) || !strings.Contains(got, `Directives: []string{"index"}`) {
		t.Fatalf("inline field metadata = %q", got)
	}
}

func TestLuxoTypeToSchemaFieldType(t *testing.T) {
	tests := []struct {
		typeName string
		enums    map[string]bool
		want     schema.FieldType
	}{
		{"Int", nil, schema.FieldInt},
		{"Float", nil, schema.FieldFloat},
		{"String", nil, schema.FieldString},
		{"Boolean", nil, schema.FieldBool},
		{"DateTime", nil, schema.FieldDateTime},
		{"Duration", nil, schema.FieldDuration},
		{"Bytes", nil, schema.FieldBytes},
		{"Decimal", nil, schema.FieldDecimal},
		{"JSON", nil, schema.FieldJSON},
		{"Unknown", nil, schema.FieldModel}, // nested model/type
		{"Status", map[string]bool{"Status": true}, schema.FieldEnum},
	}
	for _, tt := range tests {
		got := luxoTypeToSchemaFieldType(tt.typeName, tt.enums)
		if got != tt.want {
			t.Errorf("luxoTypeToSchemaFieldType(%q) = %v, want %v", tt.typeName, got, tt.want)
		}
	}
}

func TestGenerateSchemaFile_Basic(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		ModelFields: map[string]map[string]int{"User": {"id": 1, "name": 2, "email": 3}},
		APIs:        map[string]int{"getUser": 10, "listUser": 11},
	}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Directives: []*ast.Directive{
					{Name: "crud"},
				},
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "email", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
		}},
	}

	code := generator.generateSchemaFile(result, "luxo", nil)
	if code == nil {
		t.Fatal("should generate schema file")
	}
	src := string(code)

	checks := []string{
		"RegisterSchema",
		"schema.Schema",
		`Name: "User"`,
		`Module: "user"`,
		"schema.Field{",
		`Name: "id"`,
		"schema.FieldInt",
		`Name: "name"`,
		"schema.FieldString",
	}
	for _, check := range checks {
		if !strings.Contains(src, check) {
			t.Errorf("missing %q in schema:\n%s", check, src)
		}
	}
}

func TestGenerateSchemaFileMarksCRUDPaginationParamsOptional(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		ModelFields: map[string]map[string]int{"User": {"id": 1}},
		APIs:        map[string]int{"listUsers": 11},
		APIParams:   map[string]map[string]int{"listUsers": {"page": 1, "pageSize": 2}},
	}})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/user.luxo",
		Models: []*ast.ModelDecl{{
			Name:       "User",
			Directives: []*ast.Directive{{Name: "crud", Args: []*ast.NamedArg{{Name: "only", Value: &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "list"}}}}}}},
			Fields:     []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
		}},
	}}}

	src := string(generator.generateSchemaFile(result, "luxo", nil))
	for _, want := range []string{
		`Name: "page", Type: schema.FieldInt, TypeName: "Int", HasDefault: true`,
		`Name: "pageSize", Type: schema.FieldInt, TypeName: "Int", HasDefault: true`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("generated CRUD list schema missing %q:\n%s", want, src)
		}
	}
}

func TestGenerateSchemaFileRegistersEnumsWithModule(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name:  "origin/auth/member.luxo",
		Enums: []*ast.EnumDecl{{Name: "Role", Values: []string{"USER", "ADMIN"}}},
	}}}
	src := string(generateSchemaFile(result, "luxo", map[string]bool{"Role": true}))
	for _, want := range []string{`RegisterEnum`, `Name: "Role"`, `Module: "auth"`, `"USER", "ADMIN"`} {
		if !strings.Contains(src, want) {
			t.Fatalf("generated schema missing %q:\n%s", want, src)
		}
	}
}

func TestGenerateSchemaFile_SkipsHiddenFields(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "password": 2},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hidden"}}},
				},
			}},
		}},
	}

	code := generator.generateSchemaFile(result, "luxo", nil)
	src := string(code)

	if strings.Contains(src, "password") {
		t.Error("@hidden field should be excluded from schema")
	}
}

func TestGenerateSchemaFile_IncludesComputedFields(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "fullName": 2},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "fullName", Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
				},
			}},
		}},
	}

	code := generator.generateSchemaFile(result, "luxo", nil)
	src := string(code)
	if !strings.Contains(src, `Name: "fullName"`) || !strings.Contains(src, "Computed: true") {
		t.Error("computed field should be included in schema")
	}
}

func TestSchemaPreservesComputedSourceModel(t *testing.T) {
	user := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
		computedAggregateField("postCount", "Int", "count", &ast.Ident{Name: "posts"}),
		computedAggregateField("likes", "Int", "sum", &ast.MemberExpr{Object: &ast.Ident{Name: "posts"}, Field: "likes"}),
	})
	post := testModel("Post", nil, []*ast.FieldDecl{testField("id", "Int"), testField("userId", "Int"), testField("likes", "Int")})
	input := &semantic.Result{Files: []*ast.File{{Name: "origin/blog/models.luxo", Models: []*ast.ModelDecl{user, post}}}}
	g := mustNewGenerator(t, GeneratorConfig{
		IDs: StableIDs{ModelFields: map[string]map[string]int{
			"User": {"id": 1, "posts": 2, "postCount": 3, "likes": 4},
			"Post": {"id": 1, "userId": 2, "likes": 3},
		}},
		Events: BuildEventContext(input.Files, "example"),
	})
	data, err := g.BuildSchemaJSON(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"postCount":{"model":"Post","module":"blog"}`) ||
		!strings.Contains(string(data), `"likes":{"model":"Post","module":"blog"}`) {
		t.Fatalf("JSON schema lost aggregate source: %s", data)
	}
	code := string(g.generateSchemaFile(input, "generated", nil))
	if !strings.Contains(code, `"postCount": {Model: "Post", Module: "blog"}`) ||
		!strings.Contains(code, `"likes": {Model: "Post", Module: "blog"}`) {
		t.Fatalf("generated registration lost aggregate source: %s", code)
	}
	assertGeneratedComputedSchema(t, code, data)
}

func assertGeneratedComputedSchema(t *testing.T, code string, expected []byte) {
	t.Helper()
	assertions := fmt.Sprintf(`package generated
import (
  "testing"
  "github.com/light-speak/luxo/pkg/lux/schema"
  "github.com/light-speak/luxo/pkg/lux/selection"
)
func TestComputedSchemaRegistration(t *testing.T) {
  s := schema.New()
  RegisterSchema(s)
  source := s.Models["User"].ComputedSources["postCount"]
  if source.Model != "Post" || source.Module != "blog" { t.Fatalf("wrong source: %%v", source) }
  data, err := s.ToJSON()
  if err != nil { t.Fatal(err) }
  if string(data) != %q { t.Fatalf("registration/export mismatch: %%s", data) }
  plan, err := s.PrepareSelectionDependencies("User")
  if err != nil { t.Fatal(err) }
  selected, err := selection.Parse("postCount, likes, posts { id }")
  if err != nil { t.Fatal(err) }
  sources, err := plan.AppendSources(nil, selected)
  if err != nil || len(sources) != 1 || sources[0] != source { t.Fatalf("wrong dependency plan: %%v, %%v", sources, err) }
}
`, string(expected))
	runGeneratedProtocolPackage(t, code, assertions)
}

func TestGenerateSchemaFile_Nil(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{}}
	code := generateSchemaFile(result, "luxo", nil)
	if code != nil {
		t.Error("should return nil for empty result")
	}
}

func TestGenerateSchemaFile_WithServiceFns(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{
		"svc:getUserScore": 50,
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Functions: []*ast.FnDecl{{
				Name:       "getUserScore",
				Directives: []*ast.Directive{{Name: "service"}},
				ReturnType: &ast.TypeRef{Name: "Float"},
				Params: []*ast.ParamDecl{
					{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
				},
				Body: &ast.Block{},
			}},
		}},
	}

	code := generator.generateSchemaFile(result, "luxo", nil)
	if code == nil {
		t.Fatal("should generate schema for service fns")
	}
	src := string(code)

	if !strings.Contains(src, "svc:getUserScore") {
		t.Errorf("missing service fn API:\n%s", src)
	}
}

func TestGetAPIParamID_NilMap(t *testing.T) {
	id := defaultGenerator().apiParamID("getUser", "id")
	if id != 0 {
		t.Errorf("nil map should return 0, got %d", id)
	}
}

func TestGetAPIParamID_MissingAPI(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIParams: map[string]map[string]int{
		"getUser": {"id": 1},
	}}})

	id := generator.apiParamID("nonexistent", "id")
	if id != 0 {
		t.Errorf("missing API should return 0, got %d", id)
	}
}

func TestGetAPIParamID_Found(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIParams: map[string]map[string]int{
		"getUser": {"id": 1, "name": 2},
	}}})

	if id := generator.apiParamID("getUser", "id"); id != 1 {
		t.Errorf("got %d, want 1", id)
	}
	if id := generator.apiParamID("getUser", "name"); id != 2 {
		t.Errorf("got %d, want 2", id)
	}
}

func TestWriteAPIRegistrationSchema(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"createUser": 20},
		APIParams: map[string]map[string]int{"createUser": {"name": 1, "email": 2}},
	}})

	var b strings.Builder
	params := []*ast.ParamDecl{
		{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		{Name: "email", Type: &ast.TypeRef{Name: "String", Nullable: true}},
		{Name: "role", Type: &ast.TypeRef{Name: "String"}, Default: &ast.Literal{Value: "MEMBER"}},
	}
	retType := &ast.TypeRef{Name: "User"}

	generator.writeAPIRegistrationSchema(&b, schemaAPIInfo{name: "createUser", moduleName: "user", params: params, returnType: retType}, nil, "")
	src := b.String()

	checks := []string{
		"RegisterAPI",
		`Name: "createUser"`,
		`Module: "user"`,
		`ReturnType: "User"`,
		"schema.Param{",
		`Name: "name"`,
		`Name: "email"`,
		`Name: "email", Type: schema.FieldString, TypeName: "String", Nullable: true`,
		`Name: "role", Type: schema.FieldString, TypeName: "String", HasDefault: true`,
	}
	for _, check := range checks {
		if !strings.Contains(src, check) {
			t.Errorf("missing %q:\n%s", check, src)
		}
	}
}

func TestWriteAPIRegistrationSchemaListParam(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"search": 21},
		APIParams: map[string]map[string]int{"search": {"tags": 1}},
	}})

	var b strings.Builder
	params := []*ast.ParamDecl{{Name: "tags", Type: &ast.TypeRef{Name: "String", IsList: true}}}
	generator.writeAPIRegistrationSchema(&b, schemaAPIInfo{name: "search", moduleName: "search", params: params}, nil, "")
	if src := b.String(); !strings.Contains(src, `Name: "tags", Type: schema.FieldString, TypeName: "String", IsList: true`) {
		t.Fatalf("list parameter metadata missing:\n%s", src)
	}
}

func TestBuildSchemaJSON_PreservesOptionalParams(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs: map[string]int{"createProject": 10},
		APIParams: map[string]map[string]int{
			"createProject": {"name": 1, "description": 2, "environment": 3},
		}}})

	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/project.luxo",
		APIs: []*ast.ApiDecl{{
			Name:       "createProject",
			ReturnType: &ast.TypeRef{Name: "Project"},
			Params: []*ast.ParamDecl{
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
				{Name: "description", Type: &ast.TypeRef{Name: "String", Nullable: true}},
				{Name: "environment", Type: &ast.TypeRef{Name: "String"}, Default: &ast.Literal{Value: "development"}},
			},
		}},
	}}}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.Contains(s, `"name":"description","type":"String","typeName":"String","nullable":true`) {
		t.Errorf("nullable parameter metadata missing: %s", s)
	}
	if !strings.Contains(s, `"name":"environment","type":"String","typeName":"String","hasDefault":true`) {
		t.Errorf("default parameter metadata missing: %s", s)
	}
}

func TestBuildSchemaJSONUsesModelWireTypeForStructuredParams(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"createProject": 10},
		APIParams: map[string]map[string]int{"createProject": {"input": 1}},
	}})

	result := &semantic.Result{Files: []*ast.File{{
		Name:  "origin/project.luxo",
		Types: []*ast.TypeDecl{{Name: "CreateProjectInput"}},
		APIs: []*ast.ApiDecl{{
			Name: "createProject",
			Params: []*ast.ParamDecl{{
				Name: "input", Type: &ast.TypeRef{Name: "CreateProjectInput"},
			}},
		}},
	}}}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"name":"input","type":"Model","typeName":"CreateProjectInput"`) {
		t.Fatalf("structured param metadata = %s", data)
	}
}

func TestLuxoParamToSchemaTypeUsesModelForStructuredValues(t *testing.T) {
	if got := luxoParamToSchemaType("Payload", nil); got != "FieldModel" {
		t.Fatalf("structured parameter type = %q", got)
	}
	if got := luxoParamToSchemaType("Int", nil); got != "FieldInt" {
		t.Fatalf("integer parameter type = %q", got)
	}
}

func TestInferFederationForeignKeyUsesExplicitRemoteField(t *testing.T) {
	field := &ast.FieldDecl{Directives: []*ast.Directive{{
		Name: "by", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}, {Value: &ast.Ident{Name: "tenantId"}}},
	}}}
	if got := defaultGenerator().inferFederationForeignKey(&ast.ModelDecl{Name: "User"}, field); got != "tenantId" {
		t.Fatalf("federation foreign key = %q", got)
	}
}

func TestBuildSchemaJSONSkipsInvalidExtensionField(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/post.luxo",
		Extends: []*ast.ExtendDecl{{
			Name:   "User",
			Fields: []*ast.FieldDecl{{Name: "invalid"}},
		}},
	}}}
	g := generatorWithModelFieldIDs(map[string]map[string]int{"User": {"invalid": 1, "id": 2}})
	if _, err := g.BuildSchemaJSON(result, nil); err != nil {
		t.Fatalf("BuildSchemaJSON() error = %v", err)
	}
}

func TestBuildSchemaJSONIncludesCompleteCRUDParams(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{
		"getProject": 1, "listProjects": 2, "createProject": 3,
		"updateProject": 4, "deleteProject": 5, "deleteProjects": 6, "svc:batchLoad:Project": 7,
	}, APIParams: map[string]map[string]int{
		"getProject": {"id": 1}, "listProjects": {"page": 1, "pageSize": 2},
		"createProject": {"name": 1, "description": 2},
		"updateProject": {"id": 1, "name": 2, "description": 3},
		"deleteProject": {"id": 1}, "deleteProjects": {"ids": 1}, "svc:batchLoad:Project": {"keys": 1},
	}, ModelFields: map[string]map[string]int{"Project": {"id": 1, "name": 2, "description": 3}}}})

	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/project.luxo",
		Models: []*ast.ModelDecl{{
			Name:       "Project",
			Doc:        "A managed project.",
			Directives: []*ast.Directive{{Name: "crud"}},
			Fields: []*ast.FieldDecl{
				{Name: "id", Doc: "Project identifier.", Type: &ast.TypeRef{Name: "UUID"}, Directives: []*ast.Directive{{Name: "auto"}}},
				{Name: "name", Doc: "Project name.", Type: &ast.TypeRef{Name: "String"}},
				{Name: "description", Doc: "Project description.", Type: &ast.TypeRef{Name: "String", Nullable: true}},
			},
		}},
	}}}
	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got schema.Schema
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	create := got.APIs["createProject"]
	list := got.APIs["listProjects"]
	update := got.APIs["updateProject"]
	deleteMany := got.APIs["deleteProjects"]
	if len(list.Params) != 2 || !list.Params[0].HasDefault || !list.Params[1].HasDefault {
		t.Fatalf("pagination params should carry protocol defaults: %+v", list.Params)
	}
	if len(create.Params) != 2 || create.Params[1].Name != "description" || !create.Params[1].Nullable || !create.Params[1].HasDefault {
		t.Fatalf("create params = %+v", create.Params)
	}
	if len(update.Params) != 3 || update.Params[0].Type != schema.FieldUUID {
		t.Fatalf("update params = %+v", update.Params)
	}
	if update.Params[0].HasDefault || !update.Params[1].HasDefault || !update.Params[2].HasDefault {
		t.Fatalf("only mutable update fields should be optional: %+v", update.Params)
	}
	if len(deleteMany.Params) != 1 || !deleteMany.Params[0].IsList || deleteMany.ReturnType != "Int" {
		t.Fatalf("deleteMany = %+v", deleteMany)
	}
	for name, api := range got.APIs {
		if api.Description == "" {
			t.Errorf("generated API %s has no description", name)
		}
		for _, param := range api.Params {
			if param.Description == "" {
				t.Errorf("generated API parameter %s.%s has no description", name, param.Name)
			}
		}
	}
}

func TestBuildSchemaJSON_Full(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		ModelFields: map[string]map[string]int{"User": {"id": 1, "name": 2}},
		APIs:        map[string]int{"getUser": 10, "listUser": 11},
		APIParams:   map[string]map[string]int{"getUser": {"id": 1}},
	}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name:       "User",
				Directives: []*ast.Directive{{Name: "crud"}},
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
			APIs: []*ast.ApiDecl{{
				Name:       "getUser",
				ReturnType: &ast.TypeRef{Name: "User"},
				Params:     []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
			}},
		}},
	}

	generator = mustNewGenerator(t, GeneratorConfig{IDs: completeFixtureAPIIDs(result, generator.ids)})
	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("should produce JSON")
	}
	s := string(data)
	if !strings.Contains(s, "User") {
		t.Error("missing User model")
	}
	if !strings.Contains(s, "getUser") {
		t.Error("missing getUser API")
	}
}

func TestBuildSchemaJSON_SkipsHiddenAndRelation(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "password": 2, "posts": 3},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "internal"}}},
					{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}}, // relation
				},
			}},
		}},
	}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if strings.Contains(s, "password") {
		t.Error("@internal field should be excluded")
	}
	// "posts" is a relation field — should be included but marked relation:true
	if !strings.Contains(s, "posts") {
		t.Error("relation field should be included in schema")
	}
	if !strings.Contains(s, `"relation":true`) {
		t.Error("relation field should have relation:true flag")
	}
}

func TestBuildSchemaJSON_WithExtendStubs(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "phone": 2},
		"Post": {"id": 1},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/post.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					},
				}},
				Extends: []*ast.ExtendDecl{{
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "phone", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
			},
		},
	}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	// User from extend stub should be in schema
	if !strings.Contains(s, "User") {
		t.Error("extend stub User should be in schema")
	}
}

func TestBuildSchemaJSON_WithAPIPaginatedAndDeprecated(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"search": 1, "browse": 2},
		APIParams: map[string]map[string]int{"search": {"page": 1, "pageSize": 2}},
	}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			APIs: []*ast.ApiDecl{{
				Name:       "search",
				ReturnType: &ast.TypeRef{Name: "User", IsList: true},
				Directives: []*ast.Directive{
					{Name: "paginate", Args: []*ast.NamedArg{{Name: "defaultPageSize", Value: &ast.Literal{Kind: token.Int, Value: "50"}}}},
					{Name: "deprecated", Args: []*ast.NamedArg{{Name: "reason", Value: &ast.Literal{Kind: token.String, Value: "Use browse"}}}},
				},
			}, {
				Name:       "browse",
				ReturnType: &ast.TypeRef{Name: "User", IsList: true},
				Directives: []*ast.Directive{{Name: "deprecated"}},
			}},
		}},
	}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got schema.Schema
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	api := got.APIs["search"]
	if !api.Paginated || api.DefaultPageSize != 50 || !api.Deprecated || api.DeprecatedReason != "Use browse" {
		t.Fatalf("paginated API metadata = %+v", api)
	}
	if len(api.Params) != 2 || api.Params[0].Name != "page" || !api.Params[0].HasDefault || api.Params[1].Name != "pageSize" || !api.Params[1].HasDefault {
		t.Fatalf("paginated API params = %+v", api.Params)
	}
	if api := got.APIs["browse"]; !api.Deprecated || api.DeprecatedReason != "" || api.DefaultPageSize != 0 {
		t.Fatalf("deprecated API without reason = %+v", api)
	}
}

func TestGenerateSchemaFileInjectsPaginatedAPIParams(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"browseUsers": 1},
		APIParams: map[string]map[string]int{"browseUsers": {"status": 1, "page": 2, "pageSize": 3}},
	}})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/user.luxo",
		APIs: []*ast.ApiDecl{{
			Name:       "browseUsers",
			Params:     []*ast.ParamDecl{{Name: "status", Type: &ast.TypeRef{Name: "String", Nullable: true}}},
			ReturnType: &ast.TypeRef{Name: "User", IsList: true},
			Directives: []*ast.Directive{{Name: "paginate", Args: []*ast.NamedArg{{
				Name: "defaultPageSize", Value: &ast.Literal{Kind: token.Int, Value: "50"},
			}}}},
		}},
	}}}

	src := string(generator.generateSchemaFile(result, "luxo", nil))
	for _, want := range []string{
		"DefaultPageSize: 50",
		`Name: "page", Type: schema.FieldInt, TypeName: "Int", HasDefault: true`,
		`Name: "pageSize", Type: schema.FieldInt, TypeName: "Int", HasDefault: true`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("generated @paginate schema missing %q:\n%s", want, src)
		}
	}
}

func TestBuildSchemaJSONMarksDeclaredPrimaryKey(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{"Product": {"sku": 7, "name": 8}}}})

	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/product.luxo",
		Models: []*ast.ModelDecl{{
			Name: "Product",
			Fields: []*ast.FieldDecl{
				{Name: "sku", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			},
		}},
	}}}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"name":"sku"`) || !strings.Contains(string(data), `"primaryKey":true`) {
		t.Fatalf("schema does not mark declared primary key: %s", data)
	}
}

func TestBuildSchemaJSONIncludesInheritedFieldIDs(t *testing.T) {
	base := &ast.ModelDecl{Name: "Base", Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}}}}
	child := &ast.ModelDecl{Name: "Child", Parents: []string{"Base"}, Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}}}
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{base, child}}}}
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Base": {"id": 1}, "Child": {"name": 1, "id": 7},
	}}})
	data, err := g.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var exported schema.Schema
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	if child := exported.Models["Child"]; child != nil {
		for _, field := range child.Fields {
			if field.Name == "id" && field.ID == 7 && field.PrimaryKey {
				return
			}
		}
	}
	t.Fatalf("inherited field missing child-specific ID: %s", data)
}

func TestBuildSchemaJSONPreservesDocumentationAndRelationMetadata(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{
		IDs: StableIDs{
			ModelFields: map[string]map[string]int{
				"Task":    {"id": 1, "projectId": 2, "project": 3},
				"Project": {"id": 1, "name": 2},
			},
			APIs:      map[string]int{"getTask": 10},
			APIParams: map[string]map[string]int{"getTask": {"id": 1}},
		},
		Events: &EventContext{ModelModule: map[string]string{"Task": "task", "Project": "project"}},
	})
	result := &semantic.Result{Files: []*ast.File{
		{
			Name: "origin/task/model.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Task", Doc: "A unit of work.",
				Fields: []*ast.FieldDecl{
					{Name: "id", Doc: "Task identifier.", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
					{Name: "projectId", Doc: "Owning project key.", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "project", Doc: "Owning project.", Type: &ast.TypeRef{Name: "Project"}},
				},
			}},
			APIs: []*ast.ApiDecl{{
				Name: "getTask", Doc: "Fetch one task.",
				Params:     []*ast.ParamDecl{{Name: "id", Doc: "Task identifier.", Type: &ast.TypeRef{Name: "Int"}}},
				ReturnType: &ast.TypeRef{Name: "Task"}, Directives: []*ast.Directive{{Name: "auth"}},
			}},
		},
		{
			Name: "origin/project/model.luxo",
			Models: []*ast.ModelDecl{{Name: "Project", Fields: []*ast.FieldDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			}}},
		},
	}}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got schema.Schema
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	task := got.Models["Task"]
	if task.Description != "A unit of work." {
		t.Fatalf("model description = %q", task.Description)
	}
	fields := make(map[string]*schema.Field, len(task.Fields))
	for index := range task.Fields {
		fields[task.Fields[index].Name] = &task.Fields[index]
	}
	if id := fields["id"]; id.Description != "Task identifier." || !id.PrimaryKey || len(id.Directives) != 1 || id.Directives[0] != "id" {
		t.Fatalf("id metadata = %#v", id)
	}
	relation := fields["project"]
	if relation.Description != "Owning project." || relation.RelationKind != schema.RelationBelongsTo || relation.LocalKey != "projectId" || relation.RemoteKey != "id" || relation.TargetModule != "project" {
		t.Fatalf("relation metadata = %#v", relation)
	}
	api := got.APIs["getTask"]
	if api.Description != "Fetch one task." || len(api.Directives) != 1 || api.Directives[0] != "auth" || api.Params[0].Description != "Task identifier." {
		t.Fatalf("API metadata = %#v", api)
	}
}

func TestBuildSchemaJSONMergesExtensionAndKeepsProjectionLocal(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"svc:resolve:Post:userId": 1}, APIParams: map[string]map[string]int{"svc:resolve:Post:userId": {"keys": 1, "shape": 2}}, ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "posts": 10},
		"Post": {"id": 1, "userId": 2},
	}}})

	user := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
		{Name: "name", Doc: "Public user name.", Type: &ast.TypeRef{Name: "String"}},
	}}
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
	}}
	result := &semantic.Result{Files: []*ast.File{
		{Name: "origin/user.luxo", Models: []*ast.ModelDecl{user}},
		{Name: "origin/post.luxo", Models: []*ast.ModelDecl{post}, Extends: []*ast.ExtendDecl{{
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
				{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
			},
		}}},
	}}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got schema.Schema
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	fields := make(map[string]schema.Field)
	for _, field := range got.Models["User"].Fields {
		fields[field.Name] = field
	}
	if len(fields) != 3 || fields["name"].Module != "" || fields["posts"].Module != "post" {
		t.Fatalf("merged User fields = %#v", fields)
	}
	if fields["name"].Description != "Public user name." {
		t.Fatalf("extension replaced authoritative field metadata: %#v", fields["name"])
	}
}

func TestWriteAPIRegistrationSchema_Paginated(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"listUser": 30}}})

	var b strings.Builder
	generator.writeAPIRegistrationSchema(&b, schemaAPIInfo{name: "listUser", moduleName: "user", returnType: &ast.TypeRef{Name: "User", IsList: true}, paginated: true, defaultPageSize: 20}, nil, "")
	src := b.String()

	if !strings.Contains(src, "Paginated: true") {
		t.Errorf("missing Paginated:\n%s", src)
	}
	if !strings.Contains(src, "ReturnList: true") {
		t.Errorf("missing ReturnList:\n%s", src)
	}
}

func TestBuildSchemaJSON_WithEnumsAndTypes(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User":        {"id": 1, "name": 2, "role": 3},
		"AuthPayload": {"member": 1, "token": 2},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/auth.luxo",
			Enums: []*ast.EnumDecl{
				{Name: "MemberRole", Values: []string{"OWNER", "ADMIN", "VIEWER"}},
			},
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "role", Type: &ast.TypeRef{Name: "MemberRole"}},
				},
			}},
			Types: []*ast.TypeDecl{{
				Name: "AuthPayload",
				Fields: []*ast.FieldDecl{
					{Name: "member", Type: &ast.TypeRef{Name: "User"}},
					{Name: "token", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
		}},
	}

	enums := map[string]bool{"MemberRole": true}
	data, err := generator.BuildSchemaJSON(result, enums)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)

	// Enum
	if !strings.Contains(s, `"MemberRole"`) {
		t.Error("should contain enum name")
	}
	if !strings.Contains(s, `"OWNER"`) {
		t.Error("should contain enum value")
	}

	// Type
	if !strings.Contains(s, `"AuthPayload"`) {
		t.Error("should contain type name")
	}
	if !strings.Contains(s, `"token"`) {
		t.Error("should contain type field")
	}

	// Model field with enum type
	if !strings.Contains(s, `"typeName":"MemberRole"`) {
		t.Error("should contain typeName for enum field")
	}

	// Relation flag
	if !strings.Contains(s, `"typeName":"User"`) {
		t.Error("should contain typeName for type field referencing model")
	}
}

func TestBuildSchemaTypes_NilTypeSkipped(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Types: []*ast.TypeDecl{{
				Name: "Broken",
				Fields: []*ast.FieldDecl{
					{Name: "ok", Type: &ast.TypeRef{Name: "String"}},
					{Name: "noType", Type: nil},
				},
			}},
		}},
	}
	data, err := BuildSchemaJSON(result, nil, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{"Broken": {"ok": 1, "noType": 2}}}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.Contains(s, "ok") {
		t.Error("should contain ok field")
	}
	if strings.Contains(s, "noType") {
		t.Error("nil type field should be skipped")
	}
}

func TestBuildSchemaModels_IsList(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Post": {"id": 1, "tags": 2},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/post.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "Post",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "tags", Type: &ast.TypeRef{Name: "String", IsList: true}},
				},
			}},
		}},
	}
	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"isList":true`) {
		t.Error("should have isList:true for list field")
	}
}

func TestBuildSchemaModels_IncludesComputed(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "fullName": 3},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "fullName", Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
				},
			}},
		}},
	}
	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"name":"fullName"`) || !strings.Contains(string(data), `"computed":true`) {
		t.Error("computed field should be included")
	}
}

func TestWriteTypeRegistration(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"AuthPayload": {"token": 1, "user": 2},
	}}})

	td := &ast.TypeDecl{
		Name: "AuthPayload", Doc: "Authentication result.",
		Fields: []*ast.FieldDecl{
			{Name: "token", Type: &ast.TypeRef{Name: "String"}},
			{Name: "user", Type: &ast.TypeRef{Name: "User", IsList: false}},
		},
	}
	enums := map[string]bool{}

	var b strings.Builder
	generator.writeTypeRegistration(&b, td, "test", enums)
	src := b.String()

	checks := []string{
		"RegisterType",
		`Name: "AuthPayload"`,
		`Description: "Authentication result."`,
		`Name: "token"`,
		"schema.FieldString",
		`Name: "user"`,
		`TypeName: "User"`,
	}
	for _, check := range checks {
		if !strings.Contains(src, check) {
			t.Errorf("missing %q in output:\n%s", check, src)
		}
	}
}

func TestWriteTypeRegistrationRelationFieldModel(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"MetricTimeSeries": {"apiName": 1, "points": 2},
	}}})

	td := &ast.TypeDecl{
		Name: "MetricTimeSeries",
		Fields: []*ast.FieldDecl{
			{Name: "apiName", Type: &ast.TypeRef{Name: "String"}},
			{Name: "points", Type: &ast.TypeRef{Name: "MetricPoint", IsList: true}},
		},
	}

	var b strings.Builder
	generator.writeTypeRegistration(&b, td, "test", map[string]bool{})
	src := b.String()

	// Nested type/model references must register as FieldModel — the columnar
	// converter dispatches blob decoding on Type==FieldModel, and FieldString
	// would make it misread the blob as a scalar string array.
	if !strings.Contains(src, `Name: "points", Type: schema.FieldModel, TypeName: "MetricPoint"`) {
		t.Errorf("relation field should register as FieldModel:\n%s", src)
	}
	if !strings.Contains(src, `Name: "apiName", Type: schema.FieldString`) {
		t.Errorf("scalar field should stay FieldString:\n%s", src)
	}
}

func TestGenerateSchemaFile_WithTypes(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User":        {"id": 1},
		"AuthPayload": {"token": 1, "expiresAt": 2},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/auth.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				},
			}},
			Types: []*ast.TypeDecl{{
				Name: "AuthPayload",
				Fields: []*ast.FieldDecl{
					{Name: "token", Type: &ast.TypeRef{Name: "String"}},
					{Name: "expiresAt", Type: &ast.TypeRef{Name: "DateTime"}},
				},
			}},
		}},
	}

	code := generator.generateSchemaFile(result, "luxo", nil)
	if code == nil {
		t.Fatal("should generate schema file with types")
	}
	src := string(code)

	checks := []string{
		"RegisterType",
		`Name: "AuthPayload"`,
		`Name: "token"`,
		"schema.FieldString",
		`Name: "expiresAt"`,
		"schema.FieldDateTime",
	}
	for _, check := range checks {
		if !strings.Contains(src, check) {
			t.Errorf("missing %q in schema:\n%s", check, src)
		}
	}
	if !strings.Contains(src, "s.InferTypeUsage()") {
		t.Errorf("generated schema must finalize type usage:\n%s", src)
	}
}

func TestBuildSchemaJSONInfersTypeUsage(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		ModelFields: map[string]map[string]int{
			"CreateInput": {"name": 1},
			"Payload":     {"name": 1},
		},
		APIs: map[string]int{"create": 1},
		APIParams: map[string]map[string]int{
			"create": {"input": 1},
		},
	}})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "api.luxo",
		Types: []*ast.TypeDecl{
			{Name: "CreateInput", Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}}},
			{Name: "Payload", Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}}},
		},
		APIs: []*ast.ApiDecl{{
			Name:       "create",
			Params:     []*ast.ParamDecl{{Name: "input", Type: &ast.TypeRef{Name: "CreateInput"}}},
			ReturnType: &ast.TypeRef{Name: "Payload"},
		}},
	}}}

	data, err := generator.BuildSchemaJSON(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	var decoded schema.Schema
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Types["CreateInput"].Usage != schema.TypeUsageInput {
		t.Fatalf("CreateInput usage = %q", decoded.Types["CreateInput"].Usage)
	}
	if decoded.Types["Payload"].Usage != schema.TypeUsageOutput {
		t.Fatalf("Payload usage = %q", decoded.Types["Payload"].Usage)
	}
}

// --- Federation tests ---

func TestBuildSchemaModels_ExtendFieldModule(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "posts": 10},
		"Post": {"id": 1, "title": 2},
	}}})

	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "user.luxo",
				Models: []*ast.ModelDecl{{
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
			},
			{
				Name: "post.luxo",
				Models: []*ast.ModelDecl{{
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "title", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
				Extends: []*ast.ExtendDecl{{
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
					},
				}},
			},
		},
	}

	s := schema.New()
	generator.buildSchemaModels(s, result, nil)

	user := s.Models["User"]
	if user == nil {
		t.Fatal("User model not registered")
	}

	// Find the posts field
	var postsField *schema.Field
	for i := range user.Fields {
		if user.Fields[i].Name == "posts" {
			postsField = &user.Fields[i]
			break
		}
	}
	if postsField == nil {
		t.Fatal("posts field not found in User model")
	}
	if postsField.Module != "post" {
		t.Errorf("posts.Module = %q, want %q", postsField.Module, "post")
	}
	if postsField.ForeignKey != "userId" {
		t.Errorf("posts.ForeignKey = %q, want %q", postsField.ForeignKey, "userId")
	}
	if !postsField.Relation {
		t.Error("posts should be a relation field")
	}

	// name field should have no module (same module as model)
	nameField := user.FieldByName("name")
	if nameField == nil {
		t.Fatal("name field not found")
	}
	if nameField.Module != "" {
		t.Errorf("name.Module should be empty, got %q", nameField.Module)
	}
}

func TestWriteModelRegistration_ExtendRelation(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "posts": 10},
	}}})

	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
		},
	}

	extendModules := map[string]string{
		"posts": "post",
	}

	var b strings.Builder
	generator.writeModelRegistration(&b, m, "base", nil, extendModules, nil, false)
	code := b.String()

	// Should include relation field with Module and ForeignKey
	if !strings.Contains(code, `Module: "post"`) {
		t.Errorf("missing Module in relation field:\n%s", code)
	}
	if !strings.Contains(code, `ForeignKey: "userId"`) {
		t.Errorf("missing ForeignKey in relation field:\n%s", code)
	}
	if !strings.Contains(code, `Relation: true`) {
		t.Errorf("missing Relation: true:\n%s", code)
	}
	if !strings.Contains(code, `IsList: true`) {
		t.Errorf("missing IsList: true:\n%s", code)
	}
}

func TestWriteModelRegistrationPreservesScalarTypeNameAndListShape(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Task": {"status": 1, "tags": 2, "key": 3, "note": 4},
	}}})
	model := &ast.ModelDecl{Name: "Task", Fields: []*ast.FieldDecl{
		{Name: "status", Type: &ast.TypeRef{Name: "TaskStatus"}},
		{Name: "tags", Type: &ast.TypeRef{Name: "String", IsList: true}},
		{Name: "key", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
		{Name: "note", Type: &ast.TypeRef{Name: "String", Nullable: true}},
	}}

	var output strings.Builder
	generator.writeModelRegistration(&output, model, "task", map[string]bool{"TaskStatus": true}, nil, nil, false)
	code := output.String()
	for _, expected := range []string{
		`Name: "status", Type: schema.FieldEnum, TypeName: "TaskStatus"`,
		`Name: "tags", Type: schema.FieldString, TypeName: "String", IsList: true`,
		`Name: "key", Type: schema.FieldInt, TypeName: "Int", PrimaryKey: true`,
		`Name: "note", Type: schema.FieldString, TypeName: "String", Nullable: true`,
	} {
		if !strings.Contains(code, expected) {
			t.Errorf("generated runtime schema missing %q:\n%s", expected, code)
		}
	}
	for _, inactive := range []string{"Nullable: false", "IsList: false", "Computed: false", "PrimaryKey: false"} {
		if strings.Contains(code, inactive) {
			t.Errorf("generated runtime schema explicitly sets the zero value %q:\n%s", inactive, code)
		}
	}
}

func TestWriteModelRegistrationPreservesNullableRelation(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Task": {"assignee": 1},
	}}})
	model := &ast.ModelDecl{Name: "Task", Fields: []*ast.FieldDecl{
		{Name: "assignee", Type: &ast.TypeRef{Name: "User", Nullable: true}},
	}}

	var output strings.Builder
	generator.writeModelRegistration(&output, model, "task", nil, nil, nil, false)
	code := output.String()
	if !strings.Contains(code, `Name: "assignee", Type: schema.FieldModel, TypeName: "User", Nullable: true`) {
		t.Fatalf("generated runtime schema lost nullable relation metadata:\n%s", code)
	}
}

func TestBuildSchemaModels_SameModuleRelationNoModule(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "posts": 10},
		"Post": {"id": 1, "title": 2},
	}}})

	// User and Post in same file — relation is NOT cross-module
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "user.luxo",
			Models: []*ast.ModelDecl{
				{
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					},
				},
				{
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "title", Type: &ast.TypeRef{Name: "String"}},
					},
				},
			},
		}},
	}

	s := schema.New()
	generator.buildSchemaModels(s, result, nil)

	user := s.Models["User"]
	for i := range user.Fields {
		if user.Fields[i].Name == "posts" {
			if user.Fields[i].Module != "" {
				t.Errorf("same-module relation should have empty Module, got %q", user.Fields[i].Module)
			}
			return
		}
	}
}

func TestBuildSchemaModels_HasExtendFields(t *testing.T) {
	s := schema.New()
	s.RegisterModel(&schema.Model{
		Name: "User",
		Fields: []schema.Field{
			{ID: 1, Name: "id", Type: schema.FieldInt},
			{ID: 2, Name: "name", Type: schema.FieldString},
			{ID: 10, Name: "posts", Type: schema.FieldModel, Relation: true, Module: "post"},
		},
	})

	if !s.Models["User"].HasExtendFields() {
		t.Error("User should have extend fields")
	}

	s.RegisterModel(&schema.Model{
		Name: "Post",
		Fields: []schema.Field{
			{ID: 1, Name: "id", Type: schema.FieldInt},
		},
	})

	if s.Models["Post"].HasExtendFields() {
		t.Error("Post should not have extend fields")
	}
}

func TestExplicitByExportsBothRelationKeys(t *testing.T) {
	input := analyzePermissionFixture(t, `model User @noTime { id: Int @id externalId: String }
model Post @noTime { id: Int @id authorId: String author: User? @by(authorId -> externalId) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	g := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "externalId": 2}, "Post": {"id": 1, "authorId": 2, "author": 3},
	})
	data, err := g.BuildSchemaJSON(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	var exported schema.Schema
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	for _, field := range exported.Models["Post"].Fields {
		if field.Name == "author" {
			if field.LocalKey != "authorId" || field.RemoteKey != "externalId" || field.TypeName != "User" {
				t.Fatalf("explicit relation was exported with incorrect keys: %+v", field)
			}
			return
		}
	}
	t.Fatal("explicit relation was omitted from the exported model")
}

func TestInferForeignKeyLocalListUsesDeclaredPrimaryKey(t *testing.T) {
	owner := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "code", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
	}}
	list := &ast.FieldDecl{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}}
	if key := inferForeignKey(owner, list, nil); key != "userCode" {
		t.Fatalf("expected userCode, got %q", key)
	}
}

func TestInferForeignKey_ExplicitBy(t *testing.T) {
	f := &ast.FieldDecl{
		Name: "posts",
		Type: &ast.TypeRef{Name: "Post", IsList: true},
		Directives: []*ast.Directive{{
			Name: "by",
			Args: []*ast.NamedArg{
				{Value: &ast.Ident{Name: "id"}},
				{Value: &ast.Ident{Name: "authorId"}},
			},
		}},
	}
	fk := inferForeignKey(&ast.ModelDecl{Name: "User"}, f, nil)
	if fk != "authorId" {
		t.Errorf("expected authorId, got %q", fk)
	}
}

func TestInferForeignKey_BelongsTo(t *testing.T) {
	f := &ast.FieldDecl{
		Name: "author",
		Type: &ast.TypeRef{Name: "User"},
	}
	fk := inferForeignKey(&ast.ModelDecl{Name: "Post"}, f, nil)
	if fk != "id" {
		t.Errorf("belongsTo should return 'id', got %q", fk)
	}
}

func TestGenerateSchemaFile_WithExtendResolve(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "posts": 10},
		"Post": {"id": 1, "title": 2},
	}, APIs: map[string]int{
		"getUser":                 1,
		"svc:batchLoad:Post":      50,
		"svc:resolve:Post:userId": 51,
	}}})

	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "user.luxo",
				Models: []*ast.ModelDecl{{
					Name: "User",
					Fields: []*ast.FieldDecl{
						testField("id", "Int", &ast.Directive{Name: "id"}),
						{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					},
					Directives: []*ast.Directive{{Name: "crud"}},
				}},
			},
			{
				Name: "post.luxo",
				Models: []*ast.ModelDecl{{
					Name: "Post",
					Fields: []*ast.FieldDecl{
						testField("id", "Int", &ast.Directive{Name: "id"}),
						{Name: "title", Type: &ast.TypeRef{Name: "String"}},
					},
					Directives: []*ast.Directive{{Name: "crud"}},
				}},
				Extends: []*ast.ExtendDecl{{
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
					},
				}},
			},
		},
	}

	src := generator.generateSchemaFile(result, "app", nil)
	code := string(src)

	// Should register svc:batchLoad and svc:resolve APIs
	if !strings.Contains(code, "svc:batchLoad:Post") {
		t.Errorf("missing batchLoad API registration:\n%s", code)
	}
	if !strings.Contains(code, "svc:resolve:Post:userId") {
		t.Errorf("missing resolve API registration:\n%s", code)
	}
}

func TestGenerateSchemaFileUsesExtendedModelPrimaryKey(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModelModule:  map[string]string{"Product": "product", "Review": "review"},
		ModelIDField: map[string]string{"Product": "sku", "Review": "id"},
		ModelIDType:  map[string]string{"Product": "String", "Review": "Int"},
		ModelFields: map[string]map[string]bool{
			"Product": {"sku": true, "name": true},
			"Review":  {"id": true, "productSku": true},
		},
	}, IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Product": {"sku": 1, "reviews": 10},
		"Review":  {"id": 1, "productSku": 2},
	}, APIs: map[string]int{"svc:resolve:Review:productSku": 51}}})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/review.luxo",
		Models: []*ast.ModelDecl{{
			Name: "Review",
			Fields: []*ast.FieldDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "productSku", Type: &ast.TypeRef{Name: "String"}},
			},
		}},
		Extends: []*ast.ExtendDecl{{
			Name:   "Product",
			Fields: []*ast.FieldDecl{{Name: "reviews", Type: &ast.TypeRef{Name: "Review", IsList: true}}},
		}},
	}}}

	code := string(generator.generateSchemaFile(result, "app", nil))
	for _, want := range []string{
		`ForeignKey: "productSku"`,
		`LocalKey: "sku", RemoteKey: "productSku"`,
		`Name: "svc:resolve:Review:productSku"`,
		`Name: "keys", Type: schema.FieldString, TypeName: "String", IsList: true`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("custom primary-key schema missing %q:\n%s", want, code)
		}
	}
}

func TestFederationSchemaUsesOwnerKeyAcrossProjections(t *testing.T) {
	owner := parseStreamEnumSource(t, "origin/catalog/model.luxo", `model Product @noTime { sku: String @id id: String }`)
	consumer := parseStreamEnumSource(t, "origin/review/model.luxo", `
model Review @noTime { productSku: String owner: String }
extend Product { id: String sku: String reviews: [Review] latest: Review? @by(sku -> owner) }`)
	result := semantic.AnalyzeModules([]*ast.File{owner, consumer})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	g := mustNewGenerator(t, GeneratorConfig{Events: BuildEventContext(result.Files, "example.test/catalog"), IDs: StableIDs{
		APIs: map[string]int{"svc:batchLoad:Product": 1, "svc:resolve:Review:productSku": 2, "svc:resolve:Review:owner": 3},
		APIParams: map[string]map[string]int{
			"svc:batchLoad:Product":         {"keys": 1},
			"svc:resolve:Review:productSku": {"keys": 1, "shape": 2},
			"svc:resolve:Review:owner":      {"keys": 1, "shape": 2},
		},
		ModelFields: map[string]map[string]int{
			"Product": {"id": 1, "sku": 2, "reviews": 3, "latest": 4},
			"Review":  {"productSku": 1, "owner": 2},
		},
	}})
	metadata, err := g.BuildSchema(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	model := metadata.Models["Product"]
	if model.PrimaryKeyField().Name != "sku" || model.FieldByName("id").PrimaryKey {
		t.Fatal("projection changed owner identity")
	}
	code := string(g.generateSchemaFile(&semantic.Result{Files: []*ast.File{consumer}}, "app", nil))
	for _, tc := range []struct {
		name, fk, literal string
		kind              schema.RelationKind
	}{
		{"reviews", "productSku", "RelationHasMany", schema.RelationHasMany},
		{"latest", "owner", "RelationHasOne", schema.RelationHasOne},
	} {
		field := model.FieldByName(tc.name)
		if field == nil || field.RelationKind != tc.kind || field.LocalKey != "sku" || field.RemoteKey != tc.fk || field.ForeignKey != tc.fk {
			t.Errorf("exported %s = %+v", tc.name, field)
		}
		want := fmt.Sprintf(`ForeignKey: %q, RelationKind: schema.%s, LocalKey: "sku", RemoteKey: %q`, tc.fk, tc.literal, tc.fk)
		if !strings.Contains(code, want) {
			t.Errorf("registration missing %s:\n%s", want, code)
		}
	}
}

func TestProjectionSchemaIncludesOnlyUnconditionalOwnerKey(t *testing.T) {
	owner := parseStreamEnumSource(t, "origin/catalog/model.luxo", `
model PublicProduct @noTime {
  sku: String @id
  id: Int
  label: String
  secret: String @hidden
  detail: String? @visible(1 == 2)
}
`)
	consumer := parseStreamEnumSource(t, "origin/review/model.luxo", `
extend PublicProduct {}
`)
	project := semantic.AnalyzeModules([]*ast.File{owner, consumer})
	if len(project.Errors) != 0 {
		t.Fatal(project.Errors)
	}
	g := mustNewGenerator(t, GeneratorConfig{Events: BuildEventContext(project.Files, ""), IDs: StableIDs{
		ModelFields: map[string]map[string]int{
			"PublicProduct": {"sku": 13, "id": 2, "label": 3, "secret": 4, "detail": 5},
		},
	}})
	view := *project
	view.Files = project.Files[1:]
	metadata, err := g.BuildSchema(&view, nil)
	if err != nil {
		t.Fatal(err)
	}
	product := metadata.Models["PublicProduct"]
	if key := product.PrimaryKeyField(); len(product.Fields) != 1 || key == nil || key.Name != "sku" || key.Type != schema.FieldString || key.ID != 13 || key.Module != "" {
		t.Fatalf("expected only the owning model's String key, got %+v", product.Fields)
	}
	code := string(g.generateSchemaFile(&view, "app", nil))
	if !strings.Contains(code, `ID: 13, Name: "sku", Type: schema.FieldString, TypeName: "String", PrimaryKey: true`) {
		t.Fatalf("missing projected primary key:\n%s", code)
	}
	for _, name := range []string{"id", "label", "secret", "detail"} {
		if strings.Contains(code, fmt.Sprintf("Name: %q", name)) {
			t.Errorf("independently generated schema published %q:\n%s", name, code)
		}
	}
}

func TestSameModuleExtensionPreservesExplicitJoinKeys(t *testing.T) {
	file := parseStreamEnumSource(t, "origin/catalog/model.luxo", `
model Product @noTime { sku: String @id ownerKey: Int }
model User @noTime { key: Int @id }
extend Product { owner: User @by(ownerKey -> key) }`)
	result := semantic.AnalyzeModules([]*ast.File{file})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Product": {"sku": 1, "ownerKey": 2, "owner": 3}, "User": {"key": 1},
	}}})
	metadata, err := g.BuildSchema(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	field := metadata.Models["Product"].FieldByName("owner")
	if field == nil || field.LocalKey != "ownerKey" || field.RemoteKey != "key" {
		t.Fatalf("local extension was rebound to the federation key: %+v", field)
	}
}

func TestInheritedExtensionProjectionPreservesGeneratedJoinKeys(t *testing.T) {
	const models = `
model Note : Base @noTime { summary: String }
model Tag @noTime { id: Int @id baseId: Int noteId: Int alternateId: Int }
model Base @noTime { id: Int @id oldKey: Int }
extend Base { tags: [Tag] %s }
`
	for _, sample := range []struct{ name, owner, projection, local, parentRemote, childRemote string }{
		{"omitted", "@by(oldKey -> noteId)", "", "oldKey", "noteId", "noteId"},
		{"same", "@by(oldKey -> noteId)", "@by(oldKey -> noteId)", "oldKey", "noteId", "noteId"},
		{"implicit parent", "", "", "id", "baseId", "noteId"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			for _, isolated := range []bool{false, true} {
				projection := parseStreamEnumSource(t, "origin/notes/project.luxo", "extend Note { tags: [Tag] "+sample.projection+" }")
				file := parseStreamEnumSource(t, "origin/notes/model.luxo", fmt.Sprintf(models, sample.owner))
				result := semantic.AnalyzeWithOptions([]*ast.File{projection, file}, semantic.Options{ModuleIsolation: isolated})
				if len(result.Errors) != 0 {
					t.Fatal(result.Errors)
				}
				if _, err := CompileWire(result.Files); err != nil {
					t.Fatal(err)
				}
				generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
					"Note": {"id": 1, "oldKey": 2, "summary": 3, "tags": 4},
					"Base": {"id": 1, "oldKey": 2, "tags": 3},
					"Tag":  {"id": 1, "baseId": 2, "noteId": 3, "alternateId": 4},
				}}})
				metadata, err := generator.BuildSchema(result, nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, owner := range []struct{ model, remote string }{{"Base", sample.parentRemote}, {"Note", sample.childRemote}} {
					field := metadata.Models[owner.model].FieldByName("tags")
					if field == nil || field.LocalKey != sample.local || field.RemoteKey != owner.remote {
						t.Errorf("isolated=%t: projection changed %s.tags: %+v", isolated, owner.model, field)
					}
				}
			}
		})
	}
}

func TestGenerateSchemaFileWithRemoteNamedLoad(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{remoteLoadCalls: map[string][]loadCallInfo{
		"user": {{
			modelName:    "User",
			argNames:     []string{"email"},
			argTypeNames: []string{"String"},
		}},
	}}, IDs: StableIDs{
		APIs:      map[string]int{"svc:load:User:email": 73},
		APIParams: map[string]map[string]int{"svc:load:User:email": {"email": 6}},
	}})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/user.luxo",
		Models: []*ast.ModelDecl{{
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "email", Type: &ast.TypeRef{Name: "String"}},
			},
		}},
	}}}

	code := string(generator.generateSchemaFile(result, "luxo", nil))
	for _, check := range []string{
		`ID: 73, Name: "svc:load:User:email", Module: "user"`,
		`ID: 6, Name: "email", Type: schema.FieldString, TypeName: "String", IsList: true`,
	} {
		if !strings.Contains(code, check) {
			t.Errorf("named load schema missing %q:\n%s", check, code)
		}
	}
}

func TestSchemaJSONUsesImplicitCustomTargetKey(t *testing.T) {
	input := analyzePermissionFixture(t, `model Target @noTime { key: String @id }
model Source @noTime { id: Int @id targetKey: String? target: Target? }
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Source": {"id": 1, "targetKey": 2, "target": 3}, "Target": {"key": 1},
	}})
	for _, context := range []*EventContext{nil, BuildEventContext(input.Files, "example.com/app")} {
		data, err := BuildSchemaJSON(input, nil, GeneratorConfig{Driver: DriverPG, IDs: ids, Events: context})
		if err != nil {
			t.Fatal(err)
		}
		var exported schema.Schema
		if err := json.Unmarshal(data, &exported); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, field := range exported.Models["Source"].Fields {
			if field.Name != "target" {
				continue
			}
			found = true
			if field.RelationKind != schema.RelationBelongsTo || field.LocalKey != "targetKey" || field.RemoteKey != "key" {
				t.Fatalf("custom key discarded: %+v", field)
			}
		}
		if !found {
			t.Fatal("relation missing from exported schema")
		}
	}
}
