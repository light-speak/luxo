package inferred

import (
	"fmt"

	"github.com/light-speak/luxo/pkg/ast"
)

// ScopeQueryModifier decodes one scope link. The outer chain is independent
// of the expressions used as predicate, ordering and window arguments.
func ScopeQueryModifier(expression ast.Expr) (method string, args []*ast.NamedArg, receiver ast.Expr, problem string) {
	call, ok := expression.(*ast.CallExpr)
	if !ok {
		if name, bare := expression.(*ast.Ident); bare && name.Name == "where" {
			return "where", nil, nil, ""
		}
		return "", nil, nil, "scope requires a chain of query modifier calls"
	}
	switch target := call.Func.(type) {
	case *ast.Ident:
		method = target.Name
	case *ast.MemberExpr:
		if target.SafeCall {
			return "", nil, nil, "scope query modifiers cannot use safe access"
		}
		method, receiver = target.Field, target.Object
	default:
		return "", nil, nil, "scope requires a chain of query modifier calls"
	}
	switch method {
	case "where", "orderBy":
	case "limit", "offset":
		if len(call.Args) != 1 || call.Args[0] == nil || call.Args[0].Name != "" || call.Args[0].Value == nil {
			return "", nil, nil, fmt.Sprintf("%s expects exactly one positional argument", method)
		}
	default:
		return "", nil, nil, fmt.Sprintf("scope does not support query modifier %q", method)
	}
	return method, call.Args, receiver, ""
}

// An ordering, an offset (possibly zero) and an empty where cannot prevent
// an accidental whole-table delete. Inspect only scopes selected by this API.
func boundedDeleteScope(api *ast.ApiDecl, model *ast.ModelDecl, facts *QueryFacts) bool {
	for _, directive := range api.Directives {
		if directive.Name != "scope" {
			continue
		}
		for _, arg := range directive.Args {
			name := ScopeApplicationName(arg)
			for _, scope := range model.Scopes {
				if scope.Name == name && boundsDelete(scope.Expr, model, facts) {
					return true
				}
			}
		}
	}
	return false
}

func boundsDelete(expr ast.Expr, model *ast.ModelDecl, facts *QueryFacts) bool {
	for expr != nil {
		method, args, receiver, problem := ScopeQueryModifier(expr)
		if problem != "" {
			return false
		}
		if method == "limit" && len(args) > 0 || method == "where" && whereRestrictsDelete(args, model, facts) {
			return true
		}
		expr = receiver
	}
	return false
}

func whereRestrictsDelete(args []*ast.NamedArg, model *ast.ModelDecl, facts *QueryFacts) bool {
	for _, arg := range args {
		if arg == nil || arg.Value == nil {
			continue
		}
		if arg.Name != "" {
			return true
		}
		expression := arg.Value
		if lambda, ok := expression.(*ast.LambdaExpr); ok {
			expression, _ = lambda.SingleExpression()
		}
		if !predicateConstantTruth(expression, model, facts).alwaysTruePossible {
			return true
		}
	}
	return false
}

// ScopeApplicationName returns the name consumed by a positional @scope argument.
func ScopeApplicationName(argument *ast.NamedArg) string {
	if argument == nil || argument.Name != "" {
		return ""
	}
	name, ok := argument.Value.(*ast.Ident)
	if !ok {
		return ""
	}
	return name.Name
}

const (
	ScopeNamesRequired   = "@scope requires at least one scope name / @scope 至少需要一个作用域名"
	ScopeNamesPositional = "@scope expects positional scope names. Use an explicit where clause for parameterized filtering / @scope 只接受位置作用域名，参数化过滤请使用显式 where"
)
