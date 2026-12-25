package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func (g *GeneratorContext) generateInferredHandler(b *strings.Builder, api *ast.ApiDecl, inf *InferredAPI, enums map[string]bool, m *ast.ModelDecl) {
	handlers := inferredHandlers{GeneratorContext: g, models: inferModels(m), enums: enums}
	handlers.writeHandler(b, api, inf, m)
}

func inferModels(ms ...*ast.ModelDecl) map[string]*ast.ModelDecl {
	m := make(map[string]*ast.ModelDecl)
	for _, model := range ms {
		m[model.Name] = model
	}
	return m
}

func TestGeneratedInferredManagedTimestampHandlers(t *testing.T) {
	runGeneratedFixture(t, `
model Item { id: Int @id }
model ArchivedItem @noTime @soft { id: Int @id }
api getItemByCreatedAt(value: DateTime): Item
api listItemsByUpdatedAtNotIn
api listItemsByCreatedAtBetweenOrIdOrderByUpdatedAtDesc(from: DateTime, until: DateTime, id: Int): [Item]
api listArchivedItemsByDeletedAtIsNullOrderByDeletedAtDesc
`, `package generated
import "github.com/light-speak/luxo/pkg/lux/api"
var _ func(*App) api.HandlerFunc = handleGetItemByCreatedAt
var _ func(*App) api.HandlerFunc = handleListItemsByUpdatedAtNotIn
var _ func(*App) api.HandlerFunc = handleListItemsByCreatedAtBetweenOrIdOrderByUpdatedAtDesc
var _ func(*App) api.HandlerFunc = handleListArchivedItemsByDeletedAtIsNullOrderByDeletedAtDesc
`, StableIDs{ModelFields: map[string]map[string]int{
		"Item": {"id": 1}, "ArchivedItem": {"id": 1, "deletedAt": 2},
	}})
}

func TestInferAPIBasic(t *testing.T) {
	models := inferModels(
		testModel("User", nil, []*ast.FieldDecl{
			testField("id", "Int"),
			testField("email", "String"),
			testField("name", "String"),
			testField("role", "String"),
			testField("age", "Int"),
			testField("createdAt", "DateTime"),
		}),
	)

	tests := []struct {
		name       string
		wantAction string
		wantModel  string
		wantFields int
	}{
		{"getUserByEmail", "get", "User", 1},
		{"listUsersByRole", "list", "User", 1},
		{"countUsersByRole", "count", "User", 1},
		{"existsUserByEmail", "exists", "User", 1},
		{"deleteUserByEmail", "delete", "User", 1},
		{"getUserByNameAndRole", "get", "User", 2},
		{"getUserByEmailOrName", "get", "User", 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inf := InferAPI(tt.name, models)
			if inf == nil {
				t.Fatal("inferAPI returned nil")
			}
			if inf.Action != tt.wantAction {
				t.Errorf("action = %q, want %q", inf.Action, tt.wantAction)
			}
			if inf.ModelName != tt.wantModel {
				t.Errorf("model = %q, want %q", inf.ModelName, tt.wantModel)
			}
			total := 0
			for _, g := range inf.Groups {
				total += len(g.Clauses)
			}
			if total != tt.wantFields {
				t.Errorf("fields = %d, want %d", total, tt.wantFields)
			}
		})
	}
}

func TestInferAPIOperators(t *testing.T) {
	models := inferModels(
		testModel("User", nil, []*ast.FieldDecl{
			testField("id", "Int"),
			testField("name", "String"),
			testField("age", "Int"),
			testField("createdAt", "DateTime"),
			testField("active", "Boolean"),
			testField("deletedAt", "DateTime"),
		}),
	)

	tests := []struct {
		name   string
		wantOp string
	}{
		{"listUsersByNameContaining", "containing"},
		{"listUsersByAgeGreaterThan", "gt"},
		{"listUsersByAgeLessThan", "lt"},
		{"listUsersByActiveTrue", "true"},
		{"listUsersByActiveFalse", "false"},
		{"listUsersByDeletedAtIsNull", "isNull"},
		{"listUsersByDeletedAtIsNotNull", "isNotNull"},
		{"listUsersByAgeBetween", "between"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inf := InferAPI(tt.name, models)
			if inf == nil {
				t.Fatal("inferAPI returned nil")
			}
			if len(inf.Groups) == 0 || len(inf.Groups[0].Clauses) == 0 {
				t.Fatal("no clauses")
			}
			op := inf.Groups[0].Clauses[0].Op
			if op != tt.wantOp {
				t.Errorf("op = %q, want %q", op, tt.wantOp)
			}
		})
	}
}

func TestBuildInferredParamsBasic(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("email", "String"),
		testField("name", "String"),
		testField("age", "Int"),
		testField("createdAt", "DateTime"),
	})
	models := inferModels(m)

	tests := []struct {
		apiName    string
		wantParams []struct {
			name     string
			typeName string
		}
	}{
		{
			"getUserByEmail",
			[]struct{ name, typeName string }{{"email", "String"}},
		},
		{
			"listUsersByNameContaining",
			[]struct{ name, typeName string }{{"keyword", "String"}},
		},
		{
			"listUsersByAgeBetween",
			[]struct{ name, typeName string }{{"ageFrom", "Int"}, {"ageTo", "Int"}},
		},
		{
			"getUserByCreatedAtBetween",
			[]struct{ name, typeName string }{{"createdAtFrom", "DateTime"}, {"createdAtTo", "DateTime"}},
		},
		{
			"getUserByNameAndEmail",
			[]struct{ name, typeName string }{{"name", "String"}, {"email", "String"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.apiName, func(t *testing.T) {
			inf := InferAPI(tt.apiName, models)
			if inf == nil {
				t.Fatal("inferAPI returned nil")
			}
			params := buildInferredParams(inf, m)
			if len(params) != len(tt.wantParams) {
				t.Fatalf("params = %d, want %d", len(params), len(tt.wantParams))
			}
			for i, want := range tt.wantParams {
				if params[i].Name != want.name {
					t.Errorf("params[%d].Name = %q, want %q", i, params[i].Name, want.name)
				}
				if params[i].Type.Name != want.typeName {
					t.Errorf("params[%d].Type = %q, want %q", i, params[i].Type.Name, want.typeName)
				}
			}
		})
	}
}

func TestBuildInferredParamsZeroParamOps(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("active", "Boolean"),
		testField("deletedAt", "DateTime"),
	})
	models := inferModels(m)

	tests := []string{
		"listUsersByActiveTrue",
		"listUsersByActiveFalse",
		"listUsersByDeletedAtIsNull",
		"listUsersByDeletedAtIsNotNull",
	}

	for _, apiName := range tests {
		t.Run(apiName, func(t *testing.T) {
			inf := InferAPI(apiName, models)
			if inf == nil {
				t.Fatal("inferAPI returned nil")
			}
			params := buildInferredParams(inf, m)
			if len(params) != 0 {
				t.Errorf("params = %d, want 0", len(params))
			}
		})
	}
}

