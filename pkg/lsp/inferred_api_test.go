package lsp

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Inferred API Completion Tests ==========

func testModelForCompletion() *ast.ModelDecl {
	return &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "email", Type: &ast.TypeRef{Name: "String"}},
			{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}},
		},
	}
}

func TestInferredAPICompletionUnicodeFields(t *testing.T) {
	for field, suffix := range map[string]string{"école": "École", "用户": "用户", "𐐨value": "𐐀value"} {
		t.Run(field, func(t *testing.T) {
			model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{Name: field, Type: &ast.TypeRef{Name: "String"}}}}
			for _, item := range buildModelAPICompletions(model, map[string]bool{}, "get") {
				if item.Label == "getUserBy"+suffix {
					return
				}
			}
			t.Fatal("missing intact Unicode inferred field completion")
		})
	}
}

func TestInferredCompletionUsesTypedModelWidth(t *testing.T) {
	for _, sample := range []struct{ model, prefix, want string }{
		{"Key", "getkeyByI", "getKeyById"},
		{"İtem", "listitemsByI", "listİtemsById"},
		{"Key", "getKeyByI", "getKeyById"},
	} {
		t.Run(sample.prefix, func(t *testing.T) {
			model := &ast.ModelDecl{Name: sample.model, Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}}
			items := buildModelAPICompletions(model, nil, sample.prefix)
			if !slices.ContainsFunc(items, func(item CompletionItem) bool { return item.Label == sample.want }) {
				t.Fatalf("missing %s for %q: %+v", sample.want, sample.prefix, items)
			}
		})
	}
}

func TestInferredCompletionFollowsUnicodeNameSeparators(t *testing.T) {
	const model = "model Ticket @noTime { id: Int @id école: String 𐐨field: String 用户: String pageViews: Int idAnd用户: String }\n"
	for _, sample := range []struct {
		name, want, avoid string
	}{
		{"getTicketByÉc", "getTicketByÉcole", ""},
		{"getTicketBy用", "getTicketBy用户", ""},
		{"getTicketByIdAndÉc", "getTicketByIdAndÉcole", ""},
		{"getTicketByIdOr𐐀f", "getTicketByIdOr𐐀field", ""},
		{"getTicketByIdAndPageV", "getTicketByIdAndPageViews", ""},
		{"getTicketByIdAnd用", "getTicketByIdAnd用户", ""},
		{"getTicketByIdAnd", "getTicketByIdAnd用户", ""},
		{"getTicketByIdOr用", "", "getTicketByIdOr用户"},
		{"getTicketByIdOr", "getTicketByIdOrÉcole", "getTicketByIdOr用户"},
		{"listTicketsByIdOrderByÉc", "listTicketsByIdOrderByÉcoleDesc", ""},
		{"listTicketsByIdOrderBy𐐀f", "listTicketsByIdOrderBy𐐀fieldAsc", ""},
		{"listTicketsOrderBy用", "listTicketsOrderBy用户Asc", ""},
		{"getTicketByIdOrderByÉc", "", "getTicketByIdOrderByÉcoleAsc"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, model+"api "+sample.name+"|")
			items := server.getInferredAPICompletions(doc, pos, sample.name)
			offered := func(label string) bool {
				return slices.ContainsFunc(items, func(item CompletionItem) bool { return item.Label == label })
			}
			if sample.want != "" {
				if !offered(sample.want) {
					t.Errorf("missing %q", sample.want)
				}
				_, checked, _ := relationFixture(t, model+"api "+sample.want+"|")
				if len(checked.Result.Errors) != 0 {
					t.Errorf("completion %q has semantic errors: %v", sample.want, checked.Result.Errors)
				}
			}
			if sample.avoid != "" && offered(sample.avoid) {
				t.Errorf("offered invalid completion %q", sample.avoid)
			}
		})
	}
}

func TestInferredAPICompletionFieldLevel(t *testing.T) {
	m := testModelForCompletion()
	items := buildModelAPICompletions(m, map[string]bool{}, "get")
	// Should suggest getUserByName, getUserByEmail, getUserById, getUserByActive
	if len(items) == 0 {
		t.Fatal("expected field-level completions for 'get'")
	}
	found := false
	for _, item := range items {
		if item.Label == "getUserByEmail" {
			found = true
		}
	}
	if !found {
		t.Error("expected getUserByEmail in completions")
	}
}

func TestInferredAPICompletionBaseActions(t *testing.T) {
	for _, action := range []struct{ prefix, label, detail string }{
		{"li", "listUsers", "list all User (paginated)"},
		{"COUNT", "countUsers", "count all User"},
	} {
		t.Run(action.prefix, func(t *testing.T) {
			items := buildModelAPICompletions(testModelForCompletion(), nil, action.prefix)
			for _, item := range items {
				if item.Label == action.label {
					if item.Kind != 3 || item.InsertText != action.label || item.Detail != action.detail {
						t.Fatalf("invalid base completion: %+v", item)
					}
					return
				}
			}
			t.Fatalf("missing %s in %+v", action.label, items)
		})
	}
}

func TestInferredDeleteCompletionRequiresACondition(t *testing.T) {
	for _, prefix := range []string{"del", "deleteUser", "deleteUserBy"} {
		found := false
		for _, item := range buildModelAPICompletions(testModelForCompletion(), nil, prefix) {
			if item.Label == "deleteUser" || item.InsertText == "deleteUser" {
				t.Fatalf("suggested an unbounded deletion for %q: %+v", prefix, item)
			}
			found = found || item.Label == "deleteUserById"
		}
		if !found {
			t.Errorf("missing deleteUserById for %q", prefix)
		}
	}
}

func TestInferredCompletionsMatchColumnCapabilities(t *testing.T) {
	model := testModelForCompletion()
	for name, kind := range map[string]string{"content": "Bytes", "elapsed": "Duration", "meta": "JSON"} {
		model.Fields = append(model.Fields, &ast.FieldDecl{Name: name, Type: &ast.TypeRef{Name: kind}})
	}
	model.Fields = append(model.Fields, &ast.FieldDecl{Name: "labels", Type: &ast.TypeRef{Name: "String", IsList: true}})
	for _, test := range []struct {
		prefix      string
		want, avoid []string
	}{
		{"", []string{"Meta", "Content", "Elapsed"}, []string{"Labels"}},
		{"Active", []string{"True", "In", "NotIn", "Not"}, []string{"Like", "Between"}},
		{"Email", []string{"NotLike", "Not", "Between", "LessThanEqual", "GreaterThan"}, []string{"False"}},
		{"Content", []string{"Not"}, []string{"In", "NotIn", "LessThan"}},
		{"Meta", []string{"Not"}, []string{"In", "NotIn"}},
		{"Elapsed", []string{"Not"}, []string{"In", "NotIn", "GreaterThan"}},
	} {
		prefix := "deleteUserBy" + test.prefix
		items := buildModelAPICompletions(model, nil, prefix)
		offered := map[string]bool{}
		for _, item := range items {
			offered[item.Label] = true
		}
		for _, op := range test.want {
			if !offered[prefix+op] {
				t.Errorf("missing suggestion %s%s", prefix, op)
			}
		}
		for _, op := range test.avoid {
			if offered[prefix+op] {
				t.Errorf("invalid suggestion %s%s", prefix, op)
			}
		}
	}
}

func TestInferredAPICompletionAfterOr(t *testing.T) {
	m := testModelForCompletion()
	items := buildModelAPICompletions(m, map[string]bool{}, "getUserByEmailOr")
	if len(items) == 0 {
		t.Fatal("expected continuations after Or")
	}
	found := false
	for _, item := range items {
		if item.Label == "getUserByEmailOrName" {
			found = true
		}
	}
	if !found {
		labels := make([]string, len(items))
		for i, item := range items {
			labels[i] = item.Label
		}
		t.Errorf("expected getUserByEmailOrName, got: %v", labels)
	}
}

