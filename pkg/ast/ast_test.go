package ast

import (
	"testing"
	"unsafe"

	"github.com/light-speak/luxo/pkg/token"
)

func TestParameterBindingTypePreservesSignature(t *testing.T) {
	element := &TypeRef{Name: "Int"}
	param := &ParamDecl{Type: element}
	if param.BindingType() != element {
		t.Fatal("non-variadic binding must reuse the signature")
	}
	param.Spread = true
	if local := param.BindingType(); local.Name != "Int" || !local.IsList || element.IsList {
		t.Fatalf("binding=%+v signature=%+v", local, element)
	}
	param.Type = nil
	if param.BindingType() != nil {
		t.Fatal("incomplete variadic lost its missing type")
	}
}

func TestNarrowingMetadataDoesNotGrowTypeTags(t *testing.T) {
	type previousTags struct {
		TypeTag      string
		NullableTag  bool
		ListTypeTag  bool
		ModelTypeTag bool
	}
	if got, previous := unsafe.Sizeof(TypeTagged{}), unsafe.Sizeof(previousTags{}); got != previous {
		t.Fatalf("type tag size grew: %d -> %d", previous, got)
	}
}

func TestExprGetPos(t *testing.T) {
	pos := token.Position{File: "test.luxo", Line: 10, Col: 5, Offset: 100}

	exprs := []Expr{
		&Literal{Pos: pos},
		&Ident{Pos: pos},
		&MemberExpr{Pos: pos},
		&CallExpr{Pos: pos},
		&BinaryExpr{Pos: pos},
		&UnaryExpr{Pos: pos},
		&ElvisExpr{Pos: pos},
		&WhenExpr{Pos: pos},
		&LambdaExpr{Pos: pos},
		&ListExpr{Pos: pos},
		&ObjectExpr{Pos: pos},
		&TemplateString{Pos: pos},
		&RangeExpr{Pos: pos},
		&TransactionExpr{Pos: pos},
		&YieldExpr{Pos: pos},
		&AsyncExpr{Pos: pos},
		&AwaitExpr{Pos: pos},
		&ForStmt{Pos: pos},
	}

	for _, e := range exprs {
		got := e.GetPos()
		if got != pos {
			t.Errorf("%T.GetPos() = %v, want %v", e, got, pos)
		}
	}
}

func TestStmtGetPos(t *testing.T) {
	pos := token.Position{File: "test.luxo", Line: 3, Col: 1, Offset: 20}

	stmts := []Stmt{
		&ValStmt{Pos: pos},
		&IfStmt{Pos: pos},
		&ForStmt{Pos: pos},
		&ReturnStmt{Pos: pos},
		&ThrowStmt{Pos: pos},
		&EmitStmt{Pos: pos},
		&ExprStmt{Pos: pos},
		&AssignStmt{Pos: pos},
		&BreakStmt{Pos: pos},
		&ContinueStmt{Pos: pos},
		&OnDecl{Pos: pos},
	}

	for _, s := range stmts {
		got := s.GetPos()
		if got != pos {
			t.Errorf("%T.GetPos() = %v, want %v", s, got, pos)
		}
	}
}

func TestExprNodeInterface(t *testing.T) {
	// Verify all Expr types implement the interface marker method.
	exprs := []Expr{
		&Literal{}, &Ident{}, &MemberExpr{}, &CallExpr{},
		&BinaryExpr{}, &UnaryExpr{}, &ElvisExpr{}, &WhenExpr{},
		&LambdaExpr{}, &ListExpr{}, &ObjectExpr{}, &TemplateString{},
		&RangeExpr{}, &TransactionExpr{},
		&YieldExpr{}, &AsyncExpr{}, &AwaitExpr{}, &ForStmt{},
	}
	for _, e := range exprs {
		e.exprNode() // just ensure it compiles and doesn't panic
	}
}

func TestStmtNodeInterface(t *testing.T) {
	stmts := []Stmt{
		&ValStmt{}, &IfStmt{}, &ForStmt{},
		&ReturnStmt{}, &ThrowStmt{}, &EmitStmt{}, &ExprStmt{},
		&AssignStmt{}, &BreakStmt{}, &OnDecl{},
	}
	for _, s := range stmts {
		s.stmtNode()
	}
}