func TestValidateInferredReturnTypeNil(t *testing.T) {
	api := &ast.ApiDecl{Name: "getUserByEmail"}
	inf := &InferredAPI{Action: "get", ModelName: "User"}
	msg := ValidateInferredReturnType(api, inf)
	if msg != "" {
		t.Errorf("expected empty, got %q", msg)
	}
}

func TestValidateInferredReturnTypeValid(t *testing.T) {
	tests := []struct {
		name   string
		action string
		rt     *ast.TypeRef
	}{
		{"get", "get", &ast.TypeRef{Name: "User"}},
		{"list", "list", &ast.TypeRef{Name: "User", IsList: true}},
		{"count", "count", &ast.TypeRef{Name: "Int"}},
		{"exists", "exists", &ast.TypeRef{Name: "Boolean"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &ast.ApiDecl{Name: "test", ReturnType: tt.rt}
			inf := &InferredAPI{Action: tt.action, ModelName: "User"}
			msg := ValidateInferredReturnType(api, inf)
			if msg != "" {
				t.Errorf("expected valid, got %q", msg)
			}
		})
	}
}

func TestValidateInferredReturnTypeInvalid(t *testing.T) {
	tests := []struct {
		name   string
		action string
		rt     *ast.TypeRef
	}{
		{"get returns list", "get", &ast.TypeRef{Name: "User", IsList: true}},
		{"get wrong model", "get", &ast.TypeRef{Name: "Post"}},
		{"list not list", "list", &ast.TypeRef{Name: "User"}},
		{"list wrong model", "list", &ast.TypeRef{Name: "Post", IsList: true}},
		{"count not int", "count", &ast.TypeRef{Name: "String"}},
		{"exists not bool", "exists", &ast.TypeRef{Name: "Int"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &ast.ApiDecl{Name: "test", ReturnType: tt.rt}
			inf := &InferredAPI{Action: tt.action, ModelName: "User"}
			msg := ValidateInferredReturnType(api, inf)
			if msg == "" {
				t.Error("expected error message")
			}
		})
	}
}

func TestInferAPIWithOrderBy(t *testing.T) {
	models := inferModels(
		testModel("User", nil, []*ast.FieldDecl{
			testField("name", "String"),
			testField("createdAt", "DateTime"),
		}),
	)
	inf := InferAPI("listUsersByNameOrderByCreatedAtDesc", models)
	if inf == nil {
		t.Fatal("inferAPI returned nil")
	}
	if inf.OrderBy != "createdAt" {
		t.Errorf("orderBy = %q, want createdAt", inf.OrderBy)
	}
	if !inf.OrderDesc {
		t.Error("expected OrderDesc = true")
	}
}

func TestInferAPITopN(t *testing.T) {
	models := inferModels(
		testModel("User", nil, []*ast.FieldDecl{
			testField("name", "String"),
		}),
	)
	inf := InferAPI("listTop5UsersByName", models)
	if inf == nil {
		t.Fatal("inferAPI returned nil")
	}
	if inf.TopN != 5 {
		t.Errorf("topN = %d, want 5", inf.TopN)
	}
}

func TestInferAPIInvalidName(t *testing.T) {
	models := inferModels(testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
	}))

	tests := []string{
		"invalidPrefix",
		"getUserByNonExistent",
		"getPostByName",
	}

	for _, name := range tests {
		t.Run(name, func(t *testing.T) {
			inf := InferAPI(name, models)
			if inf != nil {
				t.Errorf("expected nil for %q, got %+v", name, inf)
			}
		})
	}
}

func TestInferParamName(t *testing.T) {
	tests := []struct {
		clause InferClause
		want   string
	}{
		{InferClause{Field: "name", Op: "containing"}, "keyword"},
		{InferClause{Field: "name", Op: "startswith"}, "namePrefix"},
		{InferClause{Field: "name", Op: "endswith"}, "nameSuffix"},
		{InferClause{Field: "email", Op: "eq"}, "email"},
	}

	for _, tt := range tests {
		got := inferParamName(tt.clause)
		if got != tt.want {
			t.Errorf("inferParamName(%+v) = %q, want %q", tt.clause, got, tt.want)
		}
	}
}

func TestGetFieldTypeRef(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("email", "String"),
		testField("createdAt", "DateTime"),
	})

	tr := getFieldTypeRef(m, "id")
	if tr.Name != "Int" {
		t.Errorf("id type = %q, want Int", tr.Name)
	}

	tr = getFieldTypeRef(m, "createdAt")
	if tr.Name != "DateTime" {
		t.Errorf("createdAt type = %q, want DateTime", tr.Name)
	}

	// Unknown field falls back to String
	tr = getFieldTypeRef(m, "nonexistent")
	if tr.Name != "String" {
		t.Errorf("unknown type = %q, want String", tr.Name)
	}
}

// --- Code generation tests ---

func testApiDecl(name string, params []*ast.ParamDecl) *ast.ApiDecl {
	return &ast.ApiDecl{
		Pos:    token.Position{File: "test.luxo", Line: 1, Col: 1},
		Name:   name,
		Params: params,
	}
}

func testParamDecl(name, typeName string) *ast.ParamDecl {
	return &ast.ParamDecl{
		Name: name,
		Type: &ast.TypeRef{Name: typeName},
	}
}

