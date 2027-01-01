package codegen

import (
	"fmt"
	"go/format"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestHandlerImportsIncludeDeferredSelectors(t *testing.T) {
	var output strings.Builder
	writeHandlerImports(&output, &semantic.Result{}, nil, handlerFeatures{}, false,
		"func lookup() {}", "func selectFields(fields []*selection.Field) {}")
	if !strings.Contains(output.String(), `"github.com/light-speak/luxo/pkg/lux/selection"`) {
		t.Fatal("deferred selection helper lost its import", output.String())
	}
}

func TestNativeStreamNeverRegistersUnaryHandler(t *testing.T) {
	stream := &ast.ApiDecl{
		Name: "watch", ReturnType: &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "native"}, {Name: "stream"}},
	}
	result := buildResult(&ast.File{APIs: []*ast.ApiDecl{stream}})
	var out strings.Builder
	if names := generateNativeAPIHandlers(&out, result); len(names) != 0 || out.Len() != 0 {
		t.Fatalf("native stream generated unary handler: %v\n%s", names, out.String())
	}
	if source := generateHandlerFile(result, "main", nil); source != nil {
		t.Fatalf("stream-only service must not emit unary handlers:\n%s", source)
	}
	result.Files[0].APIs = append(result.Files[0].APIs, &ast.ApiDecl{
		Name: "echo", ReturnType: &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "native"}},
	})
	source := string(generateHandlerFile(result, "main", nil))
	if !strings.Contains(source, "handleEcho") || strings.Contains(source, "handleWatch") {
		t.Fatalf("mixed native service must only register unary echo:\n%s", source)
	}
}

func TestModelOnlyModuleRetainsInternalSelectors(t *testing.T) {
	model := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
	}}
	result := buildResult(&ast.File{Models: []*ast.ModelDecl{model}, Extends: []*ast.ExtendDecl{{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
	}}}})
	source := string(generateHandlerFile(result, "luxo", nil))
	for _, want := range []string{"func selectPostSQLColumns(", "func selectUserSQLColumns(", `app.DB.QueryIntBatch(ctx, scanPost, "\"posts\"", fields, "\"user_id\"", keys)`} {
		if !strings.Contains(source, want) {
			t.Fatalf("model-only module omitted %s", want)
		}
	}
	if strings.Contains(source, "handleCreate") {
		t.Fatal("model-only module exposed implicit CRUD")
	}
	if strings.Contains(source, DriverPG.DriverImport()) || strings.Contains(source, `"github.com/light-speak/luxo/pkg/lux"`) {
		t.Fatal("plain resolver must omit unused database and condition packages")
	}
}

func TestInternalModelHandlerOwnership(t *testing.T) {
	models := []*ast.ModelDecl{{Name: "User"}}
	result := buildResult(&ast.File{Models: models})
	for _, sample := range []struct {
		events *EventContext
		want   bool
	}{
		{nil, false},
		{&EventContext{}, false},
		{&EventContext{remoteModels: map[string]projectionFields{"Other": nil}}, false},
		{&EventContext{remoteModels: map[string]projectionFields{"User": nil}}, true},
	} {
		generator := &GeneratorContext{events: sample.events}
		if got := generator.needsInternalModelHandlers(result, models, nil); got != sample.want {
			t.Fatalf("internal handler ownership = %v, want %v", got, sample.want)
		}
	}
}

func TestGenerateCRUDHandlersUseDeclaredPrimaryKey(t *testing.T) {
	model := &ast.ModelDecl{
		Name: "Product",
		Fields: []*ast.FieldDecl{
			{Name: "sku", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		},
		Directives: []*ast.Directive{{Name: "crud"}},
	}
	var b strings.Builder
	generateCRUDHandlers(&b, []*ast.ModelDecl{model}, map[string]bool{}, nil)
	code := b.String()
	if strings.Contains(code, "ProductWhere.Id") {
		t.Fatalf("custom primary key must not use synthetic Id field:\n%s", code)
	}
	for _, want := range []string{"ProductWhere.Sku.Eq(id)", "ProductWhere.Sku.In(ids...)"} {
		if !strings.Contains(code, want) {
			t.Fatalf("custom primary key output missing %q:\n%s", want, code)
		}
	}
	if !strings.Contains(code, "cols := selectProductSQLColumns(req.Select)") {
		t.Fatalf("custom primary key selection must use the generated model selector:\n%s", code)
	}
	if strings.Contains(code, "selection.SQLColumns(req.Select)") {
		t.Fatalf("generic selection hardcodes id and must not be used for CRUD:\n%s", code)
	}
}

func TestGeneratedCRUDDoesNotImplicitlyInvalidateTTLCache(t *testing.T) {
	model := testModel("User", []*ast.Directive{{Name: "crud"}}, []*ast.FieldDecl{
		testField("id", "Int", &ast.Directive{Name: "id"}), testField("name", "String"),
	})
	var source strings.Builder
	generateCRUDHandlers(&source, []*ast.ModelDecl{model}, nil, nil)
	code := source.String()
	for _, name := range []string{"CreateUser", "UpdateUser", "DeleteUser", "DeleteUsers"} {
		if !strings.Contains(code, "func handle"+name+"(") {
			t.Fatalf("missing generated mutation %s", name)
		}
	}
	if strings.Contains(code, "InvalidateCache") {
		t.Fatal("TTL CRUD generated implicit invalidation")
	}
}

func TestHandlerCompatibilityFunctions(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name: "user.luxo",
		Functions: []*ast.FnDecl{{
			Name:       "lookup",
			ReturnType: &ast.TypeRef{Name: "Result"},
			Directives: []*ast.Directive{{Name: "native"}},
		}},
	}}}
	if names := collectNativeFunctionNames(result); !names["lookup"] {
		t.Fatalf("native function names = %#v", names)
	}

	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}}
	models := map[string]*ast.ModelDecl{"User": model}
	var b strings.Builder
	generateCompiledHandlers(&b, result, models)
	generateServiceFnHandlers(&b, result, models)
	generateRegisterServiceFns(&b, nil)
	writeSortedCrossModuleImports(&b, map[string]string{"user": "user_luxo"})
	generateBatchLoadHandlers(&b, nil)
	if got := collectBatchLoadModels(nil, nil); len(got) != 0 {
		t.Fatalf("batch models = %#v", got)
	}
	if got := remoteLoadCallsForResult(result); got != nil {
		t.Fatalf("remote load calls = %#v", got)
	}
	generateSelectedSQLFields(&b, model)
	writeAPIRegistration(&b, "getUser")
	if groups := collectComputedAggregateGroups(model, models, nil); len(groups) != 0 {
		t.Fatalf("computed aggregate groups = %#v", groups)
	}
	if _, _, ok := parseComputedAggregate("User", model.Fields[0]); ok {
		t.Fatal("plain field parsed as a computed aggregate")
	}
	features := &handlerFeatures{}
	scanStmtsForEmit(nil, features, "user")
	generateFederationResolvers(&b, result, []*ast.ModelDecl{model}, nil)
}

func TestDirectiveDurationRejectsMalformedValues(t *testing.T) {
	if arg := findCodegenDirectiveArg(nil, "missing", 0); arg.Value != nil {
		t.Fatalf("missing directive argument = %#v", arg)
	}
	tests := []*ast.Directive{
		{Name: "timeout"},
		{Name: "timeout", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "slow"}}}},
		{Name: "timeout", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Duration, Value: "forever"}}}},
	}
	for _, directive := range tests {
		if got, ok := directiveDuration(directive, "value", 0); ok || got != "" {
			t.Fatalf("directiveDuration(%#v) = %q, %v", directive, got, ok)
		}
	}
	if got, ok := directiveDuration(&ast.Directive{Args: []*ast.NamedArg{{
		Value: &ast.Literal{Kind: token.Duration, Value: "5ms"},
	}}}, "value", 0); !ok || got != "5 * time.Millisecond" {
		t.Fatalf("duration = %q, %v", got, ok)
	}
	if got, ok := directiveDuration(&ast.Directive{Args: []*ast.NamedArg{{
		Value: &ast.Literal{Kind: token.Int, Value: "5"},
	}}}, "value", 0); !ok || got != "5 * time.Second" {
		t.Fatalf("integer duration = %q, %v", got, ok)
	}
}

func TestBeforeSaveRejectsIncompleteExpressions(t *testing.T) {
	field := &ast.FieldDecl{Directives: []*ast.Directive{{Name: "beforeSave", Body: &ast.Block{
		Stmts: []ast.Stmt{&ast.AssignStmt{}, &ast.ExprStmt{}},
	}}}}
	assertInvalidBeforeSave(t, field)
	call := &ast.CallExpr{Func: &ast.Ident{Name: "normalize"}, Args: []*ast.NamedArg{
		{Value: &ast.BinaryExpr{Left: &ast.Ident{Name: "it"}, Op: "<-", Right: &ast.Literal{Kind: token.Int, Value: "1"}}},
	}}
	if got := compileFieldExpr(call, "value"); got != "" {
		t.Fatalf("unsupported argument emitted partial call: %q", got)
	}
}

func TestSelectedSQLFieldsSkipUnnumberedFields(t *testing.T) {
	var output strings.Builder
	defaultGenerator().generateSelectedSQLFields(&output, &ast.ModelDecl{
		Name: "User", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "unregistered", Type: &ast.TypeRef{Name: "String"}},
		},
	})
	if strings.Contains(output.String(), "unregistered") || strings.Contains(output.String(), "FieldMaskHas(fieldMask, 0)") {
		t.Fatalf("unnumbered field emitted selection: %q", output.String())
	}
}

func TestGenerateSQLColumnSelectorUsesDeclaredDatabaseFields(t *testing.T) {
	model := &ast.ModelDecl{
		Name: "Product",
		Fields: []*ast.FieldDecl{
			{Name: "sku", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
			{Name: "displayName", Type: &ast.TypeRef{Name: "String"}},
			{Name: "secret", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hidden"}}},
			{Name: "reviewCount", Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{}},
			{Name: "reviews", Type: &ast.TypeRef{Name: "Review", IsList: true}},
		},
	}

	var b strings.Builder
	defaultGenerator().generateSQLColumnSelector(&b, model, nil)
	code := b.String()
	for _, want := range []string{
		"func selectProductSQLColumns(fields []*selection.Field) []string",
		`case "sku":`,
		`cols = selection.WithColumn(cols, "\"sku\"")`,
		`case "displayName":`,
		`cols = selection.WithColumn(cols, "\"display_name\"")`,
		`case "reviews":`,
		`if !hasPrimaryKey { cols = append(cols, "\"sku\"") }`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("model SQL selector missing %q:\n%s", want, code)
		}
	}
	public, private, ok := strings.Cut(code, "func (*Product) loadSQLColumns")
	if !ok || !strings.Contains(private, `case "secret":`) {
		t.Fatal("missing business-only private selector", code)
	}
	for _, excluded := range []string{`case "secret":`, `case "reviewCount":`, `"id"`} {
		if strings.Contains(public, excluded) {
			t.Fatalf("model SQL selector contains non-database field %q:\n%s", excluded, code)
		}
	}
}

func TestGenerateSQLColumnSelectorIncludesSelectedRelationLocalKey(t *testing.T) {
	model := &ast.ModelDecl{
		Name: "TimeEntry",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "user", Type: &ast.TypeRef{Name: "User"}},
		},
	}

	var b strings.Builder
	defaultGenerator().generateSQLColumnSelector(&b, model, nil)
	code := b.String()
	for _, want := range []string{
		`case "user":`,
		`cols = selection.WithColumn(cols, "\"user_id\"")`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("selected relation dependency missing %q:\n%s", want, code)
		}
	}
}

func TestGenerateCRUDHandlersDoNotSelectUnrequestedRelationKeys(t *testing.T) {
	model := &ast.ModelDecl{
		Name:       "TimeEntry",
		Directives: []*ast.Directive{{Name: "crud"}},
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "user", Type: &ast.TypeRef{Name: "User"}},
		},
	}

	var b strings.Builder
	generateCRUDHandlers(&b, []*ast.ModelDecl{model}, nil, nil)
	code := b.String()
	if strings.Contains(code, `cols = ensureField(cols, "user_id")`) {
		t.Fatalf("CRUD handlers must select relation keys only when their relations are requested:\n%s", code)
	}
}

func TestCollectSelectionModelsIncludesExternalExtensionOnce(t *testing.T) {
	user := &ast.ModelDecl{Name: "User"}
	result := &semantic.Result{Files: []*ast.File{{Extends: []*ast.ExtendDecl{
		{Name: "User"},
		{Name: "Post", Fields: []*ast.FieldDecl{{Name: "title", Type: &ast.TypeRef{Name: "String"}}}},
	}}}}
	models := collectSelectionModels(result, []*ast.ModelDecl{user})
	if len(models) != 2 || models[0] != user || models[1].Name != "Post" {
		t.Fatalf("selection models = %#v", models)
	}
}

func crudDirective(args ...*ast.NamedArg) *ast.Directive {
	return &ast.Directive{
		Pos:  token.Position{File: "test.luxo", Line: 1, Col: 1},
		Name: "crud",
		Args: args,
	}
}

func TestGenerateBatchLoadHandlersUsesCanonicalListAndSelection(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:        map[string]int{"svc:batchLoad:User": 42},
		ModelFields: map[string]map[string]int{"User": {"id": 1, "name": 2, "posts": 3}},
	}})

	model := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
			{Name: "displayName", Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
		},
	}
	var b strings.Builder
	generator.generateBatchLoadHandlers(&b, []*ast.ModelDecl{model})
	code := b.String()

	if !strings.Contains(code, `ParamIntArray("keys")`) {
		t.Errorf("batch handler must decode the canonical list param:\n%s", code)
	}
	if !strings.Contains(code, `Name: "keys", Type: "Int", IsList: true`) {
		t.Errorf("batch handler metadata must describe a list param:\n%s", code)
	}
	if !strings.Contains(code, `fields := selectUserSQLColumns(req.Select)`) {
		t.Errorf("batch handler must map the decoded recursive selection to SQL columns:\n%s", code)
	}
	if !strings.Contains(code, `rows, err := app.DB.QueryIntBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys)`) {
		t.Errorf("batch handler must use the database key batch query and concrete scanner:\n%s", code)
	}
	if strings.Contains(code, `fieldMask := codec.SelectionMaskFields(req.FieldMask)`) {
		t.Errorf("batch handler must not flatten the recursive selection before resolving relation keys:\n%s", code)
	}
}

func TestGenerateBatchLoadHandlersSupportsUUID(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"svc:batchLoad:Account": 45}}})
	model := &ast.ModelDecl{
		Name: "Account",
		Fields: []*ast.FieldDecl{{
			Name: "id",
			Type: &ast.TypeRef{Name: "UUID"},
		}},
	}

	var b strings.Builder
	generator.generateBatchLoadHandlers(&b, []*ast.ModelDecl{model})
	code := b.String()
	for _, check := range []string{
		`ParamUUIDArray("keys")`,
		`app.DB.QueryUUIDBatch(ctx, scanAccount, "\"accounts\"", fields, "\"id\"", keys)`,
		`Name: "keys", Type: "UUID", IsList: true`,
	} {
		if !strings.Contains(code, check) {
			t.Errorf("UUID batch handler missing %q:\n%s", check, code)
		}
	}
}

func TestGenerateRemoteNamedLoadHandlers(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{remoteLoadCalls: map[string][]loadCallInfo{
		"user": {{
			modelName:    "User",
			argNames:     []string{"tenantId", "email"},
			argTypes:     []string{"int64", "string"},
			argTypeNames: []string{"Int", "String"},
		}},
	}}, IDs: StableIDs{
		APIs:        map[string]int{"svc:load:User:tenantId:email": 72},
		APIParams:   map[string]map[string]int{"svc:load:User:tenantId:email": {"tenantId": 4, "email": 7}},
		ModelFields: map[string]map[string]int{"User": {"id": 1, "tenantId": 2, "email": 3, "name": 4}},
	}})

	user := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "tenantId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "email", Type: &ast.TypeRef{Name: "String"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		},
	}
	result := &semantic.Result{Files: []*ast.File{{Name: "origin/user.luxo", Models: []*ast.ModelDecl{user}}}}
	code := string(generator.generateHandlerFile(result, "luxo", nil))
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("remote load handler generated invalid Go: %v\n%s", err, code)
	}
	checks := []string{
		"handleLoadUserByTenantIdAndEmail",
		`ParamIntArray("tenantId")`,
		`ParamStringArray("email")`,
		`fields := selectUserSQLColumns(req.Select)`,
		`fields = append(fields, "\"tenant_id\"")`,
		`fields = append(fields, "\"email\"")`,
		"groups[i] = lux.AllOf(",
		"lux.AnyOf(groups...)",
		`router.HandleInternal("svc:load:User:tenantId:email"`,
		`FieldID: 4, Name: "tenantId", Type: "Int", IsList: true`,
		`FieldID: 7, Name: "email", Type: "String", IsList: true`,
	}
	for _, check := range checks {
		if !strings.Contains(code, check) {
			t.Errorf("remote load handler missing %q:\n%s", check, code)
		}
	}
	if strings.Contains(code, "app.DB.QueryIntBatch(") || strings.Contains(code, "app.DB.QueryStringBatch(") {
		t.Fatal("composite remote load must preserve exact key tuples")
	}
}

func TestGenerateRemoteNamedLoadHandlersSkipsUnknownModel(t *testing.T) {
	var b strings.Builder
	generateRemoteNamedLoadHandlers(&b, &semantic.Result{}, nil, []loadCallInfo{{
		modelName:    "Missing",
		argNames:     []string{"id"},
		argTypes:     []string{"int64"},
		argTypeNames: []string{"Int"},
	}})
	if b.Len() != 0 {
		t.Fatalf("unknown model generated a remote loader:\n%s", b.String())
	}
}

func TestGenerateRemoteNamedLoadHandlerSingleSoftKey(t *testing.T) {
	model := &ast.ModelDecl{
		Name:       "User",
		Directives: []*ast.Directive{{Name: "soft"}},
		Fields: []*ast.FieldDecl{
			{Name: "email", Type: &ast.TypeRef{Name: "String"}},
			{Name: "orgId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "org", Type: &ast.TypeRef{Name: "Org"}},
			computedAggregateField("postCount", "Int", "count", &ast.Ident{Name: "posts"}),
		},
	}
	call := loadCallInfo{
		modelName:    "User",
		argNames:     []string{"email"},
		argTypes:     []string{"string"},
		argTypeNames: []string{"String"},
	}
	var b strings.Builder
	generateRemoteNamedLoadHandler(&b, model, call)
	out := b.String()
	for _, want := range []string{
		`app.DB.QueryStringBatch(ctx, scanUser, "\"users\"", fields, "\"email\"", emailKeys, lux.NewTimeField("\"deleted_at\"").IsNull())`,
		"resolveUserComputed(ctx, app, rows, req.FieldMask)",
		"resolveUserListRelations(ctx, app, rows, req.Select)",
		"key := row.Email",
		"key := emailKeys[i]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("single-key remote handler missing %q:\n%s", want, out)
		}
	}
}

func TestGenerateFederationResolversUsesCanonicalListAndSelection(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:        map[string]int{"svc:resolve:Post:userId": 43},
		ModelFields: map[string]map[string]int{"Post": {"id": 1, "userId": 2, "title": 3, "reviewCount": 4}},
	}})

	post := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "title", Type: &ast.TypeRef{Name: "String"}},
			{Name: "reviewCount", Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{Directives: []*ast.Directive{{Name: "count"}}}},
			{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "project", Type: &ast.TypeRef{Name: "Project"}},
		},
	}
	result := &semantic.Result{Files: []*ast.File{{
		Name:   "origin/post.luxo",
		Models: []*ast.ModelDecl{post},
		Extends: []*ast.ExtendDecl{{
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "invalid"},
				{Name: "remote", Type: &ast.TypeRef{Name: "Remote"}},
				{
					Name: "posts",
					Type: &ast.TypeRef{Name: "Post", IsList: true},
				},
			},
		}},
	}}}

	var b strings.Builder
	generator.generateFederationResolvers(&b, result, []*ast.ModelDecl{post}, nil)
	code := b.String()
	if !strings.Contains(code, `Name: "keys", Type: "Int", IsList: true`) {
		t.Errorf("resolver metadata must describe one canonical list param:\n%s", code)
	}
	if !strings.Contains(code, `readResolvePostByUserId(ctx, app, keys, req.Select, MaxRelationDepth)`) ||
		!strings.Contains(code, `fields := selectPostSQLColumns(selected)`) {
		t.Errorf("resolver must map the decoded recursive selection to SQL columns:\n%s", code)
	}
	if !strings.Contains(code, `fields = append(fields, "\"user_id\"")`) {
		t.Errorf("resolver must select its grouping key:\n%s", code)
	}
	if !strings.Contains(code, `app.DB.QueryIntBatch(ctx, scanPost, "\"posts\"", fields, "\"user_id\"", keys)`) {
		t.Errorf("resolver must use the database key batch method:\n%s", code)
	}
	if !strings.Contains(code, "resolvePostComputedFields(ctx, app, rows, selected)") ||
		!strings.Contains(code, "resolvePostListRelations(ctx, app, rows, selected, depth)") {
		t.Errorf("resolver must populate selected nested relations:\n%s", code)
	}
}

