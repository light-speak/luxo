package semantic

import "github.com/light-speak/luxo/pkg/ast"

func isQueryWindowModifier(call *ast.CallExpr) bool {
	member, ok := call.Func.(*ast.MemberExpr)
	return ok && (member.Field == "limit" || member.Field == "offset") && isQueryWindowReceiver(member)
}

func isQueryWindowReceiver(member *ast.MemberExpr) bool {
	return !member.DeclaredField && member.Object.IsModelType() && !member.Object.IsListType()
}

func (a *Analyzer) checkQueryWindowArguments(call *ast.CallExpr, scope *Scope, types []*ResolvedType) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return
	}
	switch member.Field {
	case "limit", "offset":
		if !isQueryWindowReceiver(member) {
			return
		}
		if len(call.Args) != 1 || call.Args[0].Name != "" {
			a.addError(call.Pos, "%s expects exactly one positional argument / %s 需要且仅接受一个位置参数", member.Field, member.Field)
			return
		}
		a.checkQueryWindowValue(member.Field, call.Args[0].Value, types[0])
	case "first", "all", "save", "delete":
		if !isQueryWindowReceiver(member) {
			return
		}
		if member.Field == "delete" && isQueryDeleteModelType(member.Object, scope) {
			a.addError(call.Pos, "delete requires a model instance or an existing query, use Model.where(...).deleteMany() or explicit Model.deleteMany() for bulk deletion / delete 需要模型实例或已有查询，批量删除请使用 Model.where(...).deleteMany() 或显式 Model.deleteMany()")
			return
		}
		if len(call.Args) != 0 {
			a.addError(call.Pos, "%s accepts no arguments / %s 不接受参数", member.Field, member.Field)
		}
	case "select":
		if len(call.Args) != 0 && isQueryWindowReceiver(member) {
			a.addError(call.Pos, "query select accepts no arguments, use select() to infer selected fields automatically / 查询 select 不接受参数，请用 select() 自动识别字段")
		}
	}
}

func isQueryDeleteModelType(receiver ast.Expr, scope *Scope) bool {
	name, ok := receiver.(*ast.Ident)
	if !ok {
		return false
	}
	symbol := scope.LookupReadOnly(name.Name)
	return symbol != nil && symbol.Kind == SymModel
}

// Query window expressions are non-null scalar integers in the caller's scope.
func (a *Analyzer) checkQueryWindowValue(method string, value ast.Expr, typ *ResolvedType) {
	if typ == nil || typ.Kind != TypeInt || typ.Nullable || typ.IsList {
		a.addError(value.GetPos(), "%s requires a non-null Int / %s 需要非空 Int", method, method)
	}
}
