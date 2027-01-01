package codegen

import (
	"go/format"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func pos0() token.Position {
	return token.Position{File: "test.luxo", Line: 1, Col: 1}
}

func TestLoaderCollectionBoundaries(t *testing.T) {
	if got := loaderNameFromLoadCall(loadCallInfo{modelName: "User"}); got != "ExtendUser" {
		t.Fatalf("primary-key loader = %q", got)
	}
	var calls []loadCallInfo
	seen := make(map[string]bool)
	recordLoadCallExpr(nil, seen, &calls, nil)
	recordLoadCallExpr(&ast.CallExpr{Func: &ast.MemberExpr{
		Object: &ast.Literal{Kind: token.Int, Value: "1"}, Field: "load",
	}}, seen, &calls, nil)
	if len(calls) != 0 || len(seen) != 0 {
		t.Fatal("invalid receiver registered a loader")
	}
	result := &semantic.Result{Files: []*ast.File{
		{Name: "origin/first/model.luxo", Extends: []*ast.ExtendDecl{{Name: "User"}}},
		{Name: "origin/second/model.luxo", Extends: []*ast.ExtendDecl{{Name: "User"}}},
	}}
	if got := collectExtendModels(result); !slices.Equal(got, []string{"User"}) {
		t.Fatalf("repeated external model = %v", got)
	}
}

func TestNamedLoaderTypesDoNotDuplicateDeclarations(t *testing.T) {
	call := loadCallInfo{modelName: "Post", argNames: []string{"userId"}, argTypes: []string{"int64"}}
	var output strings.Builder
	generateNamedLoaderTypes(&output, []loadCallInfo{call, call}, make(map[string]bool))
	if strings.Count(output.String(), "type PostByUserIdLoader =") != 1 {
		t.Fatalf("duplicate loader declaration:\n%s", output.String())
	}
}

func TestRemoteLoadersDeduplicateSharedRelations(t *testing.T) {
	group := modelRelations{modelName: "User", relations: []Relation{{
		TargetName: "Post", RemoteKey: "userId", IsList: true, KeyGoType: "int64",
	}}}
	result := &semantic.Result{Files: []*ast.File{{Extends: []*ast.ExtendDecl{{Name: "User"}}}}}
	var single, repeated strings.Builder
	g := defaultGenerator()
	g.generateRemoteLoaders(&single, result, dataLoaderInputs{relations: []modelRelations{group}, pkModels: []string{"User"}, remotePKModels: []string{"User"}, hasRemote: true}, nil, loaderProjectionPlan{})
	g.generateRemoteLoaders(&repeated, result, dataLoaderInputs{relations: []modelRelations{group, group}, pkModels: []string{"User"}, remotePKModels: []string{"User"}, hasRemote: true}, nil, loaderProjectionPlan{})
	if single.Len() == 0 || single.String() != repeated.String() {
		t.Fatal("duplicate relation changed remote loader construction")
	}
}

func TestNamedLoadersPreserveSoftDeleteConditions(t *testing.T) {
	for _, call := range []loadCallInfo{
		{modelName: "Post", argNames: []string{"userId"}, argTypes: []string{"int64"}},
		{modelName: "Post", argNames: []string{"userId", "slug"}, argTypes: []string{"int64", "string"}},
	} {
		for _, soft := range []bool{false, true} {
			var source strings.Builder
			defaultGenerator().generateFKLoadBatchFunc(&source, call, soft)
			text := source.String()
			want := 0
			if soft {
				want = 1
			}
			if got := strings.Count(text, `lux.NewTimeField("\"deleted_at\"").IsNull()`); got != want {
				t.Fatalf("%v soft=%v: deletion predicate count=%d, want=%d", call.argNames, soft, got, want)
			}
			if soft && len(call.argNames) == 1 && !strings.Contains(text, `keys, lux.NewTimeField("\"deleted_at\"").IsNull())`) {
				t.Fatal("single-key query must pass the deletion filter to the database method")
			}
			if soft && len(call.argNames) > 1 && strings.Index(text, `lux.NewTimeField("\"deleted_at\"")`) > strings.Index(text, "lux.BuildSelectSQL") {
				t.Fatal("soft deletion was added after query construction")
			}
		}
	}
}

func TestAnalyzeRelationsBelongsTo(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "user", Type: &ast.TypeRef{Name: "User"}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != BelongsTo {
		t.Errorf("type = %v, want BelongsTo", r.Type)
	}
	if r.LocalKey != "userId" || r.RemoteKey != "id" {
		t.Errorf("keys = (%s, %s), want (userId, id)", r.LocalKey, r.RemoteKey)
	}
}

func TestAnalyzeRelationsHasMany(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != HasMany {
		t.Errorf("type = %v, want HasMany", r.Type)
	}
	if r.LocalKey != "id" || r.RemoteKey != "userId" {
		t.Errorf("keys = (%s, %s), want (id, userId)", r.LocalKey, r.RemoteKey)
	}
}

func TestAnalyzeRelationsHasOne(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "profile", Type: &ast.TypeRef{Name: "Profile"}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != HasOne {
		t.Errorf("type = %v, want HasOne", r.Type)
	}
	if r.LocalKey != "id" || r.RemoteKey != "userId" {
		t.Errorf("keys = (%s, %s), want (id, userId)", r.LocalKey, r.RemoteKey)
	}
}

func TestAnalyzeRelationsWithBy(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "authorId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "author", Type: &ast.TypeRef{Name: "User"}, Directives: []*ast.Directive{
				{Name: "by", Args: []*ast.NamedArg{
					{Value: &ast.Ident{Name: "authorId"}},
					{Value: &ast.Ident{Name: "id"}},
				}},
			}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != BelongsTo {
		t.Errorf("type = %v, want BelongsTo", r.Type)
	}
	if r.RemoteKey != "id" || r.LocalKey != "authorId" {
		t.Errorf("keys = remote:%s local:%s, want remote:id local:authorId", r.RemoteKey, r.LocalKey)
	}
}

func TestAnalyzeRelationsSkipsEnum(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{"Role": true})
	if len(rels) != 0 {
		t.Errorf("enum field should not be a relation, got %d", len(rels))
	}
}

func TestGenerateDataLoaderFile(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
					},
				},
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	if src == nil {
		t.Fatal("should generate dataloader file")
	}
	code := string(src)

	checks := []string{
		"PostsByUserIdLoader",
		"UserByIdLoader",
		`app.DB.QueryIntBatch(ctx, scanPost, "\"posts\"", fields, "\"user_id\"", keys)`,
		`app.DB.QueryIntBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys)`,
		"type Loaders struct",
		"func (a *App) SetLoaders",
	}
	for _, check := range checks {
		if !strings.Contains(code, check) {
			t.Errorf("missing %q in:\n%s", check, code)
		}
	}
}

func TestDataLoaderGenericQueryDoesNotImportDriver(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{Extends: []*ast.ExtendDecl{{Name: "User"}}}}}
	source := string(defaultGenerator().generateDataLoaderFile(result, "generated", nil, nil))
	if !strings.Contains(source, `app.DB.QueryIntBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys)`) {
		t.Fatal("expected the database method for batch reads")
	}
	if strings.Contains(source, DriverPG.DriverImport()) || strings.Contains(source, `"github.com/light-speak/luxo/pkg/lux"`) {
		t.Fatal("plain method-based loaders must omit unused database and condition packages")
	}
}

func TestGenerateDataLoaderFileNoRelations(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Pos:  pos0(),
				Name: "Config",
				Fields: []*ast.FieldDecl{
					{Name: "key", Type: &ast.TypeRef{Name: "String"}},
				},
			}},
		}},
	}
	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	if src != nil {
		t.Error("should return nil when no relations")
	}
}

