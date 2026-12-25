package semantic

import (
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

func (a *Analyzer) checkExplicitScopeUses(api *ast.ApiDecl, model string, window inferredScopeWindow) {
	hasWindow := window.limit || window.offset
	if hasWindow && hasNamedDirective(api.Directives, "paginate") {
		a.addError(api.Pos, "@paginate cannot be combined with a scope query window / @paginate 不能与作用域查询窗口组合")
		return
	}
	// An independent scoped read must not disguise a write by primary key alone.
	ast.WalkExprs(api.Body, func(expression ast.Expr) {
		call, ok := expression.(*ast.CallExpr)
		if !ok {
			return
		}
		if target, ok := call.Func.(*ast.MemberExpr); ok && !target.DeclaredField && target.Field == "load" && scopedWindowMember(call, target, model) {
			a.addError(call.Pos, "@scope cannot filter load for '%s'. Use find or an explicit filtered query / @scope 不能限定 '%s' 的 load，请使用 find 或显式带条件的查询", model, model)
			return
		}
		if target, ok := call.Func.(*ast.MemberExpr); ok && !target.DeclaredField && isScopedWindowModel(target.Object, model) {
			switch target.Field {
			case "save", "update", "delete":
				a.addError(call.Pos, "@scope cannot filter an instance write to '%s'. Use a model query with an explicit key predicate / @scope 不能限定 '%s' 的实例写入，请在模型查询上显式按主键筛选", model, model)
				return
			}
		}
		if !hasWindow {
			return
		}
		if conflict := explicitScopeWindowConflict(call, model, window); conflict != "" {
			a.addError(call.Pos, "@scope %s conflicts with the query. Define its window in one place / @scope 的 %s 与查询冲突，请只在一处定义查询窗口",
				conflict, conflict)
		}
	})
}

func explicitScopeWindowConflict(call *ast.CallExpr, model string, window inferredScopeWindow) string {
	switch target := call.Func.(type) {
	case *ast.MemberExpr:
		if target.DeclaredField || !scopedWindowMember(call, target, model) {
			return ""
		}
		return queryScopeWindowConflict(target.Field, call.Args, window)
	case *ast.Ident:
		if target.GetTypeTag() != "" || len(call.Args) == 0 || call.Args[0].Name != "" ||
			!isScopedWindowModel(call.Args[0].Value, model) {
			return ""
		}
		return queryScopeWindowConflict(target.Name, call.Args[1:], window)
	default:
		return ""
	}
}

func isScopedWindowModel(value ast.Expr, model string) bool {
	return value.IsModelType() && !value.IsListType() && value.GetTypeTag() == model
}

func scopedWindowMember(call *ast.CallExpr, member *ast.MemberExpr, model string) bool {
	switch member.Field {
	case "limit", "offset":
		// These methods produce a builder. Its result distinguishes a concrete
		// model named ItemQueryBuilder from a builder for Item.
		base, builder := strings.CutSuffix(call.GetTypeTag(), "QueryBuilder")
		return call.IsModelType() && builder && base == model
	case "find", "findFirst", "findMany", "first":
		return call.IsModelType() && call.GetTypeTag() == model
	}
	value := member.Object
	if isScopedWindowModel(value, model) {
		return true
	}
	if !value.IsModelType() || value.IsListType() {
		return false
	}
	base, builder := strings.CutSuffix(value.GetTypeTag(), "QueryBuilder")
	return builder && base == model
}

func queryScopeWindowConflict(method string, args []*ast.NamedArg, window inferredScopeWindow) string {
	switch method {
	case "limit", "first":
		if window.limit {
			return "limit"
		}
	case "offset":
		if window.offset {
			return "offset"
		}
	case "find", "findFirst", "findMany":
		if window.limit && (method == "findFirst" || method == "find" && !hasNamedArg(args, "where")) {
			return "limit"
		}
		for _, argument := range args {
			if (argument.Name == "limit" && window.limit) || (argument.Name == "offset" && window.offset) {
				return argument.Name
			}
		}
	case "count", "exists", "sum", "avg", "min", "max":
		if window.limit {
			return "limit"
		}
		if window.offset {
			return "offset"
		}
	}
	return ""
}
