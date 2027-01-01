package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestBodyParameterTypesStayLocalToTheAnalyzer(t *testing.T) {
	a := New()
	other := New()
	bind := func(owner *Analyzer, ref *ast.TypeRef) *ResolvedType {
		scope := owner.callableScope([]*ast.ParamDecl{{Name: "x", Type: ref}}, token.Position{})
		return scope.LookupLocal("x").Type
	}
	for _, name := range []string{"Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes", "JSON"} {
		ref := &ast.TypeRef{Name: name}
		value := bind(a, ref)
		if value == nil || value != a.types[name] || value == bind(other, ref) {
			t.Errorf("%s: plain parameter should use this analyzer's builtin", name)
		}
		if a.resolveTypeRef(ref, token.Position{}) == value {
			t.Errorf("%s: declaration lost ownership of its type", name)
		}
	}
	for _, ref := range []*ast.TypeRef{
		{Name: "Int", Nullable: true}, {Name: "Int", IsList: true},
		{Name: "Page", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
		{Tuple: []*ast.TypeRef{{Name: "Int"}, {Name: "String"}}},
	} {
		value := bind(a, ref)
		if value == a.types[ref.Name] || value.Nullable != ref.Nullable || value.IsList != ref.IsList ||
			len(value.TypeArgs) != len(ref.TypeArgs) || len(value.Tuple) != len(ref.Tuple) {
			t.Errorf("lost parameter shape for %+v", ref)
		}
		for _, types := range [][]*ResolvedType{value.TypeArgs, value.Tuple} {
			for _, nested := range types {
				if nested == a.types[nested.Name] {
					t.Errorf("nested %s must keep independent type metadata", nested.Name)
				}
			}
		}
	}
	if len(a.errors) != 0 || len(other.errors) != 0 {
		t.Errorf("unexpected diagnostics: %v %v", a.errors, other.errors)
	}
}

func TestParameterResolutionSingleFieldsKeepOwnedTypes(t *testing.T) {
	for _, sample := range []struct {
		name, declaration string
		kind              TypeKind
		nullable, list    bool
		hasDefault        bool
	}{
		{"integer", "Int = 7", TypeInt, false, false, true},
		{"nullable", "Int? = null", TypeInt, true, false, true},
		{"list", "[Int]", TypeInt, false, true, false},
		{"json", "JSON", TypeJSON, false, false, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, "sealed Payload { First(value: "+sample.declaration+") Second(value: "+sample.declaration+") }")
			expectNoErrors(t, result)
			variants := result.Types["Payload"].Variants
			first, second := variants[0].Fields[0], variants[1].Fields[0]
			for _, field := range []*FieldInfo{first, second} {
				if field.Type.Kind != sample.kind || field.Type.Nullable != sample.nullable ||
					field.Nullable != sample.nullable || field.Type.IsList != sample.list || field.HasDefault != sample.hasDefault {
					t.Fatalf("single parameter lost type/default metadata: %+v / %+v", field, field.Type)
				}
			}
			builtin := result.Types[first.Type.Name]
			if first.Type == second.Type || first.Type == builtin || second.Type == builtin {
				t.Fatal("independent parameter references reused a resolved type object")
			}
			first.Type.Nullable = !sample.nullable
			if second.Type.Nullable != sample.nullable || builtin.Nullable {
				t.Fatal("one parameter annotation changed another parameter or the builtin catalog")
			}
		})
	}
}

func TestParameterResolutionArityAndDefaults(t *testing.T) {
	for _, source := range []string{
		`fn empty(): Int { return 42 }`,
		`fn identity(value: Int = 7): Int { return value } api read(): Int { return identity() }`,
		`fn combine(left: Int, right: Int): Int { return left + right }`,
		`error Rejected(value: JSON) { code: 422 message: "error.rejected" }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
	expectError(t, analyze(t, `fn invalid(value: Int = "wrong"): Int { return value }`),
		"default value for parameter 'value' expects 'Int', got 'String'")
}

func TestParameterResolutionDuplicateDiagnosticOrder(t *testing.T) {
	result := analyze(t, `error Rejected(value: Int, value: JSON) { code: 422 message: "error.rejected" }`)
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "duplicate parameter 'value'") {
		t.Fatalf("two parameters lost duplicate validation: %v", result.Errors)
	}
	result = analyze(t, `error Rejected(value: Int = "wrong", value: JSON) { code: 422 message: "error.rejected" }`)
	if len(result.Errors) != 2 || !strings.Contains(result.Errors[0].Message, "expects 'Int', got 'String'") ||
		!strings.Contains(result.Errors[1].Message, "duplicate parameter 'value'") {
		t.Fatalf("type/default and duplicate diagnostics changed order: %v", result.Errors)
	}
}

func TestGenericExpressionMetadata(t *testing.T) {
	analyzer := newAnalyzer()
	expr := &ast.Ident{Name: "channel"}
	typ := &ResolvedType{Kind: TypeGeneric, Name: "Channel", TypeArgs: []*ResolvedType{{Kind: TypeInt, Name: "Int", Nullable: true}}}
	analyzer.setExprResolvedType(expr, typ)
	if analyzer.resolvedExprType(expr) != typ {
		t.Fatal("generic arguments were lost")
	}
	analyzer.setExprResolvedType(expr, analyzer.types["Int"])
	if len(analyzer.genericExprTypes) != 0 || analyzer.resolvedExprType(expr) != analyzer.types["Int"] {
		t.Fatal("stale generic metadata survived a replacement")
	}
}

func TestGenericMetadataExcludesTransientResultABI(t *testing.T) {
	result := analyze(t, `fn next(value: Int): Result<Int> @native
api probe(value: Int): Int { return next(value)? }`)
	expectNoErrors(t, result)
	if len(result.GenericExprTypes) != 0 {
		t.Fatal("transient error ABI must not allocate a generic value catalog")
	}
}

func TestResolvedTypeRefOwnsNestedMetadata(t *testing.T) {
	var missing *ResolvedType
	if missing.TypeRef() != nil {
		t.Fatal("nil type must remain nil")
	}
	typ := &ResolvedType{Name: "Channel", Nullable: true, IsList: true,
		TypeArgs: []*ResolvedType{{Name: "Int", Nullable: true}}, Tuple: []*ResolvedType{{Name: "String"}}}
	ref := typ.TypeRef()
	if ref.Name != "Channel" || !ref.Nullable || !ref.IsList || ref.TypeArgs[0].Name != "Int" || !ref.TypeArgs[0].Nullable || ref.Tuple[0].Name != "String" {
		t.Fatalf("incomplete type: %+v", ref)
	}
	ref.TypeArgs[0].Name, ref.Tuple[0].Name = "Float", "Int"
	if typ.TypeArgs[0].Name != "Int" || typ.Tuple[0].Name != "String" {
		t.Fatal("type copy aliases nested metadata")
	}
}

func TestErrorConstructorArgumentValidation(t *testing.T) {
	for _, arguments := range []string{
		`first: "wrong", second: 2`, `first: 1`, `unknown: 1, second: 2`,
		`first: 1, first: 2, second: 3`, `1, 2, 3`, `first: null, second: 2`,
	} {
		t.Run(arguments, func(t *testing.T) {
			result := analyze(t, `error Rejected(first: Int, second: Int) { code: 422 message: "rejected" }
fn run(): Int { throw Rejected(`+arguments+`) }`)
			if len(result.Errors) == 0 {
				t.Fatal("invalid error arguments accepted")
			}
		})
	}
}

func TestBareErrorConstructorRequiresArguments(t *testing.T) {
	for _, body := range []string{`throw Rejected`, `true ?: throw Rejected return 1`, `return 1 ?: throw Rejected`} {
		result := analyze(t, `error Rejected(detail: String) { code: 422 message: "rejected" }
fn run(): Int { `+body+` }`)
		if len(result.Errors) == 0 {
			t.Errorf("missing constructor argument accepted: %s", body)
		}
	}
}

func TestFunctionParameterRejectsLambdaValue(t *testing.T) {
	for _, signature := range []string{
		`fn take(value: Int): Int { return value }`,
		`fn take(value: Int?): Int { return 1 }`,
		`fn take(value: [Int]): Int { return 1 }`,
		`fn take(value: Int): Int @native`,
	} {
		t.Run(signature, func(t *testing.T) {
			result := analyze(t, signature+"\nfn run(): Int { return take { value -> 1 } }")
			expectError(t, result, "lambda cannot be passed")
		})
	}
}

func TestInferredModelLookupUsesSharedPluralNames(t *testing.T) {
	for name, plural := range map[string]string{
		"TimeEntry": "TimeEntries", "Address": "Addresses", "Box": "Boxes", "Quiz": "Quizes", "Gateway": "Gateways",
	} {
		analyzer := newAnalyzer()
		model := &ResolvedType{Kind: TypeModel, Name: name}
		analyzer.types[name] = model
		matched, resolved := analyzer.findModelInName(plural + "ById")
		if matched != plural || resolved != model {
			t.Errorf("%s: matched %q, resolved %v", plural, matched, resolved)
		}
	}
}

func TestAnalyzerBodyEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	if got := analyzer.symbolReturnType("missing"); got != nil {
		t.Fatalf("missing symbol return type = %#v", got)
	}

	analyzer.checkCallableBody(&ast.Block{}, analyzer.scope.Child(), analyzer.types["Int"])
	streamAPI := &ast.ApiDecl{
		Directives: []*ast.Directive{{Name: "stream"}},
		Body:       &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{}}},
	}
	analyzer.validateStreamMatcherResult(streamAPI)
	streamAPI.Body.Stmts[0] = &ast.ExprStmt{}
	analyzer.validateStreamMatcherResult(streamAPI)
	analyzer.checkValStmt(&ast.ValStmt{
		Name:  "count",
		Type:  &ast.TypeRef{Name: "Int"},
		Value: &ast.Literal{Kind: token.String, Value: "wrong"},
	}, analyzer.scope.Child())
	if len(analyzer.errors) < 2 {
		t.Fatalf("body validation errors = %v", analyzer.errors)
	}
}

func TestAnalyzerModuleVisibilityEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	analyzer.moduleMap = FileModuleMap{"empty.luxo": {Name: ""}}
	analyzer.files = []*ast.File{{Name: "missing.luxo", Extends: []*ast.ExtendDecl{{Name: "Remote"}}}}
	if module := analyzer.fileModule("unknown.luxo"); module != "" {
		t.Fatalf("unknown file module = %q", module)
	}
	analyzer.collectExtendVisibility(localExtensions{})
	analyzer.checkModuleVisibility()

	file := &ast.File{
		Interfaces: []*ast.InterfaceDecl{{Fields: []*ast.FieldDecl{{Type: &ast.TypeRef{Name: "Int"}}}}},
		Types:      []*ast.TypeDecl{{Fields: []*ast.FieldDecl{{Type: &ast.TypeRef{Name: "String"}}}}},
		Sealeds: []*ast.SealedDecl{{Variants: []*ast.SealedVariant{{Fields: []*ast.ParamDecl{
			{Type: &ast.TypeRef{Name: "Boolean"}},
		}}}}},
	}
	module := &ModuleInfo{Name: "client"}
	analyzer.checkFileTypeRefs(file, module)
	analyzer.checkTypeRefVisibility(nil, module, token.Position{})
	analyzer.checkTypeRefVisibility(&ast.TypeRef{
		Name:     "Page",
		TypeArgs: []*ast.TypeRef{{Name: "Int"}},
		Tuple:    []*ast.TypeRef{{Name: "String"}},
	}, module, token.Position{})
	analyzer.checkNameVisibility("", module, token.Position{})
	analyzer.checkNameVisibility("Unknown", module, token.Position{})

	analyzer.typeOwners.register("Shared", "common")
	analyzer.moduleMap["common.luxo"] = &ModuleInfo{Name: "common", IsCommon: true}
	analyzer.checkNameVisibility("Shared", module, token.Position{})
	analyzer.typeOwners.register("Remote", "remote")
	analyzer.checkNameVisibility("Remote", &ModuleInfo{Name: "common", IsCommon: true}, token.Position{})
	if len(analyzer.errors) != 0 {
		t.Fatalf("visibility edge cases produced errors: %v", analyzer.errors)
	}
}

func TestAnalyzerCollectionExpressionEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	scope := analyzer.scope.Child()
	listType := analyzer.checkListExpr(&ast.ListExpr{Items: []ast.Expr{
		&ast.AsyncExpr{Body: &ast.Block{}},
		&ast.Literal{Kind: token.Null, Value: "null"},
	}}, scope)
	if listType == nil || !listType.IsList || listType.Kind != TypeUnknown {
		t.Fatalf("unresolved list type = %#v", listType)
	}
	analyzer.setExprResolvedType(nil, analyzer.types["Int"])
	analyzer.setExprResolvedType(&ast.Literal{}, nil)

	untyped := &ast.Literal{Kind: token.Int, Value: "1"}
	intValue := &ast.Literal{Kind: token.Int, Value: "1"}
	intValue.SetTypeTag("Int")
	stringValue := &ast.Literal{Kind: token.String, Value: "text"}
	stringValue.SetTypeTag("String")
	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.YieldExpr{Value: untyped}},
		&ast.ExprStmt{Expr: &ast.YieldExpr{Value: intValue}},
		&ast.ExprStmt{Expr: &ast.YieldExpr{Value: stringValue}},
	}}
	if result := analyzer.inferForExprType(body, true); result == nil || result.Name != "Int" || !result.Nullable {
		t.Fatalf("for expression type = %#v", result)
	}
	onlyUntypedYield := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.YieldExpr{Value: &ast.Literal{Kind: token.Int, Value: "1"}}},
	}}
	if result := analyzer.inferForExprType(onlyUntypedYield, true); result != nil {
		t.Fatalf("untyped yield result = %#v", result)
	}
	if len(analyzer.errors) < 2 {
		t.Fatalf("collection expression errors = %v", analyzer.errors)
	}
}

func TestAnalyzerLoadExpressionEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	scope := analyzer.scope.Child()
	analyzer.checkRangeExpr(&ast.RangeExpr{
		Start: &ast.Literal{Kind: token.String, Value: "start"},
		End:   &ast.Literal{Kind: token.String, Value: "end"},
	}, scope)
	analyzer.moduleMap = FileModuleMap{"client.luxo": {Name: "client"}}
	analyzer.currentFile = &ast.File{Name: "client.luxo"}
	analyzer.checkExtendFieldVisibility(&ast.MemberExpr{Field: "name"}, &ResolvedType{Kind: TypeModel, Name: "Unknown"})
	analyzer.collectAmbiguousIdents(nil, scope, scope)

	userType := &ResolvedType{Kind: TypeModel, Name: "User", Fields: map[string]*FieldInfo{}}
	analyzer.types["User"] = userType
	call := func(args ...*ast.NamedArg) *ast.CallExpr {
		return &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"}, Args: args}
	}
	intValue := &ast.Literal{Kind: token.Int, Value: "1"}
	intValue.SetTypeTag("Int")
	if got := analyzer.inferCRUDReturnType(&ast.CallExpr{Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "User"}}}}, "unknown"); got != userType {
		t.Fatalf("unknown CRUD fallback = %#v", got)
	}
	analyzer.checkLoadArguments(&ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Missing"}, Field: "load"}}, analyzer.types["Missing"], nil)
	analyzer.checkLoadArguments(call(), userType, nil)
	analyzer.checkLoadArguments(call(
		&ast.NamedArg{Value: &ast.Literal{Kind: token.Int, Value: "1"}},
		&ast.NamedArg{Value: &ast.Literal{Kind: token.Int, Value: "2"}},
	), userType, []*ResolvedType{analyzer.types["Int"], analyzer.types["Int"]})
	analyzer.checkPrimaryKeyLoadArguments(call(&ast.NamedArg{Value: intValue}), userType, []*ResolvedType{analyzer.types["Int"]})
	userType.Fields["id"] = &FieldInfo{Name: "id", Type: analyzer.types["Int"], Directives: []string{"id"}}
	count := len(analyzer.errors)
	analyzer.checkPrimaryKeyLoadArguments(call(&ast.NamedArg{Value: intValue}), userType, []*ResolvedType{nil})
	if len(analyzer.errors) != count {
		t.Fatal("unknown argument added a duplicate key diagnostic")
	}
	analyzer.typeOwners.register("User", "owner")
	if analyzer.isLoadFieldVisible("User", "email") {
		t.Fatal("undeclared cross-module load field is visible")
	}
	analyzer.moduleMap = FileModuleMap{}
	if !analyzer.isLoadFieldVisible("User", "email") {
		t.Fatal("load field should remain visible when the current file has no module metadata")
	}

	analyzer.typeOwners = newTypeOwnership()
	receiver := &ast.Ident{Name: "User"}
	analyzer.setExprResolvedType(receiver, userType)
	find := &ast.CallExpr{Func: &ast.MemberExpr{Object: receiver, Field: "find"}}
	analyzer.checkCrossModuleCRUD(find, analyzer.scope)
	analyzer.typeOwners.register("User", "owner")
	analyzer.moduleMap = FileModuleMap{}
	analyzer.checkCrossModuleCRUD(find, analyzer.scope)
	if len(analyzer.errors) < 4 {
		t.Fatalf("expression edge-case errors = %v", analyzer.errors)
	}
}

func TestAnalyzerDeclarationTypeValidationEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	analyzer.resolveEventTypes(&ast.File{Events: []*ast.EventDecl{{Name: "Changed", Params: []*ast.ParamDecl{
		{Name: "unknown", Type: &ast.TypeRef{Name: "Missing"}},
		{Name: "items", Type: &ast.TypeRef{Name: "Int", IsList: true, Nullable: true}},
	}}}})
	analyzer.validatePrimaryKeyFields(&ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "first", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
		{Name: "second", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
	}})
	if len(analyzer.errors) < 3 {
		t.Fatalf("declaration type errors = %v", analyzer.errors)
	}
}

func TestComputedValidationDoesNotIndexPlainModels(t *testing.T) {
	file := &ast.File{Name: "plain.luxo"}
	for model := 'A'; model <= 'Z'; model++ {
		file.Models = append(file.Models, &ast.ModelDecl{Name: string(model), Fields: []*ast.FieldDecl{{Name: "id"}}})
	}
	analyzer := New()
	files := []*ast.File{file}
	allocations := testing.AllocsPerRun(20, func() { analyzer.validateComputedFields(files) })
	if allocations != 0 {
		t.Fatalf("validating models without computed fields allocated %.0f objects", allocations)
	}
}

func TestAnalyzerComputedTypeValidationEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	computed := func(name string, body *ast.Block, directives ...*ast.Directive) *ast.FieldDecl {
		return &ast.FieldDecl{Name: name, Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{Body: body, Directives: directives}}
	}
	count := &ast.Directive{Name: "count", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "posts"}}}}
	sumLabel := &ast.Directive{Name: "sum", Args: []*ast.NamedArg{{Value: &ast.MemberExpr{Object: &ast.Ident{Name: "posts"}, Field: "label"}}}}
	user := &ast.ModelDecl{Name: "User"}
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "label", Type: &ast.TypeRef{Name: "String"}},
	}}
	relation := &ast.FieldDecl{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}}
	user.Fields = []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}, relation}
	models := map[string]*ast.ModelDecl{"User": user, "Post": post}
	modules := map[string]string{"User": "user", "Post": "user"}
	analyzer.validateComputedField(user, computed("duplicate", nil, count, sumLabel), models, modules)
	analyzer.validateComputedField(user, computed("withBody", &ast.Block{}, count), models, modules)
	analyzer.validateComputedField(user, computed("badNumeric", nil, sumLabel), models, modules)

	userWithoutKey := &ast.ModelDecl{Name: "NoKey", Fields: []*ast.FieldDecl{relation}}
	if analyzer.validateComputedRelationKeys(userWithoutKey, relation, post) {
		t.Fatal("computed relation without a local primary key was accepted")
	}
	local, remote := computedRelationKeyNames(user, &ast.FieldDecl{Directives: []*ast.Directive{{Name: "other"}}})
	if local != "id" || remote != "userId" {
		t.Fatalf("default computed keys = %q, %q", local, remote)
	}
	if len(analyzer.errors) < 4 {
		t.Fatalf("computed type errors = %v", analyzer.errors)
	}
}

func TestAnalyzerStreamAndInferredTypeValidationEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	stream := &ast.Directive{Name: "stream"}
	analyzer.validateStreamAPI(&ast.ApiDecl{ReturnType: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{stream, stream}})
	event := &ast.EventDecl{Name: "Changed"}
	analyzer.validateGeneratedStreamMatcher(&ast.ApiDecl{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{}}}}, event)
	reported := make(map[string]bool)
	apiParams := map[string]*ast.ParamDecl{"state": {Name: "state", Type: &ast.TypeRef{Name: "Status"}}}
	eventParams := map[string]*ast.ParamDecl{"payload": {Name: "payload", Type: &ast.TypeRef{Name: "JSON"}}}
	analyzer.types["Status"] = &ResolvedType{Kind: TypeEnum, Name: "Status"}
	matcherExprs := []ast.Expr{
		&ast.Literal{Kind: token.True, Value: "true"},
		&ast.UnaryExpr{Op: "!", Value: &ast.Literal{Kind: token.True, Value: "true"}},
		&ast.BinaryExpr{Op: "in"},
		&ast.MemberExpr{Object: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "nested"}, Field: "value"},
		&ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "id"},
		&ast.MemberExpr{Object: &ast.Ident{Name: "Status"}, Field: "ACTIVE"},
		&ast.MemberExpr{Object: &ast.Ident{Name: "object"}, Field: "field"},
		&ast.CallExpr{Func: &ast.Ident{Name: "unsupported"}},
	}
	for _, expression := range matcherExprs {
		analyzer.validateStreamMatcherExpr(expression, eventParams, apiParams, reported)
	}
	analyzer.validateStreamMatcherType(token.Position{}, "event field", "payload", eventParams["payload"].Type, reported)
	analyzer.validateStreamMatcherType(token.Position{}, "event field", "payload", eventParams["payload"].Type, reported)
	analyzer.validateStreamMatcherType(token.Position{}, "parameter", "state", apiParams["state"].Type, reported)

	if got := stripTopFirstPrefix("Top123Users"); got != "Users" {
		t.Fatalf("Top prefix = %q", got)
	}
	if got := stripTopFirstPrefix("First45Users"); got != "Users" {
		t.Fatalf("First prefix = %q", got)
	}
	analyzer.validateFunctionResult(&ast.FnDecl{
		ReturnType: &ast.TypeRef{Name: "Result", IsList: true},
		Directives: []*ast.Directive{{Name: "native"}},
	})
	if len(analyzer.errors) < 7 {
		t.Fatalf("type validation errors = %v", analyzer.errors)
	}
}

func TestAnalyzerFederationValidationEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	analyzer.moduleMap = FileModuleMap{
		"client.luxo": {Name: "client"},
		"empty.luxo":  {Name: ""},
	}
	analyzer.files = []*ast.File{
		{Name: "client.luxo", Extends: []*ast.ExtendDecl{{Name: "Missing"}}},
		{Name: "empty.luxo", Extends: []*ast.ExtendDecl{{Name: "Known"}}},
	}
	analyzer.types["Known"] = &ResolvedType{Kind: TypeModel, Name: "Known"}
	analyzer.validateFederationExtendFields(nil)
	analyzer.validateFederationExtendField("client", "Known", analyzer.types["Known"], &ast.FieldDecl{})

	related := &ResolvedType{Kind: TypeModel, Name: "Related", Fields: map[string]*FieldInfo{}}
	analyzer.types["Related"] = related
	analyzer.typeOwners.register("Related", "remote")
	analyzer.validateFederationExtendField("client", "Known", analyzer.types["Known"], &ast.FieldDecl{
		Name: "related",
		Type: &ast.TypeRef{Name: "Related"},
	})

	owner := &ResolvedType{Kind: TypeModel, Name: "Known", Fields: map[string]*FieldInfo{
		"id": {Name: "id", Type: analyzer.types["Int"], Directives: []string{"id"}},
	}}
	analyzer.validateFederationForeignKey("Known", owner, related, &ast.FieldDecl{
		Name: "related",
		Directives: []*ast.Directive{{Name: "by", Args: []*ast.NamedArg{
			{Value: &ast.Ident{Name: "otherId"}},
			{Value: &ast.Ident{Name: "knownId"}},
		}}},
	})
	if len(analyzer.errors) < 2 {
		t.Fatalf("federation validation errors = %v", analyzer.errors)
	}
}

func TestAnalyzerValidationAndDirectiveEdgeCases(t *testing.T) {
	analyzer := newAnalyzer()
	analyzer.files = []*ast.File{}
	scope := analyzer.scope.Child()
	analyzer.injectStreamIt(&ast.ApiDecl{Directives: []*ast.Directive{{
		Name: "stream",
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "MissingEvent"}}},
	}}}, scope, &ast.File{})

	modelType := &ResolvedType{Kind: TypeModel, Name: "User", Fields: map[string]*FieldInfo{}}
	analyzer.injectWithAuthMethods(modelType)
	analyzer.injectStoredIdentityFields(modelType, []*ast.Directive{{
		Name: "withAuth",
		Args: []*ast.NamedArg{{Name: "stores", Value: &ast.ListExpr{Items: []ast.Expr{
			&ast.Literal{Kind: token.String, Value: "not-an-identifier"},
		}}}},
	}})
	if path := analyzer.buildCyclePath("start", "end", map[string]string{}); path != "start → end → start" {
		t.Fatalf("broken-parent cycle path = %q", path)
	}

	positional := &ast.NamedArg{Value: &ast.Literal{Kind: token.Int, Value: "1"}}
	if got := findDirectiveArg([]*ast.NamedArg{positional}, "value", 0); got != positional {
		t.Fatalf("positional directive argument = %#v", got)
	}
	if got := findDirectiveArg(nil, "missing", 0); got != nil {
		t.Fatalf("missing directive argument = %#v", got)
	}
	if literal, ok := directiveLiteral(nil); ok || literal != nil {
		t.Fatalf("nil directive literal = %#v, %v", literal, ok)
	}
}

// ========== Binary Op Type Check Tests ==========

func TestBinaryOpTypeCheck(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val x = 42 + "hello"
  x
}
`)
	expectError(t, result, "requires numeric types")
}