func TestLoaderTypeName(t *testing.T) {
	r1 := Relation{TargetName: "Post", RemoteKey: "userId", IsList: true}
	if got := loaderTypeName("User", r1); got != "PostsByUserIdLoader" {
		t.Errorf("got %q", got)
	}

	r2 := Relation{TargetName: "User", RemoteKey: "id", IsList: false}
	if got := loaderTypeName("Post", r2); got != "UserByIdLoader" {
		t.Errorf("got %q", got)
	}
}

func TestLowerFirst(t *testing.T) {
	tests := []struct{ in, want string }{
		{"User", "user"},
		{"Post", "post"},
		{"", ""},
		{"a", "a"},
	}
	for _, tt := range tests {
		if got := str.LowerFirst(tt.in); got != tt.want {
			t.Errorf("str.LowerFirst(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestAnalyzeRelationsWithByHasMany(t *testing.T) {
	// @by on a list field → HasMany
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "articles", Type: &ast.TypeRef{Name: "Article", IsList: true}, Directives: []*ast.Directive{
				{Name: "by", Args: []*ast.NamedArg{
					{Value: &ast.Ident{Name: "id"}},
					{Value: &ast.Ident{Name: "authorId"}},
				}},
			}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != HasMany {
		t.Errorf("type = %v, want HasMany", r.Type)
	}
	if r.RemoteKey != "authorId" || r.LocalKey != "id" {
		t.Errorf("keys = remote:%s local:%s, want remote:authorId local:id", r.RemoteKey, r.LocalKey)
	}
}

func TestAnalyzeRelationsWithByHasOne(t *testing.T) {
	// @by on a non-list field where the localKey is NOT a FK on this model → HasOne
	// The local key must not match any existing field name in the model
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "settings", Type: &ast.TypeRef{Name: "Settings"}, Directives: []*ast.Directive{
				{Name: "by", Args: []*ast.NamedArg{
					{Value: &ast.Ident{Name: "nonExistentKey"}},
					{Value: &ast.Ident{Name: "userId"}},
				}},
			}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != HasOne {
		t.Errorf("type = %v, want HasOne", r.Type)
	}
}

func TestAnalyzeRelationsSkipsNilType(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "unknown", Type: nil},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 0 {
		t.Errorf("nil type should be skipped, got %d relations", len(rels))
	}
}

func TestAnalyzeRelationsSkipsComputed(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "postCount", Type: &ast.TypeRef{Name: "Post"}, Computed: &ast.ComputedField{}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 0 {
		t.Errorf("computed fields should be skipped, got %d relations", len(rels))
	}
}

func TestAnalyzeRelationsUsesTargetPrimaryKeyName(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModelIDType:  map[string]string{"Product": "String"},
		ModelIDField: map[string]string{"Product": "sku"},
	}})

	review := &ast.ModelDecl{
		Name: "Review",
		Fields: []*ast.FieldDecl{
			{Name: "productSku", Type: &ast.TypeRef{Name: "String"}},
			{Name: "product", Type: &ast.TypeRef{Name: "Product"}},
		},
	}
	relations := generator.analyzeRelations(review, nil)
	if len(relations) != 1 {
		t.Fatalf("got %d relations, want 1", len(relations))
	}
	relation := relations[0]
	if relation.Type != BelongsTo || relation.LocalKey != "productSku" || relation.RemoteKey != "sku" || relation.KeyGoType != "string" {
		t.Fatalf("unexpected custom-primary-key relation: %+v", relation)
	}
}

func TestAnalyzeRelationsByUsesExplicitCustomKey(t *testing.T) {
	model := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "uuid", Type: &ast.TypeRef{Name: "UUID"}, Directives: []*ast.Directive{{Name: "id"}}},
			{
				Name: "posts",
				Type: &ast.TypeRef{Name: "Post", IsList: true},
				Directives: []*ast.Directive{{
					Name: "by",
					Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "uuid"}}, {Value: &ast.Ident{Name: "authorId"}}},
				}},
			},
		},
	}
	relations := analyzeRelations(model, nil)
	if len(relations) != 1 || relations[0].LocalKey != "uuid" || relations[0].RemoteKey != "authorId" {
		t.Fatalf("relation = %+v", relations)
	}
	// A syntactically incomplete mapping never reaches generation after analysis.
	// Direct callers with a hand-built AST still should not generate a relation.
	model.Fields[1].Directives[0].Args = model.Fields[1].Directives[0].Args[1:]
	if got := analyzeRelations(model, nil); len(got) != 0 {
		t.Fatalf("incomplete explicit mapping produced a relation: %+v", got)
	}
}

func TestGenerateDataLoaderDedup(t *testing.T) {
	// Two models with relations to the same target via the same key
	// should deduplicate loader types
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
				{
					Pos:  pos0(),
					Name: "Comment",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}
	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	code := string(src)

	// UserByIdLoader type should appear only once
	count := strings.Count(code, "type UserByIdLoader")
	if count != 1 {
		t.Errorf("UserByIdLoader type should be defined once, found %d times", count)
	}
}

func TestRelTypeName(t *testing.T) {
	if relTypeName(BelongsTo) != "belongsTo" {
		t.Error("BelongsTo")
	}
	if relTypeName(HasMany) != "hasMany" {
		t.Error("HasMany")
	}
	if relTypeName(HasOne) != "hasOne" {
		t.Error("HasOne")
	}
	if relTypeName(RelationType(99)) != "unknown" {
		t.Error("unknown")
	}
}

func TestGenerateDataLoaderWithExternalSoftModels(t *testing.T) {
	// Test externalSoftModels non-nil path + soft target filtering
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}

	// User is soft-deleted externally
	externalSoft := map[string]bool{"User": true}
	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, externalSoft)
	if src == nil {
		t.Fatal("should generate dataloader file")
	}
	code := string(src)

	// Should contain soft delete filter for User target
	if !strings.Contains(code, `app.DB.QueryIntBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys, lux.NewTimeField("\"deleted_at\"").IsNull())`) {
		t.Errorf("should filter soft-deleted User targets:\n%s", code)
	}
	if !strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux"`) {
		t.Error("soft-delete filter requires the condition package")
	}
}

func TestGenerateDataLoaderWithLocalSoftModel(t *testing.T) {
	// Test local @soft model detected in generateDataLoaderFile
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
					},
				},
				{
					Pos:        pos0(),
					Name:       "Post",
					Directives: []*ast.Directive{{Name: "soft"}},
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
					},
				},
			},
		}},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	if src == nil {
		t.Fatal("should generate dataloader file")
	}
	code := string(src)

	// HasMany to Post (which is @soft) should add deleted_at filter
	if !strings.Contains(code, "deleted_at") {
		t.Errorf("should filter soft-deleted Post targets:\n%s", code)
	}
}

func TestDeduplicateLoadersSkipsDuplicate(t *testing.T) {
	// Two relations that produce the same loader field name
	allRelations := []modelRelations{
		{
			modelName: "Post",
			relations: []Relation{
				{FieldName: "user", TargetName: "User", RemoteKey: "id", LocalKey: "userId"},
			},
		},
		{
			modelName: "Comment",
			relations: []Relation{
				// Same fieldName pattern: Comment + user → CommentUser, different from PostUser
				// Use same modelName+field combo to force dedup
				{FieldName: "user", TargetName: "User", RemoteKey: "id", LocalKey: "userId"},
			},
		},
	}

	// PostUser and CommentUser are different, so both should be kept
	entries := deduplicateLoaders(allRelations)
	if len(entries) != 2 {
		// This tests that unique names are kept; let's create a real duplicate
		t.Logf("got %d entries (expected 2 for different model names)", len(entries))
	}

	// Test with actual duplicates: same model+field produces same loaderFieldName
	dupRelations := []modelRelations{
		{
			modelName: "Post",
			relations: []Relation{
				{FieldName: "user", TargetName: "User", RemoteKey: "id", LocalKey: "userId"},
				{FieldName: "user", TargetName: "User", RemoteKey: "id", LocalKey: "userId"},
			},
		},
	}
	entries2 := deduplicateLoaders(dupRelations)
	if len(entries2) != 1 {
		t.Errorf("duplicate loaders should be deduped, got %d", len(entries2))
	}
}

