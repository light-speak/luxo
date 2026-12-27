package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestScopeBindingsKeepModuleOwnership(t *testing.T) {
	const root = "/work/origin/origin"
	file := parseFileWithName(t, `
type Box<T> { value: T }
model Operator @noTime @withAuth(stores: [id]) { id: Int @id }
model Account @noTime @withAuth(stores: [id]) {
 id: String @id
 scope mine = where(id: Box<String>(value: my.id).value)
}
api countAccounts @auth(subject: Account) @scope(mine)
`, root+"/reports/accounts.luxo")
	result := AnalyzeWithOptions([]*ast.File{file}, Options{ModuleIsolation: true, SourceRoot: root + "/"})
	expectNoErrors(t, result)
	if result.ModuleForFile(file.Name).Name != "reports" || result.ModuleForFile(root+"Extra/note.luxo").Name != "originExtra" {
		t.Fatal("source root did not respect directory boundaries")
	}
	scope := file.Models[1].Scopes[0]
	specialized := result.ScopeForAPI(scope, file.APIs[0])
	if specialized == scope {
		t.Fatal("project root replaced the subject-specific binding")
	}
	view, err := CompilationView(result)
	if err != nil {
		t.Fatal(err)
	}
	if view == result || view.ModuleForFile(file.Name).Name != "reports" {
		t.Fatal("compiled view lost the project root")
	}
	projected := view.Files[0]
	declaration := projected.Models[1].Scopes[0]
	bound := view.ScopeForAPI(declaration, projected.APIs[0])
	if bound == declaration || bound.Expr == specialized.Expr {
		t.Fatal("compiled view did not own its bound scope")
	}
	origins := view.ConcreteTypeOrigins()
	var box, claim bool
	ast.WalkExpr(bound.Expr, func(expr ast.Expr) {
		switch e := expr.(type) {
		case *ast.CallExpr:
			box = box || origins[e.GetTypeTag()] == "Box"
		case *ast.MemberExpr:
			claim = claim || e.Field == "id" && e.GetTypeTag() == "String"
		}
	})
	if !box || !claim {
		t.Fatal("projected predicate lost generic or subject types")
	}
	if got := newSourceRoot("/").module("/billing/receipt.luxo"); got.Name != "billing" {
		t.Fatalf("filesystem root lost the module directory: %+v", got)
	}
}

func TestScopeAuthSkipsUnusedIdentityTables(t *testing.T) {
	a := newAnalyzer()
	result := a.Analyze([]*ast.File{parseFileWithName(t, `
model Record @noTime {
 id: Int @id
 scope chosen = where(id > 0)
}
api countRecords(): Int @scope(chosen) { return Record.count() }
`, "origin/public.luxo")})
	expectNoErrors(t, result)
	if a.authIdentities != nil || result.scopeBindings() != nil {
		t.Fatal("a claim-free project allocated identity tables")
	}
}

func TestScopeAuthRequiresAnAuthenticatedCallerForCommonClaims(t *testing.T) {
	const declarations = `
model Article @noTime {
 id: Int @id
 owner: Int
 status: String
 scope mine = where(owner: my.id)
 scope visible = where(status: my.role)
}
`
	for _, entry := range []string{
		`api countArticles @scope(mine)`,
		`api byRole(): Int @scope(visible) { return Article.count() }`,
	} {
		expectError(t, analyze(t, declarations+entry), "my requires an authenticated API scope")
	}
	result := analyze(t, declarations+`api countArticles @auth @scope(mine, visible)`)
	expectNoErrors(t, result)
	if result.scopeBindings() != nil {
		t.Fatal("common identity fields must reuse the checked declaration")
	}
}