func TestInferredAPICompletionAfterAnd(t *testing.T) {
	m := testModelForCompletion()
	items := buildModelAPICompletions(m, map[string]bool{}, "getUserByNameAnd")
	if len(items) == 0 {
		t.Fatal("expected continuations after And")
	}
	found := false
	for _, item := range items {
		if item.Label == "getUserByNameAndEmail" {
			found = true
		}
	}
	if !found {
		t.Error("expected getUserByNameAndEmail")
	}
}

func TestInferredAPICompletionOperators(t *testing.T) {
	m := testModelForCompletion()
	items := buildModelAPICompletions(m, map[string]bool{}, "getUserByEmail")
	// Should suggest operators (Containing, etc.) and And/Or continuations
	hasContaining := false
	hasOr := false
	for _, item := range items {
		if strings.Contains(item.Label, "Containing") {
			hasContaining = true
		}
		if strings.Contains(item.Label, "Or") {
			hasOr = true
		}
	}
	// email is String, should have Containing
	if !hasContaining {
		t.Error("expected Containing operator for String field")
	}
	if !hasOr {
		t.Error("expected Or continuation")
	}
}

func TestInferredAPICompletionNoExplicitFields(t *testing.T) {
	// Model with no explicit fields still has implicit createdAt/updatedAt
	items := buildModelAPICompletions(&ast.ModelDecl{Name: "Empty"}, map[string]bool{}, "get")
	if len(items) == 0 {
		t.Error("expected implicit timestamp field completions")
	}
	// Should have createdAt/updatedAt suggestions
	hasCreatedAt := false
	for _, item := range items {
		if strings.Contains(item.Label, "CreatedAt") {
			hasCreatedAt = true
		}
	}
	if !hasCreatedAt {
		t.Error("expected CreatedAt in completions for model with implicit fields")
	}
}

func TestInferredAPICompletionNonMatchingPrefix(t *testing.T) {
	items := buildModelAPICompletions(&ast.ModelDecl{Name: "Empty"}, map[string]bool{}, "zzz")
	if len(items) != 0 {
		t.Errorf("expected no items for non-matching prefix, got %d", len(items))
	}
}

func TestInferredAPICompletionPrefixNoMatch(t *testing.T) {
	m := testModelForCompletion()
	items := buildModelAPICompletions(m, map[string]bool{}, "zzz")
	if len(items) != 0 {
		t.Errorf("expected no items for non-matching prefix, got %d", len(items))
	}
}

// ========== buildContinuations Tests ==========

func testFields() []fieldMeta {
	return []fieldMeta{
		{name: "email", typeName: "String"},
		{name: "name", typeName: "String"},
		{name: "age", typeName: "Int"},
	}
}

func TestBuildContinuationsAfterOr(t *testing.T) {
	// afterBy ends with "Or" → suggest next field names
	items := buildContinuations("getUserBy", "EmailOr", testFields(), nil)
	if len(items) == 0 {
		t.Fatal("expected field suggestions after Or")
	}
	found := false
	for _, item := range items {
		if item.Label == "getUserByEmailOrName" {
			found = true
		}
	}
	if !found {
		labels := make([]string, len(items))
		for i, item := range items {
			labels[i] = item.Label
		}
		t.Errorf("expected getUserByEmailOrName, got: %v", labels)
	}
}

func TestBuildContinuationsAfterOr_OnlyFieldSuggestions(t *testing.T) {
	// afterBy ends with "Or" → suggestions should only be field names, no operators
	items := buildContinuations("getUserBy", "EmailOr", testFields(), nil)
	for _, item := range items {
		if strings.Contains(item.Label, "Containing") || strings.Contains(item.Detail, "LIKE") {
			t.Errorf("unexpected operator suggestion after Or: %s", item.Label)
		}
	}
}

func TestBuildContinuationsCompleteField(t *testing.T) {
	// afterBy ends with complete field "Email" → suggest operators + And/Or continuations
	items := buildContinuations("getUserBy", "Email", testFields(), nil)
	hasContaining := false
	hasAndName := false
	for _, item := range items {
		if strings.HasSuffix(item.Label, "Containing") {
			hasContaining = true
		}
		if item.Label == "getUserByEmailAndName" {
			hasAndName = true
		}
	}
	if !hasContaining {
		t.Error("expected Containing operator for String 'email' field")
	}
	if !hasAndName {
		t.Error("expected getUserByEmailAndName continuation")
	}
}

func TestBuildContinuationsEmpty(t *testing.T) {
	// afterBy is "" → suggest all field names directly
	items := buildContinuations("getUserBy", "", testFields(), nil)
	if len(items) == 0 {
		t.Fatal("expected field suggestions for empty afterBy")
	}
	hasEmail := false
	for _, item := range items {
		if item.Label == "getUserByEmail" {
			hasEmail = true
		}
	}
	if !hasEmail {
		t.Error("expected getUserByEmail when afterBy is empty")
	}
}

func TestBuildContinuationsListOrderBy(t *testing.T) {
	// base starts with "list" → OrderBy suggestions should appear after complete field
	items := buildContinuations("listUsersBy", "Email", testFields(), nil)
	hasOrderBy := false
	for _, item := range items {
		if strings.Contains(item.Label, "OrderBy") {
			hasOrderBy = true
			break
		}
	}
	if !hasOrderBy {
		t.Error("expected OrderBy continuation for list action")
	}
}

func TestBuildContinuationsGetNoOrderBy(t *testing.T) {
	// base starts with "get" → no OrderBy suggestions
	items := buildContinuations("getUserBy", "Email", testFields(), nil)
	for _, item := range items {
		if strings.Contains(item.Label, "OrderBy") {
			t.Errorf("unexpected OrderBy for get action: %s", item.Label)
		}
	}
}

// ========== getFieldOperators Tests ==========

func TestGetFieldOperatorsString(t *testing.T) {
	f := fieldMeta{name: "email", typeName: "String"}
	ops := getFieldOperators(f)
	names := make([]string, len(ops))
	for i, op := range ops {
		names[i] = op.name
	}
	wantContains := []string{"Containing", "Like", "IgnoreCase"}
	for _, want := range wantContains {
		found := false
		for _, n := range names {
			if n == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected operator %q for String field, got: %v", want, names)
		}
	}
}

func TestGetFieldOperatorsInt(t *testing.T) {
	f := fieldMeta{name: "age", typeName: "Int"}
	ops := getFieldOperators(f)
	wantContains := []string{"GreaterThan", "Between", "In"}
	for _, want := range wantContains {
		found := false
		for _, op := range ops {
			if op.name == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected operator %q for Int field", want)
		}
	}
}

func TestGetFieldOperatorsBoolean(t *testing.T) {
	f := fieldMeta{name: "active", typeName: "Boolean"}
	ops := getFieldOperators(f)
	if len(ops) == 0 {
		t.Fatal("expected operators for Boolean field")
	}
	hasTrue := false
	hasFalse := false
	for _, op := range ops {
		if op.name == "True" {
			hasTrue = true
		}
		if op.name == "False" {
			hasFalse = true
		}
	}
	if !hasTrue || !hasFalse {
		t.Error("expected True and False operators for Boolean field")
	}
}

func TestGetFieldOperatorsDateTime(t *testing.T) {
	f := fieldMeta{name: "createdAt", typeName: "DateTime"}
	ops := getFieldOperators(f)
	wantContains := []string{"After", "Before", "Between"}
	for _, want := range wantContains {
		found := false
		for _, op := range ops {
			if op.name == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected operator %q for DateTime field", want)
		}
	}
}

