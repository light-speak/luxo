package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func (a *Analyzer) rejectMixedWhenPatterns(branches []*ast.WhenBranch) {
	for _, branch := range branches {
		if pattern, ok := branch.Condition.(*ast.BinaryExpr); ok && pattern.Op == "in" && pattern.Left == nil {
			a.addError(pattern.Pos, "cannot mix 'is' and 'in' patterns in one when / 同一个 when 不能混用 'is' 和 'in' 模式")
			return
		}
	}
}

func (a *Analyzer) checkValueMembership(expression *ast.BinaryExpr, element, values *ResolvedType) *ResolvedType {
	if element == nil || values == nil {
		return nil
	}
	if element.IsList || element.Nullable || !element.IsComparable() && element.Kind != TypeDuration {
		a.addError(expression.Pos, "membership requires a non-null comparable scalar / 成员判断需要非空可比较的标量")
		return nil
	}
	if list, ok := expression.Right.(*ast.ListExpr); ok && len(list.Items) == 0 {
		a.setExprResolvedType(list, element.AsList())
	} else if !values.IsList || values.Nullable || values.Kind != element.Kind || values.Name != element.Name {
		a.addError(expression.Pos, "membership requires a non-null [%s] value / 成员判断需要非空的同类型列表", element.Name)
		return nil
	}
	return a.types["Boolean"]
}

func (a *Analyzer) checkWhereMembership(expression ast.Expr, receiver string, model *ResolvedType) {
	if unary, ok := expression.(*ast.UnaryExpr); ok && unary.Op == "!" {
		a.checkWhereMembership(unary.Value, receiver, model)
		return
	}
	binary, ok := expression.(*ast.BinaryExpr)
	if !ok {
		return
	}
	if binary.Op == "&&" || binary.Op == "||" {
		a.checkWhereMembership(binary.Left, receiver, model)
		a.checkWhereMembership(binary.Right, receiver, model)
		return
	}
	if binary.Op != "in" {
		return
	}
	column := a.membershipColumnType(binary.Left, receiver, model)
	if column == nil || column.Kind == TypeDuration {
		a.addError(binary.Pos, "membership requires a stored scalar model field / 成员条件需要已存储的标量模型字段")
		return
	}
	right := binary.Right
	if list, ok := right.(*ast.ListExpr); ok && len(list.Items) == 0 {
		return // The generator supplies the field's element type for an empty literal.
	}
	if !right.IsListType() || right.IsNullable() || right.GetTypeTag() != column.Name {
		a.addError(right.GetPos(), "membership requires a non-null [%s] value / 成员条件需要非空的同类型列表", column.Name)
	}
}

func (a *Analyzer) membershipColumnType(expression ast.Expr, receiver string, model *ResolvedType) *ResolvedType {
	if model == nil {
		return nil
	}
	name := inferred.PredicateField(expression, receiver)
	field := model.LookupField(name)
	if field == nil {
		return a.managedQueryColumn(model.Name, name)
	}
	if !groupScalarField(field) {
		return nil
	}
	return field.Type
}

func membershipField(expression ast.Expr, receiver string, model *ResolvedType) *FieldInfo {
	if model == nil {
		return nil
	}
	if name := inferred.PredicateField(expression, receiver); name != "" {
		return model.LookupField(name)
	}
	return nil
}
