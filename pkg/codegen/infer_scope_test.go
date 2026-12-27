package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func BenchmarkGenerateInferredScopes(b *testing.B) {
	const model = `model Post @noTime {
  id: Int @id
  active: Boolean
  scope published = where(active: true)
}`
	for _, tc := range []struct{ name, api string }{
		{"plain", "api listPosts(): [Post]"},
		{"literal-or", "api countPostsByActiveTrueOrActiveFalse"},
		{"mixed-or", "api countPostsByActiveFalseOrId"},
		{"scoped", "api listPosts(): [Post] @scope(published)"},
		{"explicit", "api feed(): [Post] @scope(published) { return Post.all() }"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := analyzePermissionFixture(b, model+"\n"+tc.api)
			if len(input.Errors) != 0 {
				b.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Post": {"id": 1, "active": 2}}})
			generator, err := NewGenerator(GeneratorConfig{Driver: DriverPG, IDs: ids})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if generated, err := generator.Generate(input, "generated", nil); err != nil || generated == nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestInferredScopeStartsWithoutAnEmptyFilter(t *testing.T) {
	for _, sample := range []struct {
		name, modelAuth, action, expected string
	}{
		{"scope alone", "", "listPosts()", "app.Post.Where(PostWhere.Active.Eq(true))"},
		{"name filter", "", "listPostsById(id: Int)", "app.Post.Where(conds...).Where(PostWhere.Active.Eq(true))"},
		{"owner filter", `@auth(own: "id")`, "listPosts()", "conds = append(conds, _ownConditions...)"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, `model Post @noTime `+sample.modelAuth+` {
  id: Int @id
  active: Boolean
  scope published = where(active: true)
}
api `+sample.action+`: [Post] @scope(published)`)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Post": {"id": 1, "active": 2}}})
			output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
			if err != nil {
				t.Fatal(err)
			}
			handler := string(output.Files["handler.gen.go"])
			if !strings.Contains(handler, sample.expected) || !strings.Contains(handler, "PostWhere.Active.Eq(true)") {
				t.Fatalf("missing query fragment %q or publication scope", sample.expected)
			}
			if sample.name == "scope alone" {
				if strings.Contains(handler, "conds :=") {
					t.Fatal("the scope alone needs no empty conditions slice")
				}
				runGeneratedCompilation(t, output, "package generated\n")
			}
		})
	}
}

func TestInferredDeleteCannotLoseCheckedScope(t *testing.T) {
	input := analyzePermissionFixture(t, `model Post @noTime {
  id: Int @id
  scope published = where(id > 0)
  scope permitted = where(id < 10)
}
api deletePosts(): Int @scope(published, permitted)`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Post": {"id": 1}}})
	input.Files[0].Models[0].Scopes = input.Files[0].Models[0].Scopes[:1]
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err == nil || !strings.Contains(err.Error(), "scope 'permitted'") || output != nil {
		t.Fatalf("missing scope allowed partial deletion: %v, output present: %v", err, output != nil)
	}
}

func TestGeneratedInferredDeleteRejectsUnboundedScope(t *testing.T) {
	const source = `
type Root { key: Int @id }
model Parent : Root @noTime {}
model Child : Parent @noTime {}
fn child(): Child { return Child { key: 1 } }
model Post @noTime {
  id: Int @id
  scope chosen = where(!(child() is Root))
}
api deletePosts(): Int @scope(chosen)
`
	input := analyzePermissionFixture(t, source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Root": {"key": 1}, "Parent": {"key": 1}, "Child": {"key": 1}, "Post": {"id": 1},
	}})
	argument := input.Files[0].Models[2].Scopes[0].Expr.(*ast.CallExpr).Args[0]
	argument.Value = argument.Value.(*ast.UnaryExpr).Value
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err == nil || !strings.Contains(err.Error(), "unbounded inferred delete") || output != nil {
		t.Fatalf("tautological scope allowed a delete: %v, output present: %v", err, output != nil)
	}
}

func TestGeneratedInferredDeleteRejectsGlobalBooleanTautology(t *testing.T) {
	const source = `
val enabled = false
val alias = enabled
model Post @noTime {
  id: Int @id
  enabled: Boolean
  scope chosen = where(alias)
  scope column = where(enabled)
}
api deletePosts @scope(chosen)
`
	input := analyzePermissionFixture(t, source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Post": {"id": 1, "enabled": 2}}})
	input.Files[0].Globals[0].Value.(*ast.Literal).Kind = token.True
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err == nil || !strings.Contains(err.Error(), "unbounded inferred delete") || output != nil {
		t.Fatalf("constant scope allowed a delete: %v, output present: %v", err, output != nil)
	}

	input.Files[0].APIs[0].Directives[0].Args[0].Value.(*ast.Ident).Name = "column"
	output, err = Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output.Files["handler.gen.go"]), "PostWhere.Enabled.IsTrue()") {
		t.Fatal("column filter was replaced by the identically named constant")
	}
}

