package inferred

import (
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// TypeTestResult describes an analyzed type test after its subject evaluates successfully.
type TypeTestResult uint8

const (
	TypeTestInvalid TypeTestResult = iota
	TypeTestLiteralFalse
	TypeTestNever
	TypeTestAlways
	TypeTestIfPresent
)

// ClassifyTypeTest gives the static result of is. Only null and the empty list
// literal can skip subject evaluation. A nullable match still needs a nil check.
func ClassifyTypeTest(expr *ast.BinaryExpr, inherits func(actual, target string) bool) TypeTestResult {
	target, ok := expr.Right.(*ast.Ident)
	emptyList := isEmptyList(expr.Left)
	if !ok || target.GetTypeTag() == "" || expr.Left == nil || expr.Left.GetTypeTag() == "" && !emptyList {
		return TypeTestInvalid
	}
	literal, _ := expr.Left.(*ast.Literal)
	if emptyList || literal != nil && literal.Kind == token.Null {
		return TypeTestLiteralFalse
	}
	return ClassifyTypePattern(expr.Left, target.GetTypeTag(), inherits)
}

// ClassifyTypePattern matches a captured when subject without evaluating it again.
func ClassifyTypePattern(subject ast.Expr, expected string, inherits func(actual, target string) bool) TypeTestResult {
	actual := subject.GetTypeTag()
	if subject.IsListType() || actual != expected && (inherits == nil || !inherits(actual, expected)) {
		return TypeTestNever
	}
	if subject.IsNullable() {
		return TypeTestIfPresent
	}
	return TypeTestAlways
}

func isEmptyList(expr ast.Expr) bool {
	list, ok := expr.(*ast.ListExpr)
	return ok && len(list.Items) == 0
}

// ModelInherits walks source declarations when resolved types are unavailable.
func ModelInherits(models map[string]*ast.ModelDecl, actual, target string) bool {
	model := models[actual]
	return model != nil && len(model.Parents) != 0 && modelHasAncestor(models, actual, target, make(map[string]bool))
}

func modelHasAncestor(models map[string]*ast.ModelDecl, name, target string, seen map[string]bool) bool {
	model := models[name]
	if model == nil || seen[name] {
		return false
	}
	seen[name] = true
	for _, parent := range model.Parents {
		if parent == target || modelHasAncestor(models, parent, target, seen) {
			return true
		}
	}
	return false
}
