package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func isFindMethod(name string) bool {
	switch name {
	case "find", "findFirst", "findMany":
		return true
	}
	return false
}

// Once the receiver and call site have been checked, a model find member
// needs only the shared filter checks. Resolve its model scope for predicates
// and for cache dependencies, even when there are no filter arguments.
func (a *Analyzer) checkMemberFindArguments(call *ast.CallExpr, method string, scope *Scope) {
	fields := scope
	if needsFields := callNeedsModelFields(call.Args, true); needsFields || a.cacheModelReads != nil {
		fields, _ = a.injectCRUDScope(call, scope, needsFields)
	}
	a.checkFindArguments(call, method, scope, fields, make([]*ResolvedType, len(call.Args)))
}

// Values and window arguments belong to the caller. Only where and order
// expressions refer to fields of the selected model.
func (a *Analyzer) checkFindArguments(call *ast.CallExpr, method string, outer, fields *Scope, types []*ResolvedType) {
	model, args := a.queryModelArguments(call, outer)
	if model == nil {
		a.addError(call.Pos, "%s requires a positional model argument / %s 的首个位置参数必须是模型", method, method)
		return
	}
	if len(args) != len(call.Args) {
		types[0] = a.checkExpr(call.Args[0].Value, outer)
		types = types[1:]
	}
	a.checkDuplicateQueryArguments(args, findArguments)
	var key *FieldInfo
	for i, arg := range args {
		if arg.Name == "order" {
			a.checkQueryOrder(arg.Value, model)
			continue
		}
		if arg.Name == "where" {
			types[i] = a.checkWhereArgument(arg.Value, fields, outer, model)
			continue
		}
		if arg.Name == "" && i != 0 {
			a.reportExtraFindArgument(method, arg.Value)
			continue
		}
		types[i] = a.checkExpr(arg.Value, outer)
		switch arg.Name {
		case "limit", "offset":
			a.checkQueryWindowValue(arg.Name, arg.Value, types[i])
		case "":
			key = resolvedPrimaryKeyField(model)
			if key != nil {
				a.checkFilterField(model, key.Name, arg.Value, types[i])
			} else {
				a.addError(arg.Value.GetPos(), "positional %s requires a primary key on '%s' / 按位置查询需要模型主键", method, model.Name)
			}
		default:
			if key != nil && arg.Name == key.Name {
				a.addError(arg.Value.GetPos(), "duplicate argument '%s' / 参数 '%s' 重复", arg.Name, arg.Name)
				continue
			}
			a.checkFilterField(model, arg.Name, arg.Value, types[i])
		}
	}
}

func (a *Analyzer) reportExtraFindArgument(method string, value ast.Expr) {
	if member, ok := value.(*ast.MemberExpr); ok && (member.Field == "asc" || member.Field == "desc") {
		if field, _, _ := inferred.ParseOrderExpression(value); field != "" {
			a.addError(value.GetPos(), "%s requires a separate order: for each sort key. Use order: %s.%s / %s 的每个排序字段都要写 order:，请使用 order: %s.%s", method, field, member.Field, method, field, member.Field)
			return
		}
	}
	a.addError(value.GetPos(), "%s accepts one positional key as its first argument / %s 只接受一个位置主键，且必须放在首位", method, method)
}

func (a *Analyzer) checkFilterField(model *ResolvedType, name string, value ast.Expr, actual *ResolvedType) {
	field := model.LookupField(name)
	var expected *ResolvedType
	if field == nil {
		expected = a.managedQueryColumn(model.Name, name)
		if expected == nil {
			a.addError(value.GetPos(), "model '%s' has no filter field '%s' / 模型 '%s' 没有筛选字段 '%s'", model.Name, name, model.Name, name)
			return
		}
	} else {
		if !field.IsStoredQueryColumn() || field.Type.IsList {
			a.addError(value.GetPos(), "filter field '%s' must be a stored scalar / 筛选字段 '%s' 必须是已存储的标量", name, name)
			return
		}
		expected = field.Type
	}
	if !sqlFilterComparable(expected, actual) {
		want, got := formatResolvedType(expected), formatResolvedType(actual)
		a.addError(value.GetPos(), "filter field '%s' expects '%s', got '%s' / 筛选字段 '%s' 需要 '%s'，得到 '%s'", name, want, got, name, want, got)
	}
}

func (a *Analyzer) managedQueryColumn(model, name string) *ResolvedType {
	if !a.managedOrderField(model, name) {
		return nil
	}
	typ := a.types["DateTime"]
	if name == "deletedAt" {
		return typ.AsNullable()
	}
	return typ
}

func sqlFilterComparable(expected, actual *ResolvedType) bool {
	if isBinaryOrJSONColumn(expected) {
		return actual == nil || !actual.IsList && (actual.Kind == TypeUnknown || actual.Kind == expected.Kind)
	}
	return isTypeAssignable(expected, actual)
}

func isBinaryOrJSONColumn(typ *ResolvedType) bool {
	return typ.Kind == TypeBytes || typ.Kind == TypeJSON
}
