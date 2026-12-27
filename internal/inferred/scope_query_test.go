package inferred

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestScopeQueryModifierKeepsReceiverAndValues(t *testing.T) {
	root := &ast.Ident{Name: "where"}
	filter := &ast.CallExpr{Func: root, Args: []*ast.NamedArg{{Name: "active", Value: &ast.Ident{Name: "enabled"}}}}
	order := &ast.CallExpr{Func: &ast.MemberExpr{Object: filter, Field: "orderBy"}}
	value := &ast.NamedArg{Value: &ast.Ident{Name: "size"}}
	limit := &ast.CallExpr{Func: &ast.MemberExpr{Object: order, Field: "limit"}, Args: []*ast.NamedArg{value}}
	offset := &ast.CallExpr{Func: &ast.MemberExpr{Object: limit, Field: "offset"}, Args: []*ast.NamedArg{value}}
	for _, tc := range []struct {
		call *ast.CallExpr
		want string
		base ast.Expr
	}{
		{filter, "where", nil}, {order, "orderBy", filter}, {limit, "limit", order}, {offset, "offset", limit},
	} {
		method, args, receiver, problem := ScopeQueryModifier(tc.call)
		if method != tc.want || receiver != tc.base || problem != "" || len(args) != len(tc.call.Args) || len(args) != 0 && args[0] != tc.call.Args[0] {
			t.Fatalf("lost %s arguments or receiver: %s %v %v %s", tc.want, method, args, receiver, problem)
		}
	}
	if method, args, receiver, problem := ScopeQueryModifier(root); method != "where" || args != nil || receiver != nil || problem != "" {
		t.Fatalf("unexpected bare where: %s %v %v %s", method, args, receiver, problem)
	}
}

func TestInferredDeleteRequiresAnAppliedConstraint(t *testing.T) {
	field := &ast.NamedArg{Name: "enabled", Value: &ast.Ident{Name: "active"}}
	filter := &ast.CallExpr{Func: &ast.Ident{Name: "where"}, Args: []*ast.NamedArg{field}}
	order := &ast.CallExpr{Func: &ast.MemberExpr{Object: filter, Field: "orderBy"}}
	scope := &ast.ScopeDecl{Name: "current", Expr: order}
	model := &ast.ModelDecl{Name: "Ticket", Scopes: []*ast.ScopeDecl{scope}}
	api := &ast.ApiDecl{Name: "deleteTickets"}
	query := &InferredAPI{Action: "delete", ModelName: model.Name}
	if problem := query.QueryProblem(api, model, nil); !strings.Contains(problem, "unbounded inferred delete") {
		t.Fatal(problem)
	}
	api.Directives = []*ast.Directive{{Name: "scope", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: scope.Name}}}}}
	if problem := query.QueryProblem(api, model, nil); problem != "" {
		t.Fatal(problem)
	}
	for _, args := range [][]*ast.NamedArg{nil, {nil, {}}} {
		filter.Args = args
		if problem := query.QueryProblem(api, model, nil); !strings.Contains(problem, "unbounded inferred delete") {
			t.Fatal(problem)
		}
	}
}

func TestModelInheritsWithoutResolvedTypes(t *testing.T) {
	models := map[string]*ast.ModelDecl{
		"Child": {Parents: []string{"Left", "Right"}},
		"Left":  {Parents: []string{"Child"}},
		"Right": {Parents: []string{"Base"}},
		"Leaf":  {},
	}
	if !ModelInherits(models, "Child", "Base") || !ModelInherits(models, "Child", "Right") {
		t.Fatal("lost immediate or transitive ancestry")
	}
	for _, actual := range []string{"Child", "Leaf", "Unknown"} {
		if ModelInherits(models, actual, "Unrelated") {
			t.Fatalf("%s acquired an unrelated parent", actual)
		}
	}
}

func TestInvalidScopeDoesNotAuthorizeDelete(t *testing.T) {
	model := &ast.ModelDecl{Scopes: []*ast.ScopeDecl{{Name: "broken", Expr: &ast.Ident{Name: "notAQuery"}}}}
	api := &ast.ApiDecl{Directives: []*ast.Directive{{Name: "auth"}, {Name: "scope", Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "broken"}}}}}}
	if boundedDeleteScope(api, model, nil) {
		t.Fatal("an invalid scope must not enable a delete")
	}
}

func TestScopeQueryModifierRejectsUnconsumedArguments(t *testing.T) {
	limit := &ast.Ident{Name: "limit"}
	for _, tc := range []struct {
		expr    ast.Expr
		problem string
	}{
		{limit, "chain of query modifier calls"},
		{&ast.CallExpr{Func: &ast.CallExpr{}}, "chain of query modifier calls"},
		{&ast.CallExpr{Func: &ast.MemberExpr{SafeCall: true, Field: "where"}}, "safe access"},
		{&ast.CallExpr{Func: &ast.Ident{Name: "all"}}, "does not support"},
		{&ast.CallExpr{Func: limit}, "one positional argument"},
		{&ast.CallExpr{Func: limit, Args: []*ast.NamedArg{nil}}, "one positional argument"},
		{&ast.CallExpr{Func: limit, Args: []*ast.NamedArg{{}}}, "one positional argument"},
		{&ast.CallExpr{Func: limit, Args: []*ast.NamedArg{{Name: "ignored", Value: limit}}}, "one positional argument"},
	} {
		if _, _, _, problem := ScopeQueryModifier(tc.expr); !strings.Contains(problem, tc.problem) {
			t.Fatalf("%T: got %q, want %q", tc.expr, problem, tc.problem)
		}
	}
}

func TestScopeApplicationOnlyAcceptsPositionalNames(t *testing.T) {
	name := &ast.Ident{Name: "visible"}
	for _, arg := range []*ast.NamedArg{nil, {}, {Name: "alias", Value: name}, {Value: &ast.CallExpr{Func: name}}} {
		if got := ScopeApplicationName(arg); got != "" {
			t.Fatalf("invalid scope became %q", got)
		}
	}
	if got := ScopeApplicationName(&ast.NamedArg{Value: name}); got != "visible" {
		t.Fatal(got)
	}
}
