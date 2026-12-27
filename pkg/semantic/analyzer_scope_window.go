package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func (a *Analyzer) checkInferredDeleteScopeWindow(api *ast.ApiDecl, model string, scope *ast.ScopeDecl) {
	for expr := scope.Expr; expr != nil; {
		method, args, receiver, problem := inferred.ScopeQueryModifier(expr)
		if problem != "" {
			return
		}
		expr = receiver
		if method != "limit" && method != "offset" {
			continue
		}
		value := args[0].Value
		a.checkIntegerConstantTree(value)
		constant, known := a.integerConstantValue(value)
		known = known && constant.kind == "Int"
		if method == "limit" && known && constant.value <= 0 {
			a.addError(value.GetPos(), "inferred delete '%[1]s' requires a positive limit / 推导删除 '%[1]s' 的 limit 必须为正数", api.Name)
			continue
		}
		if method == "offset" {
			if !known || constant.value == 0 {
				continue
			}
			if constant.value < 0 {
				a.addError(value.GetPos(), "inferred delete '%[1]s' requires a non-negative offset / 推导删除 '%[1]s' 的 offset 不能为负数", api.Name)
				continue
			}
		}
		if resolvedPrimaryKeyField(a.types[model]) == nil {
			a.addError(value.GetPos(), "inferred delete '%[1]s' requires a primary key on '%[2]s' when using a scope window / 推导删除 '%[1]s' 使用查询窗口时需要在 '%[2]s' 上声明主键", api.Name, model)
			return
		}
	}
}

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
		if target, ok := call.Func.(*ast.MemberExpr); ok && !target.DeclaredField && target.Field == "load" && ast.QueryReceiverModelName(target.Object) == model {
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
		if target.DeclaredField || ast.QueryReceiverModelName(target.Object) != model {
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
	return value.IsModelType() && !value.IsListType() && !value.IsQueryBuilderType() && value.GetTypeTag() == model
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