func TestGeneratedInferredDeleteRejectsScalarConstantTautology(t *testing.T) {
	const source = `
val sampleId = 1
val enabled = sampleId == 2
model Post @noTime {
  id: Int @id
  scope chosen = where(enabled)
}
api deletePosts @scope(chosen)
`
	input := analyzePermissionFixture(t, source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Post": {"id": 1}}})
	input.Files[0].Globals[1].Value.(*ast.BinaryExpr).Right.(*ast.Literal).Value = "1"
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err == nil || !strings.Contains(err.Error(), "unbounded inferred delete") || output != nil {
		if output != nil {
			t.Logf("Generated globals:\n%s", output.Files["global.gen.go"])
			for _, line := range strings.Split(string(output.Files["handler.gen.go"]), "\n") {
				if strings.Contains(line, ".Delete(ctx)") {
					t.Log(line)
				}
			}
		}
		t.Fatalf("constant comparison allowed a delete: %v, output present: %v", err, output != nil)
	}
}

func TestGeneratedInferredDeleteChecksNullableRemoteTypeTest(t *testing.T) {
	remote := parseStreamEnumSource(t, "origin/catalog/model.luxo", `
model Parent @noTime { key: Int @id }
model Child : Parent @noTime {}
`)
	local := parseStreamEnumSource(t, "origin/audit/model.luxo", `
extend Child { key: Int }
extend Parent { key: Int }
model Record @noTime {
  id: Int @id
  scope chosen = where(!(Child.load(1) is Parent))
}
api deleteRecords(): Int @scope(chosen)
`)
	input := semantic.AnalyzeModules([]*ast.File{remote, local})
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Parent": {"key": 1}, "Child": {"key": 1}, "Record": {"id": 1},
	}})
	events := BuildEventContext(input.Files, "example.test/audit")
	// Service generation keeps the full semantic types but emits only its own source.
	input.Files = input.Files[1:]
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids, Events: events})
	if err != nil {
		t.Fatal(err)
	}
	source := string(output.Files["handler.gen.go"])
	if !strings.Contains(source, "lux.Not(lux.BoolCondition(") || !strings.Contains(source, " != nil))") ||
		strings.Contains(source, "lux.Not(lux.BoolCondition(false))") {
		t.Fatalf("nullable type test lost its runtime nil check:\n%s", source)
	}
}