func TestEffectiveAPIParamsInjectsPaginationDefaults(t *testing.T) {
	api := &ApiDecl{
		Params: []*ParamDecl{{Name: "status", Type: &TypeRef{Name: "String", Nullable: true}}},
		Directives: []*Directive{{Name: "paginate", Args: []*NamedArg{{
			Name:  "defaultPageSize",
			Value: &Literal{Kind: token.Int, Value: "50"},
		}}}},
	}

	params := api.EffectiveParams()
	if len(params) != 3 || params[0].Name != "status" || params[1].Name != "page" || params[2].Name != "pageSize" {
		t.Fatalf("effective params = %+v", params)
	}
	if len(api.Params) != 1 {
		t.Fatalf("EffectiveParams mutated source params: %+v", api.Params)
	}
	if got := params[1].Default.(*Literal).Value; got != "1" {
		t.Fatalf("page default = %s, want 1", got)
	}
	if got := params[2].Default.(*Literal).Value; got != "50" {
		t.Fatalf("pageSize default = %s, want 50", got)
	}
	if got := api.DefaultPageSize(); got != 50 {
		t.Fatalf("DefaultPageSize() = %d, want 50", got)
	}
}

func TestEffectiveAPIParamsDoesNotInjectWithoutPaginate(t *testing.T) {
	api := &ApiDecl{Params: []*ParamDecl{{Name: "page", Type: &TypeRef{Name: "String"}}}}
	params := api.EffectiveParams()
	if len(params) != 1 || params[0] != api.Params[0] {
		t.Fatalf("effective params = %+v", params)
	}
	if got := api.DefaultPageSize(); got != 20 {
		t.Fatalf("DefaultPageSize() = %d, want 20", got)
	}
}

func TestPaginationHelpersHandleDefensiveInputs(t *testing.T) {
	var missing *ApiDecl
	if missing.EffectiveParams() != nil || missing.DefaultPageSize() != DefaultPaginationPageSize {
		t.Fatal("nil API should use empty params and the protocol default")
	}

	tests := []struct {
		name string
		arg  Expr
	}{
		{"non-literal", &Ident{Name: "size"}},
		{"wrong literal type", &Literal{Kind: token.String, Value: "50"}},
		{"non-positive", &Literal{Kind: token.Int, Value: "0"}},
		{"overflow", &Literal{Kind: token.Int, Value: "999999999999999999999999999999"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &ApiDecl{Directives: []*Directive{{Name: "paginate", Args: []*NamedArg{{Value: tt.arg}}}}}
			if got := api.DefaultPageSize(); got != DefaultPaginationPageSize {
				t.Fatalf("DefaultPageSize() = %d, want %d", got, DefaultPaginationPageSize)
			}
		})
	}

	page := paginationParam("page", "3")
	pageSize := paginationParam("pageSize", "9")
	api := &ApiDecl{
		Params:     []*ParamDecl{page, pageSize},
		Directives: []*Directive{{Name: "paginate"}},
	}
	params := api.EffectiveParams()
	if len(params) != 2 || params[0] != page || params[1] != pageSize {
		t.Fatalf("explicit pagination params were replaced: %+v", params)
	}
}

func TestVisitorWalkExprIncludesNestedStatements(t *testing.T) {
	var statements, expressions int
	visitor := Visitor{Stmt: func(Stmt) { statements++ }, Expr: func(Expr) { expressions++ }}
	visitor.WalkExpr(&LambdaExpr{Body: &Block{Stmts: []Stmt{&ValStmt{Name: "n", Value: &Ident{Name: "arg"}}}}})
	if statements != 1 || expressions != 2 {
		t.Fatalf("walked %d statements and %d expressions", statements, expressions)
	}
}