func TestGenerateDefaultLoadersDeduplicate(t *testing.T) {
	// Test that generateDefaultLoaders skips duplicate loaders (seen map)
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
				{
					Pos:  pos0(),
					Name: "Comment",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	code := string(src)

	// UserByIdLoader should only appear once as a type definition
	typeCount := strings.Count(code, "type UserByIdLoader")
	if typeCount != 1 {
		t.Errorf("UserByIdLoader type should be defined once, found %d times", typeCount)
	}
}

func TestAnalyzeRelationsNullableFK(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int", Nullable: true}},
			{Name: "user", Type: &ast.TypeRef{Name: "User", Nullable: true}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	if len(rels) != 1 {
		t.Fatalf("expected 1 relation, got %d", len(rels))
	}
	r := rels[0]
	if r.Type != BelongsTo {
		t.Errorf("type = %v, want BelongsTo", r.Type)
	}
	if !r.FKNullable {
		t.Error("FKNullable should be true for userId: Int?")
	}
}

func TestAnalyzeRelationsNonNullableFK(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "user", Type: &ast.TypeRef{Name: "User"}},
		},
	}
	rels := analyzeRelations(m, map[string]bool{})
	r := rels[0]
	if r.FKNullable {
		t.Error("FKNullable should be false for userId: Int")
	}
}

func TestIsFKNullable(t *testing.T) {
	fields := []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "userId", Type: &ast.TypeRef{Name: "Int", Nullable: true}},
		{Name: "categoryId", Type: &ast.TypeRef{Name: "Int"}},
	}

	if !isFKNullable(fields, "userId") {
		t.Error("userId should be nullable")
	}
	if isFKNullable(fields, "categoryId") {
		t.Error("categoryId should not be nullable")
	}
	if isFKNullable(fields, "nonExistent") {
		t.Error("non-existent field should return false")
	}
}

// TestGoTypeToCondField covers all branches of goTypeToCondField including
// the previously-untested "string" and "uuid.UUID" cases and the default.
func TestGoTypeToCondField(t *testing.T) {
	cases := []struct {
		goType string
		want   string
	}{
		{"int64", "IntField"},
		{"string", "StringField"},
		{"uuid.UUID", "UUIDField"},
		{"float64", "IntField"},   // default fallback
		{"time.Time", "IntField"}, // default fallback
	}
	for _, tc := range cases {
		got := goTypeToCondField(tc.goType)
		if got != tc.want {
			t.Errorf("goTypeToCondField(%q) = %q, want %q", tc.goType, got, tc.want)
		}
	}
}

// TestGenerateDataLoaderWithStringFK covers the goTypeToCondField("string") branch
// by creating a model whose FK is a String type, so KeyGoType = "string".
func TestGenerateDataLoaderWithStringFK(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						// Use a String FK so KeyGoType maps to "string"
						{Name: "userId", Type: &ast.TypeRef{Name: "String"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	if src == nil {
		t.Fatal("should generate dataloader file")
	}
	code := string(src)
	if !strings.Contains(code, `app.DB.QueryStringBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys)`) {
		t.Errorf("string FK should use QueryStringBatch:\n%s", code)
	}
}

// TestGenerateDataLoaderWithUUIDFK covers the goTypeToCondField("uuid.UUID") branch.
func TestGenerateDataLoaderWithUUIDFK(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						// UUID FK so KeyGoType = "uuid.UUID"
						{Name: "userId", Type: &ast.TypeRef{Name: "UUID"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	if src == nil {
		t.Fatal("should generate dataloader file")
	}
	code := string(src)
	if !strings.Contains(code, `app.DB.QueryUUIDBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys)`) {
		t.Errorf("UUID FK should use QueryUUIDBatch:\n%s", code)
	}
}

// TestGenerateDataLoaderDefaultLoadersDedupSeenMap covers the seen-map branch
// in generateDefaultLoaders (line 267–268: already-seen loader name is skipped).
func TestGenerateDataLoaderDefaultLoadersDedupSeenMap(t *testing.T) {
	// Two models that share the same loaderFieldName → second is skipped.
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{
				{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
				{
					Pos:  pos0(),
					Name: "Post", // duplicate model name → same loaderFieldName
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "user", Type: &ast.TypeRef{Name: "User"}},
					},
				},
			},
		}},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "luxo", nil, nil)
	if src == nil {
		t.Fatal("should generate dataloader file")
	}
	code := string(src)

	// PostUser loader should appear exactly once as a batch function inline
	count := strings.Count(code, "func(ctx context.Context, keys []int64, selected []*selection.Field) (map[int64]*User, error)")
	if count != 1 {
		t.Errorf("deduplicated default loader should appear once, got %d", count)
	}
}

// --- Extend DataLoader load-by-PK ---

func TestGenerateDataLoaderExtendByPK(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{
		Events: &EventContext{ModelModule: map[string]string{"User": "user"}},
		IDs: StableIDs{
			APIs:        map[string]int{"svc:batchLoad:User": 42},
			APIParams:   map[string]map[string]int{"svc:batchLoad:User": {"keys": 1}},
			ModelFields: map[string]map[string]int{"User": {"id": 1, "phone": 2}},
		},
	})

	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/user.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  pos0(),
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "phone", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
			},
			{
				Name: "origin/post.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
					},
				}},
				Extends: []*ast.ExtendDecl{{
					Name: "User",
					Fields: []*ast.FieldDecl{
						{Name: "phone", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
			},
		},
	}

	src := generator.generateDataLoaderFile(result, "post_luxo", map[string]bool{}, nil)
	if src == nil {
		t.Fatal("expected dataloader file")
	}
	code := string(src)

	// Should have ExtendUser loader in struct
	if !strings.Contains(code, "ExtendUser *dataloader.Loader[int64, *User]") {
		t.Error("missing ExtendUser loader in struct")
	}

	// Should have load-by-PK batch function
	if !strings.Contains(code, `app.DB.QueryIntBatch(ctx, scanUser, "\"users\"", fields, "\"id\"", keys)`) {
		t.Error("missing PK condition in extend batch function")
	}

	// Should use scanUser
	if !strings.Contains(code, "scanUser") {
		t.Error("missing scanUser in extend batch function")
	}

	// Should have type alias
	if !strings.Contains(code, "ExtendUserByIdLoader") {
		t.Error("missing ExtendUserByIdLoader type")
	}
	if !strings.Contains(code, `client := rpcClients["user"]`) {
		t.Errorf("remote loader must route by owning module:\n%s", code)
	}
	if !strings.Contains(code, "enc.WriteFieldIntArray(1, keys)") {
		t.Errorf("remote loader must encode keys as one canonical list param:\n%s", code)
	}
	if !strings.Contains(code, `fields = selection.EnsureField(fields, "id")`) {
		t.Errorf("extend loader must always select its map key:\n%s", code)
	}
	if !strings.Contains(code, `selectionMask, err := schema.SelectToBatchFieldMask(fields, model, registry)`) {
		t.Errorf("remote loader must encode the recursive field selection within its budget:\n%s", code)
	}
	if !strings.Contains(code, `client.CallWithMaskTargetContext(ctx, luvia.BearerToken(ctx), 42, selectionMask, enc.Bytes(), rpc.TraceTarget{Operation: "svc:batchLoad:User", Field: "", Selection: selection.Format(fields), Dependency: api.TraceDependencySequential})`) {
		t.Errorf("remote loader must forward its field selection:\n%s", code)
	}
}