func TestGenerateFederationResolversUsesExtendedModelPrimaryKeyType(t *testing.T) {
	for _, sample := range []struct{ keyType, goType string }{
		{"String", "string"}, {"UUID", "uuid.UUID"},
	} {
		t.Run(sample.keyType, func(t *testing.T) {
			assertFederationResolverPrimaryKeyType(t, sample.keyType, sample.goType)
		})
	}
}

func assertFederationResolverPrimaryKeyType(t *testing.T, keyType, goType string) {
	t.Helper()
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModelIDType:  map[string]string{"Product": keyType},
		ModelIDField: map[string]string{"Product": "sku"},
	}, IDs: StableIDs{APIs: map[string]int{"svc:resolve:Review:productSku": 44}}})

	review := &ast.ModelDecl{
		Name: "Review",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "productSku", Type: &ast.TypeRef{Name: keyType}},
		},
	}
	result := &semantic.Result{Files: []*ast.File{{
		Name:   "origin/review.luxo",
		Models: []*ast.ModelDecl{review},
		Extends: []*ast.ExtendDecl{{
			Name: "Product",
			Fields: []*ast.FieldDecl{{
				Name: "reviews",
				Type: &ast.TypeRef{Name: "Review", IsList: true},
			}},
		}},
	}}}

	var b strings.Builder
	generator.generateFederationResolvers(&b, result, []*ast.ModelDecl{review}, nil)
	code := b.String()
	for _, want := range []string{
		`Param` + keyType + `Array("keys")`,
		`app.DB.Query` + keyType + `Batch(ctx, scanReview, "\"reviews\"", fields, "\"product_sku\"", keys)`,
		`groupResolvedReviewByProductSku(rows, len(keys))`,
		`make(map[` + goType + `][]*Review, size)`,
		`Name: "keys", Type: "` + keyType + `", IsList: true`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("custom primary-key resolver missing %q:\n%s", want, code)
		}
	}
}

func TestGenerateFederationResolversSkipsNullForeignKeys(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModelIDType:  map[string]string{"Product": "String"},
		ModelIDField: map[string]string{"Product": "sku"},
	}})

	review := &ast.ModelDecl{
		Name: "Review",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "productSku", Type: &ast.TypeRef{Name: "String", Nullable: true}},
		},
	}
	result := &semantic.Result{Files: []*ast.File{{
		Name:   "origin/review.luxo",
		Models: []*ast.ModelDecl{review},
		Extends: []*ast.ExtendDecl{{
			Name: "Product",
			Fields: []*ast.FieldDecl{{
				Name: "reviews",
				Type: &ast.TypeRef{Name: "Review", IsList: true},
			}},
		}},
	}}}

	var b strings.Builder
	generator.generateFederationResolvers(&b, result, []*ast.ModelDecl{review}, nil)
	code := b.String()
	for _, want := range []string{
		"fk := row.ProductSku",
		"if fk == nil { continue }",
		"grouped[*fk] = append(grouped[*fk], row)",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("nullable federation key handling missing %q:\n%s", want, code)
		}
	}
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("nullable federation resolver generated invalid Go: %v\n%s", err, code)
	}
}

func testModel(name string, directives []*ast.Directive, fields []*ast.FieldDecl) *ast.ModelDecl {
	return &ast.ModelDecl{
		Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
		Name:       name,
		Directives: directives,
		Fields:     fields,
	}
}

func testField(name, typeName string, directives ...*ast.Directive) *ast.FieldDecl {
	return &ast.FieldDecl{
		Pos:        token.Position{File: "test.luxo", Line: 1, Col: 1},
		Name:       name,
		Type:       &ast.TypeRef{Name: typeName},
		Directives: directives,
	}
}

func directive(name string) *ast.Directive {
	return &ast.Directive{Name: name}
}

func TestGenerateHandlerFileNoCrud(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", nil, []*ast.FieldDecl{
					testField("id", "Int"),
					testField("name", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src != nil {
		t.Fatal("should return nil when no @crud models")
	}
}

func TestGenerateHandlerFileAllCrud(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("name", "String"),
					testField("email", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	// Should have all 5 CRUD handlers
	for _, name := range []string{"handleGetUser", "handleListUsers", "handleCreateUser", "handleUpdateUser", "handleDeleteUser"} {
		if !strings.Contains(code, name) {
			t.Errorf("missing handler: %s", name)
		}
	}

	// Should have RegisterHandlers
	if !strings.Contains(code, "func RegisterHandlers") {
		t.Error("missing RegisterHandlers function")
	}

	// Should register all 5 APIs
	for _, api := range []string{"getUser", "listUsers", "createUser", "updateUser", "deleteUser"} {
		if !strings.Contains(code, `"`+api+`"`) {
			t.Errorf("missing API registration: %s", api)
		}
	}
}

func TestGenerateHandlerCrudOnlyGetList(t *testing.T) {
	onlyArg := &ast.NamedArg{
		Name: "only",
		Value: &ast.ListExpr{
			Items: []ast.Expr{
				&ast.Ident{Name: "get"},
				&ast.Ident{Name: "list"},
			},
		},
	}
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Post", []*ast.Directive{crudDirective(onlyArg)}, []*ast.FieldDecl{
					testField("id", "Int", directive("id")),
					testField("title", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	if !strings.Contains(code, "handleGetPost") {
		t.Error("should have getPost")
	}
	if !strings.Contains(code, "handleListPosts") {
		t.Error("should have listPosts")
	}
	if strings.Contains(code, "handleCreatePost") {
		t.Error("should NOT have createPost")
	}
	if strings.Contains(code, "handleDeletePost") {
		t.Error("should NOT have deletePost")
	}
}

func TestGenerateHandlerCrudExceptDelete(t *testing.T) {
	exceptArg := &ast.NamedArg{
		Name: "except",
		Value: &ast.ListExpr{
			Items: []ast.Expr{
				&ast.Ident{Name: "delete"},
			},
		},
	}
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective(exceptArg)}, []*ast.FieldDecl{
					testField("id", "Int", directive("id")),
					testField("name", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	if !strings.Contains(code, "handleGetUser") {
		t.Error("should have getUser")
	}
	if strings.Contains(code, "handleDeleteUser(") {
		t.Error("should NOT have deleteUser")
	}
}

func TestGenerateHandlerSoftDelete(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective(), {Name: "soft"}},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id")),
						testField("name", "String"),
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	if !strings.Contains(code, "SoftDelete") {
		t.Error("@soft model should use SoftDelete")
	}
}

func TestGenerateHandlerNullableField(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("name", "String"),
					{
						Name:       "avatar",
						Type:       &ast.TypeRef{Name: "String", Nullable: true},
						Directives: nil,
					},
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Nullable field should have HasParam check in create handler
	if !strings.Contains(code, `req.HasParam("avatar")`) {
		t.Error("nullable field should check HasParam in create handler")
	}
}

func TestGenerateHandlerImmutableField(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("email", "String", directive("immutable")),
					testField("name", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Update handler should NOT include immutable fields
	updatePart := code[strings.Index(code, "handleUpdateUser"):]
	if strings.Contains(updatePart, `"email"`) {
		t.Error("immutable field should be excluded from update handler")
	}
}

func TestPluralize(t *testing.T) {
	tests := []struct {
		input, want string
	}{
		{"User", "Users"},
		{"Post", "Posts"},
		{"Address", "Addresses"},
		{"Box", "Boxes"},
		{"Quiz", "Quizes"},
		{"Category", "Categories"},
	}
	for _, tt := range tests {
		got := ast.PluralModelName(tt.input)
		if got != tt.want {
			t.Errorf("ast.PluralModelName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestCrudOperationsNoArgs(t *testing.T) {
	m := testModel("User", []*ast.Directive{crudDirective()}, nil)
	ops := crudOperations(m)
	if len(ops) != 6 {
		t.Errorf("got %d ops, want 6", len(ops))
	}
}

func TestCrudOperationsNoCrud(t *testing.T) {
	m := testModel("User", nil, nil)
	ops := crudOperations(m)
	if ops != nil {
		t.Error("should return nil for non-crud model")
	}
}

func TestExtractListArgNonList(t *testing.T) {
	result := crudOperations(testModel("User", []*ast.Directive{crudDirective(&ast.NamedArg{
		Name:  "only",
		Value: &ast.Ident{Name: "get"},
	})}, nil))
	if result != nil {
		t.Error("should return nil for a non-list only argument")
	}
}

func TestCrudOperationsMultipleDirectives(t *testing.T) {
	// Model with multiple directives including @crud — tests the continue branch
	m := testModel("User", []*ast.Directive{
		{Name: "soft"},
		crudDirective(),
		{Name: "noTime"},
	}, nil)
	ops := crudOperations(m)
	if len(ops) != 6 {
		t.Errorf("got %d ops, want 6 (should skip non-crud directives)", len(ops))
	}
}

func TestCrudOperationsUnknownArg(t *testing.T) {
	// @crud with unknown arg (not only/except) falls through to default crudOps
	unknownArg := &ast.NamedArg{
		Name:  "unknown",
		Value: &ast.Ident{Name: "something"},
	}
	m := testModel("User", []*ast.Directive{crudDirective(unknownArg)}, nil)
	ops := crudOperations(m)
	if len(ops) != 6 {
		t.Errorf("got %d ops, want 6 (should fall through to default)", len(ops))
	}
}

func TestSkipHandlerFieldComputed(t *testing.T) {
	f := &ast.FieldDecl{
		Name:     "commentCount",
		Type:     &ast.TypeRef{Name: "Int"},
		Computed: &ast.ComputedField{},
	}
	if !skipHandlerField(f, nil) {
		t.Error("computed field should be skipped")
	}
}

func TestSkipHandlerFieldIDNoAuto(t *testing.T) {
	// id field with @id but without @auto should NOT be skipped
	f := &ast.FieldDecl{
		Name:       "id",
		Type:       &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "id"}},
	}
	if skipHandlerField(f, nil) {
		t.Error("id without @auto should not be skipped")
	}
}

func TestSkipHandlerFieldIDWithAuto(t *testing.T) {
	// id field with @auto should be skipped
	f := &ast.FieldDecl{
		Name:       "id",
		Type:       &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "auto"}},
	}
	if !skipHandlerField(f, nil) {
		t.Error("id with @auto should be skipped")
	}
}

func TestSkipHandlerFieldRelation(t *testing.T) {
	// Non-builtin, non-enum type is a relation → skipped
	f := &ast.FieldDecl{
		Name: "user",
		Type: &ast.TypeRef{Name: "User"},
	}
	if !skipHandlerField(f, nil) {
		t.Error("relation field should be skipped")
	}
}

func TestJSONFieldIsNotRelation(t *testing.T) {
	f := &ast.FieldDecl{Name: "metadata", Type: &ast.TypeRef{Name: "JSON"}}
	if isRelationField(f, nil) || skipHandlerField(f, nil) {
		t.Fatal("JSON is a built-in scalar field")
	}
}

func TestSkipHandlerFieldInternal(t *testing.T) {
	f := &ast.FieldDecl{
		Name:       "secret",
		Type:       &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{{Name: "internal"}},
	}
	if !skipHandlerField(f, nil) {
		t.Error("@internal field should be skipped")
	}
}

func TestSkipHandlerFieldNormal(t *testing.T) {
	// A normal field with no special directives should NOT be skipped
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
	}
	if skipHandlerField(f, nil) {
		t.Error("normal field should not be skipped")
	}
}

func TestSkipHandlerFieldEnumNotSkipped(t *testing.T) {
	// Enum fields are NOT relation fields, so should NOT be skipped
	enums := map[string]bool{"Role": true}
	f := &ast.FieldDecl{
		Name: "role",
		Type: &ast.TypeRef{Name: "Role"},
	}
	if skipHandlerField(f, enums) {
		t.Error("enum field should not be skipped")
	}
}

func TestIdGoTypeNoIdField(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("name", "String"),
	})
	if got := idGoType(m); got != "int64" {
		t.Errorf("idGoType = %q, want int64 (default)", got)
	}
}

func TestIdGoTypeUUID(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "UUID"),
		testField("name", "String"),
	})
	if got := idGoType(m); got != "uuid.UUID" {
		t.Errorf("idGoType = %q, want uuid.UUID", got)
	}
}

func TestIdGoTypeString(t *testing.T) {
	m := testModel("User", nil, []*ast.FieldDecl{
		testField("id", "String"),
		testField("name", "String"),
	})
	if got := idGoType(m); got != "string" {
		t.Errorf("idGoType = %q, want string", got)
	}
}

func TestParamMethodBool(t *testing.T) {
	if got := paramMethod("bool"); got != "Bool" {
		t.Errorf("paramMethod(bool) = %q, want Bool", got)
	}
}

func TestParamMethodFloat(t *testing.T) {
	if got := paramMethod("float64"); got != "Float" {
		t.Errorf("paramMethod(float64) = %q, want Float", got)
	}
}

func TestParamMethodDateTime(t *testing.T) {
	if got := paramMethod("time.Time"); got != "DateTime" {
		t.Errorf("paramMethod(time.Time) = %q, want DateTime", got)
	}
}

func TestParamMethodCustomType(t *testing.T) {
	// Native scalar types use concrete request readers.
	if got := paramMethod("uuid.UUID"); got != "UUID" {
		t.Errorf("paramMethod(uuid.UUID) = %q, want UUID", got)
	}
}

func TestParamMethodArrayTypes(t *testing.T) {
	if got := paramMethod("[]int64"); got != "IntArray" {
		t.Errorf("paramMethod([]int64) = %q, want IntArray", got)
	}
	if got := paramMethod("[]string"); got != "StringArray" {
		t.Errorf("paramMethod([]string) = %q, want StringArray", got)
	}
}

func TestGenerateHandlerEnumField(t *testing.T) {
	enums := map[string]bool{"Role": true}
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("role", "Role"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", enums)
	code := string(src)

	// Enum field should have cast: Role(roleValVal)
	if !strings.Contains(code, "Role(") {
		t.Errorf("enum field should be cast to enum type:\n%s", code)
	}
}

func TestGenerateHandlerUUIDId(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Token", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "UUID", directive("id"), directive("auto")),
					testField("value", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// UUID id should use ParamString
	if !strings.Contains(code, "ParamString") {
		t.Errorf("UUID id should use ParamString:\n%s", code)
	}
}

func TestGenerateHandlerBooleanField(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("active", "Boolean"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Boolean field should use ParamBool
	if !strings.Contains(code, "ParamBool") {
		t.Errorf("Boolean field should use ParamBool:\n%s", code)
	}
}

func TestGenerateHandlerHardDelete(t *testing.T) {
	// Test delete without @soft (hard delete path)
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id")),
						testField("name", "String"),
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Hard delete should use .Where().Delete()
	if strings.Contains(code, "SoftDelete") {
		t.Error("non-@soft model should NOT use SoftDelete")
	}
	if !strings.Contains(code, ".Delete(ctx)") {
		t.Error("should use .Delete(ctx)")
	}
}

func TestSkipHandlerFieldNilType(t *testing.T) {
	// Field with nil type should not panic in isRelationField
	f := &ast.FieldDecl{
		Name: "unknown",
		Type: nil,
	}
	// Should not be skipped (nil type → isRelationField returns false)
	if skipHandlerField(f, nil) {
		t.Error("nil-type field should not be skipped")
	}
}

func TestGenerateHandlerWithRelations(t *testing.T) {
	// Test get/list handlers with relation resolvers
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("name", "String"),
						{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Should have relation resolver function
	if !strings.Contains(code, "resolveUserRelations") {
		t.Errorf("should have relation resolver:\n%s", code)
	}
	// Get handler should call resolve
	if !strings.Contains(code, "resolveUserRelations(ctx, app, result, req.Select)") {
		t.Errorf("get handler should call resolveRelations:\n%s", code)
	}
}

func TestGenerateHandlerNullableRelation(t *testing.T) {
	// Nullable FK should generate nil check before Load
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Post",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("title", "String"),
						{Name: "userId", Type: &ast.TypeRef{Name: "Int", Nullable: true}},
						{Name: "user", Type: &ast.TypeRef{Name: "User", Nullable: true}},
					},
				),
				testModel("User",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("roleId", "Int"),
						{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Nullable FK should have nil check: if value.UserId != nil {
	if !strings.Contains(code, "if value.UserId != nil") {
		t.Errorf("nullable FK should have nil check before Load:\n%s", code)
	}
	// Should dereference the pointer: *value.UserId
	if !strings.Contains(code, "*value.UserId") {
		t.Errorf("nullable FK should dereference pointer in Load call:\n%s", code)
	}
	if !strings.Contains(code, "resolveUserRelations(traceCtx, app, result, f.Children, d-1)") {
		t.Errorf("nullable relation should recursively resolve selected child relations:\n%s", code)
	}
}

func TestNestedRelationResolverByShape(t *testing.T) {
	for _, nullable := range []bool{false, true} {
		for _, list := range []bool{false, true} {
			var output strings.Builder
			relation := Relation{FieldName: "targets", TargetName: "Target", LocalKey: "groupKey", RemoteKey: "groupKey", KeyGoType: "string", FKNullable: nullable, IsList: list}
			generateRelationResolver(&output, &ast.ModelDecl{Name: "Source"}, []Relation{relation}, map[string]bool{"Target": true})
			call := "resolveTargetRelations(traceCtx, app, result, f.Children, d-1)"
			if list {
				call = "resolveTargetListRelations(traceCtx, app, result, f.Children, d-1)"
			}
			if !strings.Contains(output.String(), call) {
				t.Fatalf("nullable=%v list=%v missing typed nested resolver %s: %s", nullable, list, call, output.String())
			}
		}
	}
}

func TestGenerateHandlerNonNullableRelation(t *testing.T) {
	// Non-nullable FK should NOT have nil check
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Post",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("title", "String"),
						testField("userId", "Int"),
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Non-nullable FK should NOT have nil check
	if strings.Contains(code, "if value.UserId != nil") {
		t.Errorf("non-nullable FK should NOT have nil check:\n%s", code)
	}
	// Should NOT dereference pointer
	if strings.Contains(code, "*value.UserId") {
		t.Errorf("non-nullable FK should NOT dereference:\n%s", code)
	}
	// Should directly pass value.UserId
	if !strings.Contains(code, "key := value.UserId") || !strings.Contains(code, "LoadAll(ctx, []int64{key}, f.Children)") {
		t.Errorf("should directly pass FK value:\n%s", code)
	}
}

func TestGenerateHandlerDefaultFieldValue(t *testing.T) {
	// Field with a default value should use HasParam in create handler
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					{
						Name:    "role",
						Type:    &ast.TypeRef{Name: "String"},
						Default: &ast.Literal{Value: "user"},
					},
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Field with default should have HasParam check
	if !strings.Contains(code, `req.HasParam("role")`) {
		t.Errorf("field with default should use HasParam:\n%s", code)
	}
}

func TestGenerateHandlerHiddenField(t *testing.T) {
	// @hidden fields should generate defaultCols excluding hidden fields
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("name", "String"),
						{Name: "password", Type: &ast.TypeRef{Name: "String"},
							Directives: []*ast.Directive{{Name: "hidden"}}},
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	// Should generate defaultUserCols
	if !strings.Contains(code, "defaultUserCols") {
		t.Errorf("should generate defaultCols for model with @hidden:\n%s", code)
	}
	// defaultCols should not contain password
	if strings.Contains(code, `"password"`) && strings.Contains(code, "defaultUserCols") {
		// check that password is not in the defaultCols var
		idx := strings.Index(code, "defaultUserCols")
		line := code[idx : idx+200]
		if strings.Contains(line, "password") {
			t.Errorf("defaultCols should not contain @hidden field password:\n%s", line)
		}
	}
}

func TestGenerateHandlerHashField(t *testing.T) {
	// @hash field should auto-hash in create handler
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("name", "String"),
						{Name: "password", Type: &ast.TypeRef{Name: "String"},
							Directives: []*ast.Directive{{Name: "hash"}}},
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	if !strings.Contains(code, "luxocrypto.HashPassword") {
		t.Errorf("@hash field should generate HashPassword call:\n%s", code)
	}
}

func TestGenerateHandlerNullableParam(t *testing.T) {
	// Nullable param should use & prefix in setter
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Post",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("title", "String"),
						{Name: "subtitle", Type: &ast.TypeRef{Name: "String", Nullable: true}},
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	if !strings.Contains(code, "_value := subtitleVal") || !strings.Contains(code, "builder.SetSubtitle(&_value)") {
		t.Errorf("nullable param should pass a branch-local pointer:\n%s", code)
	}
}

func TestNativeHandlersDecodeOptionalNullableStructure(t *testing.T) {
	param := &ast.ParamDecl{
		Name:    "payload",
		Type:    &ast.TypeRef{Name: "Payload", Nullable: true},
		Default: &ast.Literal{Kind: token.Null, Value: "null"},
	}
	var apiBuilder strings.Builder
	generateNativeAPIHandler(&apiBuilder, &ast.ApiDecl{
		Name:       "submit",
		Params:     []*ast.ParamDecl{param},
		Directives: []*ast.Directive{{Name: "native"}},
	}, nil, nil)
	if out := apiBuilder.String(); strings.Contains(out, `req.ParamJSON`) || !strings.Contains(out, "payload = nil") ||
		!strings.Contains(out, `req.ParamMessage("payload", true, true)`) {
		t.Fatalf("native API nullable parameter decoding missing:\n%s", out)
	}

	var serviceBuilder strings.Builder
	generateNativeServiceHandler(&serviceBuilder, &ast.FnDecl{
		Name:       "submit",
		Params:     []*ast.ParamDecl{param},
		Directives: []*ast.Directive{{Name: "native"}, {Name: "service"}},
	}, nil, nil)
	if out := serviceBuilder.String(); strings.Contains(out, `req.ParamJSON`) || !strings.Contains(out, "payload = nil") ||
		!strings.Contains(out, `req.ParamMessage("payload", true, true)`) {
		t.Fatalf("native service nullable parameter decoding missing:\n%s", out)
	}
}

func TestNativeHandlersApplyPrimitiveParameterDefaults(t *testing.T) {
	param := &ast.ParamDecl{
		Name:    "limit",
		Type:    &ast.TypeRef{Name: "Int"},
		Default: &ast.Literal{Kind: token.Int, Value: "20"},
	}
	var apiBuilder strings.Builder
	generateNativeAPIHandler(&apiBuilder, &ast.ApiDecl{
		Name:       "search",
		Params:     []*ast.ParamDecl{param},
		ReturnType: &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "native"}},
	}, nil, nil)

	var serviceBuilder strings.Builder
	generateNativeServiceHandler(&serviceBuilder, &ast.FnDecl{
		Name:       "searchRemote",
		Params:     []*ast.ParamDecl{param},
		ReturnType: &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "native"}, {Name: "service"}},
	}, nil, nil)
	for name, out := range map[string]string{"API": apiBuilder.String(), "service fn": serviceBuilder.String()} {
		if !strings.Contains(out, `var limit int64 = 20`) ||
			!strings.Contains(out, `if req.HasParam("limit")`) ||
			!strings.Contains(out, `_valueLimit, err := req.ParamInt("limit")`) ||
			!strings.Contains(out, `limit = _valueLimit`) {
			t.Errorf("%s handler does not apply the declared default:\n%s", name, out)
		}
	}
}

func TestGenerateHandlerEnumParam(t *testing.T) {
	// Enum param should cast to enum type
	result := &semantic.Result{
		Files: []*ast.File{{
			Enums: []*ast.EnumDecl{{Name: "Role", Values: []string{"ADMIN", "USER"}}},
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("name", "String"),
						{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
					},
				),
			},
		}},
	}
	enums := collectEnums(result)
	src := generateHandlerFile(result, "app", enums)
	code := string(src)

	if !strings.Contains(code, "Role(_roleValText)") || !strings.Contains(code, "_roleValEnum.IsValid()") {
		t.Errorf("enum param should cast to enum type:\n%s", code)
	}
}

