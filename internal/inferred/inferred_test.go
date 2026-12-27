package inferred

import (
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/token"
)

func TestPredicateFieldRequiresCurrentRow(t *testing.T) {
	column := &ast.Ident{Name: "name"}
	member := &ast.MemberExpr{Object: &ast.Ident{Name: "row"}, Field: "name"}
	for _, tc := range []struct {
		expr           ast.Expr
		receiver, want string
	}{
		{column, "row", "name"},
		{member, "row", "name"},
		{member, "it", ""},
		{&ast.MemberExpr{Object: member, Field: "size"}, "row", ""},
		{&ast.Literal{Kind: token.String, Value: "name"}, "row", ""},
	} {
		if got := PredicateField(tc.expr, tc.receiver); got != tc.want {
			t.Errorf("%T for %q resolved %q, want %q", tc.expr, tc.receiver, got, tc.want)
		}
	}
}

func TestParseOrderExpression(t *testing.T) {
	id := func(name string) ast.Expr { return &ast.Ident{Name: name} }
	member := func(object ast.Expr, field string) ast.Expr { return &ast.MemberExpr{Object: object, Field: field} }
	for _, sample := range []struct {
		expression ast.Expr
		field      string
		desc       bool
		alternate  string
	}{
		{id("id"), "id", false, ""}, {member(id("id"), "asc"), "id", false, ""}, {member(id("id"), "desc"), "id", true, ""},
		{member(id("it"), "id"), "id", false, ""}, {member(id("it"), "asc"), "it", false, "asc"}, {member(id("it"), "desc"), "it", true, "desc"},
		{member(member(id("it"), "asc"), "desc"), "asc", true, ""}, {member(member(id("it"), "desc"), "asc"), "desc", false, ""},
		{nil, "", false, ""}, {&ast.CallExpr{Func: member(id("id"), "desc")}, "", false, ""},
		{member(id("id"), "DESC"), "", false, ""}, {member(member(id("other"), "id"), "desc"), "", false, ""},
		{&ast.MemberExpr{Object: id("it"), Field: "id", SafeCall: true}, "", false, ""},
		{member(&ast.MemberExpr{Object: id("it"), Field: "id", SafeCall: true}, "desc"), "", false, ""},
		{&ast.Literal{}, "", false, ""},
	} {
		field, descending, alternate := ParseOrderExpression(sample.expression)
		if field != sample.field || descending != sample.desc || alternate != sample.alternate {
			t.Errorf("%#v: got (%q, %v), want (%q, %v)", sample.expression, field, descending, sample.field, sample.desc)
		}
	}
}

func queryModels() map[string]*ast.ModelDecl {
	return map[string]*ast.ModelDecl{"User": {Name: "User", Fields: []*ast.FieldDecl{
		{Name: "name", Type: &ast.TypeRef{Name: "String"}},
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}},
	}}}
}

func TestModelsForAPIsOnlyBuildsRequiredIndex(t *testing.T) {
	model := queryModels()["User"]
	for _, apis := range [][]*ast.ApiDecl{
		nil,
		{{Name: "body", Body: &ast.Block{}}, {Name: "native", Directives: []*ast.Directive{{Name: "native"}}}, {Name: "stream", Directives: []*ast.Directive{{Name: "stream"}}}},
	} {
		if got := ModelsForAPIs([]*ast.File{{Models: []*ast.ModelDecl{model}, APIs: apis}}); got != nil {
			t.Fatal("constructed an unused model index")
		}
	}
	files := []*ast.File{{APIs: []*ast.ApiDecl{{Name: "getUserById"}}}, {Models: []*ast.ModelDecl{model}}}
	if got := ModelsForAPIs(files); got["User"] != model {
		t.Fatal("inferred API lost a model from another file")
	}
}

func TestParsePreservesDeclaredModelNames(t *testing.T) {
	for _, name := range []string{"User", "Status", "News", "Series", "Address", "Box", "History", "Gateway"} {
		models := map[string]*ast.ModelDecl{name: {Name: name, Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}}}
		for _, api := range []string{"get" + name + "ById", "list" + ast.PluralModelName(name)} {
			parsed := Parse(api, models)
			if parsed == nil || parsed.ModelName != name {
				t.Errorf("%s lost declared model %s: %+v", api, name, parsed)
			}
		}
	}
}

func TestParseReadsTheCompleteUnicodeModelInitial(t *testing.T) {
	for _, test := range []struct {
		name  string
		valid bool
	}{{"𐐀lbum", true}, {"École", true}, {"école", false}} {
		model := &ast.ModelDecl{Name: test.name, Fields: []*ast.FieldDecl{{Name: "id"}}}
		got := Parse("get"+test.name+"ById", map[string]*ast.ModelDecl{test.name: model})
		if (got != nil) != test.valid {
			t.Errorf("inference for %q returned %+v", test.name, got)
		}
	}
}