func TestScopeOnlyLoadsAreRegisteredAtTheUseSite(t *testing.T) {
	const declarations = `
model Article @noTime {
  id: Int @id
  scope guarded = limit(Flag.load(42)?.value ?: 1)
  scope inactive = limit(Article.load(1)?.id ?: 1)
}
model Flag @noTime {
  id: Int @id
  value: Int
  scope guarded = limit(Article.load(2)?.id ?: 1)
}
`
	for _, api := range []string{"", "api deleteArticles(): Int @scope(guarded)"} {
		input := analyzePermissionFixture(t, declarations+api)
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		calls := collectLoadCalls(input)
		if api == "" {
			if len(calls) != 0 {
				t.Fatalf("an unreferenced scope registered loaders: %v", calls)
			}
			continue
		}
		if len(calls) != 1 || calls[0].modelName != "Flag" {
			t.Fatalf("want exactly the applied scope's loader, got %v", calls)
		}
		ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
			"Article": {"id": 1}, "Flag": {"id": 1, "value": 2},
		}})
		output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		handler := string(output.Files["handler.gen.go"])
		if strings.Count(handler, "dataloader.NewScope(ctx)") != 1 || !strings.Contains(handler, "app.loaders.ExtendFlag.Load(ctx,") {
			t.Fatal("inferred handler omitted its direct loader or request scope")
		}
		runGeneratedCompilation(t, output, "package generated\n")
	}
}

func TestGeneratedDirectLoaderScope(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Article @noTime {
  id: Int @id
  scope guarded = limit(Flag.load(42)?.value ?: 1)
  scope allowed = where(id <= (Flag.load(42)?.value ?: 1))
}
model Flag @noTime {
  id: Int @id
  value: Int
}
api checkedCount(): [Article] @scope(guarded) { return Article.all() }
api countArticles(): Int @scope(allowed)
fn visible(): Boolean { return true }
api checkedAwait(): Int @scope(allowed) {
  val (count, enabled) = await { Article.count() visible() }
  if enabled { return count }
  return 0
}
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Article": {"id": 1}, "Flag": {"id": 1, "value": 2},
	}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedCompilation(t, output, loaderBackedScopeAssertions)
}

func TestGeneratedLoaderBackedScopeExpressions(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Article @noTime {
  id: Int @id
  active: Boolean
  scope guarded = where(active: allows()).where(id > 0)
  scope always = where(active: visible())
}
model Flag @noTime {
  id: Int @id
  active: Boolean
  scope always = where(active: allows())
}
fn loadedFlag(): Boolean { return (Flag.load(42) ?: throw error.NotFound).active }
fn allows(): Boolean { return loadedFlag() }
fn visible(): Boolean { return true }
api checkedCount(): Int @scope(guarded) { val _ = Article.count() return Article.count() }
api countArticles(): Int @scope(guarded)
api checkedAwait(): Int @scope(guarded) {
  val (count, enabled) = await { Article.count() visible() }
  if enabled { return count }
  return 0
}
api bodyAndScope(): Int @scope(guarded) { val _ = allows() return Article.count() }
api plainExplicit(): [Article] @scope(always) { val _ = Flag.count() return Article.all() }
api countArticlesById(id: Int): Int @scope(always)
api countArticlesByActive(active: Boolean): Int
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Article": {"id": 1, "active": 2}, "Flag": {"id": 1, "active": 2},
	}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedCompilation(t, output, loaderBackedScopeAssertions)

	source := string(output.Files["handler.gen.go"])
	for _, sample := range []struct {
		name string
		want int
	}{
		{"CheckedCount", 1}, {"CountArticles", 1}, {"CheckedAwait", 1}, {"BodyAndScope", 1},
		{"PlainExplicit", 0}, {"CountArticlesById", 0}, {"CountArticlesByActive", 0},
	} {
		t.Run(sample.name, func(t *testing.T) {
			_, handler, exists := strings.Cut(source, "func handle"+sample.name+"(")
			if !exists {
				t.Fatal("missing generated handler")
			}
			handler, _, _ = strings.Cut(handler, "\n}\n")
			if got := strings.Count(handler, "dataloader.NewScope(ctx)"); got != sample.want {
				t.Fatalf("generated %d request initializations, want %d:\n%s", got, sample.want, handler)
			}
			if sample.want == 0 && strings.Contains(handler, "app.allows(ctx") {
				t.Fatalf("handler evaluated a scope from another model:\n%s", handler)
			}
		})
	}
}