func TestWalkYieldsExcludesNestedForExpressions(t *testing.T) {
	outer := &YieldExpr{Value: &Ident{Name: "outer"}}
	inner := &YieldExpr{Value: &Ident{Name: "inner"}}
	loop := &ForStmt{Body: &Block{Stmts: []Stmt{&ExprStmt{Expr: inner}}}}
	root := &Block{Stmts: []Stmt{
		&ValStmt{Name: "inner", Value: loop},
		&ForStmt{Body: &Block{Stmts: []Stmt{&ExprStmt{Expr: outer}}}},
	}}
	var seen []*YieldExpr
	visit := func(value *YieldExpr) { seen = append(seen, value) }
	WalkYields(root, visit)
	if len(seen) != 1 || seen[0] != outer {
		t.Fatalf("owned yields = %v, want only outer yield", seen)
	}
	WalkExpressionYields(loop, visit)
	if len(seen) != 1 {
		t.Fatal("nested expression yield escaped its scope")
	}
	WalkExpressionYields(outer, visit)
	if len(seen) != 2 || seen[1] != outer {
		t.Fatal("direct yield was skipped")
	}
}

func TestWalkExprsTraversesAllNestedExpressionBlocks(t *testing.T) {
	blockWith := func(name string) *Block {
		return &Block{Stmts: []Stmt{&ExprStmt{Expr: &Ident{Name: name}}}}
	}
	root := &Block{Stmts: []Stmt{
		&ExprStmt{Expr: &RangeExpr{Start: &Ident{Name: "rangeStart"}, End: &Ident{Name: "rangeEnd"}}},
		&ExprStmt{Expr: &TransactionExpr{Body: blockWith("transaction")}},
		&ExprStmt{Expr: &YieldExpr{Value: &Ident{Name: "yield"}}},
		&ExprStmt{Expr: &AsyncExpr{Body: blockWith("async")}},
		&ExprStmt{Expr: &AwaitExpr{Body: blockWith("await")}},
		&ExprStmt{Expr: &ForStmt{
			Collection: &Ident{Name: "collection"},
			Body:       blockWith("forBody"),
		}},
	}}
	seen := make(map[string]bool)
	WalkExprs(root, func(expr Expr) {
		if ident, ok := expr.(*Ident); ok {
			seen[ident.Name] = true
		}
	})
	for _, name := range []string{"rangeStart", "rangeEnd", "transaction", "yield", "async", "await", "collection", "forBody"} {
		if !seen[name] {
			t.Errorf("WalkExprs did not visit %q", name)
		}
	}
}

func TestStructFieldAccessDecls(t *testing.T) {
	m := &ModelDecl{Name: "User", Parents: []string{"Base"}}
	if m.Name != "User" || len(m.Parents) != 1 {
		t.Error("ModelDecl fields not accessible")
	}

	f := &FieldDecl{Name: "email", Doc: "email field"}
	if f.Name != "email" || f.Doc != "email field" {
		t.Error("FieldDecl fields not accessible")
	}

	tr := &TypeRef{Name: "String", Nullable: true, IsList: false}
	if !tr.Nullable || tr.IsList {
		t.Error("TypeRef fields not accessible")
	}

	file := &File{Name: "test.luxo"}
	if file.Name != "test.luxo" {
		t.Error("File.Name not accessible")
	}

	d := &Directive{Name: "cache", Args: []*NamedArg{{Name: "ttl", Value: &Literal{Value: "60"}}}}
	if d.Name != "cache" || len(d.Args) != 1 {
		t.Error("Directive fields not accessible")
	}
}

func TestCRUDModelNames(t *testing.T) {
	if IsCRUDOperation("delet") {
		t.Fatal("unknown operation was accepted")
	}
	for name, plural := range map[string]string{
		"User": "Users", "Address": "Addresses", "Box": "Boxes", "Quiz": "Quizes",
		"TimeEntry": "TimeEntries", "Gateway": "Gateways", "Key": "Keys", "y": "ys",
	} {
		if got := PluralModelName(name); got != plural {
			t.Errorf("PluralModelName(%q) = %q, want %q", name, got, plural)
		}
		model := &ModelDecl{Name: name, Directives: []*Directive{{Name: "crud"}}}
		for operation, want := range map[string]string{
			"get": "get" + name, "list": "list" + plural, "create": "create" + name,
			"update": "update" + name, "delete": "delete" + name, "deleteMany": "delete" + plural,
		} {
			if !IsCRUDOperation(operation) {
				t.Fatalf("missing operation %q", operation)
			}
			if got := CRUDAPIName(name, operation); got != want {
				t.Errorf("CRUDAPIName(%q, %q) = %q, want %q", name, operation, got, want)
			}
			if got := model.CRUDOperationForAPI(want); got != operation {
				t.Errorf("CRUDOperationForAPI(%q) = %q, want %q", want, got, operation)
			}
			if got := model.CRUDOperationForAPI(want + "ById"); got != "" {
				t.Errorf("custom route %q resolved to %q", want+"ById", got)
			}
		}
	}
}