func TestParseDoesNotDropIncompleteQueryClauses(t *testing.T) {
	for _, name := range []string{
		"getUserBy", "listUsersOrderBy", "listUsersOrderByDesc", "listUsersByNameAnd", "listUsersByTrue",
		"listTop" + strings.Repeat("9", 30) + "Users",
	} {
		if got := Parse(name, queryModels()); got != nil {
			t.Errorf("incomplete or out-of-range query %q became %+v", name, got)
		}
	}
}

func TestCheckNameResolvesUnicodeFieldsAcrossBothModes(t *testing.T) {
	for _, test := range []struct{ upper, stored string }{
		{"Key", "key"},
		{"𐐀value", "𐐨value"},
		{"É" + strings.Repeat("x", 64), "é" + strings.Repeat("x", 64)},
	} {
		models := map[string]*ast.ModelDecl{"User": {Name: "User", Fields: []*ast.FieldDecl{{Name: test.stored}}}}
		name := "listUsersBy" + test.upper + "OrderBy" + test.upper + "Desc"
		fields := map[string]string{test.stored: test.stored}
		lookup := func(_ *ast.ModelDecl, name string) (string, bool) {
			return LookupNameField(fields, name)
		}
		if issue := CheckName(name, models, nil, lookup); issue.Kind != NameValid {
			t.Fatalf("check %q: %+v", name, issue)
		}
		if got, ok := LookupNameField(fields, test.upper+"Missing"); ok || got != "" {
			t.Fatalf("lookup accepted unrecognized field %q", got)
		}
		if got := Parse("listUsersOrderBy"+test.upper+"Missing", models); got != nil {
			t.Fatalf("parse accepted unrecognized field: %+v", got)
		}
		query := Parse(name, models)
		if query == nil || query.OrderBy != test.stored || !query.OrderDesc ||
			len(query.Groups) != 1 || len(query.Groups[0].Clauses) != 1 || query.Groups[0].Clauses[0].Field != test.stored {
			t.Fatalf("parse %q: %+v", name, query)
		}
	}
}

func TestSeparatorScansPastFieldTextAndReadsUnicode(t *testing.T) {
	for _, sample := range []struct {
		input, separator string
		want             []string
	}{
		{"OrderIdOrName", "Or", []string{"OrderId", "Name"}},
		{"NameOridOrAge", "Or", []string{"NameOrid", "Age"}},
		{"NameAnd𐐀value", "And", []string{"Name", "𐐀value"}},
		{"NameOrécoleOrAge", "Or", []string{"NameOrécole", "Age"}},
		{"NameAndÉcole", "And", []string{"Name", "École"}},
		{"NameAnd", "And", []string{"NameAnd"}},
		{"Name", "", []string{"Name"}},
	} {
		if got := SplitBySeparator(sample.input, sample.separator); !slices.Equal(got, sample.want) {
			t.Errorf("SplitBySeparator(%q, %q) = %v, want %v", sample.input, sample.separator, got, sample.want)
		}
	}
}

func TestLastNameClauseFollowsParserSeparators(t *testing.T) {
	for _, sample := range []struct{ input, prefix, clause string }{
		{"", "", ""},
		{"Email", "", "Email"},
		{"EmailOr", "", "EmailOr"},
		{"EmailOrName", "EmailOr", "Name"},
		{"EmailAndNameOrRankAnd𐐀field", "EmailAndNameOrRankAnd", "𐐀field"},
		{"EmailAndÉcoleOr用户", "EmailAnd", "ÉcoleOr用户"},
		{"EmailAnd用户", "", "EmailAnd用户"},
		{"EmailOrécole", "", "EmailOrécole"},
	} {
		if prefix, clause := LastNameClause(sample.input); prefix != sample.prefix || clause != sample.clause {
			t.Errorf("LastNameClause(%q) = (%q, %q), want (%q, %q)", sample.input, prefix, clause, sample.prefix, sample.clause)
		}
	}
}

func TestParseUnicodeCompoundGroups(t *testing.T) {
	model := &ast.ModelDecl{Name: "User"}
	for _, name := range []string{"orderId", "name", "école", "𐐨value", "nameOrécole"} {
		model.Fields = append(model.Fields, &ast.FieldDecl{Name: name, Type: &ast.TypeRef{Name: "String"}})
	}
	for api, want := range map[string][][]string{
		"getUserByOrderIdOrName":        {{"orderId"}, {"name"}},
		"getUserByNameAnd𐐀value":        {{"name", "𐐨value"}},
		"getUserByNameAndÉcoleOr𐐀value": {{"name", "école"}, {"𐐨value"}},
		"getUserByNameOrécoleOrName":    {{"nameOrécole"}, {"name"}},
	} {
		query := Parse(api, map[string]*ast.ModelDecl{"User": model})
		if query == nil || len(query.Groups) != len(want) {
			t.Fatalf("%s: %+v", api, query)
		}
		for index, group := range query.Groups {
			var fields []string
			for _, clause := range group.Clauses {
				fields = append(fields, clause.Field)
			}
			if !slices.Equal(fields, want[index]) {
				t.Errorf("%s group %d: %v, want %v", api, index, fields, want[index])
			}
		}
	}
}