func TestGetFieldOperatorsNullable(t *testing.T) {
	// nullable field → IsNull and IsNotNull should be appended
	f := fieldMeta{name: "deletedAt", typeName: "DateTime", nullable: true}
	ops := getFieldOperators(f)
	hasIsNull := false
	hasIsNotNull := false
	for _, op := range ops {
		if op.name == "IsNull" {
			hasIsNull = true
		}
		if op.name == "IsNotNull" {
			hasIsNotNull = true
		}
	}
	if !hasIsNull || !hasIsNotNull {
		t.Error("expected IsNull and IsNotNull operators for nullable field")
	}
}

func TestGetFieldOperatorsNonNullable(t *testing.T) {
	// non-nullable field → no IsNull / IsNotNull
	f := fieldMeta{name: "email", typeName: "String", nullable: false}
	ops := getFieldOperators(f)
	for _, op := range ops {
		if op.name == "IsNull" || op.name == "IsNotNull" {
			t.Errorf("unexpected null operator %q for non-nullable field", op.name)
		}
	}
}

func TestGetFieldOperatorsDefault(t *testing.T) {
	// unknown type falls into default case → In, NotIn, Not
	f := fieldMeta{name: "status", typeName: "Status"}
	ops := getFieldOperators(f)
	wantContains := []string{"In", "NotIn", "Not"}
	for _, want := range wantContains {
		found := false
		for _, op := range ops {
			if op.name == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected operator %q for enum/default field", want)
		}
	}
}

// ========== matchesPrefix Tests ==========

func TestMatchesPrefixEmpty(t *testing.T) {
	// empty prefix matches everything
	if !matchesPrefix("getUserByEmail", "") {
		t.Error("expected empty prefix to match any suggestion")
	}
}

func TestMatchesPrefixExact(t *testing.T) {
	if !matchesPrefix("getUserByEmail", "getuserbyemail") {
		t.Error("expected case-insensitive exact match")
	}
}

func TestMatchesPrefixPartial(t *testing.T) {
	if !matchesPrefix("getUserByEmail", "getuser") {
		t.Error("expected partial prefix match")
	}
}

func TestMatchesPrefixNoMatch(t *testing.T) {
	if matchesPrefix("getUserByEmail", "listuser") {
		t.Error("expected no match for non-matching prefix")
	}
}

func TestMatchesPrefixCaseInsensitive(t *testing.T) {
	if !matchesPrefix("GetUserByEmail", "getuser") {
		t.Error("expected case-insensitive prefix match")
	}
}

// ========== SQL Preview & Inferred API Hover Tests ==========

func testModelWithFields() *ast.ModelDecl {
	return &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "UUID"}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "email", Type: &ast.TypeRef{Name: "String"}},
			{Name: "age", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}},
			{Name: "score", Type: &ast.TypeRef{Name: "Float"}},
		},
	}
}

func testModelWithSoft() *ast.ModelDecl {
	m := testModelWithFields()
	m.Directives = []*ast.Directive{{Name: "soft"}}
	return m
}

func testModelMap() map[string]*ast.ModelDecl {
	return map[string]*ast.ModelDecl{"User": testModelWithFields()}
}

func TestSelectCols(t *testing.T) {
	// Normal model with scalar fields
	m := testModelWithFields()
	cols := selectCols(m)
	if cols == "" || cols == "*" {
		t.Error("expected column names for model with fields")
	}
	if !strings.Contains(cols, "name") {
		t.Error("expected 'name' in selectCols")
	}
	if !strings.Contains(cols, "email") {
		t.Error("expected 'email' in selectCols")
	}
}

func TestSelectColsEmpty(t *testing.T) {
	m := &ast.ModelDecl{Name: "Empty"}
	cols := selectCols(m)
	if cols != "*" {
		t.Errorf("expected '*' for empty model, got %q", cols)
	}
}

func TestSelectColsSkipsComputed(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "fullName", Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
		},
	}
	cols := selectCols(m)
	if strings.Contains(cols, "full_name") {
		t.Error("computed fields should be skipped")
	}
}

func TestSelectColsSkipsList(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "tags", Type: &ast.TypeRef{Name: "Tag", IsList: true}},
		},
	}
	cols := selectCols(m)
	if strings.Contains(cols, "tags") {
		t.Error("list fields should be skipped")
	}
}

func TestSelectColsMoreThan5(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "a", Type: &ast.TypeRef{Name: "String"}},
			{Name: "b", Type: &ast.TypeRef{Name: "String"}},
			{Name: "c", Type: &ast.TypeRef{Name: "String"}},
			{Name: "d", Type: &ast.TypeRef{Name: "String"}},
			{Name: "e", Type: &ast.TypeRef{Name: "String"}},
			{Name: "f", Type: &ast.TypeRef{Name: "String"}},
		},
	}
	cols := selectCols(m)
	if !strings.HasSuffix(cols, ", ...") {
		t.Errorf("expected '...' suffix for >5 cols, got %q", cols)
	}
}

func TestSelectColsSkipsNonBuiltinRelation(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "author", Type: &ast.TypeRef{Name: "User"}}, // relation, not builtin
		},
	}
	cols := selectCols(m)
	if strings.Contains(cols, "author") {
		t.Error("relation fields should be skipped")
	}
}

func TestFieldTypeStr(t *testing.T) {
	m := testModelWithFields()
	if got := fieldTypeStr(m, "email"); got != "String" {
		t.Errorf("expected String, got %q", got)
	}
	if got := fieldTypeStr(m, "age"); got != "Int" {
		t.Errorf("expected Int, got %q", got)
	}
	// Unknown field returns "String" default
	if got := fieldTypeStr(m, "unknown"); got != "String" {
		t.Errorf("expected default String, got %q", got)
	}
}

func TestFieldTypeStrNilType(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "broken", Type: nil},
		},
	}
	if got := fieldTypeStr(m, "broken"); got != "String" {
		t.Errorf("expected default String for nil type, got %q", got)
	}
}

func TestBuildSQLPreviewGet(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "email", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if result == "" {
		t.Fatal("expected non-empty SQL preview")
	}
	if !strings.Contains(result, "SELECT") {
		t.Error("expected SELECT in get preview")
	}
	if !strings.Contains(result, "LIMIT 1") {
		t.Error("expected LIMIT 1 in get preview")
	}
	if !strings.Contains(result, "email = $1") {
		t.Error("expected email = $1 in WHERE clause")
	}
}

func TestBuildSQLPreviewList(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "list",
		ModelName: "User",
		Groups:    []inferred.ClauseGroup{},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "LIMIT $N OFFSET $M") {
		t.Error("expected pagination in list preview")
	}
	if !strings.Contains(result, "COUNT(*)") {
		t.Error("expected COUNT(*) comment for pagination")
	}
}

func TestBuildSQLPreviewListWithOrderBy(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "list",
		ModelName: "User",
		OrderBy:   "createdAt",
		OrderDesc: true,
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "ORDER BY") {
		t.Error("expected ORDER BY")
	}
	if !strings.Contains(result, "DESC") {
		t.Error("expected DESC")
	}
}

func TestBuildSQLPreviewListWithOrderByAsc(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "list",
		ModelName: "User",
		OrderBy:   "name",
		OrderDesc: false,
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "ASC") {
		t.Error("expected ASC")
	}
}

func TestBuildSQLPreviewListWithTopN(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "list",
		ModelName: "User",
		TopN:      10,
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "LIMIT 10") {
		t.Error("expected LIMIT 10")
	}
}

func TestBuildSQLPreviewCount(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "count",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "active", Op: "true"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "SELECT COUNT(*)") {
		t.Error("expected COUNT(*)")
	}
	if !strings.Contains(result, "active = true") {
		t.Error("expected active = true")
	}
}