// TestGenerateFilterParserAllTypes covers Float, DateTime, and Boolean
// branches of generateFilterParser.
func TestGenerateFilterParserAllTypes(t *testing.T) {
	filterDirective := &ast.Directive{Name: "filterable"}

	m := testModel("Event", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
		testField("id", "Int", directive("id"), directive("auto")),
		{Name: "score", Type: &ast.TypeRef{Name: "Float"}, Directives: []*ast.Directive{filterDirective}},
		{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}, Directives: []*ast.Directive{filterDirective}},
		{Name: "createdAt", Type: &ast.TypeRef{Name: "DateTime"}, Directives: []*ast.Directive{filterDirective}},
	})
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{m},
		}},
	}

	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	if !strings.Contains(code, "NewFloatField") {
		t.Errorf("missing NewFloatField in filter parser:\n%s", code)
	}
	if !strings.Contains(code, "NewBoolField") {
		t.Errorf("missing NewBoolField in filter parser:\n%s", code)
	}
	if !strings.Contains(code, "NewTimeField") {
		t.Errorf("missing NewTimeField in filter parser:\n%s", code)
	}
}

// TestGenerateFilterParserSkipsRelation ensures relation fields with @filterable
// are skipped (isRelationField returns true → continue).
func TestGenerateFilterParserSkipsRelation(t *testing.T) {
	filterDirective := &ast.Directive{Name: "filterable"}

	m := testModel("Post", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
		testField("id", "Int", directive("id"), directive("auto")),
		testField("title", "String", filterDirective),
		// relation field with @filterable — should be skipped
		{Name: "user", Type: &ast.TypeRef{Name: "User"}, Directives: []*ast.Directive{filterDirective}},
	})
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{m},
		}},
	}

	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	start := strings.Index(code, "func parsePostFilters")
	if start < 0 {
		t.Fatalf("missing generated filter parser:\n%s", code)
	}
	end := strings.Index(code[start:], "func parsePostSorters")
	if end < 0 {
		t.Fatalf("missing generated filter parser:\n%s", code)
	}
	filterCode := code[start : start+end]
	// "user" relation should not appear as a filter case.
	if strings.Contains(filterCode, `case "user"`) {
		t.Errorf("relation field should be skipped in filter parser:\n%s", code)
	}
}

// TestGenerateSorterParserHasSortableField ensures generateSorterParser emits
// a case for @sortable fields (covering the per-field emit branch at line 732).
func TestGenerateSorterParserHasSortableField(t *testing.T) {
	sortDirective := &ast.Directive{Name: "sortable"}

	m := testModel("Post", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
		testField("id", "Int", directive("id"), directive("auto")),
		{Name: "createdAt", Type: &ast.TypeRef{Name: "DateTime"}, Directives: []*ast.Directive{sortDirective}},
	})
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{m},
		}},
	}

	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	if !strings.Contains(code, `case "createdAt"`) {
		t.Errorf("missing sortable field case in sorter parser:\n%s", code)
	}
	if !strings.Contains(code, "created_at") {
		t.Errorf("missing snake_case column in sorter parser:\n%s", code)
	}
}

// TestSkipHandlerFieldNilTypeFalse ensures a field with nil type and no
// other skip conditions is NOT skipped (the unexercised branch in skipHandlerField
// where isAutoManaged, @internal, computed are all false but type is nil).
func TestSkipHandlerFieldNilTypeFalse(t *testing.T) {
	// A field with no directives and nil type — isAutoManaged=false, @internal=false,
	// computed=nil, and isRelationField returns false for nil Type.
	f := &ast.FieldDecl{
		Name: "freeField",
		Type: nil,
	}
	// Should NOT be skipped (nil type is not a relation).
	if skipHandlerField(f, nil) {
		t.Error("field with nil type and no skip conditions should not be skipped")
	}
}

// TestCollectInferredAPIsWithBody ensures APIs with a Body are excluded from
// the inferred list (covers the body-check branch at line 145).
func TestCollectInferredAPIsWithBody(t *testing.T) {
	body := &ast.Block{} // non-nil body
	result := &semantic.Result{
		Files: []*ast.File{{
			APIs: []*ast.ApiDecl{
				{Name: "withBody", Body: body},
				{Name: "noBody", Body: nil},
			},
		}},
	}
	_, apis := collectInferredAPIs(result)
	for _, a := range apis {
		if a.Body != nil {
			t.Errorf("API with Body should be excluded from inferred list: %s", a.Name)
		}
	}
	found := false
	for _, a := range apis {
		if a.Name == "noBody" {
			found = true
		}
	}
	if !found {
		t.Error("no-body API should be in inferred list")
	}
}

// TestGenerateHandlerWithInferredAPI exercises generateInferredHandlers
// (covering the non-nil inferAPI + ValidateInferredReturnType paths).
func TestGenerateHandlerWithInferredAPI(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("email", "String"),
				}),
			},
			APIs: []*ast.ApiDecl{
				{
					Name:   "getUserByEmail",
					Body:   nil,
					Params: []*ast.ParamDecl{{Name: "email", Type: &ast.TypeRef{Name: "String"}}},
				},
			},
		}},
	}
	src := generateHandlerFile(result, "app", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)
	if !strings.Contains(code, "handleGetUserByEmail") {
		t.Errorf("missing inferred handler:\n%s", code)
	}
}

// TestGenerateRegisterFuncWithInferredNames covers the inferred-names loop
// in generateRegisterFuncWithInferred (line 619).
func TestGenerateRegisterFuncWithInferredNames(t *testing.T) {
	var b strings.Builder
	models := []*ast.ModelDecl{
		testModel("User", []*ast.Directive{crudDirective()}, nil),
	}
	inferredNames := []string{"getUserByEmail", "listUsersByRole"}
	generateRegisterFuncWithInferred(&b, models, inferredNames, nil)
	out := b.String()

	if !strings.Contains(out, `"getUserByEmail"`) {
		t.Errorf("missing inferred handler registration for getUserByEmail:\n%s", out)
	}
	if !strings.Contains(out, `"listUsersByRole"`) {
		t.Errorf("missing inferred handler registration for listUsersByRole:\n%s", out)
	}
}

// TestGenerateFilterParserIntAndStringTypes covers the "Int" and "String"
// branches of generateFilterParser (lines 694-695 and 698-699).
func TestGenerateFilterParserIntAndStringTypes(t *testing.T) {
	filterDirective := &ast.Directive{Name: "filterable"}

	m := testModel("Article", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
		testField("id", "Int", directive("id"), directive("auto")),
		{Name: "views", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{filterDirective}},
		{Name: "title", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{filterDirective}},
	})
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{m},
		}},
	}

	src := generateHandlerFile(result, "app", nil)
	code := string(src)

	// Int @filterable → NewIntField
	if !strings.Contains(code, "NewIntField") {
		t.Errorf("missing NewIntField for Int @filterable field:\n%s", code)
	}
	// String @filterable → NewStringField
	if !strings.Contains(code, "NewStringField") {
		t.Errorf("missing NewStringField for String @filterable field:\n%s", code)
	}
}

// TestGenerateFilterParserDefaultBranch covers the default branch of the
// filter type switch (enum type → NewStringField). The enum must be passed via
// the enums map so isRelationField returns false.
func TestGenerateFilterParserDefaultBranch(t *testing.T) {
	filterDirective := &ast.Directive{Name: "filterable"}
	// "Status" is an enum — not a relation when enums map contains it.
	enums := map[string]bool{"Status": true}

	m := testModel("Post", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
		testField("id", "Int", directive("id"), directive("auto")),
		{Name: "status", Type: &ast.TypeRef{Name: "Status"}, Directives: []*ast.Directive{filterDirective}},
	})
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{m},
		}},
	}

	src := generateHandlerFile(result, "app", enums)
	code := string(src)

	// default branch → NewStringField
	if !strings.Contains(code, "NewStringField") {
		t.Errorf("default branch should use NewStringField for enum type:\n%s", code)
	}
}

// TestGenerateInferredHandlerWithReturnTypeWarning covers the warning branch in
// generateInferredHandlers when ValidateInferredReturnType returns a non-empty message.
func TestGenerateInferredHandlerRejectsIncompatibleContracts(t *testing.T) {
	// getUserByEmail but declared return type is [User] (wrong — get returns single, not list)
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", nil, []*ast.FieldDecl{
					testField("id", "Int"),
					testField("email", "String"),
				}),
			},
			APIs: []*ast.ApiDecl{
				{
					Name:       "getUserByEmail",
					ReturnType: &ast.TypeRef{Name: "User", IsList: true}, // wrong: list for "get"
					Params:     []*ast.ParamDecl{{Name: "email", Type: &ast.TypeRef{Name: "String"}}},
				},
			},
		}},
	}
	for _, reason := range []string{"incompatible return type", "unbounded inferred delete", "cannot combine @paginate"} {
		src, err := defaultGenerator().generateHandlerFileChecked(result, "app", nil, nil)
		if err == nil || !strings.Contains(err.Error(), reason) || src != nil {
			t.Errorf("expected %s before emitting any code, got %v (%d bytes)", reason, err, len(src))
		}
		result.Files[0].APIs[0] = &ast.ApiDecl{Name: "deleteUser"}
		if reason == "unbounded inferred delete" {
			result.Files[0].APIs[0] = &ast.ApiDecl{Name: "listTop5Users", Directives: []*ast.Directive{{Name: "paginate"}}}
		}
	}
}

// TestGenerateHandlerWithAuth verifies that @withAuth on model injects
// luvia.Identity auth guard into all CRUD handlers.
func TestGenerateHandlerWithAuth(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User",
					[]*ast.Directive{crudDirective(), {Name: "withAuth", Args: []*ast.NamedArg{{Name: "stores", Value: &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "id"}}}}}}},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("name", "String"),
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	// All CRUD handlers should have auth check
	if !strings.Contains(code, "luvia.Identity(ctx)") {
		t.Error("@withAuth model should inject luvia.Identity check")
	}
	if !strings.Contains(code, "errors.Unauthorized") {
		t.Error("@withAuth model should return errors.Unauthorized")
	}
	// Should import luvia
	if !strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux/luvia"`) {
		t.Error("should import luvia when @withAuth is used")
	}
}

func TestGenerateCRUDHandlerWithModelAuth(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Project",
					[]*ast.Directive{crudDirective(), {Name: "auth"}},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("name", "String"),
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)
	if got := strings.Count(code, "luvia.Identity(ctx)"); got != 6 {
		t.Errorf("@auth model should protect all 6 CRUD handlers, got %d guards", got)
	}
	if !strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux/luvia"`) {
		t.Error("should import luvia when a CRUD model uses @auth")
	}
}

// TestGenerateHandlerWithoutAuth verifies that models without @withAuth
// do NOT inject auth guards.
func TestGenerateHandlerWithoutAuth(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Post",
					[]*ast.Directive{crudDirective()},
					[]*ast.FieldDecl{
						testField("id", "Int", directive("id"), directive("auto")),
						testField("title", "String"),
					},
				),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	if strings.Contains(code, "luvia.Identity") {
		t.Error("model without @withAuth should NOT inject auth check")
	}
}

// TestGenerateCompiledAPIWithAuth verifies @auth on compiled API handlers.
func TestGenerateCompiledAPIWithAuth(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", nil, []*ast.FieldDecl{
					testField("id", "Int", directive("id")),
					testField("name", "String"),
				}),
			},
			APIs: []*ast.ApiDecl{
				{
					Name:       "updateProfile",
					Directives: []*ast.Directive{{Name: "auth"}},
					Params:     []*ast.ParamDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
					ReturnType: &ast.TypeRef{Name: "Boolean"},
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ReturnStmt{Value: &ast.Literal{Kind: token.True, Value: "true"}},
					}},
				},
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	if !strings.Contains(code, "luvia.Identity(ctx)") {
		t.Error("@auth API should inject luvia.Identity check")
	}
	if !strings.Contains(code, "errors.Unauthorized") {
		t.Error("@auth API should return errors.Unauthorized")
	}
}

// TestGenerateCompiledAPIWithoutAuth verifies compiled APIs without @auth
// do NOT inject auth guards.
func TestGenerateCompiledAPIWithoutAuth(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			APIs: []*ast.ApiDecl{
				{
					Name:       "register",
					ReturnType: &ast.TypeRef{Name: "Boolean"},
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ReturnStmt{Value: &ast.Literal{Kind: token.True, Value: "true"}},
					}},
				},
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	if strings.Contains(code, "luvia.Identity") {
		t.Error("API without @auth should NOT inject auth check")
	}
}

// --- writeAuthCheck ---

func TestWriteAuthCheckNilDirective(t *testing.T) {
	var b strings.Builder
	writeAuthCheck(&b, "\t")
	code := b.String()
	if !strings.Contains(code, "luvia.Identity(ctx)") {
		t.Error("should have identity check")
	}
	if !strings.Contains(code, "errors.Unauthorized") {
		t.Error("should have unauthorized check")
	}
	// Without directives, should NOT have _authorized
	if strings.Contains(code, "_authorized") {
		t.Error("nil directives should not add role/own checks")
	}
}

func TestWriteAuthCheckSingleRole(t *testing.T) {
	var b strings.Builder
	d := &ast.Directive{
		Name: "auth",
		Args: []*ast.NamedArg{
			{Value: &ast.Ident{Name: "Admin"}},
		},
	}
	writeAuthCheck(&b, "\t", d)
	code := b.String()
	if !strings.Contains(code, `identity.String("role") == "Admin"`) {
		t.Errorf("single role check missing:\n%s", code)
	}
	if !strings.Contains(code, "errors.Forbidden") {
		t.Error("should have forbidden check")
	}
}

func TestWriteAuthCheckMultipleRoles(t *testing.T) {
	var b strings.Builder
	d := &ast.Directive{
		Name: "auth",
		Args: []*ast.NamedArg{
			{Value: &ast.Ident{Name: "Admin"}},
			{Value: &ast.Ident{Name: "Moderator"}},
		},
	}
	writeAuthCheck(&b, "\t", d)
	code := b.String()
	if !strings.Contains(code, "switch identity.String(\"role\")") {
		t.Errorf("multi-role switch missing:\n%s", code)
	}
	if !strings.Contains(code, `case "Admin", "Moderator":`) {
		t.Errorf("roles must share one case so every role authorizes:\n%s", code)
	}
}

func TestWriteAuthCheckOwn(t *testing.T) {
	var b strings.Builder
	d := &ast.Directive{
		Name: "auth",
		Args: []*ast.NamedArg{
			{Name: "own", Value: &ast.Literal{Value: "userId"}},
		},
	}
	writeAuthCheck(&b, "\t", d)
	code := b.String()
	if !strings.Contains(code, `req.ParamInt("userId")`) {
		t.Errorf("own param check missing:\n%s", code)
	}
	if !strings.Contains(code, `identity.Get("id").Int64()`) {
		t.Errorf("own identity check missing:\n%s", code)
	}
}

func TestWriteAuthCheckOwnIdent(t *testing.T) {
	var b strings.Builder
	d := &ast.Directive{
		Name: "auth",
		Args: []*ast.NamedArg{
			{Name: "own", Value: &ast.Ident{Name: "id"}},
		},
	}
	writeAuthCheck(&b, "\t", d)
	code := b.String()
	if !strings.Contains(code, `req.ParamInt("id")`) {
		t.Errorf("own ident check missing:\n%s", code)
	}
}

func TestWriteAuthCheckPermission(t *testing.T) {
	var b strings.Builder
	d := &ast.Directive{
		Name: "auth",
		Args: []*ast.NamedArg{
			{Name: "permission", Value: &ast.LambdaExpr{
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.ExprStmt{Expr: &ast.BinaryExpr{
						Left: &ast.MemberExpr{
							Object: &ast.Ident{Name: "my"},
							Field:  "role",
						},
						Op:    "==",
						Right: &ast.Literal{Kind: token.String, Value: "SUPER"},
					}},
				}},
			}},
		},
	}
	writeAuthCheck(&b, "\t", d)
	code := b.String()
	if !strings.Contains(code, `valid && value == "SUPER"`) {
		t.Errorf("permission expression missing:\n%s", code)
	}
}

func TestWriteAuthCheckRoleAndOwn(t *testing.T) {
	var b strings.Builder
	d := &ast.Directive{
		Name: "auth",
		Args: []*ast.NamedArg{
			{Value: &ast.Ident{Name: "Admin"}},
			{Name: "own", Value: &ast.Literal{Value: "userId"}},
		},
	}
	writeAuthCheck(&b, "\t", d)
	code := b.String()
	if !strings.Contains(code, `identity.String("role") == "Admin"`) {
		t.Errorf("role check missing:\n%s", code)
	}
	if !strings.Contains(code, `req.ParamInt("userId")`) {
		t.Errorf("own check missing:\n%s", code)
	}
}

// --- compilePermissionExpr ---

func TestCompilePermissionExprRejectsVariableNameAsText(t *testing.T) {
	expr := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
		Op:    "==",
		Right: &ast.Ident{Name: "ADMIN"},
	}
	got := compilePermissionExpr(expr)
	if got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestCompilePermissionExprMemberMember(t *testing.T) {
	// my.role == Enum.VALUE
	expr := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
		Op:    "!=",
		Right: &ast.MemberExpr{Object: &ast.Ident{Name: "Role"}, Field: "BANNED", EnumConstant: true},
	}
	got := compilePermissionExpr(expr)
	if got != `func() bool { value, valid := identity.Get("role").String(); return valid && value != "BANNED" }()` {
		t.Fatalf("got %q", got)
	}
}

func TestCompilePermissionExprNonBinary(t *testing.T) {
	got := compilePermissionExpr(&ast.Ident{Name: "foo"})
	if got != "" {
		t.Fatalf("non-binary should return empty, got %q", got)
	}
}

func TestCompilePermissionExprLeftNotMember(t *testing.T) {
	expr := &ast.BinaryExpr{
		Left:  &ast.Ident{Name: "foo"},
		Op:    "==",
		Right: &ast.Literal{Value: "bar"},
	}
	got := compilePermissionExpr(expr)
	if got != "" {
		t.Fatalf("non-member left should return empty, got %q", got)
	}
}

func TestCompilePermissionExprLeftNotMy(t *testing.T) {
	expr := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "other"}, Field: "role"},
		Op:    "==",
		Right: &ast.Literal{Value: "x"},
	}
	got := compilePermissionExpr(expr)
	if got != "" {
		t.Fatalf("non-my left should return empty, got %q", got)
	}
}

func TestCompilePermissionExprRightUnsupported(t *testing.T) {
	expr := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
		Op:    "==",
		Right: &ast.CallExpr{Func: &ast.Ident{Name: "foo"}},
	}
	got := compilePermissionExpr(expr)
	if got != "" {
		t.Fatalf("unsupported right should return empty, got %q", got)
	}
}