func TestPaginationParameterNamesAreExact(t *testing.T) {
	for _, name := range []string{"page", "pageSize", "Page", "pageFrom", "pageSizeTo", "pages", "perPage", ""} {
		want := name == "page" || name == "pageSize"
		if IsPaginationParameter(name) != want {
			t.Errorf("pagination reservation for %q: want %t", name, want)
		}
	}
}

func TestParseAndParameters(t *testing.T) {
	models := queryModels()
	for _, test := range []struct {
		name   string
		params []string
	}{
		{"getUserByName", []string{"name"}},
		{"getUserByIdBetween", []string{"idFrom", "idTo"}},
		{"getUserByIdIn", []string{"ids"}},
		{"getUserByIdNotIn", []string{"ids"}},
		{"getUserByNameContaining", []string{"keyword"}},
		{"getUserByNameNotContaining", []string{"keyword"}},
		{"getUserByNameStartingWith", []string{"namePrefix"}},
		{"getUserByNameEndingWith", []string{"nameSuffix"}},
		{"getUserByNameIgnoreCase", []string{"name"}},
		{"getUserByNameLike", []string{"name"}},
		{"getUserByNameNotLike", []string{"name"}},
		{"getUserByActiveTrue", nil},
		{"getUserByActiveFalse", nil},
		{"getUserByNameIsNull", nil},
		{"getUserByNameIsNotNull", nil},
		{"getUserByNameAndIdOrActive", []string{"name", "id", "active"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			query := Parse(test.name, models)
			if query == nil {
				t.Fatal("valid query rejected")
			}
			var names []string
			for _, param := range Parameters(query, models["User"]) {
				names = append(names, param.Name)
				if param.Type == nil {
					t.Fatal("parameter has no type")
				}
			}
			if !slices.Equal(names, test.params) {
				t.Fatalf("params=%v want=%v", names, test.params)
			}
		})
	}
}

func TestParseInvalidNamesAndOrder(t *testing.T) {
	models := queryModels()
	for _, name := range []string{"", "get", "getuser", "customUser", "getMissing", "getUserByMissing", "listUsersOrderByMissing", "listUsersByNameOrMissing"} {
		if query := Parse(name, models); query != nil {
			t.Fatalf("accepted %q: %+v", name, query)
		}
	}
	for _, name := range []string{"listTop5UsersOrderByIdDesc", "listFirst5UsersOrderByIdAsc"} {
		query := Parse(name, models)
		if query == nil || query.TopN != 5 || query.OrderBy != "id" {
			t.Fatalf("wrong sorted limit: %+v", query)
		}
	}
	if field, desc := ParseOrderBy("Name"); field != "name" || desc {
		t.Fatal(field, desc)
	}
	for input, want := range map[string]string{"Categories": "Category", "Boxes": "Box", "Class": "Class", "Users": "User", "User": "User"} {
		if actual := Singularize(input); actual != want {
			t.Fatal(input, actual, want)
		}
	}
	if parts := SplitBySeparator("NameOrid", "Or"); !slices.Equal(parts, []string{"NameOrid"}) {
		t.Fatal(parts)
	}
	if parts := SplitBySeparator("", "Or"); len(parts) != 0 {
		t.Fatal(parts)
	}
}

func TestModelsAndFieldTypeOwnership(t *testing.T) {
	local := queryModels()["User"]
	files := []*ast.File{{Models: []*ast.ModelDecl{local}, Extends: []*ast.ExtendDecl{
		{Name: "User", Fields: []*ast.FieldDecl{{Name: "ignored"}}},
		{Name: "Remote", Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}},
	}}}
	models := Models(files)
	if models["User"] != local || models["Remote"].Fields[0].Name != "id" {
		t.Fatal(models)
	}
	if Parse("listUsersOrderByCreatedAt", models) == nil || Parse("listRemotesOrderByCreatedAt", models) != nil ||
		Parse("getRemoteByUpdatedAt", models) != nil {
		t.Fatal("only concrete models may infer undeclared timestamp columns")
	}
	if Parse("getUserOrderByCreatedAt", models) != nil {
		t.Fatal("only inferred lists use managed timestamp ordering")
	}
	copy := FieldType(local, "name")
	copy.Name = "Boolean"
	if local.Fields[0].Type.Name != "String" {
		t.Fatal("modified original field")
	}
	if fallback := FieldType(local, "missing"); fallback.Name != "String" {
		t.Fatal(fallback)
	}
}