func TestBuildSQLPreviewExists(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "exists",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "email", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "SELECT EXISTS") {
		t.Error("expected EXISTS")
	}
	if !strings.Contains(result, "LIMIT 1") {
		t.Error("expected LIMIT 1 in EXISTS")
	}
}

func TestBuildSQLPreviewDeleteHard(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "delete",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "id", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "DELETE FROM") {
		t.Error("expected DELETE FROM")
	}
}

func TestBuildSQLPreviewDeleteSoft(t *testing.T) {
	softModel := testModelWithSoft()
	models := map[string]*ast.ModelDecl{"User": softModel}
	inf := &inferred.InferredAPI{
		Action:    "delete",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "id", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "UPDATE") {
		t.Error("expected UPDATE for soft delete")
	}
	if !strings.Contains(result, "SET deleted_at = NOW()") {
		t.Error("expected SET deleted_at = NOW()")
	}
}

func TestBuildSQLPreviewSoftDeletedAt(t *testing.T) {
	softModel := testModelWithSoft()
	models := map[string]*ast.ModelDecl{"User": softModel}
	inf := &inferred.InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "email", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "deleted_at IS NULL") {
		t.Error("expected deleted_at IS NULL for @soft model")
	}
}

func TestBuildSQLPreviewUnknownModel(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{Action: "get", ModelName: "Unknown"}
	result := buildSQLPreview(inf, models)
	if result != "" {
		t.Errorf("expected empty for unknown model, got %q", result)
	}
}

func TestBuildSQLPreviewParameters(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{
				{Field: "email", Op: "eq"},
				{Field: "name", Op: "containing"},
			}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "**Parameters:**") {
		t.Error("expected Parameters section")
	}
	if !strings.Contains(result, "$1") {
		t.Error("expected $1 parameter")
	}
	if !strings.Contains(result, "$2") {
		t.Error("expected $2 parameter")
	}
}

func TestBuildSQLPreviewBetweenParameter(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "list",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{
				{Field: "age", Op: "between"},
			}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "(from)") {
		t.Error("expected (from) for between parameter")
	}
	if !strings.Contains(result, "(to)") {
		t.Error("expected (to) for between parameter")
	}
}

func TestBuildSQLPreviewTrueParam(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "count",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "active", Op: "true"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	// true/false/isNull/isNotNull don't increment param index, but the section may still appear
	if !strings.Contains(result, "active = true") {
		t.Error("expected active = true in clause preview")
	}
}

func TestBuildSQLPreviewOrGroups(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "email", Op: "eq"}}},
			{Clauses: []inferred.InferClause{{Field: "name", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "OR") {
		t.Error("expected OR in WHERE clause for multiple groups")
	}
}

func TestBuildSQLPreviewPreservesAndWithinOrGroups(t *testing.T) {
	inf := &inferred.InferredAPI{
		Action: "get", ModelName: "User",
		Groups: []inferred.ClauseGroup{
			{Clauses: []inferred.InferClause{{Field: "email", Op: "eq"}, {Field: "name", Op: "eq"}}},
			{Clauses: []inferred.InferClause{{Field: "id", Op: "eq"}}},
		},
	}
	result := buildSQLPreview(inf, testModelMap())
	want := "((email = $1 AND name = $2)\n  OR (id = $3))"
	if !strings.Contains(result, want) {
		t.Fatalf("SQL preview lost grouping or parameter order: %s; want %s", result, want)
	}
}

func TestBuildSQLPreviewNoGroups(t *testing.T) {
	models := testModelMap()
	inf := &inferred.InferredAPI{
		Action:    "get",
		ModelName: "User",
		Groups:    []inferred.ClauseGroup{},
	}
	result := buildSQLPreview(inf, models)
	// No WHERE when no groups and no @soft
	if strings.Contains(result, "WHERE") {
		t.Error("expected no WHERE clause when no groups and no @soft")
	}
}

func TestBuildSQLPreviewSoftNoGroups(t *testing.T) {
	softModel := testModelWithSoft()
	models := map[string]*ast.ModelDecl{"User": softModel}
	inf := &inferred.InferredAPI{
		Action:    "list",
		ModelName: "User",
		Groups:    []inferred.ClauseGroup{},
	}
	result := buildSQLPreview(inf, models)
	if !strings.Contains(result, "WHERE deleted_at IS NULL") {
		t.Error("expected WHERE deleted_at IS NULL for @soft with no groups")
	}
}

// ========== writeClausePreview Tests ==========

func TestWriteClausePreviewAllOps(t *testing.T) {
	ops := []struct {
		op       string
		expected string
	}{
		{"eq", "= $1"},
		{"ne", "!= $1"},
		{"gt", "> $1"},
		{"gte", ">= $1"},
		{"lt", "< $1"},
		{"lte", "<= $1"},
		{"containing", "LIKE"},
		{"notContaining", "NOT LIKE '%' || $1 || '%'"},
		{"like", "LIKE $1"},
		{"notLike", "NOT LIKE $1"},
		{"startswith", "LIKE $1"},
		{"endswith", "LIKE '%'"},
		{"between", "BETWEEN $1 AND $2"},
		{"in", "IN ($1...)"},
		{"notIn", "NOT IN ($1...)"},
		{"true", "= true"},
		{"false", "= false"},
		{"isNull", "IS NULL"},
		{"isNotNull", "IS NOT NULL"},
		{"ignoreCase", "ILIKE $1"},
		{"unknownOp", "= $1"}, // default case
	}

	for _, tc := range ops {
		var b strings.Builder
		idx := 1
		writeClausePreview(&b, inferred.InferClause{Field: "email", Op: tc.op}, &idx)
		result := b.String()
		if !strings.Contains(result, tc.expected) {
			t.Errorf("op=%q: expected %q in %q", tc.op, tc.expected, result)
		}
	}
}

// ========== resolveInferredAPIHover Tests ==========

func TestInferredPatternHoverSQL(t *testing.T) {
	const model = "model User @noTime { id: Int @id email: String name: String score: Int }\n"
	for _, test := range []struct {
		name, signature string
		want            []string
	}{
		{"getUserByEmailLike", "", []string{"WHERE email LIKE $1"}},
		{"getUserByEmailNotLike", "(pattern: String): User", []string{"WHERE email NOT LIKE $1", "LIMIT 1"}},
		{"getUserByEmailNotContaining", "", []string{"WHERE email NOT LIKE '%' || $1 || '%'"}},
		{"listUsersByScoreBetweenAndEmailNotContainingOrNameLike", "(low: Int, high: Int, needle: String, pattern: String): [User]",
			[]string{"(score BETWEEN $1 AND $2 AND email NOT LIKE '%' || $3 || '%')", "OR (name LIKE $4)", "COUNT(*)"}},
		{"getUserByEmailNotLike", "(pattern: Int): User", nil},
		{"getUserByEmailNotLike", "(pattern: String?): User", nil},
		{"getUserByEmailNotLike", "(pattern: String, extra: Int): User", nil},
		{"listUsersByIdInAndEmailLike", "(ids: [Int], pattern: String): [User]", []string{"id IN ($1...)", "email LIKE $2"}},
		{"listUsersByIdInAndEmailLike", "(ids: Int, pattern: String): [User]", nil},
	} {
		t.Run(test.name+test.signature, func(t *testing.T) {
			server, doc, pos := relationFixture(t, model+"api "+test.name+"|"+test.signature)
			hover := server.resolveInferredAPIHover(doc, test.name, pos)
			if len(test.want) == 0 {
				if len(doc.Result.Errors) == 0 || hover != "" {
					t.Fatalf("invalid signature produced preview %q or no diagnostics: %v", hover, doc.Result.Errors)
				}
				return
			}
			if len(doc.Result.Errors) != 0 {
				t.Fatal(doc.Result.Errors)
			}
			for _, fragment := range test.want {
				if !strings.Contains(hover, fragment) {
					t.Errorf("missing %q in %q", fragment, hover)
				}
			}
		})
	}
}

func TestInferredHoverWaitsForSignedParameterAnalysis(t *testing.T) {
	const source = "model User @noTime { id: Int @id }\napi getUserById|(key: Int): User"
	server, doc, pos := relationFixture(t, source)
	pending := *doc
	pending.Result = nil
	if hover := server.resolveInferredAPIHover(&pending, "getUserById", pos); hover != "" {
		t.Fatalf("unverified signature showed SQL: %s", hover)
	}
	if hover := server.resolveInferredAPIHover(doc, "getUserById", pos); !strings.Contains(hover, "WHERE id = $1") {
		t.Fatalf("missing verified SQL: %s", hover)
	}
}

func TestResolveInferredAPIHoverNoFile(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{Content: "api getUserByEmail", URI: "test.luxo"}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if result != "" {
		t.Error("expected empty for nil File")
	}
}

func TestResolveInferredAPIHoverNonAPILine(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "model User { name: String }",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	result := server.resolveInferredAPIHover(doc, "User", Position{Line: 0, Character: 6})
	if result != "" {
		t.Error("expected empty for non-api line")
	}
}

func TestResolveInferredAPIHoverLineOutOfRange(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 5, Character: 5})
	if result != "" {
		t.Error("expected empty for out-of-range line")
	}
}

