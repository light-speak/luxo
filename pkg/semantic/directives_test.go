package semantic

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Directive Registry Tests ==========

func TestLookupDirective(t *testing.T) {
	d := LookupDirective("unique")
	if d == nil {
		t.Fatal("expected to find @unique")
	}
	if d.Name != "unique" {
		t.Errorf("expected name 'unique', got %q", d.Name)
	}
	if d.Contexts&OnField == 0 {
		t.Error("@unique should be allowed on field")
	}
}

func TestAuthDirectiveSupportsModels(t *testing.T) {
	d := LookupDirective("auth")
	if d == nil {
		t.Fatal("expected to find @auth")
	}
	if d.Contexts&OnModel == 0 {
		t.Error("@auth should be allowed on models to protect generated CRUD handlers")
	}
}

func TestLookupDirectiveUnknown(t *testing.T) {
	d := LookupDirective("nonexistent")
	if d != nil {
		t.Errorf("expected nil for unknown directive, got %v", d)
	}
}

func TestAllDirectiveNames(t *testing.T) {
	names := AllDirectiveNames()
	if len(names) == 0 {
		t.Fatal("expected non-empty directive names list")
	}
	found := false
	for _, n := range names {
		if n == "auth" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected 'auth' in directive names")
	}
}

func TestContextNames(t *testing.T) {
	s := contextNames(OnField | OnModel)
	if s != "field, model" {
		t.Errorf("expected 'field, model', got %q", s)
	}

	s = contextNames(OnApi)
	if s != "api" {
		t.Errorf("expected 'api', got %q", s)
	}

	s = contextNames(0)
	if s != "unknown" {
		t.Errorf("expected 'unknown', got %q", s)
	}
}

func TestContextNameSingle(t *testing.T) {
	tests := []struct {
		ctx  DirectiveContext
		want string
	}{
		{OnField, "field"},
		{OnModel, "model"},
		{OnApi, "api"},
		{OnFn, "fn"},
		{OnMiddleware, "middleware"},
		{OnEvent, "event"},
		{OnComputed, "computed"},
		{DirectiveContext(0), "unknown"},
	}
	for _, tt := range tests {
		got := contextName(tt.ctx)
		if got != tt.want {
			t.Errorf("contextName(%d) = %q, want %q", tt.ctx, got, tt.want)
		}
	}
}

// ========== Directive Context Validation ==========

func TestDirectiveWrongContext(t *testing.T) {
	// @service on model (should be on fn)
	result := analyze(t, `model User @service { name: String }`)
	expectError(t, result, "@service cannot be used on model")
}

func TestDirectiveWrongContextField(t *testing.T) {
	// @native on field (should be on api/fn/middleware)
	result := analyze(t, `model User { name: String @native }`)
	expectError(t, result, "@native cannot be used on field")
}

func TestUniqueDirectiveRequiresMultipleFieldsOnModel(t *testing.T) {
	for _, sample := range []struct {
		name, directives string
		errors           int
	}{
		{"bare", "@unique", 1},
		{"empty arguments", "@unique()", 1},
		{"empty list", "@unique(fields: [])", 1},
		{"single field", "@unique(fields: [label])", 1},
		{"not a list", "@unique(fields: label)", 1},
		{"positional", "@unique([id, label])", 1},
		{"wrong key", "@unique(columns: [id, label])", 1},
		{"with index", "@unique @index(fields: [id, label])", 1},
		{"repeated", "@unique @unique", 2},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "model Item " + sample.directives + " { id: Int @id label: String @unique }"
			result := analyze(t, source)
			if len(result.Errors) != sample.errors {
				t.Fatalf("expected %d position diagnostics, got %v", sample.errors, result.Errors)
			}
			offset := 0
			for _, problem := range result.Errors {
				offset += strings.Index(source[offset:], "@unique")
				if problem.Pos.Offset != offset || !strings.Contains(problem.Message, "model @unique needs at least two fields") {
					t.Errorf("expected model placement diagnostic at offset %d, got %+v", offset, problem)
				}
				offset += len("@unique")
			}
		})
	}
}