func TestInferredManagedTimestampsPreserveDeclaredNames(t *testing.T) {
	models := queryModels()
	model := models["User"]
	model.Fields = append(model.Fields, &ast.FieldDecl{Name: "createdAtIn", Type: &ast.TypeRef{Name: "String"}})
	query := Parse("listUsersByCreatedAtIn", models)
	if query == nil || query.Groups[0].Clauses[0] != (InferClause{Field: "createdAtIn", Op: "eq"}) {
		t.Fatalf("the declared field must win over implicit CreatedAt + In: %+v", query)
	}
	for name, clause := range map[string]InferClause{
		"getUserByCreatedAt":              {Field: "createdAt", Op: "eq"},
		"getUserByUpdatedAtBefore":        {Field: "updatedAt", Op: "lt"},
		"listUsersByCreatedAtNotIn":       {Field: "createdAt", Op: "notIn"},
		"listUsersByUpdatedAtGreaterThan": {Field: "updatedAt", Op: "gt"},
	} {
		query := Parse(name, models)
		if query == nil || query.Groups[0].Clauses[0] != clause {
			t.Fatalf("%q did not resolve to %v: %+v", name, clause, query)
		}
	}
	if typ := StorageFieldType(model, "createdAt"); typ.Name != "DateTime" || typ.Nullable {
		t.Fatalf("createdAt is a non-null DateTime: %+v", typ)
	}
	model.Directives = []*ast.Directive{{Name: "noTime"}, {Name: "soft"}}
	if typ := StorageFieldType(model, "deletedAt"); typ.Name != "DateTime" || !typ.Nullable {
		t.Fatalf("deletedAt is a nullable DateTime: %+v", typ)
	}
	if typ := StorageFieldType(model, "createdAt"); typ != nil {
		t.Fatalf("unexpected createdAt storage with @noTime: %+v", typ)
	}
}

func TestContractMetadata(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User", Fields: []*ast.FieldDecl{
		{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "name", Type: &ast.TypeRef{Name: "String"}},
	}}}
	for _, test := range []struct {
		name, result string
		list, page   bool
		params       int
	}{
		{"getUserByName", "User", false, false, 1},
		{"listUsers", "User", true, true, 2},
		{"listTop5UsersByName", "User", true, false, 1},
		{"existsUserByIdIn", "Boolean", false, false, 1},
		{"countUsersByIdBetween", "Int", false, false, 2},
		{"deleteUserById", "Int", false, false, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := &ast.ApiDecl{Name: test.name}
			contract := Contract(original, models)
			if original.ReturnType != nil || len(original.Params) != 0 || len(original.Directives) != 0 {
				t.Fatal("contract inference mutated the source")
			}
			if contract.ReturnType == nil || contract.ReturnType.Name != test.result || contract.ReturnType.IsList != test.list {
				t.Fatalf("unexpected result: %+v", contract.ReturnType)
			}
			if len(contract.EffectiveParams()) != test.params || hasDirective(contract.Directives, "paginate") != test.page {
				t.Fatalf("incorrect parameters or pagination: %+v", contract)
			}
		})
	}
}

func TestExplicitReturnMustMatchInferredPayload(t *testing.T) {
	list := &InferredAPI{Action: "list", ModelName: "Ticket"}
	api := &ast.ApiDecl{Name: "listTickets"}
	if issue := list.ReturnTypeProblem(api); issue != "" {
		t.Fatal(issue)
	}
	api.ReturnType = &ast.TypeRef{Name: "Ticket", IsList: true}
	if issue := list.ReturnTypeProblem(api); issue != "" {
		t.Fatal(issue)
	}
	api.ReturnType.Nullable = true
	if issue := list.ReturnTypeProblem(api); !strings.Contains(issue, "[Ticket]") {
		t.Fatal(issue)
	}
	api.Directives = []*ast.Directive{{Name: "paginate"}}
	list.TopN = 3
	if issue := list.QueryProblem(api, nil, nil); !strings.Contains(issue, "@paginate") {
		t.Fatal(issue)
	}
}

func TestContractPreservesExplicitAndNonInferredDeclarations(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	for _, api := range []*ast.ApiDecl{
		{Name: "custom"},
		{Name: "getUser", Body: &ast.Block{}},
		{Name: "getUser", Directives: []*ast.Directive{{Name: "native"}}},
		{Name: "getUser", Directives: []*ast.Directive{{Name: "stream"}}},
	} {
		if Contract(api, models) != api {
			t.Fatalf("rewrote non-inferred declaration: %+v", api)
		}
	}
	api := &ast.ApiDecl{Name: "listUsers", ReturnType: &ast.TypeRef{Name: "User", IsList: true},
		Params:     []*ast.ParamDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}},
		Directives: []*ast.Directive{{Name: "paginate"}}}
	contract := Contract(api, models)
	if contract.ReturnType != api.ReturnType || contract.Params[0] != api.Params[0] || len(contract.Directives) != 1 {
		t.Fatal("explicit contract was replaced or pagination duplicated")
	}
}

func TestDeriveContractKeepsDerivedDeclarationsIndependent(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User"}}
	original := &ast.ApiDecl{Name: "listUsers"}
	got := *original
	if derived, model := DeriveContract(&got, models); !derived || model != nil || got.ReturnType.Name != "User" || !got.ReturnType.IsList || len(got.EffectiveParams()) != 2 {
		t.Fatalf("incorrect inferred list contract: %+v", got)
	}
	if original.ReturnType != nil || len(original.Directives) != 0 {
		t.Fatalf("source declaration changed: %+v", original)
	}
	explicit := &ast.ApiDecl{Name: "listUsers", Body: &ast.Block{}}
	if derived, model := DeriveContract(explicit, models); derived || model != nil || explicit.ReturnType != nil {
		t.Fatal("explicit declaration was inferred")
	}
}

