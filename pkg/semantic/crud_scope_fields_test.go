package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestCRUDScopeFieldPrecedenceAndOwnership(t *testing.T) {
	parentFieldType := &ResolvedType{Kind: TypeString, Name: "String"}
	localFieldType := &ResolvedType{Kind: TypeInt, Name: "Int"}
	firstParent := &ResolvedType{Fields: map[string]*FieldInfo{
		"shared": {Type: parentFieldType}, "inherited": {Type: parentFieldType},
	}}
	secondParent := &ResolvedType{Fields: map[string]*FieldInfo{
		"inherited": {Type: localFieldType},
	}}
	model := &ResolvedType{Kind: TypeModel, Name: "Item", Parents: []*ResolvedType{firstParent, secondParent},
		Fields: map[string]*FieldInfo{"shared": {Type: localFieldType}, "it": {Type: localFieldType}}}
	a := &Analyzer{types: map[string]*ResolvedType{"Item": model}}
	scope := NewScope()
	outer := &Symbol{Name: "shared", Kind: SymParam, Type: parentFieldType}
	scope.Define(outer)
	scope.Define(&Symbol{Name: "Item", Kind: SymModel, Type: model})
	call := &ast.CallExpr{Func: &ast.Ident{Name: "find"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "Item"}}}}

	left, rowModel := a.injectCRUDScope(call, scope, true)
	right, _ := a.injectCRUDScope(call, scope, true)
	if rowModel != model {
		t.Fatal("injected scope did not retain its query model")
	}
	for name, expected := range map[string]*ResolvedType{
		"shared": localFieldType, "inherited": parentFieldType, "it": localFieldType,
	} {
		field := left.Lookup(name)
		other := right.LookupLocal(name)
		if field == nil || field.Kind != SymField || field.Type != expected || !field.Used {
			t.Fatalf("field %q = %+v", name, field)
		}
		if other == nil || other == field || other.Type != expected || other.Used {
			t.Fatalf("field %q in a separate query = %+v", name, other)
		}
	}
	if outer.Used {
		t.Fatal("model field lookup marked the shadowed caller symbol")
	}
}

func TestWhereScopeBindsOnlyComparisonRoots(t *testing.T) {
	text := &ResolvedType{Name: "String", Kind: TypeString}
	model := &ResolvedType{Name: "Item", Kind: TypeModel, Fields: map[string]*FieldInfo{
		"id": {Type: text}, "name": {Type: text}, "owner": {Type: text}, "items": {Type: text}, "unused": {Type: text},
	}}
	outer := NewScope()
	outer.Define(&Symbol{Name: "Item", Type: model, Kind: SymModel})
	outer.Define(&Symbol{Name: "value", Type: text, Kind: SymParam})
	analyzer := New()
	ident := func(name string) *ast.Ident { return &ast.Ident{Name: name} }
	compare := &ast.BinaryExpr{Left: ident("name"), Op: "==", Right: &ast.MemberExpr{Object: ident("value"), Field: "name"}}
	call := &ast.CallExpr{Func: &ast.MemberExpr{Object: ident("Item"), Field: "where"}, Args: []*ast.NamedArg{{Value: compare}}}
	bind := func() *Scope {
		fields, rowModel := analyzer.injectCRUDScope(call, outer, true)
		if rowModel != model {
			t.Fatal("comparison scope did not retain its query model")
		}
		return fields
	}
	first, second := bind(), bind()
	if first.LookupLocal("unused") != nil || first.LookupLocal("value") != nil || first.LookupReadOnly("value") != outer.LookupLocal("value") {
		t.Fatal("an unrelated field was copied or a caller value was shadowed")
	}
	if first.LookupLocal("it").Type != model || first.Lookup("name").Type != text || second.LookupLocal("name").Used {
		t.Fatal("query bindings lost their types or shared usage state")
	}
	compare.Left = &ast.MemberExpr{Object: ident("it"), Field: "name"}
	compare.Right = &ast.Literal{}
	if scope := bind(); len(scope.symbols) != 1 || scope.LookupLocal("it").Kind != SymVariable {
		t.Fatalf("expected just the implicit row, got %v", scope.symbols)
	}
	model.Fields["it"] = &FieldInfo{Type: text}
	compare.Right = ident("owner")
	if scope := bind(); scope.LookupLocal("it").Kind != SymField || scope.LookupLocal("owner").Type != text {
		t.Fatal("explicit field 'it' or right-hand root was dropped")
	}
	compare.Right = &ast.MemberExpr{Object: &ast.CallExpr{}}
	if bind().LookupLocal("unused") == nil {
		t.Fatal("nested receivers require the full field scope")
	}
	compare.Right = &ast.CallExpr{}
	if bind().LookupLocal("unused") == nil {
		t.Fatal("calls require the full field scope")
	}
	compare.Right = ident("items")
	model.Parents = []*ResolvedType{{Fields: map[string]*FieldInfo{"base": {Type: text}}}}
	if bind().LookupLocal("base") == nil {
		t.Fatal("inherited fields were lost")
	}
}

func TestCRUDNamedValueScopeStillRecordsCacheRead(t *testing.T) {
	model := &ResolvedType{Kind: TypeModel, Name: "Item", Fields: map[string]*FieldInfo{"id": {Type: &ResolvedType{Kind: TypeInt, Name: "Int"}}}}
	a := New()
	a.types["Item"] = model
	a.typeOwners.register("Item", "inventory")
	a.cacheModelReads = make(map[ast.Expr]CacheDependency)
	a.scope.Define(&Symbol{Name: "Item", Kind: SymModel, Type: model})
	scope := a.scope.Child()
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Item"}, Field: "find"},
		Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "id"}}},
	}
	if actual, rowModel := a.injectCRUDScope(call, scope, callNeedsModelFields(call.Args, true)); actual != scope || rowModel != model {
		t.Fatal("named CRUD value allocated a model field scope")
	}
	if got := a.cacheModelReads[call]; got.Name != "Item" || got.Kind != CacheModelDependency || got.Module != "inventory" {
		t.Fatalf("cached dependency = %+v", got)
	}
}