// --- bodyContains* ---

func TestBodyContainsAwait(t *testing.T) {
	if bodyContainsAwait(nil) {
		t.Error("nil block should return false")
	}
	block := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.Ident{Name: "x"}}}}}},
	}}
	if !bodyContainsAwait(block) {
		t.Error("should detect await")
	}
	block2 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.Ident{Name: "x"}},
	}}
	if bodyContainsAwait(block2) {
		t.Error("should not detect await in non-await stmt")
	}
	// Non-ExprStmt
	block3 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ReturnStmt{Value: &ast.Ident{Name: "x"}},
	}}
	if bodyContainsAwait(block3) {
		t.Error("non-ExprStmt should return false")
	}
}

func transactionCallFixture() *ast.CallExpr {
	return &ast.CallExpr{
		Func: &ast.Ident{Name: "transaction"},
		Args: []*ast.NamedArg{{Value: &ast.LambdaExpr{Body: &ast.Block{}}}},
	}
}

func TestBodyContainsTransaction(t *testing.T) {
	if bodyContainsTransaction(nil) {
		t.Error("nil block should return false")
	}
	// ExprStmt with transaction call
	block := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: transactionCallFixture()},
	}}
	if !bodyContainsTransaction(block) {
		t.Error("should detect transaction ExprStmt")
	}
	// ValStmt with transaction call
	block2 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "result", Value: transactionCallFixture()},
	}}
	if !bodyContainsTransaction(block2) {
		t.Error("should detect transaction ValStmt")
	}
	// A declared function called transaction can take zero arguments.
	call := &ast.CallExpr{Func: &ast.Ident{Name: "transaction"}}
	if bodyContainsTransaction(&ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: call}}}) {
		t.Error("ordinary function call introduced a database dependency")
	}
	// ExprStmt with non-transaction call
	block3 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{
			Func: &ast.Ident{Name: "other"},
		}},
	}}
	if bodyContainsTransaction(block3) {
		t.Error("should not detect non-transaction")
	}
	// Non-ident func in call
	block4 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "x"}, Field: "transaction"},
		}},
	}}
	if bodyContainsTransaction(block4) {
		t.Error("member expr func should not match")
	}
	// ValStmt with non-call value
	block5 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "x", Value: &ast.Ident{Name: "y"}},
	}}
	if bodyContainsTransaction(block5) {
		t.Error("non-call val should not match")
	}
	// ValStmt with non-ident func
	block6 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "x", Value: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "x"}, Field: "y"},
		}},
	}}
	if bodyContainsTransaction(block6) {
		t.Error("val with member func should not match")
	}
}

func TestBodyContainsTemplateString(t *testing.T) {
	if bodyContainsTemplateString(nil) {
		t.Error("nil block should return false")
	}
	// ValStmt with TemplateString
	block := &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "msg", Value: &ast.TemplateString{Parts: []ast.Expr{}}},
	}}
	if !bodyContainsTemplateString(block) {
		t.Error("should detect template in val")
	}
	// ReturnStmt with TemplateString
	block2 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ReturnStmt{Value: &ast.TemplateString{Parts: []ast.Expr{}}},
	}}
	if !bodyContainsTemplateString(block2) {
		t.Error("should detect template in return")
	}
	// ReturnStmt with nil value
	block3 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ReturnStmt{},
	}}
	if bodyContainsTemplateString(block3) {
		t.Error("nil return value should not match")
	}
	// Non-matching stmt types
	block4 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.Ident{Name: "x"}},
	}}
	if bodyContainsTemplateString(block4) {
		t.Error("non-matching should return false")
	}
}

// --- writeAPIRegistration ---

func TestWriteAPIRegistration(t *testing.T) {
	// ID = 0 → early return
	generator := mustNewGenerator(t, GeneratorConfig{})
	var b strings.Builder
	generator.writeAPIRegistration(&b, "noApi")
	if b.Len() != 0 {
		t.Error("zero ID should produce no output")
	}

	// With ID and params
	generator.ids.APIs = map[string]int{"getUser": 5}
	generator.ids.APIParams = map[string]map[string]int{
		"getUser": {"id": 2, "name": 1},
	}
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{
		"getUser": {"id": "Int", "name": "String"},
	})
	b.Reset()
	generator.writeAPIRegistration(&b, "getUser")
	code := b.String()
	if !strings.Contains(code, `Register("getUser", 5)`) {
		t.Errorf("missing Register call:\n%s", code)
	}
	if !strings.Contains(code, `RegisterParams("getUser"`) {
		t.Errorf("missing RegisterParams:\n%s", code)
	}
	if !strings.Contains(code, `"Int"`) {
		t.Errorf("missing type Int:\n%s", code)
	}
	if strings.Index(code, `Name: "name"`) > strings.Index(code, `Name: "id"`) {
		t.Errorf("parameters are not sorted by field ID:\n%s", code)
	}

	generator.ids.APIParams["getUser"] = map[string]int{"ids": 2}
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{"getUser": {"ids": "[UUID]?"}})
	b.Reset()
	generator.writeAPIRegistration(&b, "getUser")
	if code := b.String(); !strings.Contains(code, `Type: "UUID", FieldID: 2, IsList: true, Nullable: true`) {
		t.Errorf("missing list metadata:\n%s", code)
	}

	generator.ids.APIParams["getUser"] = map[string]int{"input": 3}
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{"getUser": {"input": "CreateUserInput"}})
	b.Reset()
	generator.writeAPIRegistration(&b, "getUser")
	if code := b.String(); !strings.Contains(code, `Type: "Model", TypeName: "CreateUserInput", FieldID: 3`) {
		t.Errorf("missing structured type metadata:\n%s", code)
	}

	generator.ids.APIParams["getUser"] = map[string]int{"id": 1, "removed": 9}
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{"getUser": {"id": "Int"}})
	b.Reset()
	generator.writeAPIRegistration(&b, "getUser")
	if code := b.String(); strings.Contains(code, `Name: "removed"`) {
		t.Errorf("stale lock-file params must not be registered:\n%s", code)
	}
}

func TestWriteAPIRegistrationReservedOutput(t *testing.T) {
	for _, count := range []int{2, 8, 9} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			const name = "svc:lookup"
			ids := make(map[string]int, count)
			types := make(map[string]string, count)
			var want strings.Builder
			fmt.Fprintf(&want, "\tif err := router.Registry.Register(%q, 73); err != nil { return err }\n", name)
			fmt.Fprintf(&want, "\tif err := router.Registry.RegisterParams(%q, []api.ParamMeta{\n", name)
			for id := 1; id <= count; id++ {
				field := fmt.Sprintf("input%d", count-id)
				ids[field] = id
				types[field] = "[Int]?"
				fmt.Fprintf(&want, "\t\t{Name: %q, Type: \"Int\", FieldID: %d, IsList: true, Nullable: true},\n", field, id)
			}
			want.WriteString("\t}); err != nil { return err }\n")
			generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
				APIs:      map[string]int{name: 73},
				APIParams: map[string]map[string]int{name: ids},
			}})
			generator.requestParams = requestParamDeclarations(map[string]map[string]string{name: types})

			var output strings.Builder
			allocations := testing.AllocsPerRun(20, func() {
				output.Reset()
				output.Grow(want.Len())
				generator.writeAPIRegistration(&output, name)
			})
			if output.String() != want.String() {
				t.Fatalf("registered output changed:\n%s", output.String())
			}
			limit := 1.0 // The reserved output buffer.
			if count > 8 {
				limit++ // The larger sort workspace.
			}
			if allocations > limit {
				t.Fatalf("allocations = %g, want at most %g", allocations, limit)
			}
		})
	}
}

func TestWriteRegistryRouteFormatsGoLiterals(t *testing.T) {
	name := strings.Repeat("空", 70) + "\"`\\\n"
	var output strings.Builder
	defaultGenerator().writeRegistryRoute(&output, name, -841)
	want := fmt.Sprintf("\tif err := router.Registry.Register(%q, %d); err != nil { return err }\n", name, -841)
	if output.String() != want {
		t.Fatalf("route output differs:\n%s", output.String())
	}
}

func TestWriteAPIRegistrationLongIdentifiers(t *testing.T) {
	name := "service:lookup" + strings.Repeat("x", 128)
	field := "input" + strings.Repeat("y", 128)
	model := "Entry" + strings.Repeat("Z", 128)
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{name: 273},
		APIParams: map[string]map[string]int{name: {field: 5, "id": 1}},
	}})
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{
		name: {field: "[" + model + "]?", "id": "Int"},
	})
	var result strings.Builder
	generator.writeAPIRegistration(&result, name)
	want := fmt.Sprintf("\tif err := router.Registry.Register(%q, 273); err != nil { return err }\n", name) +
		fmt.Sprintf("\tif err := router.Registry.RegisterParams(%q, []api.ParamMeta{\n", name) +
		"\t\t{Name: \"id\", Type: \"Int\", FieldID: 1},\n" +
		fmt.Sprintf("\t\t{Name: %q, Type: \"Model\", TypeName: %q, FieldID: 5, IsList: true, Nullable: true},\n", field, model) +
		"\t}); err != nil { return err }\n"
	if result.String() != want {
		t.Fatalf("registered output changed:\n%s", result.String())
	}
}

func TestWriteAPIRegistrationNoParams(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{APIs: map[string]int{"ping": 1}}})

	var b strings.Builder
	generator.writeAPIRegistration(&b, "ping")
	code := b.String()
	if !strings.Contains(code, `Register("ping", 1)`) {
		t.Errorf("missing Register:\n%s", code)
	}
	if strings.Contains(code, "RegisterParams") {
		t.Error("no params should skip RegisterParams")
	}
}

func TestWriteAPIRegistrationNamedEnums(t *testing.T) {
	for _, name := range []string{"echoState", "svc:echoState"} {
		generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
			APIs:      map[string]int{name: 5},
			APIParams: map[string]map[string]int{name: {"value": 1, "values": 2, "input": 3}},
		}})
		generator.requestParams = requestParamDeclarations(map[string]map[string]string{name: {"value": "State", "values": "[State]?", "input": "Input"}})
		var b strings.Builder
		if strings.HasPrefix(name, "svc:") {
			generator.generateRegisterServiceFns(&b, []string{"echoState"}, map[string]bool{"State": true})
		} else {
			generator.writeAPIRegistration(&b, name, map[string]bool{"State": true})
		}
		for _, want := range []string{
			`Name: "value", Type: "Enum", TypeName: "State", FieldID: 1`,
			`Name: "values", Type: "Enum", TypeName: "State", FieldID: 2, IsList: true, Nullable: true`,
			`Name: "input", Type: "Model", TypeName: "Input", FieldID: 3`,
		} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("%s missing %s:\n%s", name, want, b.String())
			}
		}
	}
}

func TestCompiledCRUDOverrideRegistersEnumMetadataOnce(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"getTask": 1},
		APIParams: map[string]map[string]int{"getTask": {"state": 1}},
	}})
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{"getTask": {"state": "State"}})
	model := &ast.ModelDecl{Name: "Task", Directives: []*ast.Directive{{Name: "crud"}}}
	var output strings.Builder
	generator.generateRegisterFuncWithInferred(&output, []*ast.ModelDecl{model}, []string{"getTask"}, nil, map[string]bool{"State": true})
	if strings.Count(output.String(), `router.Handle("getTask",`) != 1 {
		t.Fatalf("compiled CRUD override registered multiple times:\n%s", output.String())
	}
	if !strings.Contains(output.String(), `Name: "state", Type: "Enum", TypeName: "State", FieldID: 1`) {
		t.Fatalf("compiled CRUD override lost enum metadata:\n%s", output.String())
	}
}

// --- paramMethod ---

func TestParamMethod(t *testing.T) {
	tests := []struct {
		goType string
		want   string
	}{
		{"int64", "Int"},
		{"float64", "Float"},
		{"string", "String"},
		{"time.Time", "DateTime"},
		{"bool", "Bool"},
		{"[]int64", "IntArray"},
		{"[]string", "StringArray"},
		{"CustomType", ""},
		{"map[string]any", ""},
	}
	for _, tt := range tests {
		if got := paramMethod(tt.goType); got != tt.want {
			t.Errorf("paramMethod(%q) = %q, want %q", tt.goType, got, tt.want)
		}
	}
}

// TestGenerateCompiledHandlers covers the compiled-handler path where api.Body != nil
// and @native is not set, exercising generateCompiledHandlers lines 91-94.
func TestGenerateCompiledHandlers(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("name", "String"),
				}),
			},
			APIs: []*ast.ApiDecl{
				{
					Name: "myCompiledApi",
					Body: &ast.Block{Stmts: []ast.Stmt{}}, // non-nil body, no @native
				},
			},
		}},
	}

	src := generateHandlerFile(result, "app", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)
	// The compiled handler should register "myCompiledApi"
	if !strings.Contains(code, "myCompiledApi") {
		t.Errorf("compiled API should be registered:\n%s", code)
	}
}

// ─── generateParamSet: nullable enum ────────────────────────────────────────

func TestGenerateParamSetNullableEnum(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "role",
		Type: &ast.TypeRef{Name: "Role", Nullable: true},
	}
	enums := map[string]bool{"Role": true}
	generateParamSet(&b, f, "SetRole", "\t\t", enums)
	out := b.String()
	if !strings.Contains(out, "ParamString") {
		t.Fatalf("nullable enum should use ParamString, got:\n%s", out)
	}
	if !strings.Contains(out, "roleValEnum") {
		t.Fatalf("nullable enum should create enum tmp var, got:\n%s", out)
	}
	if !strings.Contains(out, "_value := roleVal") || !strings.Contains(out, "builder.SetRole(&_value)") {
		t.Fatalf("nullable enum should allocate its setter pointer only in the non-null branch, got:\n%s", out)
	}
}

// ─── generateParamSet: custom JSON type ─────────────────────────────────────

func TestGenerateParamSetCustomType(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "metadata",
		Type: &ast.TypeRef{Name: "JSON"},
	}
	generateParamSet(&b, f, "SetMetadata", "\t\t", nil)
	out := b.String()
	if !strings.Contains(out, "ParamRawJSON") {
		t.Fatalf("JSON should use its raw document reader, got:\n%s", out)
	}
}

// ─── writeHandlerImports: all features enabled ──────────────────────────────

func TestWriteHandlerImportsPatternAndStandaloneTransaction(t *testing.T) {
	var output strings.Builder
	model := &ast.ModelDecl{Name: "User", Directives: []*ast.Directive{{Name: "crud"}}, Fields: []*ast.FieldDecl{
		{Name: "name", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "pattern"}}},
	}}
	writeHandlerImports(&output, &semantic.Result{}, []*ast.ModelDecl{model}, handlerFeatures{}, false)
	if !strings.Contains(output.String(), `"regexp"`) {
		t.Fatalf("pattern validator omitted regexp: %s", output.String())
	}
	output.Reset()
	writeHandlerImports(&output, &semantic.Result{}, nil, handlerFeatures{hasTransaction: true}, false)
	if !strings.Contains(output.String(), `"`+DriverPG.DriverImport()+`"`) {
		t.Fatalf("standalone transaction omitted driver: %s", output.String())
	}
}

func TestWriteHandlerImportsAllFeatures(t *testing.T) {
	var b strings.Builder
	models := []*ast.ModelDecl{
		{
			Name:       "User",
			Directives: []*ast.Directive{{Name: "crud"}},
			Fields: []*ast.FieldDecl{
				{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
			},
		},
	}
	result := &semantic.Result{Files: []*ast.File{{}}}
	writeHandlerImports(&b, result, models, handlerFeatures{hasOrGroups: true, hasSortable: true, hasAwait: true, hasTransaction: true, hasTemplateStr: true, hasAuth: true}, true)
	out := b.String()
	if !strings.Contains(out, `"strconv"`) {
		t.Fatalf("hasOrGroups should add strconv import, got:\n%s", out)
	}
	if !strings.Contains(out, `"strings"`) {
		t.Fatalf("hasSortable should add strings import, got:\n%s", out)
	}
	if !strings.Contains(out, "errgroup") {
		t.Fatalf("hasAwait should add errgroup import, got:\n%s", out)
	}
	if !strings.Contains(out, "luvia") {
		t.Fatalf("hasAuth should add luvia import, got:\n%s", out)
	}
	if !strings.Contains(out, "luxocrypto") {
		t.Fatalf("hash model should add luxocrypto import, got:\n%s", out)
	}
}

func TestWriteHandlerImportsDecimalFromGeneratedBody(t *testing.T) {
	var b strings.Builder
	writeHandlerImports(&b, &semantic.Result{}, nil, handlerFeatures{}, false, "value := decimal.Zero")
	if out := b.String(); !strings.Contains(out, `"github.com/shopspring/decimal"`) {
		t.Fatalf("generated decimal use did not add import:\n%s", out)
	}
}

// ─── writeHandlerImports: hash only when CRUD has write ops ──────

func TestWriteHandlerImportsNoHashWithoutWriteOps(t *testing.T) {
	var b strings.Builder
	result := &semantic.Result{Files: []*ast.File{{}}}
	// Model has @hash but CRUD only has get/list (no create/update) — no luxocrypto needed
	models := []*ast.ModelDecl{{
		Name: "User",
		Directives: []*ast.Directive{{
			Name: "crud",
			Args: []*ast.NamedArg{{
				Name:  "only",
				Value: &ast.ListExpr{Items: []ast.Expr{&ast.Ident{Name: "get"}, &ast.Ident{Name: "list"}}},
			}},
		}},
		Fields: []*ast.FieldDecl{
			{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
		},
	}}
	writeHandlerImports(&b, result, models, handlerFeatures{}, true)
	out := b.String()
	if strings.Contains(out, "luxocrypto") {
		t.Fatalf("read-only CRUD with @hash should not add luxocrypto, got:\n%s", out)
	}
}

func TestWriteHandlerImportsUsesGeneratedBody(t *testing.T) {
	var b strings.Builder
	result := &semantic.Result{Files: []*ast.File{{}}}
	body := "func handle() { _, _ = luxocrypto.HashPassword(password) }"
	writeHandlerImports(&b, result, nil, handlerFeatures{hasEmit: true}, false, body)
	out := b.String()
	if !strings.Contains(out, "luxocrypto") {
		t.Fatalf("generated crypto reference should add import, got:\n%s", out)
	}
	if strings.Contains(out, `"fmt"`) || strings.Contains(out, `"strings"`) {
		t.Fatalf("unused imports should not be inferred from declarations, got:\n%s", out)
	}
}

func TestScanModelsForHash_NoCrud(t *testing.T) {
	// Model without @crud — should not trigger hash import
	models := []*ast.ModelDecl{{
		Name: "Config",
		Fields: []*ast.FieldDecl{
			{Name: "secret", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hash"}}},
		},
	}}
	if scanModelsForHash(models) {
		t.Error("model without @crud should not trigger hash import")
	}
}

func TestScanModelsForHash_CrudNoHash(t *testing.T) {
	// CRUD model without @hash — should not trigger
	models := []*ast.ModelDecl{{
		Name:       "Post",
		Directives: []*ast.Directive{{Name: "crud"}},
		Fields: []*ast.FieldDecl{
			{Name: "title", Type: &ast.TypeRef{Name: "String"}},
		},
	}}
	if scanModelsForHash(models) {
		t.Error("CRUD model without @hash should not trigger hash import")
	}
}

func TestScanForTimeImport_FnDurationParam(t *testing.T) {
	// fn with Duration param — should trigger time import
	result := &semantic.Result{Files: []*ast.File{{
		Functions: []*ast.FnDecl{{
			Name:   "sleep",
			Params: []*ast.ParamDecl{{Name: "d", Type: &ast.TypeRef{Name: "Duration"}}},
		}},
	}}}
	if !scanForTimeImport(result, nil) {
		t.Error("fn with Duration param should trigger time import")
	}
}

func TestScanForTimeImport_ApiDateTimeParam(t *testing.T) {
	// API with DateTime param — does NOT need time import (uses int64 Unix timestamp internally)
	result := &semantic.Result{Files: []*ast.File{{
		APIs: []*ast.ApiDecl{{
			Name:   "listByDate",
			Params: []*ast.ParamDecl{{Name: "since", Type: &ast.TypeRef{Name: "DateTime"}}},
		}},
	}}}
	if scanForTimeImport(result, nil) {
		t.Error("DateTime param should NOT trigger time import (uses ParamDateTime, no explicit time.Time)")
	}
}

func TestScanForTimeImport_ApiDurationParam(t *testing.T) {
	// API with Duration param — needs time import (time.Duration type in generated code)
	result := &semantic.Result{Files: []*ast.File{{
		APIs: []*ast.ApiDecl{{
			Name:   "delay",
			Params: []*ast.ParamDecl{{Name: "d", Type: &ast.TypeRef{Name: "Duration"}}},
		}},
	}}}
	if !scanForTimeImport(result, nil) {
		t.Error("Duration param should trigger time import")
	}
}

// ─── detectHandlerFeatures: sortable field ──────────────────────────────────

func TestDetectHandlerFeaturesSortable(t *testing.T) {
	models := []*ast.ModelDecl{
		{
			Name: "Post",
			Fields: []*ast.FieldDecl{
				{Name: "title", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "sortable"}}},
			},
		},
	}
	f := detectHandlerFeatures(&semantic.Result{}, models, nil, nil)
	if !f.hasSortable {
		t.Fatal("should detect sortable field")
	}
}

// ─── detectHandlerFeatures: withAuth on model ───────────────────────────────

func TestDetectHandlerFeaturesWithAuth(t *testing.T) {
	models := []*ast.ModelDecl{
		{
			Name:       "User",
			Directives: []*ast.Directive{{Name: "withAuth"}},
		},
	}
	f := detectHandlerFeatures(&semantic.Result{}, models, nil, nil)
	if !f.hasAuth {
		t.Fatal("should detect withAuth")
	}
}

// --- fn @service ---

func TestGenerateServiceFnHandler(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("name", "String"),
					testField("score", "Float"),
				}),
			},
			Functions: []*ast.FnDecl{
				{
					Name: "getUserScore",
					Params: []*ast.ParamDecl{
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
					},
					ReturnType: &ast.TypeRef{Name: "Float"},
					Directives: []*ast.Directive{{Name: "service"}},
					Body: &ast.Block{
						Stmts: []ast.Stmt{
							&ast.ReturnStmt{Value: &ast.Literal{Kind: token.Float, Value: "1.5"}},
						},
					},
				},
			},
		}},
	}

	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	// Should have fn handler
	if !strings.Contains(code, "_handleService_getUserScore") {
		t.Error("missing fn @service handler: _handleService_getUserScore")
	}

	// Should have RegisterServiceFns
	if !strings.Contains(code, "func RegisterServiceFns") {
		t.Error("missing RegisterServiceFns function")
	}

	// Should register with svc: prefix
	if !strings.Contains(code, `"svc:getUserScore"`) {
		t.Error("missing svc: prefix in registration")
	}
}

