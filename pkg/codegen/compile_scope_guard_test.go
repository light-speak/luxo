package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestScopedAPIKeepsReadsAndWritesFilteredWithoutScopingInserts(t *testing.T) {
	result := analyzePermissionFixture(t, `
model ScopeItem @noTime {
 id: Int @id
 allowed: Boolean
 value: Int
 scope allowedRows = where(allowed: true)
}
api readAndInsert(id: Int): ScopeItem @scope(allowedRows) {
 val existing = ScopeItem.find(id)
 ScopeItem.where(id: id).update(value: 4)
 ScopeItem.createMany([ScopeItem { id: id + 1, allowed: false, value: existing.value }])
 return ScopeItem.create(id: id + 2, allowed: false, value: existing.value)
}
model Other @noTime {
 id: Int @id
 scope allowedRows = where(id > 2).offset(8)
}
api readAndLoad(id: Int): ScopeItem @scope(allowedRows) {
 Other.load(id)
 Other.where(id: id).offset(1).deleteMany()
 Other.count()
 return ScopeItem.find(id)
}
`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	ids := completeFixtureAPIIDs(result, StableIDs{ModelFields: map[string]map[string]int{
		"ScopeItem": {"id": 1, "allowed": 2, "value": 3},
		"Other":     {"id": 1},
	}})
	generator := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
	generated, err := generator.Generate(result, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := string(generated.Files["handler.gen.go"])
	for _, want := range []string{
		`app.ScopeItem.Where(ScopeItemWhere.Allowed.Eq(true)).Where(ScopeItemWhere.Id.Eq(id)).Select("\"value\"", "\"id\"").FirstRequired(ctx)`,
		"app.ScopeItem.Where(ScopeItemWhere.Allowed.Eq(true)).Where(ScopeItemWhere.Id.Eq(id)).Select(selectScopeItemSQLColumns(req.Select)...).FirstRequired(ctx)",
		"app.ScopeItem.Where(ScopeItemWhere.Allowed.Eq(true)).Where(ScopeItemWhere.Id.Eq(id)).updatePrepared(ctx",
		"app.ScopeItem.createManyFromModels(ctx",
		"app.ScopeItem.Create()",
		"app.loaders.ExtendOther.Load(ctx",
	} {
		if !strings.Contains(handler, want) {
			t.Errorf("generated handler is missing %q", want)
		}
	}
	if count := strings.Count(handler, "ScopeItemWhere.Allowed.Eq(true)"); count != 3 {
		t.Fatalf("scope applied %d times, want 3", count)
	}
	if strings.Contains(handler, "OtherWhere.Id.Gt(2)") || strings.Contains(handler, ".Offset(8)") {
		t.Fatal("the scope for ScopeItem reached a query on a different model with the same scope name")
	}
	runGeneratedCompilation(t, generated, "package generated\n")
}

func TestGeneratedQueryAliasWithSameNamedModel(t *testing.T) {
	runGeneratedFixture(t, `
model Item @noTime { id: Int @id value: Int }
model ItemQueryBuilder @noTime {
  id: Int @id
  other: String
  scope active = where(id > 0)
}
api updateAndRead(): [ItemQueryBuilder] @scope(active) {
  val query = Item.where(id > 0)
  query.update(value: 1)
  return ItemQueryBuilder.all()
}
`, "package generated\n", StableIDs{ModelFields: map[string]map[string]int{
		"Item":             {"id": 1, "value": 2},
		"ItemQueryBuilder": {"id": 1, "other": 2},
	}})
}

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
fn syncWriteWindow(): [Int] {
  val q = ScopeItem.where()
  val found = q.findMany(where: it.id != 3, order: id.desc, limit: 1, offset: 1)
  val read = q.all()
  val written = q.update(value: 99)
  val foundId = found.sumOf { it.id }
  val readId = read.sumOf { it.id }
  return [found.size, foundId, read.size, readId, written]
}
fn awaitWriteWindow(): [Int] {
  val q = ScopeItem.where()
  val (found, read) = await {
    q.findMany(where: it.id != 3, order: id.desc, limit: 1, offset: 1)
    q.all()
  }
  val written = q.update(value: 99)
  val foundId = found.sumOf { it.id }
  val readId = read.sumOf { it.id }
  return [found.size, foundId, read.size, readId, written]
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
  "context"
  "encoding/json"
  "net/http/httptest"
  "slices"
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
  for _, sample := range []struct {
    name string
    write func(context.Context) ([]int64, error)
  }{
    {"sync", app.syncWriteWindow},
    {"await", app.awaitWriteWindow},
  } {
    t.Run(sample.name, func(t *testing.T) {
      result, err := sample.write(t.Context())
      if err != nil { t.Fatal(err) }
      const changed = "SELECT COALESCE(string_agg(id::text, ',' ORDER BY id), '') FROM scope_items WHERE value=99"
      ids, err := pg.QueryScalar[string](ctx, db, changed)
      if err != nil { t.Fatal(err) }
      if ids != "2" { t.Errorf("changed IDs %q, want only row 2", ids) }
      if !slices.Equal(result, []int64{1, 2, 1, 2, 1}) {
        t.Errorf("read sizes and IDs followed by write count = %v, want [1 2 1 2 1]", result)
      }
      if _, err := pg.Exec(ctx, db, "UPDATE scope_items SET value=0"); err != nil { t.Fatal(err) }
    })
  }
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
	for _, test := range []string{"missing", "different owner"} {
		t.Run(test, func(t *testing.T) {
			assertRequiredScopeOwner(t, test == "different owner")
		})
	}
}

func assertRequiredScopeOwner(t *testing.T, differentOwner bool) {
	t.Helper()
	c := newCompiler(nil)
	c.api.Directives = []*ast.Directive{{
		Name: "scope", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "visible"}}},
	}}
	if differentOwner {
		c.models = makeModels("Item")
		c.models["Item"].Scopes = []*ast.ScopeDecl{{Name: "visible"}}
		c.api.Directives[0].Args[0].Value.SetTypeTag("Other")
	}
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
