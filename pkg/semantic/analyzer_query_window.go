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
	if member.Object.IsQueryBuilderType() && isModelWriteMethod(member.Field) &&
		a.queryWriteBounds(member.Object, scope, false) != 0 && !a.types[ast.QueryReceiverModelName(member.Object)].HasDeclaredPrimaryKey() {
		a.addError(member.Pos, "bounded mutation requires a declared primary key (@id or @serial) / 限定写入范围需要声明 @id 或 @serial 主键")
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
	}
}

type writeBounds uint8

const (
	limitWindow writeBounds = iota + 1
	offsetWindow
)

// A query method keeps the same builder. Passing it as a value can introduce
// another name that changes the offset before the next write.
func (a *Analyzer) invalidateSharedOffset(id *ast.Ident, symbol *Symbol) {
	if member, ok := a.callTarget().(*ast.MemberExpr); !ok || member.Object != id || !isQueryMethod(member.Field) {
		symbol.queryBounds = 0
	}
}

// A chain ending in a builder can escape into another binding, including a
// mutable assignment. A filter immediately consumed by a call cannot escape.
func (a *Analyzer) trackQueryBuilderUse(call *ast.CallExpr, scope *Scope) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || !member.Object.IsQueryBuilderType() {
		return
	}
	if next, chained := a.callTarget().(*ast.MemberExpr); member.Field != "offset" && chained && next.Object == call {
		return
	}
	forgetPreviousOffset(member.Object, scope)
}

// An intervening filter or sort does not clone the builder. Stop at the
// previous offset because that call already invalidated the original binding.
func forgetPreviousOffset(receiver ast.Expr, scope *Scope) {
	for receiver.IsQueryBuilderType() {
		if id, ok := receiver.(*ast.Ident); ok {
			if symbol := scope.LookupReadOnly(id.Name); symbol != nil && symbol.queryBounds == offsetWindow {
				symbol.queryBounds = 0
			}
			return
		}
		call, ok := receiver.(*ast.CallExpr)
		if !ok {
			return
		}
		member, ok := call.Func.(*ast.MemberExpr)
		if !ok || member.Field == "offset" {
			return
		}
		receiver = member.Object
	}
}

// Walk backwards so only the last offset wins. Runtime checks still cover
// dynamic offsets and builders mutated through another name.
func (a *Analyzer) queryWriteBounds(expr ast.Expr, scope *Scope, binding bool) writeBounds {
	var result writeBounds
	var offsetSeen bool
	for expr.IsQueryBuilderType() {
		if id, ok := expr.(*ast.Ident); ok {
			symbol := scope.LookupReadOnly(id.Name)
			if symbol == nil {
				break
			}
			if symbol.queryBounds == limitWindow {
				return limitWindow
			}
			if binding {
				return 0
			}
			if !offsetSeen {
				return symbol.queryBounds
			}
			break
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			break
		}
		member, ok := call.Func.(*ast.MemberExpr)
		if !ok {
			break
		}
		if member.Field == "limit" {
			return limitWindow
		}
		if member.Field == "offset" && !offsetSeen && len(call.Args) == 1 {
			offsetSeen = true
			if n, ok := a.integerConstantValue(call.Args[0].Value); ok && n.value > 0 {
				result = offsetWindow
			}
		}
		expr = member.Object
	}
	return result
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