func TestGenerateNativeServiceFnHandler(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Functions: []*ast.FnDecl{
				{
					Name: "processPayment",
					Params: []*ast.ParamDecl{
						{Name: "orderId", Type: &ast.TypeRef{Name: "Int"}},
					},
					ReturnType: &ast.TypeRef{Name: "Boolean"},
					Directives: []*ast.Directive{{Name: "native"}, {Name: "service"}},
					// Body is nil for @native
				},
			},
		}},
	}

	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file for @native @service fn")
	}
	code := string(src)

	// Should have native handler delegating to Resolver
	if !strings.Contains(code, "_handleService_processPayment") {
		t.Error("missing @native @service handler")
	}
	if !strings.Contains(code, "app.Resolver.ProcessPayment") {
		t.Error("missing NativeResolver delegation")
	}
	if !strings.Contains(code, `"svc:processPayment"`) {
		t.Error("missing svc: prefix")
	}
}

func TestNativeAPIHandler(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/monitoring.luxo",
			Models: []*ast.ModelDecl{
				testModel("MetricBucket", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
				}),
			},
			APIs: []*ast.ApiDecl{
				{
					Name:       "getDashboardOverview",
					Directives: []*ast.Directive{{Name: "native"}, {Name: "auth"}},
					Params: []*ast.ParamDecl{
						{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "startTime", Type: &ast.TypeRef{Name: "DateTime"}},
						{Name: "endTime", Type: &ast.TypeRef{Name: "DateTime"}},
					},
					ReturnType: &ast.TypeRef{Name: "DashboardOverview"},
				},
				{
					Name:       "getErrorBreakdown",
					Directives: []*ast.Directive{{Name: "native"}},
					Params: []*ast.ParamDecl{
						{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}},
					},
					ReturnType: &ast.TypeRef{Name: "ErrorBreakdown", IsList: true},
				},
				{
					Name:       "countActiveUsers",
					Directives: []*ast.Directive{{Name: "native"}},
					ReturnType: &ast.TypeRef{Name: "Int"},
				},
			},
		}},
	}

	code := string(generateHandlerFile(result, "luxo", nil))

	// Handler functions
	if !strings.Contains(code, "handleGetDashboardOverview(app *App)") {
		t.Error("missing native API handler for getDashboardOverview")
	}
	if !strings.Contains(code, "handleGetErrorBreakdown(app *App)") {
		t.Error("missing native API handler for getErrorBreakdown")
	}

	// @auth check
	if !strings.Contains(code, "luvia.Identity(ctx)") {
		t.Error("@auth native API should have identity check")
	}

	// Resolver delegation
	if !strings.Contains(code, "app.Resolver.GetDashboardOverview(ctx") {
		t.Error("should delegate to Resolver")
	}

	// Scalar return encoding
	if !strings.Contains(code, "codec.AppendSvarint(req.Buf.B, result)") {
		t.Error("Int return should use AppendSvarint")
	}

	// Struct return encoding
	if !strings.Contains(code, "result.WriteLuxo(req.Buf, req.FieldMask)") {
		t.Error("struct return should use WriteLuxo")
	}

	// List of struct return — columnar (the wire protocol for ALL list
	// responses; Luvia's BinaryListToJSON reads columnar)
	if !strings.Contains(code, "WriteColumnarErrorBreakdown(req.Buf, result, req.FieldMask)") {
		t.Error("list of type should encode columnar")
	}
	if strings.Contains(code, "result[i].WriteLuxo(req.Buf, req.FieldMask)") {
		t.Error("list of struct must NOT be row-wise — Luvia can't decode it")
	}

	// Registration in RegisterHandlers
	if !strings.Contains(code, `router.HandleLocal("getDashboardOverview"`) {
		t.Error("native API should be registered in RegisterHandlers")
	}
	if !strings.Contains(code, `router.HandleLocal("getErrorBreakdown"`) {
		t.Error("native API should be registered in RegisterHandlers")
	}
}

func TestNativeAPIHandlerModelList(t *testing.T) {
	// Native and compiled model lists share references without a per-response adapter.
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
				}),
			},
			APIs: []*ast.ApiDecl{{
				Name:       "topUsers",
				Directives: []*ast.Directive{{Name: "native"}},
				ReturnType: &ast.TypeRef{Name: "User", IsList: true},
			}},
		}},
	}

	code := string(generateHandlerFile(result, "luxo", nil))
	if strings.Contains(code, "_ptrs") {
		t.Errorf("model list should not build pointer slice adapter:\n%s", code)
	}
	if !strings.Contains(code, "WriteColumnarUser(req.Buf, result, req.FieldMask)") {
		t.Errorf("model list should encode columnar via pointer slice:\n%s", code)
	}
}

func TestNativeAPIHandlerReturnTypes(t *testing.T) {
	tests := []struct {
		retType  *ast.TypeRef
		contains string
	}{
		{&ast.TypeRef{Name: "Float"}, "codec.AppendFixed64"},
		{&ast.TypeRef{Name: "String"}, "codec.AppendString"},
		{&ast.TypeRef{Name: "Boolean"}, "codec.AppendBool"},
	}
	for _, tt := range tests {
		var b strings.Builder
		generateNativeAPIHandler(&b, &ast.ApiDecl{
			Name:       "test",
			Directives: []*ast.Directive{{Name: "native"}},
			ReturnType: tt.retType,
		}, nil, nil)
		if !strings.Contains(b.String(), tt.contains) {
			t.Errorf("return type %s should contain %q, got:\n%s", tt.retType.Name, tt.contains, b.String())
		}
	}
}

func TestNativeAPIHandlerListPrimitive(t *testing.T) {
	var b strings.Builder
	generateNativeAPIHandler(&b, &ast.ApiDecl{
		Name:       "getIds",
		Directives: []*ast.Directive{{Name: "native"}},
		ReturnType: &ast.TypeRef{Name: "Int", IsList: true},
	}, nil, nil)
	code := b.String()
	if !strings.Contains(code, "codec.AppendArrayHeader(req.Buf.B, len(result))") {
		t.Errorf("[Int] should use the checked unsigned count prefix:\n%s", code)
	}
	if !strings.Contains(code, "codec.AppendSvarint(req.Buf.B, v)") {
		t.Errorf("[Int] should encode each element with AppendSvarint:\n%s", code)
	}

	var b2 strings.Builder
	generateNativeAPIHandler(&b2, &ast.ApiDecl{
		Name:       "getNames",
		Directives: []*ast.Directive{{Name: "native"}},
		ReturnType: &ast.TypeRef{Name: "String", IsList: true},
	}, nil, nil)
	if !strings.Contains(b2.String(), "codec.AppendString(req.Buf.B, v)") {
		t.Errorf("[String] should encode each element with AppendString:\n%s", b2.String())
	}

	var b3 strings.Builder
	generateNativeAPIHandler(&b3, &ast.ApiDecl{
		Name:       "getRatios",
		Directives: []*ast.Directive{{Name: "native"}},
		ReturnType: &ast.TypeRef{Name: "Float", IsList: true},
	}, nil, nil)
	if !strings.Contains(b3.String(), "codec.AppendFixed64(req.Buf.B, v)") {
		t.Errorf("[Float] should encode each element with AppendFixed64:\n%s", b3.String())
	}

	var b4 strings.Builder
	generateNativeAPIHandler(&b4, &ast.ApiDecl{
		Name:       "getFlags",
		Directives: []*ast.Directive{{Name: "native"}},
		ReturnType: &ast.TypeRef{Name: "Boolean", IsList: true},
	}, nil, nil)
	if !strings.Contains(b4.String(), "codec.AppendBool(req.Buf.B, v)") {
		t.Errorf("[Boolean] should encode each element with AppendBool:\n%s", b4.String())
	}
}

func TestNativeAPIHandlerAdvancedScalarReturns(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{"DateTime", "codec.AppendDateTime(req.Buf.B, result)"},
		{"Duration", "codec.AppendSvarint(req.Buf.B, int64(result))"},
		{"UUID", "codec.AppendUUID(req.Buf.B, result)"},
		{"Decimal", "codec.AppendString(req.Buf.B, lux.FormatDecimal(result))"},
		{"Bytes", "codec.AppendBytes(req.Buf.B, result)"},
		{"JSON", "codec.AppendJSON(req.Buf.B, result)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			generateNativeAPIHandler(&b, &ast.ApiDecl{
				Name:       "value",
				Directives: []*ast.Directive{{Name: "native"}},
				ReturnType: &ast.TypeRef{Name: tt.name},
			}, nil, nil)
			if got := b.String(); !strings.Contains(got, tt.want) {
				t.Fatalf("%s return missing %q:\n%s", tt.name, tt.want, got)
			}
		})
	}
}

func TestNativeServiceHandlerNoReturn(t *testing.T) {
	var b strings.Builder
	generateNativeServiceHandler(&b, &ast.FnDecl{
		Name:       "purge",
		Directives: []*ast.Directive{{Name: "native"}, {Name: "service"}},
		// no ReturnType
	}, nil, nil)
	code := b.String()
	if !strings.Contains(code, "err := app.Resolver.Purge(ctx)") {
		t.Errorf("void native function should only return an error:\n%s", code)
	}
	if strings.Contains(code, "result") {
		t.Errorf("void native function must not create a result value:\n%s", code)
	}
}

func TestServiceFnNotRegisteredWithoutAnnotation(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/user.luxo",
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective()}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
				}),
			},
			Functions: []*ast.FnDecl{
				{
					Name:       "internalHelper",
					Params:     []*ast.ParamDecl{},
					ReturnType: &ast.TypeRef{Name: "Int"},
					Body: &ast.Block{
						Stmts: []ast.Stmt{
							&ast.ReturnStmt{Value: &ast.Literal{Kind: token.Int, Value: "42"}},
						},
					},
					// No @service directive
				},
			},
		}},
	}

	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Internal fn without @service should NOT be registered
	if strings.Contains(code, "svc:internalHelper") {
		t.Error("fn without @service should not be registered as RPC")
	}
	// Should NOT have RegisterServiceFns (no service fns)
	if strings.Contains(code, "RegisterServiceFns") {
		t.Error("no service fns, should not generate RegisterServiceFns")
	}
}

func TestGenerateCompiledFunctionsEmptyDoesNotAllocate(t *testing.T) {
	var b strings.Builder
	g := defaultGenerator()
	result := &semantic.Result{}
	allocations := testing.AllocsPerRun(100, func() {
		g.generateCompiledFunctions(&b, result, nil, nil, nil, nil, nil)
	})
	if allocations != 0 || b.Len() != 0 {
		t.Fatalf("empty functions allocated %v times and wrote %d bytes", allocations, b.Len())
	}
}

func TestGenerateLocalCompiledFunction(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/task/task.luxo",
		Functions: []*ast.FnDecl{
			{
				Name:       "doubleScore",
				Params:     []*ast.ParamDecl{{Name: "score", Type: &ast.TypeRef{Name: "Int"}}},
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.BinaryExpr{
					Left: &ast.Ident{Name: "score"}, Op: "*", Right: &ast.Literal{Kind: token.Int, Value: "2"},
				}}}},
			},
			{
				Name:       "implicitDouble",
				Params:     []*ast.ParamDecl{{Name: "score", Type: &ast.TypeRef{Name: "Int"}}},
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.BinaryExpr{
					Left: &ast.Ident{Name: "score"}, Op: "*", Right: &ast.Literal{Kind: token.Int, Value: "2"},
				}}}},
			},
			{
				Name:   "prepareCalculation",
				Params: []*ast.ParamDecl{{Name: "score", Type: &ast.TypeRef{Name: "Int"}}},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ValStmt{
					Name: "doubled", Value: &ast.BinaryExpr{
						Left: &ast.Ident{Name: "score"}, Op: "*", Right: &ast.Literal{Kind: token.Int, Value: "2"},
					},
				}}},
			},
			{Name: "recordCalculation", Body: &ast.Block{}},
		},
		APIs: []*ast.ApiDecl{{
			Name:       "calculateScore",
			Params:     []*ast.ParamDecl{{Name: "score", Type: &ast.TypeRef{Name: "Int"}}},
			ReturnType: &ast.TypeRef{Name: "Int"},
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "recordCalculation"}}},
				&ast.ExprStmt{Expr: &ast.CallExpr{
					Func: &ast.Ident{Name: "doubleScore"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "score"}}},
				}},
				&ast.ReturnStmt{Value: &ast.CallExpr{
					Func: &ast.Ident{Name: "doubleScore"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "score"}}},
				}},
			}},
		}},
	}}}

	code := string(generateHandlerFile(result, "generated", nil))
	for _, want := range []string{
		"func (app *App) doubleScore(ctx context.Context, score int64) (_value int64, err error)",
		"func (app *App) implicitDouble(ctx context.Context, score int64) (_value int64, err error)",
		"func (app *App) prepareCalculation(ctx context.Context, score int64) error",
		"func (app *App) recordCalculation(ctx context.Context) error",
		"return score * 2, nil",
		"doubled := score * 2",
		"if err := app.recordCalculation(ctx); err != nil",
		"if err != nil",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("compiled function output missing %q:\n%s", want, code)
		}
	}
	if strings.Contains(code, `router.Handle("doubleScore"`) || strings.Contains(code, `"svc:doubleScore"`) {
		t.Fatalf("local compiled function must not be registered as an API or RPC handler:\n%s", code)
	}
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("compiled function output is invalid Go: %v\n%s", err, code)
	}
	runGeneratedProtocolPackage(t, code, localCompiledFunctionAssertions)
}

const localCompiledFunctionAssertions = `package generated
import("context";"encoding/json";"strconv";"testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec")
type App struct{}
func TestCompiledLocalCalls(t *testing.T){
 app:=&App{};ctx:=context.Background()
 for _,score:=range []int64{-7,0,21}{
  for _,call:=range []func(context.Context,int64)(int64,error){app.doubleScore,app.implicitDouble}{
   got,err:=call(ctx,score);if err!=nil||got!=score*2{t.Fatalf("local call score=%d got=%d err=%v",score,got,err)}
  }
  if err:=app.prepareCalculation(ctx,score);err!=nil{t.Fatal(err)}
  if err:=app.recordCalculation(ctx);err!=nil{t.Fatal(err)}
  req:=&api.Request{Params:map[string]json.RawMessage{"score":json.RawMessage(strconv.AppendInt(nil,score,10))},Buf:&api.ResponseBuf{}}
  if err:=handleCalculateScore(app)(ctx,req);err!=nil{t.Fatal(err)}
  dec:=codec.NewDecoder(req.Buf.B);if got:=dec.ReadInt();got!=score*2{t.Fatalf("handler score=%d got=%d",score,got)};if err:=dec.Finish();err!=nil{t.Fatal(err)}
 }
}
`

func TestCompiledFunctionsPropagateClientSelectionTransitively(t *testing.T) {
	result := analyzePermissionFixture(t, `
model User @noTime { id: Int @id name: String }
fn loadUser(id: Int): User? { return User.where(id: id).first() }
fn getUser(id: Int): User? { return loadUser(id) }
api findUser(id: Int): User? { return getUser(id) }`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	code := string(generateHandlerFile(result, "luxo", nil))
	for _, want := range []string{
		"func (app *App) loadUser(ctx context.Context, _select []*selection.Field, id int64)",
		"func (app *App) getUser(ctx context.Context, _select []*selection.Field, id int64)",
		".Select(selectUserSQLColumns(_select)...)",
		"var _argument1 int64 = id",
		"app.loadUser(ctx, _select, _argument1)",
		"var _argument2 int64 = id",
		"app.getUser(ctx, req.Select, _argument2)",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("selection-aware function output missing %q:\n%s", want, code)
		}
	}
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("selection-aware function output is invalid Go: %v\n%s", err, code)
	}
}

func TestCompiledFunctionGoTypePreservesModelPointers(t *testing.T) {
	models := map[string]*ast.ModelDecl{"Project": {Name: "Project"}}
	tests := []struct {
		name string
		ref  *ast.TypeRef
		want string
	}{
		{name: "nil", want: "any"},
		{name: "scalar list", ref: &ast.TypeRef{Name: "Int", IsList: true}, want: "[]int64"},
		{name: "model", ref: &ast.TypeRef{Name: "Project"}, want: "*Project"},
		{name: "model list", ref: &ast.TypeRef{Name: "Project", IsList: true}, want: "[]*Project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := compiledFunctionGoType(tt.ref, models); got != tt.want {
				t.Fatalf("compiledFunctionGoType() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCompiledFunctionCallsNativeFunction(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/task/task.luxo",
		Functions: []*ast.FnDecl{
			{
				Name: "loadBaseScore",
				Params: []*ast.ParamDecl{
					{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "adjustment", Type: &ast.TypeRef{Name: "Int"}, Default: &ast.Literal{Kind: token.Int, Value: "4"}},
				},
				ReturnType: &ast.TypeRef{Name: "Result", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
				Directives: []*ast.Directive{{Name: "native"}},
			},
			{
				Name:       "evaluateDefaultScore",
				Params:     []*ast.ParamDecl{{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}}},
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.UnaryExpr{
					Op: "?", Value: &ast.CallExpr{
						Func: &ast.Ident{Name: "loadBaseScore"}, Args: []*ast.NamedArg{{Name: "projectId", Value: &ast.Ident{Name: "projectId"}}},
					},
				}}}},
			},
			{
				Name:       "evaluateScore",
				Params:     []*ast.ParamDecl{{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}}},
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.BinaryExpr{
					Left: &ast.UnaryExpr{Op: "?", Value: &ast.CallExpr{
						Func: &ast.Ident{Name: "loadBaseScore"}, Args: []*ast.NamedArg{
							{Name: "adjustment", Value: &ast.Literal{Kind: token.Int, Value: "3"}},
							{Name: "projectId", Value: &ast.Ident{Name: "projectId"}},
						},
					}},
					Op: "+", Right: &ast.Literal{Kind: token.Int, Value: "1"},
				}}}},
			},
		},
		APIs: []*ast.ApiDecl{{
			Name:       "releaseScore",
			Params:     []*ast.ParamDecl{{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}}},
			ReturnType: &ast.TypeRef{Name: "Int"},
			Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
				Func: &ast.Ident{Name: "evaluateScore"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "projectId"}}},
			}}}},
		}},
	}}}

	code := string(generateHandlerFile(result, "luxo", nil))
	for _, want := range []string{
		"func (app *App) evaluateScore(ctx context.Context, projectId int64) (_value int64, err error)",
		"_result2, err := app.Resolver.LoadBaseScore(ctx, _argument1, 4)",
		"_result2, err := app.Resolver.LoadBaseScore(ctx, _argument1, 3)",
		"return _result2 + 1, nil",
		"_result2, err := app.evaluateScore(ctx, _argument1)",
		"req.Buf.B = codec.AppendSvarint(req.Buf.B, _result2)",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("compiled/native function interaction missing %q:\n%s", want, code)
		}
	}
	if strings.Contains(code, "func (app *App) loadBaseScore") {
		t.Fatalf("@native function must not receive a generated Luxo body:\n%s", code)
	}
	nativeCode := string(GenerateNativeFile(result, "luxo"))
	if !strings.Contains(nativeCode, "LoadBaseScore(ctx context.Context, projectId int64, adjustment int64) (int64, error)") {
		t.Fatalf("@native function interface does not match the compiled call boundary:\n%s", nativeCode)
	}
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("compiled/native function output is invalid Go: %v\n%s", err, code)
	}
}