func TestInvalidSoftDeleteTimestamp(t *testing.T) {
	for _, sample := range []struct {
		name    string
		field   *ast.FieldDecl
		invalid bool
	}{
		{"absent", &ast.FieldDecl{Name: "id"}, false},
		{"valid", &ast.FieldDecl{Name: "deletedAt", Type: &ast.TypeRef{Name: "DateTime", Nullable: true}}, false},
		{"missing type", &ast.FieldDecl{Name: "deletedAt"}, true},
		{"wrong type", &ast.FieldDecl{Name: "deletedAt", Type: &ast.TypeRef{Name: "String", Nullable: true}}, true},
		{"nonnullable", &ast.FieldDecl{Name: "deletedAt", Type: &ast.TypeRef{Name: "DateTime"}}, true},
		{"list", &ast.FieldDecl{Name: "deletedAt", Type: &ast.TypeRef{Name: "DateTime", Nullable: true, IsList: true}}, true},
		{"computed", &ast.FieldDecl{Name: "deletedAt", Type: &ast.TypeRef{Name: "DateTime", Nullable: true}, Computed: &ast.ComputedField{}}, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			model := &ast.ModelDecl{Fields: []*ast.FieldDecl{sample.field}}
			if InvalidSoftDeleteTimestamp(model) != nil {
				t.Fatal("checked a model without @soft")
			}
			model.Directives = []*ast.Directive{{Name: "soft"}}
			got := InvalidSoftDeleteTimestamp(model)
			if (got != nil) != sample.invalid || got != nil && got != sample.field {
				t.Fatalf("invalid field=%v want=%v", got, sample.invalid)
			}
		})
	}
}

func TestDeleteManyWhereContract(t *testing.T) {
	predicate := &ast.Ident{Name: "allowed"}
	predicate.SetTypeTag("Boolean")
	where := &ast.NamedArg{Name: "where", Value: predicate}
	lambda := &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: predicate}}}}
	for _, sample := range []struct {
		name      string
		arguments []*ast.NamedArg
		want      ast.Expr
	}{
		{"all-records", nil, nil}, {"predicate", []*ast.NamedArg{where}, predicate},
		{"predicate-lambda", []*ast.NamedArg{{Name: "where", Value: lambda}}, lambda},
	} {
		t.Run(sample.name, func(t *testing.T) {
			value, index, message := QueryWhere(sample.arguments)
			if value != sample.want || index != -1 || message != "" {
				t.Fatal("valid bulk delete predicate was changed", value, index, message)
			}
		})
	}
	for _, sample := range []struct {
		name      string
		arguments []*ast.NamedArg
		index     int
	}{
		{"nil-argument", []*ast.NamedArg{nil}, 0},
		{"missing-value", []*ast.NamedArg{{Name: "where"}}, 0},
		{"empty-lambda", []*ast.NamedArg{{Name: "where", Value: &ast.LambdaExpr{Body: &ast.Block{}}}}, 0},
		{"unknown-name", []*ast.NamedArg{{Name: "id", Value: predicate}}, 0},
		{"duplicate", []*ast.NamedArg{where, where}, 1},
	} {
		t.Run(sample.name, func(t *testing.T) {
			value, index, message := QueryWhere(sample.arguments)
			if value != nil || index != sample.index || message == "" {
				t.Fatal("invalid bulk delete argument lost its location or became a filter", value, index, message)
			}
		})
	}
}

func TestRequiresModelQueryReceiverScope(t *testing.T) {
	for _, method := range []string{"where", "orderBy", "limit", "offset", "groupBy", "deleteMany"} {
		if !RequiresModelQueryReceiver(method) {
			t.Fatal("query modifier escaped receiver validation", method)
		}
	}
	for _, method := range []string{"update", "delete", "save", "createToken", "verifyPassword", "trim"} {
		if RequiresModelQueryReceiver(method) {
			t.Fatal("instance or ordinary method entered the query receiver guard", method)
		}
	}
}

func TestQueryWhereTerminalContracts(t *testing.T) {
	predicate := &ast.Ident{Name: "allowed"}
	predicate.SetTypeTag("Boolean")
	for _, method := range []string{"deleteMany", "count", "exists"} {
		if !IsWhereTerminal(method) || !RequiresModelQueryReceiver(method) {
			t.Fatal("predicate terminal escaped shared classification", method)
		}
		value, index, message := QueryWhere([]*ast.NamedArg{{Name: "where", Value: predicate}})
		if value != predicate || index != -1 || message != "" {
			t.Fatal("valid predicate changed", method, value, index, message)
		}
		_, index, message = QueryWhere([]*ast.NamedArg{{Name: "id", Value: predicate}})
		if index != 0 || !strings.Contains(message, " accepts only one named where argument") {
			t.Fatal("invalid predicate lost its method or argument", method, index, message)
		}
	}
	for _, method := range []string{"where", "updateMany", "sum", "save", "", "Count"} {
		if IsWhereTerminal(method) {
			t.Fatal("unrelated call acquired optional-where terminal rules", method)
		}
	}
}