func TestUnboundQueryScopeLoaderDetection(t *testing.T) {
	name := &ast.Ident{}
	api := &ast.ApiDecl{Directives: []*ast.Directive{
		{Name: "auth"},
		{Name: "scope", Args: []*ast.NamedArg{{Name: "invalid", Value: name}, {Value: name}}},
	}}
	models := map[string]*ast.ModelDecl{
		"Article": {Scopes: []*ast.ScopeDecl{{Name: "guarded", Expr: &ast.CallExpr{
			Func: &ast.Ident{Name: "where"},
			Args: []*ast.NamedArg{nil, {Name: "active", Value: &ast.CallExpr{Func: &ast.Ident{Name: "allows"}}}},
		}}}},
		"Flag": {},
	}
	functions := map[string]bool{"allows": true, "where": true}
	name.Name = "guarded"
	name.SetTypeTag("Article")
	loads := scopeLoads{{"Article", "guarded"}: {name}}
	visited := 0
	loads.visit([]*ast.ApiDecl{api}, func(ast.Expr) { visited++ })
	if visited != 1 {
		t.Fatalf("malformed scope argument also registered a loader: %d visits", visited)
	}
	for _, sample := range []struct {
		name, owner, inferred string
		want                  bool
	}{
		{name: "guarded", want: true},
		{name: "missing"},
		{name: "guarded", inferred: "Article", want: true},
		{name: "guarded", inferred: "Flag"},
		{name: "guarded", owner: "Missing"},
		{name: "guarded", owner: "Article", inferred: "Flag"},
	} {
		name.Name = sample.name
		name.SetTypeTag(sample.owner)
		if got := queryScopesCallScopedFunction(api, models, sample.inferred, functions); got != sample.want {
			t.Errorf("scope %q owned by %q with inferred model %q: got %v, want %v", sample.name, sample.owner, sample.inferred, got, sample.want)
		}
	}
	if queryScopesCallScopedFunction(api, models, "Article", map[string]bool{"where": true}) {
		t.Fatal("a query modifier was mistaken for a local function")
	}
}

const loaderBackedScopeAssertions = `package generated

import (
 "context"
 "errors"
 "slices"
 "sync/atomic"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/selection"
)

type scopeMarkerKey struct{}

func TestLoaderBackedScope(t *testing.T) {
 sentinel := errors.New("loaded the flag")
 var calls atomic.Int32
 app := &App{}
 app.SetLoaders(NewLoaders(dataloader.DefaultConfig(), func(ctx context.Context, keys []int64, _ []*selection.Field) (map[int64]*Flag, error) {
  if ctx.Value(scopeMarkerKey{}) != "request" || !slices.Equal(keys, []int64{42}) {
   return nil, errors.New("loader did not receive the original request values and key")
  }
  calls.Add(1)
  return nil, sentinel
 }))
 ctx := context.WithValue(t.Context(), scopeMarkerKey{}, "request")
 for _, sample := range []struct { name string; handler api.HandlerFunc }{
  {"explicit", handleCheckedCount(app)}, {"inferred", handleCountArticles(app)}, {"await", handleCheckedAwait(app)},
 } {
  t.Run(sample.name, func(t *testing.T) {
   req := &api.Request{Buf: &api.ResponseBuf{}}
   if err := sample.handler(ctx, req); !errors.Is(err, sentinel) {
    t.Fatalf("scope did not reach the batching loader: %v", err)
   }
   if err := sample.handler(nil, req); !errors.Is(err, dataloader.ErrInvalidScope) {
    t.Fatalf("invalid scope was not returned: %v", err)
   }
  })
 }
 if calls.Load() != 3 {
  t.Fatalf("loader ran %d times, want three", calls.Load())
 }
}
`