func TestBinaryOpFloat(t *testing.T) {
	result := analyze(t, `
api test(): Float {
  val x = 42 + 3.14
  x
}
`)
	expectNoErrors(t, result)
	// The result type should be Float when mixing Int and Float
}

func TestNotOperatorOnNonBool(t *testing.T) {
	result := analyze(t, `
api test(): Boolean {
  val x = !42
  x
}
`)
	expectError(t, result, "requires non-null Boolean")
}

func TestOrderingRejectsNullableOperands(t *testing.T) {
	for _, expression := range []string{"left < right", "right >= left", "right > null", "null <= right"} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, `fn compare(left: DateTime?, right: DateTime): Boolean { return `+expression+` }`)
			expectError(t, result, "non-null")
		})
	}
}

func TestWhenRejectsInvalidConditions(t *testing.T) {
	for _, expression := range []string{
		`when { 1 -> 1 else -> 0 }`, `when { "yes" -> 1 else -> 0 }`,
		`when { null -> 1 else -> 0 }`, `when { [true] -> 1 else -> 0 }`,
		`when { nullable -> 1 else -> 0 }`, `when number { "wrong" -> 1 else -> 0 }`,
		`when state { Other.OPEN -> 1 else -> 0 }`, `when state { "OPEN" -> 1 else -> 0 }`,
		`when number { [1] -> 1 else -> 0 }`, `when true { 1 -> 1 else -> 0 }`,
	} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, `enum State { OPEN } enum Other { OPEN }
fn probe(nullable: Boolean?, number: Int, state: State): Int { return `+expression+` }`)
			if len(result.Errors) == 0 {
				t.Fatal("invalid when condition accepted")
			}
		})
	}
}

func TestComparisonsRejectIncompatibleOperands(t *testing.T) {
	for _, types := range [][2]string{{"String", "Boolean"}, {"Int", "String"}, {"UUID", "String"}, {"DateTime", "String"}, {"First", "Second"}, {"[Int]", "Int"}, {"Int", "[Int]"}} {
		for _, operator := range []string{"==", "!=", "<", ">"} {
			source := "enum First { OPEN } enum Second { OPEN }\nfn compare(left: " + types[0] + ", right: " + types[1] + "): Boolean { return left " + operator + " right }"
			t.Run(types[0]+operator+types[1], func(t *testing.T) {
				if result := analyze(t, source); len(result.Errors) == 0 {
					t.Fatal("incompatible comparison accepted")
				}
			})
		}
	}
}

func TestComparisonOp(t *testing.T) {
	result := analyze(t, `
api test(): Boolean {
  val x = 42 > 10
  val y = "a" > "b"
  x
}
`)
	expectNoErrors(t, result)
}

func TestStringConcat(t *testing.T) {
	result := analyze(t, `
api test(): String {
  val x = "hello" + " world"
  x
}
`)
	expectNoErrors(t, result)
}

func TestBooleanOps(t *testing.T) {
	result := analyze(t, `
api test(): Boolean {
  val x = true && false
  val y = true || false
  x
}
`)
	expectNoErrors(t, result)
}

func TestBinaryEqualityOp(t *testing.T) {
	result := analyze(t, `
api test(): Boolean {
  val a = 1 == 2
  val b = 1 != 2
  a
}
`)
	expectNoErrors(t, result)
}

func TestBinaryOrderableError(t *testing.T) {
	result := analyze(t, `
api test(): Boolean {
  val x = true > false
  x
}
`)
	expectError(t, result, "requires orderable type")
}

func TestBinaryModuloFloat(t *testing.T) {
	result := analyze(t, `
api test(): Float {
  val x = 10.0 % 3.0
  x
}
`)
	// Modulo with floats should return Float
	expectNoErrors(t, result)
}