func TestResolveInferredAPIHoverAPIWithParams(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api getUserByEmail(email: String): User",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if result != "" {
		t.Error("expected empty for api with params")
	}
}

func TestResolveInferredAPIHoverWordMismatch(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	result := server.resolveInferredAPIHover(doc, "otherWord", Position{Line: 0, Character: 5})
	if result != "" {
		t.Error("expected empty for word mismatch")
	}
}

func TestResolveInferredAPIHoverNoModels(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if result != "" {
		t.Error("expected empty when no models")
	}
}

func TestInferredDeleteHoverOnlyShowsFilteredSQL(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{URI: "test.luxo", File: &ast.File{Models: []*ast.ModelDecl{testModelForCompletion()}}}
	doc.Content = "api deleteUser"
	if got := server.resolveInferredAPIHover(doc, "deleteUser", Position{}); strings.Contains(got, "DELETE FROM") {
		t.Fatalf("suggested SQL for an invalid declaration: %s", got)
	}
	doc.Content = "api deleteUserById"
	if got := server.resolveInferredAPIHover(doc, "deleteUserById", Position{}); !strings.Contains(got, "WHERE") {
		t.Fatalf("missing predicate preview: %s", got)
	}
}

func TestResolveInferredAPIHoverSuccess(t *testing.T) {
	server, _ := newTestServer()
	userModel := testModelWithFields()
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{Models: []*ast.ModelDecl{userModel}},
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if result == "" {
		t.Error("expected SQL preview for valid inferred API hover")
	}
	if !strings.Contains(result, "SELECT") {
		t.Error("expected SELECT in hover preview")
	}
}

func TestResolveInferredAPIHoverFromResult(t *testing.T) {
	server, _ := newTestServer()
	userModel := testModelWithFields()
	a := semantic.New()
	file := &ast.File{Models: []*ast.ModelDecl{userModel}}
	semResult := a.AnalyzeWithModules([]*ast.File{file})
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{},
		Result:  semResult,
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if result == "" {
		t.Error("expected SQL preview from Result models")
	}
}

func TestResolveInferredAPIHoverUnresolvable(t *testing.T) {
	server, _ := newTestServer()
	// Model named "Post" but API references "User"
	postModel := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "title", Type: &ast.TypeRef{Name: "String"}},
		},
	}
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{Models: []*ast.ModelDecl{postModel}},
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if result != "" {
		t.Error("expected empty for unresolvable API (no User model)")
	}
}

// ========== getInferredAPICompletions Tests ==========

func TestGetInferredAPICompletionsBasic(t *testing.T) {
	server, _ := newTestServer()
	userModel := testModelWithFields()
	doc := &Document{
		Content: "api get",
		URI:     "test.luxo",
		File:    &ast.File{Models: []*ast.ModelDecl{userModel}},
	}
	items := server.getCompletions(doc, Position{Line: 0, Character: 7})
	if len(items) == 0 {
		t.Fatal("expected completions for 'api get'")
	}
	for _, item := range items {
		if item.Label == "getUserByEmail" {
			return
		}
	}
	t.Fatal("completion dispatcher lost inferred API suggestions")
}

func TestResolveInferredAPIHoverWithTrailingComment(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api getUserByEmail // Lookup by email",
		URI:     "test.luxo",
		File:    &ast.File{Models: []*ast.ModelDecl{testModelWithFields()}},
	}
	result := server.resolveInferredAPIHover(doc, "getUserByEmail", Position{Line: 0, Character: 5})
	if !strings.Contains(result, "SELECT") {
		t.Fatalf("trailing comment suppressed SQL preview: %q", result)
	}
}

func TestGetInferredAPICompletionsNonAPILine(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "model User { name: String }",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	items := server.getInferredAPICompletions(doc, Position{Line: 0, Character: 6}, "User")
	if len(items) != 0 {
		t.Error("expected no completions for non-api line")
	}
}

func TestGetInferredAPICompletionsOutOfRange(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api get",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	items := server.getInferredAPICompletions(doc, Position{Line: 5, Character: 0}, "get")
	if items != nil {
		t.Error("expected nil for out-of-range line")
	}
}

func TestGetInferredAPICompletionsNoModels(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api get",
		URI:     "test.luxo",
		File:    &ast.File{},
	}
	items := server.getInferredAPICompletions(doc, Position{Line: 0, Character: 7}, "get")
	if items != nil {
		t.Error("expected nil when no models")
	}
}

func TestGetInferredAPICompletionsFromResult(t *testing.T) {
	server, _ := newTestServer()
	userModel := testModelWithFields()
	a := semantic.New()
	file := &ast.File{Models: []*ast.ModelDecl{userModel}}
	semResult := a.AnalyzeWithModules([]*ast.File{file})
	doc := &Document{
		Content: "api get",
		URI:     "test.luxo",
		File:    &ast.File{},
		Result:  semResult,
	}
	items := server.getInferredAPICompletions(doc, Position{Line: 0, Character: 7}, "get")
	if len(items) == 0 {
		t.Fatal("expected completions from Result models")
	}
}

func TestGetInferredAPICompletionsWithEnums(t *testing.T) {
	server, _ := newTestServer()
	doc := &Document{
		Content: "api get",
		URI:     "test.luxo",
		File: &ast.File{
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
				},
			}},
			Enums: []*ast.EnumDecl{{Name: "Role"}},
		},
	}
	items := server.getInferredAPICompletions(doc, Position{Line: 0, Character: 7}, "get")
	if len(items) == 0 {
		t.Fatal("expected completions with enum fields")
	}
	// Role field should appear since "Role" is in enumNames
	hasRole := false
	for _, item := range items {
		if strings.Contains(item.Label, "Role") {
			hasRole = true
		}
	}
	if !hasRole {
		t.Error("expected Role field in completions")
	}
}