func TestInferredDisjunctionCompilesConstantGroupsOnce(t *testing.T) {
	m := testModel("Ticket", nil, []*ast.FieldDecl{
		testField("enabled", "Boolean"),
		testField("archivedAt", "DateTime"),
		testField("id", "Int"),
	})
	models := map[string]*ast.ModelDecl{m.Name: m}
	for _, sample := range []struct{ query, want, absent string }{
		{"countTicketsByEnabledTrueAndArchivedAtIsNotNullOrEnabledFalse", `lux.RawCondition("(\"enabled\" = true AND \"archived_at\" IS NOT NULL) OR (\"enabled\" = false)")`, "orParts"},
		{"countTicketsByEnabledFalseOrId", "strconv.Itoa(argIdx)", `lux.RawCondition("`},
	} {
		query := InferAPI(sample.query, models)
		if query == nil {
			t.Fatal(sample.query)
		}
		var out strings.Builder
		defaultGenerator().writeInferredConditions(&out, query, m, buildInferredParams(query, m))
		if !strings.Contains(out.String(), sample.want) || strings.Contains(out.String(), sample.absent) {
			t.Errorf("%s: unexpected condition plan %s", sample.query, out.String())
		}
	}
}

func TestGeneratedInferredColumnOperations(t *testing.T) {
	runGeneratedFixture(t, `
model Ticket @noTime @crud(only: [delete]) { id: Int @id title: String enabled: Boolean archivedAt: DateTime? }
api countTicketsByTitleBetween
api countTicketsByTitleLessThan
api countTicketsByTitleLessThanOrEnabledTrue
api countTicketsByEnabledFalseOrArchivedAtIsNull
api countTicketsByEnabledTrueAndArchivedAtIsNotNullOrEnabledFalse
api countTicketsByEnabledNotIn(flags: [Boolean]): Int
api countTicketsByEnabledNotInOrId(flags: [Boolean], key: Int): Int
api deleteTicketsById
api countTicketsByTitleIgnoreCase
api countTicketsByTitleIgnoreCaseOrId
api countTicketsByTitleLike
api countEarlier(name: String): Int { return Ticket.where(it.title < name).count() }
api countRange(start: String, end: String): Int { return Ticket.where(it.title >= start && it.title <= end).count() }
`, inferredColumnAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Ticket": {"id": 1, "title": 2, "enabled": 3, "archivedAt": 4},
	}})
}