func TestBinaryModulo(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val x = 10 % 3
  x
}
`)
	expectNoErrors(t, result)
}

func TestDecimalRemainderRejectsUnsupportedOperands(t *testing.T) {
	for _, pair := range [][2]string{{"Decimal", "Decimal"}, {"Decimal", "Int"}, {"Int", "Decimal"}, {"Decimal", "Float"}, {"Float", "Decimal"}} {
		resultType := "Int"
		if pair[0] == "Float" || pair[1] == "Float" {
			resultType = "Float"
		}
		for _, compound := range []bool{false, true} {
			name, body := pair[0]+"%"+pair[1], "return left % right"
			if compound {
				name, body, resultType = pair[0]+"%="+pair[1], "left %= right return left", pair[0]
			}
			t.Run(name, func(t *testing.T) {
				source := "fn remainder(left: " + pair[0] + ", right: " + pair[1] + "): " + resultType + " { " + body + " }"
				result := analyze(t, source)
				expectError(t, result, "operator '%' does not support")
				for _, diagnostic := range result.Errors {
					if strings.Contains(diagnostic.Message, "operator '%' does not support") && (diagnostic.Pos.File != "test.luxo" || diagnostic.Pos.Line == 0 || diagnostic.Pos.Col == 0) {
						t.Fatalf("missing operator location: %v", diagnostic)
					}
				}
			})
		}
	}
}

func TestDecimalArithmeticRejectsUnsupportedOperators(t *testing.T) {
	for _, pair := range [][2]string{{"Decimal", "Decimal"}, {"Decimal", "Int"}, {"Int", "Decimal"}, {"Decimal", "Float"}, {"Float", "Decimal"}} {
		for _, op := range []string{"+", "-", "*", "/"} {
			if pair[0] == "Decimal" && pair[1] == "Decimal" && op != "/" {
				continue
			}
			for _, compound := range []bool{false, true} {
				resultType := "Int"
				if pair[0] == "Float" || pair[1] == "Float" {
					resultType = "Float"
				}
				name, body := pair[0]+op+pair[1], "return left "+op+" right"
				if compound {
					name, body, resultType = pair[0]+op+"="+pair[1], "left "+op+"= right return left", pair[0]
				}
				t.Run(name, func(t *testing.T) {
					source := "fn arithmetic(left: " + pair[0] + ", right: " + pair[1] + "): " + resultType + " { " + body + " }"
					expectError(t, analyze(t, source), "operator '"+op+"' does not support Decimal operands")
				})
			}
		}
	}
}

func TestDecimalRemainderRejectsSharedExpressionEntrances(t *testing.T) {
	for name, source := range map[string]string{
		"query":      `model Item @noTime { id: Int @id amount: Decimal } api probe(divisor: Decimal): Int { return Item.where(amount % divisor == 0).count() }`,
		"lambda":     `api probe(values: [Decimal]): [Int] { return values.map { it % it } }`,
		"field":      `type Sample { value: Decimal @transform { it % it } }`,
		"beforeSave": `model Item @noTime { id: Int @id amount: Decimal @beforeSave { it % it } }`,
	} {
		t.Run(name, func(t *testing.T) {
			expectError(t, analyze(t, source), "operator '%' does not support")
		})
	}
}

func TestRemainderPreservesSupportedArithmetic(t *testing.T) {
	for _, sample := range []struct{ left, right, result string }{
		{"Int", "Int", "Int"}, {"Float", "Float", "Float"}, {"Int", "Float", "Float"}, {"Float", "Int", "Float"},
	} {
		expectNoErrors(t, analyze(t, "fn remainder(left: "+sample.left+", right: "+sample.right+"): "+sample.result+" { return left % right }"))
		if sample.left == sample.result {
			expectNoErrors(t, analyze(t, "fn remainder(left: "+sample.left+", right: "+sample.right+"): "+sample.result+" { left %= right return left }"))
		}
	}
	for _, op := range []string{"+", "-", "*"} {
		expectNoErrors(t, analyze(t, "fn exact(left: Decimal, right: Decimal): Decimal { return left "+op+" right }"))
		expectNoErrors(t, analyze(t, "fn exact(left: Decimal, right: Decimal): Decimal { left "+op+"= right return left }"))
	}
	expectError(t, analyze(t, "fn duration(left: Duration, right: Duration): Int { return left % right }"), "requires numeric types")
}

func TestSemanticTypeReferenceHelpers(t *testing.T) {
	nested := &ast.TypeRef{
		Name:     "Page",
		Nullable: true,
		TypeArgs: []*ast.TypeRef{{Name: "User"}},
		Tuple:    []*ast.TypeRef{{Name: "Post"}},
	}
	clone := &ast.TypeRef{
		Name:     "Page",
		Nullable: true,
		TypeArgs: []*ast.TypeRef{{Name: "User"}},
		Tuple:    []*ast.TypeRef{{Name: "Post"}},
	}
	if !sameTypeRefExact(nil, nil) || sameTypeRefExact(nil, nested) || !sameTypeRefExact(nested, clone) {
		t.Fatal("exact type-reference comparison failed")
	}
	clone.TypeArgs[0] = &ast.TypeRef{Name: "Admin"}
	if sameTypeRefExact(nested, clone) {
		t.Fatal("different generic arguments compared equal")
	}
	clone.TypeArgs[0] = &ast.TypeRef{Name: "User"}
	clone.Tuple[0] = &ast.TypeRef{Name: "Video"}
	if sameTypeRefExact(nested, clone) {
		t.Fatal("different tuple members compared equal")
	}
	if formatTypeRef(nil) != "" || formatTypeRef(&ast.TypeRef{Name: "User", IsList: true, Nullable: true}) != "[User]?" {
		t.Fatal("type-reference formatting failed")
	}
}

func TestComputedAggregateHelpers(t *testing.T) {
	idField := &ast.FieldDecl{Name: "key", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}}
	if got := computedModelPrimaryKeyName(&ast.ModelDecl{Fields: []*ast.FieldDecl{idField}}); got != "key" {
		t.Fatalf("primary key = %q", got)
	}
	if got := computedModelPrimaryKeyName(&ast.ModelDecl{Fields: []*ast.FieldDecl{{Name: "id"}}}); got != "id" {
		t.Fatalf("conventional primary key = %q", got)
	}
	if got := computedModelPrimaryKeyName(&ast.ModelDecl{}); got != "id" {
		t.Fatalf("fallback primary key = %q", got)
	}
	if computedFieldTypeName(nil) != "unknown" || computedFieldTypeName(&ast.FieldDecl{}) != "unknown" ||
		computedFieldTypeName(&ast.FieldDecl{Type: &ast.TypeRef{Name: "Decimal"}}) != "Decimal" {
		t.Fatal("computed field type detection failed")
	}

	ident := &ast.Ident{Name: "posts"}
	member := &ast.MemberExpr{Object: ident, Field: "amount"}
	tests := []struct {
		name      string
		directive *ast.Directive
		relation  string
		field     string
		ok        bool
	}{
		{name: "missing target", directive: &ast.Directive{Name: "count"}},
		{name: "count relation", directive: &ast.Directive{Name: "count", Args: []*ast.NamedArg{{Value: ident}}}, relation: "posts", ok: true},
		{name: "sum relation only", directive: &ast.Directive{Name: "sum", Args: []*ast.NamedArg{{Value: ident}}}, relation: "posts"},
		{name: "sum field", directive: &ast.Directive{Name: "sum", Args: []*ast.NamedArg{{Value: member}}}, relation: "posts", field: "amount", ok: true},
		{name: "count field", directive: &ast.Directive{Name: "count", Args: []*ast.NamedArg{{Value: member}}}},
		{name: "invalid owner", directive: &ast.Directive{Name: "sum", Args: []*ast.NamedArg{{Value: &ast.MemberExpr{Object: &ast.Literal{}, Field: "amount"}}}}},
		{name: "invalid target", directive: &ast.Directive{Name: "sum", Args: []*ast.NamedArg{{Value: &ast.Literal{}}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			relation, field, ok := computedAggregateTarget(test.directive)
			if relation != test.relation || field != test.field || ok != test.ok {
				t.Fatalf("target = %q.%q, %v", relation, field, ok)
			}
		})
	}
	if computedAggregateTargetSuffix("count") == computedAggregateTargetSuffix("sum") {
		t.Fatal("aggregate target hints must distinguish count from numeric functions")
	}
}

func TestFederationIdentifierHelpers(t *testing.T) {
	field := &ast.FieldDecl{Directives: []*ast.Directive{
		{Name: "deprecated"},
		{Name: "by", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "key"}}, {Value: &ast.Ident{Name: "authorKey"}}}},
	}}
	foreign, local := federationRelationKeys("User", "id", field)
	if foreign != "authorKey" || local != "key" {
		t.Fatalf("explicit federation keys = %q, %q", foreign, local)
	}
	foreign, local = federationRelationKeys("User", "id", &ast.FieldDecl{})
	if foreign != "userId" || local != "id" {
		t.Fatalf("default federation keys = %q, %q", foreign, local)
	}
	if upperFirstIdentifier("") != "" || upperFirstIdentifier("über") != "Über" {
		t.Fatal("Unicode identifier case conversion failed")
	}
}

func TestResolvedTypeComparisonIsSymmetric(t *testing.T) {
	integer := &ResolvedType{Kind: TypeInt, Name: "Int"}
	channel := &ResolvedType{Kind: TypeGeneric, Name: "Channel", TypeArgs: []*ResolvedType{integer}}
	legacy := cloneResolvedType(channel)
	legacy.legacyModelChannel = true
	box := func(args ...*ResolvedType) *ResolvedType {
		return &ResolvedType{Kind: TypeGeneric, Name: "Box", TypeArgs: args}
	}
	for _, test := range []struct {
		left, right *ResolvedType
		match       bool
	}{
		{nil, integer, true},
		{integer, integer, true},
		{integer, cloneResolvedType(integer), true},
		{box(), box(integer), true},
		{box(nil), box(integer), true},
		{box(box(integer)), box(box(cloneResolvedType(integer))), true},
		{box(integer), box(integer, integer), false},
		{box(box(integer)), box(box(integer.AsNullable())), false},
		{box(integer), box(&ResolvedType{Kind: TypeInt, Name: "Int", IsList: true}), false},
		{box(channel), box(legacy), false},
	} {
		forward := sameResolvedType(test.left, test.right)
		reverse := sameResolvedType(test.right, test.left)
		if forward != test.match || reverse != test.match {
			t.Errorf("%+v / %+v: forward=%v reverse=%v want %v", test.left, test.right, forward, reverse, test.match)
		}
	}
}

func TestResolvedCollectionAndLoadHelpers(t *testing.T) {
	if cloneResolvedType(nil) != nil || collectionElementType(nil) != nil {
		t.Fatal("nil resolved type was not preserved")
	}
	intType := &ResolvedType{Kind: TypeInt, Name: "Int"}
	listType := &ResolvedType{Kind: TypeInt, Name: "Int", IsList: true, Nullable: true}
	listElement := collectionElementType(listType)
	if listElement == listType || listElement.IsList || listElement.Nullable {
		t.Fatal("list element type was not cloned and normalized")
	}
	channel := &ResolvedType{Kind: TypeGeneric, Name: "Channel", TypeArgs: []*ResolvedType{intType}}
	if element := collectionElementType(channel); element == intType || element.Name != "Int" {
		t.Fatal("channel element type was not cloned")
	}
	if collectionElementType(intType) != nil {
		t.Fatal("scalar type exposed a collection element")
	}
	if !sameResolvedType(nil, intType) || sameResolvedType(intType, &ResolvedType{Kind: TypeString, Name: "String"}) {
		t.Fatal("resolved type comparison failed")
	}

	idField := &FieldInfo{Name: "key", Type: intType, Directives: []string{"id"}}
	model := &ResolvedType{Fields: map[string]*FieldInfo{"key": idField}}
	if resolvedPrimaryKeyField(nil) != nil || resolvedPrimaryKeyField(model) != idField {
		t.Fatal("directed primary key lookup failed")
	}
	conventional := &FieldInfo{Name: "id", Type: intType}
	if resolvedPrimaryKeyField(&ResolvedType{Fields: map[string]*FieldInfo{"id": conventional}}) != nil {
		t.Fatal("regular id column treated as a primary key")
	}
	valid := &FieldInfo{Type: intType}
	if !isLoadKeyType(valid) {
		t.Fatal("valid load key was rejected")
	}
	invalid := []*FieldInfo{
		{Nullable: true, Type: intType},
		{Computed: true, Type: intType},
		{Type: &ResolvedType{Kind: TypeInt, Nullable: true}},
		{Type: &ResolvedType{Kind: TypeInt, IsList: true}},
		{Type: &ResolvedType{Kind: TypeFloat}},
	}
	for _, field := range invalid {
		if isLoadKeyType(field) {
			t.Fatal("invalid load key was accepted")
		}
	}
}

func TestBlockResultAndDeclarationHelpers(t *testing.T) {
	value := &ast.Ident{Name: "value"}
	if blockResultExpr(nil) != nil || blockResultExpr(&ast.Block{}) != nil {
		t.Fatal("empty block returned a value")
	}
	if got := blockResultExpr(&ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: value}}}); got != value {
		t.Fatal("expression result was not returned")
	}
	if got := blockResultExpr(&ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: value}}}); got != value {
		t.Fatal("return result was not returned")
	}
	if blockResultExpr(&ast.Block{Stmts: []ast.Stmt{&ast.BreakStmt{}}}) != nil {
		t.Fatal("non-value statement returned a value")
	}

	file := &ast.File{
		Models:     []*ast.ModelDecl{{Name: "Model"}},
		Interfaces: []*ast.InterfaceDecl{{Name: "Interface"}},
		Enums:      []*ast.EnumDecl{{Name: "Enum"}},
		Sealeds:    []*ast.SealedDecl{{Name: "Sealed"}},
		Types:      []*ast.TypeDecl{{Name: "Type"}},
	}
	decls := (&Analyzer{}).fileTypeDecls(file)
	if len(decls) != 5 {
		t.Fatalf("declaration count = %d", len(decls))
	}
}

func TestQuestionOperatorUnwrapsResult(t *testing.T) {
	result := analyze(t, `
fn loadCount(): Result<Int> @native
api count(): Int {
  val value = loadCount()?
  return value
}
`)
	expectNoErrors(t, result)
}

func TestQuestionOperatorRejectsNonResult(t *testing.T) {
	result := analyze(t, `
fn loadCount(): Int @native @service
api count(): Int {
  val value = loadCount()?
  return value
}
`)
	expectError(t, result, "operator '?' requires Result<T>")
}

func TestPaginateRejectsUnprovenDatabaseTransforms(t *testing.T) {
	for _, sample := range []struct{ name, body string }{
		{"filter", `val rows = Node.orderBy(id.asc).all() return rows.filter { it.id > 1 }`},
		{"sort", `val rows = Node.orderBy(id.asc).all() return rows.sortBy { it.id }`},
		{"break", `val rows = Node.orderBy(id.asc).all() return for row in rows { if row.id > 1 { break } row }`},
		{"query_limit", `return Node.limit(2).all()`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, `model Node @noTime { id: Int @id }
api page(): [Node] @paginate { `+sample.body+` }`)
			expectError(t, result, "cannot safely push down pagination")
		})
	}
}

func TestPaginateRejectsHiddenDatabaseListTransforms(t *testing.T) {
	for _, sample := range []struct{ name, declarations, body string }{
		{"native_list", `fn readNodes(): Result<[Node]> @native`, `return readNodes()?`},
		{"helper_query", `fn readNodes(): [Node] { return Node.orderBy(id.asc).all() }`, `return readNodes()`},
		{"helper_argument", `fn retain(rows: [Node]): [Node] { return rows }`, `val rows = Node.all() return retain(rows)`},
		{"helper_chain", `fn readNodes(): [Node] { return Node.all() } fn retained(): [Node] { return readNodes() }`, `return retained()`},
		{"captured_list", ``, `val rows = Node.all() return for row in rows { Node { id: rows.size } }`},
		{"explicit_offset", ``, `return Node.offset(2).all()`},
		{"transaction_result", ``, `return transaction { Node.all() }`},
		{"await_source", ``, `val (rows, other) = await { Node.all() Node.all() } return rows`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, `model Node @noTime { id: Int @id } `+sample.declarations+` api page(): [Node] @paginate { `+sample.body+` }`)
			expectError(t, result, "cannot safely push down pagination")
		})
	}
}

func TestPaginatePreservesManualTransformsAndSafeQueries(t *testing.T) {
	for _, body := range []string{
		`return Node.where(id > 1).orderBy(id.asc).all()`,
		`val rows = Node.orderBy(id.asc).all() return for row in rows { row }`,
		`val rows = [Node { id: 1 }, Node { id: 2 }] return rows.filter { it.id > 1 }`,
		`val rows = [Node { id: 2 }, Node { id: 1 }] return rows.sortBy { it.id }`,
	} {
		result := analyze(t, `model Node @noTime { id: Int @id }
api page(): [Node] @paginate { `+body+` }`)
		expectNoErrors(t, result)
	}
}

func TestNativeFunctionRequiresResult(t *testing.T) {
	result := analyze(t, `fn loadCount(): Int @native`)
	expectError(t, result, "@native fn return type must be Result<T>")
}

func TestResultRequiresNativeFunction(t *testing.T) {
	result := analyze(t, `fn loadCount(): Result<Int> { 1 }`)
	expectError(t, result, "Result<T> is only valid for @native fn")
}

func TestAPIRejectsResultReturn(t *testing.T) {
	result := analyze(t, `api count(): Result<Int> @native`)
	expectError(t, result, "API return types must be response values")
}

func TestResultMustBeConsumedDirectly(t *testing.T) {
	result := analyze(t, `
fn loadCount(): Result<Int> @native
api count(): Int {
  val pending = loadCount()
  return pending?
}
`)
	expectError(t, result, "must be consumed directly with '?'")
	expectError(t, result, "must be applied directly")
}

func TestFunctionCallAcceptsNamedArgumentsAndDefaults(t *testing.T) {
	result := analyze(t, `