func TestUniqueDirectivePreservesFieldPlacement(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Item @index(fields: [id, unique]) { id: Int @id unique: String @unique }
fn unique(): Int { return 1 }
api read(): Int { return unique() }
`))
	expectNoErrors(t, analyze(t, `model Item { code: String @unique @transform { it.trim() } }`))
	expectError(t, analyze(t, `model Item { id: Int @id label: String @unique(fields: [id]) }`), "use bare @unique on a field")
}

func TestUniqueDirectiveKeepsIndependentModelDiagnostics(t *testing.T) {
	result := analyze(t, `model Item @auth(own: "") @unique { id: Int @id code: String @unique }`)
	if len(result.Errors) != 2 {
		t.Fatalf("expected one diagnostic per invalid model directive, got %v", result.Errors)
	}
	expectError(t, result, "invalid @auth argument 'own'")
	expectError(t, result, "model @unique needs at least two fields")
}

func TestCompositeUniqueUsesStoredScalarFields(t *testing.T) {
	const fields = ` { id: Int @id accountId: String teamId: Int? tags: [String] }`
	const key = `@unique(fields: [accountId, teamId])`
	expectNoErrors(t, analyze(t, `model Member `+key+` @unique(fields: ["teamId", id]) @index(fields: [teamId, accountId])`+fields))
	expectNoErrors(t, analyze(t, `model Member @index(fields: [accountId]) @unique(fields: [id, accountId, teamId]) `+key+fields))
	expectNoErrors(t, analyze(t, `model Base @noTime { accountId: String } model Member : Base `+key+` { id: Int @id teamId: Int }`))
	expectNoErrors(t, analyze(t, `model Member { `+key+` id: Int @id accountId: String teamId: Int }`))
	for _, tc := range []struct{ source, want string }{
		{`model Member @unique(fields: [accountId, unknown])` + fields, "requires a persisted column"},
		{`model Member @unique(fields: [accountId, 5])` + fields, "@unique expects a field name"},
		{`model Member @unique(fields: [accountId, "accountId"])` + fields, "duplicate @unique field"},
		{`model Member @unique(fields: [accountId, tags])` + fields, "list field"},
		{`model Member @unique(accountId, teamId)` + fields, "@unique expects at most 1"},
		{`model Member ` + key + " " + key + fields, "duplicate @unique constraint"},
		{`model Member ` + key + ` @unique(fields: ["teamId", accountId])` + fields, "duplicate @unique constraint"},
		{`model Item @unique(fields: [id, children]) {id: Int @id children: [Child]} model Child {id: Int @id itemId: Int}`, "requires a persisted column"},
		{`model Item @unique(fields: [id, total]) {id: Int @id children: [Child] val total: Int get @count(children)} model Child {id: Int @id itemId: Int}`, "requires a persisted column"},
	} {
		t.Run(tc.source, func(t *testing.T) { expectError(t, analyze(t, tc.source), tc.want) })
	}
}

func TestListColumnDirectives(t *testing.T) {
	for _, fieldType := range []string{"[String]", "[String]?", "[Int]", "[Float]", "[State]", "[State]?"} {
		for _, directive := range []string{"unique", "search"} {
			t.Run(fieldType+"/"+directive, func(t *testing.T) {
				source := "enum State { OPEN CLOSED }\nmodel Product @noTime { id: Int @id tags: " + fieldType + " @" + directive + " }"
				result := analyze(t, source)
				if len(result.Errors) != 1 || result.Errors[0].Pos.Offset != strings.Index(source, "@"+directive) {
					t.Fatalf("expected one error at the directive, got %v", result.Errors)
				}
				expectError(t, result, "@"+directive+" cannot be used on list field 'tags'")
			})
		}
	}
}

func TestScalarColumnDirectives(t *testing.T) {
	expectNoErrors(t, analyze(t, `
enum State { OPEN CLOSED }
model Product @noTime {
  id: Int @id
  sku: String? @unique
  state: State @unique
  title: String @search
  summary: String? @search
  tags: [String] @index
}`))
	result := analyze(t, `model Line @noTime { id: Int @id productId: Int }
model Product @noTime { id: Int @id lines: [Line] @unique }`)
	if len(result.Errors) != 1 {
		t.Fatalf("expected the relation diagnostic only, got %v", result.Errors)
	}
	expectError(t, result, "@unique cannot be applied to relation 'Product.lines'")
}

func TestDirectiveNativeOnApi(t *testing.T) {
	result := analyze(t, `api oauthLogin(): Int @native`)
	expectNoErrors(t, result)
}

func TestDirectiveNativeOnApiNoReturnType(t *testing.T) {
	// Construct AST directly since the parser enforces return type syntax.
	// This covers override/extend scenarios where ReturnType might be nil.
	file := &ast.File{
		Name: "test.luxo",
		APIs: []*ast.ApiDecl{{
			Name:       "oauthLogin",
			Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
			Directives: []*ast.Directive{{Name: "native", Pos: token.Position{File: "test.luxo", Line: 1, Col: 20}}},
			ReturnType: nil,
		}},
	}
	a := New()
	result := a.Analyze([]*ast.File{file})
	expectError(t, result, "@native API must declare a return type")
}

func TestDirectiveCorrectContextApi(t *testing.T) {
	// @auth on api (correct)
	result := analyze(t, `api getUser(): Int @auth`)
	expectNoErrors(t, result)
}

func TestDirectiveCorrectContextFn(t *testing.T) {
	// @native on fn (correct)
	result := analyze(t, `fn encrypt(value: String): Result<String> @native`)
	expectNoErrors(t, result)
}

func TestDirectiveCorrectContextMiddleware(t *testing.T) {
	// @native is syntactically valid but does not install middleware.
	result := analyze(t, `middleware customAuth @native`)
	expectError(t, result, "middleware 'customAuth' is not executable")
	if len(result.Errors) != 1 {
		t.Fatalf("unexpected directive diagnostics: %v", result.Errors)
	}
}

func TestDirectivePrivateFnAuthRequiresServiceBoundary(t *testing.T) {
	result := analyze(t, `fn secureOp(): Result<Int> @auth @native`)
	expectError(t, result, "@auth on fn 'secureOp' requires @service")
}

// ========== Directive Type Constraint ==========

func TestFilterableRejectsUnsupportedTypes(t *testing.T) {
	for _, typeName := range []string{"JSON", "Bytes", "Duration", "[Int]", "[String]", "[State]", "[JSON]?", "[Bytes]?", "[Duration]", "JSON?", "Bytes?", "Duration?", "Child", "Input", "Missing"} {
		t.Run(typeName, func(t *testing.T) {
			result := analyze(t, "enum State { OPEN CLOSED }\nmodel Child { id: Int @id }\ntype Input { value: Int }\nmodel Probe { value: "+typeName+" @filterable }")
			expectError(t, result, "@filterable requires a supported scalar or enum")
			for _, diagnostic := range result.Errors {
				if strings.Contains(diagnostic.Message, "@filterable") && diagnostic.Pos.Line != 4 {
					t.Fatalf("wrong annotation position: %v", diagnostic.Pos)
				}
			}
		})
	}
}

func TestFilterableSupportedScalarTypes(t *testing.T) {
	for _, typeName := range []string{"Int", "Float", "String", "Boolean", "DateTime", "UUID", "Decimal", "State"} {
		for _, nullable := range []string{"", "?"} {
			t.Run(typeName+nullable, func(t *testing.T) {
				result := analyze(t, "enum State { OPEN CLOSED }\nmodel Probe { value: "+typeName+nullable+" @filterable }")
				expectNoErrors(t, result)
			})
		}
	}
}

func TestDirectiveTypeConstraintHash(t *testing.T) {
	// @hash on Int (should be on String)
	result := analyze(t, `model User { age: Int @hash }`)
	expectError(t, result, "@hash can only be used on String")
}

func TestDirectiveTypeConstraintHashOk(t *testing.T) {
	result := analyze(t, `model User { password: String @hash }`)
	expectNoErrors(t, result)
}

func TestDirectiveTypeConstraintEmail(t *testing.T) {
	result := analyze(t, `model User { age: Int @email }`)
	expectError(t, result, "@email can only be used on String")
}

func TestDirectiveTypeConstraintSearch(t *testing.T) {
	result := analyze(t, `model User { age: Int @search }`)
	expectError(t, result, "@search can only be used on String")
}

func TestDirectiveTypeConstraintMask(t *testing.T) {
	result := analyze(t, `model User { age: Int @mask }`)
	expectError(t, result, "@mask can only be used on String")
}

func TestMaskDirectivePattern(t *testing.T) {
	result := analyze(t, `model User {
		phone: String @mask("###****####")
		secret: String @mask
	}`)
	expectNoErrors(t, result)
}

func TestMaskDirectiveInvalidPattern(t *testing.T) {
	tests := []struct {
		name   string
		schema string
	}{
		{name: "integer", schema: `model User { secret: String @mask(3) }`},
		{name: "identifier", schema: `model User { secret: String @mask(pattern) }`},
		{name: "empty", schema: `model User { secret: String @mask("") }`},
		{name: "invalid character", schema: `model User { secret: String @mask("##x***") }`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, tt.schema)
			expectError(t, result, "@mask pattern must be a non-empty string containing only '#' and '*'")
		})
	}
}

func TestDirectiveTypeConstraintEncrypt(t *testing.T) {
	result := analyze(t, `model User { age: Int @encrypt }`)
	expectError(t, result, "@encrypt can only be used on String")
}

func TestDirectiveRangeOnString(t *testing.T) {
	result := analyze(t, `model User { name: String @range(0, 150) }`)
	expectError(t, result, "@range can only be used on numeric")
}

// ========== Directive Argument Count ==========

func TestDirectiveTooManyArgs(t *testing.T) {
	result := analyze(t, `model User { name: String @varchar(100, 200, 300) }`)
	expectError(t, result, "@varchar expects at most 1 argument(s), got 3")
}

func TestDirectiveArgCountOk(t *testing.T) {
	result := analyze(t, `model User { name: String @varchar(100) }`)
	expectNoErrors(t, result)
}

func TestDirectiveNoArgsWhenNoneExpected(t *testing.T) {
	// @hidden takes no args
	result := analyze(t, `model User { name: String @hidden }`)
	expectNoErrors(t, result)
}

func TestDirectiveTooManyArgsHidden(t *testing.T) {
	result := analyze(t, `model User { name: String @hidden(true) }`)
	expectError(t, result, "@hidden expects at most 0 argument(s), got 1")
}

func TestDirectiveScopeUnlimitedArgs(t *testing.T) {
	// @scope has MaxArgs = -1 (unlimited positional args)
	result := analyze(t, `model User @noTime {
  id: Int @id
  scope published = where(id > 0)
  scope active = where(id > 0)
  scope mine = where(id > 0)
}
api listUsers(): [User] @scope(published, active, mine)`)
	expectNoErrors(t, result)
}

// ========== Typo Suggestion ==========

func TestDirectiveTypoSuggestion(t *testing.T) {
	result := analyze(t, `model User { name: String @uniuqe }`)
	expectError(t, result, "did you mean '@unique'")
}

func TestDirectiveTypoSuggestionApi(t *testing.T) {
	result := analyze(t, `api test(): Int @autth`)
	expectError(t, result, "did you mean '@auth'")
}

func TestDirectiveTypoSuggestionModel(t *testing.T) {
	result := analyze(t, `model User @sof { name: String }`)
	expectError(t, result, "did you mean '@soft'")
}

// ========== Computed Field Directives ==========

func TestComputedDirectiveCount(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  posts: [Post]
  val postCount: Int get @count(posts)
}
model Post {
  id: Int @id
  userId: Int
}
`)
	expectNoErrors(t, result)
}

func TestComputedDirectiveAvg(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  posts: [Post]
  val avgLikes: Float get @avg(field: posts.likes)
}
model Post {
  id: Int @id
  userId: Int
  likes: Int
}
`)
	expectNoErrors(t, result)
}

func TestComputedAggregateRequiresExplicitRelation(t *testing.T) {
	result := analyze(t, `
model Post {
  id: Int @id
  val totalCount: Int get @count
}
`)
	expectError(t, result, "@count requires a list relation")
}

func TestComputedAggregateValidatesRelationAndTargetField(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  name: String
  posts: [Post]
  val invalidRelation: Int get @count(name)
  val missingTarget: Float get @avg(posts.missing)
}
model Post {
  id: Int @id
  userId: Int
  likes: Int
}
`)
	expectError(t, result, "@count target 'name' must be a list relation")
	expectError(t, result, "aggregate target field 'Post.missing' does not exist")
}

func TestComputedAggregateValidatesResultType(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  posts: [Post]
  val postCount: Float get @count(posts)
  val totalLikes: Float get @sum(posts.likes)
  val averageLikes: Int get @avg(posts.likes)
}
model Post {
  id: Int @id
  userId: Int
  likes: Int
}
`)
	expectError(t, result, "@count computed field 'User.postCount' must have type Int")
	expectError(t, result, "@sum computed field 'User.totalLikes' must match target type Int")
	expectError(t, result, "@avg computed field 'User.averageLikes' must have type Float")
}

func TestComputedAggregateValidatesRelationKeys(t *testing.T) {
	t.Run("missing inferred remote key", func(t *testing.T) {
		result := analyze(t, `
model User {
  id: Int @id
  posts: [Post]
  val postCount: Int get @count(posts)
}
model Post { id: Int @id }
`)
		expectError(t, result, "computed relation 'User.posts' remote key 'Post.userId' does not exist")
	})

	t.Run("mismatched key types", func(t *testing.T) {
		result := analyze(t, `
model User {
  id: Int @id
  posts: [Post]
  val postCount: Int get @count(posts)
}
model Post {
  id: Int @id
  userId: String
}
`)
		expectError(t, result, "computed relation 'User.posts' key types must match")
	})

	t.Run("custom keys", func(t *testing.T) {
		result := analyze(t, `