func TestScopeAuthBindsTheGeneratedHandlerSubject(t *testing.T) {
	const declarations = `
model Operator @noTime @withAuth(stores: [id]) { id: Int @id }
model Account @noTime @withAuth(stores: [id]) {
 id: String @id
 scope mine = where(id: my.id)
}
model Article @noTime @auth(subject: Account) {
 id: Int @id
 owner: String
 scope active = where(id > 0)
 scope mine = where(owner: my.id)
}
`
	result := analyze(t, declarations+`
api countAccounts @scope(mine)
api countArticles @scope(active) @scope(mine)
`)
	expectNoErrors(t, result)
	for i, api := range result.Files[0].APIs {
		scope := result.Files[0].Models[i+1].Scopes[i]
		if result.ScopeForAPI(scope, api) == scope {
			t.Fatalf("inferred handler %s lost its subject-specific claim", api.Name)
		}
	}
	expectError(t, analyze(t, declarations+`api countArticles @auth(subject: Operator) @scope(mine)`), "filter field 'owner' expects 'String', got 'Int'")
	expectError(t, analyze(t, declarations+`api manual(): Int @scope(mine) { return Article.count() }`), "my requires an authenticated API scope")
}

func TestScopeAuthReusesCommonStringClaimsWithoutADefault(t *testing.T) {
	result := analyze(t, `
model Reader @noTime @withAuth(stores: [id, tenant]) { id: String @id tenant: String }
model Editor @noTime @withAuth(stores: [id, tenant]) { id: String @id tenant: String }
model Item @noTime {
 id: Int @id
 owner: String
 tenant: String
 scope owned = where(owner: my.id, tenant: my.tenant)
}
api countItems @auth(subject: Reader) @scope(owned)
api countOthers(): Int @auth(subject: Editor) @scope(owned) { return Item.count() }
`)
	expectNoErrors(t, result)
	if result.scopeBindings() != nil {
		t.Fatal("a common String claim was specialized against the implicit Int fallback")
	}
	where := result.Files[0].Models[2].Scopes[0].Expr.(*ast.CallExpr)
	for _, argument := range where.Args {
		if argument.Value.GetTypeTag() != "String" {
			t.Fatalf("common claim was lowered as %q", argument.Value.GetTypeTag())
		}
	}
}

func TestScopeAuthResolvesEveryAuthenticatedScope(t *testing.T) {
	models := parseFileWithName(t, `
model Operator @noTime @withAuth(stores: [id]) { id: Int @id }
model Account @noTime @withAuth(stores: [id]) { id: String @id }
model Article @noTime @auth(subject: Account) {
 id: Int @id
 owner: String
 scope mine = where(owner: my.id)
 scope byRole = where(owner: my.role)
 scope authored = where(owner == my.id && owner != my.role)
 scope reviewed = where(owner: my.id)
}
`, "model.luxo")
	apis := parseFileWithName(t, `
api countArticles @scope(byRole, authored, mine, reviewed)
api byOwner(): Int @auth(subject: Account) @scope(reviewed) { return Article.count() }
`, "api.luxo")
	result := Analyze([]*ast.File{apis, models})
	expectNoErrors(t, result)
	if len(result.scopeBindings()) != 3 {
		t.Fatalf("expected three subject-specific scopes, got %d", len(result.scopeBindings()))
	}
	last := models.Models[2].Scopes[3]
	if result.ScopeForAPI(last, apis.APIs[0]) != result.ScopeForAPI(last, apis.APIs[1]) {
		t.Fatal("explicit and inherited subjects must share the same checked scope")
	}
}

func TestScopeWhereUsesDeclaringAPIAuthSubject(t *testing.T) {
	const declarations = `
model TextAccount @noTime @withAuth(stores: [id]) { id: String @id }
model NumberAccount @noTime @withAuth(stores: [id]) { id: Int @id }
model Record @noTime {
 id: Int @id
 owner: String
 scope exact = where(owner: my.id)
}
`
	allowed := analyze(t, declarations+`
api allowed(): Int @auth(subject: TextAccount) @scope(exact) { return Record.count() }
`)
	expectNoErrors(t, allowed)
	if len(allowed.scopeBindings()) != 1 {
		t.Fatal("scope claim types should be specialized only for the applied subject")
	}
	expectError(t, analyze(t, declarations+`
api denied(): Int @auth(subject: NumberAccount) @scope(exact) { return Record.count() }
`), "filter field 'owner' expects 'String', got 'Int'")
	expectError(t, analyze(t, declarations+`
api ambiguous(): Int @auth @scope(exact) { return Record.count() }
`), "ambiguous auth subject")
	expectError(t, analyze(t, declarations+`
api noAuthentication(): Int @scope(exact) { return Record.count() }
`), "my requires an authenticated API scope")
}