const inferredColumnAssertions = `package generated
import (
 "bytes"
 "encoding/json"
 "net/http/httptest"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestInferredColumns(t *testing.T) {
 ctx:=t.Context()
 db,err:=pg.NewDB(ctx,fixturePostgresConnection(t))
 if err!=nil{t.Fatal(err)}
 t.Cleanup(db.Close)
 if _,err:=pg.Exec(ctx,db,"CREATE TABLE tickets(id bigint PRIMARY KEY,title text COLLATE \"C\" NOT NULL,enabled boolean NOT NULL,archived_at timestamptz); INSERT INTO tickets VALUES(1,'Ada',false,now()),(2,'Ben',true,NULL),(3,'Eve',true,now())");err!=nil{t.Fatal(err)}
 router:=api.NewRouter()
 if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err:=RegisterHandlers(router,NewFromDB(db));err!=nil{t.Fatal(err)}
 if err:=router.Prepare();err!=nil{t.Fatal(err)}
 for _, sample:= range []struct{api string; params map[string]any; want int64}{
  {"countTicketsByTitleBetween", map[string]any{"titleFrom":"Ada","titleTo":"Ben"}, 2},
  {"countRange", map[string]any{"start":"Ada","end":"Ben"}, 2},
  {"countTicketsByTitleLessThan", map[string]any{"title":"Ben"}, 1},
  {"countEarlier", map[string]any{"name":"Ben"}, 1},
  {"countTicketsByTitleLessThanOrEnabledTrue", map[string]any{"title":"Ben"}, 3},
  {"countTicketsByEnabledFalseOrArchivedAtIsNull", nil, 2},
  {"countTicketsByEnabledTrueAndArchivedAtIsNotNullOrEnabledFalse", nil, 2},
  {"countTicketsByEnabledNotIn", map[string]any{"flags":[]bool{true}}, 1},
  {"countTicketsByEnabledNotIn", map[string]any{"flags":[]bool{}}, 3},
  {"countTicketsByEnabledNotInOrId", map[string]any{"flags":[]bool{true},"key":int64(3)}, 2},
  {"countTicketsByTitleIgnoreCase", map[string]any{"title":"aDa"}, 1},
  {"countTicketsByTitleIgnoreCase", map[string]any{"title":"%"}, 0},
  {"countTicketsByTitleIgnoreCaseOrId", map[string]any{"title":"A_a","id":int64(2)}, 1},
  {"countTicketsByTitleLike", map[string]any{"title":"A_a"}, 1},
 }{
  for _,binary:=range []bool{false,true}{
   got:=inferredInt(t,groupedResponse(t,router,sample.api,"",nil,binary,sample.params),binary)
   if got!=sample.want{t.Errorf("%s %v binary=%v count=%d want %d",sample.api,sample.params,binary,got,sample.want)}
  }
 }
 for _,name:=range []string{"deleteTicketsById","deleteTicket"}{
  meta:=router.Schema.APIs[name]
  if meta==nil||meta.ReturnType!="Int"||meta.ReturnList||meta.ReturnNullable||len(meta.Params)!=1||meta.Params[0].Name!="id"{t.Fatalf("invalid delete contract: %+v",meta)}
  for _, binary:=range []bool{false,true}{
   if _,err:=pg.Exec(ctx,db,"TRUNCATE tickets;INSERT INTO tickets VALUES(1,'Ada',false),(2,'Ben',true),(3,'Eve',true)");err!=nil{t.Fatal(err)}
   params:=map[string]any{"id":int64(2)}
   got:=inferredInt(t,groupedResponse(t,router,name,"",nil,binary,params),binary)
   if got!=1{t.Fatalf("%s binary=%v deleted %d rows, want 1",name,binary,got)}
   if res:=groupedResponse(t,router,name,"",nil,binary,params);res.Code!=404{t.Fatalf("repeat %s binary=%v: HTTP %d",name,binary,res.Code)}
   n,err:=db.QueryScalar[int64](ctx,"SELECT COUNT(*) FROM tickets WHERE id IN (1,3)")
   if err!=nil||n!=2{t.Fatalf("untargeted rows=%d err=%v",n,err)}
  }
 }
}

func inferredInt(t *testing.T,res *httptest.ResponseRecorder,binary bool) int64 {
 t.Helper()
 if res.Code!=200{t.Fatalf("HTTP %d: %s",res.Code,res.Body.String())}
 var envelope struct{Data int64}
 if binary {
  decoder:=codec.NewDecoder(res.Body.Bytes())
  envelope.Data=decoder.ReadInt()
  if err:=decoder.Finish();err!=nil{t.Fatal(err)}
 }else if err:=json.Unmarshal(res.Body.Bytes(),&envelope);err!=nil{t.Fatal(err)}
 return envelope.Data
}
`