model Product {
  sku: String @id
  reviews: [Review] @by(sku -> productSku)
  val reviewCount: Int get @count(reviews)
}
model Review {
  id: Int @id
  productSku: String
}
`)
		expectNoErrors(t, result)
	})
}

func TestComputedFieldRejectsUnimplementedExecutionModes(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  val localScore: Int get { 1 }
  val nativeScore: Int get @native
}
`)
	expectError(t, result, "computed field 'User.localScore' must declare exactly one aggregate")
	expectError(t, result, "@native cannot be used on computed")
}

func TestComputedFieldRejectsCacheWithoutInvalidationContract(t *testing.T) {
	result := analyze(t, `
model User {
  id: Int @id
  posts: [Post]
  val postCount: Int get @count(posts) @cache(ttl: 1m)
}
model Post {
  id: Int @id
  userId: Int
}
`)
	expectError(t, result, "@cache cannot be used on computed")
}

func TestComputedDirectiveWrongContext(t *testing.T) {
	// @hidden on computed field — should fail (OnField only, not OnComputed)
	result := analyze(t, `
model Post {
  title: String
  val totalCount: Int get @hidden
}
`)
	expectError(t, result, "@hidden cannot be used on computed")
}

// ========== Multiple Directives ==========

func TestMultipleDirectivesOnField(t *testing.T) {
	result := analyze(t, `model User {
  name: String @varchar(100) @filterable @sortable
  email: String @unique @hidden
}`)
	expectNoErrors(t, result)
}

func TestMultipleDirectivesOnModel(t *testing.T) {
	result := analyze(t, `model User @soft @noTime { name: String }`)
	expectNoErrors(t, result)
}

func TestMultipleDirectivesOnApi(t *testing.T) {
	result := analyzeCached(t, `api getUser(): Int @auth @cache(policy: "preview")`)
	expectNoErrors(t, result)
}

// ========== Directive with body ==========

func TestDirectiveWithBody(t *testing.T) {
	result := analyze(t, `model User {
  name: String @transform { it }
}`)
	expectNoErrors(t, result)
}

func TestTransformDirectiveRequiresSingleExpression(t *testing.T) {
	tests := []struct {
		name   string
		schema string
	}{
		{name: "missing body", schema: `model User { name: String @transform }`},
		{name: "empty body", schema: `model User { name: String @transform { } }`},
		{name: "multiple statements", schema: `model User { name: String @transform {
  it.trim()
  it.lowercase()
} }`},
		{name: "non-expression", schema: `model User { name: String @transform { return it } }`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, tt.schema)
			expectError(t, result, "@transform requires exactly one expression")
		})
	}
}

func TestTransformDirectiveResultTypeMustMatchField(t *testing.T) {
	result := analyze(t, `model User {
  name: String @transform { it.length }
}`)
	expectError(t, result, "@transform result type 'Int' does not match field type 'String'")
}

func TestTransformDirectiveReportsUnknownExpressionWithoutTypeCascade(t *testing.T) {
	result := analyze(t, `model User {
  name: String @transform { missingTransformValue }
}`)
	expectError(t, result, "undefined: 'missingTransformValue'")
	for _, diagnostic := range result.Errors {
		if strings.Contains(diagnostic.Message, "@transform result type") {
			t.Fatalf("unknown expression produced a secondary type mismatch: %s", diagnostic.Message)
		}
	}
}

func TestTransformDirectiveSupportsNullableValue(t *testing.T) {
	result := analyze(t, `model User {
  nickname: String? @transform { it.trim() }
}`)
	expectNoErrors(t, result)
}

func TestTransformDirectiveCoverageGuards(t *testing.T) {
	analyzer := New()
	field := &ast.FieldDecl{Directives: []*ast.Directive{{
		Name: "transform",
		Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.Ident{Name: "it"}}}},
	}}}
	analyzer.checkTransformDirective(field, nil)
	if len(analyzer.errors) != 0 {
		t.Fatalf("nil field type guard should not report an error: %v", analyzer.errors)
	}
	if got := typeDisplayName(nil); got != "unknown" {
		t.Fatalf("nil type display = %q", got)
	}
	if got := typeDisplayName(&ResolvedType{Name: "String", IsList: true}); got != "[String]" {
		t.Fatalf("list type display = %q", got)
	}
}

func TestDirectiveBeforeSave(t *testing.T) {
	result := analyze(t, `model User {
  name: String @beforeSave { it }
}`)
	expectNoErrors(t, result)
}

// ========== Complex directive args ==========

func TestDirectiveCrudOnly(t *testing.T) {
	result := analyze(t, `model Config @crud(only: [get, list]) { key: String @id }`)
	expectNoErrors(t, result)
}

func TestDirectiveCrudExcept(t *testing.T) {
	result := analyze(t, `model Log @crud(except: [update, delete]) { id: Int @id action: String }`)
	expectNoErrors(t, result)
}

func TestDirectiveAuthRole(t *testing.T) {
	result := analyze(t, `api admin(): Int @auth(role: "admin")`)
	expectNoErrors(t, result)
}

func TestDirectiveCachePolicy(t *testing.T) {
	result := analyzeCached(t, `api cached(): Int @cache(policy: "preview")`)
	expectNoErrors(t, result)
}

func TestDirectiveRateLimit(t *testing.T) {
	result := analyze(t, `api limited(): Int @rateLimit(max: 100, window: 1m)`)
	expectNoErrors(t, result)
}

func TestDirectiveRateLimitRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{`api limited(): Int @rateLimit(max: 10, window: 1s) @rateLimit(max: 100, window: 1m)`, "duplicate @rateLimit"},
		{`api feed(): Int @stream @native @rateLimit(max: 1, window: 1s) @rateLimit(max: 1, window: 1s)`, "duplicate @rateLimit"},
		{`api limited(): Int @rateLimit(max: 0, window: 1m)`, "positive integer"},
		{`api limited(): Int @rateLimit(max: 100, window: 0s)`, "positive duration"},
		{`api limited(): Int @rateLimit(max: "100", window: 1m)`, "positive integer"},
		{`api limited(): Int @rateLimit(max: 100, window: "1m")`, "positive duration"},
	}
	for _, tt := range tests {
		result := analyze(t, tt.input)
		expectError(t, result, tt.want)
	}
}

func TestPaginateDirectiveAcceptsBoundedDefaultPageSize(t *testing.T) {
	result := analyze(t, `
model User { id: Int }
api browseUsers(status: String?): [User] @paginate(defaultPageSize: 50)
`)
	expectNoErrors(t, result)
}

func TestPaginateDirectiveRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"non-integer default", `api browse(): [Int] @paginate(defaultPageSize: "50")`, "positive integer"},
		{"zero default", `api browse(): [Int] @paginate(defaultPageSize: 0)`, "positive integer"},
		{"oversized default", `api browse(): [Int] @paginate(defaultPageSize: 101)`, "at most 100"},
		{"scalar return", `api browse(): Int @paginate`, "must return a non-nullable list"},
		{"nullable list return", `api browse(): [Int]? @paginate`, "must return a non-nullable list"},
		{"primitive list return", `api browse(): [Int] @paginate`, "must return a model list"},
		{"native API", `model User { id: Int } api browse(): [User] @paginate @native`, "cannot be combined with @native"},
		{"duplicate directive", `api browse(): [Int] @paginate @paginate`, "may only be declared once"},
		{"reserved page", `api browse(page: Int): [Int] @paginate`, "automatically injects 'page'"},
		{"reserved page size", `api browse(pageSize: Int): [Int] @paginate`, "automatically injects 'pageSize'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, tt.input)
			expectError(t, result, tt.want)
		})
	}
}

func TestDirectiveIndexFields(t *testing.T) {
	result := analyze(t, `model User @index(fields: ["name", "email"]) { name: String email: String }`)
	expectNoErrors(t, result)
}

func TestDirectiveDecimalParams(t *testing.T) {
	for _, annotation := range []string{
		"@decimal", "@decimal(10)", "@decimal(10, 0)", "@decimal(10, scale: 2)",
		"@decimal(precision: 10, scale: 2)", "@decimal(scale: -1000, precision: 1)",
		"@decimal(precision: 1000, scale: 1000)", "@decimal(1, 1000)",
	} {
		expectNoErrors(t, analyze(t, "model Product { price: Float "+annotation+" }"))
	}
}