func TestGetInferredAPICompletionsDeduplicateModels(t *testing.T) {
	server, _ := newTestServer()
	userModel := testModelWithFields()
	a := semantic.New()
	file := &ast.File{Models: []*ast.ModelDecl{userModel}}
	semResult := a.AnalyzeWithModules([]*ast.File{file})
	doc := &Document{
		Content: "api get",
		URI:     "test.luxo",
		File:    &ast.File{Models: []*ast.ModelDecl{userModel}},
		Result:  semResult,
	}
	items := server.getInferredAPICompletions(doc, Position{Line: 0, Character: 7}, "get")
	// Count items matching "getUserBy" — should not be doubled
	count := 0
	for _, item := range items {
		if item.Label == "getUserByName" {
			count++
		}
	}
	if count > 1 {
		t.Errorf("expected at most 1 getUserByName, got %d (dedup failed)", count)
	}
}

func TestInferredAPIToolsFollowAnalyzedModuleOwnership(t *testing.T) {
	const root = "/project/origin"
	source := `api get
model Here @noTime { id: Int @id }
extend Remote { id: Int }
`
	current := parseDocument(source, root+"/origin/nested/api.luxo").file
	sibling := parseDocument(`model Sibling @noTime {
  id: Int @id
  stage: LocalStage
  role: SharedRole
  secret: PrivateStage
}
enum LocalStage { Pending }`, root+"/origin/models.luxo").file
	remote := parseDocument(`model Remote @noTime { id: Int @id }
enum PrivateStage { Hidden }`, root+"/nested/models.luxo").file
	common := parseDocument(`model CommonRecord @noTime { id: Int @id stage: PrivateStage }
enum SharedRole { Member }`, root+"/common/base.luxo").file
	result := semantic.AnalyzeWithOptions([]*ast.File{current, sibling, remote, common}, semantic.Options{
		ModuleIsolation: true,
		SourceRoot:      root,
	})
	server, _ := newTestServer()
	doc := &Document{File: current, Result: result, Content: source}
	labels := labelsOf(server.getInferredAPICompletions(doc, Position{}, "get"))
	for _, label := range []string{"getHereById", "getSiblingById", "getSiblingByStage", "getSiblingByRole"} {
		if !slices.Contains(labels, label) {
			t.Errorf("missing completion %q in %v", label, labels)
		}
	}
	for _, label := range []string{"getRemoteById", "getCommonRecordById", "getSiblingBySecret"} {
		if slices.Contains(labels, label) {
			t.Errorf("suggested out-of-scope completion %q", label)
		}
	}
	commonDoc := &Document{File: common, Result: result, Content: "api get"}
	commonLabels := labelsOf(server.getInferredAPICompletions(commonDoc, Position{}, "get"))
	if !slices.Contains(commonLabels, "getCommonRecordByStage") || slices.Contains(commonLabels, "getRemoteById") {
		t.Errorf("unexpected common module completions %v", commonLabels)
	}
	for _, sample := range []struct{ name, table string }{
		{"getHereById", "heres"},
		{"getSiblingById", "siblings"},
		{"listRemotes", ""},
		{"getRemoteById", ""},
		{"deleteRemoteById", ""},
		{"getCommonRecordById", ""},
	} {
		doc.Content = "api " + sample.name
		got := server.resolveInferredAPIHover(doc, sample.name, Position{})
		if sample.table == "" && got != "" || sample.table != "" && !strings.Contains(got, "FROM "+sample.table) {
			t.Errorf("%s: unexpected SQL preview %q", sample.name, got)
		}
	}
}

func TestInferredAPIToolsKeepAnonymousFilesTogether(t *testing.T) {
	server, _ := newTestServer()
	unnamed := &ast.File{Models: []*ast.ModelDecl{testModelForCompletion()}}
	named := parseDocument(`model Remote @noTime { id: Int @id }`, "/project/origin/remote/model.luxo").file
	doc := &Document{
		File:    &ast.File{},
		Content: "api get",
		Result:  &semantic.Result{Files: []*ast.File{unnamed, named}},
	}
	labels := labelsOf(server.getInferredAPICompletions(doc, Position{}, "get"))
	if !slices.Contains(labels, "getUserById") || slices.Contains(labels, "getRemoteById") {
		t.Errorf("unexpected anonymous fixture completions %v", labels)
	}
	doc.Content = "api getRemoteById"
	if got := server.resolveInferredAPIHover(doc, "getRemoteById", Position{}); got != "" {
		t.Errorf("unexpected SQL preview from a named service: %q", got)
	}
	doc.File = nil
	doc.Content = "api get"
	if got := server.getInferredAPICompletions(doc, Position{}, "get"); len(got) != 0 {
		t.Errorf("unexpected inferred completions without a parsed document: %v", labelsOf(got))
	}
}

// ========== collectQueryableFields Tests ==========

func TestCollectQueryableFieldsWithDirectives(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{
				Name: "email",
				Type: &ast.TypeRef{Name: "String"},
				Directives: []*ast.Directive{
					{Name: "filterable"},
					{Name: "sortable"},
					{Name: "search"},
				},
			},
		},
	}
	fields := collectQueryableFields(m, map[string]bool{})
	if len(fields) == 0 {
		t.Fatal("expected fields")
	}
	var emailField fieldMeta
	for _, f := range fields {
		if f.name == "email" {
			emailField = f
			break
		}
	}
	if !emailField.filterable {
		t.Error("expected filterable")
	}
	if !emailField.sortable {
		t.Error("expected sortable")
	}
	if !emailField.searchable {
		t.Error("expected searchable")
	}
}

func TestCollectQueryableFieldsPreservesExplicitTimestamps(t *testing.T) {
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "createdAt", Type: &ast.TypeRef{Name: "DateTime"}, Directives: []*ast.Directive{{Name: "sortable"}}},
		{Name: "updatedAt", Type: &ast.TypeRef{Name: "DateTime", Nullable: true}},
	}}
	fields := collectQueryableFields(model, nil)
	if len(fields) != 2 {
		t.Fatalf("explicit timestamps were duplicated: %+v", fields)
	}
	if fields[0].name != "createdAt" || !fields[0].sortable || fields[0].nullable ||
		fields[1].name != "updatedAt" || !fields[1].nullable {
		t.Fatalf("explicit timestamp metadata changed: %+v", fields)
	}
}

func TestCollectQueryableFieldsWithEnum(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
			{Name: "profile", Type: &ast.TypeRef{Name: "Profile"}}, // not enum, not builtin → skip
		},
	}
	fields := collectQueryableFields(m, map[string]bool{"Role": true})
	hasRole := false
	hasProfile := false
	for _, f := range fields {
		if f.name == "role" {
			hasRole = true
		}
		if f.name == "profile" {
			hasProfile = true
		}
	}
	if !hasRole {
		t.Error("expected role (enum) in queryable fields")
	}
	if hasProfile {
		t.Error("expected profile (non-builtin, non-enum) to be skipped")
	}
}

func TestCollectQueryableFieldsNullable(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "User",
		Fields: []*ast.FieldDecl{
			{Name: "bio", Type: &ast.TypeRef{Name: "String", Nullable: true}},
		},
	}
	fields := collectQueryableFields(m, map[string]bool{})
	hasBio := false
	for _, f := range fields {
		if f.name == "bio" {
			hasBio = true
			if !f.nullable {
				t.Error("expected nullable=true for bio")
			}
		}
	}
	if !hasBio {
		t.Error("expected bio in fields")
	}
}

func TestCollectQueryableFieldsSkipsNilType(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "broken", Type: nil},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		},
	}
	fields := collectQueryableFields(m, map[string]bool{})
	for _, f := range fields {
		if f.name == "broken" {
			t.Error("expected nil-type field to be skipped")
		}
	}
}

func TestCollectQueryableFieldsSkipsComputed(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "M",
		Fields: []*ast.FieldDecl{
			{Name: "fullName", Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		},
	}
	fields := collectQueryableFields(m, map[string]bool{})
	for _, f := range fields {
		if f.name == "fullName" {
			t.Error("expected computed field to be skipped")
		}
	}
}

// ========== Small Utility Function Tests ==========