func TestModelCRUDOperations(t *testing.T) {
	list := func(names ...string) *ListExpr {
		items := make([]Expr, 0, len(names))
		for _, name := range names {
			items = append(items, &Ident{Name: name})
		}
		return &ListExpr{Items: items}
	}
	crud := func(args ...*NamedArg) *ModelDecl {
		return &ModelDecl{Directives: []*Directive{{Name: "crud", Args: args}}}
	}
	mixedList := &ListExpr{Items: []Expr{&Literal{}, &Ident{Name: "get"}}}
	tests := []struct {
		name       string
		model      *ModelDecl
		operations []string
	}{
		{name: "nil model"},
		{name: "without crud", model: &ModelDecl{}},
		{name: "all", model: crud(), operations: []string{"get", "list", "create", "update", "delete", "deleteMany"}},
		{name: "only", model: crud(&NamedArg{Name: "only", Value: list("get", "list")}), operations: []string{"get", "list"}},
		{name: "except", model: crud(&NamedArg{Name: "except", Value: list("update", "delete")}), operations: []string{"get", "list", "create", "deleteMany"}},
		{name: "invalid only value", model: crud(&NamedArg{Name: "only", Value: &Ident{Name: "get"}})},
		{name: "unknown argument", model: crud(&NamedArg{Name: "other"}), operations: []string{"get", "list", "create", "update", "delete", "deleteMany"}},
		{name: "skip non-ident", model: crud(&NamedArg{Name: "only", Value: mixedList}), operations: []string{"get"}},
		{name: "skip other directive", model: &ModelDecl{Directives: []*Directive{{Name: "auth"}, {Name: "crud"}}}, operations: []string{"get", "list", "create", "update", "delete", "deleteMany"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.model.CRUDOperations()
			if len(got) != len(tt.operations) {
				t.Fatalf("CRUDOperations() = %v, want %v", got, tt.operations)
			}
			for i := range got {
				if got[i] != tt.operations[i] {
					t.Fatalf("CRUDOperations() = %v, want %v", got, tt.operations)
				}
			}
		})
	}
}

func TestCRUDOperationLookupRespectsExclusions(t *testing.T) {
	model := &ModelDecl{Name: "History", Directives: []*Directive{
		{Name: "crud", Args: []*NamedArg{{Name: "except", Value: &ListExpr{Items: []Expr{&Ident{Name: "delete"}}}}}},
	}}
	for route, want := range map[string]string{
		"deleteHistory": "", "deleteHistories": "deleteMany", "deleteHistorys": "", "deleteOther": "",
	} {
		if got := model.CRUDOperationForAPI(route); got != want {
			t.Errorf("CRUDOperationForAPI(%q) = %q, want %q", route, got, want)
		}
	}
}

func TestStructFieldAccessNodes(t *testing.T) {
	wb := &WhenBranch{IsType: "User", Body: &Ident{Name: "x"}}
	if wb.IsType != "User" {
		t.Error("WhenBranch fields not accessible")
	}

	sv := &SealedVariant{Name: "Success"}
	if sv.Name != "Success" {
		t.Error("SealedVariant fields not accessible")
	}

	cf := &ComputedField{}
	if cf.Body != nil {
		t.Error("ComputedField.Body should be nil")
	}

	pd := &ParamDecl{Name: "id"}
	if pd.Name != "id" {
		t.Error("ParamDecl fields not accessible")
	}

	ev := &EventDecl{Name: "UserCreated", Pos: token.Position{Line: 1, Col: 1}}
	if ev.Name != "UserCreated" || ev.GetPos().Line != 1 {
		t.Error("EventDecl fields not accessible")
	}

	on := &OnDecl{EventName: "UserCreated", Native: true, Pos: token.Position{Line: 2, Col: 1}}
	if on.EventName != "UserCreated" || !on.Native || on.GetPos().Line != 2 {
		t.Error("OnDecl fields not accessible")
	}

	es := &EmitStmt{EventName: "UserCreated"}
	if es.EventName != "UserCreated" {
		t.Error("EmitStmt.EventName not accessible")
	}
}