func TestGenerateRemoteLoadersUsesRPCForExternalBelongsToRelations(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{
		Events: &EventContext{ModelModule: map[string]string{"Post": "post", "User": "user"}},
		IDs: StableIDs{
			APIs:        map[string]int{"svc:batchLoad:User": 42},
			APIParams:   map[string]map[string]int{"svc:batchLoad:User": {"keys": 1}},
			ModelFields: map[string]map[string]int{"User": {"id": 1, "username": 2}},
		},
	})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/post/model.luxo",
		Models: []*ast.ModelDecl{{
			Name: "Post",
			Fields: []*ast.FieldDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "authorId", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "author", Type: &ast.TypeRef{Name: "User"}, Directives: []*ast.Directive{{Name: "by", Args: []*ast.NamedArg{
					{Value: &ast.Ident{Name: "authorId"}},
					{Value: &ast.Ident{Name: "id"}},
				}}}},
			},
		}},
		Extends: []*ast.ExtendDecl{{Name: "User", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "username", Type: &ast.TypeRef{Name: "String"}},
		}}},
	}}}

	code := string(generator.generateDataLoaderFile(result, "post_luxo", nil, nil))
	_, remote, ok := strings.Cut(code, "func NewRemoteLoaders")
	if !ok {
		t.Fatalf("missing NewRemoteLoaders:\n%s", code)
	}
	if got := strings.Count(remote, `client := rpcClients["user"]`); got != 2 {
		t.Fatalf("external relation and extend loaders must both use user RPC, got %d:\n%s", got, remote)
	}
	if strings.Contains(remote, `app.DB.QueryIntBatch(ctx, scanUser,`) {
		t.Fatalf("external relation must not query a table in the local service database:\n%s", remote)
	}
	if !strings.Contains(remote, "return NewRemoteLoaders(tx, rpcClients, registry, cfg)") ||
		!strings.Contains(remote, "cfg.MaxBatch = 1") {
		t.Fatalf("transaction loader factory lost remote routing or synchronous dispatch:\n%s", remote)
	}
}

func TestGenerateDataLoaderExtendByUUID(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModelModule: map[string]string{"Account": "identity"},
		ModelIDType: map[string]string{"Account": "UUID"},
	}, IDs: StableIDs{
		APIs:        map[string]int{"svc:batchLoad:Account": 44},
		APIParams:   map[string]map[string]int{"svc:batchLoad:Account": {"keys": 1}},
		ModelFields: map[string]map[string]int{"Account": {"id": 1, "name": 2}},
	}})

	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/order.luxo",
		Extends: []*ast.ExtendDecl{{
			Name: "Account",
			Fields: []*ast.FieldDecl{{
				Name: "name",
				Type: &ast.TypeRef{Name: "String"},
			}},
		}},
	}}}
	code := string(generator.generateDataLoaderFile(result, "order_luxo", nil, nil))

	checks := []string{
		`"github.com/google/uuid"`,
		"ExtendAccount *dataloader.Loader[uuid.UUID, *Account]",
		"keys []uuid.UUID",
		`app.DB.QueryUUIDBatch(ctx, scanAccount, "\"accounts\"", fields, "\"id\"", keys)`,
		"enc.WriteFieldHeader(1)",
		"if err := enc.WriteArrayHeader(len(keys)); err != nil { return nil, err }",
		"for _, key := range keys { enc.WriteUUID([16]byte(key)) }",
		`client := rpcClients["identity"]`,
	}
	for _, check := range checks {
		if !strings.Contains(code, check) {
			t.Errorf("UUID extend loader missing %q:\n%s", check, code)
		}
	}
}

func TestGenerateRemoteKeyEncodingString(t *testing.T) {
	var b strings.Builder
	generateRemoteKeyEncoding(&b, "String", 1)
	if got := b.String(); !strings.Contains(got, "enc.WriteFieldStringArray(1, keys)") {
		t.Fatalf("string key encoding = %q", got)
	}
}

func TestDataLoaderNeedsUUIDFromRelationsAndCalls(t *testing.T) {
	relationGroups := []modelRelations{{relations: []Relation{{KeyGoType: "uuid.UUID"}}}}
	if !dataLoaderNeedsUUID(relationGroups, nil, nil) {
		t.Fatal("UUID relation did not request the UUID import")
	}
	if !dataLoaderNeedsUUID(nil, nil, []loadCallInfo{{argTypes: []string{"string", "uuid.UUID"}}}) {
		t.Fatal("UUID load key did not request the UUID import")
	}
	if dataLoaderNeedsUUID(nil, nil, []loadCallInfo{{argTypes: []string{"string"}}}) {
		t.Fatal("non-UUID loader requested the UUID import")
	}
}

func TestGenerateDataLoaderFKLoad(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/post.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "title", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
				APIs: []*ast.ApiDecl{{
					Name:   "getPostsByUser",
					Params: []*ast.ParamDecl{{Name: "userId", Type: &ast.TypeRef{Name: "Int"}}},
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ValStmt{
							Name: "posts",
							Value: &ast.CallExpr{
								Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
								Args: []*ast.NamedArg{{Name: "userId", Value: &ast.Ident{Name: "userId"}}},
							},
						},
					}},
				}},
			},
		},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "post_luxo", map[string]bool{}, nil)
	if src == nil {
		t.Fatal("expected dataloader file for FK load")
	}
	code := string(src)

	// Should have PostByUserId loader
	if !strings.Contains(code, "PostByUserId") {
		t.Error("missing PostByUserId loader")
	}
	// Should have batch function with user_id condition
	if !strings.Contains(code, `app.DB.QueryIntBatch(ctx, scanPost, "\"posts\"", fields, "\"user_id\"", keys)`) {
		t.Error("missing user_id FK condition")
	}
}

func TestGenerateDataLoaderRemoteNamedLoad(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{
		Events: &EventContext{ModelModule: map[string]string{"User": "user"}},
		IDs: StableIDs{
			APIs:        map[string]int{"svc:load:User:email": 71},
			APIParams:   map[string]map[string]int{"svc:load:User:email": {"email": 1}},
			ModelFields: map[string]map[string]int{"User": {"id": 1, "email": 2, "name": 3}},
		},
	})

	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/post.luxo",
		Extends: []*ast.ExtendDecl{{
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "email", Type: &ast.TypeRef{Name: "String"}},
				{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			},
		}},
		APIs: []*ast.ApiDecl{{
			Name: "findAuthors",
			Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
				Args: []*ast.NamedArg{{Name: "email", Value: &ast.Ident{Name: "email"}}},
			}}}},
		}},
	}}}

	code := string(generator.generateDataLoaderFile(result, "post_luxo", nil, nil))
	if _, err := format.Source([]byte(code)); err != nil {
		t.Fatalf("remote named loader generated invalid Go: %v\n%s", err, code)
	}
	checks := []string{
		`client := rpcClients["user"]`,
		"enc.WriteFieldStringArray(1, keys)",
		`client.CallWithMaskTargetContext(ctx, luvia.BearerToken(ctx), 71, selectionMask, enc.Bytes(), rpc.TraceTarget{Operation: "svc:load:User:email", Selection: selection.Format(fields), Dependency: api.TraceDependencySequential})`,
		`model := registry.Models["User"]`,
		`selectionMask, err := schema.SelectToBatchFieldMask(fields, model, registry)`,
		`selectionMask, err = rpc.CompactBatchFieldMask(selectionMask)`,
		"groupCount != uint64(len(keys))",
		"codec.ReadBytes(resp, off)",
	}
	for _, check := range checks {
		if !strings.Contains(code, check) {
			t.Errorf("remote named loader missing %q:\n%s", check, code)
		}
	}
}