fn format(label: String, count: Int = 2): String { label }
api display(): String { format(count: 3, label: "ready") }
`)
	expectNoErrors(t, result)
}

func TestSameNamedAPIPreservesFunctionArguments(t *testing.T) {
	for _, native := range []bool{false, true} {
		declaration, unwrap := `fn shared(input: Int): Int { return input }`, ""
		if native {
			declaration, unwrap = `fn shared(input: Int): Result<Int> @native`, "?"
		}
		for _, sample := range []struct{ arguments, message string }{
			{"wrong: 41", "unknown argument 'wrong'"},
			{"value: 41", "unknown argument 'value'"},
			{"", "missing required argument 'input'"},
			{"1, 2", "expects at most 1 argument"},
			{`"wrong"`, "argument 'input' expects 'Int'"},
			{"null", "argument 'input' expects 'Int'"},
			{"input: 1, input: 2", "duplicate argument 'input'"},
		} {
			result := analyze(t, declaration+` api shared(value: Int): Int @native api invoke(): Int { return shared(`+sample.arguments+")"+unwrap+" }")
			expectError(t, result, sample.message)
		}
		expectNoErrors(t, analyze(t, declaration+` api shared(value: Int): Int @native api invoke(): Int { return shared(input: 41)`+unwrap+" }"))
	}
}

func TestSameNamedAPIReturnDoesNotReplaceFunctionReturn(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		function := parseFileWithName(t, `fn shared(input: Int): Result<String> @native`, "function.luxo")
		api := parseFileWithName(t, `api shared(): Int { return 42 } api invoke(): String { return shared(input: 41)? }`, "api.luxo")
		files := []*ast.File{function, api}
		if reverse {
			files[0], files[1] = files[1], files[0]
		}
		expectNoErrors(t, Analyze(files))
	}
}

func TestFunctionCallRespectsLexicalShadowing(t *testing.T) {
	for _, declaration := range []string{"", `fn shared(value: Int): String { return "function" }`} {
		for _, body := range []string{
			`api invoke(shared: String): String { return shared(41) }`,
			`api invoke(): String { val shared = "value" return shared(41) }`,
		} {
			expectError(t, analyze(t, declaration+"\n"+body), "'shared' is not callable")
		}
	}
}

func TestCompiledFunctionCanCallNativeFunction(t *testing.T) {
	result := analyze(t, `
fn loadBaseScore(projectId: Int, adjustment: Int = 4): Result<Int> @native
fn evaluateScore(projectId: Int): Int {
  loadBaseScore(adjustment: 3, projectId: projectId)? + 1
}
api releaseScore(projectId: Int): Int { evaluateScore(projectId) }
`)
	expectNoErrors(t, result)
}

func TestCompiledFunctionCanCallVoidNativeFunction(t *testing.T) {
	result := analyze(t, `
fn recordAudit(action: String) @native
fn recordRelease() { recordAudit("release") }
api release(): Boolean {
  recordRelease()
  return true
}
`)
	expectNoErrors(t, result)
}

func TestFunctionCallAcceptsVariadicArguments(t *testing.T) {
	result := analyze(t, `
fn join(prefix: String, ...values: String): String { prefix }
api display(): String { join("release", "ready", "now") }
`)
	expectNoErrors(t, result)
}

func TestVariadicBindingIsAListOnlyInTheBody(t *testing.T) {
	expectNoErrors(t, analyze(t, `
fn echo(...args: Int): [Int] { return args }
fn first(...args: Int): Int { for x in args { return x } return 0 }
fn count(...args: Int): Int { return args.size }
fn test(x: Int): Int { return first(x, 2) + count() + echo(3).size + x }
`))
	expectError(t, analyze(t, `fn wrong(...args: Int): Int { return args }`), "got '[Int]'")
	expectError(t, analyze(t, `fn call(...args: Int): Int { return 1 } fn bad(): Int { return call([1, 2]) }`), "expects 'Int'")
	for _, typ := range []string{"Int?", "[Int]", "(Int, Int)"} {
		expectError(t, analyze(t, `fn test(...args: `+typ+`): Int { return args.size }`), "variadic element")
	}
}

func TestFunctionDeclarationRejectsInvalidVariadicParameters(t *testing.T) {
	tests := []struct {
		name    string
		params  string
		message string
	}{
		{name: "not last", params: "...values: String, suffix: String", message: "variadic parameter 'values' must be last"},
		{name: "default", params: `...values: String = "ready"`, message: "variadic parameter 'values' cannot have a default value"},
		{name: "multiple", params: "...first: String, ...second: String", message: "only one variadic parameter is allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, "fn join("+tt.params+"): String { \"ready\" }")
			expectError(t, result, tt.message)
		})
	}
}

func TestFunctionDeclarationRequiresOneExecutableBoundary(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		message string
	}{
		{name: "missing body", source: "fn helper(): Int", message: "fn 'helper' must declare a Luxo body or use @native"},
		{name: "service missing body", source: "fn helper(): Int @service", message: "fn 'helper' must declare a Luxo body or use @native"},
		{name: "native with body", source: "fn helper(): Result<Int> @native { 1 }", message: "@native fn 'helper' cannot declare a Luxo body"},
		{name: "private auth", source: "fn helper(): Int @auth { 1 }", message: "@auth on fn 'helper' requires @service"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, tt.source)
			expectError(t, result, tt.message)
		})
	}
}

func TestNativeAPICannotDeclareLuxoBody(t *testing.T) {
	result := analyze(t, "api helper(): Int @native { 1 }")
	expectError(t, result, "@native API cannot declare a Luxo body")
}

func TestAPICannotDeclareVariadicParameter(t *testing.T) {
	result := analyze(t, "api sum(...values: Int): Int @native")
	expectError(t, result, "API parameter 'values' cannot be variadic; use [Int]")
}

func TestFunctionCallCannotBypassServiceBoundary(t *testing.T) {
	for _, implementation := range []string{`{ projectId }`, `@native`} {
		for _, alias := range []string{"", `api remoteScore(projectId: Int): Int @native`, `api remoteScore(projectId: Int): Int { remoteScore(projectId) }`} {
			result := analyze(t, `fn remoteScore(projectId: Int): Int @service `+implementation+"\n"+alias+`
api score(projectId: Int): Int { remoteScore(projectId) }`)
			expectError(t, result, "@service fn 'remoteScore' cannot be called as a local function")
		}
	}
}

func TestServiceBoundarySurvivesCrossFileNameReuse(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		service := parseFileWithName(t, `fn shared(value: Int): Int @service @native`, "service.luxo")
		endpoint := parseFileWithName(t, `api shared(value: Int): Int @native api invoke(value: Int): Int { return shared(value) }`, "api.luxo")
		files := []*ast.File{service, endpoint}
		if reverse {
			files[0], files[1] = files[1], files[0]
		}
		expectError(t, Analyze(files), "@service fn 'shared' cannot be called as a local function")
	}
}

func TestCallableParametersRejectDuplicateNames(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		message string
	}{
		{name: "API", source: "api lookup(id: Int, id: Int): Int @native", message: "duplicate parameter 'id' in API 'lookup'"},
		{name: "function", source: "fn add(value: Int, value: Int): Int { value }", message: "duplicate parameter 'value' in fn 'add'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, tt.source)
			expectError(t, result, tt.message)
		})
	}
}

func TestLogicalOperatorsRequireNonNullBoolean(t *testing.T) {
	for _, expression := range []string{
		`1 && true`, `false || "yes"`, `[true] && true`, `false || [false]`,
		`nullable && true`, `false || nullable`, `!nullable`, `![true]`,
	} {
		t.Run(expression, func(t *testing.T) {
			result := analyze(t, `api invalid(nullable: Boolean?): Boolean {
 return `+expression+`
}`)
			expectError(t, result, "requires non-null Boolean")
		})
	}
}

func TestLogicalOperatorsPreserveValidBooleanExpressions(t *testing.T) {
	for _, expression := range []string{`left && right`, `left || !right`, `!(left && right)`, `left == right || left != right`} {
		t.Run(expression, func(t *testing.T) {
			expectNoErrors(t, analyze(t, `api valid(left: Boolean, right: Boolean): Boolean {
 return `+expression+`
}`))
		})
	}
	expectNoErrors(t, analyze(t, `api narrowed(value: Boolean?): Boolean {
 if value != null { return !value }
 return false
}`))
	for _, expression := range []string{`value != null && value`, `value == null || !value`, `null != value && !value`, `!(value == null) && value`} {
		t.Run(expression, func(t *testing.T) {
			expectNoErrors(t, analyze(t, `api guarded(value: Boolean?): Boolean { return `+expression+` }`))
		})
	}
	expectNoErrors(t, analyze(t, `api compared(value: Boolean): Boolean {
 if value != false { return !value }
 return false
}`))
	expectNoErrors(t, analyze(t, `type Box { enabled: Boolean? }
api present(box: Box): Boolean {
 if box.enabled != null { return true }
 return false
}`))
}

func TestConditionalNarrowingDoesNotLeak(t *testing.T) {
	for _, body := range []string{
		`if value != null { val copy = !value } return !value`,
		`if value == null { return !value } return false`,
		`return value != null || value`,
		`return value == null && value`,
		`if value != null { val value: Boolean? = null return !value } return false`,
		`var copy = value if copy != null { copy = null return !copy } return false`,
	} {
		t.Run(body, func(t *testing.T) {
			expectError(t, analyze(t, `api invalid(value: Boolean?): Boolean { `+body+` }`), "requires non-null Boolean")
		})
	}
}

func TestIfConditionRequiresNonNullBoolean(t *testing.T) {
	for _, expression := range []string{`1`, `"yes"`, `[true]`, `value`} {
		t.Run(expression, func(t *testing.T) {
			expectError(t, analyze(t, `api invalid(value: Boolean?): Boolean { if `+expression+` { return true } return false }`), "requires non-null Boolean")
		})
	}
}

func TestCallableParameterDefaultsMustBeStaticAndTyped(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		message string
	}{
		{name: "API type mismatch", source: `api lookup(limit: Int = "all"): Int @native`, message: "default value for parameter 'limit' expects 'Int', got 'String'"},
		{name: "function type mismatch", source: `fn label(value: String = 1): String { value }`, message: "default value for parameter 'value' expects 'String', got 'Int'"},
		{name: "runtime expression", source: `fn add(value: Int = now()): Int { value }`, message: "default value for parameter 'value' must be a compile-time constant"},
		{name: "member runtime expression", source: `fn add(value: Int = now().second): Int { value }`, message: "default value for parameter 'value' must be a compile-time constant"},
		{name: "null non-nullable", source: `fn label(value: String = null): String { value }`, message: "default value for parameter 'value' expects 'String', got 'null'"},
		{name: "wrong enum", source: `enum Mode { FAST } enum State { READY } fn mode(value: Mode = State.READY): Mode { value }`, message: "default value for parameter 'value' expects 'Mode', got 'State'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, tt.source)
			expectError(t, result, tt.message)
		})
	}
}

func TestCallableParameterDefaultsAcceptSupportedConstants(t *testing.T) {
	result := analyze(t, `
enum Mode { FAST }
fn configure(
  retries: Int = -1,
  ratio: Float = 0.5,
  label: String = "ready",
  enabled: Boolean = true,
  timeout: Duration = 5s,
  mode: Mode = Mode.FAST,
  note: String? = null
): Int { retries }
`)
	expectNoErrors(t, result)
}

func TestFunctionCallRejectsInvalidArguments(t *testing.T) {
	tests := []struct {
		name    string
		call    string
		message string
	}{
		{name: "missing required", call: "format(count: 3)", message: "missing required argument 'label'"},
		{name: "unknown named", call: `format(label: "ready", other: 3)`, message: "unknown argument 'other'"},
		{name: "duplicate named", call: `format(label: "ready", label: "again")`, message: "duplicate argument 'label'"},
		{name: "wrong type", call: "format(label: 1)", message: "argument 'label' expects 'String', got 'Int'"},
		{name: "too many positional", call: `format("ready", 2, 3)`, message: "expects at most 2 argument(s), got 3"},
		{name: "positional after named", call: `format(count: 3, "ready")`, message: "positional argument cannot follow named arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := analyze(t, `
fn format(label: String, count: Int = 2): String { label }
api display(): String { `+tt.call+` }
`)
			expectError(t, result, tt.message)
		})
	}
}

func TestBinaryIn(t *testing.T) {
	result := analyze(t, `
api test(): Boolean {
  val x = 5 in [1, 2, 3]
  x
}
`)
	// The 'in' binary op should return Boolean
	expectNoErrors(t, result)
	expectNoErrors(t, analyze(t, `fn check(): Boolean { return 1 in [] }`))
}

func TestValueMembershipRejectsUnsupportedOperandsAndPatterns(t *testing.T) {
	for _, sample := range []struct{ source, diagnostic string }{
		{`fn check(): Boolean { return missing in [1] }`, "undefined: 'missing'"},
		{`fn check(): Boolean { return 1 in ["one"] }`, "membership requires a non-null [Int]"},
		{`fn check(values: [Int]?): Boolean { return 1 in values }`, "membership requires a non-null [Int]"},
		{`fn check(value: Int?): Boolean { return value in [1] }`, "membership requires a non-null comparable scalar"},
		{`fn check(): Int { return when { in 1..2 -> 1 else -> 0 } }`, "an 'in' pattern requires a when subject"},
		{`fn check(value: Int): Int { return when (value) { is Int -> 1 in 1..2 -> 2 else -> 0 } }`, "cannot mix 'is' and 'in' patterns"},
	} {
		t.Run(sample.source, func(t *testing.T) {
			expectError(t, analyze(t, sample.source), sample.diagnostic)
		})
	}
}

func TestBinaryIs(t *testing.T) {
	result := analyze(t, `
model User { id: Int @id name: String }
api test(): Boolean {
  val x = User.find(id: 1)
  val result = x is User
  result
}
`)
	expectNoErrors(t, result)
}

func TestOrdinaryIsRequiresTypeTarget(t *testing.T) {
	for _, target := range []string{`1`, `true`, `null`, `"Int"`, `other`, `Missing`, `Role.ON`, `next()`, `[Int]`} {
		t.Run(target, func(t *testing.T) {
			result := analyze(t, `enum Role { ON OFF }
fn next(): Int { return 1 }
fn test(value: Int, other: Int): Boolean { return value is `+target+` }`)
			expectError(t, result, "type after 'is'")
		})
	}
}

func TestOrdinaryIsRequiresValueSubject(t *testing.T) {
	for _, value := range []string{`User`, `Int`, `User.where(id: 1)`} {
		t.Run(value, func(t *testing.T) {
			result := analyze(t, `model User @noTime { id: Int @id }
fn test(): Boolean { return `+value+` is User }`)
			want := "type '" + value + "' cannot be used as a value"
			if value == "User.where(id: 1)" {
				want = "expected a value before 'is'"
			}
			if len(result.Errors) != 1 {
				t.Fatalf("expected one subject error, got %v", result.Errors)
			}
			expectError(t, result, want)
		})
	}
}

func TestOrdinaryIsStaticTypes(t *testing.T) {
	result := analyze(t, `model User @noTime { id: Int @id }
type Payload { value: Int }
enum Role { ON OFF }
sealed Outcome { Ready() }
fn user(value: User?): Boolean { return value is User }
fn date(value: DateTime?): Boolean { return value is DateTime }
fn number(value: Decimal): Boolean { return value is Decimal }
fn different(value: Int): Boolean { return value is String }
fn list(value: [Int]): Boolean { return value is Int }
fn empty(): Boolean { return null is User }
fn object(value: Payload): Boolean { return value is Payload }
fn choice(value: Role): Boolean { return value is Role }
fn sum(value: Outcome): Boolean { return value is Outcome }
fn shadow(User: Int, value: User): Boolean { return value is User }
`)
	expectNoErrors(t, result)
}

func TestOrdinaryIsRejectsIncompleteDataTypes(t *testing.T) {
	for _, target := range []string{"Page", "Cursor", "Channel", "Box", "Identity"} {
		t.Run(target, func(t *testing.T) {
			result := analyze(t, `type Box<T> { value: T }
fn test(value: Int): Boolean { return value is `+target+` }`)
			if len(result.Errors) == 0 {
				t.Fatal("incomplete or runtime-only type accepted")
			}
		})
	}
}

func TestBinaryInOperatorDirect(t *testing.T) {
	// Use AST directly to exercise the "in" binary op path in checkBinaryOp
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Boolean"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.BinaryExpr{
								Op:    "in",
								Left:  &ast.Literal{Kind: token.Int, Value: "5"},
								Right: &ast.Literal{Kind: token.Int, Value: "10"},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestBinaryIsOperatorDirect(t *testing.T) {
	a := New()
	a.declareType("User", TypeModel, token.Position{}, "")
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Boolean"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.BinaryExpr{
								Op:    "is",
								Left:  &ast.Ident{Name: "User"},
								Right: &ast.Ident{Name: "User"},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestBinaryUnknownOp(t *testing.T) {
	// Exercise the default return nil in checkBinaryOp
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.BinaryExpr{
								Op:    "??",
								Left:  &ast.Literal{Kind: token.Int, Value: "1"},
								Right: &ast.Literal{Kind: token.Int, Value: "2"},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

// ========== Expression Type Check Tests ==========

func TestValTypeInference(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(): User {
  val x = 42
  val y = "hello"
  val z = true
  val d = 7d
  User { name: "test" }
}
`)
	expectNoErrors(t, result)
}

func TestUndefinedVariable(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val x = unknownVar
  x
}
`)
	expectError(t, result, "undefined: 'unknownVar'")
}

func TestMemberAccess(t *testing.T) {
	result := analyze(t, `
model User { id: Int @id name: String }
api test(): String {
  val user = User.find(id: 1)
  user.name
}
`)
	// find returns a non-null User because a missing record raises NotFound.
	if len(result.Errors) > 0 {
		// filter out expected errors
		for _, err := range result.Errors {
			if !strings.Contains(err.Message, "undefined") {
				t.Errorf("unexpected error: %v", err)
			}
		}
	}
}

func TestSafeDotWarning(t *testing.T) {
	result := analyze(t, `
model Address { city: String }
model User {
  name: String
  address: Address
}
api test(): String {
  val user = User { name: "lin", address: Address { city: "NYC" } }
  user?.name
}
`)
	// User is non-nullable, so ?. should produce a warning.
	expectWarning(t, result, "unnecessary safe call")
}

func TestElvisNarrowing(t *testing.T) {
	// use first() which returns nullable, then narrow with ?:
	result := analyze(t, `
model User { name: String }
api test(): String {
  val user = User.where(name == "test").first() ?: throw error.not_found
  user.name
}
`)
	// After ?:, user should be narrowed to non-null
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

// Regression: fuzz found nil pointer in ElvisExpr when left type is nil
func TestElvisOnUnresolvedType(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val x = unknownFunc() ?: 0
  x
}
`)
	// should report error for unknownFunc but not panic
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestElvisNarrowingOnIdent(t *testing.T) {
	// Exercise the Elvis narrowing path where Left is an Ident
	a := New()
	a.declareType("User", TypeModel, token.Position{}, "")
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ValStmt{
							Name:  "user",
							Value: &ast.Literal{Kind: token.Null, Value: "null"},
						},
						&ast.ExprStmt{
							Expr: &ast.ElvisExpr{
								Left:  &ast.Ident{Name: "user"},
								Right: &ast.Literal{Kind: token.String, Value: "default"},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestMemberCallExpr(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(): Int {
  val user = User.find(id: 1)
  user.toString()
  42
}
`)
	// member call on user - the field won't be found but it should exercise the CallExpr member path
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestCallExprMemberFunc(t *testing.T) {
	// Exercise the CallExpr path where Func is a MemberExpr (not just Ident)
	a := New()
	a.declareType("User", TypeModel, token.Position{}, "")
	userType := a.types["User"]
	userType.Fields["name"] = &FieldInfo{Name: "name", Type: &ResolvedType{Kind: TypeString, Name: "String"}}

	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.CallExpr{
								Func: &ast.MemberExpr{
									Object: &ast.Ident{Name: "User"},
									Field:  "name",
								},
								Args: []*ast.NamedArg{},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestCallExprWithKnownFn(t *testing.T) {
	// Exercise the CallExpr path where the fn is an Ident and is found in scope
	a := New()
	a.scope.Define(&Symbol{
		Name: "myFunc",
		Kind: SymFn,
		Type: &ResolvedType{Kind: TypeString, Name: "String"},
	})
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.CallExpr{
								Func: &ast.Ident{Name: "myFunc"},
								Args: []*ast.NamedArg{
									{Value: &ast.Literal{Kind: token.Int, Value: "42"}},
								},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestWhenExprBranches(t *testing.T) {
	result := analyze(t, `
api test(): String {
  val score = 85
  val grade = when(score) {
    90 -> "A"
    80 -> "B"
    else -> "C"
  }
  grade
}
`)
	expectNoErrors(t, result)
}

func TestWhenExprWithIsBranch(t *testing.T) {
	// when with 'is' branch - exercises the WhenBranch.IsType path
	a := New()
	a.declareType("Dog", TypeModel, token.Position{}, "")
	a.declareType("Cat", TypeModel, token.Position{}, "")
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.WhenExpr{
								Subject: &ast.Ident{Name: "find"},
								Branches: []*ast.WhenBranch{
									{
										Condition: &ast.Literal{Kind: token.Int, Value: "1"},
										Body:      &ast.Literal{Kind: token.String, Value: "one"},
									},
								},
								Else: &ast.Literal{Kind: token.String, Value: "other"},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	// Should not panic
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestForLoopVarType(t *testing.T) {
	result := analyze(t, `
model Post { title: String }
model User { posts: [Post] }
api test(): String {
  val items = User.find(id: 1)
  for post in items {
    val t = post
  }
  "done"
}
`)
	// The for loop variable should be inferred from the collection element type
	// This mainly tests that the analyzer doesn't panic
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestForLoopWithListType(t *testing.T) {
	// Exercise the for loop path where the collection is a list type
	a := New()
	a.declareType("User", TypeModel, token.Position{}, "")
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ValStmt{
							Name: "items",
							Value: &ast.ListExpr{
								Items: []ast.Expr{
									&ast.Literal{Kind: token.Int, Value: "1"},
									&ast.Literal{Kind: token.Int, Value: "2"},
								},
							},
						},
						&ast.ForStmt{
							VarName:    "item",
							Collection: &ast.Ident{Name: "items"},
							Body: &ast.Block{
								Stmts: []ast.Stmt{
									&ast.ExprStmt{Expr: &ast.Ident{Name: "item"}},
								},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestForStmtWithListCollection(t *testing.T) {
	// Exercise the for loop with a collection that has IsList=true
	a := New()
	a.scope.Define(&Symbol{
		Name: "users",
		Kind: SymVariable,
		Type: &ResolvedType{Kind: TypeModel, Name: "User", IsList: true, Fields: map[string]*FieldInfo{
			"name": {Name: "name", Type: &ResolvedType{Kind: TypeString, Name: "String"}},
		}},
	})
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ForStmt{
							VarName:    "user",
							Collection: &ast.Ident{Name: "users"},
							Body: &ast.Block{
								Stmts: []ast.Stmt{
									&ast.ExprStmt{Expr: &ast.Ident{Name: "user"}},
								},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestListAndForExpressionTypeInference(t *testing.T) {
	result := analyze(t, `
api transform(items: [Int]): [Int] {
  val literal = [1, 2, 3]
  val mapped = for item in items { item * 2 }
  mapped
}
`)
	expectNoErrors(t, result)

	body := result.Files[0].APIs[0].Body
	literal := body.Stmts[0].(*ast.ValStmt).Value
	if literal.GetTypeTag() != "Int" || !literal.IsListType() {
		t.Fatalf("list literal type = %s list=%v, want [Int]", literal.GetTypeTag(), literal.IsListType())
	}
	mapped := body.Stmts[1].(*ast.ValStmt).Value
	if mapped.GetTypeTag() != "Int" || !mapped.IsListType() || mapped.IsNullable() {
		t.Fatalf("mapped for type = %s list=%v nullable=%v, want [Int]", mapped.GetTypeTag(), mapped.IsListType(), mapped.IsNullable())
	}
}

func TestNestedYieldBelongsToNearestForExpression(t *testing.T) {
	result := analyze(t, `
api mapped(items: [Int]): [Int] {
  val results = for item in items {
    val inner = for candidate in [item] { yield candidate }
    inner ?: 0
  }
  results
}
`)
	expectNoErrors(t, result)
	outer := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt).Value
	if outer.GetTypeTag() != "Int" || !outer.IsListType() || outer.IsNullable() {
		t.Fatalf("outer type = %s list=%v nullable=%v", outer.GetTypeTag(), outer.IsListType(), outer.IsNullable())
	}
}

func TestYieldForExpressionInfersNullableElementType(t *testing.T) {
	result := analyze(t, `
api findPositive(items: [Int]): Int? {
  val found = for item in items {
    if item > 0 { yield item }
  }
  found
}
`)
	expectNoErrors(t, result)

	forExpr := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt).Value
	if forExpr.GetTypeTag() != "Int" || forExpr.IsListType() || !forExpr.IsNullable() {
		t.Fatalf("yield for type = %s list=%v nullable=%v, want Int?", forExpr.GetTypeTag(), forExpr.IsListType(), forExpr.IsNullable())
	}
}

func TestListLiteralRejectsMixedElementTypes(t *testing.T) {
	result := analyze(t, `
api invalid(): [Int] {
  val values = [1, "two"]
  values
}
`)
	expectError(t, result, "list element type mismatch")
}

func TestListLiteralChecksEveryElement(t *testing.T) {
	result := analyze(t, "api values(): [Int] { val xs = [1, 2, 3, 4] return xs }")
	expectNoErrors(t, result)
	list := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt).Value.(*ast.ListExpr)
	for _, item := range list.Items {
		if item.GetTypeTag() != "Int" || item.IsListType() || item.IsNullable() || item.IsQueryBuilderType() {
			t.Fatalf("unexpected element metadata: %+v", item)
		}
	}
	for _, sample := range []struct{ item, diagnostic string }{
		{"9223372036854775808", "Int literal must fit"},
		{"null", "list elements cannot be null"},
		{"x", "list elements must be non-null"},
		{"[3]", "list elements must be non-null"},
		{"false", "list element type mismatch"},
	} {
		src := "fn read(x: Int?): [Int] { return [1, 2, " + sample.item + "] }"
		expectError(t, analyze(t, src), sample.diagnostic)
	}
}

func TestListDistinguishesModelDeclarationFromValueOfSameType(t *testing.T) {
	a := New()
	model := &ResolvedType{Kind: TypeModel, Name: "Item"}
	a.scope.Define(&Symbol{Name: "item", Kind: SymParam, Type: model})
	a.scope.Define(&Symbol{Name: "Item", Kind: SymModel, Type: model})
	a.checkExpr(&ast.ListExpr{Items: []ast.Expr{
		&ast.Ident{Name: "item"},
		&ast.Ident{Name: "Item"},
	}}, a.scope)
	if len(a.errors) != 1 || !strings.Contains(a.errors[0].Message, "model list elements require model values") {
		t.Fatalf("model declaration after a value: %+v", a.errors)
	}
}

func TestTypedEmptyListUsesDeclaredType(t *testing.T) {
	result := analyze(t, `
api empty(): [String] {
  val values: [String] = []
  values
}
`)
	expectNoErrors(t, result)

	value := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt).Value
	if value.GetTypeTag() != "String" || !value.IsListType() {
		t.Fatalf("typed empty list = %s list=%v, want [String]", value.GetTypeTag(), value.IsListType())
	}
}

func TestLoadUsesDeclaredPrimaryKeyFieldType(t *testing.T) {
	result := analyze(t, `
model Product {
  sku: String @id
  name: String
}
api invalid(): Product? {
  Product.load(42)
}
`)
	expectError(t, result, "load key expects 'String', got 'Int'")
}

func TestPrimaryKeyRequiresStableScalarType(t *testing.T) {
	for _, source := range []string{
		`model Product { sku: String? @id }`,
		`model Product { sku: [String] @id }`,
		`model Product { ratio: Float @id }`,
	} {
		result := analyze(t, source)
		expectError(t, result, "@id field")
	}
}

func TestIfStmtScoping(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  if true {
    val inner = 42
  }
  val x = inner
  x
}
`)
	// 'inner' is defined inside if block, should not be visible outside
	expectError(t, result, "undefined: 'inner'")
}

func TestIfStmtWithNilBlock(t *testing.T) {
	// Exercise checkBlock with nil Then/Else blocks
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.IfStmt{
							Condition: &ast.Literal{Kind: token.True, Value: "true"},
							Then:      nil, // nil Then block
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestReturnStmt(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(): Int {
  return 42
}
`)
	expectNoErrors(t, result)
}

func TestReturnStmtWithoutValue(t *testing.T) {
	// return with a value via AST (ReturnStmt with nil Value to test nil path)
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Void"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ReturnStmt{Value: nil},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestCallableReturnTypes(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "explicit return mismatch",
			input: `fn wrong(): String { return 42 }`,
			want:  "return expects 'String', got 'Int'",
		},
		{
			name:  "implicit return mismatch",
			input: `api wrong(): Int { "value" }`,
			want:  "return expects 'Int', got 'String'",
		},
		{
			name: "missing response",
			input: `api wrong(): Int {
  val value = 42
}`,
			want: "must return 'Int'",
		},
		{name: "empty API response", input: `api wrong(): Int {}`, want: "must return 'Int'"},
		{name: "empty function response", input: `fn wrong(): Int {}`, want: "must return 'Int'"},
		{
			name:  "value return for void callable",
			input: `fn wrong() { return 42 }`,
			want:  "return expects 'Void', got 'Int'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expectError(t, analyze(t, tt.input), tt.want)
		})
	}
}

func TestVoidCallableDoesNotRequireAResponse(t *testing.T) {
	result := analyze(t, `fn record() { val value = 42 }`)
	for _, issue := range result.Errors {
		if strings.Contains(issue.Message, "must return") {
			t.Fatalf("Void callable should not require a response: %v", result.Errors)
		}
	}
}

func TestValueCallableRejectsEmptyReturnAST(t *testing.T) {
	file := &ast.File{Functions: []*ast.FnDecl{{
		Name:       "wrong",
		ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ReturnStmt{},
		}},
	}}}
	expectError(t, Analyze([]*ast.File{file}), "return expects 'Int', got 'Void'")
}

func TestThrowStmt(t *testing.T) {
	result := analyze(t, `
error NotFound { code: 404 message: "error.not_found" }
api test(): String {
  throw NotFound
}
`)
	// Should not crash; NotFound is an error type
	if len(result.Errors) > 0 {
		for _, err := range result.Errors {
			if !strings.Contains(err.Message, "undefined") {
				t.Errorf("unexpected error: %v", err)
			}
		}
	}
}

func TestThrowStmtInBody(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  throw "something went wrong"
}
`)
	expectError(t, result, "throw requires")
}

func TestEmitStmtCheck(t *testing.T) {
	result := analyze(t, `
event UserCreated(userId: Int)
api test(): Int {
  emit UserCreated(userId: 42)
  42
}
`)
	expectNoErrors(t, result)
}

// ========== Direct AST Tests for Unreachable Parser Paths ==========

func TestEmitStmtDirect(t *testing.T) {
	// EmitStmt is not currently produced by the parser, but the analyzer supports it.
	// Test it via direct AST construction.
	file := &ast.File{
		Name: "test.luxo",
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.EmitStmt{
							Args: []*ast.NamedArg{
								{Value: &ast.Literal{Kind: token.String, Value: "event"}},
								{Name: "data", Value: &ast.Literal{Kind: token.Int, Value: "42"}},
							},
						},
						&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "0"}},
					},
				},
			},
		},
	}

	a := New()
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestLambdaItVariable(t *testing.T) {
	// Lambda with trailing block syntax: items.filter { it }
	result := analyze(t, `
model Post { title: String }
model User { posts: [Post] }
api test(): Int {
  val items = User.find(id: 1)
  items.filter { val x = it }
  42
}
`)
	// 'it' should be defined inside the lambda scope, no "undefined: 'it'" error
	for _, err := range result.Errors {
		if strings.Contains(err.Message, "undefined: 'it'") {
			t.Error("'it' should be defined inside lambda scope")
		}
	}
}