func TestCompiledFunctionCallOrdersNamedArgumentsAndDefaults(t *testing.T) {
	defaultCount := &ast.Literal{Kind: token.Int, Value: "2"}
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/task/task.luxo",
		Functions: []*ast.FnDecl{{
			Name: "formatScore",
			Params: []*ast.ParamDecl{
				{Name: "label", Type: &ast.TypeRef{Name: "String"}},
				{Name: "count", Type: &ast.TypeRef{Name: "Int"}, Default: defaultCount},
			},
			ReturnType: &ast.TypeRef{Name: "String"},
			Body:       &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.Ident{Name: "label"}}}},
		}},
		APIs: []*ast.ApiDecl{
			{
				Name:       "formatDefaultScore",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
					Func: &ast.Ident{Name: "formatScore"}, Args: []*ast.NamedArg{{Name: "label", Value: &ast.Literal{Kind: token.String, Value: "task"}}},
				}}}},
			},
			{
				Name:       "formatNamedScore",
				ReturnType: &ast.TypeRef{Name: "String"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
					Func: &ast.Ident{Name: "formatScore"},
					Args: []*ast.NamedArg{
						{Name: "count", Value: &ast.Literal{Kind: token.Int, Value: "9"}},
						{Name: "label", Value: &ast.Literal{Kind: token.String, Value: "task"}},
					},
				}}}},
			},
		},
	}}}

	code := string(generateHandlerFile(result, "luxo", nil))
	for _, want := range []string{
		`app.formatScore(ctx, "task", 2)`,
		`app.formatScore(ctx, "task", 9)`,
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("compiled function arguments missing %q:\n%s", want, code)
		}
	}
}

func TestCompiledFunctionCallBuildsStableNullableDefault(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Functions: []*ast.FnDecl{{
			Name: "normalizeLabel",
			Params: []*ast.ParamDecl{{
				Name:    "label",
				Type:    &ast.TypeRef{Name: "String", Nullable: true},
				Default: &ast.Literal{Kind: token.String, Value: "ready"},
			}},
			ReturnType: &ast.TypeRef{Name: "Boolean"},
			Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.BinaryExpr{
				Left: &ast.Ident{Name: "label"}, Op: "!=", Right: &ast.Literal{Kind: token.Null, Value: "null"},
			}}}},
		}},
		APIs: []*ast.ApiDecl{{
			Name:       "label",
			ReturnType: &ast.TypeRef{Name: "Boolean"},
			Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
				Func: &ast.Ident{Name: "normalizeLabel"},
			}}}},
		}},
	}}}

	code := string(generateHandlerFile(result, "luxo", nil))
	if !strings.Contains(code, `var _default1 string = "ready"`) ||
		!strings.Contains(code, `app.normalizeLabel(ctx, &_default1)`) {
		t.Fatalf("nullable function default must have a stable pointer:\n%s", code)
	}
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("compiled nullable default is invalid Go: %v\n%s", err, code)
	}
}

func TestPropagateSelectionFunctionsHandlesCycles(t *testing.T) {
	selectionFunctions := map[string]bool{"leaf": true}
	callers := map[string][]string{
		"leaf":   {"middle"},
		"middle": {"leaf", "root"},
	}

	propagateSelectionFunctions(selectionFunctions, callers)

	for _, name := range []string{"leaf", "middle", "root"} {
		if !selectionFunctions[name] {
			t.Errorf("selection was not propagated to %q", name)
		}
	}
}

func TestCompiledAndNativeFunctionsPreserveVariadicABI(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/task/task.luxo",
		Functions: []*ast.FnDecl{
			{
				Name: "nativeSum",
				Params: []*ast.ParamDecl{{
					Name: "values", Type: &ast.TypeRef{Name: "Int"}, Spread: true,
				}},
				ReturnType: &ast.TypeRef{Name: "Result", TypeArgs: []*ast.TypeRef{{Name: "Int"}}},
				Directives: []*ast.Directive{{Name: "native"}},
			},
			{
				Name: "sumReleaseScores",
				Params: []*ast.ParamDecl{{
					Name: "values", Type: &ast.TypeRef{Name: "Int"}, Spread: true,
				}},
				ReturnType: &ast.TypeRef{Name: "Int"},
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.UnaryExpr{
					Op: "?", Value: &ast.CallExpr{Func: &ast.Ident{Name: "nativeSum"}, Args: []*ast.NamedArg{
						{Value: &ast.Literal{Kind: token.Int, Value: "1"}},
						{Value: &ast.Literal{Kind: token.Int, Value: "2"}},
						{Value: &ast.Literal{Kind: token.Int, Value: "3"}},
					}},
				}}}},
			},
		},
		APIs: []*ast.ApiDecl{{
			Name:       "releaseScore",
			ReturnType: &ast.TypeRef{Name: "Int"},
			Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
				Func: &ast.Ident{Name: "sumReleaseScores"}, Args: []*ast.NamedArg{
					{Value: &ast.Literal{Kind: token.Int, Value: "4"}},
					{Value: &ast.Literal{Kind: token.Int, Value: "5"}},
				},
			}}}},
		}},
	}}}

	handler := string(generateHandlerFile(result, "luxo", nil))
	nativeResolver := string(GenerateNativeFile(result, "luxo"))
	for _, expected := range []string{
		"func (app *App) sumReleaseScores(ctx context.Context, values ...int64)",
		"app.Resolver.NativeSum(ctx, 1, 2, 3)",
		"app.sumReleaseScores(ctx, 4, 5)",
	} {
		if !strings.Contains(handler, expected) {
			t.Errorf("generated variadic function boundary is missing %q:\n%s", expected, handler)
		}
	}
	if !strings.Contains(nativeResolver, "NativeSum(ctx context.Context, values ...int64) (int64, error)") {
		t.Errorf("generated native variadic interface is invalid:\n%s", nativeResolver)
	}
}

func TestCompiledCodePropagatesVoidNativeFunctionErrors(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/task/task.luxo",
		Functions: []*ast.FnDecl{
			{
				Name: "recordAudit",
				Params: []*ast.ParamDecl{{
					Name: "action", Type: &ast.TypeRef{Name: "String"},
				}},
				Directives: []*ast.Directive{{Name: "native"}},
			},
			{
				Name: "recordRelease",
				Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.CallExpr{
					Func: &ast.Ident{Name: "recordAudit"},
					Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "release"}}},
				}}}},
			},
		},
		APIs: []*ast.ApiDecl{{
			Name:       "release",
			ReturnType: &ast.TypeRef{Name: "Boolean"},
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "recordRelease"}}},
				&ast.ReturnStmt{Value: &ast.Literal{Kind: token.True, Value: "true"}},
			}},
		}},
	}}}

	handler := string(generateHandlerFile(result, "luxo", nil))
	nativeResolver := string(GenerateNativeFile(result, "luxo"))
	if !strings.Contains(handler, `if err := app.Resolver.RecordAudit(ctx, "release"); err != nil {`) ||
		!strings.Contains(handler, "if err := app.recordRelease(ctx); err != nil {") ||
		!strings.Contains(handler, "return err") {
		t.Fatalf("void @native function errors must propagate through the caller:\n%s", handler)
	}
	if !strings.Contains(nativeResolver, "RecordAudit(ctx context.Context, action string) error") {
		t.Fatalf("void @native function interface is invalid:\n%s", nativeResolver)
	}
	if _, err := format.Source([]byte(handler)); err != nil {
		t.Fatalf("void @native function call generated invalid Go: %v\n%s", err, handler)
	}
}

func TestGenerateHandlerDeleteMany_IntID(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("User", []*ast.Directive{crudDirective(
					&ast.NamedArg{Name: "only", Value: &ast.ListExpr{Items: []ast.Expr{
						&ast.Ident{Name: "deleteMany"},
					}}},
				)}, []*ast.FieldDecl{
					testField("id", "Int", directive("id"), directive("auto")),
					testField("name", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Should use ParamIntArray for int64 ids
	if !strings.Contains(code, "req.ParamIntArray") {
		t.Error("deleteMany with Int ID should use ParamIntArray")
	}
	if strings.Contains(code, "json.Unmarshal") {
		t.Error("deleteMany with Int ID should NOT use json.Unmarshal")
	}
}

func TestGenerateHandlerDeleteMany_StringID(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Product", []*ast.Directive{crudDirective(
					&ast.NamedArg{Name: "only", Value: &ast.ListExpr{Items: []ast.Expr{
						&ast.Ident{Name: "deleteMany"},
					}}},
				)}, []*ast.FieldDecl{
					testField("id", "String", directive("id")),
					testField("name", "String"),
				}),
			},
		}},
	}
	src := generateHandlerFile(result, "luxo", nil)
	code := string(src)

	// Should use ParamStringArray for string ids
	if !strings.Contains(code, "req.ParamStringArray") {
		t.Error("deleteMany with String ID should use ParamStringArray")
	}
}

// ─── Validation directive tests ──────────────────────────────────────────────

func TestGenerateHandlerDeleteMany_UUIDID(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Models: []*ast.ModelDecl{
				testModel("Account", []*ast.Directive{crudDirective(
					&ast.NamedArg{Name: "only", Value: &ast.ListExpr{Items: []ast.Expr{
						&ast.Ident{Name: "deleteMany"},
					}}},
				)}, []*ast.FieldDecl{
					testField("id", "UUID", directive("id")),
					testField("name", "String"),
				}),
			},
		}},
	}
	code := string(generateHandlerFile(result, "luxo", nil))

	if !strings.Contains(code, `req.ParamUUIDArray("ids")`) {
		t.Error("deleteMany with UUID ID should use ParamUUIDArray")
	}
	if strings.Contains(code, "json.Unmarshal") {
		t.Error("deleteMany with UUID ID should not use json.Unmarshal")
	}
}

func TestGenerateStringValidation_NotBlank(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name:       "name",
		Type:       &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{{Name: "notBlank"}},
	}
	generateStringValidation(&b, f, "nameVal", "\t")
	if !strings.Contains(b.String(), "TrimSpace") {
		t.Error("@notBlank should generate TrimSpace check")
	}
}

func TestGenerateStringValidation_Email(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name:       "email",
		Type:       &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{{Name: "email"}},
	}
	generateStringValidation(&b, f, "emailVal", "\t")
	if !strings.Contains(b.String(), "@") {
		t.Error("@email should check for @")
	}
}

func TestGenerateStringValidation_MinMaxLength(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "username",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "minLength", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "3"}}}},
			{Name: "maxLength", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "20"}}}},
		},
	}
	generateStringValidation(&b, f, "usernameVal", "\t")
	out := b.String()
	if !strings.Contains(out, "< 3") {
		t.Error("@minLength should check < 3")
	}
	if !strings.Contains(out, "> 20") {
		t.Error("@maxLength should check > 20")
	}
}

func TestGenerateStringValidation_Pattern(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "code",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "pattern", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.String, Value: "^[A-Z]{3}$"}}}},
		},
	}
	generateCheckedSave(&b, "Ticket", f)
	if !strings.Contains(b.String(), `regexp.MustCompile("^[A-Z]{3}$")`) || !strings.Contains(b.String(), ".MatchString(value)") {
		t.Error("@pattern must compile once and validate every prepared value")
	}
}

func TestGenerateNumericValidation_Range(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "age",
		Type: &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{
			{Name: "range", Args: []*ast.NamedArg{
				{Value: &ast.Literal{Kind: token.Int, Value: "0"}},
				{Value: &ast.Literal{Kind: token.Int, Value: "150"}},
			}},
		},
	}
	generateNumericValidation(&b, f, "ageVal", "\t")
	if !strings.Contains(b.String(), "< 0") || !strings.Contains(b.String(), "> 150") {
		t.Error("@range should check bounds")
	}
}

func TestWriteValidationCheck(t *testing.T) {
	var b strings.Builder
	writeValidationCheck(&b, "\t", "name", `nameVal == ""`, "must not be empty")
	out := b.String()
	if !strings.Contains(out, `nameVal == ""`) || !strings.Contains(out, "must not be empty") {
		t.Errorf("unexpected output: %s", out)
	}
}

// ─── Handler registration with @cache/@rateLimit ─────────────────────────────

func TestWriteHandlerRegistration_Cache(t *testing.T) {
	var b strings.Builder
	dirs := []*ast.Directive{
		{Name: "cache", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "60"}}}},
	}
	writeHandlerRegistration(&b, "getUser", dirs)
	out := b.String()
	if strings.Contains(out, "WithCache") || !strings.Contains(out, `router.RequireCache("getUser")`) || !strings.Contains(out, `router.Handle("getUser", handleGetUser(app))`) {
		t.Errorf("@cache must not bypass handler preflight: %s", out)
	}
}

func TestWriteHandlerRegistration_RateLimit(t *testing.T) {
	var b strings.Builder
	dirs := []*ast.Directive{{Name: "rateLimit", Args: []*ast.NamedArg{
		{Name: "max", Value: &ast.Literal{Kind: token.Int, Value: "100"}},
		{Name: "window", Value: &ast.Literal{Kind: token.Duration, Value: "1m"}},
	}}}
	writeHandlerRegistration(&b, "getUser", dirs)
	out := b.String()
	if !strings.Contains(out, `router.RequireRateLimit("getUser", 100, time.Minute)`) || !strings.Contains(out, `router.Handle("getUser", handleGetUser(app))`) {
		t.Fatalf("@rateLimit should wrap the handler with typed settings: %s", out)
	}
}

func TestWriteHandlerRegistration_Plain(t *testing.T) {
	var b strings.Builder
	writeHandlerRegistration(&b, "getUser", nil)
	out := b.String()
	if strings.Contains(out, "WithCache") || strings.Contains(out, "RateLimit") {
		t.Errorf("no directives should not wrap: %s", out)
	}
	if !strings.Contains(out, "handleGetUser(app)") {
		t.Errorf("should register plain handler: %s", out)
	}
}

// ─── @beforeSave tests ──────────────────────────────────────────────────────

func TestGenerateBeforeSave_WithBody(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "trim"},
				}},
			}}},
		},
	}
	generateBeforeSave(&b, f, "nameVal", "\t")
	if !strings.Contains(b.String(), "strings.TrimSpace") {
		t.Errorf("@beforeSave { it.trim() } should generate TrimSpace: %s", b.String())
	}
}

func TestGenerateBeforeSave_NoDirective(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{Name: "name", Type: &ast.TypeRef{Name: "String"}}
	generateBeforeSave(&b, f, "nameVal", "\t")
	if b.Len() > 0 {
		t.Error("no @beforeSave should generate nothing")
	}
}

// ─── Aggregate computed fields ──────────────────────────────────────────────

func TestGenerateComputedResolversBatchByRelation(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User": {"id": 1, "postCount": 4, "avgLikes": 5, "totalLikes": 6},
	}}})
	user := &ast.ModelDecl{
		Name:       "User",
		Directives: []*ast.Directive{{Name: "crud"}},
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
			computedAggregateField("postCount", "Int", "count", &ast.Ident{Name: "posts"}),
			computedAggregateField("avgLikes", "Float", "avg", &ast.MemberExpr{Object: &ast.Ident{Name: "posts"}, Field: "likes"}),
			computedAggregateField("totalLikes", "Int", "sum", &ast.MemberExpr{Object: &ast.Ident{Name: "posts"}, Field: "likes"}),
		},
	}
	post := &ast.ModelDecl{
		Name:       "Post",
		Directives: []*ast.Directive{{Name: "soft"}},
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "likes", Type: &ast.TypeRef{Name: "Int"}},
		},
	}
	models := map[string]*ast.ModelDecl{"User": user, "Post": post}

	var b strings.Builder
	generator.generateComputedResolvers(&b, []*ast.ModelDecl{user, post}, models, map[string]bool{})
	out := b.String()

	for _, want := range []string{
		"func resolveUserComputed(",
		"codec.SelectionMaskFields(selectionMask)",
		"codec.FieldMaskHas(fieldMask, 4)",
		"codec.FieldMaskHas(fieldMask, 5)",
		"codec.FieldMaskHas(fieldMask, 6)",
		`SELECT "user_id", COUNT(*)::bigint, COALESCE(AVG("likes"), 0)::double precision, COALESCE(SUM("likes"), 0)::bigint FROM "posts" WHERE "user_id" = ANY($1) AND "deleted_at" IS NULL GROUP BY "user_id"`,
		"pg.QueryRaw(ctx, app.DB, query, keys)",
		"rows.Scan(&key, &value.PostCount, &value.AvgLikes, &value.TotalLikes)",
		"values := make(map[int64]userPostsComputedValue, len(items))",
		"item.PostCount = value.PostCount",
		"item.AvgLikes = value.AvgLikes",
		"item.TotalLikes = value.TotalLikes",
		"if err := rows.Err(); err != nil { return err }",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("computed resolver missing %q:\n%s", want, out)
		}
	}
	if got := strings.Count(out, "pg.QueryRaw("); got != 1 {
		t.Fatalf("same relation must use one batch query, got %d:\n%s", got, out)
	}
}

func TestGenerateComputedResolversCustomRelationKeys(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Product": {"sku": 1, "tenant": 2, "reviewCount": 3},
	}}})
	product := &ast.ModelDecl{
		Name: "Product",
		Fields: []*ast.FieldDecl{
			{Name: "sku", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
			{Name: "tenant", Type: &ast.TypeRef{Name: "String"}},
			{Name: "reviews", Type: &ast.TypeRef{Name: "Review", IsList: true}, Directives: []*ast.Directive{{Name: "by", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "tenant"}}, {Value: &ast.Ident{Name: "productTenant"}}}}}},
			computedAggregateField("reviewCount", "Int", "count", &ast.Ident{Name: "reviews"}),
		},
	}
	review := &ast.ModelDecl{Name: "Review", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "productTenant", Type: &ast.TypeRef{Name: "String"}},
	}}

	var b strings.Builder
	generator.generateComputedResolvers(&b, []*ast.ModelDecl{product, review}, map[string]*ast.ModelDecl{"Product": product, "Review": review}, map[string]bool{})
	out := b.String()
	for _, want := range []string{
		`SELECT "product_tenant", COUNT(*)::bigint FROM "reviews" WHERE "product_tenant" = ANY($1) GROUP BY "product_tenant"`,
		"keys := make([]string, 0, len(items))",
		"pg.QueryRaw(ctx, app.DB, query, keys)",
		"values := make(map[string]productReviewsComputedValue, len(items))",
		"keys = append(keys, item.Tenant)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("custom-key resolver missing %q:\n%s", want, out)
		}
	}
	var selector strings.Builder
	defaultGenerator().generateSQLColumnSelector(&selector, product, map[string]bool{})
	generator.generateSelectedSQLFields(&selector, product, map[string]bool{})
	for _, want := range []string{
		`case "reviewCount":`,
		`cols = selection.WithColumn(cols, "\"tenant\"")`,
		`if codec.FieldMaskHas(fieldMask, 3) { fields = selection.WithColumn(fields, "\"tenant\"") }`,
	} {
		if !strings.Contains(selector.String(), want) {
			t.Errorf("computed selection dependency missing %q:\n%s", want, selector.String())
		}
	}
}

func TestGenerateComputedResolversNoComputed(t *testing.T) {
	var b strings.Builder
	m := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}}
	generateComputedResolvers(&b, []*ast.ModelDecl{m}, map[string]*ast.ModelDecl{"User": m}, map[string]bool{})
	if b.Len() > 0 {
		t.Error("no computed fields should generate nothing")
	}
}

func TestNestedRelationResolvesComputedFieldsInOneBatch(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"User":    {"id": 1, "posts": 2},
		"Post":    {"id": 1, "userId": 2, "comments": 3, "commentCount": 4},
		"Comment": {"id": 1, "postId": 2},
	}}})
	user := &ast.ModelDecl{Name: "User", Directives: []*ast.Directive{{Name: "crud"}}, Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
	}}
	post := &ast.ModelDecl{Name: "Post", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "comments", Type: &ast.TypeRef{Name: "Comment", IsList: true}},
		computedAggregateField("commentCount", "Int", "count", &ast.Ident{Name: "comments"}),
	}}
	comment := &ast.ModelDecl{Name: "Comment", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "postId", Type: &ast.TypeRef{Name: "Int"}},
	}}
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{user, post, comment}}}}
	out := string(generator.generateHandlerFile(result, "example", map[string]bool{}))
	for _, want := range []string{
		"func resolvePostComputedFields(",
		"case \"commentCount\": wantedComments[0] = true",
		"var nestedBuf [8]*Post",
		"nestedItems = append(nestedItems, item.Posts...)",
		"resolvePostComputedFields(ctx, app, nestedItems, f.Children)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("nested computed resolution missing %q:\n%s", want, out)
		}
	}
}

func TestNestedListRelationUsesReferenceSliceBatchResolver(t *testing.T) {
	project := &ast.ModelDecl{Name: "Project", Directives: []*ast.Directive{{Name: "crud"}}, Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "tasks", Type: &ast.TypeRef{Name: "Task", IsList: true}},
	}}
	task := &ast.ModelDecl{Name: "Task", Directives: []*ast.Directive{{Name: "crud"}}, Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "projectId", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "comments", Type: &ast.TypeRef{Name: "Comment", IsList: true}},
	}}
	comment := &ast.ModelDecl{Name: "Comment", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "taskId", Type: &ast.TypeRef{Name: "Int"}},
	}}
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{project, task, comment}}}}
	code := string(generateHandlerFile(result, "example", nil))
	for _, want := range []string{
		"func resolveTaskValueListRelations(ctx context.Context, app *App, items []Task",
		"traceCtx := api.WithTraceFieldPath(ctx, f.Name)",
		"resolveTaskListRelations(traceCtx, app, result, f.Children, d-1)",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("nested list relation resolver missing %q:\n%s", want, code)
		}
	}
}