func TestGenerateRemoteCompositeNamedLoad(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{
		Events: &EventContext{ModelModule: map[string]string{"Post": "post", "User": "user"}},
		IDs: StableIDs{
			APIs:        map[string]int{"svc:load:Post:tenantId:slug": 72},
			APIParams:   map[string]map[string]int{"svc:load:Post:tenantId:slug": {"tenantId": 1, "slug": 2}},
			ModelFields: map[string]map[string]int{"Post": {"id": 1, "title": 2, "secret": 3}},
		},
	})
	call := loadCallInfo{
		modelName:    "Post",
		sourceModule: "feed",
		argNames:     []string{"tenantId", "slug"},
		argTypes:     []string{"int64", "string"},
		argTypeNames: []string{"Int", "String"},
	}
	var b strings.Builder
	generator.generateRemoteNamedLoadBatchFunc(&b, call, "schema")
	out := b.String()
	for _, want := range []string{
		"keys []PostByTenantIdAndSlugKey",
		"tenantIdKeys := make([]int64, len(keys))",
		"slugKeys := make([]string, len(keys))",
		"tenantIdKeys[i] = key.TenantId",
		"enc.WriteFieldIntArray(1, tenantIdKeys)",
		"enc.WriteFieldStringArray(2, slugKeys)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("remote composite loader missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `case "secret":`) {
		t.Fatalf("remote field mask exposed hidden field:\n%s", out)
	}
}

func TestGenerateRemoteArrayEncodingUUID(t *testing.T) {
	var b strings.Builder
	generateRemoteArrayEncoding(&b, 7, "UUID", "keys")
	out := b.String()
	for _, want := range []string{
		"enc.WriteFieldHeader(7)",
		"if err := enc.WriteArrayHeader(len(keys)); err != nil { return nil, err }",
		"for _, key := range keys { enc.WriteUUID([16]byte(key)) }",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("UUID array encoding missing %q:\n%s", want, out)
		}
	}
}

func TestGenerateRemoteLoadersKeepsLocalNamedLoadsLocal(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{ModelModule: map[string]string{"Post": "post"}}})
	call := loadCallInfo{
		modelName:    "Post",
		sourceModule: "post",
		argNames:     []string{"slug"},
		argTypes:     []string{"string"},
		argTypeNames: []string{"String"},
	}
	var b strings.Builder
	result := &semantic.Result{Files: []*ast.File{{Extends: []*ast.ExtendDecl{{Name: "User"}}}}}
	generator.generateRemoteLoaders(&b, result, dataLoaderInputs{pkModels: []string{"User"}, remotePKModels: []string{"User"}, loadCalls: []loadCallInfo{call}, hasRemote: true}, nil, loaderProjectionPlan{})
	if out := b.String(); !strings.Contains(out, `app.DB.QueryStringBatch(ctx, scanPost, "\"posts\"", fields, "\"slug\"", keys)`) {
		t.Fatalf("local named load did not use the database batch function:\n%s", out)
	}
}

func TestExternalModelFieldNamesSkipsOtherExtensions(t *testing.T) {
	result := &semantic.Result{Files: []*ast.File{{Extends: []*ast.ExtendDecl{
		{Name: "Account", Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}}},
		{Name: "User", Fields: []*ast.FieldDecl{{Name: "email", Type: &ast.TypeRef{Name: "String"}}}},
	}}}}
	if got := defaultGenerator().externalModelFieldNames(result, "User"); !slices.Equal(got, []string{"id", "email"}) {
		t.Fatalf("external fields = %v", got)
	}
}

func TestGenerateDataLoaderCompositeKeyLoad(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/post.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "type", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
				APIs: []*ast.ApiDecl{{
					Name: "getArticles",
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ValStmt{
							Name: "articles",
							Value: &ast.CallExpr{
								Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
								Args: []*ast.NamedArg{
									{Name: "userId", Value: &ast.Ident{Name: "uid"}},
									{Name: "type", Value: &ast.Literal{Kind: token.String, Value: "article"}},
								},
							},
						},
					}},
				}},
			},
		},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "post_luxo", map[string]bool{}, nil)
	if src == nil {
		t.Fatal("expected dataloader file for composite load")
	}
	code := string(src)

	// Should have composite key struct
	if !strings.Contains(code, "PostByUserIdAndTypeKey") {
		t.Error("missing composite key struct")
	}
	// Should have composite loader
	if !strings.Contains(code, "PostByUserIdAndType") {
		t.Error("missing composite loader")
	}
	// Should have multi-condition WHERE
	if !strings.Contains(code, `"\"user_id\""`) && !strings.Contains(code, `"\"type\""`) {
		t.Error("missing multi-condition WHERE")
	}
	// Composite key field types must be resolved from the model declaration:
	// userId is Int → int64, type is String → string (not hardcoded int64).
	if !strings.Contains(code, "Type string") {
		t.Errorf("composite key 'type' field should be string, not int64:\n%s", code)
	}
	if !strings.Contains(code, `lux.NewStringField("\"type\"").Eq(k.Type)`) {
		t.Errorf("composite key 'type' condition should use NewStringField:\n%s", code)
	}
	if !strings.Contains(code, "groups[i] = lux.AllOf(") || !strings.Contains(code, "lux.AnyOf(groups...)") {
		t.Errorf("composite load must preserve exact key tuples:\n%s", code)
	}
	if strings.Contains(code, "typeSet :=") || strings.Contains(code, ".In(typeKeys...)") || strings.Contains(code, "app.DB.QueryStringBatch(") || strings.Contains(code, "app.DB.QueryIntBatch(") {
		t.Errorf("composite load must not query the cross product of key columns:\n%s", code)
	}
}

// TestGenerateDataLoaderSingleStringFKLoad verifies a single-arg load() on a
// String FK column generates a string-keyed loader (not hardcoded int64).
func TestGenerateDataLoaderSingleStringFKLoad(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{
			{
				Name: "origin/post.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  pos0(),
					Name: "Post",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "slug", Type: &ast.TypeRef{Name: "String"}},
					},
				}},
				APIs: []*ast.ApiDecl{{
					Name: "getBySlug",
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ValStmt{
							Name: "posts",
							Value: &ast.CallExpr{
								Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
								Args: []*ast.NamedArg{{Name: "slug", Value: &ast.Ident{Name: "s"}}},
							},
						},
					}},
				}},
			},
		},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "post_luxo", map[string]bool{}, nil)
	if src == nil {
		t.Fatal("expected dataloader file for string FK load")
	}
	code := string(src)

	if !strings.Contains(code, "PostBySlug *dataloader.Loader[string, []*Post]") {
		t.Errorf("string FK load should produce string-keyed loader:\n%s", code)
	}
	if !strings.Contains(code, `app.DB.QueryStringBatch(ctx, scanPost, "\"posts\"", fields, "\"slug\"", keys)`) {
		t.Errorf("string FK load should use QueryStringBatch:\n%s", code)
	}
	if !strings.Contains(code, "keys []string") {
		t.Errorf("string FK batch func should take keys []string:\n%s", code)
	}
}

func TestCollectLoadCalls(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			APIs: []*ast.ApiDecl{
				{
					Name: "api1",
					Body: &ast.Block{Stmts: []ast.Stmt{
						&ast.ValStmt{Name: "u", Value: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
							Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}}, // PK
						}},
						&ast.ValStmt{Name: "p", Value: &ast.CallExpr{
							Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
							Args: []*ast.NamedArg{{Name: "userId", Value: &ast.Ident{Name: "uid"}}}, // FK
						}},
					}},
				},
			},
		}},
	}

	calls := collectLoadCalls(result)
	if len(calls) != 2 {
		t.Fatalf("expected 2 load calls, got %d", len(calls))
	}

	// PK call
	found := false
	for _, c := range calls {
		if c.modelName == "User" && len(c.argNames) == 0 {
			found = true
		}
	}
	if !found {
		t.Error("missing PK load call for User")
	}

	// FK call
	found = false
	for _, c := range calls {
		if c.modelName == "Post" && len(c.argNames) == 1 && c.argNames[0] == "userId" {
			found = true
		}
	}
	if !found {
		t.Error("missing FK load call for Post")
	}
}