func TestDirectiveDecimalRejectsInvalidParameters(t *testing.T) {
	for _, sample := range []struct{ annotation, want string }{
		{"@decimal(scale: 2)", "@decimal scale requires precision"},
		{"@decimal(0, 2)", "@decimal precision must be an integer between 1 and 1000"},
		{"@decimal(1001)", "@decimal precision must be an integer between 1 and 1000"},
		{"@decimal(2, -1001)", "@decimal scale must be an integer between -1000 and 1000"},
		{"@decimal(2, 1001)", "@decimal scale must be an integer between -1000 and 1000"},
		{"@decimal(2, 1.5)", "@decimal scale must be an integer between -1000 and 1000"},
		{"@decimal(precision: \"10\", scale: 2)", "@decimal precision must be an integer between 1 and 1000"},
		{"@decimal(2, precision: 3)", "duplicate @decimal parameter 'precision'"},
		{"@decimal(precision: 2, places: 1)", "unknown @decimal parameter 'places'"},
		{"@decimal(2, 1, 1)", "@decimal expects at most two parameters"},
	} {
		t.Run(sample.annotation, func(t *testing.T) {
			expectError(t, analyze(t, "model Product { price: Float "+sample.annotation+" }"), sample.want)
		})
	}
}

func TestDecimalDirectiveRejectsMissingArgumentValue(t *testing.T) {
	if _, _, err := ParseDecimalDirectiveArguments([]*ast.NamedArg{{Name: "precision"}}); err == nil {
		t.Fatal("decimal argument without a value was accepted")
	}
}

func TestDirectiveVectorDim(t *testing.T) {
	result := analyze(t, `model Doc { embedding: String @vector(dim: 1536) }`)
	expectNoErrors(t, result)
}

func TestDirectiveDeprecatedWithReason(t *testing.T) {
	result := analyze(t, `model User { old: String @deprecated(reason: "use newField") }`)
	expectNoErrors(t, result)
}

func TestDirectiveDeprecatedOnApi(t *testing.T) {
	result := analyze(t, `api oldEndpoint(): Int @deprecated(reason: "use newEndpoint")`)
	expectNoErrors(t, result)
}

// ========== Directive Registry Completeness ==========

func TestAllBuiltinDirectivesRegistered(t *testing.T) {
	// verify all builtinDirectives are accessible via LookupDirective
	for _, d := range builtinDirectives {
		if LookupDirective(d.Name) == nil {
			t.Errorf("directive @%s not found in registry", d.Name)
		}
	}
}

func TestDirectiveDefMaxArgsDefault(t *testing.T) {
	// @hidden has no Params and MaxArgs=0, meaning 0 args allowed
	d := LookupDirective("hidden")
	if d == nil {
		t.Fatal("expected @hidden")
	}
	if d.MaxArgs != 0 && len(d.Params) != 0 {
		t.Error("@hidden should accept 0 args")
	}
}

func TestDirectiveContextNamesMultiple(t *testing.T) {
	s := contextNames(OnApi | OnFn | OnMiddleware)
	if s != "api, fn, middleware" {
		t.Errorf("expected 'api, fn, middleware', got %q", s)
	}
}

// ========== @scope Validation Tests ==========

func TestScopeDirectiveOnModelType(t *testing.T) {
	// @scope on API returning a model — valid, no errors/warnings
	result := analyze(t, `
model Post {
  id: Int @id
  title: String
  status: String
  scope published = where(status == "PUBLISHED")
  createdAt: DateTime
  scope recent = where(createdAt > now())
}
api listPosts(): [Post] @scope(published, recent)
`)
	expectNoErrors(t, result)
	// should have no warnings about @scope
	for _, w := range result.Warnings {
		if strings.Contains(w.Message, "@scope") {
			t.Errorf("unexpected @scope warning: %s", w.Message)
		}
	}
}

func TestScopeDirectiveOnNonModelType(t *testing.T) {
	// A custom response with no query has no scope target.
	result := analyze(t, `
type MyResult { data: String }
api test(): MyResult @scope(published) { return MyResult { data: "value" } }
`)
	expectError(t, result, "@scope requires a directly scoped query")
}

func TestScopeDirectiveOnEnumType(t *testing.T) {
	// An enum response with no query has no scope target.
	result := analyze(t, `
enum Status { ACTIVE INACTIVE }
api getStatus(): Status @scope(active) { return Status.ACTIVE }
`)
	expectError(t, result, "@scope requires a directly scoped query")
}

func TestScopeDirectiveUnknownScopeName(t *testing.T) {
	// scope name does not exist on the model — error
	result := analyze(t, `
model Post {
  id: Int @id
  title: String
  status: String
  scope published = where(status == "PUBLISHED")
}
api listPosts(): [Post] @scope(published, nonexistent)
`)
	expectError(t, result, "scope 'nonexistent' not found on model 'Post'")
}

func TestScopeDirectiveScopeNameTypo(t *testing.T) {
	// scope name is a typo — error with suggestion
	result := analyze(t, `
model Post {
  id: Int @id
  title: String
  status: String
  scope published = where(status == "PUBLISHED")
}
api listPosts(): [Post] @scope(publised)
`)
	expectError(t, result, "did you mean 'published'")
}

func TestScopeDirectiveOnBuiltinReturnType(t *testing.T) {
	// API returning a built-in type (Int) — not a model, but also not custom/enum
	// Returning a constant Int leaves no query to scope.
	result := analyze(t, `api test(): Int @scope(published) { return 1 }`)
	expectError(t, result, "@scope requires a directly scoped query")
}

func TestScopeDirectiveAllScopesValid(t *testing.T) {
	// all scopes are valid — no errors
	result := analyze(t, `
model AuditablePost {
  id: Int @id
  title: String
  status: String
  userId: Int
  likes: Int
  scope published = where(status == "PUBLISHED")
  scope mine = where(userId == my.id)
  scope hot = where(likes > 100)
}
api listAuditablePosts(): [AuditablePost] @auth @scope(published, mine, hot)
`)
	expectNoErrors(t, result)
}

// ========== hasNamedArg found path ==========

func TestHasNamedArgFound(t *testing.T) {
	args := []*ast.NamedArg{
		{Name: "secret", Value: &ast.Literal{Kind: token.String, Value: "mysecret"}},
		{Name: "stores", Value: &ast.Literal{Kind: token.String, Value: "id"}},
	}
	if !hasNamedArg(args, "secret") {
		t.Error("expected hasNamedArg to return true for 'secret'")
	}
}

func TestHasNamedArgNotFound(t *testing.T) {
	args := []*ast.NamedArg{
		{Name: "stores", Value: &ast.Literal{Kind: token.String, Value: "id"}},
	}
	if hasNamedArg(args, "secret") {
		t.Error("expected hasNamedArg to return false for 'secret'")
	}
}

// ========== checkDirectiveArgs required param provided ==========

func TestDirectiveWithAuthStores(t *testing.T) {
	// @withAuth with stores — should work
	result := analyze(t, `
model User @withAuth(stores: [id, role]) {
  id: Int @id
  role: String
  name: String
  email: String
}
`)
	expectNoErrors(t, result)
}

func TestDirectiveWithAuthDefault(t *testing.T) {
	// @withAuth(stores: ..., default: true) — marks this model as the default auth subject
	result := analyze(t, `
model User @withAuth(stores: [id], default: true) {
  id: Int @id
  name: String
  email: String
}
`)
	expectNoErrors(t, result)
}

func TestDirectiveWithAuthMissingStores(t *testing.T) {
	// @withAuth without stores — should error
	result := analyze(t, `
model User @withAuth {
  name: String
  email: String
}
`)
	expectError(t, result, "requires parameter 'stores'")
}

// ========== Bare inferred APIs ==========

func TestBareAPIValidByField(t *testing.T) {
	// getUserByEmail — email exists on User → no error
	result := analyze(t, `
model User {
  email: String
}
api getUserByEmail
`)
	expectNoErrors(t, result)
}

func TestBareAPIUnknownField(t *testing.T) {
	// getUserByFoo — foo does NOT exist on User → error "unknown field"
	result := analyze(t, `
model User {
  email: String
}
api getUserByFoo
`)
	expectError(t, result, "unknown field 'foo'")
}

func TestBareAPIIncompleteAnd(t *testing.T) {
	// getUserByEmailAnd — trailing And without following field → error "incomplete"
	result := analyze(t, `
model User {
  email: String
}
api getUserByEmailAnd
`)
	expectError(t, result, "is incomplete")
}

func TestBareAPIIncompleteOr(t *testing.T) {
	// getUserByEmailOr — trailing Or without following field → error "incomplete"
	result := analyze(t, `
model User {
  email: String
}
api getUserByEmailOr
`)
	expectError(t, result, "is incomplete")
}

func TestBareAPIIncompleteJustBy(t *testing.T) {
	// getUserBy — nothing after By → error "incomplete"
	result := analyze(t, `
model User {
  email: String
}
api getUserBy
`)
	expectError(t, result, "is incomplete")
}

func TestBareAPINoKnownModel(t *testing.T) {
	// api get — does not start with a valid prefix+ModelName → error "does not reference a known model"
	result := analyze(t, `
model User {
  email: String
}
api getXyz
`)
	expectError(t, result, "does not reference a known model")
}

func TestBareAPIImplicitCreatedAt(t *testing.T) {
	// getUserByCreatedAtBetween — createdAt is implicit → no error
	result := analyze(t, `
model User {
  email: String
}
api getUserByCreatedAtBetween
`)
	expectNoErrors(t, result)
}

