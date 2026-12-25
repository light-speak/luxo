package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestGeneratedScopeQueryWindows(t *testing.T) {
	runGeneratedFixture(t, `
model ScopeItem @noTime {
  id: Int @id
  allowed: Boolean
  value: Int
  scope chosen = where(allowed: true).orderBy(id.asc).offset(1).limit(1)
  scope allowedRows = where(allowed: true)
  scope onlyLimit = where(allowed: true).orderBy(id.asc).limit(1)
  scope startsWithOffset = offset(1).limit(1).orderBy(id.asc)
  scope startsWithLimit = limit(1 + 0).orderBy(id.asc)
}
api scopedRead(): [ScopeItem] @scope(chosen) { return ScopeItem.all() }
api scopedCount(): Int @scope(allowedRows) { return ScopeItem.count() }
api scopedUpdateCount(): Int @scope(chosen) { return ScopeItem.updateMany(value: 7) }
api scopedCombine(): Int @scope(onlyLimit) { return ScopeItem.offset(1).updateMany(value: 8) }
api scopedUpdate(): [ScopeItem] @scope(chosen) {
  ScopeItem.updateMany(value: 9)
  return ScopeItem.all()
}
api scopedDelete(): [ScopeItem] @scope(chosen) {
  ScopeItem.deleteMany()
  return ScopeItem.all()
}
api scopedOffset(): [ScopeItem] @scope(startsWithOffset) { return ScopeItem.all() }
api scopedLimit(): [ScopeItem] @scope(startsWithLimit) { return ScopeItem.all() }
`, `package generated

import (
  "encoding/json"
  "net/http/httptest"
  "strings"
  "testing"

  "github.com/light-speak/luxo/pkg/lux/api"
  "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestRetainedScopeWindows(t *testing.T) {
  ctx := t.Context()
  db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
  if err != nil { t.Fatal(err) }
  t.Cleanup(db.Close)
  const setup = "CREATE TABLE scope_items (id bigint PRIMARY KEY, allowed boolean NOT NULL, value bigint NOT NULL);" +
    "INSERT INTO scope_items VALUES (1,false,0),(2,true,0),(3,true,0),(4,true,0)"
  if _, err := pg.Exec(ctx, db, setup); err != nil { t.Fatal(err) }
  app := NewFromDB(db)
  router := api.NewRouter()
  if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
  if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
  if err := router.Prepare(); err != nil { t.Fatal(err) }
  assertScopedRow(t, router, "scopedRead", 3)
  assertScopedRow(t, router, "scopedOffset", 2)
  assertScopedRow(t, router, "scopedLimit", 1)
  assertScopeCount(t, router, "scopedCount", 3)
  assertScopeCount(t, router, "scopedUpdateCount", 1)
  if count, err := pg.QueryScalar[int64](ctx, db, "SELECT count(*) FROM scope_items WHERE value=7"); err != nil || count != 1 {
    t.Fatal(count, err)
  }
  assertScopeCount(t, router, "scopedCombine", 1)
  if row, err := app.ScopeItem.Find(ctx, 3); err != nil || row.Value != 8 { t.Fatal(row, err) }
  assertScopedRow(t, router, "scopedUpdate", 3)
  if count, err := pg.QueryScalar[int64](ctx, db, "SELECT count(*) FROM scope_items WHERE value=9"); err != nil || count != 1 {
    t.Fatal(count, err)
  }
  if row, err := app.ScopeItem.Find(ctx, 3); err != nil || row.Value != 9 { t.Fatal(row, err) }
  assertScopedRow(t, router, "scopedDelete", 4)
  if count, err := pg.QueryScalar[int64](ctx, db, "SELECT count(*) FROM scope_items"); err != nil || count != 3 {
    t.Fatal(count, err)
  }
  if count, err := pg.QueryScalar[int64](ctx, db, "SELECT count(*) FROM scope_items WHERE id=3"); err != nil || count != 0 {
    t.Fatal(count, err)
  }
}

func assertScopeCount(t *testing.T, router *api.Router, name string, count int64) {
  t.Helper()
  body := "{\"$api\":\"" + name + "\"}"
  request := httptest.NewRequest("POST", "/luvia", strings.NewReader(body))
  request.Header.Set("Content-Type", "application/json")
  response := httptest.NewRecorder()
  router.ServeHTTP(response, request)
  if response.Code != 200 { t.Fatal(response.Code, response.Body.String()) }
  var result struct{ Data int64 }
  if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil { t.Fatal(err) }
  if result.Data != count { t.Fatal(name, result.Data, count) }
}

func assertScopedRow(t *testing.T, router *api.Router, name string, id int64) {
  t.Helper()
  body := "{\"$api\":\"" + name + "\",\"$select\":\"id,value\"}"
  request := httptest.NewRequest("POST", "/luvia", strings.NewReader(body))
  request.Header.Set("Content-Type", "application/json")
  response := httptest.NewRecorder()
  router.ServeHTTP(response, request)
  if response.Code != 200 { t.Fatal(response.Code, response.Body.String()) }
  var result struct{ Data []ScopeItem }
  if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil { t.Fatal(err) }
  if len(result.Data) != 1 || result.Data[0].Id != id { t.Fatal(name, result.Data, id) }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"ScopeItem": {"id": 1, "allowed": 2, "value": 3},
	}})
}

func TestRequiredScopeCannotLoseItsModel(t *testing.T) {
	c := newCompiler(nil)
	c.api.Directives = []*ast.Directive{{
		Name: "scope", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "visible"}}},
	}}
	var query strings.Builder
	defer func() {
		failure, ok := recover().(*InternalCompilerError)
		if !ok || !strings.Contains(failure.Detail, "missing scope 'visible' on model 'Item'") || query.Len() != 0 {
			t.Fatalf("required scope had no model metadata: %v, query %q", failure, query.String())
		}
	}()
	c.compileQueryScopes(&query, "Item", true)
}

func TestCompilerRejectsUnconsumedScopeArguments(t *testing.T) {
	for _, sample := range []struct {
		name      string
		arguments []*ast.NamedArg
		message   string
	}{
		{"empty", nil, "@scope requires at least one scope name"},
		{"literal", []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "visible"}}}, "@scope expects positional scope names"},
		{"wrong name", []*ast.NamedArg{{Name: "wrong", Value: &ast.Ident{Name: "visible"}}}, "@scope expects positional scope names"},
		{"parameterized scope", []*ast.NamedArg{{Value: &ast.Ident{Name: "visible"}}}, "@scope cannot apply a parameterized scope"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			compiler := newCompiler(makeModels("Item"))
			compiler.models["Item"].Scopes = []*ast.ScopeDecl{{
				Name: "visible", Params: []*ast.ParamDecl{{Name: "size", Type: &ast.TypeRef{Name: "Int"}}},
				Expr: &ast.Ident{Name: "where"},
			}}
			compiler.api.Directives = []*ast.Directive{{Name: "scope", Args: sample.arguments}}
			defer func() {
				failure, ok := recover().(*InternalCompilerError)
				if !ok || !strings.Contains(failure.Detail, sample.message) {
					t.Fatalf("invalid @scope escaped lowering: %v", failure)
				}
			}()
			compiler.compileModelChain("Item", []chainLink{{method: "all"}})
		})
	}
}