func TestGenerateInferredHandler(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("email", "String"),
		testField("name", "String"),
		testField("age", "Int"),
	})

	enums := map[string]bool{}

	t.Run("explicit params get by email", func(t *testing.T) {
		api := testApiDecl("getUserByEmail", []*ast.ParamDecl{
			testParamDecl("email", "String"),
		})
		inf := &InferredAPI{
			Action:    "get",
			ModelName: "User",
			Groups: []ClauseGroup{
				{Clauses: []InferClause{{Field: "email", Op: "eq"}}},
			},
		}
		var b strings.Builder
		defaultGenerator().generateInferredHandler(&b, api, inf, enums, m)
		out := b.String()

		if !strings.Contains(out, "func handleGetUserByEmail(app *App)") {
			t.Errorf("missing function signature, got:\n%s", out)
		}
		if !strings.Contains(out, "req.ParamString") {
			t.Errorf("missing req.ParamString, got:\n%s", out)
		}
		if !strings.Contains(out, `"email"`) {
			t.Errorf("missing param name, got:\n%s", out)
		}
		if !strings.Contains(out, "conds := []lux.Condition{") {
			t.Errorf("missing conds declaration, got:\n%s", out)
		}
		if !strings.Contains(out, "First(ctx)") {
			t.Errorf("missing First(ctx) for get action, got:\n%s", out)
		}
	})

	t.Run("auto-inferred params from get action", func(t *testing.T) {
		// No params declared — should be auto-inferred from clauses
		api := testApiDecl("getUserByAge", []*ast.ParamDecl{})
		inf := &InferredAPI{
			Action:    "get",
			ModelName: "User",
			Groups: []ClauseGroup{
				{Clauses: []InferClause{{Field: "age", Op: "eq"}}},
			},
		}
		var b strings.Builder
		defaultGenerator().generateInferredHandler(&b, api, inf, enums, m)
		out := b.String()

		if !strings.Contains(out, "func handleGetUserByAge(app *App)") {
			t.Errorf("missing function signature, got:\n%s", out)
		}
		// Auto-inferred int param should use ParamInt
		if !strings.Contains(out, "req.ParamInt") {
			t.Errorf("missing req.ParamInt for Int field, got:\n%s", out)
		}
	})

	t.Run("list action with order and pagination", func(t *testing.T) {
		api := testApiDecl("listUsersByName", []*ast.ParamDecl{
			testParamDecl("name", "String"),
		})
		inf := &InferredAPI{
			Action:    "list",
			ModelName: "User",
			Groups: []ClauseGroup{
				{Clauses: []InferClause{{Field: "name", Op: "eq"}}},
			},
			OrderBy:   "createdAt",
			OrderDesc: true,
		}
		var b strings.Builder
		defaultGenerator().generateInferredHandler(&b, api, inf, enums, m)
		out := b.String()

		if !strings.Contains(out, "PageWithCount(ctx, req.Page, req.PageSize)") {
			t.Errorf("missing PageWithCount for list action, got:\n%s", out)
		}
		if !strings.Contains(out, "\\\"created_at\\\" DESC") {
			t.Errorf("missing ORDER BY created_at DESC, got:\n%s", out)
		}
	})

	t.Run("list action topN", func(t *testing.T) {
		api := testApiDecl("listTop3UsersByName", []*ast.ParamDecl{
			testParamDecl("name", "String"),
		})
		inf := &InferredAPI{
			Action:    "list",
			ModelName: "User",
			TopN:      3,
			Groups: []ClauseGroup{
				{Clauses: []InferClause{{Field: "name", Op: "eq"}}},
			},
		}
		var b strings.Builder
		defaultGenerator().generateInferredHandler(&b, api, inf, enums, m)
		out := b.String()

		if !strings.Contains(out, "Limit(3)") {
			t.Errorf("missing Limit(3) for topN, got:\n%s", out)
		}
	})

	t.Run("OR groups generate orParts raw SQL", func(t *testing.T) {
		// Two groups → OR path in writeInferredConditions
		api := testApiDecl("getUserByEmailOrName", []*ast.ParamDecl{
			testParamDecl("email", "String"),
			testParamDecl("name", "String"),
		})
		inf := &InferredAPI{
			Action:    "get",
			ModelName: "User",
			Groups: []ClauseGroup{
				{Clauses: []InferClause{{Field: "email", Op: "eq"}}},
				{Clauses: []InferClause{{Field: "name", Op: "eq"}}},
			},
		}
		var b strings.Builder
		defaultGenerator().generateInferredHandler(&b, api, inf, enums, m)
		out := b.String()

		if !strings.Contains(out, "orParts") {
			t.Errorf("OR path: missing orParts, got:\n%s", out)
		}
		if !strings.Contains(out, "orArgs") {
			t.Errorf("OR path: missing orArgs, got:\n%s", out)
		}
		if !strings.Contains(out, "lux.RawCondition") {
			t.Errorf("OR path: missing RawCondition, got:\n%s", out)
		}
		if !strings.Contains(out, "strings.Join(orParts") {
			t.Errorf("OR path: missing strings.Join(orParts...), got:\n%s", out)
		}
	})

}

func TestGenerateInferredHandlerEnumParam(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("email", "String"),
	})
	enumMap := map[string]bool{"Role": true}
	api := testApiDecl("getUserByRole", []*ast.ParamDecl{
		{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
	})
	inf := &InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups: []ClauseGroup{
			{Clauses: []InferClause{{Field: "email", Op: "eq"}}},
		},
	}
	var b strings.Builder
	defaultGenerator().generateInferredHandler(&b, api, inf, enumMap, m)
	out := b.String()
	if !strings.Contains(out, "req.ParamString") {
		t.Errorf("enum param: expected ParamString for enum type, got:\n%s", out)
	}
}

func TestGenerateInferredHandlerParamUUID(t *testing.T) {
	mWithUUID := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "UUID"),
		testField("email", "String"),
	})
	api := testApiDecl("getUserById", []*ast.ParamDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "UUID"}},
	})
	inf := &InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups: []ClauseGroup{
			{Clauses: []InferClause{{Field: "id", Op: "eq"}}},
		},
	}
	var b strings.Builder
	defaultGenerator().generateInferredHandler(&b, api, inf, map[string]bool{}, mWithUUID)
	out := b.String()
	if !strings.Contains(out, "req.ParamUUID") {
		t.Errorf("UUID param: expected ParamUUID, got:\n%s", out)
	}
}

func TestGenerateInferredHandlerNullableParamUUID(t *testing.T) {
	model := testModel("User", nil, []*ast.FieldDecl{testField("id", "UUID")})
	api := testApiDecl("getUserById", []*ast.ParamDecl{{
		Name: "id",
		Type: &ast.TypeRef{Name: "UUID", Nullable: true},
	}})
	inf := &InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups:    []ClauseGroup{{Clauses: []InferClause{{Field: "id", Op: "eq"}}}},
	}
	var b strings.Builder
	defaultGenerator().generateInferredHandler(&b, api, inf, nil, model)
	if out := b.String(); !strings.Contains(out, `req.ParamIsNull("id")`) || !strings.Contains(out, `req.ParamUUID("id")`) {
		t.Fatalf("nullable UUID parameter did not use static nullable decoding:\n%s", out)
	}
}

func TestGenerateInferredHandlerSelectsRelationColumns(t *testing.T) {
	model := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
	})
	for _, action := range []string{"list", "get"} {
		t.Run(action, func(t *testing.T) {
			api := testApiDecl(action+"Users", nil)
			inf := &InferredAPI{Action: action, ModelName: "User"}
			var b strings.Builder
			defaultGenerator().generateInferredHandler(&b, api, inf, nil, model)
			out := b.String()
			if !strings.Contains(out, "cols := selectUserSQLColumns(req.Select)") ||
				!strings.Contains(out, "resolveUser") {
				t.Fatalf("%s relation selection was not generated:\n%s", action, out)
			}
			if strings.Contains(out, `cols = ensureField(cols, "id")`) {
				t.Fatalf("%s selected unrequested relation keys:\n%s", action, out)
			}
		})
	}
}

func TestGenerateInferredTopListPropagatesRelationError(t *testing.T) {
	model := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
	})
	var output strings.Builder
	defaultGenerator().generateInferredHandler(&output, testApiDecl("listTop5Users", nil),
		&InferredAPI{Action: "list", ModelName: "User", TopN: 5}, nil, model)
	code := output.String()
	for _, expected := range []string{
		"q.Limit(5).All(ctx)",
		"if err := resolveUserListRelations(ctx, app, results, req.Select); err != nil {\n\t\t\treturn err",
		"WriteColumnarUser(req.Buf, results, req.FieldMask)",
	} {
		if !strings.Contains(code, expected) {
			t.Fatalf("missing %q:\n%s", expected, code)
		}
	}
	if strings.Contains(code, "PageWithCount") {
		t.Fatal("fixed top list unexpectedly enabled pagination")
	}
}