func TestScanLoadCalls_IfStmt(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	stmt := &ast.IfStmt{
		Then: &ast.Block{Stmts: []ast.Stmt{
			&ast.ValStmt{Name: "x", Value: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
			}},
		}},
	}
	scanLoadCalls(stmt, seen, &calls, nil)
	if len(calls) != 1 {
		t.Fatalf("expected 1 call from if body, got %d", len(calls))
	}
}

func TestScanLoadCalls_ForStmt(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	stmt := &ast.ForStmt{
		Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.CallExpr{
				Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Post"}, Field: "load"},
				Args: []*ast.NamedArg{{Name: "userId", Value: &ast.Ident{Name: "u"}}},
			}},
		}},
	}
	scanLoadCalls(stmt, seen, &calls, nil)
	if len(calls) != 1 {
		t.Fatalf("expected 1 call from for body, got %d", len(calls))
	}
}

func TestScanLoadCalls_ReturnStmt(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	stmt := &ast.ReturnStmt{
		Value: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
		},
	}
	scanLoadCalls(stmt, seen, &calls, nil)
	if len(calls) != 1 {
		t.Fatalf("expected 1 call from return, got %d", len(calls))
	}
}

func TestScanLoadCalls_Dedup(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	// Same load twice
	for i := 0; i < 2; i++ {
		stmt := &ast.ValStmt{Name: "x", Value: &ast.CallExpr{
			Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
		}}
		scanLoadCalls(stmt, seen, &calls, nil)
	}
	if len(calls) != 1 {
		t.Errorf("duplicate load calls should be deduped, got %d", len(calls))
	}
}

func TestScanLoadCallsExpr_NotCall(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	// Not a CallExpr
	scanLoadCallsExpr(&ast.Ident{Name: "x"}, seen, &calls, nil)
	if len(calls) != 0 {
		t.Error("non-call expr should produce no calls")
	}
}

func TestScanLoadCallsExpr_LowercaseModel(t *testing.T) {
	model := ast.TypeTagged{TypeTag: "user", ModelTypeTag: true}
	for _, sample := range []struct {
		name, receiver string
		object, result ast.TypeTagged
		declaredField  bool
		want           int
	}{
		{name: "model", receiver: "user", object: model, result: model, want: 1},
		{name: "untyped lowercase", receiver: "user"},
		{name: "uppercase non-model", receiver: "User", object: ast.TypeTagged{TypeTag: "User"}, result: model},
		{name: "builder", receiver: "user", object: ast.TypeTagged{TypeTag: "user", ModelTypeTag: true, QueryBuilderTypeTag: true}, result: model},
		{name: "model value", receiver: "record", object: model, result: model},
		{name: "non-model result", receiver: "user", object: model, result: ast.TypeTagged{TypeTag: "Int"}},
		{name: "other model result", receiver: "user", object: model, result: ast.TypeTagged{TypeTag: "Other", ModelTypeTag: true}},
		{name: "declared member", receiver: "user", object: model, result: model, declaredField: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expr := &ast.CallExpr{
				TypeTagged: sample.result,
				Func: &ast.MemberExpr{
					Object:        &ast.Ident{Name: sample.receiver, TypeTagged: sample.object},
					Field:         "load",
					DeclaredField: sample.declaredField,
				},
				Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
			}
			var calls []loadCallInfo
			scanLoadCallsExpr(expr, make(map[string]bool), &calls, nil)
			if len(calls) != sample.want || len(calls) == 1 && calls[0].modelName != sample.receiver {
				t.Fatalf("load calls = %+v, want %d for %q", calls, sample.want, sample.receiver)
			}
		})
	}
}

func TestScanLoadCallsExpr_NotMember(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	// Call on non-member expr
	expr := &ast.CallExpr{
		Func: &ast.Ident{Name: "load"},
	}
	scanLoadCallsExpr(expr, seen, &calls, nil)
	if len(calls) != 0 {
		t.Error("non-member call should produce no calls")
	}
}

func TestScanLoadCallsExpr_NotLoadMethod(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	expr := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "find"},
	}
	scanLoadCallsExpr(expr, seen, &calls, nil)
	if len(calls) != 0 {
		t.Error("non-load method should produce no calls")
	}
}

func TestScanLoadCallsExpr_Nil(t *testing.T) {
	seen := make(map[string]bool)
	var calls []loadCallInfo
	scanLoadCallsExpr(nil, seen, &calls, nil)
	if len(calls) != 0 {
		t.Error("nil expr should produce no calls")
	}
}

func TestCollectLoadCalls_FromFnBody(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Functions: []*ast.FnDecl{{
				Name: "helper",
				Body: &ast.Block{Stmts: []ast.Stmt{
					&ast.ReturnStmt{Value: &ast.CallExpr{
						Func: &ast.MemberExpr{Object: &ast.Ident{Name: "User"}, Field: "load"},
						Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "id"}}},
					}},
				}},
			}},
		}},
	}
	calls := collectLoadCalls(result)
	if len(calls) != 1 {
		t.Errorf("expected 1 call from fn body, got %d", len(calls))
	}
}

func TestCollectLoadCalls_NilBodies(t *testing.T) {
	result := &semantic.Result{
		Files: []*ast.File{{
			Name:      "test.luxo",
			APIs:      []*ast.ApiDecl{{Name: "a1", Body: nil}},
			Functions: []*ast.FnDecl{{Name: "f1", Body: nil}},
		}},
	}
	calls := collectLoadCalls(result)
	if len(calls) != 0 {
		t.Error("nil bodies should produce no calls")
	}
}

func TestGenerateDataLoaderExtendOnlyModule(t *testing.T) {
	// Module with no same-module relations, only extend
	result := &semantic.Result{
		Files: []*ast.File{
			{Name: "origin/user.luxo", Models: []*ast.ModelDecl{{Name: "User"}}},
			{
				Name: "origin/notification.luxo",
				Models: []*ast.ModelDecl{{
					Pos:  pos0(),
					Name: "Notification",
					Fields: []*ast.FieldDecl{
						{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
						{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
					},
				}},
				Extends: []*ast.ExtendDecl{{
					Name:   "User",
					Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}},
				}},
			},
		},
	}

	src := defaultGenerator().generateDataLoaderFile(result, "notification_luxo", map[string]bool{}, nil)
	if src == nil {
		t.Fatal("expected dataloader file even for extend-only module")
	}
	code := string(src)

	if !strings.Contains(code, "ExtendUser") {
		t.Error("missing ExtendUser loader")
	}
	if !strings.Contains(code, "NewDefaultLoaders") {
		t.Error("missing NewDefaultLoaders")
	}
}

func TestDefaultExtendLoaderPreservesSoftDelete(t *testing.T) {
	for _, soft := range []bool{false, true} {
		var source strings.Builder
		defaultGenerator().generateDefaultLoaders(&source, nil, map[string]bool{"Post": soft}, []string{"Post"}, nil, nil, false, loaderProjectionPlan{})
		want := 0
		if soft {
			want = 1
		}
		predicate := `lux.NewTimeField("\"deleted_at\"").IsNull()`
		if got := strings.Count(source.String(), predicate); got != want {
			t.Fatalf("soft=%v: deletion predicates=%d want=%d", soft, got, want)
		}
		if soft && !strings.Contains(source.String(), "keys, "+predicate+")") {
			t.Fatal("primary-key batch read must pass its deletion filter to the database method")
		}
	}
}