func TestBareAPITwoFieldsAndOr(t *testing.T) {
	// getUserByEmailAndName — both email and name exist → no error
	result := analyze(t, `
model User {
  email: String
  name: String
}
api getUserByEmailAndName
`)
	expectNoErrors(t, result)
}

func TestBareAPIListValid(t *testing.T) {
	// listUsers — valid list without By clause → no error
	result := analyze(t, `
model User {
  email: String
}
api listUsers
`)
	expectNoErrors(t, result)
}

func TestBareAPIOperatorSuffixStripped(t *testing.T) {
	// getUserByEmailContaining — operator suffix "Containing" is stripped, email exists → no error
	result := analyze(t, `
model User {
  email: String
}
api getUserByEmailContaining
`)
	expectNoErrors(t, result)
}

func TestBareAPIUnknownActionPrefix(t *testing.T) {
	// fetchUser — "fetch" is not a valid prefix → error about action prefix
	result := analyze(t, `
model User {
  email: String
}
api fetchUser
`)
	expectError(t, result, "must start with get/list/count/exists/delete")
}

func TestBareAPIExpectedByAfterModel(t *testing.T) {
	// getUserNameSuffix — something after model name that is not By/OrderBy
	result := analyze(t, `
model User {
  email: String
}
api getUserNameSuffix
`)
	expectError(t, result, "expected 'By' after model name")
}

func TestBareAPIOrderByValid(t *testing.T) {
	// listUsersOrderByName — OrderBy refers to the declared name field → no error
	result := analyze(t, `
model User {
  name: String
}
api listUsersOrderByName
`)
	expectNoErrors(t, result)
}

func TestBareAPIWithBody(t *testing.T) {
	// API with body defines its own contract → no error
	result := analyze(t, `
model User {
  email: String
}
api getUser(): Int {
  1
}
`)
	expectNoErrors(t, result)
}

func TestBareAPIWithNativeDirective(t *testing.T) {
	// @native API defines its own contract → no error
	result := analyze(t, `
api oauthCallback(): Int @native
`)
	expectNoErrors(t, result)
}

// ========== @upload Directive ==========

func TestDirectiveUploadLookup(t *testing.T) {
	d := LookupDirective("upload")
	if d == nil {
		t.Fatal("expected to find @upload")
	}
	if d.Contexts&OnField == 0 {
		t.Error("@upload should be allowed on field")
	}
	if len(d.TypeConstraint) != 1 || d.TypeConstraint[0] != "String" {
		t.Errorf("@upload type constraint = %v, want [String]", d.TypeConstraint)
	}
	if d.MaxArgs != 3 {
		t.Errorf("@upload maxArgs = %d, want 3", d.MaxArgs)
	}
}

func TestDirectiveUploadOnString(t *testing.T) {
	result := analyze(t, `model User { avatar: String @upload }`)
	expectNoErrors(t, result)
}

func TestDirectiveUploadOnInt(t *testing.T) {
	result := analyze(t, `model User { avatar: Int @upload }`)
	expectError(t, result, "@upload can only be used on String")
}

func TestDirectiveUploadWithParams(t *testing.T) {
	result := analyze(t, `model User { avatar: String @upload(bucket: "avatars", maxSize: "5mb", accept: "image/*") }`)
	expectNoErrors(t, result)
}

func TestDirectiveUploadTooManyArgs(t *testing.T) {
	result := analyze(t, `model User { avatar: String @upload(bucket: "a", maxSize: "5mb", accept: "image/*", extra: "bad") }`)
	expectError(t, result, "at most 3")
}

func TestDirectiveUploadOnModel(t *testing.T) {
	result := analyze(t, `model User @upload { name: String }`)
	expectError(t, result, "@upload cannot be used on model")
}

func TestAuthDirectiveRejectsIgnoredArguments(t *testing.T) {
	for _, args := range []string{`role: 1`, `role: null`, `role: ""`, `role: ["admin"]`, `roles: "admin"`, `own: 1`, `own: ""`, `permission: true`, `42`} {
		t.Run(args, func(t *testing.T) {
			expectError(t, analyze(t, `api restricted(): Int @auth(`+args+`) { return 42 }`), "@auth")
		})
	}
}

func TestAuthPermissionConditionTypes(t *testing.T) {
	for _, condition := range []string{``, `42`, `"admin"`, `null`, `[]`, `missing`, `my.unknown == "admin"`, `my.role + "admin"`} {
		for _, declaration := range []string{
			`api restricted(): Int @auth(permission: { %s }) { return 42 }`,
			`fn restricted(): Int @service @auth(permission: { %s }) { return 42 }`,
			`model User @auth(permission: { %s }) { id: Int @id }`,
		} {
			t.Run(condition+declaration, func(t *testing.T) {
				input := strings.Replace(declaration, "%s", condition, 1)
				result := analyze(t, input)
				if len(result.Errors) == 0 {
					t.Fatal("invalid permission condition accepted")
				}
			})
		}
	}
}

func TestAuthPermissionPreservesTypedConditions(t *testing.T) {
	for _, source := range []string{
		`api restricted(): Int @auth(permission: { my.role == "admin" }) { return 42 }`,
		`fn restricted(): Int @service @auth(permission: { my.role == "admin" }) @native`,
		`model User @auth(permission: { my.role == "admin" }) { id: Int @id }`,
		`enum Role { ADMIN MEMBER }
model User @withAuth(stores: [role]) {
 id: Int @id
 role: Role
}
api restricted(): Int @auth(permission: { my.role == Role.ADMIN }) { return 42 }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestAuthDirectiveRejectsDuplicateConstraints(t *testing.T) {
	for _, source := range []string{
		`api restricted(): Int @auth @auth(role: "admin") { return 42 }`,
		`fn restricted(): Int @service @auth @auth(role: "admin") { return 42 }`,
		`model User @auth @auth(role: "admin") { id: Int @id }`,
		`api restricted(): Int @auth(role: "admin", role: "member") { return 42 }`,
		`api restricted(id: Int): Int @auth(own: "id", own: "other") { return 42 }`,
		`api restricted(): Int @auth(permission: { my.role == "admin" }, permission: { my.role == "member" }) { return 42 }`,
	} {
		t.Run(source, func(t *testing.T) { expectError(t, analyze(t, source), "duplicate @auth") })
	}
	expectNoErrors(t, analyze(t, `api restricted(id: Int): Int @auth(Admin, Moderator, own: "id") { return 42 }`))
}

func TestWithAuthRejectsRepeatedModelDirectives(t *testing.T) {
	const record = `
model Record @noTime {
 id: Int @id
 scope selected = where(id: my.tenant)
}
api countRecords @auth(subject: Account) @scope(selected)
`
	for _, sample := range []struct {
		name, first, second, extra string
		invalid                    bool
	}{
		{"scope claim only in later stores", "[id]", "[tenant]", record, false},
		{"same stores twice", "[id]", "[id]", "", false},
		{"invalid first stores", "[missing]", "[id]", "", true},
		{"invalid later stores", "[id]", "[missing]", "", true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "model Account @noTime @withAuth(stores: " + sample.first + ")\n" +
				" @withAuth(stores: " + sample.second + ") { id: Int @id tenant: Int }\n" + sample.extra
			result := analyze(t, source)
			var duplicates int
			for _, err := range result.Errors {
				if strings.Contains(err.Message, "duplicate @withAuth directive") {
					if err.Pos.Line != 2 {
						t.Fatalf("diagnostic should point at the second directive: %v", err)
					}
					duplicates++
				}
			}
			if duplicates != 1 {
				t.Fatalf("expected one duplicate @withAuth diagnostic, got %v", result.Errors)
			}
			if sample.invalid {
				expectError(t, result, "@withAuth stores references unknown or non-data field 'missing'")
			} else if len(result.Errors) != 1 {
				t.Fatalf("unexpected extra errors: %v", result.Errors)
			}
		})
	}
}

func TestWithAuthKeepsDistinctModelsAndInheritedStores(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model BaseAccount @noTime @withAuth(stores: [id], default: true) {
 id: Int @id
 owner: String
}
model ScopedAccount : BaseAccount @noTime @withAuth(stores: [id, owner]) {
 label: String
}
model Record @noTime {
 id: Int @id
 owner: String
 scope selected = where(owner: my.owner)
}
api countRecords @auth(subject: ScopedAccount) @scope(selected)
api baseAccountId(): Int @auth(subject: BaseAccount) { return my.id }
`))
}