func TestListExpr(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val items = [1, 2, 3]
  items.size
}
`)
	expectNoErrors(t, result)
}

func TestListExprCheck(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val xs = [1, 2, 3]
  42
}
`)
	expectNoErrors(t, result)
}

func TestRangeExpr(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val r = 1..10
  0
}
`)
	expectNoErrors(t, result)
}

func TestRangeExprCheck(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val r = 1..10
  42
}
`)
	expectNoErrors(t, result)
}

func TestObjectExpr(t *testing.T) {
	result := analyze(t, `
type ObjResult { value: String }
api test(): ObjResult {
  ObjResult { value: "hello" }
}
`)
	expectNoErrors(t, result)
}

func TestWhenExpressionInfersCommonBranchType(t *testing.T) {
	result := analyze(t, `
enum Decision { READY BLOCKED }
api readiness(total: Int): Decision {
  val decision = when {
    total > 0 -> Decision.READY
    else -> Decision.BLOCKED
  }
  decision
}
`)
	expectNoErrors(t, result)
	stmt := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt)
	if stmt.Value.GetTypeTag() != "Decision" {
		t.Fatalf("when type = %q, want Decision", stmt.Value.GetTypeTag())
	}
}

func TestWhenExpressionRejectsIncompatibleBranchTypes(t *testing.T) {
	result := analyze(t, `
api readiness(total: Int): String {
  val decision = when {
    total > 0 -> "ready"
    else -> 0
  }
  decision
}
`)
	expectError(t, result, "when branches must return compatible types")
}