func TestGeneratedTopListRelationFailure(t *testing.T) {
	runGeneratedFixture(t, `
model User @noTime { id: Int @id
 name: String
 posts: [Post]
}
model Post @noTime { id: Int @id
 userId: Int
 user: User
}
api listTop5Users
api listTop5UsersByName
api listUsersByName
`, topListRelationAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "name": 2, "posts": 3}, "Post": {"id": 1, "userId": 2, "user": 3},
	}})
}

const topListRelationAssertions = `package generated
import("bytes";"encoding/json";"net/http/httptest";"testing"
"github.com/light-speak/luxo/internal/testutil"
"github.com/light-speak/luxo/pkg/lux/api"
"github.com/light-speak/luxo/pkg/lux/codec"
"github.com/light-speak/luxo/pkg/lux/pg"
"github.com/light-speak/luxo/pkg/lux/schema"
"github.com/testcontainers/testcontainers-go"
"github.com/testcontainers/testcontainers-go/modules/postgres")
func TestTopListRelationFailure(t *testing.T){
 container,err:=postgres.Run(t.Context(),testutil.PostgresImage(),postgres.WithDatabase("luxo_test"),postgres.WithUsername("test"),postgres.WithPassword("test"),postgres.BasicWaitStrategies())
 testcontainers.CleanupContainer(t,container);if err!=nil{t.Fatal(err)}
 connection,err:=container.ConnectionString(t.Context(),"sslmode=disable");if err!=nil{t.Fatal(err)}
 db,err:=pg.NewDB(t.Context(),connection);if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE users(id bigint PRIMARY KEY,name text); INSERT INTO users VALUES(1,'first'),(2,'second')");err!=nil{t.Fatal(err)}
 for _,apiName:=range []string{"listTop5Users","listTop5UsersByName","listUsersByName"}{for _,binary:=range []bool{false,true}{for _,relation:=range []bool{false,true}{
  router:=api.NewRouter();if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
  app:=NewFromDB(db)
  if err:=RegisterHandlers(router,app);err!=nil{t.Fatal(err)}
  selection:="id";if relation{selection="id,posts { id }"}
  payload:=map[string]any{"$api":apiName,"$select":selection}
  var params map[string]any
  wantRows:=2
  if apiName!="listTop5Users"{params=map[string]any{"name":"first"};payload["name"]="first";wantRows=1}
  body,err:=json.Marshal(payload);if err!=nil{t.Fatal(err)}
  if binary{
   fields:=[]byte{1};var children []codec.SelectionMaskChild
   if relation{fields=[]byte{5};child,err:=codec.AppendSelectionMask(nil,[]byte{1},nil);if err!=nil{t.Fatal(err)};children=[]codec.SelectionMaskChild{{FieldID:3,Mask:child}}}
   mask,err:=codec.AppendSelectionMask(nil,fields,children);if err!=nil{t.Fatal(err)}
   body,err=api.EncodeBinaryRequest(router.Schema.APIs[apiName].ID,mask,params,router.Registry.ParamOrder(apiName));if err!=nil{t.Fatal(err)}
  }
  request:=httptest.NewRequest("POST","/",bytes.NewReader(body));if binary{request.Header.Set("X-Luxo-Mode","binary")}else{request.Header.Set("Content-Type","application/json")}
  response:=httptest.NewRecorder();router.ServeHTTP(response,request)
  want:=200;if relation{want=500}
  if response.Code!=want{t.Fatalf("binary=%v relation=%v status=%d want=%d body=%s",binary,relation,response.Code,want,response.Body.String())}
  if !relation{
   var rows []User
   if apiName=="listUsersByName"{rows=readInferredPage(t,router,response.Body.Bytes(),binary)}else if binary{rows,err=ReadColumnarUser(response.Body.Bytes())}else{var envelope struct{Data []User};err=json.Unmarshal(response.Body.Bytes(),&envelope);rows=envelope.Data}
   if err!=nil||len(rows)!=wantRows{t.Fatal(apiName,binary,rows,err)}
   if wantRows==1&&rows[0].Id!=1{t.Fatal("filter was not applied",rows)}
  }
 }}}
}
func readInferredPage(t *testing.T,router *api.Router,body []byte,binary bool)[]User{
 t.Helper()
 var err error
 if binary{body,err=schema.BinaryPaginatedListToJSON(nil,body,router.Schema.Models["User"],router.Schema);if err!=nil{t.Fatal(err)}}else{var envelope struct{Data json.RawMessage};if err=json.Unmarshal(body,&envelope);err!=nil{t.Fatal(err)};body=envelope.Data}
 var page struct{Items []User;Total int;Page int;PageSize int}
 if err=json.Unmarshal(body,&page);err!=nil{t.Fatal(err)}
 if page.Total!=1||page.Page!=1||page.PageSize<=0{t.Fatalf("incorrect pagination: %+v",page)}
 return page.Items
}
`

func TestWriteAndClause(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("title", "String"),
		testField("views", "Int"),
		testField("score", "Float"),
		testField("active", "Boolean"),
		testField("deletedAt", "DateTime"),
		testField("age", "Int"),
	})

	params := []*ast.ParamDecl{
		testParamDecl("p0", "String"),
		testParamDecl("p1", "Int"),
	}

	cases := []struct {
		clause  InferClause
		want    string
		noParam bool // true ops that consume no param
	}{
		{InferClause{Field: "active", Op: "true"}, "IsTrue()", true},
		{InferClause{Field: "active", Op: "false"}, "IsFalse()", true},
		{InferClause{Field: "deletedAt", Op: "isNull"}, "IsNull()", true},
		{InferClause{Field: "deletedAt", Op: "isNotNull"}, "IsNotNull()", true},
		{InferClause{Field: "title", Op: "containing"}, `Like("%" + lux.EscapeLike(p0) + "%")`, false},
		{InferClause{Field: "title", Op: "startswith"}, `Like(lux.EscapeLike(p0) + "%")`, false},
		{InferClause{Field: "title", Op: "endswith"}, `Like("%" + lux.EscapeLike(p0))`, false},
		{InferClause{Field: "title", Op: "like"}, "Like(p0)", false},
		{InferClause{Field: "views", Op: "eq"}, "Eq(p0)", false},
		{InferClause{Field: "views", Op: "ne"}, "Neq(p0)", false},
		{InferClause{Field: "views", Op: "gt"}, "Gt(p0)", false},
	}

	for _, tc := range cases {
		t.Run(tc.clause.Field+"_"+tc.clause.Op, func(t *testing.T) {
			var b strings.Builder
			defaultGenerator().writeAndClause(&b, tc.clause, m, params, 0)
			out := b.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("writeAndClause(%+v) output missing %q:\n%s", tc.clause, tc.want, out)
			}
		})
	}

	t.Run("between uses native Between", func(t *testing.T) {
		var b strings.Builder
		defaultGenerator().writeAndClause(&b, InferClause{Field: "age", Op: "between"}, m, params, 0)
		out := b.String()
		if !strings.Contains(out, "Between(p0, p1)") {
			t.Errorf("between missing Between(p0, p1):\n%s", out)
		}
	})
}