func TestExplicitByPreservesChosenForeignKey(t *testing.T) {
	source := `model User @noTime { id: Int @id }
model Post @noTime { id: Int @id userId: Int authorId: Int author: User @by(authorId -> id) }`
	tokens, lexErrors := lexer.New(source, "probe.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := parser.New(tokens).Parse("probe.luxo")
	if len(parseErrors) != 0 {
		t.Fatal(parseErrors)
	}
	result := semantic.Analyze([]*ast.File{file})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	generator := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(result, StableIDs{ModelFields: map[string]map[string]int{"User": {"id": 1}, "Post": {"id": 1, "userId": 2, "authorId": 3, "author": 4}}})})
	if _, err := generator.Generate(result, "generated", nil); err != nil {
		t.Fatal(err)
	}
	relations := generator.analyzeRelations(file.Models[1], nil)
	if len(relations) != 1 {
		t.Fatal(relations)
	}
	if relations[0].LocalKey != "authorId" {
		t.Fatalf("explicit authorId discarded: relation=%+v", relations[0])
	}
}

func TestGenerateRejectsInvalidRelationArguments(t *testing.T) {
	for _, directive := range []string{"@by(authorId -> id) @by(userId -> id)", "@by(authorId -> missing)", "@by(missing -> id)"} {
		source := `model User @noTime { id: Int @id }
model Post @noTime { id: Int @id userId: Int authorId: Int author: User ` + directive + ` }`
		tokens, lexErrors := lexer.New(source, "relation.luxo").Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		file, parseErrors := parser.New(tokens).Parse("relation.luxo")
		if len(parseErrors) != 0 {
			t.Fatal(parseErrors)
		}
		result := semantic.Analyze([]*ast.File{file})
		if len(result.Errors) == 0 {
			t.Fatal("invalid relation accepted", directive)
		}
		generated, err := Generate(result, "generated", GeneratorConfig{Driver: DriverPG})
		if err == nil || generated != nil {
			t.Fatal("invalid relation produced files", directive, err)
		}
	}
}

func TestFormalEntriesRejectInvalidLoadPrimaryKeys(t *testing.T) {
	for _, source := range []string{
		`model Base @noTime { key: String @id } model Product : Base @noTime { name: String } api wrong(value: Int): Product { return Product.load(value) }`,
		`model Product @noTime { key: String @id } api wrong(key: Int): Product { return Product.load(key) }`,
		`model Product @noTime { name: String } api wrong(value: Int): Product { return Product.load(value) }`,
		`model Base @noTime { key: String @id } model Product : Base @noTime { id: Int @id }`,
	} {
		input := analyzePermissionFixture(t, source)
		if len(input.Errors) == 0 {
			t.Fatal("invalid load contract accepted", source)
		}
		config := GeneratorConfig{Driver: DriverPG, IDs: completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
			"Base": {"key": 1}, "Product": {"key": 1, "name": 2, "id": 3},
		}})}
		generated, err := Generate(input, "generated", config)
		if err == nil || generated != nil || !strings.Contains(err.Error(), "successful semantic analysis") {
			t.Fatal("invalid semantic result reached generation", err)
		}
		data, err := BuildSchemaJSON(input, nil, config)
		if err == nil || data != nil || !strings.Contains(err.Error(), "successful semantic analysis") {
			t.Fatal("invalid semantic result reached SDK schema export", err)
		}
	}
}

func TestLoaderKeyMetadataFromOneDeclaration(t *testing.T) {
	fields := []*ast.FieldDecl{
		{Name: "implicit"},
		{Name: "userId", Type: &ast.TypeRef{Name: "UUID", Nullable: true}},
		{Name: "name", Type: &ast.TypeRef{Name: "String"}},
	}
	for _, c := range []struct {
		key, typ string
		optional bool
	}{
		{"userId", "UUID", true}, {"name", "String", false}, {"implicit", "Int", false}, {"unknown", "Int", false},
	} {
		if name, nullable := fkType(fields, c.key); name != c.typ || nullable != c.optional {
			t.Fatalf("key %q: got %s nullable=%t", c.key, name, nullable)
		}
	}
}

func TestLoaderInputsAcrossModelOnlyAndScopedFiles(t *testing.T) {
	local := &ast.ModelDecl{Name: "Ticket", Directives: []*ast.Directive{{Name: "soft"}}}
	file := &ast.File{Name: "models.luxo", Models: []*ast.ModelDecl{local}}
	input := &semantic.Result{Files: []*ast.File{file}}
	if calls := collectLoadCalls(input); len(calls) != 0 {
		t.Fatal("model-only file has no load sites", calls)
	}
	external := map[string]bool{"Remote": true, "Other": false}
	inputs := defaultGenerator().collectDataLoaderInputs(input, nil, external)
	if len(inputs.softModels) != 2 || !inputs.softModels["Ticket"] || !inputs.softModels["Remote"] || external["Ticket"] {
		t.Fatal("local and remote soft-delete flags were not collected independently", inputs.softModels, external)
	}
	source := analyzePermissionFixture(t, `
model Article @noTime {
 id: Int @id
 scope guarded = limit(Flag.load(42)?.value ?: 1)
}
model Flag @noTime { id: Int @id value: Int }
api deleteArticles(): Int @scope(guarded)
`)
	if len(source.Errors) > 0 {
		t.Fatal(source.Errors)
	}
	model := source.Files[0]
	apis := model.APIs
	model.APIs = nil
	if sites := indexScopeLoads(source.Files); len(sites) != 0 {
		t.Fatal("unused scope was indexed", sites)
	}
	source.Files = append(source.Files, &ast.File{Name: "api.luxo", APIs: apis})
	if calls := collectLoadCalls(source); len(calls) != 1 || calls[0].modelName != "Flag" {
		t.Fatal("missing cross-file scope loader", calls)
	}

}