func TestWhenExpressionMergesNullBranchesAsNullable(t *testing.T) {
	for _, source := range []string{
		`api choose(flag: Boolean): String? {
  val result = when { flag -> null else -> "ready" }
  result
}`,
		`api choose(flag: Boolean): String? {
  val result = when { flag -> "ready" else -> null }
  result
}`,
	} {
		result := analyze(t, source)
		expectNoErrors(t, result)
		stmt := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt)
		if stmt.Value.GetTypeTag() != "String" || !stmt.Value.IsNullable() {
			t.Fatalf("when type = %q nullable=%v, want String?", stmt.Value.GetTypeTag(), stmt.Value.IsNullable())
		}
	}
}

func TestWhenExpressionPreservesNullableCompatibleBranch(t *testing.T) {
	result := analyze(t, `
api choose(flag: Boolean, fallback: String?): String? {
  val result = when { flag -> "ready" else -> fallback }
  result
}
`)
	expectNoErrors(t, result)
	stmt := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ValStmt)
	if stmt.Value.GetTypeTag() != "String" || !stmt.Value.IsNullable() {
		t.Fatalf("when type = %q nullable=%v, want String?", stmt.Value.GetTypeTag(), stmt.Value.IsNullable())
	}
}

func TestObjectExprUnknownType(t *testing.T) {
	result := analyze(t, `
api test(): String {
  MissingResult { value: "hello" }
  "done"
}
`)
	expectError(t, result, "unknown type 'MissingResult'")
}

func TestObjectExprRecoveryToleratesNilFieldEntries(t *testing.T) {
	for _, typeName := range []string{"", "MissingResult"} {
		t.Run(typeName, func(t *testing.T) {
			analyzer := newAnalyzer()
			expr := &ast.ObjectExpr{TypeName: typeName, Fields: []*ast.NamedArg{nil}}

			analyzer.checkObjectExpr(expr, analyzer.scope)
		})
	}
}

func TestObjectExprRejectsUnknownField(t *testing.T) {
	result := analyze(t, `
type ObjResult { value: String }
api test(): ObjResult {
  ObjResult { value: "hello", extra: 1 }
}
`)
	expectError(t, result, "has no field 'extra'")
}

func TestObjectExprRejectsDuplicateField(t *testing.T) {
	result := analyze(t, `
type ObjResult { value: String }
api test(): ObjResult {
  ObjResult { value: "hello", value: "again" }
}
`)
	expectError(t, result, "duplicate field 'value'")
}

func TestObjectExprRejectsIncompleteFields(t *testing.T) {
	analyzer := newAnalyzer()
	typ := &ResolvedType{
		Kind: TypeCustom,
		Name: "ObjResult",
		Fields: map[string]*FieldInfo{
			"value": {Name: "value", Type: analyzer.types["String"]},
		},
	}
	expr := &ast.ObjectExpr{Fields: []*ast.NamedArg{
		nil,
		{Name: "value"},
	}}

	analyzer.validateObjectExprFields(expr, typ, analyzer.scope)

	if len(analyzer.errors) != 2 {
		t.Fatalf("incomplete fields produced %d errors, want 2: %v", len(analyzer.errors), analyzer.errors)
	}
	if !strings.Contains(analyzer.errors[0].Message, "object field entry requires a name and value") {
		t.Fatalf("nil field error = %q", analyzer.errors[0].Message)
	}
	if !strings.Contains(analyzer.errors[1].Message, "field 'value' requires a value") {
		t.Fatalf("nil field value error = %q", analyzer.errors[1].Message)
	}
}

func TestObjectExprRejectsFieldTypeMismatch(t *testing.T) {
	result := analyze(t, `
type ObjResult { value: String }
api test(): ObjResult {
  ObjResult { value: 42 }
}
`)
	expectError(t, result, "field 'value' expects 'String', got 'Int'")
}

func TestObjectExprRequiresNonNullableTypeFields(t *testing.T) {
	result := analyze(t, `
type ObjResult {
  value: String
  optional: String?
}
api test(): ObjResult {
  ObjResult {}
}
`)
	expectError(t, result, "missing required field 'value'")
}

func TestObjectExprChecksModuleVisibility(t *testing.T) {
	owner := parseFileWithName(t, `model User { id: Int }`, "origin/user.luxo")
	caller := parseFileWithName(t, `
api test(): String {
  User { id: 1 }
  "done"
}
`, "origin/post.luxo")
	result := New().AnalyzeWithModules([]*ast.File{owner, caller})
	expectError(t, result, "type 'User' is from module 'user'")
}

func TestUntypedObjectExprChecksValues(t *testing.T) {
	analyzer := New()
	expr := &ast.ObjectExpr{Fields: []*ast.NamedArg{{
		Name:  "value",
		Value: &ast.Literal{Kind: token.String, Value: "ok"},
	}}}
	if got := analyzer.checkObjectExpr(expr, NewScope()); got != nil {
		t.Fatalf("untyped object resolved to %v", got)
	}
}

func TestTypeAssignability(t *testing.T) {
	stringType := &ResolvedType{Kind: TypeString, Name: "String"}
	intType := &ResolvedType{Kind: TypeInt, Name: "Int"}
	base := &ResolvedType{Kind: TypeInterface, Name: "Base"}
	child := &ResolvedType{Kind: TypeModel, Name: "Child", Parents: []*ResolvedType{base}}

	tests := []struct {
		name     string
		expected *ResolvedType
		actual   *ResolvedType
		want     bool
	}{
		{name: "nil expected", actual: stringType, want: true},
		{name: "nil actual", expected: stringType, want: true},
		{name: "unresolved actual", expected: stringType, actual: &ResolvedType{Kind: TypeUnknown, Name: "Missing"}, want: true},
		{name: "null into nullable", expected: stringType.AsNullable(), actual: &ResolvedType{Kind: TypeUnknown, Name: "null", Nullable: true}, want: true},
		{name: "null into required", expected: stringType, actual: &ResolvedType{Kind: TypeUnknown, Name: "null", Nullable: true}},
		{name: "unresolved expected", expected: &ResolvedType{Kind: TypeUnknown, Name: "T"}, actual: stringType, want: true},
		{name: "nullable into required", expected: stringType, actual: stringType.AsNullable()},
		{name: "list mismatch", expected: stringType.AsList(), actual: stringType},
		{name: "same type", expected: stringType, actual: stringType, want: true},
		{name: "inherited type", expected: base, actual: child, want: true},
		{name: "unrelated type", expected: stringType, actual: intType},
		{
			name:     "matching generic args",
			expected: &ResolvedType{Kind: TypeGeneric, Name: "Page", TypeArgs: []*ResolvedType{stringType}},
			actual:   &ResolvedType{Kind: TypeGeneric, Name: "Page", TypeArgs: []*ResolvedType{stringType}},
			want:     true,
		},
		{
			name:     "generic arg count mismatch",
			expected: &ResolvedType{Kind: TypeGeneric, Name: "Page", TypeArgs: []*ResolvedType{stringType}},
			actual:   &ResolvedType{Kind: TypeGeneric, Name: "Page", TypeArgs: []*ResolvedType{stringType, intType}},
		},
		{
			name:     "generic arg type mismatch",
			expected: &ResolvedType{Kind: TypeGeneric, Name: "Page", TypeArgs: []*ResolvedType{stringType}},
			actual:   &ResolvedType{Kind: TypeGeneric, Name: "Page", TypeArgs: []*ResolvedType{intType}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isTypeAssignable(tt.expected, tt.actual); got != tt.want {
				t.Fatalf("isTypeAssignable() = %v, want %v", got, tt.want)
			}
		})
	}

	if got := formatResolvedType((&ResolvedType{Name: "String", IsList: true, Nullable: true})); got != "[String]?" {
		t.Fatalf("formatResolvedType() = %q", got)
	}
	cycle := &ResolvedType{Name: "Cycle"}
	cycle.Parents = []*ResolvedType{nil, cycle}
	if cycle.inheritsFrom("Missing") {
		t.Fatal("cyclic inheritance reported an unrelated parent")
	}
}

func TestTransactionExprCheck(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(): Int {
  val result = transaction {
    User.create(name: "test")
  }
  42
}
`)
	expectNoErrors(t, result)
}

func TestTransactionExprDirect(t *testing.T) {
	// TransactionExpr is not currently produced by the parser.
	file := &ast.File{
		Name: "test.luxo",
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.TransactionExpr{
								Body: &ast.Block{
									Stmts: []ast.Stmt{
										&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "1"}},
									},
								},
							},
						},
						&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "0"}},
					},
				},
			},
		},
	}

	a := New()
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestTemplateStringExpr(t *testing.T) {
	// Template strings aren't parsed from source in this lexer,
	// so we construct the AST directly and analyze it.
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.TemplateString{
								Parts: []ast.Expr{
									&ast.Literal{Kind: token.String, Value: "hello "},
									&ast.Literal{Kind: token.Int, Value: "42"},
								},
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if len(result.Errors) > 0 {
		t.Errorf("unexpected errors: %v", result.Errors)
	}
}

func TestTemplateInterpolationContract(t *testing.T) {
	for _, name := range []string{"String", "Int", "Float", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Status"} {
		t.Run(name, func(t *testing.T) {
			source := "enum Status { READY }\napi render(value: " + name + "): String { \"value=${value}\" }"
			expectNoErrors(t, analyze(t, source))
		})
	}
	for _, name := range []string{"String?", "Int?", "Status?", "[String]", "[Int]", "[Status]", "Bytes", "JSON", "Snapshot", "Record"} {
		t.Run("reject/"+name, func(t *testing.T) {
			source := "enum Status { READY }\ntype Snapshot { id: Int }\nmodel Record { id: Int @id }\napi render(value: " + name + "): String { \"value=${value}\" }"
			expectError(t, analyze(t, source), "template interpolation requires a non-null scalar or enum")
		})
	}
	for _, expression := range []string{"null", "[1, 2]", "Snapshot { id: 1 }", "\"a,b\".split(\",\")"} {
		t.Run(expression, func(t *testing.T) {
			expectError(t, analyze(t, "type Snapshot { id: Int }\napi render(): String { \"value=${"+expression+"}\" }"), "template interpolation requires a non-null scalar or enum")
		})
	}
	expectNoErrors(t, analyze(t, `api render(value: String?): String { "value=${value ?: "missing"}" }`))
	expectNoErrors(t, analyze(t, `api render(value: Int?): String { if value != null { return "value=${value}" } return "missing" }`))
	expectError(t, analyze(t, `api render(): String { "value=${missing}" }`), "undefined")
}

func TestDefaultValueDoesNotNarrowOriginal(t *testing.T) {
	expectError(t, analyze(t, `api render(): String { return missing ?: "fallback" }`), "undefined")
	expectError(t, analyze(t, `api render(value: String?): String { return value ?: missing }`), "undefined")
	expectError(t, analyze(t, `api render(value: String?): String {
 val display = value ?: "missing"
 return "${display}|${value}"
}`), "template interpolation requires a non-null scalar or enum")
	expectError(t, analyze(t, `api render(value: String?): String { return value ?: 42 }`), "default value type mismatch")
	expectError(t, analyze(t, `api render(value: String?, fallback: String?): String { return "${value ?: fallback}" }`), "template interpolation requires a non-null scalar or enum")
	expectNoErrors(t, analyze(t, `api render(value: String?): String { value ?: throw error.NotFound return "${value}" }`))
	expectError(t, analyze(t, `api render(value: String?, other: String?): String {
 val display = value ?: (other ?: throw error.NotFound)
 return "${display}|${other}"
}`), "template interpolation requires a non-null scalar or enum")
}

func TestTemplateStringDirect(t *testing.T) {
	// TemplateString is not currently produced by the parser.
	file := &ast.File{
		Name: "test.luxo",
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.TemplateString{
								Parts: []ast.Expr{
									&ast.Literal{Kind: token.String, Value: "hello "},
									&ast.Literal{Kind: token.String, Value: "world"},
								},
							},
						},
					},
				},
			},
		},
	}

	a := New()
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestNilStmtInBlock(t *testing.T) {
	// Test that nil stmts (from comments parsed as nil) don't panic.
	// We construct AST directly with a nil statement in a block.
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						nil, // simulate comment parsed as nil
						&ast.ExprStmt{
							Expr: &ast.Literal{Kind: token.Int, Value: "1"},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if len(result.Errors) > 0 {
		t.Errorf("unexpected errors: %v", result.Errors)
	}
}

func TestNilBlockCheckBlock(t *testing.T) {
	// Call checkBlock with a nil block to hit the nil guard
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body:       nil, // nil body should not panic
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestCheckBlockNil(t *testing.T) {
	// Exercise the nil block guard directly
	a := New()
	file := &ast.File{
		Functions: []*ast.FnDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body:       nil, // nil body
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestCheckExprNil(t *testing.T) {
	// ExprStmt with nil Expr
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{Expr: nil},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestCheckExprNilExpr(t *testing.T) {
	// Exercise checkExpr with nil expr directly
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ThrowStmt{Error: nil},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestLiteralFloatType(t *testing.T) {
	result := analyze(t, `
api test(): Float {
  val x = 3.14
  x
}
`)
	expectNoErrors(t, result)
}

func TestDurationLiteral(t *testing.T) {
	result := analyze(t, `
api test(): Duration {
  val d = 7d
  d
}
`)
	expectNoErrors(t, result)
}

func TestNullLiteral(t *testing.T) {
	result := analyze(t, `
api test(): String {
  val x: String? = null
  "hello"
}
`)
	expectNoErrors(t, result)
}

func TestLiteralUnknownKind(t *testing.T) {
	// Exercise the default return nil in literalType
	a := New()
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.Literal{Kind: token.Illegal, Value: "???"},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestTupleTypeResolution(t *testing.T) {
	result := analyze(t, `
model Post { title: String }
model Video { url: String }
api feed(): (Post, Video)
`)
	expectNoErrors(t, result)

	sym := result.Scope.Lookup("feed")
	if sym == nil {
		t.Fatal("expected 'feed' symbol")
	}
	if sym.Type == nil {
		t.Fatal("expected non-nil return type")
	}
	if sym.Type.Kind != TypeTuple {
		t.Errorf("expected TypeTuple, got %v", sym.Type.Kind)
	}
	if len(sym.Type.Tuple) != 2 {
		t.Errorf("expected 2 tuple elements, got %d", len(sym.Type.Tuple))
	}
}

func TestStreamTypeResolution(t *testing.T) {
	result := analyze(t, `
model Comment { text: String }
api comments(): Comment @stream @native
`)
	expectNoErrors(t, result)

	sym := result.Scope.Lookup("comments")
	if sym == nil {
		t.Fatal("expected 'comments' symbol")
	}
	if sym.Type == nil {
		t.Fatal("expected non-nil return type for @stream api")
	}
	if sym.Type.Name != "Comment" {
		t.Errorf("expected return type name 'Comment', got %q", sym.Type.Name)
	}
}

func TestIsBuiltinTypeNameMatchesResolvedCatalog(t *testing.T) {
	for name, builtin := range BuiltinTypes() {
		if builtin.Name != name || !IsBuiltinTypeName(name) || !IsBuiltinTypeNameBytes([]byte(name)) {
			t.Errorf("built-in %q resolves as %q and must be reserved", name, builtin.Name)
		}
	}
	for _, name := range []string{"", "int", "Void", "User", "App", "Page<Time>"} {
		if IsBuiltinTypeName(name) || IsBuiltinTypeNameBytes([]byte(name)) {
			t.Errorf("non-built-in name %q is reserved", name)
		}
	}
}

func TestBuiltinPageType(t *testing.T) {
	// Test the declared generic result independently of name-derived pagination.
	result := analyze(t, `
model User { name: String }
api listUsers(): Page<User> @native
`)
	expectNoErrors(t, result)

	sym := result.Scope.Lookup("listUsers")
	if sym == nil {
		t.Fatal("expected 'listUsers' symbol")
	}
	if sym.Type == nil {
		t.Fatal("expected non-nil return type")
	}
	if sym.Type.Name != "Page" {
		t.Errorf("expected type name 'Page', got %q", sym.Type.Name)
	}
	if len(sym.Type.TypeArgs) != 1 {
		t.Errorf("expected 1 type arg, got %d", len(sym.Type.TypeArgs))
	}
}

func TestBuiltinCursorType(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api listUsers(): Cursor<User> @native
`)
	expectNoErrors(t, result)

	sym := result.Scope.Lookup("listUsers")
	if sym == nil {
		t.Fatal("expected 'listUsers' symbol")
	}
	if sym.Type == nil {
		t.Fatal("expected non-nil return type")
	}
	if sym.Type.Name != "Cursor" {
		t.Errorf("expected type name 'Cursor', got %q", sym.Type.Name)
	}
}