func TestCapitalizeEmpty(t *testing.T) {
	if got := capitalize(""); got != "" {
		t.Errorf("expected empty, got %q", got)
	}
}

func TestIsBuiltinTypeAll(t *testing.T) {
	builtins := []string{"Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes"}
	for _, b := range builtins {
		if !isBuiltinType(b) {
			t.Errorf("expected %q to be builtin", b)
		}
	}
	nonBuiltins := []string{"User", "Role", "Custom", ""}
	for _, nb := range nonBuiltins {
		if isBuiltinType(nb) {
			t.Errorf("expected %q to NOT be builtin", nb)
		}
	}
}

func TestInferredAPICompletionUsesCanonicalPlural(t *testing.T) {
	cases := []struct{ model, want string }{
		{"Category", "listCategories"},
		{"User", "listUsers"},
		{"Address", "listAddresses"},
		{"Box", "listBoxes"},
		{"Quiz", "listQuizes"},
		{"Gateway", "listGateways"},
		{"Key", "listKeys"},
	}
	server, _ := newTestServer()
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			doc := &Document{
				Content: "api " + tc.want,
				File: &ast.File{Models: []*ast.ModelDecl{{
					Name:   tc.model,
					Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}},
				}}},
			}
			for _, item := range server.getInferredAPICompletions(doc, Position{}, tc.want) {
				if item.Label == tc.want {
					return
				}
			}
			t.Fatalf("completion omitted the canonical model list %q", tc.want)
		})
	}
}

// ========== resolveHover additional branch Tests ==========

func TestResolveHoverInferredAPITakesPrecedence(t *testing.T) {
	server, _ := newTestServer()
	userModel := testModelWithFields()
	doc := &Document{
		Content: "api getUserByEmail",
		URI:     "test.luxo",
		File:    &ast.File{Models: []*ast.ModelDecl{userModel}},
		Tokens:  []token.Token{},
	}
	result := server.resolveHover(doc, "getUserByEmail", Position{Line: 0, Character: 10})
	if result == "" {
		t.Error("expected hover for inferred API")
	}
	if !strings.Contains(result, "SELECT") {
		t.Error("expected SQL preview in hover result")
	}
}

// ========== Additional buildContinuations branch Tests ==========

func TestBuildContinuationsMidTypingField(t *testing.T) {
	fields := []fieldMeta{
		{name: "email", typeName: "String"},
		{name: "name", typeName: "String"},
	}
	// User typed "Em" after "By" — should match "Email"
	items := buildContinuations("getUserBy", "Em", fields, nil)
	hasEmail := false
	for _, item := range items {
		if strings.Contains(item.Label, "Email") {
			hasEmail = true
		}
	}
	if !hasEmail {
		t.Error("expected Email suggestion while mid-typing 'Em'")
	}
}

func TestInferredCompletionRespectsPaginationParameters(t *testing.T) {
	const model = "model Ticket @noTime { id: Int @id rank: Int page: Int pageSize: Int pageViews: Int }\n"
	for _, sample := range []struct {
		declaration, want string
		avoid             []string
	}{
		{"listTicketsBy<cursor>", "listTicketsById", []string{"listTicketsByPage", "listTicketsByPageSize"}},
		{"listTicketsByPage<cursor>", "listTicketsByPageBetween", []string{"listTicketsByPageGreaterThan", "listTicketsByPageOrderByIdAsc"}},
		{"listTicketsByPageSize<cursor>", "listTicketsByPageSizeBetween", []string{"listTicketsByPageSizeLessThan"}},
		{"listTicketsByPa<cursor>", "listTicketsByPageViews", []string{"listTicketsByPage", "listTicketsByPageSize"}},
		{"listTicketsByRankOrPageSize<cursor>", "listTicketsByRankOrPageSizeBetween", []string{"listTicketsByRankOrPageSizeAndId", "listTicketsByRankOrPageSizeOrderByIdAsc"}},
		{"listTicketsByPageBetweenAnd<cursor>", "listTicketsByPageBetweenAndId", []string{"listTicketsByPageBetweenAndPageSize"}},
		{"listTicketsByPageBetweenOrId<cursor>", "listTicketsByPageBetweenOrIdOrderByPageSizeAsc", []string{"listTicketsByPageBetweenOrIdAndPage"}},
		{"listTicketsById<cursor>", "listTicketsByIdOrderByPageAsc", nil},
		{"listTicketsByIdAnd<cursor>", "listTicketsByIdAndRank", []string{"listTicketsByIdAndPage", "listTicketsByIdAndPageSize"}},
		{"listTicketsBypageAnd<cursor>", "", []string{"listTicketsBypageAndId"}},
		{"listTicketsByPa<cursor>(sheet: Int): [Ticket]", "listTicketsByPage", nil},
		{"listTicketsByPa<cursor>\n(sheet: Int): [Ticket]", "listTicketsByPage", nil},
		{"listTicketsByPa<cursor>\n(sheet: Int): [Ticket] @paginate", "listTicketsByPage", nil},
		{"listTicketsByI<cursor>(page: Int): [Ticket]", "", []string{"listTicketsById"}},
		{"listTicketsByI<cursor>\n(page: Int): [Ticket]", "", []string{"listTicketsById"}},
		{"listTicketsByI<cursor>\n(): [Ticket] @native", "", []string{"listTicketsById"}},
		{"listTicketsByI<cursor>\n(): [Ticket] { return Ticket.all() }", "", []string{"listTicketsById"}},
		{"listTicketsByI<cursor>(", "", []string{"listTicketsById"}},
		{"listTicketsByPa<cursor>(): [Ticket] @paginate", "listTicketsByPageViews", []string{"listTicketsByPage", "listTicketsByPageSize"}},
		{"listTicketsByPa<cursor>(sheet: Int): [Ticket] @paginate(defaultPageSize: 7)", "listTicketsByPage", nil},
		{"listTicketsByI<cursor>(pageSize: Int): [Ticket] @paginate", "", []string{"listTicketsById"}},
		{"countTicketsBy<cursor>", "countTicketsByPage", nil},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			server, output := newTestServer()
			const uri = "file:///inferred_page_completions.luxo"
			name, tail, _ := strings.Cut(sample.declaration, "<cursor>")
			openDoc(server, output, uri, model+"api "+name+tail)
			items := server.getCompletions(server.docs.Get(uri), Position{Line: 1, Character: len("api ") + len(name)})
			offered := make(map[string]bool, len(items))
			for _, item := range items {
				offered[item.Label] = true
			}
			if sample.want != "" && !offered[sample.want] {
				t.Errorf("missing %q", sample.want)
			}
			for _, label := range sample.avoid {
				if offered[label] {
					t.Errorf("offered invalid name %q", label)
				}
			}
		})
	}
}

func TestInferredCompletionPaginationIgnoresConstantAndRenamedParameters(t *testing.T) {
	const model = "model Ticket @noTime { id: Int @id page: Boolean pageSize: String }\n"
	for _, sample := range []struct{ name, want, avoid string }{
		{"listTicketsByPage", "listTicketsByPageTrue", "listTicketsByPageNot"},
		{"listTicketsByPageSize", "listTicketsByPageSizeStartingWith", "listTicketsByPageSizeNotLike"},
		{"listTicketsByPageTrueOrId", "listTicketsByPageTrueOrIdOrderByPageAsc", "listTicketsByPageTrueOrIdAndPageSize"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, model+"api "+sample.name+"|")
			items := server.getInferredAPICompletions(doc, pos, sample.name)
			contains := func(label string) bool {
				return slices.ContainsFunc(items, func(item CompletionItem) bool { return item.Label == label })
			}
			if !contains(sample.want) || contains(sample.avoid) {
				t.Errorf("expected %q and excluded %q, got %v", sample.want, sample.avoid, items)
			}
		})
	}
}