func TestHandlerImportsFollowGeneratedBodyForDurationNamedFields(t *testing.T) {
	task := &ast.ModelDecl{Name: "Task", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "minutes", Type: &ast.TypeRef{Name: "Int"}},
	}}
	apiDecl := &ast.ApiDecl{
		Name:       "totalMinutes",
		ReturnType: &ast.TypeRef{Name: "Int"},
		Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.MemberExpr{
			Object: &ast.Ident{Name: "task"},
			Field:  "minutes",
		}}}},
	}
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{task}, APIs: []*ast.ApiDecl{apiDecl}}}}
	code := string(generateHandlerFile(result, "example", nil))
	if strings.Contains(code, `"time"`) {
		t.Fatalf("ordinary field named minutes must not force a time import:\n%s", code)
	}
}

func TestComputedFieldLocalKeySkipsInvalidDirectives(t *testing.T) {
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
	}}
	field := &ast.FieldDecl{
		Name: "invalid",
		Type: &ast.TypeRef{Name: "Int"},
		Computed: &ast.ComputedField{Directives: []*ast.Directive{
			{Name: "count"},
			{Name: "count", Args: []*ast.NamedArg{{Value: &ast.Literal{Kind: token.Int, Value: "1"}}}},
		}},
	}
	if key, ok := computedFieldLocalKey(model, field, nil); ok || key != "" {
		t.Fatalf("invalid computed directive resolved key %q", key)
	}
}

func TestNestedComputedResolveSupportsScalarRelations(t *testing.T) {
	relation := Relation{FieldName: "profile", TargetName: "Profile"}
	computed := map[string]bool{"Profile": true}
	var b strings.Builder
	writeNestedComputedResolve(&b, relation, "item.Profile", "\t", computed)
	writeNestedListResolvers(&b, relation, false, nil, computed)
	out := b.String()
	for _, want := range []string{
		"[]*Profile{item.Profile}",
		"if item.Profile != nil {",
		"nestedItems = append(nestedItems, item.Profile)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("scalar computed relation missing %q:\n%s", want, out)
		}
	}
}

func TestCollectBatchLoadModelsIncludesRemotePrimaryKeyModel(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{remoteModels: map[string]projectionFields{"Post": nil}}})
	user := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}}}}
	post := &ast.ModelDecl{Name: "Post"}
	models := generator.collectBatchLoadModels([]*ast.ModelDecl{user}, []*ast.ModelDecl{user, post})
	if len(models) != 2 || models[1] != post {
		t.Fatalf("batch load models = %#v", models)
	}
}

func TestWriteAPIRegistrationSkipsOnlyStaleParams(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{
		APIs:      map[string]int{"svc:lookup": 9},
		APIParams: map[string]map[string]int{"svc:lookup": {"stale": 1}},
	}})
	generator.requestParams = requestParamDeclarations(map[string]map[string]string{"svc:lookup": {"active": "String"}})
	var b strings.Builder
	generator.writeAPIRegistration(&b, "svc:lookup")
	out := b.String()
	if !strings.Contains(out, `router.Registry.Register("svc:lookup", 9)`) || strings.Contains(out, "RegisterParams") {
		t.Fatalf("stale parameter registration output:\n%s", out)
	}
}

func TestComputedAggregateValidationBranches(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{"User": {"badArgs": 2}}}})

	missingID := computedAggregateField("missing", "Int", "count", &ast.Ident{Name: "posts"})
	if _, _, ok := generator.parseComputedAggregate("User", missingID); ok {
		t.Fatal("computed field without a field ID was accepted")
	}
	badArgs := &ast.FieldDecl{
		Name:     "badArgs",
		Type:     &ast.TypeRef{Name: "Int"},
		Computed: &ast.ComputedField{Directives: []*ast.Directive{{Name: "count"}}},
	}
	if _, _, ok := generator.parseComputedAggregate("User", badArgs); ok {
		t.Fatal("computed field without one directive argument was accepted")
	}

	tests := []struct {
		name string
		expr ast.Expr
	}{
		{name: "count", expr: &ast.Literal{Kind: token.Int, Value: "1"}},
		{name: "median", expr: &ast.Ident{Name: "posts"}},
		{name: "sum", expr: &ast.Ident{Name: "posts"}},
		{name: "sum", expr: &ast.MemberExpr{Object: &ast.Literal{Kind: token.Int, Value: "1"}, Field: "likes"}},
	}
	for _, test := range tests {
		if relation, target, ok := computedAggregateTarget(test.name, test.expr); ok || relation != "" || target != "" {
			t.Fatalf("invalid %s aggregate accepted: relation=%q target=%q", test.name, relation, target)
		}
	}
}

func TestModelFieldByNameHandlesNilAndMissingModel(t *testing.T) {
	if field := modelFieldByName(nil, "id"); field != nil {
		t.Fatalf("nil model returned field %#v", field)
	}
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{Name: "id"}}}
	if field := modelFieldByName(model, "missing"); field != nil {
		t.Fatalf("missing field returned %#v", field)
	}
}

func computedAggregateField(name, typeName, directive string, target ast.Expr) *ast.FieldDecl {
	return &ast.FieldDecl{
		Name: name,
		Type: &ast.TypeRef{Name: typeName},
		Computed: &ast.ComputedField{Directives: []*ast.Directive{{
			Name: directive,
			Args: []*ast.NamedArg{{Value: target}},
		}}},
	}
}

func TestScanModelsForValidation_Pattern(t *testing.T) {
	models := []*ast.ModelDecl{{
		Name:       "User",
		Directives: []*ast.Directive{{Name: "crud"}},
		Fields: []*ast.FieldDecl{
			{Name: "code", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "pattern"}}},
		},
	}}
	hasVal, hasPat := scanModelsForValidation(models)
	if !hasVal || !hasPat {
		t.Error("@pattern should set both hasValidation and hasPattern")
	}
}

func TestScanModelsForValidation_NoCrud(t *testing.T) {
	models := []*ast.ModelDecl{{
		Name: "Config",
		Fields: []*ast.FieldDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "notBlank"}}},
		},
	}}
	hasVal, _ := scanModelsForValidation(models)
	if hasVal {
		t.Error("non-CRUD model should not trigger validation")
	}
}

func TestGenerateBeforeSave_EmptyBody(t *testing.T) {
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{}},
		},
	}
	assertInvalidBeforeSave(t, f)
}

func TestGenerateBeforeSave_NonExprBody(t *testing.T) {
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{}}}},
		},
	}
	assertInvalidBeforeSave(t, f)
}

func TestGenerateBeforeSave_AssignTrim(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.AssignStmt{
					Target: &ast.Ident{Name: "it"},
					Op:     "=",
					Value: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "trim"},
					},
				},
			}}},
		},
	}
	generateBeforeSave(&b, f, "nameVal", "\t")
	if !strings.Contains(b.String(), "strings.TrimSpace(nameVal)") {
		t.Errorf("@beforeSave { it = it.trim() } should generate TrimSpace: %s", b.String())
	}
}

func TestGenerateBeforeSave_AssignFreeFunc(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "slug",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.AssignStmt{
					Target: &ast.Ident{Name: "it"},
					Op:     "=",
					Value: &ast.CallExpr{
						Func: &ast.Ident{Name: "slugify"},
						Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "it"}}},
					},
				},
			}}},
		},
	}
	generateBeforeSave(&b, f, "slugVal", "\t")
	out := b.String()
	if !strings.Contains(out, "slugify(slugVal)") {
		t.Errorf("@beforeSave { it = slugify(it) } should generate slugify call: %s", out)
	}
}

func TestGenerateBeforeSave_AssignChained(t *testing.T) {
	var b strings.Builder
	// it = it.trim().lowercase()
	f := &ast.FieldDecl{
		Name: "email",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.AssignStmt{
					Target: &ast.Ident{Name: "it"},
					Op:     "=",
					Value: &ast.CallExpr{
						Func: &ast.MemberExpr{
							Object: &ast.CallExpr{
								Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "trim"},
							},
							Field: "lowercase",
						},
					},
				},
			}}},
		},
	}
	generateBeforeSave(&b, f, "emailVal", "\t")
	out := b.String()
	if !strings.Contains(out, "strings.ToLower(strings.TrimSpace(emailVal))") {
		t.Errorf("@beforeSave { it = it.trim().lowercase() } should chain: %s", out)
	}
}

func TestGenerateBeforeSave_MultipleStmts(t *testing.T) {
	var b strings.Builder
	// Two statements: it = it.trim(); it = it.lowercase()
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.AssignStmt{
					Target: &ast.Ident{Name: "it"},
					Op:     "=",
					Value: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "trim"},
					},
				},
				&ast.AssignStmt{
					Target: &ast.Ident{Name: "it"},
					Op:     "=",
					Value: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "lowercase"},
					},
				},
			}}},
		},
	}
	generateBeforeSave(&b, f, "nameVal", "\t")
	out := b.String()
	if !strings.Contains(out, "TrimSpace") {
		t.Errorf("should contain TrimSpace: %s", out)
	}
	if !strings.Contains(out, "ToLower") {
		t.Errorf("should contain ToLower: %s", out)
	}
}

func TestGenerateBeforeSave_FreeFuncMultiArgs(t *testing.T) {
	var b strings.Builder
	// it = concat(it, "suffix")
	f := &ast.FieldDecl{
		Name: "title",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.AssignStmt{
					Target: &ast.Ident{Name: "it"},
					Op:     "=",
					Value: &ast.CallExpr{
						Func: &ast.Ident{Name: "concat"},
						Args: []*ast.NamedArg{
							{Value: &ast.Ident{Name: "it"}},
							{Value: &ast.Literal{Kind: token.String, Value: "suffix"}},
						},
					},
				},
			}}},
		},
	}
	generateBeforeSave(&b, f, "titleVal", "\t")
	out := b.String()
	if !strings.Contains(out, `concat(titleVal, "suffix")`) {
		t.Errorf("should generate concat with two args: %s", out)
	}
}

func TestCRUDHandlerSkipDuplicate(t *testing.T) {
	models := []*ast.ModelDecl{
		{Name: "Project", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}, {Name: "auto"}, {Name: "serial"}}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		}, Directives: []*ast.Directive{{Name: "crud"}}},
	}
	skipNames := map[string]bool{"createProject": true, "deleteProject": true}
	var b strings.Builder
	generateCRUDHandlers(&b, models, nil, skipNames)
	code := b.String()
	if strings.Contains(code, "func handleCreateProject(") {
		t.Error("should skip createProject (overridden by compiled API)")
	}
	if strings.Contains(code, "func handleDeleteProject(") {
		t.Error("should skip deleteProject (overridden by compiled API)")
	}
	if !strings.Contains(code, "func handleGetProject(") {
		t.Error("should still have getProject")
	}
}

func TestCRUDHandlerSkipDebug(t *testing.T) {
	models := []*ast.ModelDecl{
		{Name: "Project", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}, {Name: "auto"}, {Name: "serial"}}},
		}, Directives: []*ast.Directive{{Name: "crud"}}},
	}
	ops := crudOperations(models[0])
	t.Logf("ops: %v", ops)
	for _, op := range ops {
		t.Logf("ast.CRUDAPIName(Project, %s) = %s", op, ast.CRUDAPIName("Project", op))
	}
}

func TestScanBodyForBuiltins(t *testing.T) {
	// crypto.randomHex() → hasCrypto
	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "crypto"}, Field: "randomHex"},
		}},
	}}
	var f handlerFeatures
	scanBodyForBuiltins(body, &f)
	if !f.hasCrypto {
		t.Error("should detect crypto usage")
	}

	// now() → hasTimeFunc
	body2 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "t", Value: &ast.CallExpr{
			Func: &ast.Ident{Name: "now"},
		}},
	}}
	var f2 handlerFeatures
	scanBodyForBuiltins(body2, &f2)
	if !f2.hasTimeFunc {
		t.Error("should detect now() usage")
	}

	// n.days → hasTimeFunc
	body3 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ValStmt{Name: "d", Value: &ast.MemberExpr{
			Object: &ast.Ident{Name: "n"}, Field: "days",
		}},
	}}
	var f3 handlerFeatures
	scanBodyForBuiltins(body3, &f3)
	if !f3.hasTimeFunc {
		t.Error("should detect duration property usage")
	}

	// nil body
	var f4 handlerFeatures
	scanBodyForBuiltins(nil, &f4)
	if f4.hasCrypto || f4.hasTimeFunc {
		t.Error("nil body should not set flags")
	}
}

func TestScanBodyForBuiltinsEmit(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		EventModule: map[string]string{"ProjectDeleted": "common"},
		ModulePath:  "github.com/test/service",
	}})

	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.EmitStmt{EventName: "ProjectDeleted"},
	}}
	var f handlerFeatures
	generator.scanBodyForBuiltins(body, &f, "project")
	if !f.hasEmit {
		t.Error("should detect emit")
	}
	if f.crossEventImports["common"] != "common_luxo" {
		t.Errorf("should have cross-module import, got %v", f.crossEventImports)
	}
}

func TestScanBodyForBuiltinsNestedEmit(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		EventModule: map[string]string{"ProjectDeleted": "common"},
		ModulePath:  "github.com/test/service",
	}})

	// Emit inside IfStmt
	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.IfStmt{
			Condition: &ast.Literal{Kind: token.Int, Value: "1"},
			Then: &ast.Block{Stmts: []ast.Stmt{
				&ast.EmitStmt{EventName: "ProjectDeleted"},
			}},
		},
	}}
	var f handlerFeatures
	generator.scanBodyForBuiltins(body, &f, "project")
	if !f.hasEmit {
		t.Error("should detect emit inside if")
	}
	if f.crossEventImports["common"] != "common_luxo" {
		t.Error("should detect cross-module import from nested emit")
	}

	// Emit inside ForStmt
	body2 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ForStmt{
			VarName:    "item",
			Collection: &ast.Ident{Name: "items"},
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.EmitStmt{EventName: "ProjectDeleted"},
			}},
		},
	}}
	var f2 handlerFeatures
	generator.scanBodyForBuiltins(body2, &f2, "project")
	if !f2.hasEmit {
		t.Error("should detect emit inside for")
	}

	// Emit inside TransactionExpr
	body3 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.TransactionExpr{
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.EmitStmt{EventName: "ProjectDeleted"},
			}},
		}},
	}}
	var f3 handlerFeatures
	generator.scanBodyForBuiltins(body3, &f3, "project")
	if !f3.hasEmit {
		t.Error("should detect emit inside transaction")
	}

	// Emit inside AsyncExpr
	body4 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.AsyncExpr{
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.EmitStmt{EventName: "ProjectDeleted"},
			}},
		}},
	}}
	var f4 handlerFeatures
	generator.scanBodyForBuiltins(body4, &f4, "project")
	if !f4.hasEmit {
		t.Error("should detect emit inside async")
	}

	// Emit inside AwaitExpr
	body5 := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.AwaitExpr{
			Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.EmitStmt{EventName: "ProjectDeleted"},
			}},
		}},
	}}
	var f5 handlerFeatures
	generator.scanBodyForBuiltins(body5, &f5, "project")
	if !f5.hasEmit {
		t.Error("should detect emit inside await")
	}
}

func TestScanBodyForBuiltinsLocalEmit(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		EventModule: map[string]string{"TraceIngested": "monitoring"},
	}})

	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.EmitStmt{EventName: "TraceIngested"},
	}}
	var f handlerFeatures
	generator.scanBodyForBuiltins(body, &f, "monitoring")
	if !f.hasEmit {
		t.Error("should detect emit")
	}
	if len(f.crossEventImports) != 0 {
		t.Error("local emit should not generate cross-module import")
	}
}

func TestWriteSortedCrossModuleImports(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModulePath: "github.com/test/service",
	}})

	var b strings.Builder
	imports := map[string]string{
		"common":     "common_luxo",
		"monitoring": "monitoring_luxo",
		"auth":       "auth_luxo",
	}
	generator.writeSortedCrossModuleImports(&b, imports)
	out := b.String()

	// Should be sorted alphabetically: auth, common, monitoring
	authIdx := strings.Index(out, "auth_luxo")
	commonIdx := strings.Index(out, "common_luxo")
	monitorIdx := strings.Index(out, "monitoring_luxo")
	if authIdx < 0 || commonIdx < 0 || monitorIdx < 0 {
		t.Fatalf("missing imports in:\n%s", out)
	}
	if !(authIdx < commonIdx && commonIdx < monitorIdx) {
		t.Errorf("imports not sorted:\n%s", out)
	}

	// No context → no output
	var b2 strings.Builder
	defaultGenerator().writeSortedCrossModuleImports(&b2, imports)
	if b2.Len() != 0 {
		t.Error("should produce nothing without event context")
	}

	// Empty imports → no output
	var b3 strings.Builder
	generator.writeSortedCrossModuleImports(&b3, nil)
	if b3.Len() != 0 {
		t.Error("should produce nothing with empty imports")
	}
}

func TestNeedsFmtImport(t *testing.T) {
	// With emit
	if !needsFmtImport(nil, true) {
		t.Error("emit should need fmt")
	}

	// No emit, no models
	if needsFmtImport(nil, false) {
		t.Error("should not need fmt without emit or create/update")
	}
}

// ─── Native-only module generates handler.gen.go ─────────────────────────────

func TestNativeOnlyModuleGeneratesHandler(t *testing.T) {
	// Module with ONLY native APIs (no models, no CRUD, no compiled APIs)
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/admin.luxo",
			APIs: []*ast.ApiDecl{
				{
					Name:       "getStats",
					Directives: []*ast.Directive{{Name: "native"}},
					ReturnType: &ast.TypeRef{Name: "Stats"},
				},
				{
					Name:       "resetCache",
					Directives: []*ast.Directive{{Name: "native"}},
				},
			},
		}},
	}

	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("native-only module should generate handler file")
	}
	code := string(src)

	if !strings.Contains(code, "handleGetStats") {
		t.Error("missing native API handler for getStats")
	}
	if !strings.Contains(code, "handleResetCache") {
		t.Error("missing native API handler for resetCache")
	}
	if !strings.Contains(code, "RegisterHandlers") {
		t.Error("missing RegisterHandlers")
	}
}

func TestHandlerImportsNoModels(t *testing.T) {
	// Module with no models should NOT import lux/selection or lux
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "origin/admin.luxo",
			APIs: []*ast.ApiDecl{
				{
					Name:       "ping",
					Directives: []*ast.Directive{{Name: "native"}},
				},
			},
		}},
	}

	src := generateHandlerFile(result, "luxo", nil)
	if src == nil {
		t.Fatal("should generate handler file")
	}
	code := string(src)

	// Should NOT have "lux/selection" import when no models
	if strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux/selection"`) {
		t.Error("should not import lux/selection when no models")
	}
	// Should NOT have standalone lux import when no models
	if strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux"`) && !strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux/`) {
		t.Error("should not import lux when no models")
	}
}

func TestWriteHandlerImportsIncludesGeneratedTimeUsage(t *testing.T) {
	var b strings.Builder
	writeHandlerImports(&b, &semantic.Result{}, nil, handlerFeatures{}, false, "time.Now()")
	if !strings.Contains(b.String(), `"time"`) {
		t.Fatalf("generated time usage did not add the time import:\n%s", b.String())
	}
}

func TestGeneratedBeforeSaveCompoundAssignments(t *testing.T) {
	field := &ast.FieldDecl{Directives: []*ast.Directive{{Name: "beforeSave", Body: &ast.Block{}}}}
	for _, step := range []struct{ op, value string }{{"+=", "2"}, {"*=", "3"}, {"-=", "4"}, {"/=", "2"}, {"%=", "5"}} {
		field.Directives[0].Body.Stmts = append(field.Directives[0].Body.Stmts, &ast.AssignStmt{Target: &ast.Ident{Name: "it"}, Op: step.op, Value: &ast.Literal{Kind: token.Int, Value: step.value}})
	}
	var body strings.Builder
	generateBeforeSave(&body, field, "value", "\t")
	runGeneratedProtocolPackage(t, "package generated\nfunc transform(value int64)int64{\n"+body.String()+"return value\n}\n", `package generated
import "testing"
func TestCompoundAssignments(t *testing.T){if got:=transform(4);got!=2{t.Fatalf("got %d, want 2",got)}}
`)
}

func assertInvalidBeforeSave(t *testing.T, field *ast.FieldDecl) {
	t.Helper()
	defer func() {
		if _, ok := recover().(*InternalCompilerError); !ok {
			t.Fatal("invalid beforeSave must stop generation")
		}
	}()
	var output strings.Builder
	generateBeforeSave(&output, field, "value", "\t")
}

func TestBeforeSaveRejectsMalformedAssignments(t *testing.T) {
	for _, statement := range []ast.Stmt{
		&ast.AssignStmt{Target: &ast.Ident{Name: "other"}, Op: "=", Value: &ast.Ident{Name: "it"}},
		&ast.AssignStmt{Target: &ast.Ident{Name: "it"}, Op: "?=", Value: &ast.Ident{Name: "it"}},
		&ast.AssignStmt{Target: &ast.Ident{Name: "it"}, Op: "="},
		&ast.ExprStmt{},
		&ast.ExprStmt{Expr: &ast.LambdaExpr{}},
	} {
		assertInvalidBeforeSave(t, &ast.FieldDecl{Directives: []*ast.Directive{{Name: "beforeSave", Body: &ast.Block{Stmts: []ast.Stmt{statement}}}}})
	}
	assertInvalidBeforeSave(t, &ast.FieldDecl{Directives: []*ast.Directive{{Name: "beforeSave"}}})
}