func TestGeneratedInferredScopePredicates(t *testing.T) {
	runGeneratedFixture(t, `
model Post @noTime {
  id: Int @id
  active: Boolean
  rank: Int
  scope published = where(active: true)
  scope ranked = where(rank > 1).orderBy(rank.desc)
  scope later = orderBy(id.asc).offset(1)
  scope one = limit(1)
}
model Note @noTime @soft {
  id: Int @id
  active: Boolean
  scope public = where(active: true)
}
api listPosts(): [Post] @scope(published, ranked)
api listTop1Posts(): [Post] @scope(published, later)
api getPost(): Post @scope(published, later)
api deletePosts(): Int @scope(published, later, one)
api listPostsByIdOrRank(key: Int, score: Int): [Post] @scope(published)
api getPostById(id: Int): Post @scope(published)
api countPosts(): Int @scope(published)
api existsPostById(id: Int): Boolean @scope(published)
api deletePostById(id: Int): Int @scope(published)
api deleteNoteById(id: Int): Int @scope(public)
api listPostsOrderByRankDesc(): [Post]
`, `package generated
import (
 "encoding/json"
 "net/http/httptest"
 "strings"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

func TestInferredScopedQueries(t *testing.T) {
 ctx:=t.Context()
 db,err:=pg.NewDB(ctx,fixturePostgresConnection(t))
 if err!=nil {t.Fatal(err)}
 t.Cleanup(db.Close)
 setup:="CREATE TABLE posts(id bigint PRIMARY KEY, active boolean NOT NULL, rank bigint NOT NULL);"+
 "INSERT INTO posts VALUES(1,true,2),(2,false,4),(3,true,1),(4,true,3);"+
 "CREATE TABLE notes(id bigint PRIMARY KEY, active boolean NOT NULL, deleted_at timestamptz);"+
 "INSERT INTO notes(id,active) VALUES(1,true),(2,false)"
 if _,err:=pg.Exec(ctx,db,setup);err!=nil{t.Fatal(err)}
 router:=api.NewRouter()
 if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err:=RegisterHandlers(router,NewFromDB(db));err!=nil{t.Fatal(err)}
 if err:=router.Prepare();err!=nil{t.Fatal(err)}
 for _,tc:=range []struct{ api,params string; status int; data string }{
  {"listPosts",",\"$select\":\"id\"",200,"{\"items\":[{\"id\":4},{\"id\":1}],\"total\":2,\"page\":1,\"pageSize\":20}"},
  {"listTop1Posts",",\"$select\":\"id\"",200,"[{\"id\":3}]"},
  {"getPost",",\"$select\":\"id\"",200,"{\"id\":3}"},
  {"listPostsByIdOrRank",",\"$select\":\"id\",\"key\":2,\"score\":1",200,"{\"items\":[{\"id\":3}],\"total\":1,\"page\":1,\"pageSize\":20}"},
  {"getPostById",",\"$select\":\"id\",\"id\":1",200,"{\"id\":1}"},
  {"getPostById",",\"$select\":\"id\",\"id\":2",404,"{\"resource\":\"Post\"}"},
  {"countPosts","",200,"3"},
  {"existsPostById",",\"id\":2",200,"false"},
  {"deletePostById",",\"id\":2",404,"{\"resource\":\"Post\"}"},
  {"deleteNoteById",",\"id\":2",404,"{\"resource\":\"Note\"}"},
  {"deletePostById",",\"id\":1",200,"1"},
  {"deleteNoteById",",\"id\":1",200,"1"},
  {"listPostsOrderByRankDesc",",\"$select\":\"id\"",200,"{\"items\":[{\"id\":2},{\"id\":4},{\"id\":3}],\"total\":3,\"page\":1,\"pageSize\":20}"},
  {"deletePosts","",200,"1"},
  {"listPostsOrderByRankDesc",",\"$select\":\"id\"",200,"{\"items\":[{\"id\":2},{\"id\":3}],\"total\":2,\"page\":1,\"pageSize\":20}"},
 }{
  t.Run(tc.api,func(t *testing.T){
    req:=httptest.NewRequest("POST","/luvia",strings.NewReader("{\"$api\":\""+tc.api+"\""+tc.params+"}"))
    req.Header.Set("Content-Type","application/json")
    out:=httptest.NewRecorder();router.ServeHTTP(out,req)
    var response struct{ Data json.RawMessage }
    if out.Code!=tc.status || json.Unmarshal(out.Body.Bytes(),&response)!=nil || string(response.Data)!=tc.data{
      t.Fatal(tc.api,out.Code,out.Body.String())
    }
  })
 }
 if n,err:=pg.QueryScalar[int64](ctx,db,"SELECT count(*) FROM notes WHERE (id=1 AND deleted_at IS NOT NULL) OR (id=2 AND deleted_at IS NULL)");err!=nil||n!=2{t.Fatal("soft delete escaped scope",n,err)}
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Post": {"id": 1, "active": 2, "rank": 3},
		"Note": {"id": 1, "active": 2, "deletedAt": 3},
	}})
}
