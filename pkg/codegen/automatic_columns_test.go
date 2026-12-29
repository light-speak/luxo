package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const automaticColumnsModel = `model Article @noTime { id: Int @id title: String body: String status: String }`

func TestProjectionReadTerminals(t *testing.T) {
	for _, expr := range []string{
		"Article.all()", "Article.where(id > 0).all()", "Article.findMany()", "findMany(Article)",
		"Article.find(where: id > 0)", "find(Article, where: id > 0)", "query.orderBy(id.asc).limit(2).all()",
		"Article.first()", "query.first()", "Article.findFirst()", "findFirst(Article)",
		"Article.find(id: 1)", "find(Article, id: 1)",
	} {
		t.Run(expr, func(t *testing.T) {
			list := strings.Contains(expr, "all(") || strings.Contains(expr, "Many") || strings.Contains(expr, "where:")
			typ := "Article?"
			body := "val row = " + expr + " if row != null { if row.status == \"public\" { return row } } return null"
			if list {
				typ = "[Article]"
				body = "return " + expr + ".filter { it.status == \"public\" }"
			} else if strings.Contains(expr, "find(") {
				typ = "Article"
				body = "val row = " + expr + " if row.status == \"draft\" { throw error.NotFound } return row"
			}
			if strings.HasPrefix(expr, "query.") {
				body = "val query = Article.where(id > 0) " + body
			}
			input := analyzePermissionFixture(t, automaticColumnsModel+" api articles(): "+typ+" { "+body+" }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			var out strings.Builder
			compileAPIBody(&out, input.Files[0].APIs[0], map[string]*ast.ModelDecl{"Article": input.Files[0].Models[0]}, nil)
			if !strings.Contains(out.String(), `selectArticleSQLColumns(req.Select, "status")`) {
				t.Fatalf("projection missing: %s", out.String())
			}
		})
	}
}

func TestProjectionSeparatesReuseAtConsumption(t *testing.T) {
	input := analyzePermissionFixture(t, automaticColumnsModel+`
fn inspect(row: Article): Result<Int> @native
fn article(id: Int): Article { return Article.find(id: id) }
api reuse(): String {
 val query = Article.where(id > 0)
 val a = query.first() ?: throw error.NotFound
 val b = query.first() ?: throw error.NotFound
 val ignored = inspect(b)?
 return a.title
}
api headline(): String { return article(1).title }
api audit(): Int { return inspect(article(1))? }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Article": {"id": 1, "title": 2, "body": 3, "status": 4}}})})
	if err != nil {
		t.Fatal(err)
	}
	var code strings.Builder
	for _, b := range generated.Files {
		code.Write(b)
	}
	for _, needle := range []string{`selection.ForRead(query).Select(`, `.Select("\"title\"", "\"id\"")`, `.Select("\"body\"", "\"id\"", "\"status\"", "\"title\"")`, `selectArticleSQLColumns(_select)`, `app.article(ctx, []*selection.Field{{Name: "title"}}`, `{Name: "body"}`} {
		if !strings.Contains(code.String(), needle) {
			t.Errorf("missing %s", needle)
		}
	}
	if t.Failed() {
		t.Logf("%s", generated.Files["handler.gen.go"])
	}
}

// Materialize every selection only when asserting the entire analysis in tests.
func (queries queryDemands) columns() map[ast.Expr]loadProjection {
	var result map[ast.Expr]loadProjection
	for expr, demand := range queries {
		if _, load := directLoadModel(expr); load {
			continue // Batch loaders use their own argument-based selection.
		}
		if result == nil {
			result = make(map[ast.Expr]loadProjection, len(queries))
		}
		result[expr] = projectionForDemand(demand, pruneSelectionPrefixes(demand.paths))
	}
	return result
}

func analyzeSelectedQueryProjections(body *ast.Block, models map[string]*ast.ModelDecl, resultType *ast.TypeRef, functionSets ...map[string]*ast.FnDecl) map[ast.Expr]loadProjection {
	var functions map[string]*ast.FnDecl
	if len(functionSets) > 0 {
		functions = functionSets[0]
	}
	return analyzeQueryDemand(body, resultType, models, functions).columns()
}

func analyzeQueryRelations(body *ast.Block, resultType *ast.TypeRef, models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl) map[ast.Expr]loadProjection {
	return analyzeQueryDemand(body, resultType, models, functions).relations(models)
}

func TestProjectionArgumentsToFunctions(t *testing.T) {
	const functions = `
fn headline(article: Article): String { return article.title }
fn forwarded(row: Article): String { return headline(row) }
fn label(prefix: String, row: Article): String { return prefix + row.title }
fn titles(rows: [Article]): [String] { return rows.map { it.title } }
fn pick(row: Article, ok: Boolean): String { if ok { return row.status } return row.title }
fn inspect(row: Article): Result<String> @native
fn throughNative(row: Article): String { return inspect(row)? }
fn same(a: Article, b: Article): Boolean { return a == b }
fn recursive(a: Article, ok: Boolean): String { if ok { return recursive(a, false) } return a.title }
fn mutate(row: Article): String { row.title = row.body return row.title }
`
	for _, tc := range []struct{ name, body, result, fields string }{
		{"scalar", "return headline(Article.find(id: 1))", "String", "title"},
		{"nested", "return forwarded(Article.find(id: 1))", "String", "title"},
		{"named", `return label(row: Article.find(id: 1), prefix: "T")`, "String", "title"},
		{"list", "return titles(Article.all())", "[String]", "title"},
		{"branches", "return pick(Article.find(id: 1), false)", "String", "status,title"},
		{"identity", "val a = Article.find(id: 1) return same(a, a)", "Boolean", ""},
		{"native", "return throughNative(Article.find(id: 1))", "String", "body,id,status,title"},
		{"cycle", "return recursive(Article.find(id: 1), true)", "String", "body,id,status,title"},
		{"mutation", "return mutate(Article.find(id: 1))", "String", "body,id,status,title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, automaticColumnsModel+functions+"api useArticle(): "+tc.result+" { "+tc.body+" }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			api := input.Files[0].APIs[0]
			models := map[string]*ast.ModelDecl{"Article": input.Files[0].Models[0]}
			queries := analyzeQueryDemand(api.Body, api.ReturnType, models, collectFunctionDeclarations(input))
			if len(queries) != 1 {
				t.Fatalf("unexpected demands %v", queries)
			}
			for _, projection := range queries.columns() {
				var names []string
				for _, path := range projection.columns {
					names = append(names, strings.Join(path, "."))
				}
				if projection.client || strings.Join(names, ",") != tc.fields {
					t.Errorf("wanted %q, got %+v", tc.fields, projection)
				}
			}
		})
	}
}

func TestProjectionStaticStoredColumns(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Invoice @noTime { code: Int @id subtotalCents: Int @hidden label: String }
api subtotal(): Int { return Invoice.find(code: 3).subtotalCents }
api receipt(): Invoice { val row = Invoice.find(code: 3) if row.code < 1 { throw error.NotFound } return row }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Invoice": {"code": 1, "subtotalCents": 2, "label": 3}}})
	generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	code := string(generated.Files["handler.gen.go"])
	for _, want := range []string{`.Select("\"subtotal_cents\"", "\"code\"").FirstRequired(ctx)`, `.Select(selectInvoiceSQLColumns(req.Select)...).FirstRequired(ctx)`, `selection.WithColumn(`} {
		if !strings.Contains(code, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(code, "required ...string") {
		t.Error("static selection rebuilt at request time")
	}
}

func TestProjectionLiteralStartsWithoutQueryStorage(t *testing.T) {
	source := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Article"}, Field: "first"}}
	analysis := loadDemandAnalysis{models: map[string]*ast.ModelDecl{"Article": {Name: "Article"}}, queries: make(queryDemands)}
	value := analysis.objectFields([]*ast.NamedArg{{Name: "label", Value: &ast.Literal{}}, {Name: "row", Value: &ast.Literal{}}})
	if len(value) != 1 || value[0].demand.object == nil {
		t.Fatal("missing literal owner")
	}
	object := value[0].demand.object
	if len(object.fields) != 0 || len(object.index) != 0 {
		t.Fatal("literal without sources allocated query field slots")
	}
	member := &ast.MemberExpr{Field: "row"}
	member.SetTypeTag("Article")
	assign := &ast.AssignStmt{Target: member, Value: source, Op: "="}
	if !analysis.assignObject(value, member, analysis.expression(source), assign) {
		t.Fatal("missing assignment")
	}
	got := analysis.objectField(object, member)
	if len(got) != 1 || got[0].demand != analysis.queries[source] {
		t.Fatal("subsequent query not tracked")
	}
}

func TestProjectionUsesActualBuilderModelWhenShadowing(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Item @noTime { id: Int @id label: String }
model Other @noTime { id: Int @id amount: Int }
api amount(): Int {
 val Item = Other.where(id > 0)
 val row = Item.first() ?: throw error.NotFound
 return row.amount
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Item":  {"id": 1, "label": 2},
		"Other": {"id": 1, "amount": 2},
	}})
	generated, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	code := string(generated.Files["handler.gen.go"])
	if !strings.Contains(code, `.Select("\"amount\"", "\"id\"").First(ctx)`) {
		t.Fatalf("query omitted Other.amount:\n%s", code)
	}
}

func TestProjectionHelperRelationIdentity(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Node @noTime { id: Int @id parentId: Int? parent: Node? @by(parentId -> id) label: String }
fn same(a: Node, b: Node): Boolean { return a == b }
api equal(): Boolean {
    val root = Node.find(id: 1)
    val parent = root.parent ?: throw error.NotFound
    return same(parent, parent)
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	api := input.Files[0].APIs[0]
	models := map[string]*ast.ModelDecl{"Node": input.Files[0].Models[0]}
	queries := analyzeQueryDemand(api.Body, api.ReturnType, models, collectFunctionDeclarations(input))
	if len(queries) != 1 {
		t.Fatalf("unexpected query count %d", len(queries))
	}
	for _, projection := range queries.columns() {
		if projection.client || len(projection.columns) != 1 || strings.Join(projection.columns[0], ".") != "parent.id" {
			t.Fatalf("parent identity should need its key alone, got %+v", projection)
		}
	}
}

func TestProjectionHelperKeepsUnknownOrigin(t *testing.T) {
	input := analyzePermissionFixture(t, automaticColumnsModel)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models := map[string]*ast.ModelDecl{"Article": input.Files[0].Models[0]}
	if got := selectedQueryModel(&ast.CallExpr{Func: &ast.Literal{}}, models); got != "" {
		t.Fatalf("unexpected query model %s", got)
	}
	analysis := loadDemandAnalysis{models: models}
	opaque := &loadDemand{model: "Wrapper"}
	analysis.applyParameterReads([]loadOrigin{{demand: opaque}}, &loadDemand{model: "Article", paths: [][]string{{"title"}}})
	if !opaque.whole {
		t.Fatal("a helper may not narrow an unrelated origin")
	}
}

func TestProjectionLoadAndRelationOriginsStaySeparate(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Node @noTime { id: Int @id parentId: Int? parent: Node? @by(parentId -> id) label: String }
fn fetchNode(id: Int): Node? { return Node.load(id) }
api show(id: Int): Node? { return fetchNode(id) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	functions := collectFunctionDeclarations(input)
	models := map[string]*ast.ModelDecl{"Node": input.Files[0].Models[0]}
	if !collectSelectionAwareFunctions(functions, models)["fetchNode"] {
		t.Fatal("a loader returning a model with relations must receive the selection")
	}
	fn := functions["fetchNode"]
	demands := analyzeQueryDemand(fn.Body, fn.ReturnType, models, functions)
	if len(demands) != 1 || len(demands.relations(models)) != 1 || len(demands.columns()) != 0 {
		t.Fatal("the relation needs hydration but the batch loader must own its column selection")
	}
	analysis := loadDemandAnalysis{models: models, queries: demands}
	for expr, origin := range demands {
		if analysis.callDemand(expr.(*ast.CallExpr)) != origin {
			t.Fatal("visiting a shared expression must preserve the original demand")
		}
	}
}

func TestProjectionNestedPathsAndKeyOnlyRead(t *testing.T) {
	paths := pruneSelectionPrefixes([][]string{{"parent"}, {"label"}, {"parent", "id"}, {"parent", "name"}, {"label"}})
	if len(paths) != 3 || strings.Join(paths[0], ".") != "parent.id" || strings.Join(paths[1], ".") != "parent.name" || paths[2][0] != "label" {
		t.Fatalf("overlapping selections lost a nested or scalar read: %v", paths)
	}
	key := testField("itemCode", "Int", directive("id"))
	var c compiler
	var sql strings.Builder
	if !c.writeStoredColumns(&sql, testModel("Item", nil, []*ast.FieldDecl{key}), nil) || sql.String() != `.Select("\"item_code\"")` {
		t.Fatalf("presence checks should read the declared key: %s", sql.String())
	}
}

func TestProjectionInEventListener(t *testing.T) {
	runGeneratedFixture(t, `
model Writer @noTime { id: Int @id name: String extra: String }
model Post @noTime { id: Int @id title: String extra: String writerId: Int writer: Writer? @by(writerId -> id) }
event Inspect(key: Int)
event Seen(label: String)
on Inspect {
 val query = Post.where(id: it.key)
 val post = query.first() ?: throw error.NotFound
 val writer = post.writer ?: throw error.NotFound
 emit Seen(label: post.title + writer.name)
}
`, eventProjectionAssertions, StableIDs{
		ModelFields: map[string]map[string]int{
			"Writer": {"id": 1, "name": 2, "extra": 3},
			"Post":   {"id": 1, "title": 2, "extra": 3, "writerId": 4, "writer": 5},
		},
		EventFields: map[string]map[string]int{"Inspect": {"key": 1}, "Seen": {"label": 1}},
	})
}

const eventProjectionAssertions = `package generated
import(
 "context"
 "strings"
 "testing"
 "github.com/light-speak/luxo/pkg/lux"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/event"
 "github.com/light-speak/luxo/pkg/lux/pg"
)
` + queryTraceAssertions + `type listenerBus struct {
 event.Bus
 receive event.Handler
 label string
}
func (b *listenerBus) OnQueue(name, group string, h event.Handler)error{b.receive=h;return nil}
func (b *listenerBus) Emit(_ context.Context,name string,payload any)error{
 b.label=payload.(*SeenEvent).Label
 return nil
}
func TestReadFromListener(t *testing.T){
 ctx:=t.Context()
 db,err:=pg.NewDB(ctx,fixturePostgresConnection(t));if err!=nil{t.Fatal(err)};t.Cleanup(db.Close)
 if _,err=pg.Exec(ctx,db,"CREATE TABLE writers(id bigint primary key,name text,extra text); INSERT INTO writers VALUES(1,'Ada','ignored'); CREATE TABLE posts(id bigint primary key,title text,writer_id bigint,extra text); INSERT INTO posts VALUES(3,'By ',1,'ignored')");err!=nil{t.Fatal(err)}
 bus:=&listenerBus{}
 app:=NewFromDB(db)
 app.SetLoaders(NewDefaultLoaders(app,dataloader.DefaultConfig()))
 sink:=&genericFunctionTrace{}
 ctx=lux.WithDatabaseTraceSink(ctx,sink)
 app.EventBus=bus
 if err:=RegisterEvents(bus,app);err!=nil{t.Fatal(err)}
 if err:=bus.receive(ctx,InspectEvent{Key:3});err!=nil{t.Fatal(err)}
 if bus.label!="By Ada"{t.Fatalf("lost a field or its relation: %q",bus.label)}
 if len(sink.statements)!=2||!strings.Contains(sink.statements[0],"title")||!strings.Contains(sink.statements[0],"writer_id")||!strings.Contains(sink.statements[1],"name"){t.Fatal(sink.statements)}
 for _,sql:=range sink.statements{
  if strings.Contains(sql,"*")||strings.Contains(sql,"extra"){t.Fatal("listener fetched unused columns",sql)}
 }
}
`