func TestMutationArgumentContract(t *testing.T) {
	text := &ast.Literal{Kind: token.String, Value: "kept"}
	integer := &ast.Literal{Kind: token.Int, Value: "1"}
	boolean := &ast.Literal{Kind: token.False, Value: "false"}
	boolean.SetTypeTag("Boolean")
	missing := &ast.Literal{Kind: token.Null, Value: "null"}
	pointer := &ast.Ident{Name: "maybe"}
	pointer.SetTypeTag("String")
	pointer.SetNullable(true)
	for _, sample := range []struct {
		name         string
		arg          *ast.NamedArg
		field        MutationField
		where, valid bool
	}{
		{"nil", nil, MutationField{}, false, false},
		{"positional", &ast.NamedArg{Value: text}, MutationField{}, false, false},
		{"missing-value", &ast.NamedArg{Name: "name"}, MutationField{}, false, false},
		{"unknown", &ast.NamedArg{Name: "name", Value: text}, MutationField{}, false, false},
		{"String", &ast.NamedArg{Name: "name", Value: text}, MutationField{TypeName: "String"}, false, true},
		{"Int", &ast.NamedArg{Name: "value", Value: integer}, MutationField{TypeName: "Int"}, false, true},
		{"Float", &ast.NamedArg{Name: "value", Value: &ast.Literal{Kind: token.Float, Value: "1.5"}}, MutationField{TypeName: "Float"}, false, true},
		{"Boolean", &ast.NamedArg{Name: "value", Value: &ast.Literal{Kind: token.True}}, MutationField{TypeName: "Boolean"}, false, true},
		{"bad-type", &ast.NamedArg{Name: "name", Value: integer}, MutationField{TypeName: "String"}, false, false},
		{"null", &ast.NamedArg{Name: "name", Value: missing}, MutationField{TypeName: "String", Nullable: true}, false, true},
		{"null-required", &ast.NamedArg{Name: "name", Value: missing}, MutationField{TypeName: "String"}, false, false},
		{"nullable", &ast.NamedArg{Name: "name", Value: pointer}, MutationField{TypeName: "String", Nullable: true}, false, true},
		{"nullable-required", &ast.NamedArg{Name: "name", Value: pointer}, MutationField{TypeName: "String"}, false, false},
		{"empty-list", &ast.NamedArg{Name: "values", Value: &ast.ListExpr{}}, MutationField{TypeName: "Int", List: true}, false, true},
		{"empty-list-scalar", &ast.NamedArg{Name: "values", Value: &ast.ListExpr{}}, MutationField{TypeName: "Int"}, false, false},
		{"computed", &ast.NamedArg{Name: "name", Value: text}, MutationField{TypeName: "String", Computed: true}, false, false},
		{"immutable", &ast.NamedArg{Name: "name", Value: text}, MutationField{TypeName: "String", Immutable: true}, false, false},
		{"relation", &ast.NamedArg{Name: "name", Value: text}, MutationField{TypeName: "String", Relation: true}, false, false},
		{"where", &ast.NamedArg{Name: "where", Value: boolean}, MutationField{}, true, true},
		{"bad-where", &ast.NamedArg{Name: "where", Value: integer}, MutationField{}, true, false},
		{"untyped-value", &ast.NamedArg{Name: "name", Value: &ast.Ident{Name: "unknown"}}, MutationField{TypeName: "String"}, false, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			where, message := MutationArgument(sample.arg, sample.field)
			if where != sample.where || (message == "") != sample.valid {
				t.Fatal("mutation metadata contract changed", where, message)
			}
		})
	}
}

func TestMutationSetterAcceptsStoredFieldNamedWhere(t *testing.T) {
	argument := &ast.NamedArg{Name: "where", Value: &ast.Literal{Kind: token.String, Value: "stored"}}
	if message := MutationSetter(argument, MutationField{TypeName: "String"}); message != "" {
		t.Fatalf("stored where field rejected: %s", message)
	}
	if message := MutationSetter(argument, MutationField{TypeName: "Boolean"}); message != " setter value does not match the field type" {
		t.Fatalf("stored where field lost its type check: %s", message)
	}
}