func TestScopeAuthBindingsAreSharedOnlyBySameSubject(t *testing.T) {
	apiFile := parseFileWithName(t, `
api byText(): Int @auth(subject: TextAccount) @scope(shared) { return Record.count() }
api byNumber(): Int @auth(subject: NumberAccount) @scope(shared) { return Record.count() }
api byTextAgain(): Int @auth(subject: TextAccount) @scope(shared) { return Record.count() }
api byRole(): Int @auth(subject: NumberAccount) @scope(commonRole) { return Record.count() }
`, "api.luxo")
	modelFile := parseFileWithName(t, `
model TextAccount @noTime @withAuth(stores: [id]) { id: String @id }
model NumberAccount @noTime @withAuth(stores: [id]) { id: Int @id }
model Record @noTime {
 id: Int @id
 owner: String
 scope shared = where(owner: "id:${my.id}")
 scope commonRole = where(owner: my.role)
}
`, "models.luxo")
	result := Analyze([]*ast.File{apiFile, modelFile})
	expectNoErrors(t, result)
	shared, common := modelFile.Models[2].Scopes[0], modelFile.Models[2].Scopes[1]
	text := result.ScopeForAPI(shared, apiFile.APIs[0])
	number := result.ScopeForAPI(shared, apiFile.APIs[1])
	if text != result.ScopeForAPI(shared, apiFile.APIs[2]) || text == number || text == shared || number == shared {
		t.Fatal("scope bindings must be cached per declaration and auth subject")
	}
	if resolved := result.ScopeForAPI(common, apiFile.APIs[3]); resolved != common {
		t.Fatal("a shared claim type should reuse its original scope declaration")
	}
	for _, fallback := range []*Result{nil, {}} {
		if fallback.ScopeForAPI(shared, apiFile.APIs[0]) != shared {
			t.Fatal("missing scope metadata must retain the source declaration")
		}
	}
	if result.ScopeForAPI(shared, nil) != shared || result.ScopeForAPI(shared, &ast.ApiDecl{}) != shared {
		t.Fatal("an API without auth metadata must retain the source declaration")
	}
	for _, sample := range []struct {
		scope *ast.ScopeDecl
		want  string
	}{{shared, ""}, {text, "String"}, {number, "Int"}} {
		var tag string
		ast.WalkExpr(sample.scope.Expr, func(expr ast.Expr) {
			if field, ok := expr.(*ast.MemberExpr); ok && field.Field == "id" {
				tag = field.GetTypeTag()
			}
		})
		if tag != sample.want {
			t.Errorf("my.id = %q, want %q", tag, sample.want)
		}
	}
}

func TestScopeAuthKeepsInvalidApplicationDiagnostics(t *testing.T) {
	const source = `
model TextAccount @noTime @withAuth(stores: [id]) { id: String @id }
model NumberAccount @noTime @withAuth(stores: [id]) { id: Int @id }
model Record @noTime {
 id: Int @id
 owner: String
 scope exact = where(owner: my.id)
 scope limited(min: Int) = where(id > min, owner: my.id)
}
api records(): Int @auth(subject: TextAccount) @scope(exact) { return Record.count() }
`
	for _, sample := range []struct {
		name string
		args []*ast.NamedArg
		want string
	}{
		{"no arguments", nil, "@scope requires at least one scope name"},
		{"missing argument", []*ast.NamedArg{nil}, "@scope expects positional scope names"},
		{"missing value", []*ast.NamedArg{{}}, "@scope expects positional scope names"},
		{"named without value", []*ast.NamedArg{{Name: "name"}}, "@scope expects positional scope names"},
		{"unbound name", []*ast.NamedArg{{Value: &ast.Ident{Name: "unknown"}}}, "scope 'unknown' not found"},
		{"parameterized scope", []*ast.NamedArg{{Value: &ast.Ident{Name: "limited"}}}, "declares parameters"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			file := parseFileWithName(t, source, "scope-auth.luxo")
			scope, _ := findAPIDirective(file.APIs[0].Directives, "scope")
			scope.Args = sample.args
			result := Analyze([]*ast.File{file})
			expectError(t, result, sample.want)
			if len(result.scopeBindings()) != 0 {
				t.Fatal("invalid scope arguments produced a specialized declaration")
			}
		})
	}
}

