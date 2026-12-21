package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// ─── helpers ────────────────────────────────────────────────────────────────

func TestDecimalArithmeticEffectClassification(t *testing.T) {
	for _, kind := range []string{"Int", "Decimal"} {
		for _, op := range []string{"+", "*"} {
			left, right := &ast.Ident{Name: "left"}, &ast.Ident{Name: "right"}
			left.SetTypeTag(kind)
			right.SetTypeTag(kind)
			value := &ast.BinaryExpr{Op: op, Left: left, Right: right}
			want := kind == "Decimal"
			if got := expressionMayHaveEffects(value); got != want {
				t.Errorf("%s %s: effects=%v, want %v", kind, op, got, want)
			}
		}
	}
}

func TestMemberEffectClassification(t *testing.T) {
	for _, sample := range []struct {
		name string
		expr ast.Expr
		want bool
	}{
		{"field", &ast.MemberExpr{Object: &ast.Ident{Name: "source"}, Field: "id"}, false},
		{"nestedField", &ast.MemberExpr{Object: &ast.MemberExpr{Object: &ast.Ident{Name: "source"}, Field: "owner"}, Field: "id"}, false},
		{"callReceiver", &ast.MemberExpr{Object: &ast.CallExpr{Func: &ast.Ident{Name: "read"}}, Field: "id"}, true},
		{"identity", &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "id"}, true},
		{"nullable", &ast.MemberExpr{Object: &ast.Ident{Name: "source"}, Field: "id", SafeCall: true}, true},
		{"log", &ast.MemberExpr{Object: &ast.Literal{Kind: token.String, Value: "hello"}, Field: "i"}, true},
		{"textProperty", &ast.MemberExpr{Object: &ast.Literal{Kind: token.String, Value: "hello"}, Field: "length"}, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if got := expressionMayHaveEffects(sample.expr); got != sample.want {
				t.Fatalf("effects=%v, want %v", got, sample.want)
			}
		})
	}
}

func TestGeneratedInheritedInferredParameter(t *testing.T) {
	runGeneratedFixture(t, `
model Base @noTime { id: Int @id }
model Item : Base @noTime { name: String }
api getItemById(key: Int): Item
`, `package generated
import("strings";"net/http/httptest";"testing";"github.com/light-speak/luxo/pkg/lux/api")
func TestInheritedParameter(t *testing.T) {
 router:=api.NewRouter()
 if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err:=RegisterHandlers(router,&App{});err!=nil{t.Fatal(err)}
 request:=httptest.NewRequest("POST","/luvia",strings.NewReader("{\"$api\":\"getItemById\",\"key\":\"bad\",\"$select\":\"id\"}"))
 request.Header.Set("Content-Type","application/json")
 response:=httptest.NewRecorder();router.ServeHTTP(response,request)
 if response.Code!=400 { t.Fatalf("status=%d body=%s",response.Code,response.Body.String()) }
}
`, StableIDs{APIs: map[string]int{"getItemById": 1}, ModelFields: map[string]map[string]int{
		"Base": {"id": 1}, "Item": {"id": 1, "name": 2},
	}})
}

func TestGeneratedUnusedAPIParametersRemainValidated(t *testing.T) {
	runGeneratedFixture(t, `
type Input { value: Int }
api ignore(value: Int): Int { return 42 }
api ignoreBytes(value: Bytes): Int { return 42 }
api ignoreInput(value: Input): Int { return 42 }
api ignoreList(value: [Int]): Int { return 42 }
api ignoreOptional(value: String? = null): Int { return 42 }
`, `package generated
import("bytes";"net/http/httptest";"testing";"github.com/light-speak/luxo/pkg/lux/api")

func TestUnusedInputValidation(t *testing.T){
 router:=api.NewRouter()
 if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err:=RegisterHandlers(router,&App{});err!=nil{t.Fatal(err)}
 for _,sample:=range []struct{body string;content string;status int}{
  {"{\"$api\":\"ignore\",\"value\":1}","application/json",200},
  {"{\"$api\":\"ignore\",\"value\":null}","application/json",400},
  {"{\"$api\":\"ignore\",\"value\":\"bad\"}","application/json",400},
  {"{\"$api\":\"ignore\"}","application/json",400},
  {string([]byte{1,0,1,2,0}),"application/x-luxo",200},
  {string([]byte{1,0,1,128}),"application/x-luxo",400},
  {"{\"$api\":\"ignoreBytes\",\"value\":\"AQ==\"}","application/json",200},
  {"{\"$api\":\"ignoreInput\",\"value\":{\"value\":1}}","application/json",200},
  {"{\"$api\":\"ignoreList\",\"value\":[1]}","application/json",200},
  {"{\"$api\":\"ignoreOptional\"}","application/json",200},
 }{
  request:=httptest.NewRequest("POST","/luvia",bytes.NewBufferString(sample.body));request.Header.Set("Content-Type",sample.content)
  if sample.content=="application/x-luxo"{request.Header.Set("X-Luxo-Mode","binary")}
  response:=httptest.NewRecorder();router.ServeHTTP(response,request)
  if response.Code!=sample.status{t.Fatalf("%q: status=%d body=%s",sample.body,response.Code,response.Body.String())}
 }
}
`, StableIDs{APIs: map[string]int{"ignore": 1, "ignoreBytes": 2, "ignoreInput": 3, "ignoreList": 4, "ignoreOptional": 5}, ModelFields: map[string]map[string]int{"Input": {"value": 1}}})
}

func newCompiler(models map[string]*ast.ModelDecl) *compiler {
	if models == nil {
		models = map[string]*ast.ModelDecl{}
	}
	var b strings.Builder
	return &compiler{
		generator:        defaultGenerator(),
		b:                &b,
		indent:           "\t\t",
		models:           models,
		api:              &ast.ApiDecl{Name: "test"},
		vars:             make(map[string]valType),
		paginationTotals: make(map[string]string),
	}
}

func TestCompilerWritesPaginatedInMemoryModelReturn(t *testing.T) {
	c := newCompiler(map[string]*ast.ModelDecl{"User": {Name: "User"}})
	c.api.ReturnType = &ast.TypeRef{Name: "User", IsList: true}
	c.paginate = true
	c.writeScalarReturn("users")
	out := compilerOut(c)
	for _, want := range []string{"_luxoResult1 := users", "int64(len(_luxoResult1))", "WriteColumnarUser", "req.PageSize"} {
		if !strings.Contains(out, want) {
			t.Fatalf("paginated model return missing %q:\n%s", want, out)
		}
	}
}

func TestLoadSelectionBoundaries(t *testing.T) {
	if _, ok := directLoadModel(&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Literal{}, Field: "load"}}); ok {
		t.Fatal("load call with a non-model receiver was accepted")
	}

	if projections := analyzeLoadProjections(nil, nil, nil); projections != nil {
		t.Fatal("nil block registered projections")
	}

	if validModelSelectionPath("Missing", []string{"id"}, nil) {
		t.Fatal("unknown model selection path was accepted")
	}
	if modelField(&ast.ModelDecl{}, "missing") != nil || modelField(nil, "id") != nil {
		t.Fatal("missing model field was resolved")
	}
	if selectionPathCovered([]string{"project", "name"}, [][]string{{"project"}}) {
		t.Fatal("shorter selection covered a nested path")
	}
}

func compilerOut(c *compiler) string {
	return c.b.String()
}

func TestCompilerDeclarationAndLiteralBoundaries(t *testing.T) {
	c := newCompiler(makeModels("User"))
	c.enums = map[string]bool{"Role": true}
	for _, name := range []string{"User", "Role", "Int", "", "lowercase"} {
		if c.isTypeDecl(name) {
			t.Fatalf("%q was classified as a type declaration", name)
		}
	}
	if !c.isTypeDecl("Snapshot") {
		t.Fatal("standalone type declaration was not recognized")
	}
	if got := c.dbPackage(); got != DriverPG.DriverPkg() {
		t.Fatalf("default database package = %q", got)
	}
	if got := c.compileTemplate(&ast.TemplateString{Parts: []ast.Expr{
		&ast.Literal{Kind: token.String, Value: "literal\ntext"},
	}}); got != `"literal\ntext"` {
		t.Fatalf("literal template = %q", got)
	}
	if isLogTarget(&ast.Ident{Name: "message"}) {
		t.Fatal("identifier was accepted as a literal log target")
	}
	if !isLogTarget(&ast.TemplateString{}) {
		t.Fatal("template was rejected as a log target")
	}
}

func TestCompileCompatibilityPaths(t *testing.T) {
	var body strings.Builder
	compileFnBody(&body, &ast.FnDecl{Name: "ping", Body: &ast.Block{}}, nil, nil)
	if !strings.Contains(body.String(), "return nil") {
		t.Fatalf("compiled function body = %q", body.String())
	}

	c := newCompiler(makeModels("User"))
	if _, ok := c.compileTransactionCall(&ast.CallExpr{
		Func: &ast.Ident{Name: "transaction"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "notLambda"}}},
	}); ok {
		t.Fatal("transaction with a non-lambda argument was accepted")
	}
	transaction, ok := c.compileTransactionCall(&ast.CallExpr{
		Func: &ast.Ident{Name: "transaction"},
		Args: []*ast.NamedArg{{Value: &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "1"}},
		}}}}},
	})
	if !ok || !strings.Contains(transaction, "app.Tx") {
		t.Fatalf("transaction = %q, %v", transaction, ok)
	}

	if _, ok := c.compileChannelClose(&ast.CallExpr{Func: &ast.MemberExpr{
		Object: &ast.MemberExpr{Object: &ast.Ident{Name: "object"}, Field: "channel"},
		Field:  "close",
	}}); ok {
		t.Fatal("close on a non-identifier receiver was accepted as a channel close")
	}
	if _, ok := c.compileModelCallChain(&ast.CallExpr{Func: &ast.MemberExpr{
		Object: &ast.Literal{Kind: token.Int, Value: "1"},
		Field:  "first",
	}}); ok {
		t.Fatal("call chain with a non-identifier root was accepted as a model chain")
	}

	c.generator = mustNewGenerator(t, GeneratorConfig{Driver: DriverPG})
	if got := c.dbPackage(); got != DriverPG.DriverPkg() {
		t.Fatalf("dbPackage = %q, want %q", got, DriverPG.DriverPkg())
	}
}

func makeModels(names ...string) map[string]*ast.ModelDecl {
	m := make(map[string]*ast.ModelDecl, len(names))
	for _, n := range names {
		m[n] = testModel(n, nil, nil)
	}
	return m
}

// ─── compileExpr — Ident ────────────────────────────────────────────────────

func TestCompileExprIdent(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Ident{Name: "userId"})
	if got != "userId" {
		t.Fatalf("want %q, got %q", "userId", got)
	}
}

func TestCompileAPIBodyTreatsLastExpressionAsReturn(t *testing.T) {
	var b strings.Builder
	value := &ast.Literal{Kind: token.String, Value: "hello"}
	value.SetTypeTag("String")
	api := &ast.ApiDecl{
		Name:       "greeting",
		ReturnType: &ast.TypeRef{Name: "String"},
		Body:       &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: value}}},
	}
	compileAPIBody(&b, api, nil, nil)
	out := b.String()
	if !strings.Contains(out, `codec.AppendString(req.Buf.B, "hello")`) || !strings.Contains(out, "return nil") {
		t.Fatalf("implicit return was not encoded:\n%s", out)
	}
}

func TestCompileQuestionCallsNativeResolverInNestedExpression(t *testing.T) {
	c := newCompiler(nil)
	c.nativeFunctions = map[string]bool{"loadCount": true}
	call := &ast.CallExpr{Func: &ast.Ident{Name: "loadCount"}}
	question := &ast.UnaryExpr{Op: "?", Value: call}
	expr := &ast.BinaryExpr{
		Left:  question,
		Op:    "+",
		Right: &ast.Literal{Kind: token.Int, Value: "1"},
	}

	got := c.compileExpr(expr)
	out := compilerOut(c)
	if got != "_result1 + 1" {
		t.Fatalf("nested Result expression = %q", got)
	}
	if !strings.Contains(out, "_result1, err := app.Resolver.LoadCount(ctx)") ||
		!strings.Contains(out, "if err != nil") {
		t.Fatalf("native Result call must be lowered with error propagation:\n%s", out)
	}
}

func TestServiceFunctionCallsNativeResultThroughResolver(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Functions: []*ast.FnDecl{
			{
				Name:       "loadCount",
				ReturnType: &ast.TypeRef{Name: "Result", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
				Directives: []*ast.Directive{{Name: "native"}},
			},
			{
				Name:       "heartbeat",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Directives: []*ast.Directive{{Name: "service"}},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.UnaryExpr{
					Op: "?", Value: &ast.CallExpr{Func: &ast.Ident{Name: "loadCount"}},
				}}}},
			},
		},
	}}}
	var body strings.Builder
	defaultGenerator().generateServiceFnHandlers(&body, result, nil, nil, collectFunctionDeclarations(result), nil)
	if !strings.Contains(body.String(), "app.Resolver.LoadCount(ctx)") {
		t.Fatalf("service function did not route native Result call through resolver:\n%s", body.String())
	}
}

// ─── compileExpr — Literal ──────────────────────────────────────────────────

func TestCompileLiteralString(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Literal{Kind: token.String, Value: "hello"})
	if got != `"hello"` {
		t.Fatalf("want %q, got %q", `"hello"`, got)
	}
}

func TestCompileLiteralTrue(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Literal{Kind: token.True, Value: "true"})
	if got != "true" {
		t.Fatalf("want 'true', got %q", got)
	}
}

func TestCompileLiteralFalse(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Literal{Kind: token.False, Value: "false"})
	if got != "false" {
		t.Fatalf("want 'false', got %q", got)
	}
}

func TestCompileLiteralNull(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Literal{Kind: token.Null, Value: "null"})
	if got != "nil" {
		t.Fatalf("want 'nil', got %q", got)
	}
}

func TestCompileLiteralInt(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Literal{Kind: token.Int, Value: "42"})
	if got != "42" {
		t.Fatalf("want '42', got %q", got)
	}
}

func TestCompileLiteralFloat(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.Literal{Kind: token.Float, Value: "3.14"})
	if got != "float64(3.14)" {
		t.Fatalf("want typed Float64 literal, got %q", got)
	}
}

// ─── compileExpr — MemberExpr ───────────────────────────────────────────────

func TestCompileMemberNormalField(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "user"},
		Field:  "name",
	}
	got := c.compileExpr(expr)
	if got != "user.Name" {
		t.Fatalf("want 'user.Name', got %q", got)
	}
}

func TestCompileMemberErrorPackage(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "error"},
		Field:  "notFound",
	}
	got := c.compileExpr(expr)
	if got != "errors.NotFound" {
		t.Fatalf("want 'errors.NotFound', got %q", got)
	}
}

func TestCompileMemberNestedObject(t *testing.T) {
	c := newCompiler(nil)
	inner := &ast.MemberExpr{
		Object: &ast.Ident{Name: "user"},
		Field:  "address",
	}
	outer := &ast.MemberExpr{
		Object: inner,
		Field:  "city",
	}
	got := c.compileExpr(outer)
	if got != "user.Address.City" {
		t.Fatalf("want 'user.Address.City', got %q", got)
	}
}

// ─── compileExpr — BinaryExpr ───────────────────────────────────────────────

func TestCompileBinaryEqual(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.BinaryExpr{
		Left:  &ast.Ident{Name: "a"},
		Op:    "==",
		Right: &ast.Ident{Name: "b"},
	}
	got := c.compileExpr(expr)
	if got != "a == b" {
		t.Fatalf("want 'a == b', got %q", got)
	}
}

func TestCompileBinaryAnd(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.BinaryExpr{
		Left:  &ast.Ident{Name: "x"},
		Op:    "&&",
		Right: &ast.Literal{Kind: token.True, Value: "true"},
	}
	got := c.compileExpr(expr)
	if got != "(x && true)" {
		t.Fatalf("want '(x && true)', got %q", got)
	}
}

// ─── compileExpr — UnaryExpr ────────────────────────────────────────────────

func TestCompileUnaryNot(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{Op: "!", Value: &ast.Ident{Name: "exists"}}
	got := c.compileExpr(expr)
	if got != "!exists" {
		t.Fatalf("want '!exists', got %q", got)
	}
}

func TestCompileUnaryNeg(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{Op: "-", Value: &ast.Literal{Kind: token.Int, Value: "1"}}
	got := c.compileExpr(expr)
	if got != "-1" {
		t.Fatalf("want '-1', got %q", got)
	}
}

func TestCompileUnaryThrowMemberError(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{
		Op: "throw",
		Value: &ast.MemberExpr{
			Object: &ast.Ident{Name: "error"},
			Field:  "notFound",
		},
	}
	got := c.compileExpr(expr)
	if got != "errors.NotFound" {
		t.Fatalf("want 'errors.NotFound', got %q", got)
	}
}

func TestCompileUnaryThrowCallExpr(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{
		Op: "throw",
		Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "DuplicateEmail"},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "email"}}},
		},
	}
	got := c.compileExpr(expr)
	if got != "NewDuplicateEmail(email)" {
		t.Fatalf("want 'NewDuplicateEmail(email)', got %q", got)
	}
}

func TestCompileUnaryThrowCallExprMultiArgs(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{
		Op: "throw",
		Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "MyError"},
			Args: []*ast.NamedArg{
				{Value: &ast.Ident{Name: "a"}},
				{Value: &ast.Ident{Name: "b"}},
			},
		},
	}
	got := c.compileExpr(expr)
	if got != "NewMyError(a, b)" {
		t.Fatalf("want 'NewMyError(a, b)', got %q", got)
	}
}

func TestCompileUnaryThrowNonIdentFunc(t *testing.T) {
	// throw with a non-ident func (member expr) falls through to compileExpr
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{
		Op: "throw",
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.Ident{Name: "pkg"},
				Field:  "NewError",
			},
			Args: nil,
		},
	}
	got := c.compileExpr(expr)
	// Should be a generic call compilation
	if !strings.Contains(got, "pkg") {
		t.Fatalf("expected pkg in output, got %q", got)
	}
}

func TestCompileUnaryThrowMemberNonError(t *testing.T) {
	// throw with a member expr that is not error.X
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{
		Op: "throw",
		Value: &ast.MemberExpr{
			Object: &ast.Ident{Name: "pkg"},
			Field:  "someErr",
		},
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, "pkg") {
		t.Fatalf("expected pkg in output, got %q", got)
	}
}

func TestCompileUnaryThrowIdent(t *testing.T) {
	// throw with a plain ident
	c := newCompiler(nil)
	expr := &ast.UnaryExpr{
		Op:    "throw",
		Value: &ast.Ident{Name: "someErr"},
	}
	got := c.compileExpr(expr)
	if got != "someErr" {
		t.Fatalf("want 'someErr', got %q", got)
	}
}

// ─── compileExpr — ElvisExpr (standalone) ───────────────────────────────────

func TestCompileElvisExprStandalone(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.ElvisExpr{
		TypeTagged: ast.TypeTagged{TypeTag: "String"},
		Left:       &ast.Ident{TypeTagged: ast.TypeTagged{TypeTag: "String", NullableTag: true}, Name: "x"},
		Right:      &ast.Ident{Name: "y"},
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, "!= nil") || !strings.Contains(got, "return y") || !strings.Contains(got, "return *") {
		t.Fatalf("expected a lazy nullable default, got %q", got)
	}
	if !strings.Contains(got, "x") {
		t.Fatalf("expected 'x' in output, got %q", got)
	}
}

// ─── compileExpr — unknown type ─────────────────────────────────────────────

func TestCompileYieldExpr(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.YieldExpr{
		Value: &ast.Ident{Name: "item"},
	})
	if got != "" {
		t.Fatalf("yield outside for-expr should return empty, got %q", got)
	}
	out := compilerOut(c)
	if !strings.Contains(out, "_yieldResult = item") {
		t.Fatalf("yield outside for-expr should assign _yieldResult, got:\n%s", out)
	}
	if !strings.Contains(out, "break") {
		t.Fatalf("yield outside for-expr should break, got:\n%s", out)
	}
}

func TestCompileYieldStatementDoesNotDiscardEmptyExpression(t *testing.T) {
	c := newCompiler(nil)
	c.inForExpr = true
	value := &ast.YieldExpr{Value: &ast.Ident{Name: "item"}}
	value.SetTypeTag("Int")
	c.compileExprStmt(&ast.ExprStmt{Expr: value})
	if out := strings.TrimSpace(compilerOut(c)); out != "return item" {
		t.Fatalf("yield statement must only emit its return, got %q", out)
	}
}

func TestCompileYieldExprInForExpr(t *testing.T) {
	c := newCompiler(nil)
	c.inForExpr = true
	got := c.compileExpr(&ast.YieldExpr{
		Value: &ast.Ident{Name: "item"},
	})
	if got != "" {
		t.Fatalf("yield in for-expr should return empty, got %q", got)
	}
	out := compilerOut(c)
	if !strings.Contains(out, "return item") {
		t.Fatalf("yield in for-expr should emit return, got:\n%s", out)
	}
}

// ─── compileExpr — CallExpr (generic) ───────────────────────────────────────

func TestCompileCallGeneric(t *testing.T) {
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.Ident{Name: "encrypt"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "password"}}},
	}
	got := c.compileExpr(call)
	if got != "encrypt(password)" {
		t.Fatalf("want 'encrypt(password)', got %q", got)
	}
}

func TestCompileCallGenericNamedArg(t *testing.T) {
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.Ident{Name: "fn"},
		Args: []*ast.NamedArg{{Name: "key", Value: &ast.Ident{Name: "val"}}},
	}
	got := c.compileExpr(call)
	// Go does not support named args — only value is emitted
	if got != "fn(val)" {
		t.Fatalf("want 'fn(val)', got %q", got)
	}
}

func TestCompileCallNoArgs(t *testing.T) {
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.Ident{Name: "doSomething"},
		Args: nil,
	}
	got := c.compileExpr(call)
	if got != "doSomething()" {
		t.Fatalf("want 'doSomething()', got %q", got)
	}
}

// ─── flattenChain ────────────────────────────────────────────────────────────

func TestFlattenChainSingleIdent(t *testing.T) {
	chain := flattenChain(&ast.Ident{Name: "User"})
	if len(chain) != 1 {
		t.Fatalf("want 1 link, got %d", len(chain))
	}
	if ident, ok := chain[0].expr.(*ast.Ident); !ok || ident.Name != "User" {
		t.Fatalf("want Ident 'User' at root, got %+v", chain[0])
	}
}

func TestFlattenChainMethodCall(t *testing.T) {
	// User.first()
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "User"},
			Field:  "first",
		},
		Args: nil,
	}
	chain := flattenChain(call)
	if len(chain) != 2 {
		t.Fatalf("want 2 links, got %d: %+v", len(chain), chain)
	}
	if ident, ok := chain[0].expr.(*ast.Ident); !ok || ident.Name != "User" {
		t.Fatalf("want root 'User', got %+v", chain[0])
	}
	if chain[1].method != "first" {
		t.Fatalf("want method 'first', got %q", chain[1].method)
	}
}

func TestFlattenChainNestedCalls(t *testing.T) {
	// User.where(...).first()
	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "User"},
			Field:  "where",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "cond"}}},
	}
	firstCall := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: whereCall,
			Field:  "first",
		},
		Args: nil,
	}
	chain := flattenChain(firstCall)
	if len(chain) != 3 {
		t.Fatalf("want 3 links, got %d", len(chain))
	}
	if chain[1].method != "where" {
		t.Fatalf("want 'where', got %q", chain[1].method)
	}
	if chain[2].method != "first" {
		t.Fatalf("want 'first', got %q", chain[2].method)
	}
}

func TestFlattenChainDirectCall(t *testing.T) {
	// encrypt(password) — non-member Func
	call := &ast.CallExpr{
		Func: &ast.Ident{Name: "encrypt"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "pw"}}},
	}
	chain := flattenChain(call)
	// direct call: one link with expr set
	if len(chain) != 1 {
		t.Fatalf("want 1 link, got %d", len(chain))
	}
}

func TestFlattenChainMemberExprNoCall(t *testing.T) {
	// obj.field (not a call)
	me := &ast.MemberExpr{
		Object: &ast.Ident{Name: "obj"},
		Field:  "field",
	}
	chain := flattenChain(me)
	if len(chain) != 2 {
		t.Fatalf("want 2 links, got %d", len(chain))
	}
	if chain[1].method != "field" {
		t.Fatalf("want method 'field', got %q", chain[1].method)
	}
}

// ─── isModelQuery ────────────────────────────────────────────────────────────

func TestIsModelQueryTrue(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	terminals := []string{"first", "all", "create", "exec", "find", "exists"}
	for _, term := range terminals {
		call := &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.Ident{Name: "User"},
				Field:  term,
			},
		}
		if !c.isModelQuery(call) {
			t.Errorf("isModelQuery should be true for terminal %q", term)
		}
	}
}

func TestIsModelQueryFalseNonModel(t *testing.T) {
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "NotAModel"},
			Field:  "first",
		},
	}
	if c.isModelQuery(call) {
		t.Fatal("isModelQuery should be false for non-model")
	}
}

func TestIsModelQueryFalseNonTerminal(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	// where is not a terminal; only the chain's last link matters
	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "User"},
			Field:  "where",
		},
	}
	if c.isModelQuery(whereCall) {
		t.Fatal("isModelQuery should be false when terminal is not a query finalizer")
	}
}

func TestIsModelQueryNonChainAllocations(t *testing.T) {
	c := newCompiler(makeModels("Node"))
	for _, sample := range []struct {
		name string
		expr ast.Expr
	}{
		{"variable", &ast.Ident{Name: "row"}},
		{"literal", &ast.Literal{Kind: token.Int, Value: "2"}},
		{"list", &ast.ListExpr{}},
		{"object", &ast.ObjectExpr{}},
		{"unary", &ast.UnaryExpr{Op: "!", Value: &ast.Literal{Kind: token.True, Value: "true"}}},
		{"absent", nil},
	} {
		t.Run(sample.name, func(t *testing.T) {
			matched := false
			allocations := testing.AllocsPerRun(100, func() {
				matched = c.isModelQuery(sample.expr)
			})
			if matched || allocations != 0 {
				t.Fatalf("non-chain query check allocated or matched: allocations=%g matched=%v", allocations, matched)
			}
		})
	}
}

func TestIsModelQueryFalseSingleLink(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	// Just an Ident, no chain
	if c.isModelQuery(&ast.Ident{Name: "User"}) {
		t.Fatal("isModelQuery should be false for single ident")
	}
}

// ─── compileModelChain — find ────────────────────────────────────────────────

func TestCompileModelChainFind(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "User"},
			Field:  "find",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, "app.User.Where(UserWhere.Id.Eq(id)).FirstRequired(ctx)") {
		t.Fatalf("unexpected output: %q", got)
	}
}

// ─── compileModelChain — first ───────────────────────────────────────────────

func TestCompileModelChainFirst(t *testing.T) {
	models := makeModels("Post")
	c := newCompiler(models)

	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "Post"},
			Field:  "where",
		},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
				Op:    "==",
				Right: &ast.Ident{Name: "postId"},
			},
		}},
	}
	firstCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "first"},
		Args: nil,
	}
	got := c.compileExpr(firstCall)
	if !strings.Contains(got, "app.Post.Where(PostWhere.Id.Eq(postId)).First(ctx)") {
		t.Fatalf("unexpected output: %q", got)
	}
}

// ─── compileModelChain — all ─────────────────────────────────────────────────

func TestCompileModelChainAll(t *testing.T) {
	models := makeModels("Post")
	c := newCompiler(models)

	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "Post"},
			Field:  "where",
		},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "status"},
				Op:    "==",
				Right: &ast.Ident{Name: "active"},
			},
		}},
	}
	allCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "all"},
		Args: nil,
	}
	got := c.compileExpr(allCall)
	if !strings.Contains(got, ".All(ctx)") {
		t.Fatalf("expected .All(ctx) in output, got %q", got)
	}
}

// ─── compileModelChain — exists ──────────────────────────────────────────────

func TestCompileModelChainExists(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
				Op:    "==",
				Right: &ast.Ident{Name: "email"},
			},
		}},
	}
	existsCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "exists"},
		Args: nil,
	}
	got := c.compileExpr(existsCall)
	if !strings.Contains(got, ".Exists(ctx)") {
		t.Fatalf("expected .Exists(ctx) in output, got %q", got)
	}
	if !strings.Contains(got, "UserWhere.Email.Eq(email)") {
		t.Fatalf("expected UserWhere.Email.Eq(email) in output, got %q", got)
	}
}

// ─── compileModelChain — create ──────────────────────────────────────────────

func TestCompileModelChainCreate(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	createCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "create"},
		Args: []*ast.NamedArg{
			{Name: "email", Value: &ast.Ident{Name: "email"}},
			{Name: "name", Value: &ast.Ident{Name: "name"}},
		},
	}
	got := c.compileExpr(createCall)
	if !strings.Contains(got, "app.User.Create()") {
		t.Fatalf("expected Create() in output, got %q", got)
	}
	if !strings.Contains(got, ".SetEmail(email)") {
		t.Fatalf("expected .SetEmail(email) in output, got %q", got)
	}
	if !strings.Contains(got, ".SetName(name)") {
		t.Fatalf("expected .SetName(name) in output, got %q", got)
	}
	if !strings.Contains(got, ".Exec(ctx)") {
		t.Fatalf("expected auto .Exec(ctx) in output, got %q", got)
	}
}

// ─── compileModelChain — create + exec explicit ──────────────────────────────

func TestCompileModelChainCreateExec(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	createCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "create"},
		Args: []*ast.NamedArg{
			{Name: "email", Value: &ast.Ident{Name: "email"}},
		},
	}
	execCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: createCall, Field: "exec"},
		Args: nil,
	}
	got := c.compileExpr(execCall)
	if !strings.Contains(got, ".Exec(ctx)") {
		t.Fatalf("expected .Exec(ctx) in output, got %q", got)
	}
}

// ─── compileModelChain — select ──────────────────────────────────────────────

func TestCompileModelChainSelect(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
				Op:    "==",
				Right: &ast.Ident{Name: "id"},
			},
		}},
	}
	selectCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "select"},
		Args: nil,
	}
	got := c.compileExpr(selectCall)
	if !strings.Contains(got, ".Select(selectUserSQLColumns(req.Select)...)") {
		t.Fatalf("expected select in output, got %q", got)
	}
}

// ─── compileModelChain — unknown method ──────────────────────────────────────

func TestCompileModelChainUnknownMethod(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "paginate"},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "10"}}},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, ".Paginate(") {
		t.Fatalf("expected .Paginate( in output, got %q", got)
	}
}

func TestCompileModelChainOrderBy(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	// User.where(...).orderBy(name.desc).all()
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{
					Object: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
						Args: []*ast.NamedArg{},
					},
					Field: "orderBy",
				},
				Args: []*ast.NamedArg{{Value: &ast.MemberExpr{Object: &ast.Ident{Name: "name"}, Field: "desc"}}},
			},
			Field: "all",
		},
		Args: []*ast.NamedArg{},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, `.OrderBy("\"name\" DESC")`) {
		t.Fatalf("expected OrderBy with DESC, got %q", got)
	}
	if !strings.Contains(got, ".All(ctx)") {
		t.Fatalf("expected .All(ctx), got %q", got)
	}
}

func TestCompileModelChainLimitOffset(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{
					Object: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
						Args: []*ast.NamedArg{},
					},
					Field: "limit",
				},
				Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "10"}}},
			},
			Field: "offset",
		},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "20"}}},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, ".Limit(10)") {
		t.Fatalf("expected .Limit(10), got %q", got)
	}
	if !strings.Contains(got, ".Offset(20)") {
		t.Fatalf("expected .Offset(20), got %q", got)
	}
}

// ─── compileWhereArg ─────────────────────────────────────────────────────────

func TestCompileWhereEnumValues(t *testing.T) {
	for _, tagged := range []bool{false, true} {
		c := newCompiler(nil)
		c.enums = map[string]bool{"State": true}
		c.vars["state"] = valType{name: "State"}
		value := &ast.Ident{Name: "state"}
		if tagged {
			value.SetTypeTag("State")
		}
		condition := &ast.BinaryExpr{Left: &ast.Ident{Name: "state"}, Op: "!=", Right: value}
		if got := c.compileWhereArg("Order", condition); got != "OrderWhere.State.Neq(string(state))" {
			t.Fatalf("tagged=%v: %s", tagged, got)
		}
		var out strings.Builder
		c.compileWhereChain(&out, "Order", []*ast.NamedArg{{Name: "state", Value: value}}, true)
		if got := out.String(); got != "app.Order.Where(OrderWhere.State.Eq(string(state)))" {
			t.Fatalf("tagged=%v named: %s", tagged, got)
		}
	}
	c := newCompiler(nil)
	c.enums = map[string]bool{"State": true}
	condition := &ast.BinaryExpr{
		Left: &ast.Ident{Name: "state"}, Op: "==",
		Right: &ast.MemberExpr{Object: &ast.Ident{Name: "State"}, Field: "OPEN"},
	}
	if got := c.compileWhereArg("Order", condition); got != "OrderWhere.State.Eq(string(StateOPEN))" {
		t.Fatalf("untagged enum literal: %s", got)
	}
}

func TestCompileWhereArgItField(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
		Op:    "==",
		Right: &ast.Ident{Name: "email"},
	}
	got := c.compileWhereArg("User", bin)
	if got != "UserWhere.Email.Eq(email)" {
		t.Fatalf("want 'UserWhere.Email.Eq(email)', got %q", got)
	}
}

func TestCompileWhereArgIdentField(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	bin := &ast.BinaryExpr{
		Left:  &ast.Ident{Name: "email"},
		Op:    "==",
		Right: &ast.Ident{Name: "email"},
	}
	got := c.compileWhereArg("User", bin)
	if got != "UserWhere.Email.Eq(email)" {
		t.Fatalf("want 'UserWhere.Email.Eq(email)', got %q", got)
	}
}

func TestCompileWhereArgNotEqual(t *testing.T) {
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "role"},
		Op:    "!=",
		Right: &ast.Ident{Name: "admin"},
	}
	got := c.compileWhereArg("User", bin)
	if !strings.Contains(got, "Neq") {
		t.Fatalf("want Neq in output, got %q", got)
	}
}

func TestCompileWhereArgGt(t *testing.T) {
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "age"},
		Op:    ">",
		Right: &ast.Literal{Kind: token.Int, Value: "18"},
	}
	got := c.compileWhereArg("User", bin)
	if !strings.Contains(got, "Gt") {
		t.Fatalf("want Gt in output, got %q", got)
	}
}

func TestCompileWhereArgGte(t *testing.T) {
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "age"},
		Op:    ">=",
		Right: &ast.Literal{Kind: token.Int, Value: "18"},
	}
	got := c.compileWhereArg("User", bin)
	if !strings.Contains(got, "Gte") {
		t.Fatalf("want Gte in output, got %q", got)
	}
}

func TestCompileWhereArgLt(t *testing.T) {
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "score"},
		Op:    "<",
		Right: &ast.Literal{Kind: token.Int, Value: "100"},
	}
	got := c.compileWhereArg("User", bin)
	if !strings.Contains(got, "Lt") {
		t.Fatalf("want Lt in output, got %q", got)
	}
}

func TestCompileWhereArgLte(t *testing.T) {
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "score"},
		Op:    "<=",
		Right: &ast.Literal{Kind: token.Int, Value: "100"},
	}
	got := c.compileWhereArg("User", bin)
	if !strings.Contains(got, "Lte") {
		t.Fatalf("want Lte in output, got %q", got)
	}
}

func TestCompileWhereArgIn(t *testing.T) {
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "x"},
		Op:    "in",
		Right: &ast.Ident{Name: "vals"},
	}
	got := c.compileWhereArg("User", bin)
	if got != "UserWhere.X.In(vals...)" {
		t.Fatalf("expected typed membership, got %q", got)
	}
}

func TestCompileWhereArgUnknownOp(t *testing.T) {
	c := newCompiler(nil)
	expression := &ast.BinaryExpr{Left: &ast.Ident{Name: "x"}, Op: "unregistered", Right: &ast.Ident{Name: "value"}}
	if got := c.compileWhereArg("User", expression); got != "x unregistered value" {
		t.Fatalf("unknown source-fragment operator changed: %s", got)
	}
}

func TestCompileWhereArgNonBinary(t *testing.T) {
	c := newCompiler(nil)
	// Not a BinaryExpr — falls through to compileExpr
	got := c.compileWhereArg("User", &ast.Ident{Name: "someIdent"})
	if got != "someIdent" {
		t.Fatalf("want 'someIdent', got %q", got)
	}
}

func TestCompileWhereArgMemberNonIt(t *testing.T) {
	// Left is MemberExpr but object is not "it" — field is empty, so uses empty field name
	// This exercises the path where member.Object.Name != "it", field stays "", then
	// the ident check also fails (not an ast.Ident), so we fall into the op switch with field="".
	c := newCompiler(nil)
	bin := &ast.BinaryExpr{
		Left: &ast.MemberExpr{
			Object: &ast.Ident{Name: "other"},
			Field:  "email",
		},
		Op:    "==",
		Right: &ast.Ident{Name: "email"},
	}
	// Field stays "" → produces UserWhere..Eq(email) — not a fallback to compileExpr,
	// but the Eq branch is still taken with empty field name.
	got := c.compileWhereArg("User", bin)
	if !strings.Contains(got, "UserWhere.") {
		t.Fatalf("expected 'UserWhere.' in output, got %q", got)
	}
	if !strings.Contains(got, "Eq(email)") {
		t.Fatalf("expected 'Eq(email)' in output, got %q", got)
	}
}

// ─── compileWhereArg — method calls (contains/startsWith/endsWith) ───────────

func TestCompileFindReadVariants(t *testing.T) {
	model := testModel("Probe", nil, []*ast.FieldDecl{testField("id", "Int", directive("id"))})
	for _, sample := range []struct {
		method string
		args   []*ast.NamedArg
		want   string
	}{
		{"find", []*ast.NamedArg{{Value: &ast.Ident{Name: "key"}}}, "app.Probe.Where(ProbeWhere.Id.Eq(key)).FirstRequired(ctx)"},
		{"find", []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "key"}}}, "app.Probe.Where(ProbeWhere.Id.Eq(key)).FirstRequired(ctx)"},
		{"findMany", nil, "app.Probe.Where().All(ctx)"},
		{"findFirst", nil, "app.Probe.Where().First(ctx)"},
	} {
		t.Run(sample.method+sample.want, func(t *testing.T) {
			compiler := newCompiler(map[string]*ast.ModelDecl{"Probe": model})
			got := compiler.compileModelChain("Probe", []chainLink{{method: sample.method, args: sample.args}})
			if got != sample.want {
				t.Fatalf("got %s; want %s", got, sample.want)
			}
		})
	}
}

func TestFunctionFindNormalization(t *testing.T) {
	for _, sample := range []struct {
		name string
		args []*ast.NamedArg
		want bool
	}{
		{"find", []*ast.NamedArg{{Value: &ast.Ident{Name: "Probe"}}}, true},
		{"findMany", []*ast.NamedArg{{Value: &ast.Ident{Name: "Probe"}}}, true},
		{"findFirst", []*ast.NamedArg{{Value: &ast.Ident{Name: "Probe"}}}, true},
		{"find", nil, false},
		{"find", []*ast.NamedArg{{Name: "model", Value: &ast.Ident{Name: "Probe"}}}, false},
		{"find", []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "Probe"}}}, false},
		{"helper", []*ast.NamedArg{{Value: &ast.Ident{Name: "Probe"}}}, false},
	} {
		call := &ast.CallExpr{Func: &ast.Ident{Name: sample.name}, Args: sample.args}
		model, method := functionFindModel(call)
		if (model != nil) != sample.want || sample.want && (model.Name != "Probe" || method != sample.name) {
			t.Fatalf("%s: model=%v method=%s", sample.name, model, method)
		}
	}
}

func TestCompileWhereArgContainsWithSearch(t *testing.T) {
	// Model with @search on title field
	models := map[string]*ast.ModelDecl{
		"Post": testModel("Post", nil, []*ast.FieldDecl{
			testField("id", "Int", directive("serial")),
			testField("title", "String", directive("search")),
		}),
	}
	c := newCompiler(models)

	// it.title.contains(keyword) → PostWhere.Title.Match(keyword) because @search
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "title"},
			Field:  "contains",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "keyword"}}},
	}
	got := c.compileWhereArg("Post", call)
	if got != "PostWhere.Title.Match(keyword)" {
		t.Fatalf("want PostWhere.Title.Match(keyword), got %q", got)
	}
}

func TestCompileWhereArgContainsWithoutSearch(t *testing.T) {
	// Model without @search on name field
	models := map[string]*ast.ModelDecl{
		"User": testModel("User", nil, []*ast.FieldDecl{
			testField("id", "Int", directive("serial")),
			testField("name", "String"),
		}),
	}
	c := newCompiler(models)

	// it.name.contains(query) → UserWhere.Name.Like("%" + lux.EscapeLike(query) + "%")
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "name"},
			Field:  "contains",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "query"}}},
	}
	got := c.compileWhereArg("User", call)
	if !strings.Contains(got, "UserWhere.Name.Like") {
		t.Fatalf("expected Like condition, got %q", got)
	}
	if !strings.Contains(got, "EscapeLike") {
		t.Fatalf("expected EscapeLike in output, got %q", got)
	}
	// Verify single % (not %%) in the generated Go code
	want := `UserWhere.Name.Like("%" + lux.EscapeLike(query) + "%")`
	if got != want {
		t.Fatalf("LIKE pattern wrong:\n  got  %q\n  want %q", got, want)
	}
}

func TestCompileWhereArgStartsWith(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": testModel("User", nil, []*ast.FieldDecl{
			testField("email", "String"),
		}),
	}
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
			Field:  "startsWith",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "prefix"}}},
	}
	got := c.compileWhereArg("User", call)
	if !strings.Contains(got, "UserWhere.Email.Like") {
		t.Fatalf("expected Like condition, got %q", got)
	}
	if !strings.Contains(got, "EscapeLike(prefix)") {
		t.Fatalf("expected EscapeLike(prefix), got %q", got)
	}
}

func TestCompileWhereArgEndsWith(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": testModel("User", nil, []*ast.FieldDecl{
			testField("email", "String"),
		}),
	}
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
			Field:  "endsWith",
		},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "@gmail.com"}}},
	}
	got := c.compileWhereArg("User", call)
	if !strings.Contains(got, "UserWhere.Email.Like") {
		t.Fatalf("expected Like condition, got %q", got)
	}
}

func TestCompileWhereMethodCallNonMember(t *testing.T) {
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.Ident{Name: "predicate"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "value"}}},
	}
	if got := c.compileWhereMethodCall("User", call, "it"); got != "" {
		t.Fatalf("ordinary function must not become a column method: %q", got)
	}
}

func TestCompileWhereArgMethodCallNotIt(t *testing.T) {
	// Object is not "it" — should not match, falls through to compileExpr
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "other"}, Field: "title"},
			Field:  "contains",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "x"}}},
	}
	got := c.compileWhereArg("User", call)
	// Falls through to compileExpr — should not contain "Where"
	if strings.Contains(got, "Where") {
		t.Fatalf("should not produce Where condition: %q", got)
	}
}

func TestCompileWhereArgMethodCallNoArgs(t *testing.T) {
	// No args to .contains() — should not match
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "title"},
			Field:  "contains",
		},
		Args: nil,
	}
	got := c.compileWhereArg("User", call)
	if strings.Contains(got, "Where") {
		t.Fatalf("should not produce Where condition for no-arg call: %q", got)
	}
}

func TestCompileWhereArgMethodCallUnknownMethod(t *testing.T) {
	// Unknown method — should not match
	c := newCompiler(nil)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "title"},
			Field:  "uppercase",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "x"}}},
	}
	got := c.compileWhereArg("User", call)
	if strings.Contains(got, "Where") {
		t.Fatalf("should not produce Where condition for unknown method: %q", got)
	}
}

func TestFieldHasSearch_Found(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Post": testModel("Post", nil, []*ast.FieldDecl{
			testField("title", "String", directive("search")),
		}),
	}
	c := newCompiler(models)
	if !c.fieldHasSearch("Post", "title") {
		t.Fatal("expected fieldHasSearch to return true for @search field")
	}
}

func TestFieldHasSearch_NotFound(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Post": testModel("Post", nil, []*ast.FieldDecl{
			testField("title", "String"),
		}),
	}
	c := newCompiler(models)
	if c.fieldHasSearch("Post", "title") {
		t.Fatal("expected fieldHasSearch to return false without @search")
	}
}

func TestFieldHasSearch_UnknownModel(t *testing.T) {
	c := newCompiler(nil)
	if c.fieldHasSearch("NonExistent", "title") {
		t.Fatal("expected false for unknown model")
	}
}

func TestFieldHasSearch_UnknownField(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Post": testModel("Post", nil, []*ast.FieldDecl{
			testField("title", "String", directive("search")),
		}),
	}
	c := newCompiler(models)
	if c.fieldHasSearch("Post", "nonexistent") {
		t.Fatal("expected false for unknown field")
	}
}

// ─── compileStmt — ValStmt ───────────────────────────────────────────────────

func TestCompileStmtValNonModel(t *testing.T) {
	c := newCompiler(nil)
	stmt := &ast.ValStmt{
		Name:  "x",
		Value: &ast.Literal{Kind: token.Int, Value: "42"},
	}
	c.compileStmt(stmt)
	out := compilerOut(c)
	if !strings.Contains(out, "x := int64(42)") {
		t.Fatalf("expected 'x := int64(42)', got %q", out)
	}
}

func TestCompileStmtValModelQuery(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "first"},
		Args: nil,
	}
	stmt := &ast.ValStmt{Name: "user", Value: call}
	c.compileStmt(stmt)
	out := compilerOut(c)
	if !strings.Contains(out, "user, err :=") {
		t.Fatalf("expected 'user, err :=', got %q", out)
	}
	if !strings.Contains(out, "if err != nil") {
		t.Fatalf("expected error check, got %q", out)
	}
}

// ─── compileStmt — ReturnStmt ────────────────────────────────────────────────

func TestCompileStmtReturnNil(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ReturnStmt{Value: nil})
	out := compilerOut(c)
	if !strings.Contains(out, "return nil") {
		t.Fatalf("expected 'return nil', got %q", out)
	}
}

func TestCompileStmtReturnScalar(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "count"}})
	out := compilerOut(c)
	if !strings.Contains(out, "unsupported return type") {
		t.Fatalf("expected unsupported for scalar, got %q", out)
	}
}

func TestCompileStmtReturnModelVar(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	c.vars = make(map[string]valType)

	// First compile the val statement to register the variable type
	valStmt := &ast.ValStmt{
		Name: "user",
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.Ident{Name: "User"},
						Field:  "where",
					},
					Args: []*ast.NamedArg{},
				},
				Field: "first",
			},
			Args: []*ast.NamedArg{},
		},
	}
	c.compileStmt(valStmt)

	// Reset output, then compile return
	c.b.Reset()
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "user"}})
	out := compilerOut(c)
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("expected WriteLuxo for model var, got %q", out)
	}
}

func TestCompileStmtReturnModelList(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	c.vars = make(map[string]valType)

	// val users = User.where(...).all() → list type
	valStmt := &ast.ValStmt{
		Name: "users",
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.Ident{Name: "User"},
						Field:  "where",
					},
					Args: []*ast.NamedArg{},
				},
				Field: "all",
			},
			Args: []*ast.NamedArg{},
		},
	}
	c.compileStmt(valStmt)

	c.b.Reset()
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "users"}})
	out := compilerOut(c)
	if !strings.Contains(out, "WriteColumnar") {
		t.Fatalf("expected WriteColumnar for list var, got %q", out)
	}
}

func TestCompileStmtReturnWithAPIReturnType(t *testing.T) {
	c := newCompiler(nil)
	c.vars = make(map[string]valType)
	c.api = &ast.ApiDecl{
		Name:       "countUsers",
		ReturnType: &ast.TypeRef{Name: "Int"},
	}
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "count"}})
	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, count)") {
		t.Fatalf("expected AppendSvarint for Int return type, got %q", out)
	}
}

func TestCompileStmtReturnBooleanType(t *testing.T) {
	c := newCompiler(nil)
	c.vars = make(map[string]valType)
	c.api = &ast.ApiDecl{
		Name:       "existsUser",
		ReturnType: &ast.TypeRef{Name: "Boolean"},
	}
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "exists"}})
	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendBool(req.Buf.B, exists)") {
		t.Fatalf("expected AppendBool for Boolean return type, got %q", out)
	}
}

func TestCompileStmtReturnDirectQuery(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	c.vars = make(map[string]valType)

	// return User.where(...).all() — direct query, list type
	retExpr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{
					Object: &ast.Ident{Name: "User"},
					Field:  "where",
				},
				Args: []*ast.NamedArg{},
			},
			Field: "all",
		},
		Args: []*ast.NamedArg{},
	}
	c.compileStmt(&ast.ReturnStmt{Value: retExpr})
	out := compilerOut(c)
	if !strings.Contains(out, "WriteColumnar") {
		t.Fatalf("expected WriteColumnar for direct .all() return, got %q", out)
	}
}

// ─── compileStmt — ThrowStmt ─────────────────────────────────────────────────

func TestCompileStmtThrow(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ThrowStmt{
		Error: &ast.MemberExpr{
			Object: &ast.Ident{Name: "error"},
			Field:  "notFound",
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "return errors.NotFound") {
		t.Fatalf("expected 'return errors.NotFound', got %q", out)
	}
}

// ─── compileStmt — IfStmt ────────────────────────────────────────────────────

func TestCompileStmtIf(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.IfStmt{
		Condition: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "x"},
			Op:    "==",
			Right: &ast.Literal{Kind: token.Null, Value: "null"},
		},
		Then: &ast.Block{
			Stmts: []ast.Stmt{
				&ast.ReturnStmt{Value: nil},
			},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if x == nil {") {
		t.Fatalf("expected null→nil replacement in if, got %q", out)
	}
	if !strings.Contains(out, "return nil") {
		t.Fatalf("expected body in if, got %q", out)
	}
}

func TestCompileStmtIfCondWithNullPrefix(t *testing.T) {
	// cover "null " → "nil " branch (null on left side of binary)
	c := newCompiler(nil)
	c.compileStmt(&ast.IfStmt{
		Condition: &ast.BinaryExpr{
			Left:  &ast.Literal{Kind: token.Null, Value: "null"},
			Op:    "==",
			Right: &ast.Ident{Name: "x"},
		},
		Then: &ast.Block{Stmts: nil},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "nil ==") {
		t.Fatalf("expected 'nil ==' in output, got %q", out)
	}
}

// ─── compileStmt — ExprStmt ──────────────────────────────────────────────────

func TestCompileStmtExprStmt(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.CallExpr{
			Func: &ast.Ident{Name: "doWork"},
			Args: nil,
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "doWork()") {
		t.Fatalf("expected 'doWork()', got %q", out)
	}
}

// ─── compileStmt — EmitStmt ──────────────────────────────────────────────────

func TestCompileStmtEmit(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.EmitStmt{
		EventName: "UserCreated",
		Args:      []*ast.NamedArg{{Name: "user", Value: &ast.Ident{Name: "currentUser"}}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "EmitUserCreated") {
		t.Fatalf("expected EmitUserCreated, got %q", out)
	}
	if !strings.Contains(out, "UserCreatedEvent{") {
		t.Fatalf("expected UserCreatedEvent{, got %q", out)
	}
	if !strings.Contains(out, "User: currentUser") {
		t.Fatalf("expected 'User: currentUser', got %q", out)
	}
	if !strings.Contains(out, "return err") {
		t.Fatalf("expected error check in emit, got %q", out)
	}
}

func TestCompileStmtEmitCrossModule(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		EventModule: map[string]string{"ProjectDeleted": "common"},
		ModulePath:  "github.com/test/service",
	}})

	c := newCompiler(nil)
	c.generator = generator
	// Set api.Pos.File to simulate a module file path
	c.api = &ast.ApiDecl{
		Name: "purgeData",
		Pos:  token.Position{File: "origin/monitoring/trace.luxo"},
	}
	c.compileStmt(&ast.EmitStmt{
		EventName: "ProjectDeleted",
		Args:      []*ast.NamedArg{{Name: "projectId", Value: &ast.Ident{Name: "pid"}}},
	})
	out := compilerOut(c)

	// Cross-module emit should have prefix
	if !strings.Contains(out, "common_luxo.EmitProjectDeleted") {
		t.Fatalf("expected cross-module prefix, got:\n%s", out)
	}
	if !strings.Contains(out, "common_luxo.ProjectDeletedEvent{") {
		t.Fatalf("expected cross-module event type, got:\n%s", out)
	}
}

func TestCompileStmtEmitSameModule(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		EventModule: map[string]string{"TraceIngested": "monitoring"},
		ModulePath:  "github.com/test/service",
	}})

	c := newCompiler(nil)
	c.generator = generator
	c.api = &ast.ApiDecl{
		Name: "ingest",
		Pos:  token.Position{File: "origin/monitoring/trace.luxo"},
	}
	c.compileStmt(&ast.EmitStmt{
		EventName: "TraceIngested",
	})
	out := compilerOut(c)

	// Same-module emit should NOT have prefix
	if strings.Contains(out, "monitoring_luxo.") {
		t.Fatalf("same-module should not have prefix, got:\n%s", out)
	}
	if !strings.Contains(out, "EmitTraceIngested") {
		t.Fatalf("expected EmitTraceIngested, got:\n%s", out)
	}
}

func TestCompileStmtEmitNoArgs(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.EmitStmt{
		EventName: "Ping",
		Args:      nil,
	})
	out := compilerOut(c)
	if !strings.Contains(out, "EmitPing") {
		t.Fatalf("expected EmitPing, got %q", out)
	}
}

// ─── compileStmt — unknown (default) ─────────────────────────────────────────

func TestCompileStmtUnknown(t *testing.T) {
	c := newCompiler(nil)
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic on unhandled statement type")
		}
		if failure, ok := r.(*InternalCompilerError); !ok || !strings.Contains(failure.Error(), "unhandled statement type") {
			t.Fatalf("expected unhandled statement panic, got %v", r)
		}
	}()
	// OnDecl is not a statement → hits default → panics (compiler bug guard)
	c.compileStmt(&ast.OnDecl{})
}

// ─── compileElvisGuard ───────────────────────────────────────────────────────

func TestCompileElvisGuardPointerNilCheck(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left:  &ast.Ident{Name: "user"},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.Ident{Name: "errNotFound"}},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if user == nil {") {
		t.Fatalf("expected 'if user == nil {', got %q", out)
	}
	if !strings.Contains(out, "return errNotFound") {
		t.Fatalf("expected 'return errNotFound', got %q", out)
	}
}

func TestCompileElvisGuardUnaryNot(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left:  &ast.UnaryExpr{Op: "!", Value: &ast.Ident{Name: "exists"}},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.Ident{Name: "errDuplicate"}},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if exists {") {
		t.Fatalf("expected 'if exists {', got %q", out)
	}
	if !strings.Contains(out, "return errDuplicate") {
		t.Fatalf("expected 'return errDuplicate', got %q", out)
	}
}

// ─── compileAPIBody ───────────────────────────────────────────────────────────

func TestCompileAPIBodyMinimal(t *testing.T) {
	api := &ast.ApiDecl{
		Name:   "ping",
		Params: nil,
		Body: &ast.Block{
			Stmts: []ast.Stmt{
				&ast.ReturnStmt{Value: nil},
			},
		},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, "func handlePing(app *App) api.HandlerFunc {") {
		t.Fatalf("expected handlePing func signature, got %q", out)
	}
	if !strings.Contains(out, "return func(ctx context.Context, req *api.Request) error {") {
		t.Fatalf("expected inner func signature, got %q", out)
	}
	if !strings.Contains(out, "return nil") {
		t.Fatalf("expected 'return nil', got %q", out)
	}
}

func TestCompileAPIBodyWithPrimitiveParam(t *testing.T) {
	api := &ast.ApiDecl{
		Name: "getUser",
		Params: []*ast.ParamDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		},
		Body: &ast.Block{Stmts: nil},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, `req.ParamInt("id")`) {
		t.Fatalf("expected ParamInt call, got %q", out)
	}
	if !strings.Contains(out, "if err != nil") {
		t.Fatalf("expected error check, got %q", out)
	}
}

func TestCompileAPIBodyWithCustomTypeParam(t *testing.T) {
	api := &ast.ApiDecl{
		Name: "createPost",
		Params: []*ast.ParamDecl{
			{Name: "input", Type: &ast.TypeRef{Name: "PostInput"}},
		},
		Body: &ast.Block{Stmts: nil},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, "var input PostInput") {
		t.Fatalf("expected 'var input PostInput', got %q", out)
	}
	if strings.Contains(out, "req.ParamJSON") || strings.Contains(out, "req.BinaryMode") {
		t.Fatalf("structured decoder still has a transport-specific fallback: %q", out)
	}
	for _, want := range []string{
		`req.ParamMessage("input", false, false)`,
		"input.ReadLuxoInput(_inputDecoder)",
		"_inputDecoder.Finish()",
		`api.InvalidParam("input", err)`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected native structured decode %q, got %q", want, out)
		}
	}
}

func TestCompileAPIBodyWithCustomTypeListParam(t *testing.T) {
	api := &ast.ApiDecl{
		Name: "createPosts",
		Params: []*ast.ParamDecl{
			{Name: "inputs", Type: &ast.TypeRef{Name: "PostInput", IsList: true}},
		},
		Body: &ast.Block{},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()
	for _, want := range []string{
		`req.ParamMessageArray("inputs", false, false)`,
		"inputs = make([]PostInput, len(_inputsMessages))",
		"inputs[_index].ReadLuxoInput(_inputsDecoder)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected native structured list decode %q, got %q", want, out)
		}
	}
}

func TestCompileAPIBodyWithStringParam(t *testing.T) {
	api := &ast.ApiDecl{
		Name: "search",
		Params: []*ast.ParamDecl{
			{Name: "query", Type: &ast.TypeRef{Name: "String"}},
		},
		Body: &ast.Block{Stmts: nil},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, `req.ParamString("query")`) {
		t.Fatalf("expected ParamString call, got %q", out)
	}
}

func TestCompileAPIBodyWithBoolParam(t *testing.T) {
	api := &ast.ApiDecl{
		Name: "toggle",
		Params: []*ast.ParamDecl{
			{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}},
		},
		Body: &ast.Block{Stmts: nil},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, `req.ParamBool("active")`) {
		t.Fatalf("expected ParamBool call, got %q", out)
	}
}

func TestCompileAPIBodyWithFloatParam(t *testing.T) {
	api := &ast.ApiDecl{
		Name: "calculate",
		Params: []*ast.ParamDecl{
			{Name: "amount", Type: &ast.TypeRef{Name: "Float"}},
		},
		Body: &ast.Block{Stmts: nil},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, `req.ParamFloat("amount")`) {
		t.Fatalf("expected ParamFloat call, got %q", out)
	}
}

func TestCompileAPIBodyFullFlow(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "getUser",
		Params: []*ast.ParamDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		},
		Body: &ast.Block{
			Stmts: []ast.Stmt{
				&ast.ValStmt{
					Name: "user",
					Value: &ast.CallExpr{
						Func: &ast.MemberExpr{
							Object: &ast.Ident{Name: "User"},
							Field:  "find",
						},
						Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
					},
				},
				&ast.ExprStmt{
					Expr: &ast.ElvisExpr{
						Left:  &ast.Ident{Name: "user"},
						Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "notFound"}},
					},
				},
				&ast.ReturnStmt{Value: &ast.Ident{Name: "user"}},
			},
		},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleGetUser(app *App) api.HandlerFunc {") {
		t.Fatalf("expected handleGetUser, got %q", out)
	}
	if !strings.Contains(out, "user, err :=") {
		t.Fatalf("expected user, err :=, got %q", out)
	}
	if !strings.Contains(out, "if user == nil {") {
		t.Fatalf("expected nil check, got %q", out)
	}
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("expected WriteLuxo, got %q", out)
	}
}

// ─── compileWhereChain multiple args ─────────────────────────────────────────

func TestCompileWhereChainMultipleArgs(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
		Args: []*ast.NamedArg{
			{Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
				Op:    "==",
				Right: &ast.Ident{Name: "email"},
			}},
			{Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "active"},
				Op:    "==",
				Right: &ast.Literal{Kind: token.True, Value: "true"},
			}},
		},
	}
	allCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "all"},
		Args: nil,
	}
	got := c.compileExpr(allCall)
	if !strings.Contains(c.b.String()+got, "UserWhere.Email.Eq(email)") {
		t.Fatalf("expected first where arg, got %q", c.b.String()+got)
	}
	if !strings.Contains(got, "UserWhere.Active.Eq(true)") {
		t.Fatalf("expected second where arg, got %q", got)
	}
	if c.b.Len() != 0 {
		t.Fatalf("pure predicates emitted unnecessary temporaries: %s", c.b.String())
	}
}

// ─── compileWhereChain non-first (chained where) ─────────────────────────────

func TestCompileModelChainDoubleWhere(t *testing.T) {
	models := makeModels("Post")
	c := newCompiler(models)

	// Post.where(it.status == active).where(it.id == id).first()
	where1 := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "status"},
				Op:    "==",
				Right: &ast.Ident{Name: "active"},
			},
		}},
	}
	where2 := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: where1, Field: "where"},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
				Op:    "==",
				Right: &ast.Ident{Name: "id"},
			},
		}},
	}
	firstCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: where2, Field: "first"},
		Args: nil,
	}
	got := c.compileExpr(firstCall)
	if !strings.Contains(c.b.String()+got, "app.Post.Where(") {
		t.Fatalf("expected app.Post.Where(, got %q", got)
	}
	if !strings.Contains(got, ".Where(") {
		t.Fatalf("expected second .Where(, got %q", got)
	}
	if !strings.Contains(got, ".First(ctx)") {
		t.Fatalf("expected .First(ctx), got %q", got)
	}
	if c.b.Len() != 0 {
		t.Fatalf("pure query chain emitted unnecessary temporaries: %s", c.b.String())
	}
}

// ─── compileModelChain — find with no args (edge) ────────────────────────────

func TestCompileModelChainFindNoArgs(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	call := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
		Args: nil, // no args
	}
	got := c.compileExpr(call)
	// Should return empty string (no args → nothing written)
	_ = got // just ensure no panic
}

// ─── compiler — write helper ──────────────────────────────────────────────────

func TestCompilerWriteAddsIndent(t *testing.T) {
	var b strings.Builder
	c := &compiler{b: &b, indent: ">>>"}
	c.write("hello %s", "world")
	out := b.String()
	if !strings.HasPrefix(out, ">>>") {
		t.Fatalf("expected indent prefix, got %q", out)
	}
	if !strings.Contains(out, "hello world") {
		t.Fatalf("expected 'hello world', got %q", out)
	}
}

func TestCompileReturnFloatType(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{Name: "getPrice", ReturnType: &ast.TypeRef{Name: "Float"}}
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "price"}})
	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendFixed64(req.Buf.B, price)") {
		t.Fatalf("expected AppendFloat, got %q", out)
	}
}

func TestCompileReturnStringType(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{Name: "getName", ReturnType: &ast.TypeRef{Name: "String"}}
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "name"}})
	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendString(req.Buf.B, name)") {
		t.Fatalf("expected AppendJSONString, got %q", out)
	}
}

func TestCompileReturnCustomType(t *testing.T) {
	// PascalCase return types are now treated as type declarations with WriteLuxo
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{Name: "getCustom", ReturnType: &ast.TypeRef{Name: "CustomType"}}
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "data"}})
	out := compilerOut(c)
	if !strings.Contains(out, "WriteLuxo") {
		t.Fatalf("expected WriteLuxo for custom type, got %q", out)
	}
}

func TestCompileReturnNoAPIContext(t *testing.T) {
	c := newCompiler(nil)
	c.api = nil
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "x"}})
	out := compilerOut(c)
	if !strings.Contains(out, "unsupported return type") {
		t.Fatalf("expected unsupported fallback when no api, got %q", out)
	}
}

func TestCompileReturnExistsQueryVar(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	// val exists = User.where(...).exists()
	c.compileStmt(&ast.ValStmt{
		Name: "exists",
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.Ident{Name: "User"},
						Field:  "where",
					},
					Args: []*ast.NamedArg{},
				},
				Field: "exists",
			},
			Args: []*ast.NamedArg{},
		},
	})
	c.b.Reset()
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "exists"}})
	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendBool(req.Buf.B, exists)") {
		t.Fatalf("expected AppendBool for exists var, got %q", out)
	}
}

func TestCompileReturnCreateQueryVar(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	// val user = User.create(name: "lin")
	c.compileStmt(&ast.ValStmt{
		Name: "user",
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.Ident{Name: "User"},
				Field:  "create",
			},
			Args: []*ast.NamedArg{{Name: "name", Value: &ast.Ident{Name: "n"}}},
		},
	})
	c.b.Reset()
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "user"}})
	out := compilerOut(c)
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("expected WriteLuxo for create result, got %q", out)
	}
}

func TestWriteReturnByTypeScalars(t *testing.T) {
	tests := []struct {
		vt   valType
		want string
	}{
		{valType{name: "Int"}, "AppendSvarint"},
		{valType{name: "Float"}, "AppendFixed64"},
		{valType{name: "Boolean"}, "AppendBool"},
		{valType{name: "String"}, "AppendString"},
		{valType{name: ""}, "unsupported return type"},
	}
	for _, tt := range tests {
		t.Run(tt.vt.name, func(t *testing.T) {
			c := newCompiler(nil)
			c.writeReturnByType("val", tt.vt)
			out := compilerOut(c)
			if !strings.Contains(out, tt.want) {
				t.Errorf("writeReturnByType(%+v) missing %q, got %q", tt.vt, tt.want, out)
			}
		})
	}
}

func TestWriteScalarReturnCoversEveryWireScalar(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{"Int", "codec.AppendSvarint(req.Buf.B, value)"},
		{"Float", "codec.AppendFixed64(req.Buf.B, value)"},
		{"Boolean", "codec.AppendBool(req.Buf.B, value)"},
		{"String", "codec.AppendString(req.Buf.B, value)"},
		{"DateTime", "codec.AppendDateTime(req.Buf.B, value)"},
		{"Duration", "codec.AppendSvarint(req.Buf.B, int64(value))"},
		{"UUID", "codec.AppendUUID(req.Buf.B, value)"},
		{"Decimal", "codec.AppendString(req.Buf.B, lux.FormatDecimal(value))"},
		{"Bytes", "codec.AppendBytes(req.Buf.B, value)"},
		{"JSON", "codec.AppendJSON(req.Buf.B, value)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCompiler(nil)
			c.api = &ast.ApiDecl{ReturnType: &ast.TypeRef{Name: tt.name}}
			c.writeScalarReturn("value")
			if got := compilerOut(c); !strings.Contains(got, tt.want) {
				t.Fatalf("%s return missing %q:\n%s", tt.name, tt.want, got)
			}
		})
	}
}

func TestWriteScalarListReturnUsesUnsignedCountAndElementCodec(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{ReturnType: &ast.TypeRef{Name: "Bytes", IsList: true}}
	c.writeScalarReturn("values")
	out := compilerOut(c)
	if !strings.Contains(out, "if encoded, err := codec.AppendArrayHeader(req.Buf.B, len(values)); err != nil { return err }") {
		t.Fatalf("list must use the checked unsigned header and propagate errors:\n%s", out)
	}
	if !strings.Contains(out, "for _, v := range values") ||
		!strings.Contains(out, "codec.AppendBytes(req.Buf.B, v)") {
		t.Fatalf("Bytes list must encode every element:\n%s", out)
	}
}

func TestCompiledAPIListParameterReturnPreservesListShape(t *testing.T) {
	for _, name := range []string{"Int", "Float", "Boolean", "String", "DateTime", "Duration", "UUID", "Decimal", "Bytes", "JSON", "Role"} {
		t.Run(name, func(t *testing.T) {
			ref := &ast.TypeRef{Name: name, IsList: true}
			declaration := &ast.ApiDecl{
				Name: "echo", Params: []*ast.ParamDecl{{Name: "values", Type: ref}}, ReturnType: ref,
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.Ident{Name: "values"}}}},
			}
			var out strings.Builder
			compileAPIBody(&out, declaration, nil, map[string]bool{"Role": true})
			for _, want := range []string{"codec.AppendArrayHeader(req.Buf.B, len(values))", "for _, v := range values"} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("list return missing %q:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestCompilerUsesSemanticExpressionTypes(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	plainString := &ast.Ident{TypeTagged: ast.TypeTagged{TypeTag: "String"}, Name: "name"}
	if got := c.goTypeForExpr(plainString); got != "string" {
		t.Fatalf("string Go type = %q", got)
	}
	modelList := &ast.Ident{TypeTagged: ast.TypeTagged{TypeTag: "User", ListTypeTag: true}, Name: "users"}
	valueType, ok := c.valTypeFromExpr(modelList)
	if !ok || !valueType.isModel || !valueType.isList || valueType.name != "User" {
		t.Fatalf("model list type = %+v, %v", valueType, ok)
	}
	if got := c.goTypeForExpr(modelList); got != "[]*User" {
		t.Fatalf("model list Go type = %q", got)
	}
	optionalInt := &ast.Ident{TypeTagged: ast.TypeTagged{TypeTag: "Int", NullableTag: true}, Name: "count"}
	if got := c.goTypeForExpr(optionalInt); got != "*int64" {
		t.Fatalf("nullable integer Go type = %q", got)
	}
	model := &ast.Ident{TypeTagged: ast.TypeTagged{TypeTag: "User", NullableTag: true}, Name: "user"}
	if c.yieldNeedsAddress(model) {
		t.Fatal("model values are already nilable")
	}
	c.compileStmt(&ast.ValStmt{Name: "copy", Value: plainString})
	if got := c.vars["copy"]; got.name != "String" || got.isList || got.isModel {
		t.Fatalf("tracked value type = %+v", got)
	}
}

func TestCompilerWritesModelAndTypeDeclarationReturns(t *testing.T) {
	user := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		computedAggregateField("postCount", "Int", "count", &ast.Ident{Name: "posts"}),
	}}
	c := newCompiler(map[string]*ast.ModelDecl{"User": user})
	c.types = map[string]bool{"Payload": true}
	c.enums = map[string]bool{"Role": true}
	c.writeReturnByType("user", valType{isModel: true, name: "User"})
	c.writeReturnByType("payloads", valType{isList: true, name: "Payload"})
	c.writeReturnByType("payload", valType{name: "Payload"})
	c.writeReturnByType("role", valType{name: "Role"})
	out := compilerOut(c)
	for _, want := range []string{
		"resolveUserComputed", "[]*User{user}", "WriteColumnarPayload", "payload.WriteLuxo",
		"Role(role).AppendLuxo(req.Buf.B)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("typed return missing %q:\n%s", want, out)
		}
	}
}

func TestCompilerWritesScalarReturnForModelsAndTypes(t *testing.T) {
	c := newCompiler(map[string]*ast.ModelDecl{"User": {Name: "User"}})
	c.types = map[string]bool{"Payload": true}
	c.api.ReturnType = &ast.TypeRef{Name: "User"}
	c.writeScalarReturn("user")
	c.api.ReturnType = &ast.TypeRef{Name: "User", IsList: true}
	c.writeScalarReturn("users")
	c.api.ReturnType = &ast.TypeRef{Name: "Payload", IsList: true}
	c.writeScalarReturn("payloads")
	out := compilerOut(c)
	for _, want := range []string{"_result := user", "_result.WriteLuxo", "WriteColumnarUser", "WriteColumnarPayload"} {
		if !strings.Contains(out, want) {
			t.Fatalf("scalar return missing %q:\n%s", want, out)
		}
	}
}

func TestCompileInstanceMethodSoftDelete(t *testing.T) {
	user := &ast.ModelDecl{Name: "User", Directives: []*ast.Directive{{Name: "soft"}}}
	c := newCompiler(map[string]*ast.ModelDecl{"User": user})
	c.vars["user"] = valType{isModel: true, name: "User"}
	expr := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "delete"}}
	if got := c.compileInstanceMethod(expr); !strings.Contains(got, ".SoftDelete(ctx)") {
		t.Fatalf("soft delete call = %q", got)
	}
}

func TestResolveQueryTypeFind(t *testing.T) {
	models := map[string]*ast.ModelDecl{"Post": {Name: "Post"}}
	c := newCompiler(models)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "find"},
		Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "id"}}},
	}
	vt := c.resolveQueryType(expr)
	if !vt.isModel || vt.name != "Post" || vt.isList {
		t.Errorf("resolveQueryType(Post.find) = %+v", vt)
	}
}

func TestCompileReturnDirectFirstQuery(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	// return User.where(...).first() — direct non-list query
	retExpr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{},
			},
			Field: "first",
		},
		Args: []*ast.NamedArg{},
	}
	c.compileStmt(&ast.ReturnStmt{Value: retExpr})
	out := compilerOut(c)
	if !strings.Contains(out, ".WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("expected WriteLuxo for direct .first() return, got %q", out)
	}
	if strings.Contains(out, "ListJSON") {
		t.Fatalf("should NOT use ListJSON for .first(), got %q", out)
	}
}

func TestResolveQueryTypeExec(t *testing.T) {
	models := map[string]*ast.ModelDecl{"Post": {Name: "Post"}}
	c := newCompiler(models)
	// Post.create(...).exec()
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "create"},
				Args: []*ast.NamedArg{},
			},
			Field: "exec",
		},
		Args: []*ast.NamedArg{},
	}
	vt := c.resolveQueryType(expr)
	if !vt.isModel || vt.name != "Post" {
		t.Errorf("resolveQueryType(Post.create.exec) = %+v, want model Post", vt)
	}
}

func TestResolveQueryTypeNonModel(t *testing.T) {
	c := newCompiler(nil)
	vt := c.resolveQueryType(&ast.Ident{Name: "x"})
	if vt.isModel || vt.name != "" {
		t.Errorf("resolveQueryType(non-model) = %+v", vt)
	}
}

// --- Phase 2 compiler tests ---

func TestCompileFor(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.CallExpr{
				Func: &ast.Ident{Name: "process"},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "item"}}},
			}},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, item := range items {") {
		t.Fatalf("missing for range, got %q", out)
	}
	if !strings.Contains(out, "process(item)") {
		t.Fatalf("missing body, got %q", out)
	}
}

func TestCompileAssign(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "count"},
		Op:     "+=",
		Value:  &ast.Literal{Kind: token.Int, Value: "1"},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "count += 1") {
		t.Fatalf("missing assign, got %q", out)
	}
}

func TestCompileBreakContinue(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.BreakStmt{})
	c.compileStmt(&ast.ContinueStmt{})
	out := compilerOut(c)
	if !strings.Contains(out, "break") || !strings.Contains(out, "continue") {
		t.Fatalf("missing break/continue, got %q", out)
	}
}

func TestCompileList(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ListExpr{Items: []ast.Expr{
		&ast.Literal{Kind: token.Int, Value: "1"},
		&ast.Literal{Kind: token.Int, Value: "2"},
	}})
	if got != "[]any{1, 2}" {
		t.Fatalf("expected []any{1, 2}, got %q", got)
	}
}

func TestCompileListEmpty(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ListExpr{Items: nil})
	if got != "[]any{}" {
		t.Fatalf("expected []any{}, got %q", got)
	}
}

func TestCompileModelListElements(t *testing.T) {
	for _, typed := range []bool{false, true} {
		c := newCompiler(map[string]*ast.ModelDecl{"User": {Name: "User"}})
		c.vars["value"] = valType{name: "User", isModel: true, isValue: true}
		c.vars["pointer"] = valType{name: "User", isModel: true}
		list := &ast.ListExpr{Items: []ast.Expr{
			&ast.ObjectExpr{TypeName: "User"}, &ast.Ident{Name: "value"}, &ast.Ident{Name: "pointer"},
		}}
		list.SetTypeTag("User")
		list.SetListType(true)
		got := c.compileList(list)
		if typed {
			got = c.compileTypedList(list, &ast.TypeRef{Name: "User", IsList: true})
		}
		if got != "[]*User{&User{}, &value, pointer}" {
			t.Fatalf("typed=%v: model list = %s", typed, got)
		}
	}
}

func TestCompileListCallsExecuteOnce(t *testing.T) {
	for _, target := range []string{"variable", "return", "function"} {
		t.Run(target, func(t *testing.T) {
			c := newCompiler(nil)
			c.functions = map[string]*ast.FnDecl{"next": {Name: "next", Body: &ast.Block{}, ReturnType: &ast.TypeRef{Name: "Int"}}}
			c.api.ReturnType = &ast.TypeRef{Name: "Int", IsList: true}
			list := &ast.ListExpr{Items: []ast.Expr{&ast.CallExpr{Func: &ast.Ident{Name: "next"}}}}
			switch target {
			case "variable":
				c.compileVal(&ast.ValStmt{Name: "values", Value: list})
			case "return":
				c.compileReturn(&ast.ReturnStmt{Value: list})
			case "function":
				c.functionResult = c.api.ReturnType
				c.compileFunctionReturn(&ast.ReturnStmt{Value: list})
			}
			if got := strings.Count(compilerOut(c), "app.next(ctx)"); got != 1 {
				t.Fatalf("%s compiled one function call %d times:\n%s", target, got, compilerOut(c))
			}
		})
	}
}

func TestCompileLocalListUsesItsOwnType(t *testing.T) {
	c := newCompiler(makeModels("User"))
	c.api.ReturnType = &ast.TypeRef{Name: "User", IsList: true}
	list := &ast.ListExpr{Items: []ast.Expr{&ast.Literal{Kind: token.Int, Value: "7"}}}
	list.SetTypeTag("Int")
	list.SetListType(true)
	c.compileVal(&ast.ValStmt{Name: "values", Value: list})
	if !strings.Contains(compilerOut(c), "values := []int64{7}") || c.vars["values"].isModel {
		t.Fatalf("API return type leaked into local list: %s / %+v", compilerOut(c), c.vars["values"])
	}
}

func TestCompileValTracksUntypedWhenResult(t *testing.T) {
	c := newCompiler(nil)
	c.api.ReturnType = &ast.TypeRef{Name: "Int"}
	c.compileVal(&ast.ValStmt{Name: "result", Value: &ast.WhenExpr{
		Else: &ast.Literal{Kind: token.Int, Value: "7"},
	}})
	if got := c.vars["result"]; got.name != "Int" {
		t.Fatalf("untyped when did not inherit the return type: %+v", got)
	}
}

func TestCompileModelFunctionABI(t *testing.T) {
	c := newCompiler(makeModels("User"))
	model := &ast.ObjectExpr{TypeName: "User"}
	model.SetTypeTag("User")
	c.compileVal(&ast.ValStmt{Name: "value", Value: model})
	c.compileVal(&ast.ValStmt{Name: "alias", Value: &ast.Ident{Name: "value"}})
	c.vars["pointer"] = valType{name: "User", isModel: true}
	for _, name := range []string{"value", "alias", "pointer"} {
		c.functionResult = &ast.TypeRef{Name: "User"}
		c.compileFunctionReturn(&ast.ReturnStmt{Value: &ast.Ident{Name: name}})
	}
	c.compileFunctionReturn(&ast.ReturnStmt{Value: model})
	for _, want := range []string{"return value, nil", "return alias, nil", "return pointer, nil", "return &User{}, nil"} {
		if !strings.Contains(compilerOut(c), want) {
			t.Fatalf("missing %q: %s", want, compilerOut(c))
		}
	}
	fn := &ast.FnDecl{Params: []*ast.ParamDecl{{Name: "users", Type: &ast.TypeRef{Name: "User"}, Spread: true}}}
	call := &ast.CallExpr{Args: []*ast.NamedArg{{Value: model}, {Value: &ast.Ident{Name: "alias"}}, {Value: &ast.Ident{Name: "pointer"}}}}
	if got := strings.Join(c.compileDeclaredFunctionArguments(call, fn), ", "); got != "_argument1, _argument2, _argument3" {
		t.Fatalf("variadic model arguments = %s", got)
	}
	for _, want := range []string{"var _argument1 *User = &User{}", "var _argument2 *User = alias", "var _argument3 *User = pointer"} {
		if !strings.Contains(compilerOut(c), want) {
			t.Fatalf("missing model reference %q: %s", want, compilerOut(c))
		}
	}
}

func TestCompileDeclaredLocalPreservesPaginationTotal(t *testing.T) {
	c := newCompiler(makeModels("User"))
	c.paginationTotals["source"] = "total"
	value := &ast.Ident{Name: "source"}
	value.SetTypeTag("User")
	value.SetListType(true)
	if !c.compileDeclaredLocal(&ast.ValStmt{Name: "alias", Type: &ast.TypeRef{Name: "User", IsList: true}, Value: value}) {
		t.Fatal("declared alias was not compiled")
	}
	if c.pageTotal(&ast.Ident{Name: "alias"}) != "total" || !c.vars["alias"].isList || !strings.Contains(compilerOut(c), "var alias []*User = source") {
		t.Fatal("declared list alias lost its pagination total", compilerOut(c))
	}
}

func TestCompileTemplate(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.TemplateString{Parts: []ast.Expr{
		&ast.Literal{Kind: token.String, Value: "hello "},
		&ast.Ident{Name: "name"},
		&ast.Literal{Kind: token.String, Value: "!"},
	}})
	if !strings.Contains(got, `"hello "`) || !strings.Contains(got, "name") || !strings.Contains(got, "_sb.") {
		t.Fatalf("unexpected template output: %q", got)
	}
}

func TestCompileRange(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.RangeExpr{
		Start: &ast.Literal{Kind: token.Int, Value: "1"},
		End:   &ast.Literal{Kind: token.Int, Value: "10"},
	})
	if got != "_range1" || !strings.Contains(compilerOut(c), "_range1, err := lux.IntRange(1, 10)") || !strings.Contains(compilerOut(c), "if err != nil") {
		t.Fatalf("range must propagate errors: %q / %s", got, compilerOut(c))
	}
}

func TestCompileObject(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ObjectExpr{Fields: []*ast.NamedArg{
		{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "lin"}},
		{Name: "age", Value: &ast.Literal{Kind: token.Int, Value: "18"}},
	}})
	if !strings.Contains(got, "Name:") || !strings.Contains(got, "Age:") {
		t.Fatalf("missing field names, got %q", got)
	}
}

func TestCompileWhenWithSubject(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Subject: &ast.Ident{Name: "role"},
		Branches: []*ast.WhenBranch{
			{Condition: &ast.Literal{Kind: token.String, Value: "ADMIN"}, Body: &ast.Literal{Kind: token.True}},
		},
		Else: &ast.Literal{Kind: token.False},
	})
	if !strings.Contains(got, "switch role") {
		t.Fatalf("missing switch, got %q", got)
	}
	if !strings.Contains(got, "default:") {
		t.Fatalf("missing else/default, got %q", got)
	}
}

func TestCompileWhenWithoutSubject(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{Condition: &ast.BinaryExpr{Left: &ast.Ident{Name: "x"}, Op: ">", Right: &ast.Literal{Kind: token.Int, Value: "0"}},
				Body: &ast.Literal{Kind: token.String, Value: "positive"}},
		},
	})
	if !strings.Contains(got, "switch {") {
		t.Fatalf("missing switch {, got %q", got)
	}
}

func assertUntypedLambdaRejected(t *testing.T, expression *ast.LambdaExpr) {
	t.Helper()
	defer func() {
		failure, ok := recover().(*InternalCompilerError)
		if !ok || !strings.Contains(failure.Detail, "untyped lambda") {
			t.Fatal("untyped lambda must fail with an internal compiler diagnostic")
		}
	}()
	newCompiler(nil).compileExpr(expression)
}

func TestCompileLambda(t *testing.T) {
	assertUntypedLambdaRejected(t, &ast.LambdaExpr{
		Params: []string{"x"},
		Body:   &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.Ident{Name: "x"}}}},
	})
}

func TestCompileLambdaImplicitIt(t *testing.T) {
	assertUntypedLambdaRejected(t, &ast.LambdaExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "price"}}}},
	})
}

func TestCompileTransaction(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.TransactionExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.Ident{Name: "doSomething"}},
		}},
	})
	if !strings.Contains(got, "app.Tx(ctx, func(app *App) error {") {
		t.Fatalf("missing Tx wrapper, got %q", got)
	}
	if !strings.Contains(got, "return nil") {
		t.Fatalf("missing return nil, got %q", got)
	}
}

func TestCompileModelUpdate(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{},
			},
			Field: "update",
		},
		Args: []*ast.NamedArg{
			{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "new"}},
		},
	})
	if !strings.Contains(got, ".updatePrepared(ctx,") {
		t.Fatalf("missing .updatePrepared(ctx, ...), got %q", got)
	}
	if !strings.Contains(got, `lux.SetField{Col: "\"name\""`) {
		t.Fatalf("missing SetField, got %q", got)
	}
}

func TestCompileModelDelete(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{},
			},
			Field: "delete",
		},
		Args: []*ast.NamedArg{},
	})
	if !strings.Contains(got, ".Delete(ctx)") {
		t.Fatalf("missing .Delete(ctx), got %q", got)
	}
}

func TestCompileModelCount(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)
	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{},
			},
			Field: "count",
		},
		Args: []*ast.NamedArg{},
	})
	if !strings.Contains(got, ".Count(ctx)") {
		t.Fatalf("missing .Count(ctx), got %q", got)
	}
}

func TestResolveQueryTypeUpdateDeleteCount(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	c := newCompiler(models)

	mkChain := func(method string) ast.Expr {
		return &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
					Args: []*ast.NamedArg{},
				},
				Field: method,
			},
			Args: []*ast.NamedArg{},
		}
	}

	vt := c.resolveQueryType(mkChain("update"))
	if vt.name != "Int" {
		t.Errorf("update type = %q, want Int", vt.name)
	}
	vt = c.resolveQueryType(mkChain("delete"))
	if vt.name != "Int" {
		t.Errorf("delete type = %q, want Int", vt.name)
	}
	vt = c.resolveQueryType(mkChain("count"))
	if vt.name != "Int" {
		t.Errorf("count type = %q, want Int", vt.name)
	}
}

// ═══════════════════════════════════════════════════════════════════════════════
// A. Real-world API scenarios (full compileAPIBody)
// ═══════════════════════════════════════════════════════════════════════════════

// TestCompileRegisterAPI — User registration:
//
//	api register(name: String, email: String, password: String): User {
//	  val exists = User.where(it.email == email).exists()
//	  !exists ?: throw error.Conflict
//	  val user = User.create(name: name, email: email, password: password)
//	  return user
//	}
func TestCompileRegisterAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "register",
		Params: []*ast.ParamDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "email", Type: &ast.TypeRef{Name: "String"}},
			{Name: "password", Type: &ast.TypeRef{Name: "String"}},
		},
		ReturnType: &ast.TypeRef{Name: "User"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val exists = User.where(it.email == email).exists()
			&ast.ValStmt{
				Name: "exists",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "email"},
									Op:    "==",
									Right: &ast.Ident{Name: "email"},
								},
							}},
						},
						Field: "exists",
					},
				},
			},
			// !exists ?: throw error.Conflict
			&ast.ExprStmt{
				Expr: &ast.ElvisExpr{
					Left:  &ast.UnaryExpr{Op: "!", Value: &ast.Ident{Name: "exists"}},
					Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "conflict"}},
				},
			},
			// val user = User.create(name: name, email: email, password: password)
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "create"},
					Args: []*ast.NamedArg{
						{Name: "name", Value: &ast.Ident{Name: "name"}},
						{Name: "email", Value: &ast.Ident{Name: "email"}},
						{Name: "password", Value: &ast.Ident{Name: "password"}},
					},
				},
			},
			// return user
			&ast.ReturnStmt{Value: &ast.Ident{Name: "user"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	// Check function signature
	if !strings.Contains(out, "func handleRegister(app *App) api.HandlerFunc") {
		t.Fatalf("missing handleRegister signature, got:\n%s", out)
	}
	// Check param extraction
	if !strings.Contains(out, `req.ParamString("name")`) {
		t.Fatalf("missing ParamString for name, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamString("email")`) {
		t.Fatalf("missing ParamString for email, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamString("password")`) {
		t.Fatalf("missing ParamString for password, got:\n%s", out)
	}
	// Check exists query
	if !strings.Contains(out, "UserWhere.Email.Eq(email)") {
		t.Fatalf("missing where clause, got:\n%s", out)
	}
	if !strings.Contains(out, ".Exists(ctx)") {
		t.Fatalf("missing .Exists(ctx), got:\n%s", out)
	}
	// Check elvis guard: !exists ?: throw error.Conflict → if exists { return errors.Conflict }
	if !strings.Contains(out, "if exists {") {
		t.Fatalf("missing elvis guard, got:\n%s", out)
	}
	if !strings.Contains(out, "return errors.Conflict") {
		t.Fatalf("missing throw error.Conflict, got:\n%s", out)
	}
	// Check create chain
	if !strings.Contains(out, "app.User.Create()") {
		t.Fatalf("missing Create(), got:\n%s", out)
	}
	if !strings.Contains(out, ".SetName(name)") {
		t.Fatalf("missing .SetName(name), got:\n%s", out)
	}
	if !strings.Contains(out, ".SetEmail(email)") {
		t.Fatalf("missing .SetEmail(email), got:\n%s", out)
	}
	if !strings.Contains(out, ".SetPassword(password)") {
		t.Fatalf("missing .SetPassword(password), got:\n%s", out)
	}
	// Check return — user is model (from create) → WriteLuxo
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("missing WriteLuxo return, got:\n%s", out)
	}
}

// TestCompileUpdateProfileAPI — Update with field assignment:
//
//	api updateProfile(id: Int, name: String, bio: String): User {
//	  val user = User.find(id)
//	  user.name = name
//	  user.bio = bio
//	  return user
//	}
func TestCompileUpdateProfileAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "updateProfile",
		Params: []*ast.ParamDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "bio", Type: &ast.TypeRef{Name: "String"}},
		},
		ReturnType: &ast.TypeRef{Name: "User"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val user = User.find(id)
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
				},
			},
			// user.name = name
			&ast.AssignStmt{
				Target: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "name"},
				Op:     "=",
				Value:  &ast.Ident{Name: "name"},
			},
			// user.bio = bio
			&ast.AssignStmt{
				Target: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "bio"},
				Op:     "=",
				Value:  &ast.Ident{Name: "bio"},
			},
			// return user
			&ast.ReturnStmt{Value: &ast.Ident{Name: "user"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleUpdateProfile(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamInt("id")`) {
		t.Fatalf("missing ParamInt for id, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamString("name")`) {
		t.Fatalf("missing ParamString for name, got:\n%s", out)
	}
	// Check find
	if !strings.Contains(out, "app.User.Where(UserWhere.Id.Eq(id)).FirstRequired(ctx)") {
		t.Fatalf("missing find chain, got:\n%s", out)
	}
	// Check assignments
	if !strings.Contains(out, "user.Name = name") {
		t.Fatalf("missing user.Name = name, got:\n%s", out)
	}
	if !strings.Contains(out, "user.Bio = bio") {
		t.Fatalf("missing user.Bio = bio, got:\n%s", out)
	}
	// Check return — user is model from find → WriteLuxo
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("missing WriteLuxo return, got:\n%s", out)
	}
}

// TestCompileDeleteWithCheckAPI — Delete with existence check:
//
//	api deleteUser(id: Int): Int {
//	  val user = User.find(id)
//	  user ?: throw error.NotFound
//	  val count = User.where(it.id == id).delete()
//	  return count
//	}
func TestCompileDeleteWithCheckAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "deleteUser",
		Params: []*ast.ParamDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		},
		ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val user = User.find(id)
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
				},
			},
			// user ?: throw error.NotFound
			&ast.ExprStmt{
				Expr: &ast.ElvisExpr{
					Left:  &ast.Ident{Name: "user"},
					Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "notFound"}},
				},
			},
			// val count = User.where(it.id == id).delete()
			&ast.ValStmt{
				Name: "count",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
									Op:    "==",
									Right: &ast.Ident{Name: "id"},
								},
							}},
						},
						Field: "delete",
					},
				},
			},
			// return count
			&ast.ReturnStmt{Value: &ast.Ident{Name: "count"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleDeleteUser(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	// Check find
	if !strings.Contains(out, "app.User.Where(UserWhere.Id.Eq(id)).FirstRequired(ctx)") {
		t.Fatalf("missing find, got:\n%s", out)
	}
	// Check elvis nil guard
	if !strings.Contains(out, "if user == nil {") {
		t.Fatalf("missing nil check, got:\n%s", out)
	}
	if !strings.Contains(out, "return errors.NotFound") {
		t.Fatalf("missing throw NotFound, got:\n%s", out)
	}
	// Check delete
	if !strings.Contains(out, ".Delete(ctx)") {
		t.Fatalf("missing .Delete(ctx), got:\n%s", out)
	}
	// Check return count — count is Int type from delete → AppendSvarint
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, count)") {
		t.Fatalf("missing AppendSvarint for count, got:\n%s", out)
	}
}

// TestCompileListWithFilterAPI — List with for loop and conditional:
//
//	api processUsers(): Boolean {
//	  val users = User.where(it.role == "ADMIN").all()
//	  for user in users {
//	    if user.active == false {
//	      User.where(it.id == user.id).delete()
//	    }
//	  }
//	  return true
//	}
func TestCompileListWithFilterAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name:       "processUsers",
		Params:     nil,
		ReturnType: &ast.TypeRef{Name: "Boolean"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val users = User.where(it.role == "ADMIN").all()
			&ast.ValStmt{
				Name: "users",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "role"},
									Op:    "==",
									Right: &ast.Literal{Kind: token.String, Value: "ADMIN"},
								},
							}},
						},
						Field: "all",
					},
				},
			},
			// for user in users { if user.active == false { User.where(it.id == user.id).delete() } }
			&ast.ForStmt{
				VarName:    "user",
				Collection: &ast.Ident{Name: "users"},
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.IfStmt{
						Condition: &ast.BinaryExpr{
							Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "active"},
							Op:    "==",
							Right: &ast.Literal{Kind: token.False, Value: "false"},
						},
						Then: &ast.Block{Stmts: []ast.Stmt{
							&ast.ExprStmt{
								Expr: &ast.CallExpr{
									Func: &ast.MemberExpr{
										Object: &ast.CallExpr{
											Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
											Args: []*ast.NamedArg{{
												Value: &ast.BinaryExpr{
													Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
													Op:    "==",
													Right: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"},
												},
											}},
										},
										Field: "delete",
									},
								},
							},
						}},
					},
				}},
			},
			// return true
			&ast.ReturnStmt{Value: &ast.Literal{Kind: token.True, Value: "true"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleProcessUsers(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	// Check all query
	if !strings.Contains(out, `UserWhere.Role.Eq("ADMIN")`) {
		t.Fatalf("missing where role ADMIN, got:\n%s", out)
	}
	if !strings.Contains(out, ".All(ctx)") {
		t.Fatalf("missing .All(ctx), got:\n%s", out)
	}
	// Check for loop
	if !strings.Contains(out, "for _, user := range users {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	// Check if condition
	if !strings.Contains(out, "if user.Active == false {") {
		t.Fatalf("missing if condition, got:\n%s", out)
	}
	// Check nested delete
	if !strings.Contains(out, "UserWhere.Id.Eq(user.Id)") {
		t.Fatalf("missing nested where for delete, got:\n%s", out)
	}
	if !strings.Contains(out, ".Delete(ctx)") {
		t.Fatalf("missing .Delete(ctx), got:\n%s", out)
	}
	// Check return
	if !strings.Contains(out, "codec.AppendBool(req.Buf.B, true)") {
		t.Fatalf("missing AppendBool(true), got:\n%s", out)
	}
}

// TestCompileBatchCreateAPI — Create in a loop with emit:
//
//	api batchNotify(message: String): Int {
//	  val users = User.where(it.active == true).all()
//	  val count = 0
//	  for user in users {
//	    emit UserNotified(userId: user.id, message: message)
//	    count += 1
//	  }
//	  return count
//	}
func TestCompileBatchCreateAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "batchNotify",
		Params: []*ast.ParamDecl{
			{Name: "message", Type: &ast.TypeRef{Name: "String"}},
		},
		ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val users = User.where(it.active == true).all()
			&ast.ValStmt{
				Name: "users",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "active"},
									Op:    "==",
									Right: &ast.Literal{Kind: token.True, Value: "true"},
								},
							}},
						},
						Field: "all",
					},
				},
			},
			// val count = 0
			&ast.ValStmt{
				Name:  "count",
				Value: &ast.Literal{Kind: token.Int, Value: "0"},
			},
			// for user in users { emit UserNotified(...); count += 1 }
			&ast.ForStmt{
				VarName:    "user",
				Collection: &ast.Ident{Name: "users"},
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.EmitStmt{
						EventName: "UserNotified",
						Args: []*ast.NamedArg{
							{Name: "userId", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"}},
							{Name: "message", Value: &ast.Ident{Name: "message"}},
						},
					},
					&ast.AssignStmt{
						Target: &ast.Ident{Name: "count"},
						Op:     "+=",
						Value:  &ast.Literal{Kind: token.Int, Value: "1"},
					},
				}},
			},
			// return count
			&ast.ReturnStmt{Value: &ast.Ident{Name: "count"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleBatchNotify(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamString("message")`) {
		t.Fatalf("missing ParamString for message, got:\n%s", out)
	}
	// Check users query
	if !strings.Contains(out, "UserWhere.Active.Eq(true)") {
		t.Fatalf("missing where active, got:\n%s", out)
	}
	if !strings.Contains(out, ".All(ctx)") {
		t.Fatalf("missing .All(ctx), got:\n%s", out)
	}
	// Check count init
	if !strings.Contains(out, "count := int64(0)") {
		t.Fatalf("missing count := 0, got:\n%s", out)
	}
	// Check for loop
	if !strings.Contains(out, "for _, user := range users {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	// Check emit
	if !strings.Contains(out, "EmitUserNotified") {
		t.Fatalf("missing EmitUserNotified, got:\n%s", out)
	}
	if !strings.Contains(out, "UserNotifiedEvent{") {
		t.Fatalf("missing UserNotifiedEvent{, got:\n%s", out)
	}
	if !strings.Contains(out, "UserId: user.Id") {
		t.Fatalf("missing UserId: user.Id, got:\n%s", out)
	}
	if !strings.Contains(out, "Message: message") {
		t.Fatalf("missing Message: message, got:\n%s", out)
	}
	// Check count increment
	if !strings.Contains(out, "count += 1") {
		t.Fatalf("missing count += 1, got:\n%s", out)
	}
	// Check return — count is plain val not model query, api returns Int → AppendSvarint
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, count)") {
		t.Fatalf("missing AppendSvarint(count), got:\n%s", out)
	}
}

// ═══════════════════════════════════════════════════════════════════════════════
// B. Mixed expression tests (newCompiler + compileExpr/compileStmt)
// ═══════════════════════════════════════════════════════════════════════════════

// TestCompileNestedForWithBreak — for with if/break inside
func TestCompileNestedForWithBreak(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.IfStmt{
				Condition: &ast.BinaryExpr{
					Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "item"}, Field: "done"},
					Op:    "==",
					Right: &ast.Literal{Kind: token.True, Value: "true"},
				},
				Then: &ast.Block{Stmts: []ast.Stmt{
					&ast.BreakStmt{},
				}},
			},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, item := range items {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	if !strings.Contains(out, "if item.Done == true {") {
		t.Fatalf("missing if condition, got:\n%s", out)
	}
	if !strings.Contains(out, "break") {
		t.Fatalf("missing break, got:\n%s", out)
	}
}

// TestCompileForWithContinue — for with continue
func TestCompileForWithContinue(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "user",
		Collection: &ast.Ident{Name: "users"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.IfStmt{
				Condition: &ast.BinaryExpr{
					Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "active"},
					Op:    "==",
					Right: &ast.Literal{Kind: token.False, Value: "false"},
				},
				Then: &ast.Block{Stmts: []ast.Stmt{
					&ast.ContinueStmt{},
				}},
			},
			&ast.ExprStmt{Expr: &ast.CallExpr{
				Func: &ast.Ident{Name: "process"},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "user"}}},
			}},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, user := range users {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	if !strings.Contains(out, "continue") {
		t.Fatalf("missing continue, got:\n%s", out)
	}
	if !strings.Contains(out, "process(user)") {
		t.Fatalf("missing process call after continue block, got:\n%s", out)
	}
}

// TestCompileWhenAsStatement — when used inside an if body
func TestCompileWhenAsStatement(t *testing.T) {
	c := newCompiler(nil)
	whenExpr := &ast.WhenExpr{
		Subject: &ast.Ident{Name: "status"},
		Branches: []*ast.WhenBranch{
			{Condition: &ast.Literal{Kind: token.String, Value: "ACTIVE"}, Body: &ast.Literal{Kind: token.Int, Value: "1"}},
			{Condition: &ast.Literal{Kind: token.String, Value: "INACTIVE"}, Body: &ast.Literal{Kind: token.Int, Value: "0"}},
		},
		Else: &ast.Literal{Kind: token.Int, Value: "-1"},
	}
	c.compileStmt(&ast.ValStmt{Name: "code", Value: whenExpr})
	out := compilerOut(c)
	if !strings.Contains(out, "code :=") {
		t.Fatalf("missing code :=, got:\n%s", out)
	}
	if !strings.Contains(out, "switch status") {
		t.Fatalf("missing switch, got:\n%s", out)
	}
	if !strings.Contains(out, `case "ACTIVE"`) {
		t.Fatalf("missing case ACTIVE, got:\n%s", out)
	}
	if !strings.Contains(out, `case "INACTIVE"`) {
		t.Fatalf("missing case INACTIVE, got:\n%s", out)
	}
	if !strings.Contains(out, "default:") {
		t.Fatalf("missing default, got:\n%s", out)
	}
}

// TestCompileTemplateStringComplex — template with expressions
func TestCompileTemplateStringComplex(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.TemplateString{Parts: []ast.Expr{
		&ast.Literal{Kind: token.String, Value: "User "},
		&ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "name"},
		&ast.Literal{Kind: token.String, Value: " has "},
		&ast.Ident{Name: "count"},
		&ast.Literal{Kind: token.String, Value: " posts"},
	}})
	if !strings.Contains(got, `"User "`) {
		t.Fatalf("missing literal part, got:\n%s", got)
	}
	if !strings.Contains(got, "_sb.WriteString(") {
		t.Fatalf("missing _sb.WriteString calls, got:\n%s", got)
	}
	if !strings.Contains(got, "user.Name") {
		t.Fatalf("missing user.Name, got:\n%s", got)
	}
	if !strings.Contains(got, "count") {
		t.Fatalf("missing count, got:\n%s", got)
	}
	if !strings.Contains(got, `" posts"`) {
		t.Fatalf("missing posts literal, got:\n%s", got)
	}
	// Check strings.Builder pattern
	if !strings.Contains(got, "strings.Builder") {
		t.Fatalf("missing strings.Builder, got:\n%s", got)
	}
}

// TestCompileListWithExpressions — [user.id, user.id + 1, 42]
func TestCompileListWithExpressions(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ListExpr{Items: []ast.Expr{
		&ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"},
		&ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"},
			Op:    "+",
			Right: &ast.Literal{Kind: token.Int, Value: "1"},
		},
		&ast.Literal{Kind: token.Int, Value: "42"},
	}})
	if !strings.Contains(got, "[]any{") {
		t.Fatalf("missing []any{, got:\n%s", got)
	}
	if !strings.Contains(got, "user.Id") {
		t.Fatalf("missing user.Id, got:\n%s", got)
	}
	if !strings.Contains(got, "user.Id + 1") {
		t.Fatalf("missing user.Id + 1, got:\n%s", got)
	}
	if !strings.Contains(got, "42") {
		t.Fatalf("missing 42, got:\n%s", got)
	}
}

// TestCompileAssignCompound — count += 1, total -= price
func TestCompileAssignCompound(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "count"},
		Op:     "+=",
		Value:  &ast.Literal{Kind: token.Int, Value: "1"},
	})
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "total"},
		Op:     "-=",
		Value:  &ast.Ident{Name: "price"},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "count += 1") {
		t.Fatalf("missing count += 1, got:\n%s", out)
	}
	if !strings.Contains(out, "total -= price") {
		t.Fatalf("missing total -= price, got:\n%s", out)
	}
}

// TestCompileTransactionWithModelOps — tx { create + update }
func TestCompileTransactionWithModelOps(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	got := c.compileExpr(&ast.TransactionExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "create"},
					Args: []*ast.NamedArg{
						{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "lin"}},
					},
				},
			},
			&ast.AssignStmt{
				Target: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "active"},
				Op:     "=",
				Value:  &ast.Literal{Kind: token.True, Value: "true"},
			},
		}},
	})
	if !strings.Contains(got, "app.Tx(ctx, func(app *App) error {") {
		t.Fatalf("missing Tx wrapper, got:\n%s", got)
	}
	if !strings.Contains(got, "app.User.Create()") {
		t.Fatalf("missing Create(), got:\n%s", got)
	}
	if !strings.Contains(got, `.SetName("lin")`) {
		t.Fatalf("missing SetName, got:\n%s", got)
	}
	if !strings.Contains(got, "user.Active = true") {
		t.Fatalf("missing assignment, got:\n%s", got)
	}
	if !strings.Contains(got, "return nil") {
		t.Fatalf("missing return nil, got:\n%s", got)
	}
}

// TestCompileAsyncFireAndForget — async { emit ... }
func TestCompileAsyncFireAndForget(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.AsyncExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.EmitStmt{
				EventName: "EmailSent",
				Args: []*ast.NamedArg{
					{Name: "to", Value: &ast.Ident{Name: "email"}},
				},
			},
		}},
	})
	if !strings.Contains(got, "api.RunAsyncTask(func() {") {
		t.Fatalf("missing asynchronous task boundary, got:\n%s", got)
	}
	if !strings.Contains(got, "EmitEmailSent") {
		t.Fatalf("missing EmitEmailSent, got:\n%s", got)
	}
	if !strings.Contains(got, "EmailSentEvent{") {
		t.Fatalf("missing EmailSentEvent{, got:\n%s", got)
	}
	if !strings.Contains(got, "To: email") {
		t.Fatalf("missing To: email, got:\n%s", got)
	}
}

// TestCompileAwaitParallelQueries — await with multiple model queries → errgroup
func TestCompileAwaitParallelQueries(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {Name: "User"},
		"Post": {Name: "Post"},
	}
	c := newCompiler(models)
	// await { val user = User.find(id); val posts = Post.where(...).all() }
	c.compileStmt(&ast.ExprStmt{Expr: &ast.AwaitExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
					Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "id"}}},
				},
			},
			&ast.ValStmt{
				Name: "posts",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
							Args: []*ast.NamedArg{},
						},
						Field: "all",
					},
					Args: []*ast.NamedArg{},
				},
			},
		}},
	}})
	out := compilerOut(c)
	// Standalone await keeps typed task slots inside its own lexical scope.
	if !strings.Contains(out, " *User") {
		t.Fatalf("missing var user *User, got:\n%s", out)
	}
	if !strings.Contains(out, " []*Post") {
		t.Fatalf("missing var posts []*Post, got:\n%s", out)
	}
	// Should use errgroup
	if !strings.Contains(out, "api.NewTaskGroup(ctx)") {
		t.Fatalf("missing errgroup, got:\n%s", out)
	}
	if !strings.Contains(out, "g.Go(func() error {") {
		t.Fatalf("missing g.Go, got:\n%s", out)
	}
	// Should use gctx instead of ctx inside goroutines
	if !strings.Contains(out, "gctx") {
		t.Fatalf("missing gctx, got:\n%s", out)
	}
	// Should wait and check error
	if !strings.Contains(out, "g.Wait()") {
		t.Fatalf("missing g.Wait(), got:\n%s", out)
	}
	if _, leaked := c.vars["user"]; leaked {
		t.Error("await user binding leaked into its parent")
	}
	if _, leaked := c.vars["posts"]; leaked {
		t.Error("await posts binding leaked into its parent")
	}
}

func TestCompileAwaitDestructuringBindsParallelResults(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {Name: "User"},
		"Post": {Name: "Post"},
	}
	c := newCompiler(models)
	user := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
		Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "id"}}},
	}
	posts := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
			},
			Field: "all",
		},
	}
	c.compileStmt(&ast.ValStmt{
		Names: []string{"user", "posts"},
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: user},
			&ast.ExprStmt{Expr: posts},
		}}},
	})
	out := compilerOut(c)
	for _, want := range []string{
		"var user *User",
		"var posts []*Post",
		"ctx := gctx",
		"_awaitValue, err := app.User.Where(UserWhere.Id.Eq(id)).FirstRequired(ctx)",
		"user = _awaitValue",
		"_awaitValue, err := app.Post.Where().All(ctx)",
		"posts = _awaitValue",
		"if err := g.Wait(); err != nil",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("destructured await missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, " := \n") {
		t.Fatalf("destructured await emitted an empty declaration:\n%s", out)
	}
}

func TestCompileAwaitSingleExpressionBinding(t *testing.T) {
	c := newCompiler(makeModels("User"))
	c.compileStmt(&ast.ValStmt{
		Name: "user",
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
				Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "id"}}},
			}},
		}}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "var user *User") || !strings.Contains(out, "ctx := gctx") || !strings.Contains(out, "_awaitValue, err := app.User.Where(UserWhere.Id.Eq(id)).FirstRequired(ctx)") || !strings.Contains(out, "user = _awaitValue") {
		t.Fatalf("single-expression await binding was not compiled:\n%s", out)
	}
}

func TestCompileAwaitValueBinding(t *testing.T) {
	c := newCompiler(nil)
	value := &ast.Literal{Kind: token.Int, Value: "7"}
	value.SetTypeTag("Int")
	c.compileStmt(&ast.ValStmt{
		Name: "answer",
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: value},
		}}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "var answer int64") || !strings.Contains(out, "answer = 7") {
		t.Fatalf("await value binding was not strongly typed:\n%s", out)
	}
}

func TestCompileAwaitBindingsIgnoreInvalidRecoveryNodes(t *testing.T) {
	c := newCompiler(nil)
	c.compileAwaitBindings(&ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		nil,
		&ast.ExprStmt{},
	}}}, []string{"value"})
	if out := compilerOut(c); !strings.Contains(out, "api.NewTaskGroup(ctx)") {
		t.Fatalf("recovered await block was not emitted:\n%s", out)
	}
}

func TestCompileAwaitBindingsRejectExtraExpressions(t *testing.T) {
	c := newCompiler(nil)
	c.compileAwaitBindings(&ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "1"}},
		&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "2"}},
	}}}, []string{"value"})
	if out := compilerOut(c); out != "" {
		t.Fatalf("invalid await mismatch emitted partial code:\n%s", out)
	}
}

func TestGoTypeForAwaitValue(t *testing.T) {
	tests := []struct {
		name  string
		value valType
		want  string
	}{
		{name: "model", value: valType{name: "User", isModel: true}, want: "*User"},
		{name: "model value", value: valType{name: "User", isModel: true, isValue: true}, want: "User"},
		{name: "model list", value: valType{name: "User", isModel: true, isList: true}, want: "[]*User"},
		{name: "primitive", value: valType{name: "Int"}, want: "int64"},
		{name: "primitive list", value: valType{name: "String", isList: true}, want: "[]string"},
		{name: "nullable primitive", value: valType{name: "Int", nullable: true}, want: "*int64"},
		{name: "bytes", value: valType{name: "Bytes"}, want: "[]byte"},
		{name: "nullable bytes", value: valType{name: "Bytes", nullable: true}, want: "*[]byte"},
		{name: "nullable JSON", value: valType{name: "JSON", nullable: true}, want: "*json.RawMessage"},
		{name: "typed channel", value: valType{name: "Channel", isChan: true, typeRef: &ast.TypeRef{Name: "Channel", TypeArgs: []*ast.TypeRef{{Name: "Int"}}}}, want: "chan int64"},
		{name: "nullable list", value: valType{name: "String", isList: true, nullable: true}, want: "[]string"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := goTypeForValType(test.value); got != test.want {
				t.Fatalf("go type = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCompileAwaitAggregateUsesGroupContext(t *testing.T) {
	c := newCompiler(makeModels("Task"))
	where := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Task"}, Field: "where"},
	}
	lambda := &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "storyPoints"}},
	}}}
	sum := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: where, Field: "sum"},
		Args: []*ast.NamedArg{{Value: lambda}},
	}
	c.compileStmt(&ast.ValStmt{
		Name: "points",
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: sum},
		}}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "ctx := gctx") || !strings.Contains(out, `.Sum(ctx, "\"story_points\"")`) {
		t.Fatalf("await aggregate did not use group context:\n%s", out)
	}
}

func TestCompileAwaitFusesCompatibleAggregates(t *testing.T) {
	models := makeModels("Task")
	c := newCompiler(models)
	c.enums = map[string]bool{"TaskStatus": true}

	projectFilter := func() ast.Expr {
		return &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "projectId"},
			Op:    "==",
			Right: &ast.Ident{Name: "projectId"},
		}
	}
	statusFilter := func(status string) ast.Expr {
		return &ast.BinaryExpr{
			Left: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "status"}, Op: "==",
			Right: &ast.MemberExpr{Object: &ast.Ident{Name: "TaskStatus"}, Field: status},
		}
	}

	c.compileStmt(&ast.ValStmt{
		Names: []string{"total", "completed", "review"},
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", projectFilter())},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", projectFilter(), statusFilter("DONE"))},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", projectFilter(), statusFilter("IN_REVIEW"))},
		}}},
	})

	out := compilerOut(c)
	if strings.Count(out, ".AggregateBatch(gctx,") != 1 || strings.Contains(out, ".Count(gctx)") {
		t.Fatalf("compatible aggregates were not fused:\n%s", out)
	}
	if strings.Count(out, "TaskWhere.ProjectId.Eq(projectId)") != 1 {
		t.Fatalf("common predicate was not hoisted exactly once:\n%s", out)
	}
	for _, want := range []string{
		"lux.AggregateSpec{Function: lux.AggregateCount}",
		"Conditions: []lux.Condition{TaskWhere.Status.Eq(string(TaskStatusDONE))}",
		"Conditions: []lux.Condition{TaskWhere.Status.Eq(string(TaskStatusIN_REVIEW))}",
		"total = _luxoAggregates1[0]",
		"completed = _luxoAggregates1[1]",
		"review = _luxoAggregates1[2]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("fused aggregate output missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "g.Go(func() error {") != 1 {
		t.Fatalf("one fused aggregate group should use one goroutine:\n%s", out)
	}
}

func TestCompileAwaitFusesScalarAggregateFunctions(t *testing.T) {
	c := newCompiler(makeModels("Task"))
	c.compileStmt(&ast.ValStmt{
		Names: []string{"count", "sum", "average", "minimum", "maximum"},
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "")},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "sum", "storyPoints")},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "avg", "storyPoints")},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "min", "storyPoints")},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "max", "storyPoints")},
		}}},
	})

	out := compilerOut(c)
	for _, want := range []string{
		"Function: lux.AggregateCount",
		"Function: lux.AggregateSum, Column: \"\\\"story_points\\\"\"",
		"Function: lux.AggregateAvg, Column: \"\\\"story_points\\\"\"",
		"Function: lux.AggregateMin, Column: \"\\\"story_points\\\"\"",
		"Function: lux.AggregateMax, Column: \"\\\"story_points\\\"\"",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("fused scalar aggregates missing %q:\n%s", want, out)
		}
	}
}

func TestCompileAwaitAggregateFusionFallsBackSafely(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*compiler)
		exprs []ast.Expr
	}{
		{
			name: "different models",
			exprs: []ast.Expr{
				modelAggregateCall("Task", "count", ""),
				modelAggregateCall("Project", "count", ""),
			},
		},
		{
			name: "volatile predicate",
			exprs: []ast.Expr{
				modelAggregateCall("Task", "count", "", &ast.BinaryExpr{Left: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "createdAt"}, Op: ">", Right: &ast.CallExpr{Func: &ast.Ident{Name: "now"}}}),
				modelAggregateCall("Task", "count", ""),
			},
		},
		{
			name: "scoped API",
			setup: func(c *compiler) {
				c.api.Directives = []*ast.Directive{{Name: "scope"}}
			},
			exprs: []ast.Expr{
				modelAggregateCall("Task", "count", ""),
				modelAggregateCall("Task", "count", ""),
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := newCompiler(makeModels("Task", "Project"))
			if test.setup != nil {
				test.setup(c)
			}
			stmts := make([]ast.Stmt, len(test.exprs))
			for index, expr := range test.exprs {
				stmts[index] = &ast.ExprStmt{Expr: expr}
			}
			c.compileStmt(&ast.ValStmt{Names: []string{"left", "right"}, Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: stmts}}})
			out := compilerOut(c)
			if strings.Contains(out, ".AggregateBatch(") || strings.Count(out, "ctx := gctx") != 2 || strings.Count(out, ".Count(ctx)") != 2 {
				t.Fatalf("unsafe aggregates must retain independent execution:\n%s", out)
			}
		})
	}
}

func TestAwaitAggregateRejectsRemoteModel(t *testing.T) {
	c := newCompiler(makeModels("Task"))
	c.generator = mustNewGenerator(t, GeneratorConfig{Events: &EventContext{ModelModule: map[string]string{"Task": "task"}}})
	c.api.Pos.File = "origin/project.luxo"
	task := c.newAwaitTask("total", modelAggregateCall("Task", "count", ""))
	if _, ok := c.awaitAggregate(0, task); ok {
		t.Fatal("remote model aggregate was accepted for local SQL fusion")
	}
}

func TestAggregateTerminalRejectsInvalidShapes(t *testing.T) {
	invalid := []chainLink{
		{method: "count", args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "1"}}}},
		{method: "sum"},
		{method: "sum", args: []*ast.NamedArg{{Value: &ast.Ident{Name: "notALambda"}}}},
		{method: "all"},
	}
	for _, link := range invalid {
		if _, ok := aggregateTerminal(link); ok {
			t.Fatalf("invalid aggregate terminal was accepted: %+v", link)
		}
	}
}

func TestAwaitAggregateConditionSafety(t *testing.T) {
	c := newCompiler(makeModels("Task"))
	named := &ast.NamedArg{Name: "projectId", Value: &ast.Ident{Name: "projectId"}}
	condition, ok := c.awaitAggregateCondition("Task", named)
	if !ok || condition != "TaskWhere.ProjectId.Eq(projectId)" {
		t.Fatalf("named aggregate condition = %q, %v", condition, ok)
	}
	for _, arg := range []*ast.NamedArg{
		nil,
		{Value: &ast.Ident{Name: "notAComparison"}},
	} {
		if _, ok := c.awaitAggregateCondition("Task", arg); ok {
			t.Fatalf("unsafe aggregate condition was accepted: %+v", arg)
		}
	}
	if _, ok := c.awaitAggregateConditions("Task", []chainLink{{method: "orderBy"}}); ok {
		t.Fatal("non-where query modifier was accepted for aggregate fusion")
	}
}

func TestStableAggregateConditionShapes(t *testing.T) {
	field := &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "priority"}
	valid := &ast.NamedArg{Value: &ast.BinaryExpr{Left: field, Op: ">=", Right: &ast.UnaryExpr{Op: "-", Value: &ast.Literal{Kind: token.Int, Value: "1"}}}}
	if !stableAggregateCondition(valid) {
		t.Fatal("stable comparison was rejected")
	}
	for _, arg := range []*ast.NamedArg{
		{Name: "value", Value: &ast.CallExpr{Func: &ast.Ident{Name: "now"}}},
		{Value: &ast.BinaryExpr{Left: field, Op: "+", Right: &ast.Literal{Kind: token.Int, Value: "1"}}},
		{Value: &ast.BinaryExpr{Left: &ast.Literal{Kind: token.Int, Value: "1"}, Op: "==", Right: &ast.Literal{Kind: token.Int, Value: "1"}}},
	} {
		if stableAggregateCondition(arg) {
			t.Fatalf("unstable condition was accepted: %+v", arg)
		}
	}
	for _, expr := range []ast.Expr{
		&ast.Ident{},
		&ast.Literal{Kind: token.Int, Value: "1"},
		&ast.MemberExpr{Object: &ast.Ident{Name: "model"}},
		&ast.MemberExpr{Object: &ast.Ident{Name: "it"}},
	} {
		if aggregateFieldReference(expr) {
			t.Fatalf("invalid aggregate field reference was accepted: %+v", expr)
		}
	}
	if !aggregateFieldReference(&ast.Ident{Name: "priority"}) {
		t.Fatal("identifier field reference was rejected")
	}
	if stableAggregateValue(&ast.UnaryExpr{Op: "!", Value: &ast.Ident{Name: "flag"}}) || stableAggregateValue(&ast.CallExpr{Func: &ast.Ident{Name: "now"}}) {
		t.Fatal("volatile aggregate value was accepted")
	}
	if !stableAggregateValue(&ast.MemberExpr{Object: &ast.Ident{Name: "request"}, Field: "limit"}) {
		t.Fatal("stable member value was rejected")
	}
}

func TestCommonAggregateConditionsPreservesMultiplicity(t *testing.T) {
	tasks := []awaitAggregate{
		{conditions: []string{"project", "project", "status"}},
		{conditions: []string{"project", "priority"}},
	}
	common := commonAggregateConditions(tasks)
	if len(common) != 1 || common[0] != "project" {
		t.Fatalf("common conditions = %v", common)
	}
}

func BenchmarkCompileAwaitAggregateFusion(b *testing.B) {
	models := makeModels("Task")
	statement := &ast.ValStmt{
		Names: []string{"total", "completed", "cancelled", "review", "critical"},
		Value: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "")},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", aggregateFieldEquals("status", "DONE"))},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", aggregateFieldEquals("status", "CANCELLED"))},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", aggregateFieldEquals("status", "IN_REVIEW"))},
			&ast.ExprStmt{Expr: modelAggregateCall("Task", "count", "", aggregateFieldEquals("priority", "CRITICAL"))},
		}}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c := newCompiler(models)
		c.compileStmt(statement)
	}
}

func aggregateFieldEquals(field, value string) ast.Expr {
	return &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: field},
		Op:    "==",
		Right: &ast.Literal{Kind: token.String, Value: value},
	}
}

func modelAggregateCall(model, function, column string, conditions ...ast.Expr) ast.Expr {
	var receiver ast.Expr = &ast.Ident{Name: model}
	for _, condition := range conditions {
		receiver = &ast.CallExpr{
			Func: &ast.MemberExpr{Object: receiver, Field: "where"},
			Args: []*ast.NamedArg{{Value: condition}},
		}
	}
	args := []*ast.NamedArg(nil)
	if column != "" {
		args = []*ast.NamedArg{{Value: &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: column}},
		}}}}}
	}
	return &ast.CallExpr{Func: &ast.MemberExpr{Object: receiver, Field: function}, Args: args}
}

// TestCompileAwaitNoVals — await with no val statements → sequential
func TestCompileAwaitNoVals(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{Expr: &ast.AwaitExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.Ident{Name: "doSomething"}},
		}},
	}})
	out := compilerOut(c)
	if strings.Contains(out, "api.NewTaskGroup") {
		t.Fatalf("should not use errgroup for non-val stmts, got:\n%s", out)
	}
	if !strings.Contains(out, "doSomething") {
		t.Fatalf("missing sequential stmt, got:\n%s", out)
	}
}

// TestCompileAwaitNonQueryVal — await with non-model-query val → no error handling
func TestCompileAwaitNonQueryVal(t *testing.T) {
	c := newCompiler(nil)
	value := &ast.Literal{Kind: token.Int, Value: "42"}
	value.SetTypeTag("Int")
	c.compileStmt(&ast.ExprStmt{Expr: &ast.AwaitExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{
				Name:  "x",
				Value: value,
			},
		}},
	}})
	out := compilerOut(c)
	if !strings.Contains(out, " int64") {
		t.Fatalf("missing var declaration, got:\n%s", out)
	}
	if !strings.Contains(out, "int64(42)") {
		t.Fatalf("missing assignment, got:\n%s", out)
	}
	if !strings.Contains(out, "return nil") {
		t.Fatalf("missing return nil in non-query task, got:\n%s", out)
	}
}

// TestCompileElvisWithThrow — user ?: throw error.NotFound
func TestCompileElvisWithThrow(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left: &ast.Ident{Name: "user"},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{
				Object: &ast.Ident{Name: "error"},
				Field:  "notFound",
			}},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if user == nil {") {
		t.Fatalf("missing nil check, got:\n%s", out)
	}
	if !strings.Contains(out, "return errors.NotFound") {
		t.Fatalf("missing return errors.NotFound, got:\n%s", out)
	}
}

// TestCompileChainedModelOps — User.where(...).select(...).first()
func TestCompileChainedModelOps(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	// User.where(it.id == id).select(...).first()
	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
				Op:    "==",
				Right: &ast.Ident{Name: "id"},
			},
		}},
	}
	selectCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "select"},
		Args: nil,
	}
	firstCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: selectCall, Field: "first"},
		Args: nil,
	}
	got := c.compileExpr(firstCall)
	if !strings.Contains(got, "app.User.Where(UserWhere.Id.Eq(id))") {
		t.Fatalf("missing where clause, got:\n%s", got)
	}
	if !strings.Contains(got, ".Select(selectUserSQLColumns(req.Select)...)") {
		t.Fatalf("missing select, got:\n%s", got)
	}
	if !strings.Contains(got, ".First(ctx)") {
		t.Fatalf("missing .First(ctx), got:\n%s", got)
	}
}

// TestCompileModelCountExpr — User.where(...).count()
func TestCompileModelCountExpr(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{{
					Value: &ast.BinaryExpr{
						Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "active"},
						Op:    "==",
						Right: &ast.Literal{Kind: token.True, Value: "true"},
					},
				}},
			},
			Field: "count",
		},
	})
	if !strings.Contains(got, "app.User.Where(UserWhere.Active.Eq(true))") {
		t.Fatalf("missing where clause, got:\n%s", got)
	}
	if !strings.Contains(got, ".Count(ctx)") {
		t.Fatalf("missing .Count(ctx), got:\n%s", got)
	}
}

// TestCompileModelDeleteExpr — User.where(...).delete()
func TestCompileModelDeleteExpr(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{{
					Value: &ast.BinaryExpr{
						Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
						Op:    "==",
						Right: &ast.Literal{Kind: token.Int, Value: "5"},
					},
				}},
			},
			Field: "delete",
		},
	})
	if !strings.Contains(got, "app.User.Where(UserWhere.Id.Eq(5))") {
		t.Fatalf("missing where clause, got:\n%s", got)
	}
	if !strings.Contains(got, ".Delete(ctx)") {
		t.Fatalf("missing .Delete(ctx), got:\n%s", got)
	}
}

// TestCompileModelUpdateExpr — User.where(...).update(name: "new")
func TestCompileModelUpdateExpr(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)

	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{{
					Value: &ast.BinaryExpr{
						Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"},
						Op:    "==",
						Right: &ast.Ident{Name: "id"},
					},
				}},
			},
			Field: "update",
		},
		Args: []*ast.NamedArg{
			{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "new"}},
		},
	})
	if !strings.Contains(got, "app.User.Where(UserWhere.Id.Eq(id))") {
		t.Fatalf("missing where clause, got:\n%s", got)
	}
	if !strings.Contains(got, `.updatePrepared(ctx, lux.SetField{Col: "\"name\""`) {
		t.Fatalf("missing .Update with SetField, got:\n%s", got)
	}
}

// TestCompileNestedIf — if inside if
func TestCompileNestedIf(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.IfStmt{
		Condition: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "x"},
			Op:    ">",
			Right: &ast.Literal{Kind: token.Int, Value: "0"},
		},
		Then: &ast.Block{Stmts: []ast.Stmt{
			&ast.IfStmt{
				Condition: &ast.BinaryExpr{
					Left:  &ast.Ident{Name: "x"},
					Op:    "<",
					Right: &ast.Literal{Kind: token.Int, Value: "100"},
				},
				Then: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.CallExpr{
						Func: &ast.Ident{Name: "doWork"},
						Args: nil,
					}},
				}},
			},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if x > 0 {") {
		t.Fatalf("missing outer if, got:\n%s", out)
	}
	if !strings.Contains(out, "if x < 100 {") {
		t.Fatalf("missing inner if, got:\n%s", out)
	}
	if !strings.Contains(out, "doWork()") {
		t.Fatalf("missing doWork(), got:\n%s", out)
	}
}

// TestCompileIfWithElvisGuard — if + elvis in same body
func TestCompileIfWithElvisGuard(t *testing.T) {
	c := newCompiler(nil)
	// First: elvis guard
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left:  &ast.Ident{Name: "data"},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "badRequest"}},
		},
	})
	// Then: if check
	c.compileStmt(&ast.IfStmt{
		Condition: &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "data"}, Field: "valid"},
			Op:    "==",
			Right: &ast.Literal{Kind: token.True, Value: "true"},
		},
		Then: &ast.Block{Stmts: []ast.Stmt{
			&ast.ReturnStmt{Value: &ast.Ident{Name: "data"}},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if data == nil {") {
		t.Fatalf("missing elvis guard, got:\n%s", out)
	}
	if !strings.Contains(out, "return errors.BadRequest") {
		t.Fatalf("missing throw, got:\n%s", out)
	}
	if !strings.Contains(out, "if data.Valid == true {") {
		t.Fatalf("missing if condition, got:\n%s", out)
	}
}

// TestCompileObjectExprFields — { name: "lin", age: 18, active: true }
func TestCompileObjectExprFields(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ObjectExpr{Fields: []*ast.NamedArg{
		{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "lin"}},
		{Name: "age", Value: &ast.Literal{Kind: token.Int, Value: "18"}},
		{Name: "active", Value: &ast.Literal{Kind: token.True, Value: "true"}},
	}})
	if !strings.Contains(got, `Name: "lin"`) {
		t.Fatalf("missing Name field, got:\n%s", got)
	}
	if !strings.Contains(got, "Age: 18") {
		t.Fatalf("missing Age field, got:\n%s", got)
	}
	if !strings.Contains(got, "Active: true") {
		t.Fatalf("missing Active field, got:\n%s", got)
	}
}

// TestCompileReturnList — return [1, 2, 3]
func TestCompileReturnList(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{Name: "getIds", ReturnType: &ast.TypeRef{Name: "Int", IsList: true}}
	c.compileStmt(&ast.ReturnStmt{
		Value: &ast.ListExpr{Items: []ast.Expr{
			&ast.Literal{Kind: token.Int, Value: "1"},
			&ast.Literal{Kind: token.Int, Value: "2"},
			&ast.Literal{Kind: token.Int, Value: "3"},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "[]int64{1, 2, 3}") {
		t.Fatalf("missing typed list literal, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendArrayHeader(req.Buf.B, len([]int64{1, 2, 3}))") {
		t.Fatalf("missing canonical list encoding, got:\n%s", out)
	}
}

func TestCompileReturnListVariableUsesDeclaredReturnElementType(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{Name: "getIds", ReturnType: &ast.TypeRef{Name: "Int", IsList: true}}
	c.compileStmt(&ast.ValStmt{Name: "ids", Value: &ast.ListExpr{Items: []ast.Expr{
		&ast.Literal{Kind: token.Int, Value: "1"},
		&ast.Literal{Kind: token.Int, Value: "2"},
	}}})
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Ident{Name: "ids"}})
	out := compilerOut(c)
	if !strings.Contains(out, "ids := []int64{1, 2}") || !strings.Contains(out, "for _, v := range ids") {
		t.Fatalf("list variable must remain typed through return:\n%s", out)
	}
}

// ═══════════════════════════════════════════════════════════════════════════════
// C. Edge cases
// ═══════════════════════════════════════════════════════════════════════════════

// TestCompileEmptyBody — API with no statements
func TestCompileEmptyBody(t *testing.T) {
	api := &ast.ApiDecl{
		Name:   "noop",
		Params: nil,
		Body:   &ast.Block{Stmts: nil},
	}
	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()
	if !strings.Contains(out, "func handleNoop(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, "return func(ctx context.Context, req *api.Request) error {") {
		t.Fatalf("missing inner func, got:\n%s", out)
	}
}

// TestCompileMultipleReturns — early return + final return
func TestCompileMultipleReturns(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{Name: "check", ReturnType: &ast.TypeRef{Name: "Boolean"}}
	// if x == 0 { return false }
	c.compileStmt(&ast.IfStmt{
		Condition: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "x"},
			Op:    "==",
			Right: &ast.Literal{Kind: token.Int, Value: "0"},
		},
		Then: &ast.Block{Stmts: []ast.Stmt{
			&ast.ReturnStmt{Value: &ast.Literal{Kind: token.False, Value: "false"}},
		}},
	})
	// return true
	c.compileStmt(&ast.ReturnStmt{Value: &ast.Literal{Kind: token.True, Value: "true"}})
	out := compilerOut(c)
	if !strings.Contains(out, "if x == 0 {") {
		t.Fatalf("missing if, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendBool(req.Buf.B, false)") {
		t.Fatalf("missing early return false, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendBool(req.Buf.B, true)") {
		t.Fatalf("missing final return true, got:\n%s", out)
	}
}

// TestCompileForEmptyBody — for with empty body
func TestCompileForEmptyBody(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "x",
		Collection: &ast.Ident{Name: "items"},
		Body:       &ast.Block{Stmts: nil},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, x := range items {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	if !strings.Contains(out, "}") {
		t.Fatalf("missing closing brace, got:\n%s", out)
	}
}

// TestCompileTemplateStringEmpty — empty template
func TestCompileTemplateStringEmpty(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.TemplateString{Parts: nil})
	if got != `""` {
		t.Fatalf("expected empty string, got %q", got)
	}
}

// TestCompileAssignSimple — x = 5
func TestCompileAssignSimple(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "x"},
		Op:     "=",
		Value:  &ast.Literal{Kind: token.Int, Value: "5"},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "x = 5") {
		t.Fatalf("missing x = 5, got:\n%s", out)
	}
}

// TestCompileParallelProfileAPI — full API with await for parallel queries
func TestCompileParallelProfileAPI(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {Name: "User", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		}},
		"Post": {Name: "Post", Fields: []*ast.FieldDecl{
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		}},
	}

	api := &ast.ApiDecl{
		Name:       "getUserProfile",
		ReturnType: &ast.TypeRef{Name: "User"},
		Params: []*ast.ParamDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// Export await results explicitly; standalone await bindings stay local.
			&ast.ValStmt{Names: []string{"user", "posts"}, Value: &ast.AwaitExpr{
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{
						Expr: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
							Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "id"}}},
						},
					},
					&ast.ExprStmt{
						Expr: &ast.CallExpr{
							Func: &ast.MemberExpr{
								Object: &ast.CallExpr{
									Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
									Args: []*ast.NamedArg{},
								},
								Field: "all",
							},
							Args: []*ast.NamedArg{},
						},
					},
				}},
			}},
			// return user
			&ast.ReturnStmt{Value: &ast.Ident{Name: "user"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	// Should have function signature
	if !strings.Contains(out, "func handleGetUserProfile") {
		t.Fatalf("missing handler func, got:\n%s", out)
	}
	// Should have param extraction
	if !strings.Contains(out, "req.ParamInt") {
		t.Fatalf("missing ParamInt, got:\n%s", out)
	}
	// Should have var declarations
	if !strings.Contains(out, "var user *User") {
		t.Fatalf("missing var user, got:\n%s", out)
	}
	if !strings.Contains(out, "var posts []*Post") {
		t.Fatalf("missing var posts, got:\n%s", out)
	}
	// Should have errgroup
	if !strings.Contains(out, "api.NewTaskGroup") {
		t.Fatalf("missing errgroup, got:\n%s", out)
	}
	// Should use gctx in goroutines
	if !strings.Contains(out, "gctx") {
		t.Fatalf("missing gctx, got:\n%s", out)
	}
	// Should have WriteLuxo for return
	if !strings.Contains(out, "WriteLuxo") {
		t.Fatalf("missing WriteLuxo, got:\n%s", out)
	}
}

// TestCompileForRangeExpr — for i in 0..10 { ... } → C-style for loop
func TestCompileForRangeExpr(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName: "i",
		Collection: &ast.RangeExpr{
			Start: &ast.Literal{Kind: token.Int, Value: "0"},
			End:   &ast.Literal{Kind: token.Int, Value: "10"},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.CallExpr{
				Func: &ast.Ident{Name: "process"},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "i"}}},
			}},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for i := int64(0); i <= 10; i++") {
		t.Fatalf("expected C-style for loop, got:\n%s", out)
	}
	if !strings.Contains(out, "process(i)") {
		t.Fatalf("missing body, got:\n%s", out)
	}
}

// TestCompileForRangeWithExprBounds — for i in start..end
func TestCompileForRangeWithExprBounds(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName: "idx",
		Collection: &ast.RangeExpr{
			Start: &ast.Ident{Name: "offset"},
			End:   &ast.BinaryExpr{Left: &ast.Ident{Name: "offset"}, Op: "+", Right: &ast.Ident{Name: "limit"}},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "var _evaluated1 int64 = offset") || !strings.Contains(out, "var _evaluated2 int64 = offset + limit") ||
		!strings.Contains(out, "for idx, _rangeMore3 := int64(_evaluated1), _evaluated1 <= _evaluated2;") ||
		!strings.Contains(out, "idx, _rangeMore3 = idx + 1, idx < _evaluated2") {
		t.Fatalf("expected range with expr bounds, got:\n%s", out)
	}
}

// TestCompileForAsExpression — val doubled = for item in items { item * 2 }
func TestCompileForAsExpression(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.BinaryExpr{
				Left:  &ast.Ident{Name: "item"},
				Op:    "*",
				Right: &ast.Literal{Kind: token.Int, Value: "2"},
			}},
		}},
	})
	if !strings.Contains(got, "var _result []any") {
		t.Fatalf("missing result slice, got:\n%s", got)
	}
	if !strings.Contains(got, "for _, item := range items") {
		t.Fatalf("missing range loop, got:\n%s", got)
	}
	if !strings.Contains(got, "item * 2") {
		t.Fatalf("missing collected expression, got:\n%s", got)
	}
	if !strings.Contains(got, "_result = append(_result,") {
		t.Fatalf("missing append, got:\n%s", got)
	}
}

// TestCompileForExprWithRange — val squares = for i in 0..5 { i * i }
func TestCompileForExprWithRange(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName: "i",
		Collection: &ast.RangeExpr{
			Start: &ast.Literal{Kind: token.Int, Value: "0"},
			End:   &ast.Literal{Kind: token.Int, Value: "5"},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.BinaryExpr{
				Left:  &ast.Ident{Name: "i"},
				Op:    "*",
				Right: &ast.Ident{Name: "i"},
			}},
		}},
	})
	if !strings.Contains(got, "for i := int64(0); i <= 5; i++") {
		t.Fatalf("expected C-style range in for expr, got:\n%s", got)
	}
	if !strings.Contains(got, "i * i") {
		t.Fatalf("missing expression, got:\n%s", got)
	}
}

// TestCompileForExprEmpty — for in empty → nil
func TestCompileForExprEmpty(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "x",
		Collection: &ast.Ident{Name: "items"},
		Body:       &ast.Block{Stmts: nil},
	})
	if got != "nil" {
		t.Fatalf("expected nil, got %q", got)
	}
}

// TestCompileIntRange — lux.IntRange runtime function
func TestIntRange(t *testing.T) {
	result, err := lux.IntRange(0, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 6 {
		t.Fatalf("IntRange(0,5) len = %d, want 6", len(result))
	}
	if result[0] != 0 || result[5] != 5 {
		t.Errorf("IntRange(0,5) = %v", result)
	}
}

func TestIntRangeReverse(t *testing.T) {
	result, err := lux.IntRange(10, 5)
	if err != nil {
		t.Fatal(err)
	}
	if result != nil {
		t.Errorf("IntRange(10,5) should be nil, got %v", result)
	}
}

func TestIntRangeSingle(t *testing.T) {
	result, err := lux.IntRange(3, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0] != 3 {
		t.Errorf("IntRange(3,3) = %v, want [3]", result)
	}
}

// === ? operator tests ===

func TestCompileValWithQuestion(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ValStmt{
		Name: "x",
		Value: &ast.UnaryExpr{Op: "?", Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "riskyCall"}, Args: []*ast.NamedArg{},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "_result1, err := riskyCall()") || !strings.Contains(out, "x := _result1") {
		t.Fatalf("missing err assignment, got:\n%s", out)
	}
	if !strings.Contains(out, "return err") {
		t.Fatalf("missing error propagation, got:\n%s", out)
	}
}

func TestCompileExprStmtWithQuestion(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{Expr: &ast.UnaryExpr{Op: "?", Value: &ast.CallExpr{
		Func: &ast.Ident{Name: "doSomething"}, Args: []*ast.NamedArg{},
	}}})
	out := compilerOut(c)
	if !strings.Contains(out, "_result1, err := doSomething()") || !strings.Contains(out, "_ = _result1") {
		t.Fatalf("missing inline err check, got:\n%s", out)
	}
}

// === New chain methods ===

func TestCompileChainOrderByDesc(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{
					Object: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
						Args: []*ast.NamedArg{},
					},
					Field: "orderBy",
				},
				Args: []*ast.NamedArg{{Value: &ast.MemberExpr{Object: &ast.Ident{Name: "name"}, Field: "desc"}}},
			},
			Field: "all",
		},
		Args: []*ast.NamedArg{},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, `.OrderBy("\"name\" DESC")`) {
		t.Fatalf("expected OrderBy DESC, got %q", got)
	}
}

func TestCompileChainLimitAll(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{
					Object: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
						Args: []*ast.NamedArg{},
					},
					Field: "limit",
				},
				Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "10"}}},
			},
			Field: "all",
		},
		Args: []*ast.NamedArg{},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, ".Limit(10)") {
		t.Fatalf("expected Limit, got %q", got)
	}
}

func TestCompileModelChainSum(t *testing.T) {
	models := makeModels("Order")
	c := newCompiler(models)
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Order"}, Field: "where"},
				Args: []*ast.NamedArg{},
			},
			Field: "sum",
		},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "total"}}},
	}
	got := c.compileExpr(call)
	if !strings.Contains(got, `.Sum(ctx, "\"total\"")`) {
		t.Fatalf("expected Sum, got %q", got)
	}
}

// ═══════════════════════════════════════════════════════════════════════════════
// D. Real-world mixed scenarios (full compileAPIBody)
// ═══════════════════════════════════════════════════════════════════════════════

// TestCompileTransferAPI — Bank transfer with tx + await + error check:
//
//	api transfer(fromId: Int, toId: Int, amount: Float) {
//	  val from = User.find(fromId)
//	  from ?: throw error.NotFound
//	  tx {
//	    val balance = getBalance(from)?
//	    if balance < amount {
//	      throw InsufficientFunds
//	    }
//	    from.balance -= amount
//	  }
//	  emit TransferCompleted(fromId: fromId, toId: toId, amount: amount)
//	}
func TestCompileTransferAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "transfer",
		Params: []*ast.ParamDecl{
			{Name: "fromId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "toId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "amount", Type: &ast.TypeRef{Name: "Float"}},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val from = User.find(fromId)
			&ast.ValStmt{
				Name: "from",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "fromId"}}},
				},
			},
			// from ?: throw error.NotFound
			&ast.ExprStmt{
				Expr: &ast.ElvisExpr{
					Left:  &ast.Ident{Name: "from"},
					Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "notFound"}},
				},
			},
			// tx { val balance = getBalance(from)?; if balance < amount { throw InsufficientFunds }; from.balance -= amount }
			&ast.ExprStmt{
				Expr: &ast.TransactionExpr{
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ValStmt{
							Name: "balance",
							Value: &ast.UnaryExpr{
								Op: "?",
								Value: &ast.CallExpr{
									Func: &ast.Ident{Name: "getBalance"},
									Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "from"}}},
								},
							},
						},
						&ast.IfStmt{
							Condition: &ast.BinaryExpr{
								Left:  &ast.Ident{Name: "balance"},
								Op:    "<",
								Right: &ast.Ident{Name: "amount"},
							},
							Then: &ast.Block{Stmts: []ast.Stmt{
								&ast.ThrowStmt{
									Error: &ast.Ident{Name: "InsufficientFunds"},
								},
							}},
						},
						&ast.AssignStmt{
							Target: &ast.MemberExpr{Object: &ast.Ident{Name: "from"}, Field: "balance"},
							Op:     "-=",
							Value:  &ast.Ident{Name: "amount"},
						},
					}},
				},
			},
			// emit TransferCompleted(fromId: fromId, toId: toId, amount: amount)
			&ast.EmitStmt{
				EventName: "TransferCompleted",
				Args: []*ast.NamedArg{
					{Name: "fromId", Value: &ast.Ident{Name: "fromId"}},
					{Name: "toId", Value: &ast.Ident{Name: "toId"}},
					{Name: "amount", Value: &ast.Ident{Name: "amount"}},
				},
			},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	// Check function signature
	if !strings.Contains(out, "func handleTransfer(app *App) api.HandlerFunc") {
		t.Fatalf("missing handleTransfer signature, got:\n%s", out)
	}
	// Check param extraction
	if !strings.Contains(out, `req.ParamInt("fromId")`) {
		t.Fatalf("missing ParamInt for fromId, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamInt("toId")`) {
		t.Fatalf("missing ParamInt for toId, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamFloat("amount")`) {
		t.Fatalf("missing ParamFloat for amount, got:\n%s", out)
	}
	// Check find
	if !strings.Contains(out, "app.User.Where(UserWhere.Id.Eq(fromId)).FirstRequired(ctx)") {
		t.Fatalf("missing User.find, got:\n%s", out)
	}
	// Check elvis guard
	if !strings.Contains(out, "if from == nil {") {
		t.Fatalf("missing elvis nil check, got:\n%s", out)
	}
	if !strings.Contains(out, "return errors.NotFound") {
		t.Fatalf("missing throw NotFound, got:\n%s", out)
	}
	// Check transaction
	if !strings.Contains(out, "app.Tx(ctx, func(app *App) error {") {
		t.Fatalf("missing Tx wrapper, got:\n%s", out)
	}
	// Check ? operator inside tx
	if !strings.Contains(out, "_result1, err := getBalance(from)") || !strings.Contains(out, "balance := _result1") {
		t.Fatalf("missing ? operator error propagation, got:\n%s", out)
	}
	// Check if condition
	if !strings.Contains(out, "if balance < amount {") {
		t.Fatalf("missing balance < amount check, got:\n%s", out)
	}
	// Check throw inside if
	if !strings.Contains(out, "return NewInsufficientFunds()") {
		t.Fatalf("missing throw InsufficientFunds, got:\n%s", out)
	}
	// Check compound assignment
	if !strings.Contains(out, "from.Balance -= amount") {
		t.Fatalf("missing from.balance -= amount, got:\n%s", out)
	}
	// Check emit
	if !strings.Contains(out, "EmitTransferCompleted") {
		t.Fatalf("missing EmitTransferCompleted, got:\n%s", out)
	}
	if !strings.Contains(out, "TransferCompletedEvent{") {
		t.Fatalf("missing TransferCompletedEvent, got:\n%s", out)
	}
	if !strings.Contains(out, "FromId: fromId") {
		t.Fatalf("missing FromId arg, got:\n%s", out)
	}
	if !strings.Contains(out, "ToId: toId") {
		t.Fatalf("missing ToId arg, got:\n%s", out)
	}
	if !strings.Contains(out, "Amount: amount") {
		t.Fatalf("missing Amount arg, got:\n%s", out)
	}
}

// TestCompileSearchAPI — Search with orderBy + limit + template string:
//
//	api searchPosts(keyword: String, limit: Int): [Post] {
//	  val posts = Post.where(it.title == keyword).orderBy(views.desc).limit(limit).all()
//	  return posts
//	}
func TestCompileSearchAPI(t *testing.T) {
	models := makeModels("Post")
	api := &ast.ApiDecl{
		Name: "searchPosts",
		Params: []*ast.ParamDecl{
			{Name: "keyword", Type: &ast.TypeRef{Name: "String"}},
			{Name: "limit", Type: &ast.TypeRef{Name: "Int"}},
		},
		ReturnType: &ast.TypeRef{Name: "Post", IsList: true},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val posts = Post.where(it.title == keyword).orderBy(views.desc).limit(limit).all()
			&ast.ValStmt{
				Name: "posts",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{
								Object: &ast.CallExpr{
									Func: &ast.MemberExpr{
										Object: &ast.CallExpr{
											Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
											Args: []*ast.NamedArg{{
												Value: &ast.BinaryExpr{
													Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "title"},
													Op:    "==",
													Right: &ast.Ident{Name: "keyword"},
												},
											}},
										},
										Field: "orderBy",
									},
									Args: []*ast.NamedArg{{Value: &ast.MemberExpr{Object: &ast.Ident{Name: "views"}, Field: "desc"}}},
								},
								Field: "limit",
							},
							Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "limit"}}},
						},
						Field: "all",
					},
				},
			},
			// return posts
			&ast.ReturnStmt{Value: &ast.Ident{Name: "posts"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleSearchPosts(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamString("keyword")`) {
		t.Fatalf("missing ParamString for keyword, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamInt("limit")`) {
		t.Fatalf("missing ParamInt for limit, got:\n%s", out)
	}
	if !strings.Contains(out, "PostWhere.Title.Eq(keyword)") {
		t.Fatalf("missing where clause, got:\n%s", out)
	}
	if !strings.Contains(out, `.OrderBy("\"views\" DESC")`) {
		t.Fatalf("missing OrderBy DESC, got:\n%s", out)
	}
	if !strings.Contains(out, ".Limit(int(limit))") {
		t.Fatalf("missing .Limit(int(limit)), got:\n%s", out)
	}
	if !strings.Contains(out, ".All(ctx)") {
		t.Fatalf("missing .All(ctx), got:\n%s", out)
	}
	// Check return — posts is list model → listJSON
	if !strings.Contains(out, "WriteColumnar") {
		t.Fatalf("missing WriteColumnar, got:\n%s", out)
	}
}

// TestCompileAnalyticsAPI — Aggregation + count + sum:
//
//	api getAnalytics(): Int {
//	  val total = Order.where(it.status == "PAID").count()
//	  val revenue = Order.where(it.status == "PAID").sum(amount)
//	  return total
//	}
func TestCompileAnalyticsAPI(t *testing.T) {
	models := makeModels("Order")
	api := &ast.ApiDecl{
		Name:       "getAnalytics",
		Params:     nil,
		ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val total = Order.where(it.status == "PAID").count()
			&ast.ValStmt{
				Name: "total",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Order"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "status"},
									Op:    "==",
									Right: &ast.Literal{Kind: token.String, Value: "PAID"},
								},
							}},
						},
						Field: "count",
					},
				},
			},
			// val revenue = Order.where(it.status == "PAID").sum(amount)
			&ast.ValStmt{
				Name: "revenue",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Order"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "status"},
									Op:    "==",
									Right: &ast.Literal{Kind: token.String, Value: "PAID"},
								},
							}},
						},
						Field: "sum",
					},
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "amount"}}},
				},
			},
			// return total
			&ast.ReturnStmt{Value: &ast.Ident{Name: "total"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleGetAnalytics(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	// Check count query
	if !strings.Contains(out, `OrderWhere.Status.Eq("PAID")`) {
		t.Fatalf("missing where status PAID, got:\n%s", out)
	}
	if !strings.Contains(out, ".Count(ctx)") {
		t.Fatalf("missing .Count(ctx), got:\n%s", out)
	}
	// Check sum query
	if !strings.Contains(out, `.Sum(ctx, "\"amount\"")`) {
		t.Fatalf("missing .Sum(ctx, amount), got:\n%s", out)
	}
	// Check return — total tracked as Int from count → AppendSvarint
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, total)") {
		t.Fatalf("missing AppendSvarint(total), got:\n%s", out)
	}
}

// TestCompileAsyncNotificationAPI — async fire-and-forget + for loop:
//
//	api notifyAll(message: String) {
//	  val users = User.where(it.active == true).all()
//	  for user in users {
//	    async { emit Notification(userId: user.id, message: message) }
//	  }
//	}
func TestCompileAsyncNotificationAPI(t *testing.T) {
	models := makeModels("User")
	api := &ast.ApiDecl{
		Name: "notifyAll",
		Params: []*ast.ParamDecl{
			{Name: "message", Type: &ast.TypeRef{Name: "String"}},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val users = User.where(it.active == true).all()
			&ast.ValStmt{
				Name: "users",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "active"},
									Op:    "==",
									Right: &ast.Literal{Kind: token.True, Value: "true"},
								},
							}},
						},
						Field: "all",
					},
				},
			},
			// for user in users { async { emit Notification(...) } }
			&ast.ForStmt{
				VarName:    "user",
				Collection: &ast.Ident{Name: "users"},
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.AsyncExpr{
						Body: &ast.Block{Stmts: []ast.Stmt{
							&ast.EmitStmt{
								EventName: "Notification",
								Args: []*ast.NamedArg{
									{Name: "userId", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"}},
									{Name: "message", Value: &ast.Ident{Name: "message"}},
								},
							},
						}},
					}},
				}},
			},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, models, nil)
	out := b.String()

	if !strings.Contains(out, "func handleNotifyAll(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, `req.ParamString("message")`) {
		t.Fatalf("missing ParamString for message, got:\n%s", out)
	}
	if !strings.Contains(out, "UserWhere.Active.Eq(true)") {
		t.Fatalf("missing where active, got:\n%s", out)
	}
	if !strings.Contains(out, ".All(ctx)") {
		t.Fatalf("missing .All(ctx), got:\n%s", out)
	}
	if !strings.Contains(out, "for _, user := range users {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	if !strings.Contains(out, "api.RunAsyncTask(func() {") {
		t.Fatalf("missing asynchronous task boundary, got:\n%s", out)
	}
	if !strings.Contains(out, "EmitNotification") {
		t.Fatalf("missing EmitNotification, got:\n%s", out)
	}
	if !strings.Contains(out, "UserId: user.Id") {
		t.Fatalf("missing UserId: user.Id, got:\n%s", out)
	}
	if !strings.Contains(out, "Message: message") {
		t.Fatalf("missing Message: message, got:\n%s", out)
	}
}

// TestCompileForRangeWithAccumulator — for in range + compound assign:
//
//	api sumRange(): Int {
//	  var total = 0
//	  for i in 1..100 { total += i }
//	  return total
//	}
func TestCompileForRangeWithAccumulator(t *testing.T) {
	api := &ast.ApiDecl{
		Name:       "sumRange",
		Params:     nil,
		ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			// var total = 0
			&ast.ValStmt{
				Name:    "total",
				Value:   &ast.Literal{Kind: token.Int, Value: "0"},
				Mutable: true,
			},
			// for i in 1..100 { total += i }
			&ast.ForStmt{
				VarName: "i",
				Collection: &ast.RangeExpr{
					Start: &ast.Literal{Kind: token.Int, Value: "1"},
					End:   &ast.Literal{Kind: token.Int, Value: "100"},
				},
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.AssignStmt{
						Target: &ast.Ident{Name: "total"},
						Op:     "+=",
						Value:  &ast.Ident{Name: "i"},
					},
				}},
			},
			// return total
			&ast.ReturnStmt{Value: &ast.Ident{Name: "total"}},
		}},
	}

	var b strings.Builder
	compileAPIBody(&b, api, nil, nil)
	out := b.String()

	if !strings.Contains(out, "func handleSumRange(app *App) api.HandlerFunc") {
		t.Fatalf("missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, "total := int64(0)") {
		t.Fatalf("missing total := 0, got:\n%s", out)
	}
	if !strings.Contains(out, "for i := int64(1); i <= 100; i++") {
		t.Fatalf("missing C-style for loop, got:\n%s", out)
	}
	if !strings.Contains(out, "total += i") {
		t.Fatalf("missing total += i, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, total)") {
		t.Fatalf("missing AppendSvarint(total), got:\n%s", out)
	}
}

// ═══════════════════════════════════════════════════════════════════════════════
// E. Feature combination tests (newCompiler)
// ═══════════════════════════════════════════════════════════════════════════════

// TestCompileWhenWithModelQuery — when branches containing model queries
func TestCompileWhenWithModelQuery(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	got := c.compileExpr(&ast.WhenExpr{
		Subject: &ast.Ident{Name: "role"},
		Branches: []*ast.WhenBranch{
			{
				Condition: &ast.Literal{Kind: token.String, Value: "ADMIN"},
				Body: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "role"},
									Op:    "==",
									Right: &ast.Literal{Kind: token.String, Value: "ADMIN"},
								},
							}},
						},
						Field: "count",
					},
				},
			},
		},
		Else: &ast.Literal{Kind: token.Int, Value: "0"},
	})
	got = compilerOut(c) + got
	if !strings.Contains(got, "switch role") {
		t.Fatalf("missing switch, got:\n%s", got)
	}
	if !strings.Contains(got, `case "ADMIN"`) {
		t.Fatalf("missing case ADMIN, got:\n%s", got)
	}
	if !strings.Contains(got, ".Count(ctx)") {
		t.Fatalf("missing .Count(ctx) in when branch, got:\n%s", got)
	}
	if !strings.Contains(got, "default:") {
		t.Fatalf("missing default, got:\n%s", got)
	}
}

// TestCompileLambdaWithForLoop — lambda containing a for loop
func TestCompileLambdaWithForLoop(t *testing.T) {
	assertUntypedLambdaRejected(t, &ast.LambdaExpr{
		Params: []string{"items"},
		Body: &ast.Block{Stmts: []ast.Stmt{&ast.ForStmt{
			VarName: "item", Collection: &ast.Ident{Name: "items"}, Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "process"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "item"}}}}},
			}},
		}}},
	})
}

// TestCompileNestedTransaction — tx containing model create + update
func TestCompileNestedTransaction(t *testing.T) {
	models := makeModels("User", "Post")
	c := newCompiler(models)
	got := c.compileExpr(&ast.TransactionExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			// val user = User.create(name: "alice")
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "create"},
					Args: []*ast.NamedArg{{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "alice"}}},
				},
			},
			// Post.where(it.userId == user.id).update(authorName: user.name)
			&ast.ExprStmt{
				Expr: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
							Args: []*ast.NamedArg{{
								Value: &ast.BinaryExpr{
									Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "userId"},
									Op:    "==",
									Right: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"},
								},
							}},
						},
						Field: "update",
					},
					Args: []*ast.NamedArg{
						{Name: "authorName", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "name"}},
					},
				},
			},
		}},
	})
	if !strings.Contains(got, "app.Tx(ctx, func(app *App) error {") {
		t.Fatalf("missing Tx wrapper, got:\n%s", got)
	}
	if !strings.Contains(got, "app.User.Create()") {
		t.Fatalf("missing User.Create(), got:\n%s", got)
	}
	if !strings.Contains(got, `.SetName("alice")`) {
		t.Fatalf("missing SetName, got:\n%s", got)
	}
	if !strings.Contains(got, "PostWhere.UserId.Eq(user.Id)") {
		t.Fatalf("missing where condition, got:\n%s", got)
	}
	if !strings.Contains(got, ".updatePrepared(ctx,") {
		t.Fatalf("missing Update, got:\n%s", got)
	}
	if !strings.Contains(got, `lux.SetField{Col: "\"author_name\""`) {
		t.Fatalf("missing SetField for authorName, got:\n%s", got)
	}
}

// TestCompileForExprWithTransform — for as expr: val ids = for user in users { user.id }
func TestCompileForExprWithTransform(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "user",
		Collection: &ast.Ident{Name: "users"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "id"}},
		}},
	})
	if !strings.Contains(got, "var _result []any") {
		t.Fatalf("missing result slice, got:\n%s", got)
	}
	if !strings.Contains(got, "for _, user := range users") {
		t.Fatalf("missing range loop, got:\n%s", got)
	}
	if !strings.Contains(got, "user.Id") {
		t.Fatalf("missing user.Id, got:\n%s", got)
	}
	if !strings.Contains(got, "_result = append(_result,") {
		t.Fatalf("missing append, got:\n%s", got)
	}
}

func TestCompileSemanticallyTypedListAndForExpressionsWithoutAny(t *testing.T) {
	c := newCompiler(nil)

	list := &ast.ListExpr{Items: []ast.Expr{
		&ast.Literal{Kind: token.Int, Value: "1"},
		&ast.Literal{Kind: token.Int, Value: "2"},
	}}
	list.SetTypeTag("Int")
	list.SetListType(true)
	if got := c.compileExpr(list); got != "[]int64{1, 2}" {
		t.Fatalf("typed list = %q, want []int64 literal", got)
	}

	forExpr := &ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.Ident{Name: "item"}},
		}},
	}
	forExpr.SetTypeTag("Int")
	forExpr.SetListType(true)
	got := c.compileExpr(forExpr)
	if strings.Contains(got, "any") || !strings.Contains(got, "func() []int64") || !strings.Contains(got, "var _result []int64") {
		t.Fatalf("typed for expression must not generate any:\n%s", got)
	}
}

func TestCompileSemanticallyTypedYieldExpressionWithoutAny(t *testing.T) {
	c := newCompiler(nil)
	forExpr := &ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.YieldExpr{Value: &ast.Ident{Name: "item"}}},
		}},
	}
	forExpr.SetTypeTag("Int")
	forExpr.SetNullable(true)

	got := c.compileExpr(forExpr)
	if strings.Contains(got, "any") || !strings.Contains(got, "func() *int64") {
		t.Fatalf("typed yield expression must return *int64 without any:\n%s", got)
	}
	if !strings.Contains(got, "_yield0 := item") || !strings.Contains(got, "return &_yield0") {
		t.Fatalf("primitive yield must return a stable pointer:\n%s", got)
	}
}

// TestCompileAwaitWithThreeQueries — await with 3 parallel model queries
func TestCompileAwaitWithThreeQueries(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User":  {Name: "User"},
		"Post":  {Name: "Post"},
		"Order": {Name: "Order"},
	}
	c := newCompiler(models)
	c.compileStmt(&ast.ExprStmt{Expr: &ast.AwaitExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
				},
			},
			&ast.ValStmt{
				Name: "posts",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
							Args: []*ast.NamedArg{},
						},
						Field: "all",
					},
				},
			},
			&ast.ValStmt{
				Name: "orderCount",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Order"}, Field: "where"},
							Args: []*ast.NamedArg{},
						},
						Field: "count",
					},
				},
			},
		}},
	}})
	out := compilerOut(c)
	if !strings.Contains(out, " *User") {
		t.Fatalf("missing var user, got:\n%s", out)
	}
	if !strings.Contains(out, " []*Post") {
		t.Fatalf("missing var posts, got:\n%s", out)
	}
	if !strings.Contains(out, " int64") {
		t.Fatalf("missing var orderCount int64, got:\n%s", out)
	}
	// Should have 3 g.Go calls
	count := strings.Count(out, "g.Go(func() error {")
	if count != 3 {
		t.Fatalf("expected 3 g.Go calls, got %d in:\n%s", count, out)
	}
	if !strings.Contains(out, "g.Wait()") {
		t.Fatalf("missing g.Wait(), got:\n%s", out)
	}
}

// TestCompileIfWithQuestionOperator — if + ? in same body
func TestCompileIfWithQuestionOperator(t *testing.T) {
	c := newCompiler(nil)
	// val result = riskyCall()?
	c.compileStmt(&ast.ValStmt{
		Name: "result",
		Value: &ast.UnaryExpr{Op: "?", Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "riskyCall"},
			Args: nil,
		}},
	})
	// if result > 0 { return result }
	c.compileStmt(&ast.IfStmt{
		Condition: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "result"},
			Op:    ">",
			Right: &ast.Literal{Kind: token.Int, Value: "0"},
		},
		Then: &ast.Block{Stmts: []ast.Stmt{
			&ast.ReturnStmt{Value: &ast.Ident{Name: "result"}},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "_result1, err := riskyCall()") || !strings.Contains(out, "result := _result1") {
		t.Fatalf("missing ? err assignment, got:\n%s", out)
	}
	if !strings.Contains(out, "if err != nil") {
		t.Fatalf("missing err check, got:\n%s", out)
	}
	if !strings.Contains(out, "if result > 0 {") {
		t.Fatalf("missing if condition, got:\n%s", out)
	}
}

// TestCompileChainWhereOrderByLimitAll — full chain: where().orderBy().limit().offset().all()
func TestCompileChainWhereOrderByLimitAll(t *testing.T) {
	models := makeModels("Post")
	c := newCompiler(models)
	// Post.where(it.views > 100).orderBy(views.desc).limit(10).offset(20).all()
	whereCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "where"},
		Args: []*ast.NamedArg{{
			Value: &ast.BinaryExpr{
				Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "views"},
				Op:    ">",
				Right: &ast.Literal{Kind: token.Int, Value: "100"},
			},
		}},
	}
	orderByCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: whereCall, Field: "orderBy"},
		Args: []*ast.NamedArg{{Value: &ast.MemberExpr{Object: &ast.Ident{Name: "views"}, Field: "desc"}}},
	}
	limitCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: orderByCall, Field: "limit"},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "10"}}},
	}
	offsetCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: limitCall, Field: "offset"},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "20"}}},
	}
	allCall := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: offsetCall, Field: "all"},
		Args: nil,
	}
	got := c.compileExpr(allCall)
	if !strings.Contains(got, "app.Post.Where(PostWhere.Views.Gt(100))") {
		t.Fatalf("missing where clause, got:\n%s", got)
	}
	if !strings.Contains(got, `.OrderBy("\"views\" DESC")`) {
		t.Fatalf("missing OrderBy, got:\n%s", got)
	}
	if !strings.Contains(got, ".Limit(10)") {
		t.Fatalf("missing Limit, got:\n%s", got)
	}
	if !strings.Contains(got, ".Offset(20)") {
		t.Fatalf("missing Offset, got:\n%s", got)
	}
	if !strings.Contains(got, ".All(ctx)") {
		t.Fatalf("missing All, got:\n%s", got)
	}
}

// TestCompileAssignToMember — user.name = "new" (member assignment)
func TestCompileAssignToMember(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "name"},
		Op:     "=",
		Value:  &ast.Literal{Kind: token.String, Value: "new"},
	})
	out := compilerOut(c)
	if !strings.Contains(out, `user.Name = "new"`) {
		t.Fatalf("missing member assignment, got:\n%s", out)
	}
}

// TestCompileTemplateWithMemberAccess — "Hello ${user.name}, you have ${post.count} posts"
func TestCompileTemplateWithMemberAccess(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.TemplateString{Parts: []ast.Expr{
		&ast.Literal{Kind: token.String, Value: "Hello "},
		&ast.MemberExpr{TypeTagged: ast.TypeTagged{TypeTag: "String"}, Object: &ast.Ident{Name: "user"}, Field: "name"},
		&ast.Literal{Kind: token.String, Value: ", you have "},
		&ast.MemberExpr{TypeTagged: ast.TypeTagged{TypeTag: "Int"}, Object: &ast.Ident{Name: "post"}, Field: "count"},
		&ast.Literal{Kind: token.String, Value: " posts"},
	}})
	if !strings.Contains(got, `"Hello "`) {
		t.Fatalf("missing Hello literal, got:\n%s", got)
	}
	if !strings.Contains(got, "user.Name") {
		t.Fatalf("missing user.Name, got:\n%s", got)
	}
	if !strings.Contains(got, `", you have "`) {
		t.Fatalf("missing middle literal, got:\n%s", got)
	}
	if !strings.Contains(got, "post.Count") {
		t.Fatalf("missing post.Count, got:\n%s", got)
	}
	if !strings.Contains(got, `" posts"`) {
		t.Fatalf("missing posts literal, got:\n%s", got)
	}
	// Should use strings.Builder pattern
	if !strings.Contains(got, "strings.Builder") {
		t.Fatalf("missing strings.Builder, got:\n%s", got)
	}
	// Literals and text write directly; the analyzed Int uses a stack buffer.
	wsCount := strings.Count(got, "_sb.WriteString(")
	fmtCount := strings.Count(got, "fmt.Fprintf(&_sb")
	if wsCount != 4 {
		t.Fatalf("expected 4 WriteString calls, got %d:\n%s", wsCount, got)
	}
	if fmtCount != 0 || !strings.Contains(got, "strconv.AppendInt") {
		t.Fatalf("expected static integer formatting, got:\n%s", got)
	}
}

// TestCompileListOfObjects — [{name: "a"}, {name: "b"}]
func TestCompileListOfObjects(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ListExpr{Items: []ast.Expr{
		&ast.ObjectExpr{Fields: []*ast.NamedArg{
			{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "a"}},
		}},
		&ast.ObjectExpr{Fields: []*ast.NamedArg{
			{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "b"}},
		}},
	}})
	if !strings.Contains(got, "[]any{") {
		t.Fatalf("missing []any{, got:\n%s", got)
	}
	if !strings.Contains(got, `Name: "a"`) {
		t.Fatalf("missing first object, got:\n%s", got)
	}
	if !strings.Contains(got, `Name: "b"`) {
		t.Fatalf("missing second object, got:\n%s", got)
	}
}

// TestCompileElvisChainedGuards — multiple x ?: throw in sequence
func TestCompileElvisChainedGuards(t *testing.T) {
	c := newCompiler(nil)
	// user ?: throw error.NotFound
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left:  &ast.Ident{Name: "user"},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "notFound"}},
		},
	})
	// profile ?: throw error.NotFound
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left:  &ast.Ident{Name: "profile"},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "notFound"}},
		},
	})
	// token ?: throw error.Unauthorized
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.ElvisExpr{
			Left:  &ast.Ident{Name: "token"},
			Right: &ast.UnaryExpr{Op: "throw", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "unauthorized"}},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if user == nil {") {
		t.Fatalf("missing user nil check, got:\n%s", out)
	}
	if !strings.Contains(out, "if profile == nil {") {
		t.Fatalf("missing profile nil check, got:\n%s", out)
	}
	if !strings.Contains(out, "if token == nil {") {
		t.Fatalf("missing token nil check, got:\n%s", out)
	}
	if !strings.Contains(out, "return errors.Unauthorized") {
		t.Fatalf("missing errors.Unauthorized, got:\n%s", out)
	}
	// All three should have return errors.NotFound (first two)
	notFoundCount := strings.Count(out, "return errors.NotFound")
	if notFoundCount != 2 {
		t.Fatalf("expected 2 return errors.NotFound, got %d in:\n%s", notFoundCount, out)
	}
}

// TestCompileForWithNestedIf — for > if > break pattern
func TestCompileForWithNestedIf(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.IfStmt{
				Condition: &ast.BinaryExpr{
					Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "item"}, Field: "found"},
					Op:    "==",
					Right: &ast.Literal{Kind: token.True, Value: "true"},
				},
				Then: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.CallExpr{
						Func: &ast.Ident{Name: "log"},
						Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "item"}}},
					}},
					&ast.BreakStmt{},
				}},
			},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, item := range items {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	if !strings.Contains(out, "if item.Found == true {") {
		t.Fatalf("missing if condition, got:\n%s", out)
	}
	if !strings.Contains(out, "log(item)") {
		t.Fatalf("missing log(item), got:\n%s", out)
	}
	if !strings.Contains(out, "break") {
		t.Fatalf("missing break, got:\n%s", out)
	}
}

// TestCompileQuestionWithModelFind — val user = User.find(id)?
func TestCompileQuestionWithModelFind(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	c.compileStmt(&ast.ValStmt{
		Name: "user",
		Value: &ast.UnaryExpr{
			Op: "?",
			Value: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
			},
		},
	})
	out := compilerOut(c)
	// Result lowering happens before the val binding so nested expressions use the same path.
	if !strings.Contains(out, "_result1, err :=") || !strings.Contains(out, "user := _result1") {
		t.Fatalf("missing user, err :=, got:\n%s", out)
	}
	if !strings.Contains(out, "app.User.Where(UserWhere.Id.Eq(id)).FirstRequired(ctx)") {
		t.Fatalf("missing find chain, got:\n%s", out)
	}
	if !strings.Contains(out, "if err != nil") {
		t.Fatalf("missing err check, got:\n%s", out)
	}
}

// TestCompileAsyncWithMultipleEmits — async { emit A; emit B }
func TestCompileAsyncWithMultipleEmits(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.AsyncExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.EmitStmt{
				EventName: "TaskStarted",
				Args:      []*ast.NamedArg{{Name: "taskId", Value: &ast.Ident{Name: "id"}}},
			},
			&ast.EmitStmt{
				EventName: "TaskLogged",
				Args:      []*ast.NamedArg{{Name: "message", Value: &ast.Literal{Kind: token.String, Value: "started"}}},
			},
		}},
	})
	if !strings.Contains(got, "api.RunAsyncTask(func() {") {
		t.Fatalf("missing asynchronous task boundary, got:\n%s", got)
	}
	if !strings.Contains(got, "EmitTaskStarted") {
		t.Fatalf("missing EmitTaskStarted, got:\n%s", got)
	}
	if !strings.Contains(got, "TaskStartedEvent{") {
		t.Fatalf("missing TaskStartedEvent, got:\n%s", got)
	}
	if !strings.Contains(got, "EmitTaskLogged") {
		t.Fatalf("missing EmitTaskLogged, got:\n%s", got)
	}
	if !strings.Contains(got, "TaskLoggedEvent{") {
		t.Fatalf("missing TaskLoggedEvent, got:\n%s", got)
	}
}

// TestCompileModelDeleteWithCondition — User.where(it.active == false).delete()
func TestCompileModelDeleteWithCondition(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{{
					Value: &ast.BinaryExpr{
						Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "active"},
						Op:    "==",
						Right: &ast.Literal{Kind: token.False, Value: "false"},
					},
				}},
			},
			Field: "delete",
		},
	})
	if !strings.Contains(got, "app.User.Where(UserWhere.Active.Eq(false))") {
		t.Fatalf("missing where clause, got:\n%s", got)
	}
	if !strings.Contains(got, ".Delete(ctx)") {
		t.Fatalf("missing .Delete(ctx), got:\n%s", got)
	}
}

// ═══════════════════════════════════════════════════════════════════════════════
// F. Edge cases
// ═══════════════════════════════════════════════════════════════════════════════

// TestCompileEmptyTransaction — tx { } (empty body)
func TestCompileEmptyTransaction(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.TransactionExpr{
		Body: &ast.Block{Stmts: nil},
	})
	if !strings.Contains(got, "app.Tx(ctx, func(app *App) error {") {
		t.Fatalf("missing Tx wrapper, got:\n%s", got)
	}
	if !strings.Contains(got, "return nil") {
		t.Fatalf("missing return nil, got:\n%s", got)
	}
	if !strings.Contains(got, "})") {
		t.Fatalf("missing closing, got:\n%s", got)
	}
}

// TestCompileEmptyAsync — async { } (empty body)
func TestCompileEmptyAsync(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.AsyncExpr{
		Body: &ast.Block{Stmts: nil},
	})
	if !strings.Contains(got, "api.RunAsyncTask(func() {") {
		t.Fatalf("missing asynchronous task boundary, got:\n%s", got)
	}
	if !strings.Contains(got, "})") {
		t.Fatalf("missing task argument terminator, got:\n%s", got)
	}
}

// TestCompileEmptyAwait — await { } (empty body)
func TestCompileEmptyAwait(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{Expr: &ast.AwaitExpr{
		Body: &ast.Block{Stmts: nil},
	}})
	out := compilerOut(c)
	// Empty await with no val stmts → no errgroup, just empty
	if strings.Contains(out, "api.NewTaskGroup") {
		t.Fatalf("empty await should not produce errgroup, got:\n%s", out)
	}
}

// TestCompileEmptyLambda — { -> } (empty body)
func TestCompileEmptyLambda(t *testing.T) {
	assertUntypedLambdaRejected(t, &ast.LambdaExpr{Body: &ast.Block{}})
}

// TestCompileReturnNullExplicit — return null
func TestCompileReturnNullExplicit(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ReturnStmt{
		Value: &ast.Literal{Kind: token.Null, Value: "null"},
	})
	out := compilerOut(c)
	// null literal compiles to nil, then goes through writeScalarReturn
	if !strings.Contains(out, "nil") {
		t.Fatalf("missing nil for null literal, got:\n%s", out)
	}
}

// TestCompileMultipleAssignments — x = 1; y = 2; z = x + y
func TestCompileMultipleAssignments(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "x"},
		Op:     "=",
		Value:  &ast.Literal{Kind: token.Int, Value: "1"},
	})
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "y"},
		Op:     "=",
		Value:  &ast.Literal{Kind: token.Int, Value: "2"},
	})
	c.compileStmt(&ast.AssignStmt{
		Target: &ast.Ident{Name: "z"},
		Op:     "=",
		Value: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "x"},
			Op:    "+",
			Right: &ast.Ident{Name: "y"},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "x = 1") {
		t.Fatalf("missing x = 1, got:\n%s", out)
	}
	if !strings.Contains(out, "y = 2") {
		t.Fatalf("missing y = 2, got:\n%s", out)
	}
	if !strings.Contains(out, "z = x + y") {
		t.Fatalf("missing z = x + y, got:\n%s", out)
	}
}

// TestCompileForBreakImmediately — for { break }
func TestCompileForBreakImmediately(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "x",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.BreakStmt{},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, x := range items {") {
		t.Fatalf("missing for range, got:\n%s", out)
	}
	if !strings.Contains(out, "break") {
		t.Fatalf("missing break, got:\n%s", out)
	}
}

// TestCompileNestedForLoops — for > for
func TestCompileNestedForLoops(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName:    "row",
		Collection: &ast.Ident{Name: "matrix"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ForStmt{
				VarName:    "cell",
				Collection: &ast.Ident{Name: "row"},
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.CallExpr{
						Func: &ast.Ident{Name: "process"},
						Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "cell"}}},
					}},
				}},
			},
		}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, row := range matrix {") {
		t.Fatalf("missing outer for, got:\n%s", out)
	}
	if !strings.Contains(out, "for _, cell := range row {") {
		t.Fatalf("missing inner for, got:\n%s", out)
	}
	if !strings.Contains(out, "process(cell)") {
		t.Fatalf("missing process(cell), got:\n%s", out)
	}
}

// TestCompileWhenWithoutElse — when with no else clause
func TestCompileWhenWithoutElse(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Subject: &ast.Ident{Name: "status"},
		Branches: []*ast.WhenBranch{
			{Condition: &ast.Literal{Kind: token.String, Value: "OK"}, Body: &ast.Literal{Kind: token.Int, Value: "200"}},
			{Condition: &ast.Literal{Kind: token.String, Value: "ERR"}, Body: &ast.Literal{Kind: token.Int, Value: "500"}},
		},
		Else: nil,
	})
	if !strings.Contains(got, "switch status") {
		t.Fatalf("missing switch, got:\n%s", got)
	}
	if !strings.Contains(got, `case "OK"`) {
		t.Fatalf("missing case OK, got:\n%s", got)
	}
	if !strings.Contains(got, `case "ERR"`) {
		t.Fatalf("missing case ERR, got:\n%s", got)
	}
	if strings.Contains(got, "default:") {
		t.Fatalf("should NOT have default clause when no else, got:\n%s", got)
	}
	// Should still have return nil as fallback
	if !strings.Contains(got, "return nil") {
		t.Fatalf("missing return nil fallback, got:\n%s", got)
	}
}

// TestCompileUnaryNegation — val x = -count
func TestCompileUnaryNegation(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ValStmt{
		Name: "x",
		Value: &ast.UnaryExpr{
			Op:    "-",
			Value: &ast.Ident{Name: "count"},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "x := -count") {
		t.Fatalf("missing x := -count, got:\n%s", out)
	}
}

// ─── Channel ───────────────────────────────────────────────────────────────

func TestCompileChannelTypePropagation(t *testing.T) {
	c := newCompiler(nil)
	element := &ast.TypeRef{Name: "Int"}
	channel := &ast.TypeRef{Name: "Channel", TypeArgs: []*ast.TypeRef{element}}
	c.vars["ch"] = valType{isChan: true, name: "Channel", typeRef: channel}
	c.compileVal(&ast.ValStmt{Name: "alias", Value: &ast.Ident{Name: "ch"}})
	if c.vars["alias"].typeRef != channel || !c.vars["alias"].isChan {
		t.Fatal("channel alias lost its element type")
	}
	c.functions = map[string]*ast.FnDecl{"makeChannel": {ReturnType: channel}}
	call := &ast.CallExpr{Func: &ast.Ident{Name: "makeChannel"}}
	if c.channelTypeRef(call) != channel {
		t.Fatal("function channel result lost its element type")
	}
	if c.channelTypeRef(&ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "ch"}}) != element {
		t.Fatal("receive lost element type")
	}
	if c.channelTypeRef(&ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "unknown"}}) != nil ||
		c.channelTypeRef(&ast.CallExpr{Func: &ast.Ident{Name: "unknown"}}) != nil {
		t.Fatal("unknown channel acquired a type")
	}
	if got := resolveGoType(channel); got != "chan int64" {
		t.Fatalf("channel Go type = %s", got)
	}
}

func TestCompileInvalidChannelConstructorsFailExplicitly(t *testing.T) {
	for _, declaration := range []bool{false, true} {
		t.Run(map[bool]string{false: "expression", true: "declaration"}[declaration], func(t *testing.T) {
			defer func() {
				if _, ok := recover().(*InternalCompilerError); !ok {
					t.Fatal("missing typed Channel did not produce an internal compiler error")
				}
			}()
			c := newCompiler(nil)
			call := &ast.CallExpr{Func: &ast.Ident{Name: "Channel"}}
			if declaration {
				c.compileChannelValue(&ast.ValStmt{Name: "ch", Value: call})
			} else {
				c.compileCall(call)
			}
		})
	}
}

func TestCompileQueryAliasModifiersAndEmptyChain(t *testing.T) {
	c := newCompiler(makeModels("User"))
	if got := c.compileQueryAlias("query", "User", nil); got != "query" {
		t.Fatalf("empty query chain = %s", got)
	}
	links := []chainLink{{method: "limit", args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "1"}}}}}
	if got := c.compileQueryAlias("query", "User", links); got != "query.Limit(1)" {
		t.Fatalf("query modifier = %s", got)
	}
}

func TestCompileChannelConstruct(t *testing.T) {
	c := newCompiler(nil)
	// val ch = Channel(10)
	c.compileStmt(&ast.ValStmt{
		Name: "ch",
		Type: &ast.TypeRef{Name: "Channel", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
		Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "Channel"},
			Args: []*ast.NamedArg{{Value: &ast.Literal{Value: "10"}}},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "ch := make(chan int64, _luxoCapacitych)") {
		t.Fatalf("want typed channel, got:\n%s", out)
	}
	// ch should be tracked as channel
	if vt, ok := c.vars["ch"]; !ok || !vt.isChan {
		t.Fatal("ch should be tracked as channel variable")
	}
}

func TestCompileChannelConstructNoArgs(t *testing.T) {
	c := newCompiler(nil)
	c.compileStmt(&ast.ValStmt{
		Name:  "ch",
		Type:  &ast.TypeRef{Name: "Channel", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
		Value: &ast.CallExpr{Func: &ast.Ident{Name: "Channel"}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "ch := make(chan int64, 0)") {
		t.Fatalf("want make(chan int64, 0), got:\n%s", out)
	}
}

func TestCompileChannelSend(t *testing.T) {
	c := newCompiler(nil)
	// ch <- 42 as ExprStmt (BinaryExpr with op "<-")
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.BinaryExpr{
			Left:  &ast.Ident{Name: "ch"},
			Op:    "<-",
			Right: &ast.Literal{Value: "42"},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "ch <- 42") {
		t.Fatalf("want 'ch <- 42', got:\n%s", out)
	}
}

func TestCompileChannelReceive(t *testing.T) {
	c := newCompiler(nil)
	// val value = <-ch
	c.compileStmt(&ast.ValStmt{
		Name: "value",
		Value: &ast.UnaryExpr{
			Op:    "<-",
			Value: &ast.Ident{Name: "ch"},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "value := <-ch") {
		t.Fatalf("want 'value := <-ch', got:\n%s", out)
	}
}

func TestCompileChannelClose(t *testing.T) {
	c := newCompiler(nil)
	// First create a channel variable so it's tracked
	c.vars["ch"] = valType{isChan: true}
	// ch.close()
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.Ident{Name: "ch"},
				Field:  "close",
			},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "close(ch)") {
		t.Fatalf("want 'close(ch)', got:\n%s", out)
	}
}

func TestCompileChannelForRange(t *testing.T) {
	c := newCompiler(nil)
	c.vars["ch"] = valType{isChan: true}
	// for value in ch { ... }
	c.compileStmt(&ast.ForStmt{
		VarName:    "value",
		Collection: &ast.Ident{Name: "ch"},
		Body: &ast.Block{
			Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{
					Func: &ast.Ident{Name: "process"},
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "value"}}},
				}},
			},
		},
	})
	out := compilerOut(c)
	// Should use single-variable range for channels
	if !strings.Contains(out, "for value := range ch {") {
		t.Fatalf("want 'for value := range ch', got:\n%s", out)
	}
	// Should NOT have the _, prefix
	if strings.Contains(out, "for _, value") {
		t.Fatal("channel range should not have _ prefix")
	}
}

func TestCompileChannelForRangeSlice(t *testing.T) {
	c := newCompiler(nil)
	// Non-channel: for item in items { ... } — should keep _, prefix
	c.compileStmt(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body:       &ast.Block{Stmts: []ast.Stmt{}},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "for _, item := range items {") {
		t.Fatalf("slice range should have _, prefix, got:\n%s", out)
	}
}

func TestCompileChannelSelect(t *testing.T) {
	c := newCompiler(nil)
	// when { <-ch1 -> { process(it) }, <-ch2 -> { handle(it) } }
	got := c.compileExpr(&ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{
				Condition: &ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "ch1"}},
				Body: &ast.LambdaExpr{
					Params: []string{"msg"},
					Body: &ast.Block{
						Stmts: []ast.Stmt{
							&ast.ExprStmt{Expr: &ast.CallExpr{
								Func: &ast.Ident{Name: "process"},
								Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "msg"}}},
							}},
						},
					},
				},
			},
			{
				Condition: &ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "ch2"}},
				Body: &ast.LambdaExpr{
					Params: []string{"data"},
					Body: &ast.Block{
						Stmts: []ast.Stmt{
							&ast.ExprStmt{Expr: &ast.CallExpr{
								Func: &ast.Ident{Name: "handle"},
								Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "data"}}},
							}},
						},
					},
				},
			},
		},
	})

	if !strings.Contains(got, "select {") {
		t.Fatalf("should generate select, got:\n%s", got)
	}
	if !strings.Contains(got, "_selectChannel1 := ch1") || !strings.Contains(got, "case msg := <-_selectChannel1:") {
		t.Fatalf("should receive the captured ch1, got:\n%s", got)
	}
	if !strings.Contains(got, "_selectChannel2 := ch2") || !strings.Contains(got, "case data := <-_selectChannel2:") {
		t.Fatalf("should receive the captured ch2, got:\n%s", got)
	}
	if !strings.Contains(got, "process(msg)") {
		t.Fatalf("should call process(msg), got:\n%s", got)
	}
}

func TestCompileChannelSelectWithDefault(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{
				Condition: &ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "ch"}},
				Body: &ast.LambdaExpr{
					Params: []string{"v"},
					Body:   &ast.Block{Stmts: []ast.Stmt{}},
				},
			},
		},
		Else: &ast.Literal{Value: `"timeout"`},
	})

	if !strings.Contains(got, "select {") {
		t.Fatalf("should generate select, got:\n%s", got)
	}
	if !strings.Contains(got, "default:") {
		t.Fatalf("should have default branch, got:\n%s", got)
	}
}

func TestCompileChannelSelectNoLambda(t *testing.T) {
	c := newCompiler(nil)
	// Branch body is a plain expression, not a lambda
	got := c.compileExpr(&ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{
				Condition: &ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "ch"}},
				Body:      &ast.Literal{Value: `"received"`},
			},
		},
	})

	if !strings.Contains(got, "select {") {
		t.Fatalf("should generate select, got:\n%s", got)
	}
	if !strings.Contains(got, "case <-ch:") || strings.Contains(got, "_selectChannel") {
		t.Fatalf("a single receiver should avoid a redundant capture, got:\n%s", got)
	}
}

func TestCompileChannelSelectMixed(t *testing.T) {
	// Receive from an ordinary channel and a timer channel.
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{
				Condition: &ast.UnaryExpr{Op: "<-", Value: &ast.Ident{Name: "ch1"}},
				Body: &ast.LambdaExpr{
					Params: []string{"msg"},
					Body:   &ast.Block{Stmts: []ast.Stmt{}},
				},
			},
			{
				// The timer expression is also an explicit receive.
				Condition: &ast.UnaryExpr{Op: "<-", Value: &ast.CallExpr{
					Func: &ast.MemberExpr{
						Object: &ast.Ident{Name: "time"},
						Field:  "After",
					},
					Args: []*ast.NamedArg{{Value: &ast.Literal{Value: "1000"}}},
				}},
				Body: &ast.Literal{Value: `"timeout"`},
			},
		},
	})

	if !strings.Contains(got, "select {") {
		t.Fatalf("should generate select, got:\n%s", got)
	}
	if !strings.Contains(got, "case msg := <-_selectChannel1:") {
		t.Fatalf("should have a captured channel case, got:\n%s", got)
	}
	if !strings.Contains(got, "_selectChannel2 := time.After(1000)") || !strings.Contains(got, "case <-_selectChannel2:") {
		t.Fatalf("should evaluate and receive the timer channel, got:\n%s", got)
	}
}

func TestCompileChannelForRangeNonIdent(t *testing.T) {
	// for item in getChannel() { ... } — non-Ident collection, isChannelVar should return false
	c := newCompiler(nil)
	c.compileStmt(&ast.ForStmt{
		VarName: "item",
		Collection: &ast.CallExpr{
			Func: &ast.Ident{Name: "getItems"},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{}},
	})
	out := compilerOut(c)
	// Should use _, prefix since it's not a known channel var
	if !strings.Contains(out, "for _, item := range") {
		t.Fatalf("non-ident collection should use _, prefix, got:\n%s", out)
	}
}

func TestCompileChannelCloseNonChannel(t *testing.T) {
	// obj.close() where obj is NOT a channel — should NOT generate close(obj)
	c := newCompiler(nil)
	c.compileStmt(&ast.ExprStmt{
		Expr: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.Ident{Name: "conn"},
				Field:  "close",
			},
		},
	})
	out := compilerOut(c)
	if strings.Contains(out, "close(conn)") {
		t.Fatal("non-channel .close() should NOT become close()")
	}
	if !strings.Contains(out, "conn.Close()") {
		t.Fatalf("should keep original method call, got:\n%s", out)
	}
}

func TestCompileChannelReceiveExpr(t *testing.T) {
	// <-ch as standalone expression (not val assignment)
	c := newCompiler(nil)
	got := c.compileExpr(&ast.UnaryExpr{
		Op:    "<-",
		Value: &ast.Ident{Name: "ch"},
	})
	if got != "<-ch" {
		t.Fatalf("want '<-ch', got %q", got)
	}
}

func TestCompileIsChannelConstructorNonCall(t *testing.T) {
	c := newCompiler(nil)
	// Non-CallExpr should return false
	if c.isChannelConstructor(&ast.Ident{Name: "x"}) {
		t.Fatal("Ident should not be a channel constructor")
	}
	// CallExpr with non-Channel name
	if c.isChannelConstructor(&ast.CallExpr{Func: &ast.Ident{Name: "foo"}}) {
		t.Fatal("foo() should not be a channel constructor")
	}
	// CallExpr with Channel name
	if !c.isChannelConstructor(&ast.CallExpr{Func: &ast.Ident{Name: "Channel"}}) {
		t.Fatal("Channel() should be a channel constructor")
	}
}

func TestCompileHasChannelBranchFalse(t *testing.T) {
	c := newCompiler(nil)
	// When with no channel branches
	when := &ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{Condition: &ast.Literal{Value: "true"}, Body: &ast.Literal{Value: "1"}},
		},
	}
	if c.hasChannelBranch(when) {
		t.Fatal("should return false for non-channel branches")
	}
}

func TestCompileChannelProducerConsumer(t *testing.T) {
	c := newCompiler(nil)
	// Full producer-consumer pattern:
	// val ch = Channel(10)
	// async { ch <- 42; ch.close() }
	// for value in ch { process(value) }
	c.compileStmt(&ast.ValStmt{
		Name: "ch",
		Type: &ast.TypeRef{Name: "Channel", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
		Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "Channel"},
			Args: []*ast.NamedArg{{Value: &ast.Literal{Value: "10"}}},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "make(chan int64, _luxoCapacitych)") {
		t.Fatalf("missing channel creation, got:\n%s", out)
	}
}

// --- compileUpdateChain ---

func TestCompileUpdateChainEmpty(t *testing.T) {
	c := newCompiler(nil)
	var b strings.Builder
	c.compileUpdateChain(&b, "User", nil)
	got := b.String()
	if got != ".updatePrepared(ctx)" {
		t.Fatalf("empty args should produce .updatePrepared(ctx), got %q", got)
	}
}

func TestCompileUpdateChainBasic(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	c.compileUpdateChain(&b, "User", []*ast.NamedArg{
		{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "lin"}},
	})
	got := b.String()
	if !strings.Contains(got, `lux.SetField{Col: "\"name\"", Val: "lin"}`) {
		t.Fatalf("basic update chain wrong, got:\n%s", got)
	}
}

func TestCompileUpdateChainPreservesObjectValue(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	c.compileUpdateChain(&b, "User", []*ast.NamedArg{
		{Name: "score", Value: &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "score"},
			Op:    "+",
			Right: &ast.Literal{Value: "10"},
		}},
	})
	got := b.String()
	if strings.Contains(got, "Atomic:") || !strings.Contains(got, "user.Score") {
		t.Fatalf("update replaced the source object value: %s", got)
	}
}

func TestCompileUpdateChainHash(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
			},
		},
	}
	c := newCompiler(models)
	var b strings.Builder
	c.compileUpdateChain(&b, "User", []*ast.NamedArg{
		{Name: "password", Value: &ast.Literal{Kind: token.String, Value: "secret"}},
	})
	out := compilerOut(c) + b.String()
	if !strings.Contains(out, "luxocrypto.HashPassword") {
		t.Fatalf("hash field should generate HashPassword, got:\n%s", out)
	}
	if !strings.Contains(out, "hashedPassword") {
		t.Fatalf("hash field should use hashedPassword, got:\n%s", out)
	}
}

// --- isHashField ---

func TestIsHashField(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
		},
	}
	if !isHashField(m, "password") {
		t.Error("password should be a hash field")
	}
	if isHashField(m, "name") {
		t.Error("name should not be a hash field")
	}
	if isHashField(m, "missing") {
		t.Error("missing field should return false")
	}
}

// --- compileTerminalMethod ---

func TestCompileTerminalMethodFind(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{
		method: "find",
		args:   []*ast.NamedArg{{Value: &ast.Literal{Value: "42"}}},
	})
	if !done {
		t.Fatal("find should return true")
	}
	got := b.String()
	if !strings.Contains(got, "app.User.Where(UserWhere.Id.Eq(42))") {
		t.Fatalf("find should generate Where+First, got:\n%s", got)
	}
}

func TestCompileTerminalMethodDelete(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "delete"})
	if !done {
		t.Fatal("delete should return true")
	}
	got := b.String()
	if !strings.Contains(got, ".Delete(ctx)") {
		t.Fatalf("delete should generate .Delete(ctx), got:\n%s", got)
	}
}

func TestCompileTerminalMethodDeleteSoft(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {
			Name:       "User",
			Directives: []*ast.Directive{{Name: "soft"}},
		},
	}
	c := newCompiler(models)
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "delete"})
	if !done {
		t.Fatal("delete should return true")
	}
	got := b.String()
	if !strings.Contains(got, ".SoftDelete(ctx)") {
		t.Fatalf("soft delete should generate .SoftDelete(ctx), got:\n%s", got)
	}
}

func TestCompileTerminalMethodAll(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "all"})
	if !done {
		t.Fatal("all should return true")
	}
	if !strings.Contains(b.String(), ".All(ctx)") {
		t.Fatalf("got: %s", b.String())
	}
}

func TestCompileTerminalMethodAllPaginate(t *testing.T) {
	c := newCompiler(makeModels("User"))
	c.paginate = true
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "all"})
	if !done {
		t.Fatal("all should return true")
	}
	if !strings.Contains(b.String(), "AllWithCount(ctx)") {
		t.Fatalf("paginated all should use AllWithCount, got: %s", b.String())
	}
}

func TestCompileTerminalMethodFirst(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "first"})
	if !done {
		t.Fatal("first should return true")
	}
	if !strings.Contains(b.String(), ".First(ctx)") {
		t.Fatalf("got: %s", b.String())
	}
}

func TestCompileTerminalMethodExists(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "exists"})
	if !done {
		t.Fatal("exists should return true")
	}
	if !strings.Contains(b.String(), ".Exists(ctx)") {
		t.Fatalf("got: %s", b.String())
	}
}

func TestCompileTerminalMethodCount(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "count"})
	if !done {
		t.Fatal("count should return true")
	}
	if !strings.Contains(b.String(), ".Count(ctx)") {
		t.Fatalf("got: %s", b.String())
	}
}

func TestCompileTerminalMethodSave(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "save"})
	if !done {
		t.Fatal("save should return true")
	}
	if !strings.Contains(b.String(), ".Exec(ctx)") {
		t.Fatalf("got: %s", b.String())
	}
}

func TestCompileTerminalMethodSumWithLambda(t *testing.T) {
	c := newCompiler(makeModels("Order"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "Order", chainLink{
		method: "sum",
		args: []*ast.NamedArg{{Value: &ast.LambdaExpr{
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "amount"}},
			}},
		}}},
	})
	if !done {
		t.Fatal("sum should return true")
	}
	if !strings.Contains(b.String(), `.Sum(ctx, "\"amount\"")`) {
		t.Fatalf("sum with lambda should extract field, got: %s", b.String())
	}
}

func TestCompileTerminalMethodSumNoArgs(t *testing.T) {
	c := newCompiler(makeModels("Order"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "Order", chainLink{method: "sum"})
	if !done {
		t.Fatal("sum should return true")
	}
	if !strings.Contains(b.String(), ".Sum(ctx)") {
		t.Fatalf("sum without args, got: %s", b.String())
	}
}

func TestCompileTerminalMethodUpdate(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{
		method: "update",
		args:   []*ast.NamedArg{{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "x"}}},
	})
	if !done {
		t.Fatal("update should return true")
	}
	if !strings.Contains(b.String(), ".updatePrepared(ctx,") {
		t.Fatalf("got: %s", b.String())
	}
}

func TestCompileTerminalMethodNonTerminal(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "where"})
	if done {
		t.Fatal("where should not be terminal")
	}
}

func TestCompileTerminalMethodEmptyBuilder(t *testing.T) {
	// Terminal on empty builder — should seed with app.Model
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	done := c.compileTerminalMethod(&b, "User", chainLink{method: "count"})
	if !done {
		t.Fatal("count should return true")
	}
	if !strings.Contains(b.String(), "app.User") {
		t.Fatalf("should seed builder with app.User, got: %s", b.String())
	}
}

// --- compileScopeExpr ---

func TestCompileScopeExpr(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	scope := &ast.ScopeDecl{
		Name: "published",
		Expr: &ast.CallExpr{
			Func: &ast.Ident{Name: "where"},
			Args: []*ast.NamedArg{
				{Name: "status", Value: &ast.Literal{Kind: token.String, Value: "PUBLISHED"}},
			},
		},
	}
	var b strings.Builder
	c.compileScopeExpr(&b, "Post", scope)
	got := b.String()
	if !strings.Contains(got, "PostWhere.Status.Eq") {
		t.Fatalf("scope should compile where condition, got:\n%s", got)
	}
}

func TestCompileScopeExprOrderByAndLimit(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	// scope recent = orderBy(createdAt.desc).limit(10)
	scope := &ast.ScopeDecl{
		Name: "recent",
		Expr: &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: &ast.CallExpr{
					Func: &ast.Ident{Name: "orderBy"},
					Args: []*ast.NamedArg{{Value: &ast.MemberExpr{
						Object: &ast.Ident{Name: "createdAt"},
						Field:  "desc",
					}}},
				},
				Field: "limit",
			},
			Args: []*ast.NamedArg{{Value: &ast.Literal{Value: "10"}}},
		},
	}
	var b strings.Builder
	c.compileScopeExpr(&b, "Post", scope)
	got := b.String()
	if !strings.Contains(got, "OrderBy") {
		t.Fatalf("scope should compile orderBy, got:\n%s", got)
	}
	if !strings.Contains(got, "Limit(10)") {
		t.Fatalf("scope should compile limit, got:\n%s", got)
	}
}

// --- inferWhenReturnType ---

func TestInferWhenReturnType(t *testing.T) {
	tests := []struct {
		retType *ast.TypeRef
		want    string
	}{
		{nil, "any"},
		{&ast.TypeRef{Name: "String"}, "string"},
		{&ast.TypeRef{Name: "Int"}, "int64"},
		{&ast.TypeRef{Name: "Float"}, "float64"},
		{&ast.TypeRef{Name: "Boolean"}, "bool"},
		{&ast.TypeRef{Name: "User"}, "any"},
	}
	for _, tt := range tests {
		c := newCompiler(nil)
		c.api.ReturnType = tt.retType
		got := c.inferWhenReturnType(&ast.WhenExpr{})
		if got != tt.want {
			name := "nil"
			if tt.retType != nil {
				name = tt.retType.Name
			}
			t.Errorf("inferWhenReturnType(%s) = %q, want %q", name, got, tt.want)
		}
	}
}

func TestInferWhenReturnTypeUsesSemanticType(t *testing.T) {
	c := newCompiler(nil)
	c.enums = make(map[string]bool)
	c.enums["DeliveryRisk"] = true

	integer := &ast.WhenExpr{}
	integer.SetTypeTag("Int")
	if got := c.inferWhenReturnType(integer); got != "int64" {
		t.Fatalf("integer when type = %q, want int64", got)
	}

	risk := &ast.WhenExpr{}
	risk.SetTypeTag("DeliveryRisk")
	if got := c.inferWhenReturnType(risk); got != "DeliveryRisk" {
		t.Fatalf("enum when type = %q, want DeliveryRisk", got)
	}
}

func TestCompileElvisGuardUsesSemanticBooleanType(t *testing.T) {
	c := newCompiler(nil)
	condition := &ast.Ident{Name: "valid"}
	condition.SetTypeTag("Boolean")
	c.compileElvisGuard(&ast.ElvisExpr{
		Left:  condition,
		Right: &ast.MemberExpr{Object: &ast.Ident{Name: "error"}, Field: "ValidationFailed"},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "if !valid {") || strings.Contains(out, "valid == nil") {
		t.Fatalf("boolean elvis guard was not compiled as a boolean check:\n%s", out)
	}
}

func TestCompileWhereNullComparisons(t *testing.T) {
	c := newCompiler(nil)
	field := &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "storyPoints"}
	nullValue := &ast.Literal{Kind: token.Null, Value: "null"}
	for _, test := range []struct {
		op   string
		want string
	}{
		{op: "==", want: "TaskWhere.StoryPoints.IsNull()"},
		{op: "!=", want: "TaskWhere.StoryPoints.IsNotNull()"},
	} {
		got := c.compileWhereArg("Task", &ast.BinaryExpr{Left: field, Op: test.op, Right: nullValue})
		if got != test.want {
			t.Fatalf("null comparison %s = %q, want %q", test.op, got, test.want)
		}
	}
}

// --- zeroValueForType ---

func TestZeroValueForType(t *testing.T) {
	tests := []struct {
		typ  string
		want string
	}{
		{"string", `""`},
		{"int64", "0"},
		{"int", "0"},
		{"float64", "0"},
		{"bool", "false"},
		{"any", "nil"},
		{"*User", "nil"},
	}
	for _, tt := range tests {
		if got := zeroValueForType(tt.typ); got != tt.want {
			t.Errorf("zeroValueForType(%q) = %q, want %q", tt.typ, got, tt.want)
		}
	}
}

// --- extractLambdaField ---

func TestExtractLambdaField(t *testing.T) {
	// Valid: { it.minutes }
	got := extractLambdaField(&ast.LambdaExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "minutes"}},
		}},
	})
	if got != "minutes" {
		t.Fatalf("want minutes, got %q", got)
	}

	// Non-lambda
	if extractLambdaField(&ast.Ident{Name: "x"}) != "" {
		t.Error("non-lambda should return empty")
	}

	// Empty body
	if extractLambdaField(&ast.LambdaExpr{Body: &ast.Block{}}) != "" {
		t.Error("empty body should return empty")
	}

	// Non-ExprStmt
	if extractLambdaField(&ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ReturnStmt{},
	}}}) != "" {
		t.Error("non-ExprStmt should return empty")
	}

	// Non-MemberExpr
	if extractLambdaField(&ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.Ident{Name: "x"}},
	}}}) != "" {
		t.Error("non-MemberExpr should return empty")
	}

	// Not "it" object
	if extractLambdaField(&ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "other"}, Field: "x"}},
	}}}) != "" {
		t.Error("non-it object should return empty")
	}

	// Non-Ident object
	if extractLambdaField(&ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.CallExpr{Func: &ast.Ident{Name: "x"}}, Field: "y"}},
	}}}) != "" {
		t.Error("non-Ident object should return empty")
	}
}

// --- compileModelChain with @scope ---

func TestCompileModelChainWithScope(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Post": {
			Name: "Post",
			Scopes: []*ast.ScopeDecl{
				{
					Name: "published",
					Expr: &ast.CallExpr{
						Func: &ast.Ident{Name: "where"},
						Args: []*ast.NamedArg{
							{Name: "status", Value: &ast.Literal{Kind: token.String, Value: "PUBLISHED"}},
						},
					},
				},
			},
		},
	}
	c := newCompiler(models)
	c.api.Directives = []*ast.Directive{
		{Name: "scope", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "published"}}}},
	}

	got := c.compileModelChain("Post", []chainLink{
		{method: "all"},
	})
	if !strings.Contains(got, "PostWhere.Status.Eq") {
		t.Fatalf("scope injection should add where condition, got:\n%s", got)
	}
	c.api.Directives[0].Args = []*ast.NamedArg{
		{Value: &ast.Literal{Kind: token.Int, Value: "0"}},
		{Name: "published", Value: &ast.Ident{Name: "published"}},
	}
	if got := c.compileModelChain("Post", []chainLink{{method: "all"}}); strings.Count(got, "PostWhere.Status.Eq") != 1 {
		t.Fatalf("named scope or malformed argument handling changed: %s", got)
	}
}

// --- compileCreateLink ---

func TestCompileCreateLinkBasic(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	c.compileCreateLink(&b, "User", chainLink{
		method: "create",
		args: []*ast.NamedArg{
			{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "lin"}},
		},
	}, true)
	got := b.String()
	if !strings.Contains(got, `app.User.Create().SetName("lin").Exec(ctx)`) {
		t.Fatalf("create should generate builder chain, got:\n%s", got)
	}
}

func TestCompileCreateLinkNullable(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Post": {
			Name: "Post",
			Fields: []*ast.FieldDecl{
				{Name: "subtitle", Type: &ast.TypeRef{Name: "String", Nullable: true}},
			},
		},
	}
	c := newCompiler(models)
	var b strings.Builder
	c.compileCreateLink(&b, "Post", chainLink{
		method: "create",
		args: []*ast.NamedArg{
			{Name: "subtitle", Value: &ast.Literal{Kind: token.String, Value: "test"}},
		},
	}, false)
	// Literals are not addressable — the value must be hoisted into a temp
	// var first (`&"test"` is invalid Go).
	out := compilerOut(c)
	if !strings.Contains(out, `subtitlePtr0 := "test"`) {
		t.Fatalf("nullable literal should hoist to temp var, got:\n%s", out)
	}
	if !strings.Contains(b.String(), ".SetSubtitle(&subtitlePtr0)") {
		t.Fatalf("nullable field should pass temp var pointer, got:\n%s", b.String())
	}
}

func TestCompileCreateLinkNullableCall(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Gateway": {
			Name: "Gateway",
			Fields: []*ast.FieldDecl{
				{Name: "lastPing", Type: &ast.TypeRef{Name: "DateTime", Nullable: true}},
			},
		},
	}
	c := newCompiler(models)
	var b strings.Builder
	c.compileCreateLink(&b, "Gateway", chainLink{
		method: "create",
		args: []*ast.NamedArg{
			{Name: "lastPing", Value: &ast.CallExpr{Func: &ast.Ident{Name: "now"}}},
		},
	}, true)
	// Function call results are not addressable — `&time.Now()` is invalid Go.
	out := compilerOut(c)
	if !strings.Contains(out, "lastPingPtr0 := time.Now()") {
		t.Fatalf("nullable call should hoist to temp var, got:\n%s", out)
	}
	if !strings.Contains(b.String(), ".SetLastPing(&lastPingPtr0)") {
		t.Fatalf("nullable field should pass temp var pointer, got:\n%s", b.String())
	}
}

func TestCompileCreateLinkNullableIdent(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Post": {
			Name: "Post",
			Fields: []*ast.FieldDecl{
				{Name: "subtitle", Type: &ast.TypeRef{Name: "String", Nullable: true}},
			},
		},
	}
	c := newCompiler(models)
	c.vars["sub"] = valType{name: "String"}
	var b strings.Builder
	c.compileCreateLink(&b, "Post", chainLink{
		method: "create",
		args: []*ast.NamedArg{
			{Name: "subtitle", Value: &ast.Ident{Name: "sub"}},
		},
	}, false)
	// Plain identifiers are addressable — no temp var needed.
	if !strings.Contains(b.String(), ".SetSubtitle(&sub)") {
		t.Fatalf("nullable ident should keep direct address-of, got:\n%s", b.String())
	}
	b.Reset()
	c.vars["sub"] = valType{name: "String", nullable: true}
	c.compileCreateLink(&b, "Post", chainLink{method: "create", args: []*ast.NamedArg{
		{Name: "subtitle", Value: &ast.Ident{Name: "sub"}},
	}}, false)
	if !strings.Contains(b.String(), ".SetSubtitle(sub)") || strings.Contains(b.String(), "&sub") {
		t.Fatalf("nullable parameter acquired an extra pointer: %s", b.String())
	}
}

func TestCompileCreateLinkHash(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
			},
		},
	}
	c := newCompiler(models)
	var b strings.Builder
	c.compileCreateLink(&b, "User", chainLink{
		method: "create",
		args: []*ast.NamedArg{
			{Name: "password", Value: &ast.Literal{Kind: token.String, Value: "secret"}},
		},
	}, true)
	out := compilerOut(c)
	if !strings.Contains(out, "luxocrypto.HashPassword") {
		t.Fatalf("hash field should call HashPassword, got:\n%s", out)
	}
}

// ─── writeReturnByType — BinaryMode branches ──────────────────────────────

func TestWriteReturnByTypeModelSingle(t *testing.T) {
	c := newCompiler(nil)
	c.writeReturnByType("user", valType{isModel: true, name: "User"})
	out := compilerOut(c)
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("missing WriteLuxo for model single binary, got:\n%s", out)
	}
	if !strings.Contains(out, "user.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Fatalf("missing WriteLuxo for model single json, got:\n%s", out)
	}
	if !strings.Contains(out, "req.Buf") {
		t.Fatalf("missing BinaryMode check, got:\n%s", out)
	}
}

func TestWriteReturnByTypeModelList(t *testing.T) {
	c := newCompiler(nil)
	c.writeReturnByType("users", valType{isModel: true, isList: true, name: "User"})
	out := compilerOut(c)
	if !strings.Contains(out, "WriteColumnarUser(req.Buf, users, req.FieldMask)") {
		t.Fatalf("missing WriteColumnarUser call, got:\n%s", out)
	}
}

func TestWriteReturnByTypePaginatedList(t *testing.T) {
	c := newCompiler(nil)
	c.paginate = true
	c.paginationTotals["posts"] = "_luxoTotalPosts"
	c.writeReturnByType("posts", valType{isModel: true, isList: true, name: "Post"})
	out := compilerOut(c)
	// Binary mode paginated response
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, _luxoTotalPosts)") {
		t.Fatalf("missing query total in binary paginated response, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, int64(req.Page))") {
		t.Fatalf("missing page in binary paginated response, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, int64(req.PageSize))") {
		t.Fatalf("missing pageSize in binary paginated response, got:\n%s", out)
	}
	// Binary-only — no JSON keys expected (Luvia converts via schema)
	if strings.Contains(out, `"items"`) {
		t.Fatalf("should not have JSON items key in binary-only mode, got:\n%s", out)
	}
}

func TestWriteReturnByTypeScalarsBinaryMode(t *testing.T) {
	tests := []struct {
		name   string
		vt     valType
		binary string
	}{
		{"Int", valType{name: "Int"}, "codec.AppendSvarint"},
		{"Float", valType{name: "Float"}, "codec.AppendFixed64"},
		{"Boolean", valType{name: "Boolean"}, "codec.AppendBool"},
		{"String", valType{name: "String"}, "codec.AppendString"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCompiler(nil)
			c.writeReturnByType("val", tt.vt)
			out := compilerOut(c)
			if !strings.Contains(out, tt.binary) {
				t.Errorf("missing binary %q, got:\n%s", tt.binary, out)
			}
			if !strings.Contains(out, "req.Buf") {
				t.Errorf("missing req.Buf, got:\n%s", out)
			}
		})
	}
}

// ─── compileExprStmt — uncovered branches ───────────────────────────────────

func TestCompileExprStmtTransactionStandalone(t *testing.T) {
	c := newCompiler(nil)
	// transaction { ... } as ExprStmt
	txExpr := &ast.CallExpr{
		Func: &ast.Ident{Name: "transaction"},
		Args: []*ast.NamedArg{
			{Value: &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{}}}},
		},
	}
	c.compileStmt(&ast.ExprStmt{Expr: txExpr})
	out := compilerOut(c)
	if !strings.Contains(out, "if err :=") {
		t.Fatalf("transaction ExprStmt should wrap in error check, got:\n%s", out)
	}
	if !strings.Contains(out, "return err") {
		t.Fatalf("transaction ExprStmt should return err, got:\n%s", out)
	}
}

func TestCompileExprStmtModelQueryStandalone(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	// User.where(...).delete() as standalone ExprStmt
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{},
			},
			Field: "delete",
		},
		Args: []*ast.NamedArg{},
	}
	c.compileStmt(&ast.ExprStmt{Expr: expr})
	out := compilerOut(c)
	if !strings.Contains(out, "if _, err :=") {
		t.Fatalf("model query ExprStmt should wrap in error check, got:\n%s", out)
	}
}

func TestCompileExprStmtGenericFallthrough(t *testing.T) {
	c := newCompiler(nil)
	// Plain function call: doSomething()
	c.compileStmt(&ast.ExprStmt{Expr: &ast.CallExpr{
		Func: &ast.Ident{Name: "doSomething"},
		Args: []*ast.NamedArg{},
	}})
	out := compilerOut(c)
	if !strings.Contains(out, "doSomething()") {
		t.Fatalf("generic ExprStmt should compile directly, got:\n%s", out)
	}
}

// ─── compileUnary — ? operator ─────────────────────────────────────────────

func TestCompileUnaryQuestion(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.UnaryExpr{
		Op:    "?",
		Value: &ast.CallExpr{Func: &ast.Ident{Name: "result"}},
	})
	if got != "_result1" || !strings.Contains(compilerOut(c), "_result1, err := result()") {
		t.Fatalf("? unary should lower the result tuple, got %q:\n%s", got, compilerOut(c))
	}
}

// ─── compileMember — enum member ────────────────────────────────────────────

func TestCompileMemberEnumValue(t *testing.T) {
	for _, member := range []string{"admin", "Admin", "ADMIN"} {
		t.Run(member, func(t *testing.T) {
			c := newCompiler(nil)
			c.enums = map[string]bool{"Role": true}
			got := c.compileExpr(&ast.MemberExpr{
				Object: &ast.Ident{Name: "Role"},
				Field:  member,
			})
			if got != "Role"+member {
				t.Fatalf("enum member should be Role%s, got %q", member, got)
			}
		})
	}
}

// ─── compileCall — channel close, Channel constructor ───────────────────────

func TestCompileCallChannelClose(t *testing.T) {
	c := newCompiler(nil)
	c.vars["ch"] = valType{isChan: true}
	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "ch"},
			Field:  "close",
		},
		Args: []*ast.NamedArg{},
	})
	if got != "close(ch)" {
		t.Fatalf("channel close should be close(ch), got %q", got)
	}
}

func TestCompileCallTransactionLambda(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.CallExpr{
		Func: &ast.Ident{Name: "transaction"},
		Args: []*ast.NamedArg{
			{Value: &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{}}}},
		},
	})
	if !strings.Contains(got, "app.Tx(ctx") {
		t.Fatalf("transaction should compile to app.Tx, got %q", got)
	}
}

// ─── compileModifierMethod — select, groupBy, offset, unknown method ────────

func TestCompileModifierMethodSelect(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	got := c.compileModelChain("User", []chainLink{
		{method: "select"},
		{method: "all"},
	})
	if got != "app.User.Where().Select(selectUserSQLColumns(req.Select)...).All(ctx)" {
		t.Fatalf("select must start a typed query and use the SQL selector, got %q", got)
	}
}

func TestCompileModifierMethodOffset(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	got := c.compileModelChain("User", []chainLink{
		{method: "offset", args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "10"}}}},
		{method: "all"},
	})
	if !strings.Contains(got, ".Offset(10)") {
		t.Fatalf("offset should generate .Offset(), got %q", got)
	}
}

func TestCompileModifierMethodUnknown(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	got := c.compileModelChain("User", []chainLink{
		{method: "customMethod", args: []*ast.NamedArg{{Value: &ast.Ident{Name: "x"}}}},
		{method: "all"},
	})
	if !strings.Contains(got, "app.User.CustomMethod(x)") {
		t.Fatalf("unknown method should passthrough, got %q", got)
	}
}

// ─── compileOrderByChain — plain ident (no .desc/.asc) ─────────────────────

func TestCompileOrderByChainPlainIdent(t *testing.T) {
	c := newCompiler(nil)
	var b strings.Builder
	c.compileOrderByChain(&b, "", []*ast.NamedArg{
		{Value: &ast.Ident{Name: "createdAt"}},
	})
	out := b.String()
	if !strings.Contains(out, `"\"created_at\" ASC"`) {
		t.Fatalf("plain ident should default to ASC, got %q", out)
	}
}

func TestFormalGenerateStoredOrderSelectors(t *testing.T) {
	for _, sample := range []struct{ expression, clause string }{
		{`id`, `"\"id\" ASC"`}, {`id.asc`, `"\"id\" ASC"`}, {`id.desc`, `"\"id\" DESC"`},
		{`it.createdAt`, `"\"created_at\" ASC"`}, {`(it.createdAt).desc`, `"\"created_at\" DESC"`},
		{`asc`, `"\"asc\" ASC"`}, {`desc`, `"\"desc\" ASC"`},
		{`it.asc`, `"\"asc\" ASC"`}, {`it.desc`, `"\"desc\" ASC"`},
		{`asc.desc`, `"\"asc\" DESC"`}, {`desc.asc`, `"\"desc\" ASC"`},
		{`it.asc.desc`, `"\"asc\" DESC"`}, {`it.desc.asc`, `"\"desc\" ASC"`},
		{`inherited.desc`, `"\"inherited\" DESC"`}, {`it.raw`, `"\"raw\" ASC"`},
		{`tags`, `"\"tags\" ASC"`}, {`bytes.desc`, `"\"bytes\" DESC"`},
		{`updatedAt.desc`, `"\"updated_at\" DESC"`}, {`deletedAt`, `"\"deleted_at\" ASC"`},
	} {
		for name, query := range map[string]string{
			"direct":   `Item.orderBy(` + sample.expression + `).all()`,
			"selected": `Item.select().orderBy(` + sample.expression + `).all()`,
			"method":   `Item.findMany(order: ` + sample.expression + `)`,
			"function": `findMany(Item, order: ` + sample.expression + `)`,
		} {
			t.Run(name+"/"+sample.expression, func(t *testing.T) {
				input := analyzePermissionFixture(t, `type OrderBase { inherited: String } model Item : OrderBase @soft { id: Int @id asc: Int desc: Int createdAt: DateTime raw: JSON tags: [String] bytes: Bytes } api sorted(): [Item] { return `+query+` }`)
				if len(input.Errors) != 0 {
					t.Fatal(input.Errors)
				}
				ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
					"Item": {"id": 1, "asc": 2, "desc": 3, "createdAt": 4, "inherited": 5, "raw": 6, "tags": 7, "bytes": 8}, "OrderBase": {"inherited": 1},
				}})
				generated, err := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids}).Generate(input, "generated", nil)
				if err != nil {
					t.Fatal(err)
				}
				if handler := string(generated.Files["handler.gen.go"]); !strings.Contains(handler, ".OrderBy("+sample.clause+")") {
					t.Fatalf("sort selector lost its stored column or direction: %s\n%s", query, handler)
				}
			})
		}
	}
}

func TestFormalGenerateRejectsUnvalidatedOrderSelector(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id } api sorted(): [Item] { return Item.orderBy(id.desc).all() }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	// Simulate an internal consumer bypassing the semantic selector contract.
	ast.WalkExprs(input.Files[0].APIs[0].Body, func(expression ast.Expr) {
		if call, ok := expression.(*ast.CallExpr); ok {
			if member, ok := call.Func.(*ast.MemberExpr); ok && member.Field == "orderBy" {
				call.Args[0].Value = &ast.CallExpr{Pos: call.Args[0].Value.GetPos(), Func: call.Args[0].Value}
			}
		}
	})
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
	generated, err := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids}).Generate(input, "generated", nil)
	if err == nil || generated != nil || !strings.Contains(err.Error(), "unvalidated order selector") || !strings.Contains(err.Error(), "permission.luxo:") {
		t.Fatalf("unvalidated order selector escaped formal generation: output=%v error=%v", generated, err)
	}
}

func TestFormalGenerateOrderArgumentBoundaries(t *testing.T) {
	for _, sample := range []struct{ query, clause string }{
		{`Item.orderBy().all()`, `.OrderBy()`},
		{`Item.orderBy(id.asc, it.name.desc).all()`, `.OrderBy("\"id\" ASC", "\"name\" DESC")`},
		{`Item.findMany(order: id.asc, order: name.desc)`, `.OrderBy("\"id\" ASC").OrderBy("\"name\" DESC")`},
		{`findMany(Item, order: id.asc, order: name.desc)`, `.OrderBy("\"id\" ASC").OrderBy("\"name\" DESC")`},
	} {
		t.Run(sample.query, func(t *testing.T) {
			input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id name: String } api sorted(): [Item] { return `+sample.query+` }`)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "name": 2}}})
			generated, err := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids}).Generate(input, "generated", nil)
			if err != nil {
				t.Fatal(err)
			}
			if handler := string(generated.Files["handler.gen.go"]); !strings.Contains(handler, sample.clause) {
				t.Fatalf("sort argument boundaries changed: %s\n%s", sample.query, handler)
			}
		})
	}
}

func TestFormalGenerateOrderFieldNamedIt(t *testing.T) {
	for _, sample := range []struct{ expression, clause string }{
		{`it`, `"\"it\" ASC"`}, {`it.asc`, `"\"it\" ASC"`}, {`it.desc`, `"\"it\" DESC"`},
		{`it.it`, `"\"it\" ASC"`}, {`it.it.desc`, `"\"it\" DESC"`},
		{`it.asc.desc`, `"\"asc\" DESC"`}, {`it.desc.asc`, `"\"desc\" ASC"`},
	} {
		for name, query := range map[string]string{
			"direct": `Item.orderBy(` + sample.expression + `).all()`, "selected": `Item.select().orderBy(` + sample.expression + `).all()`,
			"method": `Item.findMany(order: ` + sample.expression + `)`, "function": `findMany(Item, order: ` + sample.expression + `)`,
		} {
			t.Run(name+"/"+sample.expression, func(t *testing.T) {
				input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id it: Int asc: Int desc: Int } api sorted(): [Item] { return `+query+` }`)
				if len(input.Errors) != 0 {
					t.Fatal(input.Errors)
				}
				ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "it": 2, "asc": 3, "desc": 4}}})
				generated, err := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids}).Generate(input, "generated", nil)
				if err != nil {
					t.Fatal(err)
				}
				if handler := string(generated.Files["handler.gen.go"]); !strings.Contains(handler, ".OrderBy("+sample.clause+")") {
					t.Fatalf("field it lost its existing sort semantics: %s\n%s", query, handler)
				}
			})
		}
	}
}

func TestFormalGenerateScopedOrderSelectors(t *testing.T) {
	for _, sample := range []struct{ expression, clause string }{
		{`id.desc`, `"\"id\" DESC"`}, {`it.desc`, `"\"it\" DESC"`}, {`it.asc.desc`, `"\"asc\" DESC"`},
	} {
		for _, prefix := range []string{"", "where(id > 0)."} {
			input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id it: Int asc: Int scope sorted = `+prefix+`orderBy(`+sample.expression+`) } api sorted(): [Item] @scope(sorted) { return Item.all() }`)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "it": 2, "asc": 3}}})
			generated, err := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids}).Generate(input, "generated", nil)
			if err != nil {
				t.Fatal(err)
			}
			if handler := string(generated.Files["handler.gen.go"]); !strings.Contains(handler, ".OrderBy("+sample.clause+")") {
				t.Fatalf("scope sort lost its field or direction: %s\n%s", sample.expression, handler)
			}
		}
	}
}

func TestFormalGenerateOrderQualifierIgnoresNonColumnIt(t *testing.T) {
	for _, sample := range []struct {
		fields string
		ids    map[string]int
	}{
		{`otherId: Int it: Other @by(id, otherId)`, map[string]int{"id": 1, "asc": 2, "otherId": 3, "it": 4}},
		{`children: [Other] @by(itemId, id) val it: Int get @count(children)`, map[string]int{"id": 1, "asc": 2, "children": 3, "it": 4}},
	} {
		input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id asc: Int `+sample.fields+` } model Other @noTime { id: Int @id itemId: Int } api sorted(): [Item] { return Item.orderBy(it.asc).all() }`)
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": sample.ids, "Other": {"id": 1, "itemId": 2}}})
		generated, err := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids}).Generate(input, "generated", nil)
		if err != nil {
			t.Fatal(err)
		}
		if handler := string(generated.Files["handler.gen.go"]); !strings.Contains(handler, `.OrderBy("\"asc\" ASC")`) {
			t.Fatal("a non-column field named it shadowed the row qualifier", handler)
		}
	}
}

func TestCompileOrderByChainItQualifiedField(t *testing.T) {
	c := newCompiler(nil)
	var b strings.Builder
	c.compileOrderByChain(&b, "", []*ast.NamedArg{
		{Value: &ast.MemberExpr{
			Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "createdAt"},
			Field:  "desc",
		}},
	})
	out := b.String()
	if !strings.Contains(out, `"\"created_at\" DESC"`) {
		t.Fatalf("it-qualified field should not become a SQL table qualifier, got %q", out)
	}
}

func TestCompileModifierMethodProjectionSelection(t *testing.T) {
	for _, sample := range []struct {
		name, client, want string
		projection         loadProjection
		private            bool
	}{
		{"fixed-columns", "", `app.User.Where().Select(selectUserSQLColumns([]*selection.Field{}, "name")...).All(ctx)`, loadProjection{columns: [][]string{{"name"}}}, false},
		{"function-private-client", functionSelectionParameter, `app.User.Where().Select((*User)(nil).loadSQLColumns(` + functionSelectionParameter + `)...).All(ctx)`, loadProjection{client: true, logic: "[]*selection.Field{}"}, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			models := makeModels("User")
			if sample.private {
				models["User"].Fields = append(models["User"].Fields, testField("secret", "String", directive("hidden")))
			}
			c := newCompiler(models)
			selectCall := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "select"}}
			c.querySelections = map[ast.Expr]loadProjection{selectCall: sample.projection}
			c.clientSelection = sample.client
			got := c.compileModelChain("User", []chainLink{{method: "select", expr: selectCall}, {method: "all"}})
			if got != sample.want {
				t.Fatalf("projection changed SQL columns or private selection: got %s; want %s", got, sample.want)
			}
		})
	}
}

func TestCompileFindReadModifiers(t *testing.T) {
	for _, sample := range []struct {
		name, want string
		value      ast.Expr
	}{
		{"where", "app.User.Where(UserWhere.Id.Eq(key)).All(ctx)", &ast.BinaryExpr{Left: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "id"}, Op: "==", Right: &ast.Ident{Name: "key"}}},
		{"limit", "app.User.Where().Limit(int(amount)).All(ctx)", &ast.Ident{Name: "amount"}},
		{"offset", "app.User.Where().Offset(int(amount)).All(ctx)", &ast.Ident{Name: "amount"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			c := newCompiler(makeModels("User"))
			got := c.compileModelChain("User", []chainLink{{method: "findMany", args: []*ast.NamedArg{{Name: sample.name, Value: sample.value}}}})
			if got != sample.want {
				t.Fatalf("named find modifier changed SQL or argument conversion: got %s; want %s", got, sample.want)
			}
		})
	}
}

// ─── compileForExpr — range expr variant ────────────────────────────────────

func TestCompileForExprRangeCollect(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName: "i",
		Collection: &ast.RangeExpr{
			Start: &ast.Literal{Kind: token.Int, Value: "1"},
			End:   &ast.Literal{Kind: token.Int, Value: "5"},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.Ident{Name: "i"}},
		}},
	})
	if !strings.Contains(got, "int64(1)") || !strings.Contains(got, "_result") {
		t.Fatalf("for-range expr should generate range loop with _result, got:\n%s", got)
	}
}

func TestCompileForExprWithReturnStmt(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ReturnStmt{Value: &ast.Ident{Name: "item"}},
		}},
	})
	if !strings.Contains(got, "item") && !strings.Contains(got, "_result") {
		t.Fatalf("for expr with return should collect results, got:\n%s", got)
	}
}

// ─── compileForExpr — yield mode (single value) ────────────────────────────

// TestCompileForExprWithYield — yield exits loop, returns single value
func TestCompileForExprWithYield(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.YieldExpr{Value: &ast.Ident{Name: "item"}}},
		}},
	})
	// Should be a closure returning single any, not []any
	if strings.Contains(got, "[]any") {
		t.Fatalf("yield for-expr should NOT collect into []any, got:\n%s", got)
	}
	if !strings.Contains(got, "func() any") {
		t.Fatalf("yield for-expr should return func() any, got:\n%s", got)
	}
	if !strings.Contains(got, "return item") {
		t.Fatalf("yield should compile to return inside closure, got:\n%s", got)
	}
	if !strings.Contains(got, "return nil") {
		t.Fatalf("yield for-expr should return nil as fallback, got:\n%s", got)
	}
	if !strings.Contains(got, "for _, item := range items") {
		t.Fatalf("missing range loop, got:\n%s", got)
	}
}

// TestCompileForExprNoYield — loop completes without yield (map mode)
func TestCompileForExprNoYield(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "item"}, Field: "id"}},
		}},
	})
	// Map mode: should collect into []any
	if !strings.Contains(got, "[]any") {
		t.Fatalf("non-yield for-expr should collect into []any, got:\n%s", got)
	}
	if !strings.Contains(got, "_result = append(_result,") {
		t.Fatalf("non-yield for-expr should append to _result, got:\n%s", got)
	}
}

// TestCompileYieldInNestedIf — yield inside if inside for
func TestCompileYieldInNestedIf(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName:    "item",
		Collection: &ast.Ident{Name: "items"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.IfStmt{
				Condition: &ast.BinaryExpr{
					Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "item"}, Field: "id"},
					Op:    "==",
					Right: &ast.Ident{Name: "targetId"},
				},
				Then: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.YieldExpr{Value: &ast.Ident{Name: "item"}}},
				}},
			},
		}},
	})
	if !strings.Contains(got, "func() any") {
		t.Fatalf("yield in nested if should use single-value closure, got:\n%s", got)
	}
	if !strings.Contains(got, "return item") {
		t.Fatalf("yield in nested if should compile to return, got:\n%s", got)
	}
	if !strings.Contains(got, "return nil") {
		t.Fatalf("should have nil fallback, got:\n%s", got)
	}
	if strings.Contains(got, "[]any") {
		t.Fatalf("yield for-expr should NOT use []any, got:\n%s", got)
	}
}

// TestCompileForExprYieldWithRange — yield with range collection
func TestCompileForExprYieldWithRange(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.ForStmt{
		VarName: "i",
		Collection: &ast.RangeExpr{
			Start: &ast.Literal{Kind: token.Int, Value: "0"},
			End:   &ast.Literal{Kind: token.Int, Value: "10"},
		},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.IfStmt{
				Condition: &ast.BinaryExpr{
					Left:  &ast.Ident{Name: "i"},
					Op:    ">",
					Right: &ast.Literal{Kind: token.Int, Value: "5"},
				},
				Then: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.YieldExpr{Value: &ast.Ident{Name: "i"}}},
				}},
			},
		}},
	})
	if !strings.Contains(got, "func() any") {
		t.Fatalf("yield range for-expr should use single-value closure, got:\n%s", got)
	}
	if !strings.Contains(got, "for i := int64(0); i <= 10; i++") {
		t.Fatalf("missing C-style range loop, got:\n%s", got)
	}
	if !strings.Contains(got, "return i") {
		t.Fatalf("yield should compile to return, got:\n%s", got)
	}
	if !strings.Contains(got, "return nil") {
		t.Fatalf("should have nil fallback, got:\n%s", got)
	}
}

// ─── compileTemplate — non-string expression ────────────────────────────────

func TestCompileTemplateWithIntExpr(t *testing.T) {
	c := newCompiler(nil)
	c.vars["count"] = valType{name: "Int"}
	got := c.compileExpr(&ast.TemplateString{
		Parts: []ast.Expr{
			&ast.Literal{Kind: token.String, Value: "count: "},
			&ast.Ident{Name: "count"},
		},
	})
	if !strings.Contains(got, "strconv.AppendInt") {
		t.Fatalf("int expr in template should use AppendInt, got:\n%s", got)
	}
}

func TestCompileTemplateWithStringMember(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			},
		},
	}
	c := newCompiler(models)
	c.vars["user"] = valType{isModel: true, name: "User"}
	got := c.compileExpr(&ast.TemplateString{
		Parts: []ast.Expr{
			&ast.Literal{Kind: token.String, Value: "hello "},
			&ast.MemberExpr{TypeTagged: ast.TypeTagged{TypeTag: "String"}, Object: &ast.Ident{Name: "user"}, Field: "name"},
		},
	})
	if !strings.Contains(got, "_templatePart1 := user.Name") || !strings.Contains(got, "WriteString(_templatePart1)") {
		t.Fatalf("string member in template should be evaluated once and written directly, got:\n%s", got)
	}
}

// ─── compileWhen — subject switch, type switch, no-else ─────────────────────

func TestCompileWhenSubjectSwitch(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Subject: &ast.Ident{Name: "status"},
		Branches: []*ast.WhenBranch{
			{Condition: &ast.Literal{Kind: token.String, Value: "active"}, Body: &ast.Literal{Kind: token.Int, Value: "1"}},
			{Condition: &ast.Literal{Kind: token.String, Value: "inactive"}, Body: &ast.Literal{Kind: token.Int, Value: "0"}},
		},
	})
	if !strings.Contains(got, "switch status") {
		t.Fatalf("when with subject should generate switch, got:\n%s", got)
	}
}

func TestCompileWhenTypeSwitch(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Subject: &ast.Ident{Name: "val"},
		Branches: []*ast.WhenBranch{
			{IsType: "string", Body: &ast.Literal{Kind: token.String, Value: "str"}},
			{IsType: "int64", Body: &ast.Literal{Kind: token.String, Value: "num"}},
		},
	})
	if !strings.Contains(got, "switch val.(type)") {
		t.Fatalf("when with isType should generate type switch, got:\n%s", got)
	}
	if !strings.Contains(got, "case string:") {
		t.Fatalf("should have case string, got:\n%s", got)
	}
}

func TestCompileWhenWithElse(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.WhenExpr{
		Branches: []*ast.WhenBranch{
			{Condition: &ast.Ident{Name: "x"}, Body: &ast.Literal{Kind: token.Int, Value: "1"}},
		},
		Else: &ast.Literal{Kind: token.Int, Value: "0"},
	})
	if !strings.Contains(got, "default:") {
		t.Fatalf("when with else should have default, got:\n%s", got)
	}
	if strings.Count(got, "return ") != 2 {
		t.Fatalf("exhaustive when must not emit an unreachable fallback return:\n%s", got)
	}
}

// ─── compileVal — paginate + all → _total ───────────────────────────────────

func TestCompileValPaginateAllWithCount(t *testing.T) {
	models := makeModels("Post")
	c := newCompiler(models)
	c.paginate = true
	c.compileStmt(&ast.ValStmt{
		Name: "posts",
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "all"},
			Args: []*ast.NamedArg{},
		},
	})
	out := compilerOut(c)
	if !strings.Contains(out, "_luxoTotalPosts") {
		t.Fatalf("paginate + all should generate a variable-specific total, got:\n%s", out)
	}
	if !strings.Contains(out, "AllWithCount") {
		t.Fatalf("paginate + all should call AllWithCount, got:\n%s", out)
	}
}

func TestCompilePaginatedLoadUsesInMemoryTotal(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	c.paginate = true
	load := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
		Args: []*ast.NamedArg{{Name: "userId", Value: &ast.Ident{Name: "userId"}}},
	}
	c.compileStmt(&ast.ValStmt{Name: "posts", Value: load})
	c.compileReturn(&ast.ReturnStmt{Value: &ast.Ident{Name: "posts"}})

	out := compilerOut(c)
	if !strings.Contains(out, "posts, err := app.loaders.PostByUserId.Load") {
		t.Fatalf("paginated load must use its two-value result, got:\n%s", out)
	}
	if !strings.Contains(out, "_luxoTotal1 := int64(len(posts))") {
		t.Fatalf("paginated load must use in-memory total, got:\n%s", out)
	}
	if strings.Contains(out, "posts, _luxoTotalPosts, err :=") {
		t.Fatalf("paginated load was treated as AllWithCount, got:\n%s", out)
	}
}

// ─── compileTerminalMethod — paginate all, sum with column arg ──────────────

func TestCompileTerminalMethodSumWithColumn(t *testing.T) {
	models := makeModels("Order")
	c := newCompiler(models)
	got := c.compileModelChain("Order", []chainLink{
		{method: "sum", args: []*ast.NamedArg{
			{Value: &ast.LambdaExpr{
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "amount"}},
				}},
			}},
		}},
	})
	if !strings.Contains(got, `.Sum(ctx, "\"amount\"")`) {
		t.Fatalf("sum with lambda should extract column, got %q", got)
	}
}

// ─── resolveQueryType — more terminal methods ───────────────────────────────

func TestResolveQueryTypeAggregates(t *testing.T) {
	models := makeModels("Order")
	c := newCompiler(models)
	tests := []struct {
		method string
		want   string
	}{
		{"exists", "Boolean"},
		{"count", "Int"},
		{"update", "Int"},
		{"delete", "Int"},
		{"sum", "Int"},
		{"avg", "Float"},
		{"min", "Int"},
		{"max", "Int"},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			expr := &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Order"}, Field: tt.method},
				Args: []*ast.NamedArg{},
			}
			vt := c.resolveQueryType(expr)
			if vt.name != tt.want {
				t.Errorf("resolveQueryType(%s) = %q, want %q", tt.method, vt.name, tt.want)
			}
		})
	}
}

// ─── compileAwaitStmt — non-val statements in await ─────────────────────────

func TestCompileAwaitWithNonValStmts(t *testing.T) {
	models := makeModels("User")
	c := newCompiler(models)
	c.compileStmt(&ast.ExprStmt{Expr: &ast.AwaitExpr{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{
				Name: "user",
				Value: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "first"},
					Args: []*ast.NamedArg{},
				},
			},
			// Non-val statement mixed in
			&ast.ExprStmt{Expr: &ast.CallExpr{
				Func: &ast.Ident{Name: "doSomething"},
				Args: []*ast.NamedArg{},
			}},
		}},
	}})
	out := compilerOut(c)
	if !strings.Contains(out, "api.NewTaskGroup") {
		t.Fatalf("await with val should use errgroup, got:\n%s", out)
	}
	if !strings.Contains(out, "doSomething()") {
		t.Fatalf("non-val stmt in await should be compiled after, got:\n%s", out)
	}
}

// ─── compileLoad ───────────────────────────────────────────────────────────

func TestWriteReturnByTypePaginatedList_NoTotal(t *testing.T) {
	c := newCompiler(nil)
	c.paginate = true
	c.writeReturnByType("posts", valType{isModel: true, isList: true, name: "Post"})
	out := compilerOut(c)
	if !strings.Contains(out, "WriteColumnarPost(req.Buf, posts, req.FieldMask)") {
		t.Fatalf("missing WriteColumnar, got:\n%s", out)
	}
	for _, want := range []string{
		"_luxoTotal1 := int64(len(posts))",
		"posts = posts[_luxoStart1:_luxoEnd1]",
		"codec.AppendSvarint(req.Buf.B, _luxoTotal1)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("in-memory pagination missing %q, got:\n%s", want, out)
		}
	}
}

func TestCompilePaginatedModelListLiteral(t *testing.T) {
	c := newCompiler(makeModels("User"))
	c.paginate = true
	c.api.ReturnType = &ast.TypeRef{Name: "User", IsList: true}
	c.compileStmt(&ast.ValStmt{Name: "users", Value: &ast.ListExpr{}})
	c.compileReturn(&ast.ReturnStmt{Value: &ast.Ident{Name: "users"}})

	out := compilerOut(c)
	for _, want := range []string{
		"users := []*User{}",
		"_luxoTotal1 := int64(len(users))",
		"WriteColumnarUser(req.Buf, users, req.FieldMask)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("paginated model list literal missing %q, got:\n%s", want, out)
		}
	}
}

func TestCompileReturnPaginatedQueryUsesExactTotal(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	c.paginate = true
	c.api.ReturnType = &ast.TypeRef{Name: "Post", IsList: true}
	c.compileReturn(&ast.ReturnStmt{Value: &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "all"},
	}})

	out := compilerOut(c)
	for _, want := range []string{
		"_result, _luxoTotal1, err := app.Post.Where().Limit(req.PageSize).Offset((req.Page - 1) * req.PageSize).AllWithCount(ctx)",
		"codec.AppendSvarint(req.Buf.B, _luxoTotal1)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("direct paginated query missing %q, got:\n%s", want, out)
		}
	}
}

func TestPaginatedQueryTotalsDoNotContaminateVariables(t *testing.T) {
	c := newCompiler(makeModels("Post", "User"))
	c.paginate = true
	for _, query := range []struct{ variable, model string }{{"posts", "Post"}, {"users", "User"}} {
		c.compileStmt(&ast.ValStmt{Name: query.variable, Value: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: query.model}, Field: "all"},
		}})
	}
	c.writeReturnByType("posts", valType{isModel: true, isList: true, name: "Post"})

	out := compilerOut(c)
	if !strings.Contains(out, "posts, _luxoTotalPosts, err :=") || !strings.Contains(out, "users, _luxoTotalUsers, err :=") {
		t.Fatalf("query totals must use distinct variables, got:\n%s", out)
	}
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, _luxoTotalPosts)") {
		t.Fatalf("returned list used another query's total, got:\n%s", out)
	}
}

func TestPaginatedQueryTotalFollowsListAlias(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	c.paginate = true
	c.compileStmt(&ast.ValStmt{Name: "posts", Value: &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "all"},
	}})
	c.compileStmt(&ast.ValStmt{Name: "result", Value: &ast.Ident{Name: "posts"}})
	c.compileReturn(&ast.ReturnStmt{Value: &ast.Ident{Name: "result"}})

	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, _luxoTotalPosts)") {
		t.Fatalf("aliased query result lost its exact total, got:\n%s", out)
	}
	if strings.Contains(out, "int64(len(result))") {
		t.Fatalf("aliased query result was paginated twice, got:\n%s", out)
	}
}

func TestCompileLoad_PK(t *testing.T) {
	c := newCompiler(makeModels("User"))
	var b strings.Builder
	c.compileLoad(&b, "User", []*ast.NamedArg{
		{Value: &ast.Ident{Name: "userId"}},
	})
	got := b.String()
	if !strings.Contains(got, "app.loaders.ExtendUser.Load(ctx, userId, nil)") {
		t.Errorf("PK load: got %q", got)
	}
}

func TestCompileRemoteLoadUsesOnlyReferencedFields(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Project": testModel("Project", nil, []*ast.FieldDecl{
			testField("id", "Int"),
			testField("name", "String"),
			testField("description", "String"),
			testField("owner", "User"),
		}),
		"User": testModel("User", nil, []*ast.FieldDecl{
			testField("id", "Int"),
			testField("name", "String"),
			testField("email", "String"),
		}),
	}
	apiDecl := &ast.ApiDecl{
		Name: "releaseReadiness",
		Pos:  token.Position{File: "origin/task/stats.luxo"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{Name: "project", Value: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Project"}, Field: "load"},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "projectId"}}},
			}},
			&ast.ReturnStmt{Value: &ast.ObjectExpr{Fields: []*ast.NamedArg{
				{Name: "projectName", Value: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "name"}},
				{Name: "ownerName", Value: &ast.MemberExpr{Object: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "owner"}, Field: "name"}},
			}}},
		}},
	}
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{ModelModule: map[string]string{
		"Project": "project",
		"User":    "user",
	}}})
	c := newCompiler(models)
	c.generator = generator
	c.api = apiDecl
	c.loadSelections = analyzeLoadProjections(apiDecl.Body, models, apiDecl.ReturnType)
	c.compileHandlerBody(apiDecl.Body.Stmts)

	got := compilerOut(c)
	want := `app.loaders.ExtendProject.Load(ctx, projectId, []*selection.Field{{Name: "name"}, {Name: "owner", Children: []*selection.Field{{Name: "name"}}}})`
	if !strings.Contains(got, want) {
		t.Fatalf("remote load must use the statically referenced fields:\n%s", got)
	}
	for _, unwanted := range []string{`Name: "description"`, `Name: "email"`} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("remote load selected an unused field %s:\n%s", unwanted, got)
		}
	}
}

func TestCompileLoad_SingleFK(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	var b strings.Builder
	c.compileLoad(&b, "Post", []*ast.NamedArg{
		{Name: "userId", Value: &ast.Ident{Name: "uid"}},
	})
	got := b.String()
	if !strings.Contains(got, "app.loaders.PostByUserId.Load(ctx, uid, nil)") {
		t.Errorf("FK load: got %q", got)
	}
}

func TestCompileLoad_CompositeKey(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	var b strings.Builder
	c.compileLoad(&b, "Post", []*ast.NamedArg{
		{Name: "userId", Value: &ast.Ident{Name: "uid"}},
		{Name: "type", Value: &ast.Literal{Kind: token.String, Value: "article"}},
	})
	got := b.String()
	if !strings.Contains(got, "PostByUserIdAndType") {
		t.Errorf("composite load: got %q", got)
	}
	if !strings.Contains(got, "PostByUserIdAndTypeKey{") {
		t.Errorf("composite key struct: got %q", got)
	}
}

func TestCompileLoad_Empty(t *testing.T) {
	c := newCompiler(nil)
	var b strings.Builder
	c.compileLoad(&b, "User", nil)
	if b.Len() != 0 {
		t.Error("empty args should produce no output")
	}
}

// ─── resolveQueryType ──────────────────────────────────────────────────────

func TestResolveQueryType_Load_PK(t *testing.T) {
	c := newCompiler(makeModels("User"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
	}
	vt := c.resolveQueryType(expr)
	if !vt.isModel || vt.name != "User" {
		t.Errorf("PK load should return model User, got %+v", vt)
	}
	if vt.isList || !vt.nullable {
		t.Error("PK load should return a nullable single model")
	}
}

func TestResolveQueryType_Load_FK(t *testing.T) {
	c := newCompiler(makeModels("Post"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
		Args: []*ast.NamedArg{{Name: "userId", Value: &ast.Ident{Name: "uid"}}},
	}
	vt := c.resolveQueryType(expr)
	if !vt.isModel || vt.name != "Post" {
		t.Errorf("FK load should return model Post, got %+v", vt)
	}
	if !vt.isList || vt.nullable {
		t.Error("FK load should return a non-null model list")
	}
}

func TestResolveQueryType_Exists(t *testing.T) {
	c := newCompiler(makeModels("User"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
				Args: []*ast.NamedArg{{Name: "id", Value: &ast.Literal{Kind: token.Int, Value: "1"}}},
			},
			Field: "exists",
		},
	}
	vt := c.resolveQueryType(expr)
	if vt.name != "Boolean" {
		t.Errorf("exists should return Boolean, got %+v", vt)
	}
}

func TestResolveQueryType_Count(t *testing.T) {
	c := newCompiler(makeModels("User"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
			},
			Field: "count",
		},
	}
	vt := c.resolveQueryType(expr)
	if vt.name != "Int" {
		t.Errorf("count should return Int, got %+v", vt)
	}
}

func TestResolveQueryType_Sum(t *testing.T) {
	c := newCompiler(makeModels("Order"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "Order"},
			Field:  "sum",
		},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Value: "amount"}}},
	}
	vt := c.resolveQueryType(expr)
	if vt.name != "Int" {
		t.Errorf("sum should return Int, got %+v", vt)
	}
}

func TestResolveQueryType_Update(t *testing.T) {
	c := newCompiler(makeModels("User"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
			},
			Field: "update",
		},
	}
	vt := c.resolveQueryType(expr)
	if vt.name != "Int" {
		t.Errorf("update should return Int, got %+v", vt)
	}
}

func TestResolveQueryType_Delete(t *testing.T) {
	c := newCompiler(makeModels("User"))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "where"},
			},
			Field: "delete",
		},
	}
	vt := c.resolveQueryType(expr)
	if vt.name != "Int" {
		t.Errorf("delete should return Int, got %+v", vt)
	}
}

func TestResolveQueryType_NonModel(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "notAModel"}, Field: "find"},
	}
	vt := c.resolveQueryType(expr)
	if vt.isModel || vt.name != "" {
		t.Errorf("non-model should return empty, got %+v", vt)
	}
}

func TestResolveQueryType_ShortChain(t *testing.T) {
	c := newCompiler(nil)
	vt := c.resolveQueryType(&ast.Ident{Name: "x"})
	if vt.isModel || vt.name != "" {
		t.Errorf("short chain should return empty, got %+v", vt)
	}
}

// ─── String method compilation tests ─────────────────────────────────────────

func TestCompileStringTransformAll(t *testing.T) {
	tests := []struct {
		method string
		nargs  int
		args   []string
		want   string
	}{
		{"lowercase", 0, nil, "strings.ToLower(s)"},
		{"uppercase", 0, nil, "strings.ToUpper(s)"},
		{"trim", 0, nil, "strings.TrimSpace(s)"},
		{"trimStart", 0, nil, `strings.TrimLeft(s, " ")`},
		{"trimStart", 1, []string{`"-"`}, `strings.TrimLeft(s, "-")`},
		{"trimEnd", 0, nil, `strings.TrimRight(s, " ")`},
		{"trimEnd", 1, []string{`"-"`}, `strings.TrimRight(s, "-")`},
		{"reversed", 0, nil, "str.Reverse(s)"},
		{"replace", 2, []string{`"a"`, `"b"`}, `strings.ReplaceAll(s, "a", "b")`},
		{"replaceAll", 2, []string{`"a"`, `"b"`}, `strings.ReplaceAll(s, "a", "b")`},
		{"substring", 2, []string{"1", "5"}, ""},
		{"substring", 1, []string{"3"}, ""},
		{"repeat", 1, []string{"3"}, ""},
		{"padStart", 2, []string{"10", `" "`}, `str.PadLeft(s, int(10), " ")`},
		{"padEnd", 2, []string{"10", `" "`}, `str.PadRight(s, int(10), " ")`},
		{"split", 1, []string{`","`}, `strings.Split(s, ",")`},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			arg := func(i int) string {
				if i < len(tt.args) {
					return tt.args[i]
				}
				return ""
			}
			got := compileStringTransform(tt.method, func() string { return "s" }, arg, tt.nargs)
			if got != tt.want {
				t.Errorf("compileStringTransform(%q) = %q, want %q", tt.method, got, tt.want)
			}
		})
	}
}

func TestCompileStringQueryAll(t *testing.T) {
	tests := []struct {
		method string
		nargs  int
		args   []string
		want   string
	}{
		{"contains", 1, []string{`"x"`}, `strings.Contains(s, "x")`},
		{"startsWith", 1, []string{`"pre"`}, `strings.HasPrefix(s, "pre")`},
		{"endsWith", 1, []string{`".go"`}, `strings.HasSuffix(s, ".go")`},
		{"isEmpty", 0, nil, "(len(s) == 0)"},
		{"matches", 1, []string{`"^[a-z]+$"`}, `str.Matches("^[a-z]+$", s)`},
		{"length", 0, nil, "int64(len(s))"},
		{"size", 0, nil, "int64(len(s))"},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			arg := func(i int) string {
				if i < len(tt.args) {
					return tt.args[i]
				}
				return ""
			}
			got := compileStringQuery(tt.method, func() string { return "s" }, arg, tt.nargs)
			if got != tt.want {
				t.Errorf("compileStringQuery(%q) = %q, want %q", tt.method, got, tt.want)
			}
		})
	}
}

func TestCompileStringConvertAll(t *testing.T) {
	if got := compileStringConvert("toInt", func() string { return "s" }); got != `convert.StringToInt(s)` {
		t.Errorf("toInt = %q", got)
	}
	if got := compileStringConvert("toFloat", func() string { return "s" }); got != `convert.StringToFloat(s)` {
		t.Errorf("toFloat = %q", got)
	}
	if got := compileStringConvert("unknown", func() string { return "s" }); got != "" {
		t.Errorf("unknown should return empty, got %q", got)
	}
}

func TestCompileFieldExpr_ChainedMethods(t *testing.T) {
	// it.trim().lowercase() → strings.ToLower(strings.TrimSpace(varName))
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.CallExpr{
				Func: &ast.MemberExpr{
					Object: &ast.Ident{Name: "it"},
					Field:  "trim",
				},
			},
			Field: "lowercase",
		},
	}
	got := compileFieldExpr(expr, "nameVal")
	if got != "strings.ToLower(strings.TrimSpace(nameVal))" {
		t.Errorf("chained = %q", got)
	}
}

func TestCompileFieldExpr_ItIdent(t *testing.T) {
	got := compileFieldExpr(&ast.Ident{Name: "it"}, "val")
	if got != "val" {
		t.Errorf("it → %q, want val", got)
	}
}

func TestCompileFieldExpr_Literal(t *testing.T) {
	got := compileFieldExpr(&ast.Literal{Kind: token.String, Value: "hello"}, "v")
	if got != `"hello"` {
		t.Errorf("literal = %q", got)
	}
	got = compileFieldExpr(&ast.Literal{Kind: token.Int, Value: "42"}, "v")
	if got != "42" {
		t.Errorf("int literal = %q", got)
	}
}

func TestCompileMyField(t *testing.T) {
	if got := compileMyField(&ast.MemberExpr{Field: "id"}, "identity"); got != "api.IdentityID(identity)" {
		t.Errorf("my.id = %q", got)
	}
	if got := compileMyField(&ast.MemberExpr{Field: "role"}, "identity"); got != `api.IdentityInt(identity, "role")` {
		t.Errorf("my.role = %q", got)
	}
}

func TestYieldDetectionNilAndVariableInitializer(t *testing.T) {
	if containsYield(nil) || containsYieldExpr(nil) {
		t.Fatal("absent bodies and expressions must not produce yields")
	}
	for _, value := range []ast.Expr{nil, &ast.Ident{Name: "value"}, &ast.YieldExpr{Value: &ast.Ident{Name: "value"}}} {
		_, want := value.(*ast.YieldExpr)
		block := &ast.Block{Stmts: []ast.Stmt{&ast.ValStmt{Name: "selected", Value: value}}}
		if got := containsYield(block); got != want {
			t.Fatalf("initializer %T: yield=%v, want=%v", value, got, want)
		}
	}
}

func TestInferMyFieldType(t *testing.T) {
	myRole := &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"}
	// String literal → IdentityString
	compiled := `api.IdentityInt(identity, "role")`
	got := inferMyFieldType(compiled, myRole, &ast.Literal{Kind: token.String, Value: "admin"}, "identity")
	if !strings.Contains(got, "IdentityString") {
		t.Errorf("string context should use IdentityString, got %q", got)
	}
	// Int literal → stays IdentityInt
	got = inferMyFieldType(compiled, myRole, &ast.Literal{Kind: token.Int, Value: "5"}, "identity")
	if !strings.Contains(got, "IdentityInt") {
		t.Errorf("int context should use IdentityInt, got %q", got)
	}
	// Non-my expr → unchanged
	got = inferMyFieldType("something", &ast.Ident{Name: "x"}, &ast.Literal{Kind: token.String, Value: "a"}, "identity")
	if got != "something" {
		t.Errorf("non-my should be unchanged, got %q", got)
	}
	for _, other := range []ast.Expr{&ast.Ident{Name: "expectedRole"}, &ast.Literal{Kind: token.True, Value: "true"}} {
		if got := inferMyFieldType(compiled, myRole, other, "identity"); got != compiled {
			t.Errorf("unresolved comparison context changed identity access: %q", got)
		}
	}
}

// ─── compileStringMethod integration (dispatches to sub-functions) ──────────

func TestCompileStringMethodDoesNotEvaluateUnknownReceiver(t *testing.T) {
	c := newCompiler(nil)
	c.functions = map[string]*ast.FnDecl{"receiver": {Name: "receiver", ReturnType: &ast.TypeRef{Name: "String"}, Body: &ast.Block{}}}
	call := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.CallExpr{Func: &ast.Ident{Name: "receiver"}}, Field: "unknown"}}
	if got := c.compileStringMethod(call); got != "" || c.b.Len() != 0 || c.resultTmp != 0 {
		t.Fatalf("method probe emitted receiver effects: %q / %s", got, c.b.String())
	}
}

func TestCompileStringMethod_ViaCallExpr(t *testing.T) {
	c := newCompiler(nil)
	// s.lowercase() → strings.ToLower(s)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "s"}, Field: "lowercase"},
	}
	got := c.compileStringMethod(expr)
	if got != "strings.ToLower(s)" {
		t.Errorf("got %q", got)
	}
}

func TestCompileStringMethod_NotMember(t *testing.T) {
	c := newCompiler(nil)
	// Plain function call → not a string method
	expr := &ast.CallExpr{Func: &ast.Ident{Name: "foo"}}
	got := c.compileStringMethod(expr)
	if got != "" {
		t.Errorf("non-member should return empty, got %q", got)
	}
}

func TestCompileStringMethod_Unknown(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "s"}, Field: "unknownMethod"},
	}
	got := c.compileStringMethod(expr)
	if got != "" {
		t.Errorf("unknown method should return empty, got %q", got)
	}
}

func TestCompileStringMethod_Contains(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "s"}, Field: "contains"},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "x"}}},
	}
	got := c.compileStringMethod(expr)
	if !strings.Contains(got, "strings.Contains") {
		t.Errorf("got %q", got)
	}
}

func TestCompileStringMethod_ToInt(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "s"}, Field: "toInt"},
	}
	got := c.compileStringMethod(expr)
	if !strings.Contains(got, "convert.StringToInt") {
		t.Errorf("got %q", got)
	}
}

func TestCompileFieldExpr_MemberExpr(t *testing.T) {
	got := compileFieldExpr(&ast.MemberExpr{
		Object: &ast.Ident{Name: "it"},
		Field:  "name",
	}, "val")
	if got != "val.Name" {
		t.Errorf("it.name = %q", got)
	}
}

func TestCompileFieldExpr_StringProperties(t *testing.T) {
	if got := compileFieldExpr(&ast.MemberExpr{Field: "length"}, "value"); got != "" {
		t.Fatalf("accepted missing receiver: %q", got)
	}
	value := &ast.Ident{Name: "it"}
	value.SetTypeTag("String")
	for _, test := range []struct{ property, want string }{
		{"length", "int64(len(value))"},
		{"size", "int64(len(value))"},
		{"isEmpty", "(len(value) == 0)"},
	} {
		expression := &ast.MemberExpr{Object: value, Field: test.property}
		if got := compileFieldExpr(expression, "value"); got != test.want {
			t.Fatalf("%s: %q", test.property, got)
		}
	}
	unsupported := &ast.ElvisExpr{}
	unsupported.SetTypeTag("String")
	if got := compileFieldExpr(&ast.MemberExpr{Object: unsupported, Field: "length"}, "value"); got != "" {
		t.Fatalf("accepted unsupported receiver: %q", got)
	}
	value.SetListType(true)
	if got := compileFieldExpr(&ast.MemberExpr{Object: value, Field: "length"}, "value"); got == "int64(len(value))" {
		t.Fatal("treated string list as scalar")
	}
}

func TestCompileFieldExpr_EnumConstant(t *testing.T) {
	for _, member := range []string{"OPEN", "Open"} {
		expr := &ast.MemberExpr{Object: &ast.Ident{Name: "State"}, Field: member, EnumConstant: true}
		if got := compileFieldExpr(expr, "value"); got != "State"+member {
			t.Fatalf("enum constant = %q", got)
		}
		expr.EnumConstant = false
		if got := compileFieldExpr(expr, "value"); got != "" {
			t.Fatalf("unresolved member accepted as enum constant: %q", got)
		}
	}
}

func TestCompileFieldExpr_OtherIdent(t *testing.T) {
	got := compileFieldExpr(&ast.Ident{Name: "other"}, "val")
	if got != "other" {
		t.Errorf("other ident = %q", got)
	}
}

func TestCompileFieldExpr_QueryMethod(t *testing.T) {
	// it.isEmpty() → (len(val) == 0)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "isEmpty"},
	}
	got := compileFieldExpr(expr, "val")
	if got != "(len(val) == 0)" {
		t.Errorf("isEmpty = %q", got)
	}
}

func TestCompileFieldExpr_ConvertMethod(t *testing.T) {
	// it.toInt() → convert.StringToInt(val)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "toInt"},
	}
	got := compileFieldExpr(expr, "val")
	if got != "convert.StringToInt(val)" {
		t.Errorf("toInt = %q", got)
	}
}

func TestCompileFieldExpr_Unsupported(t *testing.T) {
	got := compileFieldExpr(&ast.BinaryExpr{Left: &ast.Ident{Name: "a"}, Op: "<-", Right: &ast.Ident{Name: "b"}}, "val")
	if got != "" {
		t.Errorf("unsupported should be empty, got %q", got)
	}
}

func TestCompileFieldExpr_CallNonMember(t *testing.T) {
	// foo() — CallExpr with Ident func (free function call, no args)
	expr := &ast.CallExpr{Func: &ast.Ident{Name: "foo"}}
	got := compileFieldExpr(expr, "val")
	if got != "foo()" {
		t.Errorf("free function call should compile to foo(), got %q", got)
	}
}

func TestCompileFieldExpr_CallNonMemberWithArgs(t *testing.T) {
	// slugify(it) — free function with argument
	expr := &ast.CallExpr{
		Func: &ast.Ident{Name: "slugify"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "it"}}},
	}
	got := compileFieldExpr(expr, "val")
	if got != "slugify(val)" {
		t.Errorf("slugify(it) should compile to slugify(val), got %q", got)
	}
}

func TestCompileFieldExpr_CallNonIdentFunc(t *testing.T) {
	// CallExpr with non-Ident, non-MemberExpr func — should return empty
	expr := &ast.CallExpr{Func: &ast.Literal{Kind: token.Int, Value: "42"}}
	got := compileFieldExpr(expr, "val")
	if got != "" {
		t.Errorf("non-ident/member call should return empty, got %q", got)
	}
}

func TestCompileFieldExpr_QueryViaCall(t *testing.T) {
	// it.contains("x") — query method in field context
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "contains"},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "x"}}},
	}
	got := compileFieldExpr(expr, "val")
	if !strings.Contains(got, "strings.Contains") {
		t.Errorf("contains = %q", got)
	}
}

func TestCompileFieldExpr_ConvertViaCall(t *testing.T) {
	// it.toFloat() — convert method in field context
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "toFloat"},
	}
	got := compileFieldExpr(expr, "val")
	if !strings.Contains(got, "convert.StringToFloat") {
		t.Errorf("toFloat = %q", got)
	}
}

func TestCompileFieldExpr_UnknownMethod(t *testing.T) {
	// it.unknownMethod() — falls through all three dispatchers
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "unknownMethod"},
	}
	got := compileFieldExpr(expr, "val")
	if got != "" {
		t.Errorf("unknown method should return empty, got %q", got)
	}
}

func TestCompileFieldExpr_ArgFallback(t *testing.T) {
	// it.replace("a", "b") — tests arg() helper inside compileFieldExpr
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "replace"},
		Args: []*ast.NamedArg{
			{Value: &ast.Literal{Kind: token.String, Value: "a"}},
			{Value: &ast.Literal{Kind: token.String, Value: "b"}},
		},
	}
	got := compileFieldExpr(expr, "val")
	if !strings.Contains(got, "strings.ReplaceAll") {
		t.Errorf("replace = %q", got)
	}
}

func TestCompileFieldExpr_MemberNonIt(t *testing.T) {
	// other.field — MemberExpr with non-it object
	got := compileFieldExpr(&ast.MemberExpr{
		Object: &ast.Ident{Name: "other"},
		Field:  "name",
	}, "val")
	if got != "" {
		t.Errorf("non-it member should return empty, got %q", got)
	}
}

func TestCompileBangElvisGuard(t *testing.T) {
	c := newCompiler(nil)
	c.indent = "\t\t"
	e := &ast.BangElvisExpr{
		Left:  &ast.Ident{Name: "exists"},
		Right: &ast.Ident{Name: "AlreadySetup"},
	}
	c.compileBangElvisGuard(e)
	out := c.b.String()
	if !strings.Contains(out, "if exists {") {
		t.Errorf("should check if true: %s", out)
	}
	if !strings.Contains(out, "NewAlreadySetup()") {
		t.Errorf("should compile throw: %s", out)
	}
}

func TestCompileBangElvisExpr(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.BangElvisExpr{
		Left: &ast.Ident{Name: "x"},
	})
	if !strings.Contains(got, "!:") {
		t.Errorf("expr should contain !: marker, got %q", got)
	}
}

func TestCompileElvisGuard_BoolMethod(t *testing.T) {
	c := newCompiler(nil)
	c.indent = "\t\t"
	e := &ast.ElvisExpr{
		Left: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "member"}, Field: "verifyPassword"},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "password"}}},
		},
		Right: &ast.Ident{Name: "InvalidCredentials"},
	}
	c.compileElvisGuard(e)
	out := c.b.String()
	if !strings.Contains(out, "!member.VerifyPassword") {
		t.Errorf("bool ?: should generate if !val: %s", out)
	}
}

func TestCompileElvisGuard_ErrorReturningBool(t *testing.T) {
	c := newCompiler(nil)
	c.indent = "\t\t"
	e := &ast.ElvisExpr{
		Left: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "app"}, Field: "exists"},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "ctx"}}},
		},
		Right: &ast.Ident{Name: "NotFound"},
	}
	c.compileElvisGuard(e)
	out := c.b.String()
	if !strings.Contains(out, "_ok, _err :=") {
		t.Errorf("should generate _ok, _err: %s", out)
	}
	if !strings.Contains(out, "if !_ok") {
		t.Errorf("should check !_ok: %s", out)
	}
}

func TestCompileElvisGuard_ModelQueryFirst(t *testing.T) {
	tests := []struct {
		name         string
		expr         string
		wantNullable bool
	}{
		{name: "first", expr: `Notebook.where(it.id == notebookId).first()`, wantNullable: true},
		{name: "findFirst", expr: `Notebook.findFirst(where: it.id == notebookId)`, wantNullable: true},
		{name: "loadByPK", expr: `Notebook.load(notebookId)`, wantNullable: true},
		{name: "count", expr: `Notebook.where(it.id == notebookId).count()`, wantNullable: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := fmt.Sprintf(`model Notebook @noTime {
	id: Int @id
}

error NotFoundError { code: 404 message: "not found" }

api check(notebookId: Int): Boolean {
	%s ?: throw NotFoundError
	return true
}`, tt.expr)
			input := analyzePermissionFixture(t, source)
			if len(input.Errors) != 0 {
				t.Fatalf("unexpected semantic errors: %v", input.Errors)
			}
			stmt, ok := input.Files[0].APIs[0].Body.Stmts[0].(*ast.ExprStmt)
			if !ok {
				t.Fatalf("expected ExprStmt, got %T", input.Files[0].APIs[0].Body.Stmts[0])
			}
			elvis, ok := stmt.Expr.(*ast.ElvisExpr)
			if !ok {
				t.Fatalf("expected ElvisExpr, got %T", stmt.Expr)
			}
			if got := elvis.Left.IsNullable(); got != tt.wantNullable {
				t.Fatalf("%s IsNullable() = %v, want %v", tt.name, got, tt.wantNullable)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Notebook": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			if err != nil || output == nil {
				t.Fatalf("Generate failed: %v", err)
			}
			out := string(output.Files["handler.gen.go"])
			if !strings.Contains(out, "_defaultQuery1, err :=") {
				t.Fatalf("model query ?: throw should bind result and err:\n%s", out)
			}
			if !strings.Contains(out, "if err != nil {") {
				t.Fatalf("model query ?: throw should propagate query error:\n%s", out)
			}
			if tt.wantNullable {
				if !strings.Contains(out, "if _defaultQuery1 == nil {") {
					t.Fatalf("nullable model query ?: throw should nil-check bound result:\n%s", out)
				}
				if !strings.Contains(out, "return NewNotFoundError()") {
					t.Fatalf("nullable model query ?: throw should return thrown error on nil:\n%s", out)
				}
			} else {
				if strings.Contains(out, "_defaultQuery1 == nil") {
					t.Fatalf("non-nullable model query ?: throw must not nil-check bound result:\n%s", out)
				}
				if !strings.Contains(out, "_ = _defaultQuery1") {
					t.Fatalf("non-nullable model query ?: throw should mark bound result used:\n%s", out)
				}
			}
		})
	}
}

func TestCompileBangElvisGuard_ErrorReturning(t *testing.T) {
	c := newCompiler(nil)
	c.indent = "\t\t"
	e := &ast.BangElvisExpr{
		Left: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "app"}, Field: "exists"},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "ctx"}}},
		},
		Right: &ast.Ident{Name: "AlreadySetup"},
	}
	c.compileBangElvisGuard(e)
	out := c.b.String()
	if !strings.Contains(out, "_ok, _err :=") {
		t.Errorf("should generate _ok, _err: %s", out)
	}
	if !strings.Contains(out, "if _ok {") {
		t.Errorf("should check if _ok: %s", out)
	}
}

func TestIsErrorReturningBool(t *testing.T) {
	if !isErrorReturningBool(&ast.CallExpr{Func: &ast.MemberExpr{Field: "exists"}}) {
		t.Error("exists should be error-returning")
	}
	if isErrorReturningBool(&ast.CallExpr{Func: &ast.MemberExpr{Field: "verifyPassword"}}) {
		t.Error("verifyPassword should NOT be error-returning")
	}
	if isErrorReturningBool(&ast.Ident{Name: "x"}) {
		t.Error("ident should not be error-returning")
	}
	if isErrorReturningBool(&ast.CallExpr{Func: &ast.Ident{Name: "foo"}}) {
		t.Error("non-member should not be error-returning")
	}
}

func TestIsBoolExpr(t *testing.T) {
	for _, name := range []string{"verifyPassword", "contains", "startsWith", "endsWith", "isEmpty", "matches"} {
		if !isBoolExpr(&ast.CallExpr{Func: &ast.MemberExpr{Field: name}}) {
			t.Errorf("%s should be bool", name)
		}
	}
	if isBoolExpr(&ast.CallExpr{Func: &ast.MemberExpr{Field: "find"}}) {
		t.Error("find should not be bool")
	}
	if isBoolExpr(&ast.Ident{Name: "x"}) {
		t.Error("ident should not be bool")
	}
}

// ─── Duration arithmetic ────────────────────────────────────────────────────

func TestCompileDurationProperties(t *testing.T) {
	tests := []struct {
		field string
		want  string
	}{
		{"days", "24 * time.Hour"},
		{"hours", "time.Hour"},
		{"minutes", "time.Minute"},
		{"seconds", "time.Second"},
		{"milliseconds", "time.Millisecond"},
	}
	for _, tt := range tests {
		c := newCompiler(nil)
		expr := &ast.MemberExpr{
			Object: &ast.Literal{Kind: token.Int, Value: "7"},
			Field:  tt.field,
		}
		// Simulate semantic analyzer setting TypeTag
		expr.SetTypeTag("Duration")
		got := c.compileExpr(expr)
		if got != "_integer1" || !strings.Contains(c.b.String(), "lux.DurationFromUnits(7, "+tt.want+")") || !strings.Contains(c.b.String(), "errors.BadRequest") {
			t.Errorf("%s: missing checked duration conversion: %s\n%s", tt.field, got, c.b.String())
		}
	}
}

func TestCompileNow(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.Ident{Name: "now"},
	}
	got := c.compileExpr(expr)
	if got != "time.Now()" {
		t.Errorf("now(): got %q, want %q", got, "time.Now()")
	}
}

func TestCompileDateTimePlusDuration(t *testing.T) {
	c := newCompiler(nil)
	dur := &ast.MemberExpr{Object: &ast.Literal{Kind: token.Int, Value: "7"}, Field: "days"}
	dur.SetTypeTag("Duration")
	nowCall := &ast.CallExpr{Func: &ast.Ident{Name: "now"}}
	nowCall.SetTypeTag("DateTime")
	expr := &ast.BinaryExpr{
		Left:  nowCall,
		Op:    "+",
		Right: dur,
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, ".Add(") {
		t.Errorf("DateTime + Duration should use .Add(): got %q", got)
	}
	if strings.Contains(got, ".Add(-") {
		t.Error("+ should not negate")
	}
}

func TestCompileDateTimeMinusDuration(t *testing.T) {
	c := newCompiler(nil)
	dur := &ast.MemberExpr{Object: &ast.Literal{Kind: token.Int, Value: "7"}, Field: "days"}
	dur.SetTypeTag("Duration")
	nowCall := &ast.CallExpr{Func: &ast.Ident{Name: "now"}}
	nowCall.SetTypeTag("DateTime")
	expr := &ast.BinaryExpr{
		Left:  nowCall,
		Op:    "-",
		Right: dur,
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, "lux.SubDateTime(") {
		t.Errorf("DateTime - Duration should use overflow-safe subtraction: got %q", got)
	}
}

func TestIsDurationExpr(t *testing.T) {
	// TypeTag-based
	tagged := &ast.MemberExpr{Field: "days"}
	tagged.SetTypeTag("Duration")
	if !isDurationExpr(tagged) {
		t.Error("Duration-tagged should be duration")
	}
	// Untagged member — not duration
	if isDurationExpr(&ast.MemberExpr{Field: "days"}) {
		t.Error("untagged member should not be duration")
	}
	// Duration literal — always duration
	if !isDurationExpr(&ast.Literal{Kind: token.Duration, Value: "5m"}) {
		t.Error("5m literal should be duration")
	}
	// Int literal — not duration
	if isDurationExpr(&ast.Literal{Kind: token.Int, Value: "42"}) {
		t.Error("int literal should not be duration")
	}
}

func TestDurationTypeTagGuard(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{}

	// Without TypeTag: Model.days → normal field access
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "Project"},
		Field:  "days",
	}
	got := c.compileExpr(expr)
	if strings.Contains(got, "time.Duration") {
		t.Errorf("untagged Model.days should not be duration: got %q", got)
	}

	// Without TypeTag: user.days → normal field access
	expr2 := &ast.MemberExpr{
		Object: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "retention"},
		Field:  "days",
	}
	got2 := c.compileExpr(expr2)
	if strings.Contains(got2, "time.Duration") {
		t.Errorf("untagged chain.days should not be duration: got %q", got2)
	}

	// With TypeTag: n.days → duration
	expr3 := &ast.MemberExpr{
		Object: &ast.Ident{Name: "n"},
		Field:  "days",
	}
	expr3.SetTypeTag("Duration")
	expr3.Object.SetTypeTag("Int")
	got3 := c.compileExpr(expr3)
	if !strings.Contains(compilerOut(c), "lux.DurationFromUnits(n,") || got3 == "n.Days" {
		t.Errorf("tagged n.days should be duration: got %q", got3)
	}
}

func TestCompileBuiltinCryptoRandomBytes(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "crypto"},
			Field:  "randomBytes",
		},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "16"}}},
	}
	got := c.compileExpr(expr)
	if got != "_randomBytes1" || !strings.Contains(compilerOut(c), "luxocrypto.RandomBytes(int(_randomSize1))") || !strings.Contains(compilerOut(c), "var _randomSize1 int64 = 16") {
		t.Errorf("crypto.randomBytes: got %q", got)
	}
	if strings.Contains(got, "hex.EncodeToString") {
		t.Error("randomBytes should NOT use hex encoding")
	}
}

func TestCompileBuiltinNonCrypto(t *testing.T) {
	c := newCompiler(nil)
	// crypto.unknownMethod → should return empty (not a builtin)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "crypto"},
			Field:  "unknownMethod",
		},
	}
	got := c.compileBuiltinCall(expr)
	if got != "" {
		t.Errorf("unknown crypto method should return empty: got %q", got)
	}
	// Non-crypto member → should return empty
	expr2 := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "math"},
			Field:  "abs",
		},
	}
	got2 := c.compileBuiltinCall(expr2)
	if got2 != "" {
		t.Errorf("non-crypto member should return empty: got %q", got2)
	}
	// Simple ident (not now) → should return empty
	expr3 := &ast.CallExpr{Func: &ast.Ident{Name: "print"}}
	got3 := c.compileBuiltinCall(expr3)
	if got3 != "" {
		t.Errorf("print should return empty: got %q", got3)
	}
}

func TestCompileCryptoRandomHex(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "crypto"},
			Field:  "randomHex",
		},
		Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "32"}}},
	}
	got := c.compileExpr(expr)
	if got != "_hex1" {
		t.Errorf("crypto.randomHex should return temp var: got %q", got)
	}
	out := compilerOut(c)
	if !strings.Contains(out, "luxocrypto.RandomHex(int(_randomSize1))") || !strings.Contains(out, "var _randomSize1 int64 = 32") {
		t.Errorf("should call luxocrypto.RandomHex: %s", out)
	}
	if !strings.Contains(out, "_hexErr") {
		t.Errorf("should handle error: %s", out)
	}
}

// ─── Instance methods ─────────────────────────────────────────────────────────

func TestCompileInstanceDelete(t *testing.T) {
	models := makeModels("Project")
	c := newCompiler(models)
	c.vars["project"] = valType{isModel: true, name: "Project"}
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "delete"},
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, "app.Project.Where(ProjectWhere.Id.Eq(project.Id)).Delete(ctx)") {
		t.Errorf("instance delete: got %q", got)
	}
}

func TestCompileInstanceUpdate(t *testing.T) {
	models := makeModels("Project")
	c := newCompiler(models)
	c.vars["project"] = valType{isModel: true, name: "Project"}
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "update"},
		Args: []*ast.NamedArg{
			{Name: "name", Value: &ast.Literal{Kind: token.String, Value: "new"}},
		},
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, "app.Project.Where(ProjectWhere.Id.Eq(project.Id)).updatePrepared(ctx") {
		t.Errorf("instance update: got %q", got)
	}
	if !strings.Contains(got, `lux.SetField{Col: "\"name\""`) {
		t.Errorf("instance update missing SetField: got %q", got)
	}
}

func TestCompileInstanceUpdateHashesProtectedField(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Member": {
			Name: "Member",
			Fields: []*ast.FieldDecl{
				{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
			},
		},
	}
	c := newCompiler(models)
	c.vars["member"] = valType{isModel: true, name: "Member"}
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "member"}, Field: "update"},
		Args: []*ast.NamedArg{{Name: "password", Value: &ast.Ident{Name: "newPassword"}}},
	}

	got := c.compileExpr(expr)
	out := compilerOut(c)
	if !strings.Contains(out, "luxocrypto.HashPassword(newPassword)") {
		t.Fatalf("instance update must hash @hash field, preamble:\n%s", out)
	}
	if !strings.Contains(got, `lux.SetField{Col: "\"password\"", Val: hashedPassword1}`) {
		t.Fatalf("instance update must persist hash, got %q", got)
	}
}

func TestCompileMyRoleEnumCast(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{"MemberRole": true}
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "my"},
		Field:  "role",
	}
	expr.SetTypeTag("MemberRole")
	got := c.compileExpr(expr)
	if got != `MemberRole(_identityValue1)` {
		t.Errorf("my.role enum cast: got %q", got)
	}
}

func TestCompileMyFieldNoEnum(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{}
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "my"},
		Field:  "teamId",
	}
	got := c.compileExpr(expr)
	if got != `_identityValue1` {
		t.Errorf("my.teamId: got %q", got)
	}
}

func TestCompileInstanceMethodNonModel(t *testing.T) {
	c := newCompiler(nil)
	// Non-model variable → should not match
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "str"}, Field: "delete"},
	}
	got := c.compileInstanceMethod(expr)
	if got != "" {
		t.Errorf("non-model should return empty: got %q", got)
	}
}

func TestCompileInstanceMethodNonMember(t *testing.T) {
	c := newCompiler(nil)
	// Direct call (not member) → should not match
	expr := &ast.CallExpr{Func: &ast.Ident{Name: "delete"}}
	got := c.compileInstanceMethod(expr)
	if got != "" {
		t.Errorf("non-member should return empty: got %q", got)
	}
}

func TestCompileInstanceMethodUnknownMethod(t *testing.T) {
	c := newCompiler(map[string]*ast.ModelDecl{"User": {Name: "User"}})
	c.vars["user"] = valType{name: "User", isModel: true}
	expr := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "unrecognized"}}
	if got := c.compileInstanceMethod(expr); got != "" {
		t.Fatalf("unrecognized model method matched: %q", got)
	}
}

// ─── isTypeDecl ────────────────────────────────────────────────────────────────

func TestIsTypeDeclVariants(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{"Status": true}

	// Enum → not a type
	if c.isTypeDecl("Status") {
		t.Error("enum should not be type")
	}
	// Primitive → not a type
	if c.isTypeDecl("Int") {
		t.Error("Int should not be type")
	}
	// Empty → not a type
	if c.isTypeDecl("") {
		t.Error("empty should not be type")
	}
	// lowercase → not a type
	if c.isTypeDecl("result") {
		t.Error("lowercase should not be type")
	}
	// PascalCase unknown → IS a type
	if !c.isTypeDecl("AuthPayload") {
		t.Error("AuthPayload should be type")
	}
	// With explicit types map
	c.types = map[string]bool{"MyType": true}
	if !c.isTypeDecl("MyType") {
		t.Error("MyType in types map should be type")
	}
	if c.isTypeDecl("OtherType") {
		t.Error("OtherType not in types map should not be type")
	}
}

// ─── deleteMany terminal ───────────────────────────────────────────────────────

func TestCompileDeleteManyTerminal(t *testing.T) {
	models := makeModels("Trace")
	c := newCompiler(models)
	got := c.compileModelChain("Trace", []chainLink{
		{method: "where", args: []*ast.NamedArg{{Value: &ast.BinaryExpr{
			Left: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "projectId"},
			Op:   "==", Right: &ast.Literal{Kind: token.Int, Value: "1"},
		}}}},
		{method: "deleteMany"},
	})
	if !strings.Contains(got, ".Delete(ctx)") {
		t.Errorf("deleteMany should compile to .Delete(ctx): got %q", got)
	}
}

func TestCompileStaticDeleteManyPreservesWhere(t *testing.T) {
	input := analyzePermissionFixture(t, `model Notification @noTime @soft { id: Int @id userId: Int }
api probe(userId: Int): Int { return Notification.deleteMany(where: it.userId == userId) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	c := newCompiler(map[string]*ast.ModelDecl{"Notification": input.Files[0].Models[0]})
	c.vars["userId"] = valType{name: "Int"}
	call := input.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	got := c.compileModelChain("Notification", flattenChain(call)[1:])
	if want := "app.Notification.Where(NotificationWhere.UserId.Eq(userId)).SoftDelete(ctx)"; got != want {
		t.Fatalf("deleteMany = %q, want %q", got, want)
	}
}

func analyzedBulkUpdateFixture(t *testing.T, expression string) (*compiler, *ast.CallExpr) {
	t.Helper()
	input := analyzePermissionFixture(t, `model Task @noTime { id: Int @id projectId: Int status: String }
api probe(projectId: Int, newStatus: String): Int { return `+expression+` }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	c := newCompiler(map[string]*ast.ModelDecl{"Task": input.Files[0].Models[0]})
	c.vars["projectId"], c.vars["newStatus"] = valType{name: "Int"}, valType{name: "String"}
	return c, input.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
}

func TestCompileStaticUpdateManyPreservesWhereAndSets(t *testing.T) {
	c, call := analyzedBulkUpdateFixture(t, `Task.updateMany(where: it.projectId == projectId, status: newStatus)`)
	got := c.compileModelChain("Task", flattenChain(call)[1:])
	want := `app.Task.Where(TaskWhere.ProjectId.Eq(projectId)).updatePrepared(ctx, lux.SetField{Col: "\"status\"", Val: newStatus})`
	if got != want {
		t.Fatalf("updateMany = %q, want %q", got, want)
	}
}

func TestCompileChainedUpdateManyKeepsExistingWhere(t *testing.T) {
	c, call := analyzedBulkUpdateFixture(t, `Task.where(it.projectId == projectId).updateMany(status: newStatus)`)
	got := c.compileModelChain("Task", flattenChain(call)[1:])
	want := `app.Task.Where(TaskWhere.ProjectId.Eq(projectId)).updatePrepared(ctx, lux.SetField{Col: "\"status\"", Val: newStatus})`
	if got != want {
		t.Fatalf("chained updateMany = %q, want %q", got, want)
	}
}

func TestCompileStaticDeleteManyWithoutWhereUsesQuery(t *testing.T) {
	c := newCompiler(makeModels("Trace"))
	if got, want := c.compileModelChain("Trace", []chainLink{{method: "deleteMany"}}), "app.Trace.Where().Delete(ctx)"; got != want {
		t.Fatalf("deleteMany = %q, want %q", got, want)
	}
}

func TestCompileReturnDirectBulkMutationUsesScalarCodec(t *testing.T) {
	c, call := analyzedBulkUpdateFixture(t, `Task.updateMany(where: it.projectId == projectId, status: newStatus)`)
	c.api.ReturnType = &ast.TypeRef{Name: "Int"}
	c.compileStmt(&ast.ReturnStmt{Value: call})
	out := compilerOut(c)
	if !strings.Contains(out, "codec.AppendSvarint(req.Buf.B, _result)") {
		t.Fatalf("bulk mutation Int result must use scalar codec:\n%s", out)
	}
	if strings.Contains(out, "_result.WriteLuxo") {
		t.Fatalf("bulk mutation Int result must not use model encoding:\n%s", out)
	}
}

// ─── compileObject TypeName ─────────────────────────────────────────────────────

func TestCompileObjectWithTypeName(t *testing.T) {
	c := newCompiler(nil)
	expr := &ast.ObjectExpr{
		TypeName: "AuthPayload",
		Fields: []*ast.NamedArg{
			{Name: "token", Value: &ast.Literal{Kind: token.String, Value: "abc"}},
		},
	}
	got := c.compileExpr(expr)
	if !strings.Contains(got, "AuthPayload{") {
		t.Errorf("should prefix with TypeName: got %q", got)
	}
}

func TestCompileObjectWithoutTypeName(t *testing.T) {
	c := newCompiler(nil)
	c.api = &ast.ApiDecl{ReturnType: &ast.TypeRef{Name: "MyResult"}}
	expr := &ast.ObjectExpr{
		Fields: []*ast.NamedArg{
			{Name: "value", Value: &ast.Literal{Kind: token.Int, Value: "1"}},
		},
	}
	got := c.compileExpr(expr)
	// Should infer type from api return type
	if !strings.Contains(got, "MyResult{") {
		t.Errorf("should infer TypeName from api return: got %q", got)
	}
}

func TestIsModelQueryInstanceMethod(t *testing.T) {
	models := makeModels("Project")
	c := newCompiler(models)
	c.vars["project"] = valType{isModel: true, name: "Project"}

	// instance delete
	del := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "delete"}}
	if !c.isModelQuery(del) {
		t.Error("project.delete() should be model query")
	}

	// instance update
	upd := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "update"}}
	if !c.isModelQuery(upd) {
		t.Error("project.update() should be model query")
	}

	// non-model variable
	c.vars["str"] = valType{name: "String"}
	nonModel := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "str"}, Field: "delete"}}
	if c.isModelQuery(nonModel) {
		t.Error("str.delete() should not be model query")
	}
}

func TestResolveQueryTypeInstanceMethod(t *testing.T) {
	models := makeModels("Project")
	c := newCompiler(models)
	c.vars["project"] = valType{isModel: true, name: "Project"}

	del := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "delete"}}
	vt := c.resolveQueryType(del)
	if vt.name != "Int" {
		t.Errorf("project.delete() type = %q, want Int", vt.name)
	}

	upd := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "project"}, Field: "update"}}
	vt2 := c.resolveQueryType(upd)
	if vt2.name != "Int" {
		t.Errorf("project.update() type = %q, want Int", vt2.name)
	}
}

// ─── compileDefaultValue ────────────────────────────────────────────────────

func TestCompileDefaultValueIntLiteral(t *testing.T) {
	got := compileDefaultValue(&ast.Literal{Kind: token.Int, Value: "42"}, "int64", nil)
	if got != "42" {
		t.Fatalf("want %q, got %q", "42", got)
	}
}

func TestCompileDefaultValueFloatLiteral(t *testing.T) {
	got := compileDefaultValue(&ast.Literal{Kind: token.Float, Value: "0.1"}, "float64", nil)
	if got != "float64(0.1)" {
		t.Fatalf("want typed Float64 default, got %q", got)
	}
}

func TestCompileDefaultValueStringLiteral(t *testing.T) {
	got := compileDefaultValue(&ast.Literal{Kind: token.String, Value: "hello"}, "string", nil)
	if got != `"hello"` {
		t.Fatalf("want %q, got %q", `"hello"`, got)
	}
}

func TestCompileDefaultValueBoolTrue(t *testing.T) {
	got := compileDefaultValue(&ast.Ident{Name: "true"}, "bool", nil)
	if got != "true" {
		t.Fatalf("want %q, got %q", "true", got)
	}
}

func TestCompileDefaultValueBoolFalse(t *testing.T) {
	got := compileDefaultValue(&ast.Ident{Name: "false"}, "bool", nil)
	if got != "false" {
		t.Fatalf("want %q, got %q", "false", got)
	}
}

func TestCompileDefaultValueEnumMember(t *testing.T) {
	enums := map[string]bool{"DeployMode": true}
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "DeployMode"},
		Field:  "EMBEDDED",
	}
	got := compileDefaultValue(expr, "DeployMode", enums)
	if got != "DeployModeEMBEDDED" {
		t.Fatalf("want %q, got %q", "DeployModeEMBEDDED", got)
	}
}

func TestCompileDefaultValuePreservesEnumMemberCase(t *testing.T) {
	for _, member := range []string{"Open", "OPEN"} {
		expr := &ast.MemberExpr{Object: &ast.Ident{Name: "State"}, Field: member}
		if got := compileDefaultValue(expr, "State", map[string]bool{"State": true}); got != "State"+member {
			t.Fatalf("default member changed: %q", got)
		}
	}
}

func TestCompileDefaultValueFallbackInt(t *testing.T) {
	// Unknown expr → fallback zero value for int64
	got := compileDefaultValue(&ast.Ident{Name: "unknownVar"}, "int64", nil)
	if got != "0" {
		t.Fatalf("want %q, got %q", "0", got)
	}
}

func TestCompileDefaultValueFallbackFloat(t *testing.T) {
	got := compileDefaultValue(&ast.Ident{Name: "unknownVar"}, "float64", nil)
	if got != "0" {
		t.Fatalf("want %q, got %q", "0", got)
	}
}

func TestCompileDefaultValueFallbackString(t *testing.T) {
	got := compileDefaultValue(&ast.Ident{Name: "unknownVar"}, "string", nil)
	if got != `""` {
		t.Fatalf("want %q, got %q", `""`, got)
	}
}

func TestCompileDefaultValueFallbackBool(t *testing.T) {
	got := compileDefaultValue(&ast.Ident{Name: "unknownVar"}, "bool", nil)
	if got != "false" {
		t.Fatalf("want %q, got %q", "false", got)
	}
}

func TestCompileDefaultValueFallbackCustomType(t *testing.T) {
	got := compileDefaultValue(&ast.Ident{Name: "unknownVar"}, "MyStruct", nil)
	if got != "MyStruct{}" {
		t.Fatalf("want %q, got %q", "MyStruct{}", got)
	}
}

func TestCompileDefaultValueEnumMemberNotInEnums(t *testing.T) {
	// MemberExpr but not an enum → falls through to fallback
	expr := &ast.MemberExpr{
		Object: &ast.Ident{Name: "Pkg"},
		Field:  "VALUE",
	}
	got := compileDefaultValue(expr, "string", nil)
	if got != `""` {
		t.Fatalf("want empty string fallback, got %q", got)
	}
}

// ─── compileMember — log methods (.i / .d / .w / .e) ────────────────────────

func TestCompileMemberLogInfo(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.MemberExpr{
		Object: &ast.Literal{Kind: token.String, Value: "hello"},
		Field:  "i",
	})
	if got != `luxolog.Info("hello")` {
		t.Fatalf("want luxolog.Info(\"hello\"), got %q", got)
	}
}

func TestCompileMemberLogDebug(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.MemberExpr{
		Object: &ast.Literal{Kind: token.String, Value: "msg"},
		Field:  "d",
	})
	if got != `luxolog.Debug("msg")` {
		t.Fatalf("want luxolog.Debug(\"msg\"), got %q", got)
	}
}

func TestCompileMemberLogWarn(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.MemberExpr{
		Object: &ast.Literal{Kind: token.String, Value: "warning"},
		Field:  "w",
	})
	if got != `luxolog.Warn("warning")` {
		t.Fatalf("want luxolog.Warn(\"warning\"), got %q", got)
	}
}

func TestCompileMemberLogError(t *testing.T) {
	c := newCompiler(nil)
	got := c.compileExpr(&ast.MemberExpr{
		Object: &ast.Literal{Kind: token.String, Value: "fail"},
		Field:  "e",
	})
	if got != `luxolog.Error("fail")` {
		t.Fatalf("want luxolog.Error(\"fail\"), got %q", got)
	}
}

// ─── isEnumExpr ─────────────────────────────────────────────────────────────

func TestIsEnumExprTrueForEnumVar(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{"Role": true}
	c.vars["role"] = valType{name: "Role"}
	if !c.isEnumExpr(&ast.Ident{Name: "role"}) {
		t.Fatal("isEnumExpr should be true for enum variable")
	}
}

func TestIsEnumExprFalseForStringVar(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{"Role": true}
	c.vars["name"] = valType{name: "String"}
	if c.isEnumExpr(&ast.Ident{Name: "name"}) {
		t.Fatal("isEnumExpr should be false for string variable")
	}
}

func TestIsEnumExprFalseForUnknownVar(t *testing.T) {
	c := newCompiler(nil)
	c.enums = map[string]bool{"Role": true}
	if c.isEnumExpr(&ast.Ident{Name: "unknown"}) {
		t.Fatal("isEnumExpr should be false for unknown variable")
	}
}

func TestIsEnumExprMemberField(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			},
		},
	}
	c := newCompiler(models)
	c.enums = map[string]bool{"Role": true}
	c.vars["user"] = valType{isModel: true, name: "User"}

	// user.role → enum field → true
	if !c.isEnumExpr(&ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "role"}) {
		t.Fatal("isEnumExpr should be true for model enum field")
	}
	// user.name → string field → false
	if c.isEnumExpr(&ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "name"}) {
		t.Fatal("isEnumExpr should be false for model string field")
	}
}

// ─── isIntExpr ──────────────────────────────────────────────────────────────

func TestIsIntExprTrueForIntVar(t *testing.T) {
	c := newCompiler(nil)
	c.vars["count"] = valType{name: "Int"}
	if !c.isIntExpr(&ast.Ident{Name: "count"}) {
		t.Fatal("isIntExpr should be true for Int variable")
	}
}

func TestIsIntExprTrueForInt64Var(t *testing.T) {
	c := newCompiler(nil)
	c.vars["n"] = valType{name: "int64"}
	if !c.isIntExpr(&ast.Ident{Name: "n"}) {
		t.Fatal("isIntExpr should be true for int64 variable")
	}
}

func TestIsIntExprFalseForStringVar(t *testing.T) {
	c := newCompiler(nil)
	c.vars["name"] = valType{name: "String"}
	if c.isIntExpr(&ast.Ident{Name: "name"}) {
		t.Fatal("isIntExpr should be false for string variable")
	}
}

func TestIsIntExprTrueForIntLiteral(t *testing.T) {
	c := newCompiler(nil)
	if !c.isIntExpr(&ast.Literal{Kind: token.Int, Value: "42"}) {
		t.Fatal("isIntExpr should be true for int literal")
	}
}

func TestIsIntExprFalseForStringLiteral(t *testing.T) {
	c := newCompiler(nil)
	if c.isIntExpr(&ast.Literal{Kind: token.String, Value: "hello"}) {
		t.Fatal("isIntExpr should be false for string literal")
	}
}

func TestIsIntExprMemberFieldInt(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"User": {
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "age", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			},
		},
	}
	c := newCompiler(models)
	c.vars["user"] = valType{isModel: true, name: "User"}

	// user.age → Int field → true
	if !c.isIntExpr(&ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "age"}) {
		t.Fatal("isIntExpr should be true for model Int field")
	}
	// user.name → String field → false
	if c.isIntExpr(&ast.MemberExpr{Object: &ast.Ident{Name: "user"}, Field: "name"}) {
		t.Fatal("isIntExpr should be false for model String field")
	}
}

func TestIsIntExprFalseForUnknownVar(t *testing.T) {
	c := newCompiler(nil)
	if c.isIntExpr(&ast.Ident{Name: "unknown"}) {
		t.Fatal("isIntExpr should be false for unknown variable")
	}
}

func TestGeneratedLeadingSelection(t *testing.T) {
	runGeneratedFixture(t, `
model Product @noTime { id: Int @id name: String price: Int }
api unselectedProducts(): [Product] { return Product.all() }
api firstProduct(): Product? { return Product.first() }
api orderedProducts(): [Product] { return Product.orderBy(price.desc).all() }
api limitedProducts(): [Product] { return Product.limit(2).all() }
api offsetProducts(): [Product] { return Product.offset(1).all() }
api selectedProducts(): [Product] { return Product.select().all() }
api filteredProducts(): [Product] { return Product.where(it.id > 0).select().all() }
`, `package generated
import (
 "slices"
 "testing"
 "github.com/light-speak/luxo/pkg/lux/selection"
)
func TestSelectedSQLColumns(t *testing.T) {
 got := selectProductSQLColumns([]*selection.Field{{Name:"name"}})
 if !slices.Equal(got, []string{"\"name\"","\"id\""}) { t.Fatalf("columns=%v",got) }
}
`, StableIDs{APIs: map[string]int{"selectedProducts": 1, "filteredProducts": 2, "unselectedProducts": 3, "firstProduct": 4, "orderedProducts": 5, "limitedProducts": 6, "offsetProducts": 7},
		ModelFields: map[string]map[string]int{"Product": {"id": 1, "name": 2, "price": 3}}})
}

func TestResolvedIdentityStringInConditions(t *testing.T) {
	role := &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"}
	role.SetTypeTag("String")
	expected := &ast.Ident{Name: "expectedRole"}
	expected.SetTypeTag("String")
	params := map[string]*ast.ParamDecl{"expectedRole": {Name: "expectedRole", Type: &ast.TypeRef{Name: "String"}}}
	for _, reverse := range []bool{false, true} {
		expression := &ast.BinaryExpr{Left: role, Op: "==", Right: expected}
		if reverse {
			expression.Left, expression.Right = expression.Right, expression.Left
		}
		stream, ok := compileStreamExpr(expression, params, nil, "")
		if !ok || !strings.Contains(stream, `api.IdentityString(identity, "role")`) || strings.Contains(stream, "IdentityInt") {
			t.Fatal(stream, ok)
		}
		visible := compileVisibleExpr(expression)
		if !strings.Contains(visible, `api.IdentityString(buf.Identity, "role")`) || strings.Contains(visible, "IdentityInt") {
			t.Fatal(visible)
		}
	}
}

func TestFormalDeleteManyPreservesExistingPredicates(t *testing.T) {
	for _, sample := range []struct{ expression, query string }{
		{"Item.deleteMany()", "app.Item.Where().Delete(ctx)"},
		{"Item.deleteMany(where: id == 1)", "app.Item.Where(ItemWhere.Id.Eq(1)).Delete(ctx)"},
		{"Item.where(id > 0).deleteMany()", "app.Item.Where(ItemWhere.Id.Gt(0)).Delete(ctx)"},
		{"Item.where(id > 0).deleteMany(where: id < 5)", "app.Item.Where(ItemWhere.Id.Gt(0)).Where(ItemWhere.Id.Lt(5)).Delete(ctx)"},
		{"deleteMany(Item)", "app.Item.Where().Delete(ctx)"},
		{"deleteMany(Item, where: id == 1)", "app.Item.Where(ItemWhere.Id.Eq(1)).Delete(ctx)"},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } api probe(): Int { return "+sample.expression+" }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			if err != nil || output == nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(output.Files["handler.gen.go"]), sample.query) {
				t.Fatalf("bulk delete lost an existing filter or emitted a generic call: %s", output.Files["handler.gen.go"])
			}
		})
	}
	input := analyzePermissionFixture(t, "fn deleteMany(value: Int): Int { return value } api probe(): Int { return deleteMany(1) }")
	ids := completeFixtureAPIIDs(input, StableIDs{})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil || !strings.Contains(string(output.Files["handler.gen.go"]), "app.deleteMany(ctx, 1)") {
		t.Fatal("ordinary deleteMany function was rewritten as a database call", err)
	}
}

func TestFormalDeleteManyRejectsMutatedArguments(t *testing.T) {
	for name, expression := range map[string]string{
		"model":    "Item.deleteMany(where: id == 1)",
		"alias":    "query.deleteMany(where: id == 1)",
		"chain":    "Item.where(id > 0).deleteMany(where: id == 1)",
		"function": "deleteMany(Item, where: id == 1)",
	} {
		for _, kind := range []string{"unknown", "positional", "duplicate", "non-boolean", "missing-value", "side-effect"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				prefix := ""
				if name == "alias" {
					prefix = "val query = Item.where(id > 0) "
				}
				input := analyzePermissionFixture(t, "fn sideEffect(): Result<Int> @native model Item @noTime { id: Int @id } api probe(): Int { "+prefix+"return "+expression+" }")
				if len(input.Errors) != 0 {
					t.Fatal(input.Errors)
				}
				mutateBulkDeleteArguments(input.Files[0].APIs[0].Body, kind)
				ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
				output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
				failure, internal := err.(*InternalCompilerError)
				if output != nil || !internal || len(failure.Stack) == 0 || !strings.Contains(err.Error(), "permission.luxo:") || !strings.Contains(err.Error(), "deleteMany") {
					t.Fatalf("invalid internal bulk delete emitted output or lost location: output=%v error=%v", output != nil, err)
				}
			})
		}
	}
}

func mutateBulkDeleteArguments(body *ast.Block, kind string) {
	mutateQueryWhereArguments(body, "deleteMany", kind)
}

func mutateQueryWhereArguments(body *ast.Block, method, kind string) {
	ast.WalkExprs(body, func(expression ast.Expr) {
		call, ok := expression.(*ast.CallExpr)
		if !ok {
			return
		}
		name := ""
		switch target := call.Func.(type) {
		case *ast.Ident:
			name = target.Name
		case *ast.MemberExpr:
			name = target.Field
		}
		if name != method {
			return
		}
		value := &ast.Literal{Pos: call.Pos, Kind: token.Int, Value: "1"}
		value.SetTypeTag("Int")
		for _, argument := range call.Args {
			if argument.Name == "where" {
				switch kind {
				case "non-boolean":
					argument.Value = value
				case "missing-value":
					argument.Value = nil
				case "duplicate":
					call.Args = append(call.Args, &ast.NamedArg{Name: "where", Value: argument.Value})
				}
				break
			}
		}
		switch kind {
		case "side-effect":
			call.Args = append(call.Args, &ast.NamedArg{Name: "unknown", Value: &ast.CallExpr{Pos: call.Pos, Func: &ast.Ident{Name: "sideEffect"}}})
		case "unknown":
			call.Args = append(call.Args, &ast.NamedArg{Name: "id", Value: value})
		case "positional":
			call.Args = append(call.Args, &ast.NamedArg{Value: value})
		}
	})
}

func TestGeneratedBulkDeleteArgumentContract(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
api directDelete(): Int { return Item.deleteMany(where: id > 0) }
api chainDelete(): Int { return Item.where(id > 0).deleteMany() }
api functionDelete(): Int { return deleteMany(Item, where: id > 0) }
api aliasDelete(): Int { val query = Item.where(id > 0) return query.deleteMany(where: id < 5) }
api allDelete(): Int { return deleteMany(Item) }
api defaultLambda(): Int { return Item.where { it.id > 0 }.deleteMany(where: false) }
api namedLambda(): Int { return Item.where { row -> row.id > 0 }.deleteMany(where: false) }
api falseDelete(): Int { return Item.deleteMany(where: false) }
api flagDelete(allowed: Boolean): Int { return Item.deleteMany(where: allowed) }
fn removeItems(): Int { val removed = deleteMany(Item, where: id > 0) return removed }
api functionLocalDelete(): Int { return removeItems() }
api parallelDelete(): Int { val removed = await { deleteMany(Item, where: id > 0) } return removed }


`, `package generated
import("testing";"github.com/light-speak/luxo/pkg/lux/api")
func TestBulkDeleteHandlersCompile(t *testing.T) {
 for _, handler := range []api.HandlerFunc{handleDirectDelete(nil),handleChainDelete(nil),handleFunctionDelete(nil),handleAliasDelete(nil),handleAllDelete(nil)} {
  if handler == nil { t.Fatal("bulk delete handler constructor returned nil") }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestFormalDeleteManyPredicateForms(t *testing.T) {
	for _, sample := range []struct{ predicate, condition string }{
		{"false", "lux.BoolCondition(false)"}, {"allowed", "lux.BoolCondition(allowed)"},
	} {
		for _, query := range []string{"Item.deleteMany(where: PREDICATE)", "deleteMany(Item, where: PREDICATE)"} {
			input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } api probe(allowed: Boolean): Int { return "+strings.ReplaceAll(query, "PREDICATE", sample.predicate)+" }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			if err != nil || output == nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(output.Files["handler.gen.go"]), ".Where("+sample.condition+").Delete(ctx)") {
				t.Fatal("bulk delete lost predicate semantics", string(output.Files["handler.gen.go"]))
			}
		}
	}
}

func TestFormalDeleteManyPreservesPredicateEvaluationOrder(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id }
fn firstValue(): Result<Int> @native
fn secondValue(): Result<Int> @native
api probe(): Int { return Item.where(id > firstValue()?).deleteMany(where: id < secondValue()?) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	code := string(output.Files["handler.gen.go"])
	first, capture, second, deletion := strings.Index(code, "app.Resolver.FirstValue(ctx)"), strings.Index(code, ":= app.Item.Where(ItemWhere.Id.Gt("), strings.Index(code, "app.Resolver.SecondValue(ctx)"), strings.Index(code, ".Delete(ctx)")
	if first < 0 || capture <= first || second <= capture || deletion <= second || !strings.Contains(code, ".Where(ItemWhere.Id.Lt(") {
		t.Fatal("bulk delete reordered or discarded predicate effects", code)
	}
}

func TestDeleteManyInvalidInternalArgumentLocation(t *testing.T) {
	for _, arguments := range [][]*ast.NamedArg{{nil}, {{Name: "where"}}} {
		c := newCompiler(makeModels("Item"))
		var output strings.Builder
		call := &ast.CallExpr{Pos: token.Position{File: "invalid.luxo", Line: 7, Col: 9}}
		func() {
			defer func() {
				value := recover()
				failure, ok := value.(*InternalCompilerError)
				if !ok {
					t.Fatalf("invalid internal argument did not preserve compiler failure type: %v", value)
				}
				if !strings.Contains(failure.Detail, "invalid.luxo:7:9") || output.Len() != 0 {
					t.Fatal("invalid internal argument lost location or wrote SQL", failure.Detail, output.String())
				}
			}()
			c.compileDeleteMany(&output, "Item", chainLink{method: "deleteMany", expr: call, args: arguments})
		}()
	}
}

func TestFormalDeleteManyAnalyzedLambdaArgument(t *testing.T) {
	for _, parameter := range []string{"it", "row"} {
		input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } api probe(): Int { return Item.deleteMany(where: id > 0) }")
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		ast.WalkExprs(input.Files[0].APIs[0].Body, func(expression ast.Expr) {
			call, ok := expression.(*ast.CallExpr)
			if !ok {
				return
			}
			member, ok := call.Func.(*ast.MemberExpr)
			if !ok || member.Field != "deleteMany" {
				return
			}
			condition := call.Args[0].Value.(*ast.BinaryExpr)
			condition.Left = &ast.MemberExpr{Pos: condition.Pos, Object: &ast.Ident{Name: parameter}, Field: "id"}
			lambda := &ast.LambdaExpr{Pos: condition.Pos, Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: condition}}}}
			if parameter != "it" {
				lambda.Params = []string{parameter}
			}
			call.Args[0].Value = lambda
		})
		input = semantic.Analyze(input.Files)
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
		output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
		if err != nil || output == nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(output.Files["handler.gen.go"]), ".Where(ItemWhere.Id.Gt(0)).Delete(ctx)") {
			t.Fatal("AST predicate argument lost row binding", string(output.Files["handler.gen.go"]))
		}
	}
}

func TestFormalDeleteManyRejectsInvalidModelOperand(t *testing.T) {
	for _, kind := range []string{"missing", "named", "value", "shadowed"} {
		t.Run(kind, func(t *testing.T) {
			input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } api probe(): Int { return deleteMany(Item, where: id > 0) }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			api := input.Files[0].APIs[0]
			ast.WalkExprs(api.Body, func(expression ast.Expr) {
				call, ok := expression.(*ast.CallExpr)
				if !ok {
					return
				}
				name, ok := call.Func.(*ast.Ident)
				if !ok || name.Name != "deleteMany" {
					return
				}
				switch kind {
				case "missing":
					call.Args = nil
				case "named":
					call.Args[0].Name = "target"
				case "value":
					call.Args[0].Value = &ast.Literal{Pos: call.Pos, Kind: token.Int, Value: "1"}
				case "shadowed":
					api.Params = append(api.Params, &ast.ParamDecl{Name: "Item", Type: &ast.TypeRef{Name: "Int"}})
				}
			})
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			failure, ok := err.(*InternalCompilerError)
			if output != nil || !ok || len(failure.Stack) == 0 || !strings.Contains(err.Error(), "permission.luxo:") || !strings.Contains(err.Error(), "deleteMany requires a positional model") {
				t.Fatalf("invalid model operand emitted code or lost location: output=%v error=%v", output != nil, err)
			}
		})
	}
}

func TestFormalDeleteManyPreservesSoftDelete(t *testing.T) {
	input := analyzePermissionFixture(t, "model Item @noTime @soft { id: Int @id } api probe(): Int { return Item.deleteMany(where: id > 0) }")
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output.Files["handler.gen.go"]), "app.Item.Where(ItemWhere.Id.Gt(0)).SoftDelete(ctx)") {
		t.Fatal("bulk delete removed soft-delete semantics", string(output.Files["handler.gen.go"]))
	}
}

func TestFormalModelQueryReceiverRejectsUnvalidatedAST(t *testing.T) {
	for _, sample := range []struct{ name, body, binding string }{
		{"direct", "return Item.deleteMany()", "row"},
		{"parameter-shadow", "return Item.deleteMany()", "Item"},
		{"chain", "return Item.where(id > 0).deleteMany()", "row"},
		{"alias", "val query = Item.where(id > 0) return query.deleteMany()", "row"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } api probe(): Int { "+sample.body+" }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			api := input.Files[0].APIs[0]
			api.Params = append(api.Params, &ast.ParamDecl{Name: sample.binding, Type: &ast.TypeRef{Name: "Item"}})
			ast.WalkExprs(api.Body, func(expression ast.Expr) {
				if member, ok := expression.(*ast.MemberExpr); ok {
					if root, ok := member.Object.(*ast.Ident); ok && root.Name == "Item" {
						root.Name = sample.binding
					}
				}
			})
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			failure, internal := err.(*InternalCompilerError)
			if output != nil || !internal || len(failure.Stack) == 0 || !strings.Contains(err.Error(), "permission.luxo:") || !strings.Contains(err.Error(), "requires a model type or query builder") {
				t.Fatalf("unvalidated instance query emitted output: %v %v", output != nil, err)
			}
		})
	}
}

func TestGeneratedModelQueryReceiverBindings(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id name: String count: Int }
model Other @noTime { id: Int @id label: String }
api updateInstance(row: Item): Int { return row.update(name: "kept") }
api deleteInstance(row: Item): Int { return row.delete() }
api shadowField(Item: Item): Int { return Item.count }
api fieldMethod(Item: Item): String { return Item.name.trim() }
api readAlias(): [Other] { val Item = Other.where(id > 0).orderBy(id.desc) return Item.all() }
api sortedAlias(): Int { val query = Item.where(id > 0).orderBy(id.desc) return query.count() }
`, `package generated
import("testing";"github.com/light-speak/luxo/pkg/lux/api")
func TestQueryReceiverBindingsCompile(t *testing.T) {
 for _, handler:=range []api.HandlerFunc{handleUpdateInstance(nil),handleDeleteInstance(nil),handleShadowField(nil),handleFieldMethod(nil),handleReadAlias(nil),handleSortedAlias(nil)} {
  if handler==nil { t.Fatal("query/instance binding lost its handler") }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "name": 2, "count": 3}, "Other": {"id": 1, "label": 2}}})
}

func TestModelQueryReceiverResolvedFieldMetadata(t *testing.T) {
	c := newCompiler(makeModels("Item"))
	c.vars["row"] = valType{name: "Item", isModel: true}
	member := &ast.MemberExpr{Object: &ast.Ident{Name: "row"}, Field: "where", DeclaredField: true}
	c.checkModelQueryReceiver(&ast.CallExpr{Func: member})
}

func TestFormalQueryTerminalPreservesWhere(t *testing.T) {
	for _, method := range []string{"count", "exists"} {
		resultType, terminal := "Int", "Count"
		if method == "exists" {
			resultType, terminal = "Boolean", "Exists"
		}
		for _, sample := range []struct{ expression, query string }{
			{"Item.METHOD()", "app.Item.TERMINAL(ctx)"},
			{"Item.METHOD(where: false)", "app.Item.Where(lux.BoolCondition(false)).TERMINAL(ctx)"},
			{"Item.METHOD(where: it.id == requested)", "app.Item.Where(ItemWhere.Id.Eq(requested)).TERMINAL(ctx)"},
			{"Item.where(id > 0).METHOD(where: id < requested)", "app.Item.Where(ItemWhere.Id.Gt(0)).Where(ItemWhere.Id.Lt(requested)).TERMINAL(ctx)"},
			{"METHOD(Item, where: id == requested)", "app.Item.Where(ItemWhere.Id.Eq(requested)).TERMINAL(ctx)"},
			{"query.METHOD(where: allowed)", "query.Where(lux.BoolCondition(allowed)).TERMINAL(ctx)"},
		} {
			t.Run(method+"/"+sample.expression, func(t *testing.T) {
				expression := strings.ReplaceAll(sample.expression, "METHOD", method)
				code := compileQueryTerminalFixture(t, "api probe(requested: Int, allowed: Boolean): "+resultType+" { val query = Item.where(id > 0) return "+expression+" }")
				if want := strings.ReplaceAll(sample.query, "TERMINAL", terminal); !strings.Contains(code, want) {
					t.Fatal("query terminal lost its predicate or call ownership", want, code)
				}
			})
		}
		code := compileQueryTerminalFixture(t, "fn "+method+"(value: "+resultType+"): "+resultType+" { return value } api probe(value: "+resultType+"): "+resultType+" { return "+method+"(value) }")
		if !strings.Contains(code, "app."+method+"(ctx, ") || strings.Contains(code, "app.Item."+terminal+"(ctx") {
			t.Fatal("ordinary function became a database query", code)
		}
	}
}

func compileQueryTerminalFixture(t *testing.T, source string) string {
	t.Helper()
	input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } "+source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	return string(output.Files["handler.gen.go"])
}

func TestFormalQueryTerminalRejectsMutatedArguments(t *testing.T) {
	for _, method := range []string{"count", "exists"} {
		resultType := "Int"
		if method == "exists" {
			resultType = "Boolean"
		}
		for name, expression := range map[string]string{"model": "Item.METHOD(where: id == 1)", "alias": "query.METHOD(where: id == 1)", "chain": "Item.where(id > 0).METHOD(where: id == 1)", "function": "METHOD(Item, where: id == 1)"} {
			for _, kind := range []string{"unknown", "positional", "duplicate", "non-boolean", "missing-value", "side-effect"} {
				t.Run(method+"/"+name+"/"+kind, func(t *testing.T) {
					input := analyzePermissionFixture(t, "fn sideEffect(): Result<Int> @native model Item @noTime { id: Int @id } api probe(): "+resultType+" { val query = Item.where(id > 0) return "+strings.ReplaceAll(expression, "METHOD", method)+" }")
					if len(input.Errors) != 0 {
						t.Fatal(input.Errors)
					}
					mutateQueryWhereArguments(input.Files[0].APIs[0].Body, method, kind)
					ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
					output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
					failure, internal := err.(*InternalCompilerError)
					if output != nil || !internal || len(failure.Stack) == 0 || !strings.Contains(err.Error(), "permission.luxo:") || !strings.Contains(err.Error(), method) {
						t.Fatalf("invalid terminal AST emitted output or lost diagnostic: %v %v", output != nil, err)
					}
				})
			}
		}
	}
}

func TestFormalQueryTerminalPreservesPredicateEffects(t *testing.T) {
	for _, method := range []string{"count", "exists"} {
		resultType, terminal := "Int", "Count"
		if method == "exists" {
			resultType, terminal = "Boolean", "Exists"
		}
		code := compileQueryTerminalFixture(t, "fn firstValue(): Result<Int> @native fn secondValue(): Result<Int> @native api probe(): "+resultType+" { return Item.where(id > firstValue()?)."+method+"(where: id < secondValue()?) }")
		first, capture, second, call := strings.Index(code, "app.Resolver.FirstValue(ctx)"), strings.Index(code, ":= app.Item.Where(ItemWhere.Id.Gt("), strings.Index(code, "app.Resolver.SecondValue(ctx)"), strings.Index(code, "."+terminal+"(ctx)")
		if first < 0 || capture <= first || second <= capture || call <= second || !strings.Contains(code, ".Where(ItemWhere.Id.Lt(") {
			t.Fatal("query terminal reordered or discarded predicate effects", code)
		}
	}
}

func TestFormalQueryTerminalRejectsValueReceivers(t *testing.T) {
	for _, method := range []string{"count", "exists"} {
		resultType := "Int"
		if method == "exists" {
			resultType = "Boolean"
		}
		for _, function := range []bool{false, true} {
			t.Run(method+"/function="+fmt.Sprint(function), func(t *testing.T) {
				expression := "Item." + method + "()"
				if function {
					expression = method + "(Item)"
				}
				input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } api probe(): "+resultType+" { return "+expression+" }")
				if len(input.Errors) != 0 {
					t.Fatal(input.Errors)
				}
				input.Files[0].APIs[0].Params = append(input.Files[0].APIs[0].Params, &ast.ParamDecl{Name: "Item", Type: &ast.TypeRef{Name: "Item"}})
				ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
				output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
				failure, internal := err.(*InternalCompilerError)
				if output != nil || !internal || len(failure.Stack) == 0 || !strings.Contains(err.Error(), "permission.luxo:") {
					t.Fatal("model value became a whole-table query", output != nil, err)
				}
			})
		}
	}
}

func TestFormalQueryTerminalAwaitKeepsWhere(t *testing.T) {
	code := compileQueryTerminalFixture(t, `api probe(): Int {
val (first, second) = await {
 Item.count(where: false)
 Item.where(id > 0).count(where: id < 10)
}
return first + second
}`)
	if strings.Contains(code, ".AggregateBatch(") || !strings.Contains(code, ".Where(lux.BoolCondition(false)).Count(ctx)") || !strings.Contains(code, ".Where(ItemWhere.Id.Gt(0)).Where(ItemWhere.Id.Lt(10)).Count(ctx)") {
		t.Fatal("await optimization discarded terminal predicates", code)
	}
}

func TestFormalQueryTerminalAliasAwaitOwnership(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id } model Other @noTime { id: Int @id }
api probe(): Int {
 val Item = Other.where(id > 0)
 val (first, second) = await { Item.count() Item.count() }
 return first + second
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}, "Other": {"id": 1}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	code := string(output.Files["handler.gen.go"])
	if strings.Contains(code, "app.Item.") || strings.Contains(code, ".AggregateBatch(") || awaitFilteredQueryCountCalls(code) != 2 {
		t.Fatal("await query alias lost its model or existing predicates", code)
	}
}

func awaitFilteredQueryCountCalls(code string) int {
	prefix, _, found := strings.Cut(code, " := app.Other.Where(OtherWhere.Id.Gt(0))")
	if !found {
		return 0
	}
	name := strings.TrimSpace(prefix[strings.LastIndex(prefix, "\n")+1:])
	return strings.Count(code, name+".Count(ctx)")
}

func TestGeneratedQueryTerminalArguments(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id count: Int }
model Other @noTime { id: Int @id }
api directCount(allowed: Boolean): Int { return Item.count(where: allowed) }
api directExists(requested: Int): Boolean { return Item.exists(where: it.id == requested) }
api functionCount(): Int { return count(Item, where: false) }
api functionExists(): Boolean { return exists(Item, where: false) }
api chainCount(): Int { return Item.where(id > 0).count(where: false) }
api aliasExists(): Boolean { val query = Item.where(id > 0) return query.exists(where: false) }
api otherAlias(): Int { val Item = Other.where(id > 0) return Item.count(where: false) }
api originalCount(): Int { return Item.count() }
api originalExists(): Boolean { return Item.exists() }
api fieldControl(Item: Item): Int { return Item.count }
fn countItems(): Int { val total = count(Item, where: false) return total }
fn hasItems(): Boolean { val found = exists(Item, where: false) return found }
fn guardItems(): Int { if exists(Item, where: false) { return 1 } return 0 }
fn logicalItems(): Boolean { return exists(Item, where: false) && true }
api awaitedCount(): Int { val total = await { count(Item, where: false) } return total }
api awaitedExists(): Boolean { val found = await { exists(Item, where: false) } return found }
`, `package generated
import("testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux")
func TestTerminalHandlersCompile(t *testing.T) {
 for _, handler := range []api.HandlerFunc{handleDirectCount(nil),handleDirectExists(nil),handleFunctionCount(nil),handleFunctionExists(nil),handleChainCount(nil),handleAliasExists(nil)} {
  if handler == nil { t.Fatal("query terminal handler was nil") }
 }
}
func TestTerminalPredicateSQL(t *testing.T) {
 conditions := []lux.Condition{ItemWhere.Id.Gt(0),lux.BoolCondition(false)}
 countSQL,args := lux.BuildCountSQL("items", conditions)
 if countSQL != "SELECT COUNT(*) FROM items WHERE \"id\" > $1 AND FALSE" || len(args) != 1 || args[0] != int64(0) { t.Fatal(countSQL,args) }
 existsSQL,args := lux.BuildExistsSQL("items", conditions)
 if existsSQL != "SELECT EXISTS(SELECT 1 FROM items WHERE \"id\" > $1 AND FALSE LIMIT 1)" || len(args) != 1 || args[0] != int64(0) { t.Fatal(existsSQL,args) }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "count": 2}, "Other": {"id": 1}}})
}

func TestFormalQueryTerminalPreparedAwaitPreservesWhere(t *testing.T) {
	for _, sample := range []struct {
		name, prefix, first, second string
		fused                       bool
	}{
		{"global-model", "", "Item.where(id > 0).count()", "Item.where(id > 0).count()", true},
		{"terminal-where", "", "Item.count(where: false)", "Item.count(where: false)", false},
		{"shadowed-alias", "val Item = Other.where(id > 0)", "Item.count()", "Item.count()", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, "model Item @noTime { id: Int @id } model Other @noTime { id: Int @id } api probe(): Int { "+sample.prefix+" await { val first = "+sample.first+" val second = "+sample.second+" } return 0 }")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}, "Other": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			if err != nil || output == nil {
				t.Fatal(err)
			}
			code := string(output.Files["handler.gen.go"])
			if strings.Contains(code, ".AggregateBatch(") != sample.fused {
				t.Fatal("prepared await changed the existing fusion boundary", code)
			}
			if sample.name == "terminal-where" && strings.Count(code, ".Where(lux.BoolCondition(false)).Count(ctx)") != 2 {
				t.Fatal("prepared task discarded explicit where", code)
			}
			if sample.name == "shadowed-alias" && (strings.Contains(code, "app.Item.") || awaitFilteredQueryCountCalls(code) != 2) {
				t.Fatal("prepared task rebuilt a local query from its variable name", code)
			}
		})
	}
}

func TestFormalQueryTerminalPreservesGroupedCount(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id }
type Summary { count: Int }
api summarize(): [Summary] { return Item.groupBy { it.id }.select { Summary { count: it.count() } } }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}, "Summary": {"count": 1}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	code := string(output.Files["handler.gen.go"])
	if !strings.Contains(code, `{Fn: "COUNT", Col: "", Alias: "\"count\""}`) || strings.Contains(code, ".Count(ctx)") {
		t.Fatal("group count was rewritten as a database terminal", code)
	}
}

func TestQueryTerminalResolvedFieldMethods(t *testing.T) {
	for _, method := range []string{"count", "exists"} {
		c := newCompiler(makeModels("Item"))
		c.vars["row"] = valType{name: "Item", isModel: true}
		member := &ast.MemberExpr{Object: &ast.Ident{Name: "row"}, Field: method, DeclaredField: true}
		c.checkModelQueryReceiver(&ast.CallExpr{Func: member})
	}
}

func TestGeneratedQueryTerminalAwaitResultModelName(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
api probe(): Int {
 val (Item, second) = await { Item.count() Item.count() }
 return Item + second
}
api single(): Int { val Item = await { Item.count() } return Item }
api prepared(): Int { val Item: Int = await { Item.count() } return Item }
api existing(value: Int): Int {
 val Item = value
 if true {
  val (Item, second) = await { Item + 1 Item + 2 }
  return Item + second
 }
 return Item
}
`, `package generated
import("testing";"github.com/light-speak/luxo/pkg/lux/api")
func TestAwaitModelNameHandlerCompiles(t *testing.T) {
 for _, handler := range []api.HandlerFunc{handleProbe(nil),handleSingle(nil),handlePrepared(nil),handleExisting(nil)} {
  if handler == nil { t.Fatal("query handler constructor returned nil") }
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestFormalUpdateManyPreservesWrites(t *testing.T) {
	for _, sample := range []struct{ expression, query string }{
		{`Item.updateMany()`, `app.Item.Where().updatePrepared(ctx)`},
		{`Item.updateMany(where: false)`, `app.Item.Where(lux.BoolCondition(false)).updatePrepared(ctx)`},
		{`Item.updateMany(where: false, where: true, name: name)`, `app.Item.Where(lux.BoolCondition(false)).Where(lux.BoolCondition(true)).updatePrepared(ctx, lux.SetField{Col: "\"name\"", Val: name})`},
		{`Item.updateMany(name: name)`, `.updatePrepared(ctx, lux.SetField{Col: "\"name\"", Val: name})`},
		{`Item.where(id > 0).updateMany(name: name)`, `app.Item.Where(ItemWhere.Id.Gt(0)).updatePrepared(ctx, lux.SetField{Col: "\"name\"", Val: name})`},
		{`query.updateMany(name: name)`, `query.updatePrepared(ctx, lux.SetField{Col: "\"name\"", Val: name})`},
		{`updateMany(Item, name: name)`, `app.Item.Where().updatePrepared(ctx, lux.SetField{Col: "\"name\"", Val: name})`},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id name: String } api probe(name: String): Int { val query = Item.where(id > 0) return `+sample.expression+` }`)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "name": 2}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			if err != nil || output == nil || !strings.Contains(string(output.Files["handler.gen.go"]), sample.query) {
				t.Fatalf("bulk update lost query/value ownership: %v\n%s", err, output.Files["handler.gen.go"])
			}
		})
	}
}

func TestFormalUpdateManyRejectsMutatedSetters(t *testing.T) {
	for name, expression := range map[string]string{
		"model": `Item.updateMany(where: id > 0, name: "kept")`, "chain": `Item.where(id > 0).updateMany(name: "kept")`,
		"alias": `query.updateMany(name: "kept")`, "function": `updateMany(Item, name: "kept")`,
	} {
		for _, kind := range []string{"unknown", "positional", "wrong-type", "nullable", "immutable", "missing-value", "side-effect"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				input := analyzePermissionFixture(t, `fn sideEffect(): Result<Int> @native model Item @noTime { id: Int @id name: String locked: String @immutable }
api probe(): Int { val query = Item.where(id > 0) return `+expression+` }`)
				if len(input.Errors) != 0 {
					t.Fatal(input.Errors)
				}
				mutateBulkUpdateSetter(input.Files[0].APIs[0].Body, kind)
				ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "name": 2, "locked": 3}}})
				output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
				failure, internal := err.(*InternalCompilerError)
				if output != nil || !internal || len(failure.Stack) == 0 || !strings.Contains(err.Error(), "permission.luxo:") || !strings.Contains(err.Error(), "updateMany") {
					t.Fatal("invalid updateMany AST produced output or lost location", output != nil, err)
				}
			})
		}
	}
}

func mutateBulkUpdateSetter(body *ast.Block, kind string) {
	ast.WalkExprs(body, func(expression ast.Expr) {
		call, ok := expression.(*ast.CallExpr)
		if !ok {
			return
		}
		method := ""
		switch target := call.Func.(type) {
		case *ast.Ident:
			method = target.Name
		case *ast.MemberExpr:
			method = target.Field
		}
		if method != "updateMany" {
			return
		}
		for _, argument := range call.Args {
			if argument.Name != "name" {
				continue
			}
			switch kind {
			case "unknown":
				argument.Name = "missing"
			case "positional":
				argument.Name = ""
			case "wrong-type":
				value := &ast.Literal{Pos: call.Pos, Kind: token.Int, Value: "1"}
				value.SetTypeTag("Int")
				argument.Value = value
			case "nullable":
				value := &ast.Literal{Pos: call.Pos, Kind: token.Null, Value: "null"}
				value.SetTypeTag("null")
				value.SetNullable(true)
				argument.Value = value
			case "immutable":
				argument.Name = "locked"
			case "missing-value":
				argument.Value = nil
			case "side-effect":
				argument.Name = "missing"
				argument.Value = &ast.CallExpr{Pos: call.Pos, Func: &ast.Ident{Name: "sideEffect"}}
			}
			return
		}
	})
}

func TestFormalUpdateManyStaticLists(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id values: [Int] words: [String] maybe: [Int]? }
api empty(): Int { return Item.updateMany(values: [], words: [], maybe: []) }
api nullable(value: [Int]?): Int { return Item.updateMany(maybe: value) }
api explicitNull(): Int { return Item.updateMany(maybe: null) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "values": 2, "words": 3, "maybe": 4}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	code := string(output.Files["handler.gen.go"])
	for _, want := range []string{`Val: []int64{}`, `Val: []string{}`, `Col: "\"maybe\"", Val: nil`} {
		if !strings.Contains(code, want) || strings.Contains(code, "[]any{}") {
			t.Fatal("setter list lost its declared element type or null value", want, code)
		}
	}
}

func TestFormalUpdateManyPreparationOrder(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id value: Int @beforeSave { it + 1 } password: String @beforeSave { it.trim() } @hash @hidden }
fn firstValue(): Result<Int> @native
fn nextValue(): Result<Int> @native
fn secondCondition(): Result<Int> @native
fn passwordValue(): Result<String> @native
api probe(): Int { return Item.where(id > firstValue()?).updateMany(value: nextValue()?, where: id < secondCondition()?, password: passwordValue()?) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2, "password": 3}}})
	output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || output == nil {
		t.Fatal(err)
	}
	code := string(output.Files["handler.gen.go"])
	last := -1
	for _, stage := range []string{"app.Resolver.FirstValue(ctx)", ":= app.Item.Where(ItemWhere.Id.Gt(", "app.Resolver.NextValue(ctx)", "prepareSave4ItemValue(", "app.Resolver.SecondCondition(ctx)", "app.Resolver.PasswordValue(ctx)", "prepareSave4ItemPassword(", "luxocrypto.HashPassword(", ".updatePrepared(ctx"} {
		index := strings.Index(code, stage)
		if index <= last {
			t.Fatal("bulk update reordered query, values, preparation or hashing", stage, code)
		}
		last = index
	}
}

func TestGeneratedUpdateManyArgumentContract(t *testing.T) {
	runGeneratedFixture(t, `model Parent @noTime { id: Int @id inherited: String }
model Item : Parent @noTime {
 name: String
 optional: String?
 secret: String @internal
 createdAt: DateTime
 values: [Int]
 words: [String]
 maybe: [Int]?
 value: Int @beforeSave { it + 1 }
 password: String @hidden @hash @beforeSave { it.trim() }
}
model Other @noTime { id: Int @id name: String }
api direct(name: String): Int { return Item.updateMany(name: name) }
api alias(name: String): Int { val query = Item.where(id > 0) return query.updateMany(where: id < 5, name: name) }
api function(name: String): Int { return updateMany(Item, name: name) }
api inherited(name: String): Int { return Item.updateMany(inherited: name) }
api internal(name: String): Int { return Item.updateMany(secret: name) }
api primary(): Int { return Item.updateMany(id: 2) }
api nullable(name: String?): Int { return Item.updateMany(optional: name) }
api noTime(stamp: DateTime): Int { return Item.updateMany(createdAt: stamp) }
api emptyLists(): Int { return Item.updateMany(values: [], words: [], maybe: []) }
api nonemptyLists(): Int { return Item.updateMany(values: [1, 2]) }
api nullableList(values: [Int]?): Int { return Item.updateMany(maybe: values) }
api nullList(): Int { return Item.updateMany(maybe: null) }
api shadowAlias(): Int { val Item = Other.where(id > 0) return Item.updateMany(name: "kept") }
api emptySets(): Int { return Item.updateMany() }
fn rejectedHash(password: String): Int { return Item.updateMany(password: password) }
`, `package generated
import("strings";"testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux";luxocrypto "github.com/light-speak/luxo/pkg/lux/crypto")
func TestUpdateHandlersCompile(t *testing.T) {
 for _,handler:=range []api.HandlerFunc{handleDirect(nil),handleAlias(nil),handleFunction(nil),handleInherited(nil),handleInternal(nil),handlePrimary(nil),handleNullable(nil),handleNoTime(nil),handleEmptyLists(nil),handleNonemptyLists(nil),handleNullableList(nil),handleNullList(nil),handleShadowAlias(nil),handleEmptySets(nil)} {
  if handler==nil { t.Fatal("nil update handler") }
 }
}
func TestUpdatePreparationBeforeDatabase(t *testing.T) {
 builder:=(&ItemClient{}).Where().Update().SetValue(1).SetPassword(" kept ")
 sets:=builder.state.UpdateBase.Sets
 if len(sets)!=2 || sets[0].Val!=int64(2) { t.Fatal("beforeSave was lost or repeated",sets) }
 hashed,ok:=sets[1].Val.(string)
 if !ok || !luxocrypto.VerifyPassword("kept",hashed) || luxocrypto.VerifyPassword(" kept ",hashed) { t.Fatal("hashing did not consume exactly the prepared value") }
 if _,err:=NewFromDB(nil).rejectedHash(t.Context(),strings.Repeat("x",73));err==nil { t.Fatal("oversized password reached database") }
}
func TestUpdateListSQLTypes(t *testing.T) {
 query,args:=lux.BuildUpdateSQL("items",[]lux.SetField{{Col:"\"values\"",Val:[]int64{}}},[]lux.Condition{ItemWhere.Id.Eq(7)})
 values,ok:=args[0].([]int64)
 if query!="UPDATE items SET \"values\" = $1 WHERE \"id\" = $2" || len(args)!=2 || !ok || values==nil || len(values)!=0 || args[1]!=int64(7) { t.Fatal(query,args) }
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Parent": {"id": 1, "inherited": 2},
		"Item":   {"id": 1, "inherited": 2, "name": 3, "optional": 4, "secret": 5, "createdAt": 6, "values": 7, "words": 8, "maybe": 9, "value": 10, "password": 11},
		"Other":  {"id": 1, "name": 2},
	}})
}

func TestGeneratedOrdinaryUpdateManyFunction(t *testing.T) {
	runGeneratedFixture(t, `fn updateMany(value: String): String { return value }
api probe(): String { return updateMany("kept") }`, `package generated
import "testing"
func TestOrdinaryUpdateMany(t *testing.T) { value,err:=(&App{}).updateMany(t.Context(),"kept");if err!=nil || value!="kept" {t.Fatal(value,err)} }
`, StableIDs{})
}

func TestGeneratedOrdinaryUpdateManyModelArgument(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id value: String }
fn updateMany(row: Item, value: Int): Int { return value }
api probe(Item: Item, value: Int): Int { return updateMany(Item, value) }`, `package generated
import "testing"
func TestOrdinaryModelArgument(t *testing.T) { value,err:=(&App{}).updateMany(t.Context(),&Item{Value:"stored"},17);if err!=nil || value!=17 {t.Fatal(value,err)} }
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2}}})
}

func TestGeneratedDeclaredCRUDNamesUseCallerScope(t *testing.T) {
	for _, name := range []string{"count", "create"} {
		t.Run(name, func(t *testing.T) {
			runGeneratedFixture(t, `model Item @noTime { id: Int @id value: String }
fn `+name+`(row: Item, value: Int): Int { return value }
api probe(Item: Item, value: Int): Int { return `+name+`(Item, value) }`, `package generated
import "testing"
func TestDeclaredFunction(t *testing.T) { value,err:=(&App{}).`+name+`(t.Context(),&Item{Value:"stored"},17);if err!=nil || value!=17 {t.Fatal(value,err)} }
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2}}})
		})
	}
}

func TestGeneratedUpdateManyActualQueryBuilderFields(t *testing.T) {
	source := `model Item @noTime { id: Int @id value: String }
model Other @noTime { id: Int @id value: Int }
api probe(): Int { val Item = Other.where(id > 0) return Item.updateMany(where: value > 0, value: 1) }`
	runGeneratedFixture(t, source, `package generated
import "testing"
func TestActualQueryBuilder(t *testing.T) { if handleProbe(nil)==nil {t.Fatal("nil handler")} }
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2}, "Other": {"id": 1, "value": 2}}})
}

func TestGeneratedReachableQueryWrapperBranches(t *testing.T) {
	runGeneratedFixture(t, `model User @noTime { id: Int @id password: String @hash }
fn fromLocal(user: User, plain: String): Boolean { return user.verifyPassword(plain) }
fn identityUser(user: User): User { return user }
fn fromCall(user: User, plain: String): Boolean { return identityUser(user).verifyPassword(plain) }
fn fromExpression(user: User, plain: String): Boolean { return (when { user.id > 0 -> user else -> user }).verifyPassword(plain) }
fn safeTrim(text: String?): String? { val result = text?.trim() return result }
fn lookup(key: Int): User? { return User.load(key) }
`, `package generated
import "testing"
func TestPureQueryWrapperReceivers(t *testing.T) {
 app:=&App{};user:=&User{Id:1,Password:"stored"}
 for name,call:=range map[string]func()(bool,error){
  "local":func()(bool,error){return app.fromLocal(t.Context(),user,"plain")},
  "call":func()(bool,error){return app.fromCall(t.Context(),user,"plain")},
  "expression":func()(bool,error){return app.fromExpression(t.Context(),user,"plain")},
 } {
  valid,err:=call();if err!=nil||valid {t.Fatal(name,valid,err)}
 }
 if value,err:=app.safeTrim(t.Context(),nil);err!=nil||value!=nil {t.Fatal(value,err)}
 text:=" kept ";value,err:=app.safeTrim(t.Context(),&text)
 if err!=nil||value==nil||*value!="kept" {t.Fatal(value,err)}
}
`, StableIDs{ModelFields: map[string]map[string]int{"User": {"id": 1, "password": 2}}})
}

func TestCompilerZeroGeneratorFallback(t *testing.T) {
	c := &compiler{}
	if got := c.dbPackage(); got != DriverPG.DriverPkg() {
		t.Fatalf("zero compiler database package = %q", got)
	}
	first := c.asyncSnapshotState()
	if first == nil || c.generator == nil || first != c.asyncSnapshotState() {
		t.Fatal("zero compiler snapshot state was not initialized once")
	}
}

func TestGeneratedComparisonAndResultMemberFallbacks(t *testing.T) {
	runGeneratedFixture(t, `
fn keep(value: Boolean): Boolean { return value }
fn text(): Result<String> @native
fn names(): Result<[String]> @native
fn compare(a: Decimal, b: Decimal): String {
 if !keep(a < b) { return "no" }
 var value = (text()?).trim()
 for suffix in names()? { value += suffix }
 return value
}
api probe(a: Decimal, b: Decimal): String { return compare(a, b) }
`, `package generated
import("context";"errors";"testing";"github.com/shopspring/decimal")
type fallbackResolver struct { textCalls, namesCalls int; failure error }
func(r *fallbackResolver)Text(context.Context)(string,error){r.textCalls++;return " 7 ",r.failure}
func(r *fallbackResolver)Names(context.Context)([]string,error){r.namesCalls++;return []string{"a","b"},r.failure}
func TestComparisonAndResult(t *testing.T) {
 resolver := &fallbackResolver{}
 app := &App{Resolver:resolver}
 for _, sample := range []struct{a,b int64; want string}{{1,2,"7ab"},{2,1,"no"}} {
  got, err := app.compare(t.Context(), decimal.NewFromInt(sample.a), decimal.NewFromInt(sample.b))
  if err != nil || got != sample.want { t.Fatalf("value=%q error=%v",got,err) }
 }
 if resolver.textCalls != 1 || resolver.namesCalls != 1 { t.Fatalf("calls=%d/%d",resolver.textCalls,resolver.namesCalls) }
 failure := errors.New("text failed")
 resolver.failure = failure
 if value,err:=app.compare(t.Context(),decimal.NewFromInt(1),decimal.NewFromInt(2));value!=""||!errors.Is(err,failure){t.Fatal(value,err)}
}
`, StableIDs{APIs: map[string]int{"probe": 1}})
}

func TestAnalyzedDecimalComparisonEffectClassification(t *testing.T) {
	input := analyzePermissionFixture(t, `fn ordered(a: Decimal, b: Decimal): Boolean { return a < b }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	var comparison ast.Expr
	ast.WalkExprs(input.Files[0].Functions[0].Body, func(expression ast.Expr) {
		if _, ok := expression.(*ast.BinaryExpr); ok {
			comparison = expression
		}
	})
	if comparison == nil {
		t.Fatal("missing analyzed comparison")
	}
	if expressionMayHaveEffects(comparison) || fieldExpressionMayFail(comparison) {
		t.Fatal("a Decimal comparison acquired fallible arithmetic semantics")
	}
}

func rejectedFragmentInput(t testing.TB, source, diagnostic string) *semantic.Result {
	t.Helper()
	input := analyzePermissionFixture(t, source)
	before := fmt.Sprint(input.Errors)
	if len(input.Errors) == 0 || !strings.Contains(before, diagnostic) {
		t.Fatalf("missing %q diagnostic: %v", diagnostic, input.Errors)
	}
	generated, err := Generate(input, "generated", GeneratorConfig{})
	if generated != nil || err == nil || !strings.Contains(err.Error(), input.Errors[0].Message) {
		t.Fatalf("invalid source produced public output: generated=%v error=%v", generated, err)
	}
	t.Cleanup(func() {
		if got := fmt.Sprint(input.Errors); got != before {
			t.Errorf("fragment inspection changed diagnostics: before=%s after=%s", before, got)
		}
	})
	t.Logf("public Generate rejected original diagnostics without output: %s", before)
	return input
}

func fragmentOriginalCall(t testing.TB, input *semantic.Result) *ast.CallExpr {
	t.Helper()
	var expression ast.Expr
	switch statement := input.Files[0].Functions[0].Body.Stmts[0].(type) {
	case *ast.ReturnStmt:
		expression = statement.Value
	case *ast.ExprStmt:
		expression = statement.Expr
	}
	call, ok := expression.(*ast.CallExpr)
	if !ok {
		t.Fatalf("original first expression is %T, want call", expression)
	}
	return call
}

func TestAggregateInvalidFieldFragmentFallback(t *testing.T) {
	input := rejectedFragmentInput(t, `model Item @noTime { id: Int @id amount: Int }
fn probe(): Int { return Item.sum("amount") }`, "aggregate requires one stored numeric field")
	call := fragmentOriginalCall(t, input)
	if len(call.Args) != 1 || aggregateFieldName(call.Args[0].Value) != "" {
		t.Fatal("negative aggregate did not retain its non-field argument")
	}
	compiler := newCompiler(map[string]*ast.ModelDecl{"Item": input.Files[0].Models[0]})
	var output strings.Builder
	if !compiler.compileTerminalResult(&output, "Item", chainLink{method: "sum", args: call.Args}) {
		t.Fatal("existing terminal fragment fallback was not handled")
	}
	// Observe the private fallback only; this is neither valid DSL nor executable SQL.
	want := fmt.Sprintf(".Sum(ctx, %q)", `"""amount"""`)
	if got := output.String(); got != want {
		t.Fatalf("fallback=%q, want %q", got, want)
	}
}

func TestNativeModelResultRejectsOriginalNonCall(t *testing.T) {
	input := rejectedFragmentInput(t, `fn probe(value: Int): Int { return value? }`, "must be applied directly")
	statement, ok := input.Files[0].Functions[0].Body.Stmts[0].(*ast.ReturnStmt)
	if !ok {
		t.Fatal("missing original return")
	}
	question, ok := statement.Value.(*ast.UnaryExpr)
	if !ok {
		t.Fatalf("original expression is %T, want question", statement.Value)
	}
	if _, ok := question.Value.(*ast.Ident); !ok {
		t.Fatalf("original operand is %T, want identifier", question.Value)
	}
	compiler := newCompiler(nil)
	if compiler.nativeValueModelResult(question.Value) || compiler.b.Len() != 0 {
		t.Fatal("non-call was treated as a native model result or emitted output")
	}
}

func TestCollectionNonLambdaFragmentBoundaries(t *testing.T) {
	for _, sample := range []struct{ method, source string }{
		{"forEach", "fn probe(values: [Int]): Int {\nvalues.forEach(1)\nreturn 0\n}"},
		{"sortBy", "fn probe(values: [Int]): [Int] { return values.sortBy(1) }"},
		{"sumOf", "fn probe(values: [Int]): Int { return values.sumOf(1) }"},
	} {
		t.Run(sample.method, func(t *testing.T) {
			input := rejectedFragmentInput(t, sample.source, "collection method requires one non-empty lambda")
			call := fragmentOriginalCall(t, input)
			member, ok := call.Func.(*ast.MemberExpr)
			if !ok || !member.Object.IsListType() || len(call.Args) != 1 {
				t.Fatal("Analyze did not retain the original list receiver and argument")
			}
			if _, ok := call.Args[0].Value.(*ast.Literal); !ok {
				t.Fatalf("original argument is %T, want literal", call.Args[0].Value)
			}
			compiler := newCompiler(nil)
			value, handled := "", false
			switch sample.method {
			case "forEach":
				handled = compiler.compileForEachStatement(call)
			case "sortBy":
				value, handled = compiler.compileSortBy(call)
			case "sumOf":
				value, handled = compiler.compileSumOf(call)
			}
			if handled || value != "" || compiler.b.Len() != 0 {
				t.Fatalf("non-lambda emitted output: handled=%v value=%q statements=%q", handled, value, compiler.b.String())
			}
		})
	}
}

func TestResolveQueryTypeSpecialForms(t *testing.T) {
	models := makeModels("User")
	compiler := newCompiler(models)
	compiler.generator = &GeneratorContext{instanceSaves: map[string]*instanceSavePlan{"User": {model: models["User"]}}}
	compiler.vars["row"] = valType{isModel: true, name: "User"}
	row := &ast.Ident{Name: "row"}
	row.SetTypeTag("User")
	for _, sample := range []struct {
		name       string
		expression ast.Expr
		want       valType
	}{
		{"save", &ast.CallExpr{Func: &ast.MemberExpr{Object: row, Field: "save"}}, valType{isModel: true, name: "User"}},
		{"group", &ast.CallExpr{Group: &ast.GroupProjection{Model: "User", Result: "Summary"}}, valType{isList: true, name: "Summary"}},
		{"count", &ast.CallExpr{Func: &ast.Ident{Name: "count"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "User"}}}}, valType{name: "Int"}},
		{"all", &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "all"}}, valType{isModel: true, isList: true, name: "User"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			got := compiler.resolveQueryType(sample.expression)
			if got.name != sample.want.name || got.isList != sample.want.isList || got.isModel != sample.want.isModel || got.nullable != sample.want.nullable {
				t.Fatalf("query result = %+v, want %+v", got, sample.want)
			}
		})
	}
}