func TestAuthOwnershipRequiresDeclaredIntegerParameter(t *testing.T) {
	for _, source := range []string{
		`api restricted(id: Int): Int @auth(own: "missing") { return 42 }`,
		`api restricted(id: String): Int @auth(own: "id") { return 42 }`,
		`api restricted(id: [Int]): Int @auth(own: id) { return 42 }`,
		`fn restricted(id: Int): Int @service @auth(own: "missing") { return 42 }`,
	} {
		t.Run(source, func(t *testing.T) { expectError(t, analyze(t, source), "@auth own") })
	}
	for _, source := range []string{
		`api restricted(id: Int): Int @auth(own: "id") { return 42 }`,
		`fn restricted(id: Int): Int @service @auth(own: id) { return 42 }`,
		`api restricted(id: Int?): Int @auth(Admin, own: "id") { return 42 }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestBeforeSaveRejectsInvalidStatements(t *testing.T) {
	for _, body := range []string{``, `1`, `it = 1`, `other = it`, `return it`, `val ignored = it`, `null`, `it -= "x"`} {
		t.Run(body, func(t *testing.T) {
			expectError(t, analyze(t, `model User { name: String @beforeSave { `+body+` } }`), "@beforeSave")
		})
	}
	for _, source := range []string{
		`model User { name: String @beforeSave { it = it.trim() it += "!" } }`,
		`model Counter { amount: Int @beforeSave { it += 2 it *= 3 } }`,
		`fn normalize(value: String): String { return value.trim() } model User { name: String @beforeSave { normalize(it) } }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestTransformStringMethodNames(t *testing.T) {
	expectError(t, analyze(t, `model Article { slug: String @transform { it.lower().replace(" ", "-") } }`), "lower")
	expectNoErrors(t, analyze(t, `model Article { slug: String @transform { it.trim().lowercase().replace(" ", "-") } }`))
}

func TestTransformRejectsAmbiguousDeclarations(t *testing.T) {
	for _, declaration := range []string{
		`@transform { it.trim() } @transform { it.uppercase() }`,
		`@transform(true) { it.trim() }`,
		`@transform(mode: "read") { it.trim() }`,
	} {
		t.Run(declaration, func(t *testing.T) {
			expectError(t, analyze(t, `model User { name: String `+declaration+` }`), "@transform")
		})
	}
	for _, source := range []string{
		`type User { name: String @transform { it.trim() } @transform { it.uppercase() } }`,
		`interface User { name: String @transform { it.trim() } @transform { it.uppercase() } }`,
		`model User { id: Int @id } extend User { name: String @transform { it.trim() } @transform { it.uppercase() } }`,
	} {
		expectError(t, analyze(t, source), "duplicate @transform")
	}
	expectNoErrors(t, analyze(t, `model User { name: String @transform { it.trim().uppercase() } }`))
}

func TestTransformUsesResolvedFunctionResult(t *testing.T) {
	if got := typeDisplayName(&ResolvedType{Name: "String", Nullable: true}); got != "String?" {
		t.Fatalf("nullable diagnostic type = %q", got)
	}
	for _, source := range []string{
		`fn normalize(): Int { return 1 } model User { name: String @transform { normalize() } }`,
		`fn normalize(): String? { return null } model User { name: String @transform { normalize() } }`,
	} {
		expectError(t, analyze(t, source), "@transform")
	}
	expectNoErrors(t, analyze(t, `fn normalize(value: String): String { return value.trim() } model User { name: String @transform { normalize(it) } }`))
}

func TestSoftDeleteTimestampType(t *testing.T) {
	for _, field := range []string{"deletedAt: String?", "deletedAt: DateTime", "deletedAt: [DateTime]?"} {
		for _, inherited := range []bool{false, true} {
			source := "model Entry @soft @noTime { " + field + " }"
			if inherited {
				source = "model Base @noTime { " + field + " }\nmodel Entry : Base @soft @noTime {}"
			}
			t.Run(source, func(t *testing.T) {
				result := analyze(t, source)
				expectError(t, result, "soft-delete field 'Entry.deletedAt' must be a persisted DateTime? scalar")
				if len(result.Errors) != 1 || result.Errors[0].Pos.Line != 1 || result.Errors[0].Pos.Col != strings.Index(source, "deletedAt")+1 {
					t.Fatalf("diagnostic did not identify the original field: %+v", result.Errors)
				}
			})
		}
	}
	for _, source := range []string{
		"model Entry @soft @noTime { id: Int }",
		"model Entry @soft @noTime { deletedAt: DateTime? }",
		"model Entry @noTime { deletedAt: String? }",
		"model Base @noTime { deletedAt: DateTime? }\nmodel Entry : Base @soft @noTime {}",
	} {
		t.Run(source, func(t *testing.T) { expectNoErrors(t, analyze(t, source)) })
	}
}

func TestModelAuthOwnershipRequiresStoredIntegerField(t *testing.T) {
	for _, source := range []string{
		`model User @auth(own: "missing") { id: Int @id name: Int }`,
		`model User @auth(own: name) { id: Int @id name: String }`,
		`model User @auth(own: "name") { id: Int @id name: [Int] }`,
	} {
		t.Run(source, func(t *testing.T) { expectError(t, analyze(t, source), "@auth own") })
	}
	for _, source := range []string{
		`model User @auth(own: "name") { id: Int @id name: Int }`,
		`model User @auth(Admin, own: name) { id: Int @id name: Int? }`,
		`model User @auth(own: id) { id: Int @id }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestModelAuthOwnershipRejectsNonStoredField(t *testing.T) {
	for _, field := range []*ast.FieldDecl{
		{Name: "owner"},
		{Name: "owner", Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{}},
	} {
		analyzer := newAnalyzer()
		analyzer.checkModelAuthOwnership(&ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{field}, Directives: []*ast.Directive{{Name: "auth", Args: []*ast.NamedArg{{Name: "own", Value: &ast.Ident{Name: "owner"}}}}}})
		if len(analyzer.errors) != 1 {
			t.Fatal(analyzer.errors)
		}
	}
	if authOwnershipName(&ast.Literal{Kind: token.Int, Value: "1"}) != "" || authOwnershipName(nil) != "" {
		t.Fatal("invalid ownership syntax accepted")
	}
}

func TestDefaultIdentityUsesDeclaredSubject(t *testing.T) {
	primary := `model User @withAuth(stores: [id, label], default: true) { id: String @id label: String }`
	secondary := `model Admin @withAuth(stores: [id, adminFlag]) { id: Int @id adminFlag: Boolean }`
	for _, source := range []string{primary + "\n" + secondary, secondary + "\n" + primary} {
		result := analyze(t, source+"\napi current(): String @auth { return my.id }")
		expectNoErrors(t, result)
		identity := result.Types["Identity"]
		if identity.Fields["id"].Type.Name != "String" {
			t.Fatal("default identity ignored")
		}
		if _, ok := identity.Fields["adminFlag"]; ok {
			t.Fatal("other subject field entered default identity")
		}
	}
}

func TestDefaultIdentityDeclarationErrors(t *testing.T) {
	expectError(t, analyze(t, `model User @withAuth(stores: [id], default: true) { id: Int @id }
model Admin @withAuth(stores: [id], default: true) { id: Int @id }`), "default")
	for _, value := range []string{`"true"`, `1`, `null`} {
		expectError(t, analyze(t, `model User @withAuth(stores: [id], default: `+value+`) { id: Int @id }`), "Boolean")
	}
	expectNoErrors(t, analyze(t, `model User @withAuth(stores: [id], default: false) { id: Int @id }
api current(): Int @auth { return my.id }`))
}

func TestDefaultIdentityAcrossFiles(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		var files []*ast.File
		for _, source := range []string{
			`model User @withAuth(stores: [id], default: true) { id: String @id }`,
			`model Admin @withAuth(stores: [id, flag], default: false) { id: Int @id flag: Boolean }`,
			`api current(): String @auth { return my.id }`,
		} {
			tokens, errors := lexer.New(source, "identity.luxo").Tokenize()
			if len(errors) != 0 {
				t.Fatal(errors)
			}
			file, parseErrors := parser.New(tokens).Parse("identity.luxo")
			if len(parseErrors) != 0 {
				t.Fatal(parseErrors)
			}
			files = append(files, file)
		}
		if reverse {
			files[0], files[1] = files[1], files[0]
		}
		result := Analyze(files)
		expectNoErrors(t, result)
		identity := result.Types["Identity"]
		if identity.Fields["id"].Type.Name != "String" || identity.Fields["flag"] != nil {
			t.Fatal("cross-file default identity is not isolated")
		}
	}
}

func TestWithAuthRejectsAmbiguousArguments(t *testing.T) {
	for _, args := range []string{
		`stores: [id], stores: [name]`,
		`stores: [id], defualt: true`,
		`stores: [id], unknown: false`,
	} {
		t.Run(args, func(t *testing.T) {
			result := analyze(t, `model User @withAuth(`+args+`) { id: Int @id name: String }`)
			expectError(t, result, "@withAuth")
		})
	}
}

func TestDefaultIdentityUsesInheritedFields(t *testing.T) {
	result := analyze(t, `model Base { label: String }
model Admin @withAuth(stores: [label]) { label: Int }
model User : Base @withAuth(stores: [label], default: true) { name: String }
api current(): String @auth { return my.label }`)
	expectNoErrors(t, result)
	if result.Types["Identity"].Fields["label"].Type.Name != "String" {
		t.Fatal("default identity lost inherited field type")
	}
	expectError(t, analyze(t, `model User @withAuth(default: true) { name: String }`), "stores")
}

func TestSingleIdentityInheritedFieldsIgnoreDeclarationOrder(t *testing.T) {
	parent := `model Base { label: String }`
	for _, flag := range []string{"", ", default: false"} {
		child := `model User : Base @withAuth(stores: [label]` + flag + `) { name: String }`
		for _, source := range []string{parent + "\n" + child, child + "\n" + parent} {
			result := analyze(t, source+"\napi current(): String @auth { return my.label }")
			expectNoErrors(t, result)
			if result.Types["Identity"].Fields["label"].Type.Name != "String" {
				t.Fatal("inherited identity type changed")
			}
		}
	}
}

func TestWithAuthStoresShapeMatchesGenerator(t *testing.T) {
	for _, stores := range []string{"id", "null", `"id"`, `["id"]`, `[id, 1]`, `[id, id]`, `[[id]]`} {
		t.Run(stores, func(t *testing.T) {
			result := analyze(t, `model User @withAuth(stores: `+stores+`) { id: Int @id }`)
			expectError(t, result, "stores")
		})
	}
	for _, stores := range []string{"[]", "[id]", "[id, name]"} {
		expectNoErrors(t, analyze(t, `model User @withAuth(stores: `+stores+`) { id: Int @id name: String }`))
	}
}

func TestWithAuthStoresRejectsUnknownFieldsAndMethods(t *testing.T) {
	for _, name := range []string{"missing", "createToken", "refreshToken", "verify"} {
		t.Run(name, func(t *testing.T) {
			expectError(t, analyze(t, `model User @withAuth(stores: [`+name+`]) { id: Int @id }`), "stores")
		})
	}
}

func TestAuthMethodsRejectInheritedFieldCollision(t *testing.T) {
	for _, name := range []string{"createToken", "createRefreshToken", "refreshToken", "verify"} {
		t.Run(name, func(t *testing.T) {
			for _, reverse := range []bool{false, true} {
				var files []*ast.File
				for _, source := range []string{
					"model Base { " + name + ": Int }",
					"model User: Base @withAuth(stores: [id]) { id: Int @id }",
				} {
					tokens, errs := lexer.New(source, "inherited-auth.luxo").Tokenize()
					if len(errs) != 0 {
						t.Fatal(errs)
					}
					file, parseErrors := parser.New(tokens).Parse("inherited-auth.luxo")
					if len(parseErrors) != 0 {
						t.Fatal(parseErrors)
					}
					files = append(files, file)
				}
				if reverse {
					files[0], files[1] = files[1], files[0]
				}
				result := Analyze(files)
				expectError(t, result, "conflicts with @withAuth")
				field := result.Types["User"].LookupField(name)
				if field == nil || field.IsMethod || field.Type.Kind != TypeInt {
					t.Fatal("inherited field replaced by auth method")
				}
			}
		})
	}
}

func TestAuthMethodsRequireReceiverDeclaration(t *testing.T) {
	for _, method := range []string{"createToken()", "createRefreshToken()", `refreshToken("token")`} {
		for _, explicit := range []bool{false, true} {
			t.Run(method+"/explicit="+strconv.FormatBool(explicit), func(t *testing.T) {
				directive := ""
				if explicit {
					directive = " @withAuth(stores: [id])"
				}
				result := analyze(t, `model Base @withAuth(stores: [id]) { id: Int @id }
model Child: Base`+directive+` { label: String }
fn issue(value: Child): String { return value.`+method+` }`)
				if explicit {
					expectNoErrors(t, result)
				} else {
					expectError(t, result, "requires @withAuth on model 'Child'")
				}
			})
		}
	}
}

func TestAuthSubjectBinding(t *testing.T) {
	for _, source := range []string{
		`model User @withAuth(stores: [id]) { id: Int @id }`,
		`model User @withAuth(stores: [id], default: true) { id: Int @id }
model Admin @withAuth(stores: [id]) { id: Int @id }`,
	} {
		result := analyze(t, source+` api current(): Int @auth { return my.id }`)
		expectNoErrors(t, result)
		for _, d := range result.Files[0].APIs[0].Directives {
			if d.Name == "auth" && d.AuthSubject != "User" {
				t.Fatalf("subject=%q", d.AuthSubject)
			}
		}
	}
	expectError(t, analyze(t, `model User @withAuth(stores: [id]) { id: Int @id }
model Admin @withAuth(stores: [id]) { id: Int @id }
api current(): Int @auth { return my.id }`), "ambiguous auth subject")
}

func TestExplicitAuthSubjectScopes(t *testing.T) {
	models := `model User @withAuth(stores: [id, name], default: true) { id: Int @id name: String }
model Admin @withAuth(stores: [id, enabled]) { id: String @id enabled: Boolean }
`
	result := analyze(t, models+`api user(): Int @auth { return my.id }
api admin(): String @auth(subject: Admin, permission: { my.enabled }) { return my.id }
api again(): Int @auth { return my.id }`)
	expectNoErrors(t, result)
	expectError(t, analyze(t, models+`api admin(): String @auth(subject: Admin) { return my.name }`), "name")
	for _, subject := range []string{"Missing", "String", `"Admin"`, "null"} {
		expectError(t, analyze(t, models+`api admin(): Int @auth(subject: `+subject+`) { return 1 }`), "subject")
	}
	expectError(t, analyze(t, models+`api admin(): Int @auth(subject: Admin, subject: User) { return 1 }`), "duplicate")
	expectNoErrors(t, analyze(t, `model User @withAuth(stores: [id]) { id: Int @id }
model Admin @withAuth(stores: [id]) { id: String @id }
api admin(): String @auth(subject: Admin) { return my.id }`))
}

func TestVisibleSubjectBinding(t *testing.T) {
	for _, kind := range []string{"model", "type"} {
		source := `model User @withAuth(stores: [id, role], default: true) { id: Int @id role: String }
model Admin @withAuth(stores: [id, role]) { id: Int @id role: String }
` + kind + ` Record { secret: String? @visible(my.role == "member") }`
		result := analyze(t, source)
		expectNoErrors(t, result)
		var fields []*ast.FieldDecl
		if kind == "model" {
			fields = result.Files[0].Models[2].Fields
		} else {
			fields = result.Files[0].Types[0].Fields
		}
		if fields[0].Directives[0].AuthSubject != "User" {
			t.Fatal("visibility subject missing")
		}
	}
	models := `model User @withAuth(stores: [id]) { id: Int @id }
model Admin @withAuth(stores: [id]) { id: Int @id }
`
	expectError(t, analyze(t, models+`type Record { secret: String? @visible(my.id == 42) }`), "ambiguous auth subject")
	expectNoErrors(t, analyze(t, models+`type Record { secret: String? @visible(true) }`))
}

func TestByDirectiveRejectsDuplicateMappings(t *testing.T) {
	result := analyze(t, `model User @noTime { id: Int @id }
model Post @noTime { id: Int @id authorId: Int userId: Int author: User @by(authorId -> id) @by(userId -> id) }`)
	expectError(t, result, "duplicate @by directive")
}

func TestByDirectiveRejectsEmptyIdentifier(t *testing.T) {
	for _, value := range []ast.Expr{nil, (*ast.Ident)(nil), &ast.Ident{}} {
		analyzer := New()
		analyzer.checkByArguments(&ast.Directive{Name: "by", Args: []*ast.NamedArg{{Value: value}, {Value: &ast.Ident{Name: "id"}}}})
		if len(analyzer.errors) != 1 {
			t.Fatal("invalid field identifier was accepted", analyzer.errors)
		}
	}
}

func TestByDirectiveRequiresModelRelation(t *testing.T) {
	for _, fieldType := range []string{"Int", "String", "JSON", "[Int]", "State", "Detail", "Unknown"} {
		t.Run(fieldType, func(t *testing.T) {
			result := analyze(t, `enum State { OPEN CLOSED }
type Detail { level: Int }
model Post @noTime { id: Int @id value: `+fieldType+` @by(id -> id) }`)
			expectError(t, result, "@by requires a model relation")
		})
	}
}

func TestByDirectiveChecksRelationKeys(t *testing.T) {
	for _, sample := range []struct{ remote, local, args string }{
		{"id: Int @id", "ownerId: Int", "ownerId -> missing"},
		{"id: Int @id", "ownerId: Int", "missing -> id"},
		{"id: Int @id", "ownerId: String", "ownerId -> id"},
		{"id: Int @id", "ownerId: [Int]", "ownerId -> id"},
		{"id: Int @id codes: [Int]", "ownerId: Int", "ownerId -> codes"},
		{"id: Int @id code: Float", "ownerId: Float", "ownerId -> code"},
	} {
		source := "model Target @noTime { " + sample.remote + " }\nmodel Source @noTime { id: Int @id " + sample.local + " target: Target @by(" + sample.args + ") }"
		result := analyze(t, source)
		expectError(t, result, "@by")
	}
	for _, source := range []string{
		`model Target @noTime { key: String @id } model Source @noTime { id: Int @id ownerId: String? target: Target? @by(ownerId -> key) }`,
		`model Target @noTime { id: Int @id sourceId: UUID? } model Source @noTime { key: UUID @id targets: [Target] @by(key -> sourceId) }`,
		`model Base @noTime { key: String @id } model Source : Base { targets: [Target] @by(key -> sourceKey) } model Target @noTime { id: Int @id sourceKey: String }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestRelationKeyValidationSkipsUnresolvedDeclarations(t *testing.T) {
	analyzer := New()
	analyzer.types["Owner"] = &ResolvedType{Name: "Owner", Kind: TypeModel}
	for _, sample := range []struct{ owner, target string }{
		{"Missing", "Int"}, {"Owner", "Missing"}, {"Owner", "Int"},
	} {
		analyzer.validateRelationKeyPair(analyzer.types[sample.owner], analyzer.types[sample.target],
			&ast.FieldDecl{Name: "relation"}, &ast.Directive{Name: "by", Args: []*ast.NamedArg{
				{Value: &ast.Ident{Name: "local"}}, {Value: &ast.Ident{Name: "target"}},
			}})
	}
	if len(analyzer.errors) != 0 {
		t.Fatal("secondary key errors obscured invalid declarations", analyzer.errors)
	}
}

func TestImplicitRelationKeysRejectBrokenMappings(t *testing.T) {
	for _, sample := range []struct{ name, source string }{
		{"missing_list_foreign_key", `model Source @noTime { id: Int @id targets: [Target] } model Target @noTime { id: Int @id }`},
		{"missing_single_foreign_key", `model Source @noTime { id: Int @id target: Target? } model Target @noTime { id: Int @id }`},
		{"belongs_to_type_mismatch", `model Source @noTime { id: Int @id targetId: String target: Target } model Target @noTime { id: Int @id }`},
		{"list_key_type_mismatch", `model Source @noTime { id: Int @id targets: [Target] } model Target @noTime { id: Int @id sourceId: UUID }`},
		{"list_as_local_key", `model Source @noTime { id: Int @id targetId: [Int] target: Target } model Target @noTime { id: Int @id }`},
		{"list_as_remote_key", `model Source @noTime { id: Int @id target: Target? } model Target @noTime { id: Int @id sourceId: [Int] }`},
		{"enum_as_remote_key", `enum State { OPEN } model Source @noTime { id: String @id targets: [Target] } model Target @noTime { id: Int @id sourceId: State }`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expectError(t, analyze(t, sample.source), "relation")
		})
	}
}

func TestImplicitRelationKeysPreserveValidMappings(t *testing.T) {
	for _, source := range []string{
		`model Source @noTime { id: Int @id targets: [Target] target: Target? } model Target @noTime { id: Int @id sourceId: Int? }`,
		`model Source @noTime { id: Int @id targetKey: String? target: Target? } model Target @noTime { key: String @id }`,
		`model Base @noTime { key: String @id } model Source : Base { targets: [Target] } model Target @noTime { id: Int @id sourceKey: String }`,
		`model Base @noTime { key: UUID @id } model Target : Base { name: String } model Source @noTime { id: Int @id targetKey: UUID? target: Target? }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestImplicitRelationKeysReportRoleAlternatives(t *testing.T) {
	result := analyze(t, `model User @noTime { id: Int @id }
model Post @noTime {
  id: Int @id userId: Int authorId: Int? reviewerId: Int
  author: User?
  reviewer: User
}`)
	for _, diagnostic := range []string{"Post.author", "@by(authorId -> id)", "Post.reviewer", "@by(reviewerId -> id)", "@by(userId -> id)"} {
		expectError(t, result, diagnostic)
	}
	if len(result.Errors) != 2 || result.Errors[0].Pos.Line != 4 || result.Errors[1].Pos.Line != 5 {
		t.Fatalf("expected one diagnostic on each ambiguous role: %v", result.Errors)
	}
}

func TestImplicitRelationKeysReportReusedSingleMapping(t *testing.T) {
	for _, sample := range []struct{ fields, target, syntax string }{
		{"userId: Int", "", "@by(userId -> id)"},
		{"", "postId: Int", "@by(id -> postId)"},
	} {
		result := analyze(t, `model User @noTime { id: Int @id `+sample.target+` }
model Post @noTime { id: Int @id `+sample.fields+` author: User? reviewer: User }`)
		for _, diagnostic := range []string{"Post.author", "Post.reviewer", sample.syntax} {
			expectError(t, result, diagnostic)
		}
		if len(result.Errors) != 1 {
			t.Fatalf("expected one diagnostic for a reused mapping: %v", result.Errors)
		}
	}
}

func TestImplicitRelationKeysIgnoreUnusableRoleNames(t *testing.T) {
	for _, alias := range []string{"authorId: String", "authorId: [Int]", ""} {
		result := analyze(t, `model User @noTime { id: Int @id }
model Post @noTime { id: Int @id userId: Int author: User `+alias+` }`)
		expectNoErrors(t, result)
	}
	expectNoErrors(t, analyze(t, `model User @noTime { id: Int @id }
model Item @noTime { id: Int @id postId: Int }
model Post @noTime { id: Int @id userId: Int author: User items: [Item] val authorId: Int get @count(items) }`))
	expectNoErrors(t, analyze(t, `model User @noTime { id: Int @id }
model Post @noTime { id: Int @id userId: Int authorId: Int reviewerId: Int author: User @by(authorId -> id) reviewer: User @by(reviewerId -> id) user: User }`))
	expectNoErrors(t, analyze(t, `model User @noTime { id: Int @id postId: Int }
model Post @noTime { id: Int @id authorId: Int author: User? readers: [User] }`))
}

func TestImplicitRelationKeysReportInheritedRolesAcrossModules(t *testing.T) {
	people := parseFileWithName(t, `model Account @noTime { key: UUID @id }
model User : Account @noTime { name: String }`, "origin/people/model.luxo")
	posts := parseFileWithName(t, `extend User { key: UUID }
model PostBase @noTime { id: Int @id userKey: UUID authorKey: UUID }
model Post : PostBase @noTime { author: User }`, "origin/posts/model.luxo")
	result := analyzeModules(t, []*ast.File{people, posts})
	expectError(t, result, "@by(userKey -> key)")
	expectError(t, result, "@by(authorKey -> key)")
	if len(result.Errors) != 1 || result.Errors[0].Pos.File != posts.Name {
		t.Fatalf("expected the ambiguity at the relation declaration: %v", result.Errors)
	}
}

func TestImplicitRelationKeysReportLongAndUnicodeRoleNames(t *testing.T) {
	role := strings.Repeat("r", 64)
	source := `model KUser @noTime { id: Int @id }
model Post @noTime { id: Int @id kUserId: Int ` + role + `: KUser KEY }`
	result := analyze(t, strings.Replace(source, "KEY", role+"Id: Int", 1))
	expectError(t, result, "@by(kUserId -> id)")
	expectError(t, result, "@by("+role+"Id -> id)")
	expectNoErrors(t, analyze(t, strings.Replace(source, "KEY", "", 1)))
}

func TestImplicitRelationKeysReportReusedTargetInWideModel(t *testing.T) {
	var targets, source strings.Builder
	source.WriteString("model Post @noTime { id: Int @id ")
	for i := range 10 {
		name := "Item" + strconv.Itoa(i)
		targets.WriteString("model " + name + " @noTime { id: Int @id postId: Int }\n")
		source.WriteString("item" + strconv.Itoa(i) + ": " + name + " ")
	}
	source.WriteString("duplicate: Item8 }")
	result := analyze(t, targets.String()+source.String())
	expectError(t, result, "Post.item8")
	expectError(t, result, "Post.duplicate")
	if len(result.Errors) != 1 {
		t.Fatalf("expected only the duplicate target to be reported: %v", result.Errors)
	}
}

func TestIndexUsesPersistedColumns(t *testing.T) {
	const model = " { id: Int @id userName: String tags: [String] }"
	expectNoErrors(t, analyze(t, "model Item @index(fields: [userName, id])"+model))
	expectNoErrors(t, analyze(t, "model Base @noTime {id: Int @id} model Item : Base @index(fields: [id, userName]) {userName: String}"))
	for _, sample := range []struct{ source, want string }{
		{"model Item @index" + model, "non-empty"},
		{"model Item @index(fields: userName)" + model, "non-empty"},
		{"model Item @index(fields: [])" + model, "non-empty"},
		{"model Item @index(fields: [userName, 1])" + model, "field name"},
		{"model Item @index(fields: [userName, something])" + model, "requires a persisted column"},
		{"model Item @index(fields: [userName, \"userName\"])" + model, "duplicate"},
		{"model Item {id: Int @id name: String @index(fields: [id])}", "on a model"},
		{"model Item @index(fields: [total]) {id: Int @id children: [Child] val total: Int get @count(children)} model Child {id: Int @id itemId: Int}", "requires a persisted column"},
	} {
		t.Run(sample.source, func(t *testing.T) { expectError(t, analyze(t, sample.source), sample.want) })
	}
}