func TestWriteInferredAction(t *testing.T) {
	t.Run("count", func(t *testing.T) {
		inf := &InferredAPI{Action: "count", ModelName: "User"}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName}, nil, "")
		out := b.String()
		if !strings.Contains(out, "app.User.Where(conds...).Count(ctx)") {
			t.Errorf("count: missing Count call:\n%s", out)
		}
		if !strings.Contains(out, "codec.AppendSvarint") {
			t.Errorf("count: missing binary AppendSvarint:\n%s", out)
		}
	})

	t.Run("exists", func(t *testing.T) {
		inf := &InferredAPI{Action: "exists", ModelName: "User"}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName}, nil, "")
		out := b.String()
		if !strings.Contains(out, "app.User.Where(conds...).Exists(ctx)") {
			t.Errorf("exists: missing Exists call:\n%s", out)
		}
		if !strings.Contains(out, "codec.AppendBool") {
			t.Errorf("exists: missing binary AppendBool:\n%s", out)
		}
	})

	t.Run("delete hard", func(t *testing.T) {
		inf := &InferredAPI{Action: "delete", ModelName: "Post"}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName}, nil, "")
		out := b.String()
		if !strings.Contains(out, "app.Post.Where(conds...).Delete(ctx)") {
			t.Errorf("delete hard: missing Delete call:\n%s", out)
		}
	})

	t.Run("delete soft", func(t *testing.T) {
		inf := &InferredAPI{Action: "delete", ModelName: "Post"}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName, Directives: []*ast.Directive{{Name: "soft"}}}, nil, "")
		out := b.String()
		if !strings.Contains(out, "app.Post.SoftDelete(ctx, conds...)") {
			t.Errorf("delete soft: missing SoftDelete call:\n%s", out)
		}
	})

	t.Run("get default", func(t *testing.T) {
		inf := &InferredAPI{Action: "get", ModelName: "User"}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName}, nil, "")
		out := b.String()
		if !strings.Contains(out, "First(ctx)") {
			t.Errorf("get: missing First(ctx):\n%s", out)
		}
		if !strings.Contains(out, "errors.NotFound") {
			t.Errorf("get: missing NotFound error:\n%s", out)
		}
	})

	t.Run("list with orderBy asc", func(t *testing.T) {
		inf := &InferredAPI{Action: "list", ModelName: "User", OrderBy: "name", OrderDesc: false}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName}, nil, "")
		out := b.String()
		if !strings.Contains(out, "\\\"name\\\" ASC") {
			t.Errorf("list: missing ASC order:\n%s", out)
		}
		if !strings.Contains(out, "PageWithCount(ctx, req.Page, req.PageSize)") {
			t.Errorf("list: missing PageWithCount:\n%s", out)
		}
	})

	t.Run("list topN no pagination", func(t *testing.T) {
		inf := &InferredAPI{Action: "list", ModelName: "User", TopN: 10}
		var b strings.Builder
		defaultGenerator().writeInferredAction(&b, inf, &ast.ModelDecl{Name: inf.ModelName}, nil, "")
		out := b.String()
		if !strings.Contains(out, "Limit(10)") {
			t.Errorf("list topN: missing Limit(10):\n%s", out)
		}
		if strings.Contains(out, "PageWithCount") {
			t.Errorf("list topN: should not have PageWithCount:\n%s", out)
		}
	})
}

func TestOpToMethod(t *testing.T) {
	cases := []struct {
		op   string
		want string
	}{
		{"eq", "Eq"},
		{"ne", "Neq"},
		{"gt", "Gt"},
		{"gte", "Gte"},
		{"lt", "Lt"},
		{"lte", "Lte"},
		{"unknown", "Eq"}, // default fallback
	}
	for _, tc := range cases {
		got := opToMethod(tc.op)
		if got != tc.want {
			t.Errorf("opToMethod(%q) = %q, want %q", tc.op, got, tc.want)
		}
	}
}

func TestWriteCondition(t *testing.T) {
	cases := []struct {
		condType  string
		col       string
		method    string
		paramExpr string
		want      string
	}{
		{"IntField", "age", "Gt", "age", "lux.NewIntField(\"age\").Gt(age)"},
		{"FloatField", "score", "Lte", "score", "lux.NewFloatField(\"score\").Lte(score)"},
		{"BoolField", "active", "Eq", "active", "lux.NewBoolField(\"active\").Eq(active)"},
		{"StringField", "email", "Eq", "email", "lux.NewStringField(\"email\").Eq(email)"},
		{"TimeField", "created_at", "Eq", "t", "lux.NewTimeField(\"created_at\").Eq(t)"},
	}
	for _, tc := range cases {
		t.Run(tc.condType+"_"+tc.method, func(t *testing.T) {
			var b strings.Builder
			writeCondition(&b, tc.condType, tc.col, tc.method, tc.paramExpr)
			out := b.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("writeCondition(%q,%q,%q,%q) missing %q:\n%s",
					tc.condType, tc.col, tc.method, tc.paramExpr, tc.want, out)
			}
		})
	}
}

func TestFieldGoType(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("title", "String"),
		testField("score", "Float"),
		testField("active", "Boolean"),
		testField("createdAt", "DateTime"),
	})

	cases := []struct{ field, want string }{
		{"id", "int64"},
		{"title", "string"},
		{"score", "float64"},
		{"active", "bool"},
		{"createdAt", "time.Time"},
		{"nonexistent", "string"}, // unknown → default string
	}
	for _, tc := range cases {
		got := fieldGoType(m, tc.field)
		if got != tc.want {
			t.Errorf("fieldGoType(m, %q) = %q, want %q", tc.field, got, tc.want)
		}
	}
}

func TestWriteClauseSQL(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("title", "String"),
		testField("views", "Int"),
		testField("active", "Boolean"),
		testField("deletedAt", "DateTime"),
	})
	params := []*ast.ParamDecl{
		testParamDecl("p0", "String"),
		testParamDecl("p1", "Int"),
	}

	cases := []struct {
		clause InferClause
		want   string
	}{
		{InferClause{Field: "active", Op: "true"}, `"\"active\" = true"`},
		{InferClause{Field: "active", Op: "false"}, `"\"active\" = false"`},
		{InferClause{Field: "deletedAt", Op: "isNull"}, `"\"deleted_at\" IS NULL"`},
		{InferClause{Field: "deletedAt", Op: "isNotNull"}, `"\"deleted_at\" IS NOT NULL"`},
		{InferClause{Field: "title", Op: "containing"}, "LIKE"},
		{InferClause{Field: "title", Op: "like"}, "LIKE"},
		{InferClause{Field: "views", Op: "ne"}, "!="},
		{InferClause{Field: "views", Op: "gt"}, ">"},
		{InferClause{Field: "views", Op: "gte"}, ">="},
		{InferClause{Field: "views", Op: "lt"}, "<"},
		{InferClause{Field: "views", Op: "lte"}, "<="},
		{InferClause{Field: "views", Op: "eq"}, "="},
	}

	for _, tc := range cases {
		t.Run(tc.clause.Field+"_"+tc.clause.Op, func(t *testing.T) {
			var b strings.Builder
			defaultGenerator().writeClauseSQL(&b, tc.clause, m, params, 0)
			out := b.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("writeClauseSQL(%+v) missing %q:\n%s", tc.clause, tc.want, out)
			}
		})
	}
}