func TestInspectNameVisitsCanonicalPredicatesWithoutBuildingGroups(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User", Fields: []*ast.FieldDecl{
		{Name: "score", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "scoreIn", Type: &ast.TypeRef{Name: "Boolean"}},
	}}}
	var got []InferClause
	var multiple []bool
	visit := func(model *ast.ModelDecl, clause InferClause, multiplePredicates bool) {
		if model != models["User"] {
			t.Fatalf("wrong owner: %v", model)
		}
		got = append(got, clause)
		multiple = append(multiple, multiplePredicates)
	}
	issue := InspectName("listUsersByScoreInOrCreatedAtAfterOrderByScore", models, nil, nil, visit)
	if issue.Kind != NameValid || !slices.Equal(got, []InferClause{{"score", "order"}, {"score", "in"}, {"createdAt", "gt"}}) ||
		!slices.Equal(multiple, []bool{false, true, true}) {
		t.Fatalf("inspection = %v, %v, %v", issue, got, multiple)
	}
	got, multiple = nil, nil
	issue = InspectName("listUsersByScoreBetweenOrderByScore", models, nil, nil, visit)
	if issue.Kind != NameValid || !slices.Equal(got, []InferClause{{"score", "order"}, {"score", "between"}}) ||
		!slices.Equal(multiple, []bool{false, false}) {
		t.Fatalf("single predicate inspection = %v, %v, %v", issue, got, multiple)
	}
	if issue := CheckName("deleteUserByScoreOrderByScore", models, nil, nil); issue.Kind != NameInvalidOrder {
		t.Fatalf("ignored ordering on mutation: %v", issue)
	}
}

func TestInferredParameterNameKeepsPatternSuffix(t *testing.T) {
	clause := InferClause{Field: "title", Op: "endswith"}
	first, second := ParameterNames(clause)
	if !first.Equal(ParameterName{Base: "titleSuffix"}) || second.Base != "" || ParamName(clause) != "titleSuffix" {
		t.Fatalf("unexpected parameter names %q and %q", first, second)
	}
}

func TestInferredParameterNamesCompareCompleteSpelling(t *testing.T) {
	plain := ParameterName{Base: "valueFrom"}
	for _, sample := range []struct {
		name ParameterName
		same bool
	}{
		{ParameterName{Base: "valueFrom"}, true},
		{ParameterName{Base: "valueNext"}, false},
		{ParameterName{Base: "value", Suffix: "From"}, true},
		{ParameterName{Base: "valueF", Suffix: "rom"}, true},
		{ParameterName{Base: "value", Suffix: "To"}, false},
		{ParameterName{Base: "value", Suffix: "Next"}, false},
		{ParameterName{Base: "v", Suffix: "alueMore"}, false},
	} {
		if got := plain.Equal(sample.name); got != sample.same || sample.name.Equal(plain) != sample.same {
			t.Fatalf("equality between %q and %q = %t, want %t", plain, sample.name, got, sample.same)
		}
	}
}

func TestCheckNameValidationKeepsOperatorLookupPrecedence(t *testing.T) {
	models := map[string]*ast.ModelDecl{"User": {Name: "User", Fields: []*ast.FieldDecl{
		{Name: "score", Type: &ast.TypeRef{Name: "Int"}},
		{Name: "scoreIn", Type: &ast.TypeRef{Name: "Boolean"}},
	}}}
	calls := 0
	lookup := func(model *ast.ModelDecl, name string) (string, bool) {
		calls++
		if name != "Score" {
			t.Fatalf("validation did not preserve operator lookup precedence: %q", name)
		}
		return MatchNameField(model, name)
	}
	if issue := CheckName("listUsersByScoreIn", models, nil, lookup); issue.Kind != NameValid || calls != 1 {
		t.Fatalf("operator validation = %+v, %d lookups", issue, calls)
	}
}

func TestCheckNameValidationKeepsCompiledOperatorPrecedence(t *testing.T) {
	for _, test := range []struct {
		clause, field, op, fieldType string
		parameters                   int
		list                         bool
	}{
		{"ScoreIn", "score", "in", "Int", 1, true},
		{"ScoreBetween", "score", "between", "Int", 2, false},
		{"ActiveTrue", "active", "true", "Boolean", 0, false},
	} {
		t.Run(test.clause, func(t *testing.T) {
			models := queryModels()
			models["User"].Fields = append(models["User"].Fields,
				&ast.FieldDecl{Name: "score", Type: &ast.TypeRef{Name: "Int"}},
				&ast.FieldDecl{Name: "scoreIn", Type: &ast.TypeRef{Name: "Boolean"}},
				&ast.FieldDecl{Name: "scoreBetween", Type: &ast.TypeRef{Name: "String"}},
				&ast.FieldDecl{Name: "activeTrue", Type: &ast.TypeRef{Name: "Int"}},
			)
			name := "listUsersBy" + test.clause
			if issue := CheckName(name, models, nil, nil); issue.Kind != NameValid {
				t.Fatal(issue)
			}
			query := Parse(name, models)
			if query == nil || len(query.Groups) != 1 || len(query.Groups[0].Clauses) != 1 {
				t.Fatalf("compiled query = %+v", query)
			}
			clause := query.Groups[0].Clauses[0]
			if clause.Field != test.field || clause.Op != test.op {
				t.Fatalf("operator precedence changed: %+v", clause)
			}
			api := &ast.ApiDecl{Name: name}
			contract := Contract(api, models)
			if len(contract.Params) != test.parameters || len(api.Params) != 0 {
				t.Fatalf("compiled parameters = %+v; source mutated = %+v", contract.Params, api.Params)
			}
			for _, param := range contract.Params {
				if param.Type.Name != test.fieldType || param.Type.IsList != test.list {
					t.Fatalf("compiled parameter type = %+v", param.Type)
				}
			}
		})
	}
}