func TestInferredCompletionPaginationPreservesUnsplitFieldNames(t *testing.T) {
	const name = "listTicketsByPage"
	const model = "model Ticket @noTime { id: Int @id page: Int _rank: Int pageAnd_rank: Int }\n"
	server, doc, pos := relationFixture(t, model+"api "+name+"|")
	items := server.getInferredAPICompletions(doc, pos, name)
	if !slices.ContainsFunc(items, func(item CompletionItem) bool { return item.Label == "listTicketsByPageAnd_rank" }) {
		t.Fatalf("missing completion for the single column pageAnd_rank, got %v", items)
	}
}

func TestInferredCompletionForListColumnOperations(t *testing.T) {
	const model = "model Ticket @noTime { id: Int @id tags: [Int]? counts: [Int] previousTags: Int }\n"
	for _, test := range []struct {
		name         string
		want, absent []string
	}{
		{"listTicketsBy", []string{"TagsIsNull", "TagsIsNotNull"}, []string{"Tags", "Counts"}},
		{"listTicketsByTa", []string{"gsIsNull"}, []string{"gs"}},
		{"listTicketsByTags", []string{"IsNull", "IsNotNull"}, []string{"In", "AndId", "OrderByIdAsc"}},
		{"listTicketsByIdAndTags", []string{"IsNull", "IsNotNull"}, []string{"In", "OrderByIdAsc"}},
		{"listTicketsByPreviousTags", []string{"In"}, []string{"IsNull"}},
		{"listTicketsById", []string{"OrderByTagsAsc", "OrderByCountsDesc", "OrTagsIsNotNull"}, []string{"AndTags", "AndCounts"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, model+"api "+test.name+"|")
			items := server.getInferredAPICompletions(doc, pos, test.name)
			for _, suffix := range test.want {
				name := test.name + suffix
				if !slices.ContainsFunc(items, func(item CompletionItem) bool { return item.Label == name }) {
					t.Errorf("missing %q", name)
				}
				_, valid, _ := relationFixture(t, model+"api "+name+"|")
				if len(valid.Result.Errors) != 0 {
					t.Errorf("completion %q has semantic errors: %v", name, valid.Result.Errors)
				}
			}
			for _, suffix := range test.absent {
				name := test.name + suffix
				if slices.ContainsFunc(items, func(item CompletionItem) bool { return item.Label == name }) {
					t.Errorf("offered invalid completion %q", name)
				}
			}
		})
	}
}

func TestInferredHoverRespectsQueryWindow(t *testing.T) {
	const model = `model Ticket @noTime {
 id: Int @id
 page: Int
 scope later = orderBy(id.asc).offset(1)
 scope filtered = where(id > 3)
 scope popular(min: Int) = where(id > min)
}
`
	for _, sample := range []struct {
		declaration string
		want, avoid []string
	}{
		{"listTop2TicketsByIdBetweenOrderByIdDesc", []string{"BETWEEN $1 AND $2", "ORDER BY id DESC", "LIMIT 2"}, []string{"COUNT(*)", "OFFSET"}},
		{"listFirst2TicketsByPage", []string{"page = $1", "LIMIT 2"}, []string{"COUNT(*)"}},
		{"listTicketsByPage", nil, []string{"SELECT", "COUNT(*)"}},
		{"listTicketsByPage(sheet: Int): [Ticket]", []string{"page = $1", "COUNT(*)"}, nil},
		{"listTicketsById(pageSize: Int): [Ticket]", nil, []string{"SELECT"}},
		{"listTop2Tickets(): [Ticket] @paginate", nil, []string{"SELECT", "COUNT(*)"}},
		{"listTop2TicketsByIdBetweenOrderByIdDesc @scope(later)", []string{"`later` (orderBy, offset)", "Appends `id.desc`", "Fixed row limit of 2"}, []string{"```sql", "COUNT(*)"}},
		{"listTickets @scope(later)", nil, []string{"Inferred API", "filtered total"}},
		{"listTickets(): [Ticket] @paginate @scope(later)", nil, []string{"Inferred API"}},
		{"listTop2Tickets @scope(later) @scope(later)", nil, []string{"Inferred API"}},
		{"listTicketsById(a: Int, b: Int): [Ticket] @scope(filtered)", nil, []string{"Inferred API"}},
		{"listTickets @scope(popular)", nil, []string{"Inferred API"}},
		{"listTicketsByIdBetween @scope(filtered)", []string{"`filtered`", "pagination"}, []string{"```sql"}},
		{"listTicketsByPage(sheet: Int): [Ticket] @paginate @scope(filtered)", []string{"`filtered`", "pagination"}, []string{"```sql"}},
		{"listTickets @scope(missing)", nil, []string{"Inferred API"}},
		{"listTickets @scope(invalid)", nil, []string{"Inferred API"}},
		{"listTickets @scope()", nil, []string{"Inferred API"}},
		{"listTickets(): [Ticket] { return Ticket.all() }", nil, []string{"Inferred API"}},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			server, output := newTestServer()
			const uri = "file:///inferred_page_hover.luxo"
			source := model
			if strings.Contains(sample.declaration, "@scope(invalid)") {
				source = strings.Replace(model, "scope filtered", "scope invalid = offset()\n scope filtered", 1)
			}
			openDoc(server, output, uri, source+"api "+sample.declaration)
			doc := server.docs.Get(uri)
			if len(sample.want) > 0 && len(doc.Result.Errors) != 0 {
				t.Fatalf("valid declaration has semantic errors: %v", doc.Result.Errors)
			}
			name := sample.declaration
			if end := strings.IndexAny(name, "( "); end >= 0 {
				name = name[:end]
			}
			hover := server.resolveHover(doc, name, Position{Line: strings.Count(source, "\n"), Character: 5})
			for _, part := range sample.want {
				if !strings.Contains(hover, part) {
					t.Errorf("missing %q in %s", part, hover)
				}
			}
			for _, part := range sample.avoid {
				if strings.Contains(hover, part) {
					t.Errorf("unexpected %q in %s", part, hover)
				}
			}
		})
	}
}

func TestInferredScopeHoverRejectsMissingScopeBeforeAnalysis(t *testing.T) {
	const source = "model Ticket @noTime { id: Int @id }\napi listTickets| @scope("
	for _, name := range []string{"", "missing"} {
		server, doc, pos := relationFixture(t, source+name+")")
		pending := *doc
		pending.Result = nil
		if hover := server.resolveInferredAPIHover(&pending, "listTickets", pos); hover != "" {
			t.Fatalf("incomplete scope %q showed preview %q", name, hover)
		}
	}
}

func TestInferredScopeHoverKeepsValidPreviewAcrossSnapshots(t *testing.T) {
	const base = "model Ticket @noTime { id: Int @id scope filtered = where(id > 3) }\n"
	const name = "listTickets"
	server, _ := newTestServer()
	server.docs.Open("file:///origin/other.luxo", 1, "api invalid(): Unknown @native")
	doc := server.docs.Open("file:///origin/ticket.luxo", 1, base+"api "+name+" @scope(filtered)")
	pos := Position{Line: 1, Character: 5}
	if len(doc.Result.Errors) == 0 {
		t.Fatal("expected a sibling diagnostic")
	}
	if hover := server.resolveInferredAPIHover(doc, name, pos); !strings.Contains(hover, "pagination with a filtered total") {
		t.Fatalf("sibling diagnostics hid a valid preview: %s", hover)
	}
	pending := *doc
	pending.Result = nil
	if hover := server.resolveInferredAPIHover(&pending, name, pos); !strings.Contains(hover, "pagination with a filtered total") {
		t.Fatalf("missing syntax preview before semantic analysis: %s", hover)
	}
}