func TestSingularize(t *testing.T) {
	cases := []struct{ input, want string }{
		// "ies" → strip 3 + "y"
		{"Categories", "Category"},
		// "ses"/"xes"/"zes" → strip 2 (removes only "es", keeps first consonant)
		{"Addresses", "Address"},
		{"Boxes", "Box"},
		{"Quizzes", "Quizz"}, // "zes" strips 2: known limitation, result is "Quizz" not "Quiz"
		// plain "s" (not "ss") → strip 1
		{"Users", "User"},
		{"Posts", "Post"},
		{"Tags", "Tag"},
		// "ss" suffix → no change (protected by !HasSuffix("ss") guard)
		{"Class", "Class"},
		{"Grass", "Grass"}, // ends in "ss" → protected, unchanged
		// no trailing s → unchanged
		{"User", "User"},
	}
	for _, tc := range cases {
		got := inferred.Singularize(tc.input)
		if got != tc.want {
			t.Errorf("singularize(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestParseOrderByAsc(t *testing.T) {
	cases := []struct {
		input     string
		wantField string
		wantDesc  bool
	}{
		{"CreatedAtDesc", "createdAt", true},
		{"CreatedAtAsc", "createdAt", false},
		{"Name", "name", false},           // no suffix → asc
		{"UpdatedAt", "updatedAt", false}, // no suffix
	}
	for _, tc := range cases {
		field, desc := inferred.ParseOrderBy(tc.input)
		if field != tc.wantField {
			t.Errorf("parseOrderBy(%q) field = %q, want %q", tc.input, field, tc.wantField)
		}
		if desc != tc.wantDesc {
			t.Errorf("parseOrderBy(%q) desc = %v, want %v", tc.input, desc, tc.wantDesc)
		}
	}
}

func TestGetFieldTypeRefRaw(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("title", "String"),
		testField("score", "Float"),
	})

	t.Run("known Int field", func(t *testing.T) {
		tr := getFieldTypeRefRaw(m, "id")
		if tr == nil {
			t.Fatal("expected non-nil TypeRef for 'id'")
		}
		if tr.Name != "Int" {
			t.Errorf("id raw type = %q, want Int", tr.Name)
		}
	})

	t.Run("known String field", func(t *testing.T) {
		tr := getFieldTypeRefRaw(m, "title")
		if tr == nil {
			t.Fatal("expected non-nil TypeRef for 'title'")
		}
		if tr.Name != "String" {
			t.Errorf("title raw type = %q, want String", tr.Name)
		}
	})

	t.Run("unknown field returns nil", func(t *testing.T) {
		tr := getFieldTypeRefRaw(m, "nonexistent")
		if tr != nil {
			t.Errorf("expected nil for unknown field, got %+v", tr)
		}
	})
}

// --- Tests for previously uncovered branches ---

// TestInferAPINoByClause covers the "no By keyword" path (modelPart = rest, fieldsPart = "").
func TestInferAPINoByClause(t *testing.T) {
	models := inferModels(
		testModel("User", nil, []*ast.FieldDecl{
			testField("id", "Int"),
			testField("name", "String"),
		}),
	)
	// "listUsers" has no "By" section — fieldsPart stays empty.
	inf := InferAPI("listUsers", models)
	if inf == nil {
		t.Fatal("inferAPI returned nil for listUsers")
	}
	if inf.Action != "list" {
		t.Errorf("action = %q, want list", inf.Action)
	}
	if inf.ModelName != "User" {
		t.Errorf("model = %q, want User", inf.ModelName)
	}
	if len(inf.Groups) != 0 {
		t.Errorf("groups = %d, want 0", len(inf.Groups))
	}
}

// TestInferAPIInvalidOrderByField covers the "OrderBy field not in model" branch.
func TestInferAPIInvalidOrderByField(t *testing.T) {
	models := inferModels(
		testModel("User", nil, []*ast.FieldDecl{
			testField("name", "String"),
		}),
	)
	// "ghost" is not a field on User → inferAPI returns nil.
	inf := InferAPI("listUsersOrderByGhost", models)
	if inf != nil {
		t.Errorf("expected nil for unknown OrderBy field, got %+v", inf)
	}
}

// TestWriteAndClauseInAndNotIn covers the "in" and "notIn" branches of writeAndClause.
func TestWriteAndClauseInAndNotIn(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("id", "Int"),
	})
	params := []*ast.ParamDecl{testParamDecl("ids", "Int")}

	t.Run("in", func(t *testing.T) {
		var b strings.Builder
		defaultGenerator().writeAndClause(&b, InferClause{Field: "id", Op: "in"}, m, params, 0)
		out := b.String()
		if !strings.Contains(out, ".In(ids...)") {
			t.Errorf("missing .In(ids...) for 'in' op:\n%s", out)
		}
	})

	t.Run("notIn", func(t *testing.T) {
		var b strings.Builder
		defaultGenerator().writeAndClause(&b, InferClause{Field: "id", Op: "notIn"}, m, params, 0)
		out := b.String()
		if !strings.Contains(out, ".NotIn(ids...)") {
			t.Errorf("missing .NotIn(ids...) for 'notIn' op:\n%s", out)
		}
	})
}

// TestWriteStringMatchClauseNotContainingNotLikeIgnoreCase covers the remaining
// string-match ops not hit in existing tests.
func TestWriteStringMatchClauseNotContainingNotLikeIgnoreCase(t *testing.T) {
	cases := []struct {
		op   string
		want string
	}{
		{"notContaining", "NotLike"},
		{"notLike", "NotLike"},
		{"ignoreCase", "ILike"},
	}
	for _, tc := range cases {
		t.Run(tc.op, func(t *testing.T) {
			var b strings.Builder
			ok := writeStringMatchClause(&b, tc.op, "title", "kw")
			if !ok {
				t.Errorf("writeStringMatchClause(%q) returned false", tc.op)
			}
			out := b.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("writeStringMatchClause(%q) missing %q:\n%s", tc.op, tc.want, out)
			}
		})
	}
}

// TestWriteClauseSQLAllOps covers all writeClauseSQL branches that were not
// exercised by TestWriteClauseSQL (notContaining, startswith, endswith, notLike,
// ignoreCase, between, in, notIn).
func TestWriteClauseSQLAllOps(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("title", "String"),
		testField("views", "Int"),
	})
	params := []*ast.ParamDecl{
		testParamDecl("p0", "String"),
		testParamDecl("p1", "Int"),
	}

	cases := []struct {
		clause InferClause
		want   string
	}{
		{InferClause{Field: "title", Op: "notContaining"}, "NOT LIKE"},
		{InferClause{Field: "title", Op: "startswith"}, "LIKE"},
		{InferClause{Field: "title", Op: "endswith"}, "LIKE"},
		{InferClause{Field: "title", Op: "notLike"}, "NOT LIKE"},
		{InferClause{Field: "title", Op: "ignoreCase"}, "ILIKE"},
		{InferClause{Field: "views", Op: "between"}, "BETWEEN"},
		{InferClause{Field: "views", Op: "in"}, "IN"},
		{InferClause{Field: "views", Op: "notIn"}, "NOT IN"},
	}

	for _, tc := range cases {
		t.Run(tc.clause.Field+"_"+tc.clause.Op, func(t *testing.T) {
			var b strings.Builder
			defaultGenerator().writeClauseSQL(&b, tc.clause, m, params, 0)
			out := b.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("writeClauseSQL(%+v) missing %q:\n%s", tc.clause, tc.want, out)
			}
		})
	}
}