func TestOperatorBucketsOnlyVisitMatchingFinalByte(t *testing.T) {
	visited := make(map[string]bool)
	for last := byte('a'); last <= 'z'; last++ {
		for _, op := range operatorSuffixesForName(string([]byte{'X', last})) {
			if op.suffix[len(op.suffix)-1] != last || visited[op.suffix] {
				t.Fatalf("bucket %q contained a wrong or duplicate suffix %q", last, op.suffix)
			}
			visited[op.suffix] = true
		}
	}
	if len(visited) != 22 || len(operatorSuffixes) != 22 {
		t.Fatalf("bucket inventory = %d, table = %d; want22", len(visited), len(operatorSuffixes))
	}
	for _, name := range []string{"", "ScoreIN", "Scoreé", "Score\xff", "Score0"} {
		if got := operatorSuffixesForName(name); len(got) != 0 {
			t.Fatalf("unexpected suffix bucket for %q: %v", name, got)
		}
	}
}

func TestOperatorBucketsKeepOriginalOverlappingPrecedence(t *testing.T) {
	original := []string{"GreaterThanEqual", "LessThanEqual", "GreaterThan", "LessThan", "After", "Before", "NotContaining", "StartingWith", "EndingWith", "Containing", "IgnoreCase", "IsNotNull", "IsNull", "NotNull", "Between", "NotIn", "In", "NotLike", "Like", "Not", "True", "False"}
	ops := make(map[string]string)
	for _, op := range operatorSuffixes {
		ops[op.suffix] = op.op
	}
	for _, suffix := range original {
		t.Run(suffix, func(t *testing.T) {
			clauseName := "Score" + suffix
			model := &ast.ModelDecl{Name: "User"}
			wantField, wantOp := "", ""
			for _, candidate := range original {
				if strings.HasSuffix(clauseName, candidate) {
					field := str.LowerFirst(strings.TrimSuffix(clauseName, candidate))
					model.Fields = append(model.Fields, &ast.FieldDecl{Name: field, Type: &ast.TypeRef{Name: "Int"}})
					if wantField == "" {
						wantField, wantOp = field, ops[candidate]
					}
				}
			}
			model.Fields = append(model.Fields, &ast.FieldDecl{Name: str.LowerFirst(clauseName), Type: &ast.TypeRef{Name: "Boolean"}})
			models := map[string]*ast.ModelDecl{"User": model}
			name := "listUsersBy" + clauseName
			if issue := CheckName(name, models, nil, nil); issue.Kind != NameValid {
				t.Fatal(issue)
			}
			query := Parse(name, models)
			if query == nil || len(query.Groups) != 1 || len(query.Groups[0].Clauses) != 1 {
				t.Fatalf("query = %+v", query)
			}
			if got := query.Groups[0].Clauses[0]; got.Field != wantField || got.Op != wantOp {
				t.Fatalf("overlapping suffix precedence = %+v, want %s/%s", got, wantField, wantOp)
			}
		})
	}
}

func TestOperatorBucketsHaveCompactStaticStorage(t *testing.T) {
	data, index := unsafe.Sizeof(operatorSuffixes), unsafe.Sizeof(operatorSuffixBuckets)
	if data != 22*2*unsafe.Sizeof("") || index != 26*2 {
		t.Fatalf("operator static table = %d + %d bytes", data, index)
	}
	t.Logf("operator static table: entries=%d index=%d total=%d bytes", data, index, data+index)
}

func TestFoldNameFieldInitialKeepsUnicodeAndEmptySemantics(t *testing.T) {
	names := []string{"", "ASCII", "already", "0value", "\x00tail", "Key", "𐐀value", "É" + strings.Repeat("x", 65), "\xc3tail", "\xfftail"}
	for initial := range 256 {
		names = append(names, string([]byte{byte(initial)})+"Tail")
	}
	for _, name := range names {
		var got, want [64]byte
		written, tail := foldNameFieldInitial(got[:], name)
		initial, size := utf8.DecodeRuneInString(name)
		expectedWritten, expectedTail := 0, ""
		if size != 0 {
			expectedWritten = utf8.EncodeRune(want[:], unicode.ToLower(initial))
			expectedTail = name[size:]
		}
		if written != expectedWritten || tail != expectedTail || string(got[:written]) != string(want[:expectedWritten]) {
			t.Fatalf("fold %q = (%x,%q), want (%x,%q)", name, got[:written], tail, want[:expectedWritten], expectedTail)
		}
	}
}

func TestUsesInferredPagination(t *testing.T) {
	for _, sample := range []struct {
		name string
		want bool
	}{
		{"listRecords", true},
		{"listRecordsByTitle", true},
		{"listTop3Records", false},
		{"listFirst2Records", false},
		{"countRecords", false},
	} {
		if got := UsesInferredPagination(sample.name); got != sample.want {
			t.Errorf("%s inferred pagination = %t, want %t", sample.name, got, sample.want)
		}
	}
}