func TestGenericTypeResolution(t *testing.T) {
	result := analyze(t, `
model User { name: String }
type Paginated<T> {
  items: [T]
  total: Int
}
api listUsers(): Paginated<User> @native
`)
	expectNoErrors(t, result)

	sym := result.Scope.Lookup("listUsers")
	if sym == nil {
		t.Fatal("expected 'listUsers' symbol")
	}
	if sym.Type == nil {
		t.Fatal("expected non-nil return type")
	}
	if len(sym.Type.TypeArgs) != 1 {
		t.Errorf("expected 1 type arg, got %d", len(sym.Type.TypeArgs))
	}
	if items := sym.Type.Fields["items"].Type; items.Name != "User" || !items.IsList {
		t.Fatalf("expected concrete User items, got %#v", items)
	}
}

func TestGenericTypeParam(t *testing.T) {
	result := analyze(t, `
type Paginated<T> {
  items: [T]
  total: Int
  page: Int
}
`)
	expectNoErrors(t, result)

	// T belongs to Paginated, not the global type catalog.
	if result.Types["T"] != nil {
		t.Fatal("type parameter T escaped its declaration")
	}
	tType := result.Types["Paginated"].Fields["items"].Type
	if tType.Kind != TypeGeneric {
		t.Errorf("expected TypeGeneric, got %v", tType.Kind)
	}
}