// TestWriteClauseSQLSetDirect directly exercises writeClauseSQLSet.
func TestWriteClauseSQLSetDirect(t *testing.T) {
	t.Run("IN", func(t *testing.T) {
		var b strings.Builder
		writeClauseSQLSet(&b, "title", "IN", "titles")
		out := b.String()
		if !strings.Contains(out, "title IN") {
			t.Errorf("missing IN clause:\n%s", out)
		}
		if !strings.Contains(out, "strings.Join") {
			t.Errorf("missing strings.Join:\n%s", out)
		}
	})

	t.Run("NOT IN", func(t *testing.T) {
		var b strings.Builder
		writeClauseSQLSet(&b, "id", "NOT IN", "ids")
		out := b.String()
		if !strings.Contains(out, "id NOT IN") {
			t.Errorf("missing NOT IN clause:\n%s", out)
		}
	})
}

// TestBuildInferredParamsInNotInStringOps covers the "in", "notIn" and
// various string-op branches of buildInferredParams.
func TestBuildInferredParamsInNotInStringOps(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("title", "String"),
		testField("views", "Int"),
	})
	models := inferModels(m)

	t.Run("in — array param", func(t *testing.T) {
		inf := InferAPI("listPostsByIdIn", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if !params[0].Type.IsList {
			t.Error("in param should be a list type")
		}
		if params[0].Name != "ids" {
			t.Errorf("param name = %q, want ids", params[0].Name)
		}
	})

	t.Run("notIn — array param", func(t *testing.T) {
		inf := InferAPI("listPostsByIdNotIn", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if !params[0].Type.IsList {
			t.Error("notIn param should be a list type")
		}
	})

}

func TestBuildInferredParamsNotContainingStartEnd(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("title", "String"),
	})
	models := inferModels(m)

	t.Run("notContaining", func(t *testing.T) {
		inf := InferAPI("listPostsByTitleNotContaining", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if params[0].Name != "keyword" {
			t.Errorf("param name = %q, want keyword", params[0].Name)
		}
	})

	t.Run("startswith", func(t *testing.T) {
		inf := InferAPI("listPostsByTitleStartingWith", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if params[0].Name != "titlePrefix" {
			t.Errorf("param name = %q, want titlePrefix", params[0].Name)
		}
	})

	t.Run("endswith", func(t *testing.T) {
		inf := InferAPI("listPostsByTitleEndingWith", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if params[0].Name != "titleSuffix" {
			t.Errorf("param name = %q, want titleSuffix", params[0].Name)
		}
	})
}

func TestBuildInferredParamsStringPatternOps(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("id", "Int"),
		testField("title", "String"),
	})
	models := inferModels(m)

	t.Run("like — String param", func(t *testing.T) {
		inf := InferAPI("listPostsByTitleLike", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if params[0].Type.Name != "String" {
			t.Errorf("param type = %q, want String", params[0].Type.Name)
		}
	})

	t.Run("ignoreCase — String param", func(t *testing.T) {
		inf := InferAPI("listPostsByTitleIgnoreCase", models)
		if inf == nil {
			t.Fatal("inferAPI returned nil")
		}
		params := buildInferredParams(inf, m)
		if len(params) != 1 {
			t.Fatalf("params = %d, want 1", len(params))
		}
		if params[0].Type.Name != "String" {
			t.Errorf("param type = %q, want String", params[0].Type.Name)
		}
	})
}

// TestSplitBySeparatorLowercaseAfterSep covers the else-break branch where
// the separator is found in the middle but the character immediately after
// is lowercase — the loop breaks without splitting.
func TestSplitBySeparatorLowercaseAfterSep(t *testing.T) {
	// "EmailOrphone" split by "Or": idx=5, char after "Or" is 'p' (lowercase)
	// → else-break, no split occurs, whole string returned as one part.
	parts := inferred.SplitBySeparator("EmailOrphone", "Or")
	if len(parts) != 1 {
		t.Errorf("expected 1 part for lowercase-after-sep, got %d: %v", len(parts), parts)
	}
	if parts[0] != "EmailOrphone" {
		t.Errorf("expected EmailOrphone, got %q", parts[0])
	}
}

// TestInferParamNameNotInAndNotLike covers the "notIn" and other missing
// inferParamName branches.
func TestInferParamNameNotInAndNotLike(t *testing.T) {
	cases := []struct {
		clause InferClause
		want   string
	}{
		{InferClause{Field: "id", Op: "notIn"}, "ids"},
		{InferClause{Field: "name", Op: "notContaining"}, "keyword"},
		{InferClause{Field: "score", Op: "gt"}, "score"}, // default
	}
	for _, tc := range cases {
		got := inferParamName(tc.clause)
		if got != tc.want {
			t.Errorf("inferParamName(%+v) = %q, want %q", tc.clause, got, tc.want)
		}
	}
}

// TestGenerateInferredHandlerORGroupAllOps covers the OR-group path in writeClauseSQL
// for zero-param, string-match, between, in, notIn, and default ops.
func TestGenerateInferredHandlerORGroupAllOps(t *testing.T) {
	m := testModel("Post", nil, []*ast.FieldDecl{
		testField("title", "String"),
		testField("views", "Int"),
		testField("active", "Boolean"),
		testField("deletedAt", "DateTime"),
		testField("id", "Int"),
	})

	// Two groups forces the OR code path in writeInferredConditions → writeClauseSQL.
	mkOR := func(c1, c2 InferClause, params []*ast.ParamDecl) string {
		api := &ast.ApiDecl{Name: "test", Params: params}
		inf := &InferredAPI{
			Action:    "list",
			ModelName: "Post",
			Groups: []ClauseGroup{
				{Clauses: []InferClause{c1}},
				{Clauses: []InferClause{c2}},
			},
		}
		var b strings.Builder
		defaultGenerator().generateInferredHandler(&b, api, inf, map[string]bool{}, m)
		return b.String()
	}

	t.Run("OR with zero-param true", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "active", Op: "true"},
			InferClause{Field: "views", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("views", "Int")},
		)
		if !strings.Contains(out, "\\\"active\\\" = true") {
			t.Errorf("missing '\\\"active\\\" = true' in OR group:\n%s", out)
		}
	})

	t.Run("OR with zero-param isNull", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "deletedAt", Op: "isNull"},
			InferClause{Field: "views", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("views", "Int")},
		)
		if !strings.Contains(out, "IS NULL") {
			t.Errorf("missing IS NULL in OR group:\n%s", out)
		}
	})

	t.Run("OR with containing (string match)", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "title", Op: "containing"},
			InferClause{Field: "views", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("keyword", "String"), testParamDecl("views", "Int")},
		)
		if !strings.Contains(out, "LIKE") {
			t.Errorf("missing LIKE in OR group:\n%s", out)
		}
	})

	t.Run("OR with between", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "views", Op: "between"},
			InferClause{Field: "id", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("viewsFrom", "Int"), testParamDecl("viewsTo", "Int"), testParamDecl("id", "Int")},
		)
		if !strings.Contains(out, "BETWEEN") {
			t.Errorf("missing BETWEEN in OR group:\n%s", out)
		}
	})

	t.Run("OR with in", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "id", Op: "in"},
			InferClause{Field: "views", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("ids", "Int"), testParamDecl("views", "Int")},
		)
		if !strings.Contains(out, "IN") {
			t.Errorf("missing IN in OR group:\n%s", out)
		}
	})

	t.Run("OR with notIn", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "id", Op: "notIn"},
			InferClause{Field: "views", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("ids", "Int"), testParamDecl("views", "Int")},
		)
		if !strings.Contains(out, "NOT IN") {
			t.Errorf("missing NOT IN in OR group:\n%s", out)
		}
	})

	t.Run("OR with default eq", func(t *testing.T) {
		out := mkOR(
			InferClause{Field: "views", Op: "ne"},
			InferClause{Field: "id", Op: "eq"},
			[]*ast.ParamDecl{testParamDecl("views", "Int"), testParamDecl("id", "Int")},
		)
		if !strings.Contains(out, "!=") {
			t.Errorf("missing != in OR group:\n%s", out)
		}
	})
}