func TestByFields(t *testing.T) {
	local, target := &Ident{Name: "authorId"}, &Ident{Name: "id"}
	mapping := []*NamedArg{{Value: local}, {Value: target}}
	directive := &Directive{Name: "by", Args: mapping}
	if from, to := directive.ByFields(); from != local || to != target {
		t.Fatalf("expected original local and target identifiers, got %v -> %v", from, to)
	}
	for _, invalid := range []*Directive{
		nil,
		{Name: "other", Args: mapping},
		{Name: "by", Args: mapping, Body: &Block{}},
		{Name: "by", Args: mapping[:1]},
		{Name: "by", Args: []*NamedArg{nil, mapping[1]}},
		{Name: "by", Args: []*NamedArg{{Name: "local", Value: local}, mapping[1]}},
		{Name: "by", Args: []*NamedArg{mapping[0], {Value: (*Ident)(nil)}}},
		{Name: "by", Args: []*NamedArg{mapping[0], {Value: &Ident{}}}},
	} {
		if from, to := invalid.ByFields(); from != nil || to != nil {
			t.Fatalf("invalid directive %+v yielded %v -> %v", invalid, from, to)
		}
	}
}

func TestViaFields(t *testing.T) {
	valid := &MemberExpr{Object: &Ident{Name: "links"}, Field: "profile"}
	d := &Directive{Name: "via", Args: []*NamedArg{{Value: valid}}}
	if from, to := d.ViaFields(); from != "links" || to != "profile" {
		t.Fatal(from, to)
	}
	for _, invalid := range []*Directive{
		nil, {Name: "other", Args: d.Args}, {Name: "via"}, {Name: "via", Args: []*NamedArg{nil}},
		{Name: "via", Args: d.Args, Body: &Block{}}, {Name: "via", Args: []*NamedArg{{Name: "field", Value: valid}}},
		{Name: "via", Args: []*NamedArg{{Value: &Ident{Name: "profile"}}}},
		{Name: "via", Args: []*NamedArg{{Value: &MemberExpr{Object: valid, Field: "name"}}}},
		{Name: "via", Args: []*NamedArg{{Value: &MemberExpr{Object: valid.Object, SafeCall: true, Field: "name"}}}},
	} {
		if from, to := invalid.ViaFields(); from != "" || to != "" {
			t.Fatalf("invalid path %q %q", from, to)
		}
	}
}

func TestIndexFieldReferences(t *testing.T) {
	items := []Expr{&Ident{Name: "userId"}, &Literal{Kind: token.String, Value: "groupId"}}
	d := &Directive{Name: "index", Args: []*NamedArg{{Name: "fields", Value: &ListExpr{Items: items}}}}
	for _, name := range []string{"index", "unique"} {
		d.Name = name
		if got := d.IndexFields(); len(got) != 2 || IndexFieldName(got[0]) != "userId" || IndexFieldName(got[1]) != "groupId" {
			t.Fatalf("@%s lost ordered fields: %v", name, got)
		}
	}
	for _, bad := range []*Directive{nil, {Name: "index"}, {Name: "other", Args: d.Args}, {Name: "index", Args: []*NamedArg{nil}}, {Name: "index", Args: []*NamedArg{{Name: "other", Value: d.Args[0].Value}}}, {Name: "index", Args: []*NamedArg{{Name: "fields", Value: items[0]}}}} {
		if bad.IndexFields() != nil {
			t.Fatal(bad)
		}
	}
	for _, bad := range []Expr{nil, (*Ident)(nil), (*Literal)(nil), &Literal{Kind: token.Int, Value: "1"}} {
		if name := IndexFieldName(bad); name != "" {
			t.Fatal(name)
		}
	}
}