func TestFieldCallRejectsUnsupportedChildren(t *testing.T) {
	for _, call := range []*ast.CallExpr{
		{Func: &ast.MemberExpr{Object: &ast.LambdaExpr{}, Field: "trim"}},
		{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "replace"}, Args: []*ast.NamedArg{{Value: &ast.LambdaExpr{}}, {Value: &ast.Literal{Kind: token.String, Value: "x"}}}},
		{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "contains"}, Args: []*ast.NamedArg{{Value: &ast.LambdaExpr{}}}},
		{Func: &ast.MemberExpr{Object: &ast.LambdaExpr{}, Field: "toInt"}},
	} {
		if got := compileFieldExpr(call, "value"); got != "" {
			t.Errorf("unsupported child emitted %q", got)
		}
	}
}

func TestGeneratedDateBeforeSave(t *testing.T) {
	field := &ast.FieldDecl{Type: &ast.TypeRef{Name: "DateTime"}, Directives: []*ast.Directive{{Name: "beforeSave", Body: &ast.Block{}}}}
	for _, step := range []struct{ op, value string }{{"+=", "2h"}, {"-=", "30m"}} {
		field.Directives[0].Body.Stmts = append(field.Directives[0].Body.Stmts, &ast.AssignStmt{Target: &ast.Ident{Name: "it"}, Op: step.op, Value: &ast.Literal{Kind: token.Duration, Value: step.value}})
	}
	var body strings.Builder
	generateBeforeSave(&body, field, "value", "\t")
	runGeneratedProtocolPackage(t, "package generated\nimport (\"time\";\"github.com/light-speak/luxo/pkg/lux\")\nfunc transform(value time.Time)time.Time{\n"+body.String()+"return value\n}\n", `package generated
import("testing";"time")
func TestDateBeforeSave(t *testing.T){origin:=time.Unix(10,123);if got:=transform(origin);!got.Equal(origin.Add(90*time.Minute)){t.Fatal(got)}}
`)
}

func TestGeneratedRelationModelNameIsolation(t *testing.T) {
	for _, name := range []string{"Ctx", "Fields", "Depth", "D", "F", "TraceCtx", "Value"} {
		t.Run(name, func(t *testing.T) {
			source := "model " + name + " @noTime @crud { id: Int @id ownerId: Int? owner: Owner? }\nmodel Owner @noTime @crud { id: Int @id }"
			assertions := `package generated
import "testing"
func TestResolver(t *testing.T) {
 if err := resolve` + name + `Relations(t.Context(), nil, nil, nil); err != nil {t.Fatal(err)}
 if err := resolve` + name + `Relations(t.Context(), nil, &` + name + `{}, nil); err != nil {t.Fatal(err)}
 if err := resolve` + name + `Relations(t.Context(), nil, &` + name + `{}, nil, 0); err != nil {t.Fatal(err)}
}
`
			runGeneratedFixture(t, source, assertions, StableIDs{ModelFields: map[string]map[string]int{
				name: {"id": 1, "ownerId": 2, "owner": 3}, "Owner": {"id": 1},
			}})
		})
	}
}

func TestGeneratedRelationDepthDoesNotTruncateSelection(t *testing.T) {
	runGeneratedFixture(t, `
model Node @noTime {
 id: Int @id
 parentId: Int?
 parent: Node? @by(parentId -> id)
 children: [Node] @by(id -> parentId)
}
api getNodeById(id: Int): Node
`, relationDepthAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Node": {"id": 1, "parentId": 2, "parent": 3, "children": 4},
	}}, relationDepthHTTPAssertions, relationScopeTraceAssertions)
}

const relationScopeTraceAssertions = `package generated
import("context";"reflect";"testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/dataloader";"github.com/light-speak/luxo/pkg/lux/selection")
func TestRelationScopePreservesTracePath(t *testing.T){
 for _,maxBatch:=range []int{1,100}{for _,list:=range []bool{false,true}{
  app:=&App{};cfg:=dataloader.DefaultConfig();cfg.MaxBatch=maxBatch;var paths []string
  app.SetLoaders(NewLoaders(cfg,
   func(ctx context.Context,keys []int64,_ []*selection.Field)(map[int64]*Node,error){paths=append(paths,api.TraceFieldPath(ctx));out:=map[int64]*Node{};for _,key:=range keys{next:=key+1;out[key]=&Node{Id:key,ParentId:&next}};return out,nil},
   func(context.Context,[]int64,[]*selection.Field)(map[int64][]*Node,error){t.Fatal("unexpected child loader");return nil,nil},
  ))
  ctx,_:=api.WithDebugTrace(t.Context(),"scope-trace");scope,err:=dataloader.NewScope(ctx);if err!=nil{t.Fatal(err)}
  key:=int64(2);root:=&Node{Id:1,ParentId:&key};fields:=depthFields(t,"parent",2)
  if list{err=resolveNodeListRelations(scope,app,[]*Node{root},fields)}else{err=resolveNodeRelations(scope,app,root,fields)}
  if err!=nil||!reflect.DeepEqual(paths,[]string{"","parent"}){t.Fatalf("scope froze a changed trace path: max=%d list=%v paths=%v err=%v",maxBatch,list,paths,err)}
 }}
}
`

const relationDepthAssertions = `package generated
import("context";"errors";"strings";"sync/atomic";"testing";"github.com/light-speak/luxo/pkg/lux/dataloader";luxerrors "github.com/light-speak/luxo/pkg/lux/errors";"github.com/light-speak/luxo/pkg/lux/selection")
func depthApp(calls *atomic.Int32)*App{
 app:=&App{};cfg:=dataloader.DefaultConfig();cfg.MaxBatch=1
 app.SetLoaders(NewLoaders(cfg,
  func(_ context.Context,keys []int64,_ []*selection.Field)(map[int64]*Node,error){calls.Add(1);result:=map[int64]*Node{};for _,key:=range keys{next:=key+1;result[key]=&Node{Id:key,ParentId:&next}};return result,nil},
  func(_ context.Context,keys []int64,_ []*selection.Field)(map[int64][]*Node,error){calls.Add(1);result:=map[int64][]*Node{};for _,key:=range keys{next:=key+2;result[key]=[]*Node{{Id:key+1,ParentId:&next}}};return result,nil},
 ));return app
}
func depthFields(t *testing.T,name string,depth int)[]*selection.Field{
 t.Helper();fields,err:=selection.Parse(strings.Repeat(name+"{",depth)+"id"+strings.Repeat("}",depth));if err!=nil{t.Fatal(err)};return fields
}
func TestDepthBoundary(t *testing.T){
 for _,name:=range []string{"parent","children"}{for _,mode:=range []string{"row","list","values"}{for _,limit:=range []int{0,-1,1,MaxRelationDepth}{
  t.Run(name+"/"+mode+"/"+strings.Repeat("x",max(limit,0)),func(t *testing.T){
   var calls atomic.Int32;app:=depthApp(&calls);next:=int64(2);root:=&Node{Id:1,ParentId:&next}
   fields:=depthFields(t,name,max(limit,0)+1)
   var err error
   switch mode{case "row":err=resolveNodeRelations(t.Context(),app,root,fields,limit);case "list":err=resolveNodeListRelations(t.Context(),app,[]*Node{root},fields,limit);case "values":err=resolveNodeValueListRelations(t.Context(),app,[]Node{*root},fields,limit)}
   appError,ok:=errors.AsType[*luxerrors.AppError](err)
   if !ok||appError.Code!=400||appError.Name!="RelationDepthExceeded"{t.Fatalf("selected relation was truncated instead of rejected: %v",err)}
   if calls.Load()!=int32(max(limit,0)){t.Fatalf("depth limit did not bound loading: %d",calls.Load())}
  })
 }}}
}
func TestDepthExhaustionWithoutFurtherLoad(t *testing.T){
 var calls atomic.Int32;app:=depthApp(&calls)
 scalar:=[]*selection.Field{{Name:"id"}}
 nested:=depthFields(t,"parent",1)
 for _,fields:=range [][]*selection.Field{nil,scalar,nested}{
  if err:=resolveNodeRelations(t.Context(),app,nil,fields,0);err!=nil{t.Fatal(err)}
  if err:=resolveNodeListRelations(t.Context(),app,nil,fields,0);err!=nil{t.Fatal(err)}
  if err:=resolveNodeValueListRelations(t.Context(),app,nil,fields,0);err!=nil{t.Fatal(err)}
 }
 root:=&Node{Id:1}
 if err:=resolveNodeRelations(t.Context(),app,root,nested,0);err!=nil{t.Fatal("null foreign key needs no loading",err)}
 if err:=resolveNodeListRelations(t.Context(),app,[]*Node{root},nested,0);err!=nil{t.Fatal("null foreign key list needs no loading",err)}
 next:=int64(2);root.ParentId=&next
 if err:=resolveNodeRelations(t.Context(),app,root,scalar,0);err!=nil{t.Fatal("scalar projection needs no loading",err)}
 if calls.Load()!=0{t.Fatal("boundary controls queried data")}
 if err:=resolveNodeRelations(t.Context(),app,root,nested,1);err!=nil||root.Parent==nil{t.Fatal("exactly allowed depth rejected",err)}
}
`

const relationDepthHTTPAssertions = `package generated
import("bytes";"context";"encoding/json";"errors";"io";"net";"net/http";"net/http/httptest";"sync/atomic";"testing";"time";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec";luxerrors "github.com/light-speak/luxo/pkg/lux/errors";"github.com/light-speak/luxo/pkg/lux/rpc";"github.com/light-speak/luxo/pkg/lux/schema";"github.com/light-speak/luxo/pkg/lux/selection";"nhooyr.io/websocket")
func depthRouter(t *testing.T,calls *atomic.Int32)*api.Router{
 t.Helper();app:=depthApp(calls);router:=api.NewRouter()
 if err:=RegisterSchema(router.Schema);err!=nil{t.Fatal(err)}
 if err:=router.Registry.RegisterSchemaAPIs(router.Schema);err!=nil{t.Fatal(err)}
 router.Handle("getNodeById",func(ctx context.Context,req *api.Request)error{
  next:=int64(2);row:=&Node{Id:1,ParentId:&next}
  if err:=resolveNodeRelations(ctx,app,row,req.Select);err!=nil{return err}
  return row.WriteLuxo(req.Buf,req.FieldMask)
 });if err:=router.Prepare();err!=nil{t.Fatal(err)};return router
}
func TestRelationDepthHTTP(t *testing.T){
 for _,binary:=range []bool{false,true}{
  var calls atomic.Int32;router:=depthRouter(t,&calls);server:=httptest.NewServer(router);defer server.Close()
  fields:=depthFields(t,"parent",MaxRelationDepth+1);body:=depthRequest(t,router,fields,binary)
  req,err:=http.NewRequestWithContext(t.Context(),"POST",server.URL,bytes.NewReader(body));if err!=nil{t.Fatal(err)}
  req.Header.Set("Content-Type","application/json");if binary{req.Header.Set("Content-Type","application/x-luxo");req.Header.Set("X-Luxo-Mode","binary")}
  response,err:=server.Client().Do(req);if err!=nil{t.Fatal(err)}
  data,err:=io.ReadAll(response.Body);response.Body.Close();if err!=nil{t.Fatal(err)}
  var envelope struct{Code int;Error string;Data json.RawMessage}
  if binary{value,decodeErr:=api.DecodeBinaryError(data,response.StatusCode);err=decodeErr;if value!=nil{envelope.Code=value.Code;envelope.Error=value.Name;envelope.Data=value.Data}}else{err=json.Unmarshal(data,&envelope)}
  if err!=nil||response.StatusCode!=400||envelope.Code!=400||envelope.Error!="RelationDepthExceeded"||len(envelope.Data)!=0{t.Fatalf("partial success or unclear error: %d/%+v/%v",response.StatusCode,envelope,err)}
  if calls.Load()!=int32(MaxRelationDepth){t.Fatal("extra relation was loaded",calls.Load())}
 }
}
func TestRelationDepthRPC(t *testing.T){
 var calls atomic.Int32;router:=depthRouter(t,&calls);server:=rpc.NewServer(router)
 listener,err:=net.Listen("tcp","127.0.0.1:0");if err!=nil{t.Fatal(err)}
 done:=make(chan error,1);go func(){done<-server.Serve(listener)}();defer func(){server.Close();if err:=<-done;err!=nil{t.Error(err)}}()
 client:=rpc.NewClient(listener.Addr().String(), router.Schema);defer client.Close()
 for _,deep:=range []bool{true,false}{
  fields:=depthFields(t,"parent",0);if deep{fields=depthFields(t,"parent",MaxRelationDepth+1)}
  req,err:=router.Registry.ParseBinaryRequest(depthRequest(t,router,fields,true));if err!=nil{t.Fatal(err)}
  result,err:=client.CallWithMaskTargetContext(t.Context(),"",router.Schema.APIs["getNodeById"].ID,req.FieldMask,req.BinaryParams(),rpc.TraceTarget{})
  if deep{value,ok:=errors.AsType[*luxerrors.AppError](err);if !ok||value.Code!=400||value.Name!="RelationDepthExceeded"||len(result)!=0{t.Fatal("depth error became success",result,err)}}else if err!=nil||len(result)==0{t.Fatal("next call failed",result,err)}
 }
}
func depthRequest(t *testing.T,router *api.Router,fields []*selection.Field,binary bool)[]byte{
 t.Helper()
 if !binary{body,err:=json.Marshal(map[string]any{"$api":"getNodeById","id":int64(1),"$select":selection.Format(fields)});if err!=nil{t.Fatal(err)};return body}
 mask,err:=schema.SelectToFieldMask(fields,router.Schema.Models["Node"],router.Schema);if err!=nil{t.Fatal(err)}
 body,err:=api.EncodeBinaryRequest(router.Schema.APIs["getNodeById"].ID,mask,map[string]any{"id":int64(1)},router.Registry.ParamOrder("getNodeById"));if err!=nil{t.Fatal(err)};return body
}
func TestRelationDepthWebSocket(t *testing.T){
 for _,binary:=range []bool{false,true}{
  var calls atomic.Int32;router:=depthRouter(t,&calls);server:=httptest.NewServer(router);defer server.Close()
  ctx,cancel:=context.WithTimeout(t.Context(),5*time.Second);defer cancel()
  conn,_,err:=websocket.Dial(ctx,"ws"+server.URL[4:],nil);if err!=nil{t.Fatal(err)};defer conn.CloseNow()
  for _,deep:=range []bool{true,false}{
   fields:=depthFields(t,"parent",0);if deep{fields=depthFields(t,"parent",MaxRelationDepth+1)}
   body:=depthRequest(t,router,fields,binary);kind:=websocket.MessageText
   if binary{kind=websocket.MessageBinary;body=append([]byte{api.BinaryFrameCallRequest,1},body...)}else{body=append([]byte(` + "`" + `{"$id":1,` + "`" + `),body[1:]...)}
   if err:=conn.Write(ctx,kind,body);err!=nil{t.Fatal(err)}
   _,frame,err:=conn.Read(ctx);if err!=nil{t.Fatal(err)}
   if binary{
    if len(frame)<2||frame[1]!=1{t.Fatalf("wrong frame identity: %x",frame)}
    if deep{if frame[0]!=api.BinaryFrameCallError{t.Fatalf("partial binary success: %x",frame)};value,err:=api.DecodeBinaryError(frame[2:],400);if err!=nil||value.Code!=400||value.Name!="RelationDepthExceeded"||len(value.Data)!=0{t.Fatal(value,err)}}else{
     if frame[0]!=api.BinaryFrameCallSuccess{t.Fatalf("next binary call failed: %x",frame)};decoder:=codec.NewDecoder(frame[2:]);var value Node;value.ReadLuxo(decoder);if value.Id!=1||decoder.Finish()!=nil{t.Fatal("next response damaged")}
    };continue
   }
   var envelope struct{Code int;Error string;Data json.RawMessage};if err:=json.Unmarshal(frame,&envelope);err!=nil{t.Fatal(err)}
   if deep{if envelope.Code!=400||envelope.Error!="RelationDepthExceeded"||len(envelope.Data)!=0{t.Fatalf("partial JSON success: %s",frame)}}else if envelope.Code!=0||len(envelope.Data)==0{t.Fatalf("next JSON call failed: %s",frame)}
  }
 }
}
`

func TestGeneratedRelationWithoutPublicAPI(t *testing.T) {
	runGeneratedFixture(t, `
model Document @noTime { id: Int @id ownerId: Int? owner: Owner? }
model Owner @noTime { id: Int @id }
`, `package generated
import "testing"
func TestResolver(t *testing.T) {
 if err:=resolveDocumentRelations(t.Context(),nil,&Document{},nil);err!=nil{t.Fatal(err)}
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Document": {"id": 1, "ownerId": 2, "owner": 3}, "Owner": {"id": 1},
	}})
}

func TestInternalRelationHandlerSelection(t *testing.T) {
	for _, sample := range []struct {
		name  string
		field *ast.FieldDecl
		want  bool
	}{
		{"missing type", &ast.FieldDecl{Name: "field"}, false},
		{"scalar", &ast.FieldDecl{Name: "field", Type: &ast.TypeRef{Name: "Int"}}, false},
		{"enum", &ast.FieldDecl{Name: "field", Type: &ast.TypeRef{Name: "Status"}}, false},
		{"computed", &ast.FieldDecl{Name: "field", Type: &ast.TypeRef{Name: "Owner"}, Computed: &ast.ComputedField{}}, false},
		{"relation", &ast.FieldDecl{Name: "owner", Type: &ast.TypeRef{Name: "Owner", Nullable: true}}, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			model := &ast.ModelDecl{Name: "Document", Fields: []*ast.FieldDecl{sample.field}}
			result := buildResult(&ast.File{Models: []*ast.ModelDecl{model}})
			source := string(generateHandlerFile(result, "generated", map[string]bool{"Status": true}))
			if (source != "") != sample.want {
				t.Fatalf("internal helpers generated=%v, want %v", source != "", sample.want)
			}
			for _, forbidden := range []string{"func handleGetDocument(", "func handleListDocuments(", "func handleCreateDocument(", "func handleUpdateDocument(", "func handleDeleteDocument("} {
				if strings.Contains(source, forbidden) {
					t.Fatalf("implicit public CRUD: %s", forbidden)
				}
			}
		})
	}
}

func TestCallableBindingsKeepRequestScope(t *testing.T) {
	input := analyzePermissionFixture(t, `model Item @noTime { id: Int @id value: Int }
fn fetch(id: Int): Item? { return Item.load(id) }
api read(Item: Int): Item? { return fetch(Item) }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	generator := defaultGenerator().withModelReferences(input)
	models := map[string]*ast.ModelDecl{"Item": input.Files[0].Models[0]}
	var output strings.Builder
	generator.compileAPIBody(&output, input.Files[0].APIs[0], models, nil, nil, collectFunctionDeclarations(input), nil)
	code := output.String()
	if !strings.Contains(code, "dataloader.NewScope(ctx)") || strings.Contains(code, "Item, err := req.ParamInt") || !strings.Contains(code, `req.ParamInt("Item")`) {
		t.Fatal("type binding lost caller scope or wire key", code)
	}
}

func TestCreateHandlerExplicitAuthFragmentRequirement(t *testing.T) {
	input := analyzePermissionFixture(t, `model Record @noTime @crud { id: Int @id @auto name: String }`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	model := input.Files[0].Models[0]
	if findDirective(model.Directives, "auth") != nil || findDirective(model.Directives, "withAuth") != nil {
		t.Fatal("plain CRUD fixture unexpectedly requires authentication")
	}
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Record": {"id": 1, "name": 2}}})
	generated, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
	if err != nil || generated == nil {
		t.Fatalf("plain CRUD formal generation failed: %v", err)
	}
	if strings.Contains(string(generated.Files["handler.gen.go"]), "identity := luvia.Identity(ctx)") {
		t.Fatal("formal plain CRUD gained an auth requirement")
	}
	var plain, guarded strings.Builder
	generateCreateHandler(&plain, model, "plainRecord", nil, false, nil)
	generateCreateHandler(&guarded, model, "guardedRecord", nil, true, nil)
	if strings.Contains(plain.String(), "errors.Unauthorized") {
		t.Fatal("unrequested fragment auth guard was emitted")
	}
	want := "identity := luvia.Identity(ctx)\n\t\tif identity == nil {\n\t\t\treturn errors.Unauthorized\n\t\t}\n\t\treq.Buf.Identity = identity"
	if !strings.Contains(guarded.String(), want) {
		t.Fatal("explicit needAuth omitted the default identity guard", guarded.String())
	}
	if strings.Index(guarded.String(), want) >= strings.Index(guarded.String(), "builder := app.Record.Create()") {
		t.Fatal("identity guard follows the mutation builder")
	}
	if _, err := format.Source([]byte("package generated\n" + guarded.String())); err != nil {
		t.Fatalf("guarded private fragment is not Go syntax: %v", err)
	}
}