func TestGeneratedInferredBindingNames(t *testing.T) {
	runGeneratedFixture(t, `
enum State { Open Closed }
model Entry @noTime {
 id: Int @id
 req: Int
 conds: Int
 orArgs: Int
 snapshot: State
}
api countEntriesByReq
api countEntriesByConds
api countEntriesByReqOrOrArgs
api countEntriesBySnapshot
api aliasCount(ctx: Int): Int {
 val req = Entry.where(it.req == ctx)
 return req.count()
}
api aliasField(ctx: Int): Int {
 val req = Entry.where(it.req == ctx)
 return req.sum(req)
}
api aliasAggregate(ctx: Int): Int {
 val (req, err) = await {
  Entry.where(it.req == ctx).count()
  Entry.where(it.req == ctx).sum { it.req }
 }
 return req + err
}
`, inferredBindingAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Entry": {"id": 1, "req": 2, "conds": 3, "orArgs": 4, "snapshot": 5},
	}})
}

const inferredBindingAssertions = `package generated
import("bytes";"encoding/json";"net/http/httptest";"testing"
"github.com/light-speak/luxo/internal/testutil"
"github.com/light-speak/luxo/pkg/lux/api"
"github.com/light-speak/luxo/pkg/lux/codec"
"github.com/light-speak/luxo/pkg/lux/pg"
"github.com/testcontainers/testcontainers-go"
"github.com/testcontainers/testcontainers-go/modules/postgres")
func TestInferredBindings(t *testing.T){
 container,err:=postgres.Run(t.Context(),testutil.PostgresImage(),postgres.WithDatabase("luxo_test"),postgres.WithUsername("test"),postgres.WithPassword("test"),postgres.BasicWaitStrategies())
 testcontainers.CleanupContainer(t,container);if err!=nil{t.Fatal(err)}
 connection,err:=container.ConnectionString(t.Context(),"sslmode=disable");if err!=nil{t.Fatal(err)}
 db,err:=pg.NewDB(t.Context(),connection);if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err:=pg.Exec(t.Context(),db,"CREATE TABLE entrys(id bigint PRIMARY KEY,req bigint,conds bigint,or_args bigint,snapshot text); INSERT INTO entrys VALUES(1,42,42,99,'Open'),(2,99,99,42,'Closed')");err!=nil{t.Fatal(err)}
 router:=api.NewRouter();if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err:=RegisterHandlers(router,NewFromDB(db));err!=nil{t.Fatal(err)}
 for _,tc:=range []struct{name string;params map[string]any;want int64}{
  {"countEntriesByReq",map[string]any{"req":int64(42)},1},
  {"aliasCount",map[string]any{"ctx":int64(42)},1},
  {"aliasField",map[string]any{"ctx":int64(42)},42},
  {"aliasAggregate",map[string]any{"ctx":int64(42)},43},
  {"countEntriesByConds",map[string]any{"conds":int64(42)},1},
  {"countEntriesByReqOrOrArgs",map[string]any{"req":int64(42),"orArgs":int64(42)},2},
  {"countEntriesBySnapshot",map[string]any{"snapshot":"Open"},1},
 }{for _,binary:=range []bool{false,true}{
  payload:=map[string]any{"$api":tc.name};for key,value:=range tc.params{payload[key]=value}
  body,err:=json.Marshal(payload);if err!=nil{t.Fatal(err)}
  if binary{body,err=api.EncodeBinaryRequest(router.Schema.APIs[tc.name].ID,nil,tc.params,router.Registry.ParamOrder(tc.name));if err!=nil{t.Fatal(err)}}
  request:=httptest.NewRequest("POST","/",bytes.NewReader(body));if binary{request.Header.Set("X-Luxo-Mode","binary")}else{request.Header.Set("Content-Type","application/json")}
  response:=httptest.NewRecorder();router.ServeHTTP(response,request)
  if response.Code!=200{t.Fatal(tc.name,binary,response.Code,response.Body.String())}
  var count int64
  if binary{decoder:=codec.NewDecoder(response.Body.Bytes());count=decoder.ReadInt();if err:=decoder.Finish();err!=nil{t.Fatal(err)}}else{var envelope struct{Data int64};if err:=json.Unmarshal(response.Body.Bytes(),&envelope);err!=nil{t.Fatal(err)};count=envelope.Data}
  if count!=tc.want{t.Fatal(tc.name,binary,count,tc.want)}
 }}
}
`

func TestInferredBindingPreservesKeysAndAST(t *testing.T) {
	for _, kind := range []string{"Int", "State"} {
		param := testParamDecl("req", kind)
		original := []*ast.ParamDecl{param}
		var output strings.Builder
		locals := writeInferredParamBindings(&output, original, map[string]bool{"State": true})
		if locals[0].Name == "req" || original[0] != param || param.Name != "req" {
			t.Fatal("inferred binding mutated source or retained conflicting name", locals, original)
		}
		code := output.String()
		if !strings.Contains(code, `("req")`) || strings.Contains(code, fmt.Sprintf("(%q)", locals[0].Name)) {
			t.Fatal("inferred binding changed request key", code)
		}
	}
	param := testParamDecl("value", "Int")
	var output strings.Builder
	locals := writeInferredParamBindings(&output, []*ast.ParamDecl{param}, nil)
	if locals[0] != param {
		t.Fatal("ordinary parameter was unnecessarily copied")
	}
}