func TestScopeAuthRejectsUnresolvedCustomClaim(t *testing.T) {
	result := analyze(t, `
model Record @noTime {
 id: Int @id
 owner: String
 scope selected = where(owner: my.legacyClaim)
}
api records(): Int @auth @scope(selected) { return Record.count() }
`)
	expectError(t, result, "has no field 'legacyClaim'")
}

type foreignScopeAuthExpr struct{ ast.Expr }

func TestScopeAuthReportsFailedSpecializationClone(t *testing.T) {
	a := scopeAuthPass{Analyzer: newAnalyzer()}
	scope := &ast.ScopeDecl{Name: "selected", Expr: &foreignScopeAuthExpr{}}
	a.checkScopeClaimsForSubject(&ast.NamedArg{Value: &ast.Ident{Name: "selected"}}, scopeAuthSource{scope: scope}, nil, &ast.Directive{Name: "auth"})
	expectError(t, &Result{Errors: a.errors}, "cannot check scope \"selected\" for its auth subject: cannot clone unsupported AST expr implementation")
	if len(a.resolved) != 0 {
		t.Fatal("failed clone leaked a specialized scope")
	}
}

func TestCompilationViewProjectsScopeAuthByDeclaration(t *testing.T) {
	original := &ast.ScopeDecl{Name: "selected", Expr: &ast.Ident{Name: "where"}}
	omitted := &ast.ScopeDecl{Name: "selected", Expr: &ast.Ident{Name: "where"}}
	bound := &ast.ScopeDecl{Name: "selected", Expr: &ast.Ident{Name: "where"}}
	source := scopeAuthCompilationFixture(original, bound)
	source.scopeBindings()[scopeAuthKey{omitted, "TextAccount"}] = bound

	view, err := CompilationView(source)
	if err != nil {
		t.Fatal(err)
	}
	api := &ast.ApiDecl{Directives: []*ast.Directive{{Name: "auth", AuthSubject: "TextAccount"}}}
	cloned := view.Files[0].Models[0].Scopes[0]
	resolved := view.ScopeForAPI(cloned, api)
	if view.bindings == source.bindings || view.sourceRoot() != source.sourceRoot() {
		t.Fatal("projected scope bindings need independent storage with the same source root")
	}
	if len(view.scopeBindings()) != 1 || cloned == original || resolved == cloned || resolved == bound || resolved.Expr == bound.Expr {
		t.Fatal("compilation scope metadata was not independently projected with its declaration")
	}
	if source.ScopeForAPI(original, api) != bound {
		t.Fatal("compilation view modified the source metadata")
	}
}

func TestCompilationViewPropagatesScopeAuthErrors(t *testing.T) {
	original := &ast.ScopeDecl{Name: "selected", Expr: &ast.Ident{Name: "where"}}
	for _, sample := range []struct {
		name string
		expr ast.Expr
		want string
	}{
		{"clone", &foreignScopeAuthExpr{}, "cannot clone unsupported AST expr implementation"},
		{"lower", &ast.CallExpr{Func: &ast.Ident{Name: "where"}, TypeArgs: []*ast.TypeRef{
			{Name: "Broken", TypeArgs: []*ast.TypeRef{nil}},
		}}, "generic type argument requires a type reference"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := scopeAuthCompilationFixture(original, &ast.ScopeDecl{Name: "selected", Expr: sample.expr})
			view, err := CompilationView(source)
			if view != nil || err == nil || !strings.Contains(err.Error(), sample.want) {
				t.Fatalf("view = %v, error = %v, want %q", view, err, sample.want)
			}
		})
	}
}

func scopeAuthCompilationFixture(original, bound *ast.ScopeDecl) *Result {
	return &Result{
		Files: []*ast.File{{Name: "scope.luxo", Models: []*ast.ModelDecl{
			{Name: "Record", Scopes: []*ast.ScopeDecl{original}},
		}}},
		valueTypes: &valueTypeCompilation{},
		bindings:   newSourceBindings("/project/origin", map[scopeAuthKey]*ast.ScopeDecl{{original, "TextAccount"}: bound}),
	}
}