func TestAddWarningPath(t *testing.T) {
	// Directly exercise addWarning through safe call on non-null type
	a := New()
	a.declareType("User", TypeModel, token.Position{}, "")
	userType := a.types["User"]
	userType.Fields["name"] = &FieldInfo{
		Name: "name",
		Type: &ResolvedType{Kind: TypeString, Name: "String"},
	}
	file := &ast.File{
		APIs: []*ast.ApiDecl{
			{
				Name:       "test",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{
					Stmts: []ast.Stmt{
						&ast.ExprStmt{
							Expr: &ast.MemberExpr{
								Object:   &ast.Ident{Name: "User"},
								Field:    "name",
								SafeCall: true,
							},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	found := false
	for _, w := range result.Warnings {
		if strings.Contains(w.Message, "unnecessary safe call") {
			found = true
		}
	}
	if !found {
		t.Error("expected 'unnecessary safe call' warning")
	}
}

func TestCheckFieldDirectivesNilType(t *testing.T) {
	// Exercise the nil type guard in checkFieldDirectives
	a := New()
	file := &ast.File{
		Models: []*ast.ModelDecl{
			{
				Name: "Test",
				Fields: []*ast.FieldDecl{
					{
						Name: "x",
						Type: nil,
						Directives: []*ast.Directive{
							{Name: "hash"},
						},
					},
				},
			},
		},
	}
	result := a.Analyze([]*ast.File{file})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestForStmt(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(): String {
  val users = User.find(where: name == "x")
  for u in users {
    u.name
  }
  "done"
}
`)
	expectNoErrors(t, result)
}

func TestVarAfterCreate(t *testing.T) {
	result := analyze(t, `
model User { name: String }
type AuthResult {
  token: String
  user: User
}
api test(): AuthResult {
  val user = User.create(name: "test")
  AuthResult { token: "abc", user: user }
}
`)
	for _, e := range result.Errors {
		t.Logf("error: %v", e)
	}
	expectNoErrors(t, result)
}

func TestFnParamTypeResolution(t *testing.T) {
	result := analyze(t, `
model User { name: String }
fn process(user: User, count: Int): String {
  val n = user.name
  return n
}
`)
	expectNoErrors(t, result)
}

func TestApiParamTypeResolution(t *testing.T) {
	result := analyze(t, `
model User { id: Int @id name: String }
api getUser(id: Int, name: String): User {
  val u = User.find(id: id)
  u
}
`)
	expectNoErrors(t, result)
}

// ========== New AST Node Type Checks ==========

func TestAssignStmt(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  var x = 1
  x = 2
  x += 3
  x
}
`)
	expectNoErrors(t, result)
}

func TestAssignUndefinedVar(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  y = 2
  y
}
`)
	expectError(t, result, "undefined")
}

func TestBreakStmt(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  var i = 0
  for {
    i += 1
    if i >= 10 { break }
  }
  i
}
`)
	expectNoErrors(t, result)
}

func TestContinueStmt(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  var sum = 0
  var i = 0
  for i < 10 {
    i += 1
    if i % 2 == 0 { continue }
    sum += i
  }
  sum
}
`)
	expectNoErrors(t, result)
}

func TestContinueUnreachable(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  for {
    continue
    val x = 1
  }
  0
}
`)
	// code after continue should trigger unreachable warning
	if len(result.Warnings) == 0 {
		t.Error("expected unreachable code warning after continue")
	}
}

func TestYieldExpr(t *testing.T) {
	result := analyze(t, `
model User { name: String }
api test(): User {
  val users = User.find(where: name == "test")
  val found = for user in users {
    if user.name == "test" { yield user }
  }
  found
}
`)
	// should not panic, yield creates a value
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestAsyncExpr(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  async {
    val x = 1
  }
  0
}
`)
	expectNoErrors(t, result)
}

func TestAwaitExpr(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  val result = await {
    User.find(id: 1)
  }
  0
}
`)
	if result == nil {
		t.Fatal("expected non-nil result")
	}
}

func TestForConditionLoop(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  var count = 0
  for count < 10 {
    count += 1
  }
  count
}
`)
	expectNoErrors(t, result)
}

func TestForInfiniteLoop(t *testing.T) {
	result := analyze(t, `
api test(): Int {
  var i = 0
  for {
    i += 1
    if i >= 5 { break }
  }
  i
}
`)
	expectNoErrors(t, result)
}

func TestDebugChainMethods(t *testing.T) {
	result := analyze(t, `
model User { id: Int @id name: String }
api test(id: Int): String {
  val user = User.find(id: id)
  val u1 = user.d
  val u2 = user.i
  val u3 = user.w
  val u4 = user.e
  val chained = user.d.i.w.e
  user.name
}
`)
	expectNoErrors(t, result)
}

func TestDebugChainOnList(t *testing.T) {
	result := analyze(t, `
model Post { title: String }
api test(): [Post] {
  val posts = Post.find(where: title == "x")
  posts.d.filter { it.title == "y" }
}
`)
	expectNoErrors(t, result)
}

func TestDebugRejectsDeclarationNamespaces(t *testing.T) {
	for _, receiver := range []string{"Node", "Value", "Int", "String", "my"} {
		for _, property := range []string{"d", "i", "w", "e"} {
			source := `model Node @noTime { id: Int @id } type Value { id: Int }
api probe(): Int @auth { ` + receiver + `.` + property + ` return 1 }`
			expectError(t, analyze(t, source), "debug receiver requires a runtime value")
		}
	}
	expectNoErrors(t, analyze(t, `model User @noTime @withAuth(stores: [id, d]) { id: Int @id d: Int }
api probe(): Int @auth { return my.d }`))
	// Type-only fragment scopes can omit the global symbol table.
	analyzer := New()
	analyzer.types["Fragment"] = &ResolvedType{Kind: TypeCustom, Name: "Fragment"}
	member := &ast.MemberExpr{Object: &ast.Ident{Name: "Fragment"}, Field: "d"}
	if result := analyzer.checkExpr(member, NewScope()); result == nil || result.Name != "Fragment" {
		t.Fatal("fragment receiver lost its diagnostic type", result)
	}
}

func TestDebugChainRejectsCalls(t *testing.T) {
	for _, receiver := range []string{"Int", "String", "[Int]", "[Node]", "Node"} {
		for _, args := range []string{"", "1", "value: 1"} {
			for _, member := range []string{"d", "i", "w", "e"} {
				source := `model Node @noTime { id: Int @id } fn probe(value: ` + receiver + `): Int { value.` + member + `(` + args + `) return 1 }`
				expectError(t, analyze(t, source), "debug chain is a property")
			}
		}
	}
}

func TestValuesShadowTypeNames(t *testing.T) {
	for _, declaration := range []string{
		`enum Value { ready }`,
		`type Value { text: String }`,
		`model Value @noTime { id: Int @id }`,
	} {
		expectNoErrors(t, analyze(t, declaration+` fn probe(Value: Int): Int { return Value.d + 1 }`))
	}
	expectNoErrors(t, analyze(t, `fn probe(Int: String): String { return Int.d }`))
}

func TestIdentityLoadRequiresAnExplicitModelRead(t *testing.T) {
	for _, subject := range []string{
		"",
		`model User @noTime @withAuth(stores: [name]) { id: Int @id name: String }`,
		`model User @noTime @withAuth(stores: [id, name]) { id: Int @id name: String }`,
	} {
		source := subject + "\napi test(): String @auth { val user = my.load(name, role) return \"done\" }"
		result := analyze(t, source)
		if len(result.Errors) != 1 || result.Errors[0].Pos.Offset != strings.Index(source, ".load") {
			t.Fatalf("expected one error on the unsupported load member, got %v", result.Errors)
		}
		expectError(t, result, "my.load is not supported")
		expectError(t, result, "Model.load(key)")
		if strings.Contains(result.Errors[0].Message, "my.id") {
			t.Fatalf("diagnostic assumed a model key in the identity: %s", result.Errors[0].Message)
		}
	}
	expectError(t, analyze(t, `api test(): String { val user = my.load(name) return "done" }`), "my requires an authenticated API scope")
	expectNoErrors(t, analyze(t, `
model User @noTime @withAuth(stores: [id]) { id: Int @id name: String }
api test(): String @auth { val user = User.load(my.id) ?: throw error.NotFound return user.name }
`))
}

func TestMyIdAccess(t *testing.T) {
	result := analyze(t, `
api test(): Int @auth {
  my.id
}
`)
	expectNoErrors(t, result)
}

func TestLetScopeFunction(t *testing.T) {
	result := analyze(t, `
model User { id: Int @id name: String }
api test(id: Int): String {
  val user = User.find(id: id)
  val result = user?.let { "found" }
  result ?: "not found"
}
`)
	expectNoErrors(t, result)
}

// ========== TypeKind.String() Tests ==========

func TestTypeKindString(t *testing.T) {
	tests := []struct {
		kind TypeKind
		want string
	}{
		{TypeModel, "model"},
		{TypeInterface, "interface"},
		{TypeEnum, "enum"},
		{TypeSealed, "sealed"},
		{TypeCustom, "type"},
		{TypeGeneric, "generic"},
		{TypeTuple, "tuple"},
		{TypeQueryBuilder, "query builder"},
		{TypeUnknown, "type"},
		{TypeInt, "type"},
	}
	for _, tt := range tests {
		got := tt.kind.String()
		if got != tt.want {
			t.Errorf("TypeKind(%d).String() = %q, want %q", tt.kind, got, tt.want)
		}
	}
}

func TestBuiltinErrorNames(t *testing.T) {
	for _, name := range []string{"NotFound", "Unauthorized", "Forbidden", "BadRequest", "Conflict", "InternalError", "ValidationFailed", "RateLimited", "ServiceTimeout", "notFound"} {
		expectNoErrors(t, analyze(t, `fn run(): Int { throw error.`+name+` }`))
	}
	for _, name := range []string{"InvalidParam", "NotFount", "Internal", "Missing"} {
		t.Run(name, func(t *testing.T) {
			expectError(t, analyze(t, `fn run(): Int { throw error.`+name+` }`), "unknown built-in error")
		})
	}
}

func TestIdentityRequiresAuthenticatedAPIBody(t *testing.T) {
	for _, source := range []string{
		`api current(): Int { return my.id }`,
		`api current(): Int { val id = my.id return id }`,
		`api current(): [Int] { return [1].map { my.id } }`,
		`fn current(): Int { return my.id }`,
		`fn current(): Int @service { return my.id }`,
	} {
		t.Run(source, func(t *testing.T) { expectError(t, analyze(t, source), "my") })
	}
	expectNoErrors(t, analyze(t, `api current(): Int @auth { return my.id }`))
	expectNoErrors(t, analyze(t, `fn current(): Int @service @auth { return my.id }`))
	expectError(t, analyze(t, `fn current(): Int @service @auth { return my.missing }`), "missing")
}

func TestAssignmentsRequireCompatibleTypes(t *testing.T) {
	for _, body := range []string{
		`var value: Int = 1 value = "bad" return value`,
		`var value: Int = 1 value = null return value`,
		`var value: [Int] = [1] value = ["bad"] return 1`,
		`var value: String = "a" value -= "b" return 1`,
		`var value: Int = 1 value += "b" return value`,
	} {
		t.Run(body, func(t *testing.T) {
			result := analyze(t, `api sample(): Int { `+body+` }`)
			if len(result.Errors) == 0 {
				t.Fatal("invalid assignment was accepted")
			}
		})
	}
	for _, body := range []string{
		`var value: Int? = 1 value = null return 1`,
		`var value: Int? = 1 if value != null { value += 2 } return 1`,
		`var value: [Int] = [1] value = [] return 1`,
		`var value: String = "a" value += "b" return 1`,
	} {
		expectNoErrors(t, analyze(t, `api sample(): Int { `+body+` }`))
	}
}

func TestArithmeticRejectsNonScalarOperands(t *testing.T) {
	for _, source := range []string{
		`fn sample(): String { return "count=" + 1 }`,
		`fn sample(): String { return "ok=" + true }`,
		`fn sample(): String { var text: String = "x" text += 1 return text }`,
		`fn sample(): Int { return [1] + [2] }`,
		`fn sample(): Int { return [1] * 2 }`,
		`fn sample(): [String] { return ["a"] + ["b"] }`,
		`fn sample(a: [Duration], b: Duration): Duration { return a + b }`,
	} {
		t.Run(source, func(t *testing.T) {
			if result := analyze(t, source); len(result.Errors) == 0 {
				t.Fatal("invalid arithmetic was accepted")
			}
		})
	}
}

func TestArithmeticScalarControls(t *testing.T) {
	for _, source := range []string{
		`fn sample(a: String, b: String): String { return a + b }`,
		`fn sample(a: Int, b: Int): Int { return a + b }`,
		`fn sample(a: Duration, b: Duration): Duration { return a + b }`,
		`fn sample(a: DateTime, b: Duration): DateTime { return a - b }`,
		`fn sample(a: Int): String { return "count=${a}" }`,
	} {
		t.Run(source, func(t *testing.T) { expectNoErrors(t, analyze(t, source)) })
	}
}

func TestAssignmentRejectsReadOnlyTargets(t *testing.T) {
	for _, source := range []string{
		`fn sample(text: String): Int { text.length = 2 return 1 }`,
		`fn sample(text: String): Int { text.trim() = "bad" return 1 }`,
		`fn sample(value: Int): Int { value.seconds = 1s return 1 }`,
		`enum Role { ADMIN USER } fn sample(): Int { Role.ADMIN = Role.USER return 1 }`,
		`model User { id: Int @id } fn sample(): Int { User.id = 1 return 1 }`,
		`model User { id: Int @id } fn sample(user: User?): Int { user.id = 1 return 1 }`,
	} {
		t.Run(source, func(t *testing.T) {
			if result := analyze(t, source); len(result.Errors) == 0 {
				t.Fatal("read-only target was accepted")
			}
		})
	}
}

func TestAssignmentWritableFieldControls(t *testing.T) {
	for _, source := range []string{
		`model User { id: Int @id } fn sample(user: User): Int { user.id = 2 user.id += 1 return user.id }`,
		`type Data { value: Int } fn sample(data: Data): Int { data.value = 2 return data.value }`,
		`model User { id: Int @id } fn sample(user: User?): Int { if user != null { user.id = 2 } return 1 }`,
		`fn sample(value: Int): Int { value = 2 return value }`,
	} {
		t.Run(source, func(t *testing.T) { expectNoErrors(t, analyze(t, source)) })
	}
}

func TestNullableReceiverRequiresGuard(t *testing.T) {
	for _, source := range []string{
		`model User { id: Int @id name: String } fn sample(user: User?): String { return user.name }`,
		`fn sample(value: String?): Int { return value.length }`,
		`fn sample(value: String?): String { return value.trim() }`,
		`fn sample(value: Int?): Duration { return value.seconds }`,
	} {
		t.Run(source, func(t *testing.T) {
			if result := analyze(t, source); len(result.Errors) == 0 {
				t.Fatal("unguarded nullable receiver was accepted")
			}
		})
	}
}

func TestNullableReceiverGuardControls(t *testing.T) {
	for _, source := range []string{
		`model User { id: Int @id name: String } fn sample(user: User?): String { if user != null { return user.name } return "missing" }`,
		`fn sample(value: String?): String { if value != null { return value.trim() } return "missing" }`,
		`fn sample(value: String?): Int? { return value?.length }`,
		`fn sample(value: String?): Int { return (value ?: "").length }`,
	} {
		t.Run(source, func(t *testing.T) { expectNoErrors(t, analyze(t, source)) })
	}
}

func TestRandomBuiltinsRejectInvalidArguments(t *testing.T) {
	for _, call := range []string{`crypto.randomHex("4")`, `crypto.randomHex(1.5)`, `crypto.randomHex(null)`, `crypto.randomHex([4])`, `crypto.randomHex(4, 8)`, `crypto.randomHex(wrong: 4)`, `crypto.randomBytes("4")`, `crypto.randomBytes(4,8)`} {
		t.Run(call, func(t *testing.T) {
			result := analyze(t, `fn test(): String { val value = `+call+` return "done" }`)
			if len(result.Errors) == 0 {
				t.Fatal("invalid random arguments accepted")
			}
		})
	}
}

func TestRandomBuiltinsHaveStaticResultTypes(t *testing.T) {
	expectNoErrors(t, analyze(t, `fn length(n: Int): Int { val text = crypto.randomHex(n) return text.length }
fn defaults(): String { return crypto.randomHex() }
fn bytes(n: Int): Bytes { return crypto.randomBytes(n: n) }`))
	result := analyze(t, `fn wrong(): Int { return crypto.randomHex(4) }`)
	if len(result.Errors) == 0 {
		t.Fatal("random String accepted as Int")
	}
}

func TestNowRejectsArguments(t *testing.T) {
	for _, call := range []string{`now(1)`, `now(unused: 1)`, `now(missing)`} {
		result := analyze(t, `fn date(): DateTime { return `+call+` }`)
		if len(result.Errors) == 0 {
			t.Fatalf("unexpected argument accepted: %s", call)
		}
	}
	expectNoErrors(t, analyze(t, `fn now(value: Int): Int { return value } fn call(): Int { return now(1) }`))
}

func TestLookupFieldHandlesInheritanceCycles(t *testing.T) {
	first := &ResolvedType{Name: "First", Fields: map[string]*FieldInfo{}}
	second := &ResolvedType{Name: "Second", Fields: map[string]*FieldInfo{}}
	wanted := &FieldInfo{Name: "value", Type: &ResolvedType{Name: "String"}}
	fallback := &ResolvedType{Name: "Fallback", Fields: map[string]*FieldInfo{"value": wanted}}
	first.Parents = []*ResolvedType{nil, second, fallback}
	second.Parents = []*ResolvedType{first}
	if got := first.LookupField("value"); got != wanted {
		t.Fatalf("cycle hid later parent: %v", got)
	}
	if got := first.LookupField("missing"); got != nil {
		t.Fatal(got)
	}
	local := &FieldInfo{Name: "value", Type: &ResolvedType{Name: "Int"}}
	first.Fields["value"] = local
	if first.LookupField("value") != local {
		t.Fatal("local field did not take precedence")
	}
}

func TestExplicitAPIBodyRequiresReturnType(t *testing.T) {
	for _, body := range []string{"{}", "{ 42 }", "{ val value = 42 }"} {
		t.Run(body, func(t *testing.T) {
			expectError(t, analyze(t, "api ping() "+body), "API with a body must declare a return type")
		})
	}
	for _, source := range []string{
		"api ping(): Int { 42 }",
		"fn record() {}",
		"model User { id: Int @id } api countUsers",
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestPublicAPIVoidIsNotABusinessType(t *testing.T) {
	for _, name := range []string{"Void", "Void?", "[Void]", "[Void]?"} {
		expectError(t, analyze(t, "api ping(): "+name+" {}"), "unknown type 'Void'")
	}
}

func TestPlatformTypeNamesRemainBusinessDeclarations(t *testing.T) {
	for _, name := range []string{"Promise", "Future", "Unit", "Void"} {
		t.Run(name, func(t *testing.T) {
			expectNoErrors(t, analyze(t, "type "+name+" { id: Int } api read(): "+name+" @native"))
		})
	}
}

func TestMixedNumericComparisonsRequireSameType(t *testing.T) {
	for _, pair := range [][2]string{{"Int", "Float"}, {"Float", "Int"}, {"Int", "Decimal"}, {"Decimal", "Int"}, {"Float", "Decimal"}, {"Decimal", "Float"}} {
		for _, op := range []string{"==", "!=", "<", "<=", ">", ">="} {
			t.Run(pair[0]+op+pair[1], func(t *testing.T) {
				source := "fn compare(left: " + pair[0] + ", right: " + pair[1] + "): Boolean { left " + op + " right }"
				expectError(t, analyze(t, source), "cannot compare incompatible types")
			})
		}
		for _, nullable := range [][2]string{{"?", ""}, {"", "?"}, {"?", "?"}} {
			for _, op := range []string{"==", "!="} {
				source := "fn compare(left: " + pair[0] + nullable[0] + ", right: " + pair[1] + nullable[1] + "): Boolean { left " + op + " right }"
				expectError(t, analyze(t, source), "cannot compare incompatible types")
			}
		}
	}
	for _, kind := range []string{"Int", "Float", "Decimal"} {
		for _, op := range []string{"==", "!=", "<", "<=", ">", ">="} {
			expectNoErrors(t, analyze(t, "fn compare(left: "+kind+", right: "+kind+"): Boolean { left "+op+" right }"))
		}
	}
	expectError(t, analyze(t, "fn compare(value: Float): Boolean { value > 0 }"), "cannot compare incompatible types")
	expectNoErrors(t, analyze(t, "fn compare(value: Float): Boolean { value > 0.0 }"))
}

func TestWhenRejectsMixedNumericPatterns(t *testing.T) {
	for _, pair := range [][2]string{{"Int", "Float"}, {"Int", "Decimal"}, {"Float", "Decimal"}} {
		source := "fn compare(left: " + pair[0] + ", right: " + pair[1] + "): Boolean { when left { right -> true else -> false } }"
		expectError(t, analyze(t, source), "cannot compare incompatible types")
	}
}

func TestLoadValidatesInheritedPrimaryKeyType(t *testing.T) {
	for _, keyType := range []string{"String", "UUID"} {
		source := "model Base @noTime { key: " + keyType + " @id } model Product : Base @noTime { name: String }\n"
		t.Run(keyType+"/wrong", func(t *testing.T) {
			expectError(t, analyze(t, source+`api wrong(value: Int): Product { return Product.load(value) }`), "load key expects '"+keyType+"', got 'Int'")
		})
		t.Run(keyType+"/valid", func(t *testing.T) {
			expectNoErrors(t, analyze(t, source+"api valid(value: "+keyType+"): Product? { return Product.load(value) }"))
		})
	}
}

func TestLoadRequiresAnEffectivePrimaryKey(t *testing.T) {
	expectError(t, analyze(t, `model Product @noTime { name: String } api missing(value: Int): Product { return Product.load(value) }`), "requires a declared primary key")
}

func TestDatabaseGeneratedIntegers(t *testing.T) {
	for _, call := range []string{"Job.create(42)", "create(Job, 42)"} {
		expectError(t, analyze(t, "model Job @noTime { id: Int @id @auto } fn add(): Job { return "+call+" }"),
			"create requires named field arguments")
	}
	expectNoErrors(t, analyze(t, "fn create(value: Int): Int { return value } fn add(): Int { return create(42) }"))
	expectError(t, analyze(t, "model Base @noTime { jobKey: Int @serial } model Job : Base @noTime { name: String } fn add(): Job { return Job.create(jobKey: 9, name: \"x\") }"),
		"cannot set database-generated field 'Job.jobKey'")
	for _, field := range []string{
		"Int? @auto", "Int = 23 @auto", "[Int] @auto", "Int? @serial", "[Int] @serial",
		"Int = 23 @id @auto @serial", "String @serial",
	} {
		expectError(t, analyze(t, "model Job @noTime { jobKey: "+field+" }"), "non-null Int without a default")
	}
	for _, field := range []string{"Int @auto", "Int @serial", "Int @id @auto @serial"} {
		expectError(t, analyze(t, "model Job @noTime { jobKey: "+field+" @beforeSave { it += 10 } }"),
			"@beforeSave cannot run on a database-generated integer")
		expectError(t, analyze(t, "fn reject(i: Int): Int { throw error.NotFound } model Job @noTime { jobKey: "+field+" @beforeSave { reject(it) } }"),
			"@beforeSave cannot run on a database-generated integer")
		for _, call := range []string{"Job.create(jobKey: 42)", "create(Job, jobKey: 42)"} {
			expectError(t, analyze(t, "model Job @noTime { jobKey: "+field+" } fn add(): Job { return "+call+" }"),
				"cannot set database-generated field 'Job.jobKey'")
		}
	}
	expectNoErrors(t, analyze(t, `model Job @noTime { jobKey: Int @id @beforeSave { it += 1 } }
		fn add(): Job { return Job.create(jobKey: 42) }`))
	expectNoErrors(t, analyze(t, `model Job @noTime { id: UUID @id @auto @beforeSave { it } }`))
}

func TestSerialPrimaryKeyPrecedesConventionalID(t *testing.T) {
	for _, source := range []string{
		`model Job @noTime { id: String jobKey: Int @serial }`,
		`model Base @noTime { jobKey: Int @serial } model Job : Base @noTime { id: String }`,
	} {
		expectNoErrors(t, analyze(t, source+` api read(k: Int): Job? { return Job.load(k) }`))
		expectError(t, analyze(t, source+` api read(k: String): Job? { return Job.load(k) }`), "load key expects 'Int'")
	}
	expectNoErrors(t, analyze(t, `model Job @noTime { id: Int @auto jobKey: Int @serial @id }`))
}

func TestInheritedModelsRejectMultiplePrimaryKeys(t *testing.T) {
	for _, source := range []string{
		`model Job @noTime { id: Int @id jobKey: Int @serial }`,
		`model Job @noTime { firstKey: Int @serial secondKey: Int @serial }`,
		`model Base @noTime { jobKey: Int @serial } model Job : Base @noTime { id: Int @id }`,
		`model Base @noTime { key: String @id } model Child : Base @noTime { id: Int @id }`,
		`model Left @noTime { key: String @id } model Right @noTime { uuid: UUID @id } model Child : Left, Right @noTime { name: String }`,
	} {
		expectError(t, analyze(t, source), "multiple @id")
	}
	expectNoErrors(t, analyze(t, `model Base @noTime { key: String @id } model Child : Base @noTime { key: UUID @id }`))
}

func TestInheritedPrimaryKeyPrecedenceAndCycles(t *testing.T) {
	key := &FieldInfo{Name: "key", Type: &ResolvedType{Kind: TypeString, Name: "String"}, Directives: []string{"id"}}
	parent := &ResolvedType{Fields: map[string]*FieldInfo{"key": key}}
	child := &ResolvedType{Fields: map[string]*FieldInfo{"nil": nil}, Parents: []*ResolvedType{nil, parent}}
	if resolvedPrimaryKeyField(child) != key {
		t.Fatal("inherited primary key was not found")
	}
	middle := &ResolvedType{Parents: []*ResolvedType{parent}}
	if resolvedPrimaryKeyField(&ResolvedType{Parents: []*ResolvedType{middle}}) != key {
		t.Fatal("multi-level primary key was lost")
	}
	parent.Parents = []*ResolvedType{child}
	child.Fields["key"] = &FieldInfo{Name: "key", Type: key.Type}
	if resolvedPrimaryKeyField(child) != nil {
		t.Fatal("shadowed primary key reappeared through cycle")
	}
	id := &FieldInfo{Name: "id", Type: key.Type}
	child.Fields["id"] = id
	if resolvedPrimaryKeyField(child) != nil {
		t.Fatal("regular id column shadowed an overridden key")
	}
	id.Directives = []string{"id"}
	if resolvedPrimaryKeyField(child) != id {
		t.Fatal("declared key was not selected after override")
	}
	parent.Parents = nil
	first := &ResolvedType{Fields: map[string]*FieldInfo{"key": {Name: "key", Type: key.Type}}}
	child = &ResolvedType{Parents: []*ResolvedType{first, parent}}
	if resolvedPrimaryKeyField(child) != nil {
		t.Fatal("later parent's marker overrode earlier field")
	}
}

func TestPositionalLoadUsesCallerScope(t *testing.T) {
	expectError(t, analyze(t, `model Product @noTime { key: String @id } api wrong(key: Int): Product { return Product.load(key) }`), "load key expects 'String', got 'Int'")
	expectNoErrors(t, analyze(t, `model Product @noTime { id: Int @id } api valid(id: Int): Product? { return Product.load(id) }`))
}

func TestPrimaryKeyLoadReturnsNullableModel(t *testing.T) {
	for _, source := range []string{
		`model User @noTime { id: Int @id name: String } api lookup(id: Int): User? { return User.load(id) }`,
		`model User @noTime { id: Int @id name: String } api lookup(id: Int): String { val user = User.load(id) ?: throw error.NotFound return user.name }`,
		`model User @noTime { id: Int @id name: String } api lookup(id: Int): String? { return User.load(id)?.name }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
	for _, source := range []string{
		`model User @noTime { id: Int @id name: String } api lookup(id: Int): String { val user = User.load(id) return user.name }`,
		`model User @noTime { id: Int @id name: String } api lookup(id: Int): User { return User.load(id) }`,
	} {
		result := analyze(t, source)
		if len(result.Errors) == 0 {
			t.Fatal("nullable primary load accepted without handling", source)
		}
	}
	result := analyze(t, `model User @noTime { id: Int @id } api lookup(id: Int): User? { return User.load(id) }`)
	expectNoErrors(t, result)
	call := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value
	if !call.IsNullable() || call.IsListType() {
		t.Fatal("primary load has wrong nullable/list flags")
	}
}

func TestOrdinaryWhenTypePatternRequiresAValueAndKnownType(t *testing.T) {
	for _, sample := range []struct{ source, diagnostic string }{
		{`fn selectValue(): Int { return when { is Int -> 1 else -> 0 } }`, "an 'is' pattern requires a when subject"},
		{`fn selectValue(value: Int?): Int { return when (value) { is Missing -> 1 else -> 0 } }`, "unknown type after 'is'"},
		{`model Item @noTime { id: Int @id }
fn selectValue(): Int { return when (Item) { is Item -> 1 else -> 0 } }`, "type 'Item' cannot be used as a value"},
	} {
		t.Run(sample.source, func(t *testing.T) {
			expectError(t, analyze(t, sample.source), sample.diagnostic)
		})
	}
}