func TestBodylessScopeWithoutLoadKeepsCollectionEmpty(t *testing.T) {
	input := analyzePermissionFixture(t, `
model Article @noTime {
 id: Int @id
 scope active = where(id > 0)
}
api deleteArticles(): Int @scope(active)
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	if n := testing.AllocsPerRun(20, func() {
		if calls := collectLoadCalls(input); len(calls) != 0 {
			t.Fatalf("unexpected loaders: %v", calls)
		}
	}); n != 0 {
		t.Fatalf("unused loader state allocated %.1f times", n)
	}
}

func TestRemoteLoaderDefaultsUseOwnerContract(t *testing.T) {
	g := mustNewGenerator(t, GeneratorConfig{IDs: StableIDs{ModelFields: map[string]map[string]int{
		"Child": {"id": 7, "name": 32768, "other": 2, "rating": 4, "total": 3, "private": 5, "secret": 6, "friend": 10},
	}}})
	result := &semantic.Result{Files: []*ast.File{{Extends: []*ast.ExtendDecl{
		{Name: "Parent", Fields: []*ast.FieldDecl{
			{Name: "author", Type: &ast.TypeRef{Name: "Child"}},
			{Name: "sibling", Type: &ast.TypeRef{Name: "Child"}},
			{Name: "n", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "peer", Type: &ast.TypeRef{Name: "External"}},
			{Name: "unloaded", Type: &ast.TypeRef{Name: "Empty"}},
			{Name: "added", Type: &ast.TypeRef{Name: "Other"}},
		}},
		{Name: "Missing"},
		{Name: "Child", Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "rating", Type: &ast.TypeRef{Name: "Int"}},
		}},
	}}}}
	var b strings.Builder
	if got := g.writeRemoteDefaults(&b, result); got != "schema" || b.Len() != 0 {
		t.Fatal("missing contract must use the explicit mask")
	}
	rel := wire.Field{FieldOptions: &wire.FieldOptions{Role: wire.Relation}}
	g.wirePlan = &WirePlan{Catalog: wire.Catalog{Models: map[string]*wire.Object{
		"Parent": {Service: "owners", Fields: map[string]wire.Field{
			"author": rel, "sibling": rel, "peer": rel, "unloaded": rel,
			"added": {FieldOptions: &wire.FieldOptions{Role: wire.Relation, Source: "reader"}},
		}},
		"Empty":    {Service: "owners"},
		"External": {Service: "another", Fields: map[string]wire.Field{"a": {}}},
		"Other":    {Service: "owners", Fields: map[string]wire.Field{"a": {}}},
		"Child": {Service: "owners", Fields: map[string]wire.Field{
			"id": {FieldOptions: &wire.FieldOptions{Role: wire.Key}}, "name": {},
			"other":   {FieldOptions: &wire.FieldOptions{Source: "elsewhere"}},
			"rating":  {FieldOptions: &wire.FieldOptions{Access: wire.Conditional}},
			"total":   {FieldOptions: &wire.FieldOptions{Role: wire.Computed}},
			"private": {FieldOptions: &wire.FieldOptions{Access: wire.Internal}},
			"secret":  {FieldOptions: &wire.FieldOptions{Access: wire.Hidden}},
			"friend":  rel,
		}},
	}}}
	if got := g.writeRemoteDefaults(&b, result); got != "luxoRemoteDefaults" || !strings.Contains(b.String(), `"Child": {4,7,32768,}`) || strings.Count(b.String(), ": {") != 1 {
		t.Fatalf("owner defaults = %q (%s)", b.String(), got)
	}
	child := result.Files[0].Extends[2]
	child.Fields = child.Fields[:2]
	b.Reset()
	if got := g.writeRemoteDefaults(&b, result); got != "schema" || b.Len() != 0 {
		t.Fatal("a narrow extension must not request owner-only fields")
	}
	child.Fields = child.Fields[:3]
	delete(g.ids.ModelFields["Child"], "name")
	b.Reset()
	if got := g.writeRemoteDefaults(&b, result); got != "schema" || b.Len() != 0 {
		t.Fatal("missing stable ID must preserve explicit fields")
	}
}

func TestStoredBatchProjectionBoundaries(t *testing.T) {
	const plan = "storedBatchProjectionProject"
	for _, tc := range []struct{ plan, fields, want string }{
		{"", "nil", "nil"},
		{plan, "nil", plan + ".Stored"},
		{plan, "[]*selection.Field{}", "[]*selection.Field{}"},
		{plan, "nestedSelection", plan + ".Select(nestedSelection)"},
	} {
		if got := selectStoredBatchProjection(tc.plan, tc.fields); got != tc.want {
			t.Fatalf("projection %q for %q: got %s, want %s", tc.plan, tc.fields, got, tc.want)
		}
	}
}

func TestGeneratedStoredBatchProjectionNames(t *testing.T) {
	project := analyzeEmbeddedModules(t, map[string]string{
		"owner": `
model Parent @noTime {
  id: Int @id
  profile: Profile? @by(id -> parentId)
  parent: Parent? @by(id -> id)
}
model Profile @noTime { id: Int @id parentId: Int parent: Parent? @by(parentId -> id) }
`,
		"reader": `
type storedBatchProjectionParent { flag: Boolean }
type _storedBatchProjectionProfile { flag: Boolean }
extend Parent { profile: Profile? parent: Parent? }
extend Profile { parent: Parent? }
api readParent(id: Int): Parent? { return Parent.load(id) }
fn fetchParent(__storedBatchProjectionParent: Int): Parent? { return Parent.load(__storedBatchProjectionParent) }
api readParentFromFunction(id: Int): Parent? { return fetchParent(id) }
`,
		"readerClean": `
extend Parent { profile: Profile? }
extend Profile {}
api readParentClean(id: Int): Parent? { return Parent.load(id) }
`,
	})
	dir := newGeneratedFixtureDir(t)
	modules := compileEmbeddedProjectionModules(t, project, dir, "github.com/light-speak/luxo/.tmp/"+filepath.Base(dir))
	clean := string(modules["readerClean"].Files["dataloader.gen.go"])
	if !strings.Contains(clean, "var storedBatchProjectionParent = selection.ReadProjection") {
		t.Fatal("another module's names affected the projection plan")
	}
	writeStatelessFixtureFile(t, dir, "reader/projections_test.go", []byte(storedBatchProjectionAssertions))
	command := generatedCompilationCommand(dir, []string{"./owner", "./reader", "./readerClean"}, false)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated stored projections failed: %v\n%s", err, output)
	}
}

const storedBatchProjectionAssertions = `package luxo

import (
	"testing"

	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestProjectionGraph(t *testing.T) {
	fields, err := selection.Parse("profile{parent},parent{profile,parent}")
	if err != nil {
		t.Fatal(err)
	}
	if got := selection.Format(__storedBatchProjectionParent.Select(fields)); got != "profile{parent{id}},parent{profile{id},parent{id}}" {
		t.Fatal(got)
	}
}
`

// Database-specific string storage accepts text literals, but does not
// necessarily have a pgx binary encoder for its parameter OID.
func TestBatchStringStorage(t *testing.T) {
	for _, example := range []struct{ directive, call string }{
		{"inet", "QueryLiteralBatch"},
		{"point", "QueryLiteralBatch"},
		{"vector", "QueryLiteralBatch"},
		{"varchar", "QueryStringBatch"},
	} {
		g := defaultGenerator()
		g.modelDeclarations = map[string]*ast.ModelDecl{"Host": {
			Name: "Host",
			Fields: []*ast.FieldDecl{
				{Name: "other", Directives: []*ast.Directive{{Name: "inet"}}},
				{Name: "ipValue", Directives: []*ast.Directive{{Name: example.directive}}},
			},
		}}
		var b strings.Builder
		g.writeBatchQuery(&b, "", "Host", batchReadKey{"string", g.sqlColumn("ipValue"), "keys"}, false)
		if !strings.Contains(b.String(), "app.DB."+example.call+"(") {
			t.Errorf("@%s: got %s", example.directive, b.String())
		}
	}
}

func TestBatchStorageFromSource(t *testing.T) {
	generated := generateCompilationFixture(t, `
model Peer @noTime { id: Int @id ipValue: String @inet embedding: String @vector(3) label: String }
api byIP(address: String): [Peer] { return Peer.load(ipValue: address) }
api byEmbedding(value: String): [Peer] { return Peer.load(embedding: value) }
api byLabel(text: String): [Peer] { return Peer.load(label: text) }
`, StableIDs{ModelFields: map[string]map[string]int{
		"Peer": {"id": 1, "ipValue": 2, "embedding": 3, "label": 4},
	}})
	source := string(generated.Files["dataloader.gen.go"])
	for _, want := range []string{
		`app.DB.QueryLiteralBatch(ctx, scanPeer, "\"peers\"", fields, "\"ip_value\"", keys)`,
		`app.DB.QueryLiteralBatch(ctx, scanPeer, "\"peers\"", fields, "\"embedding\"", keys)`,
		`app.DB.QueryStringBatch(ctx, scanPeer, "\"peers\"", fields, "\"label\"", keys)`,
	} {
		if !strings.Contains(source, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestBatchStorageRemoteOwner(t *testing.T) {
	project := analyzeEmbeddedModules(t, map[string]string{
		"owner": `
model Host @noTime { id: String @id @inet label: String }
`,
		"viewer": `
extend Host { label: String }
api readHost(id: String): Host? { return Host.load(id) }
`,
	})
	modules := compileEntryContracts(t, project)
	for _, fixture := range []struct{ module, file string }{{"owner", "handler.gen.go"}, {"viewer", "dataloader.gen.go"}} {
		source := string(modules[fixture.module].Files[fixture.file])
		if !strings.Contains(source, "QueryLiteralBatch(ctx, scanHost,") {
			t.Errorf("%s %s missing literal binding, %d bytes", fixture.module, fixture.file, len(source))
		}
	}
}
