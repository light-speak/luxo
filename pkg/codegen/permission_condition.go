package codegen

import (
	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// One reader spans the entire predicate: negating an invalid read cannot grant
// access, while ordinary short-circuit branches still avoid unnecessary reads.
func compileTypedPermissionCondition(expression ast.Expr) string {
	if !isTypedPermissionCondition(expression) {
		return ""
	}
	if typed, _ := visibleConditionRequirements(expression); typed {
		checked := compileCheckedVisibleCondition(expression, nil, "api.NewIdentityReader(identity)")
		return "func() bool { allowed, err := " + checked + "; return err == nil && allowed }()"
	}
	compiled := compileVisibleCondition(expression, nil, "_identity")
	if compiled == "" {
		return ""
	}
	return "func() bool { _identity := api.NewIdentityReader(identity); return _identity.Allowed(" + compiled + ") }()"
}

func isTypedPermissionCondition(expression ast.Expr) bool {
	switch value := expression.(type) {
	case *ast.UnaryExpr:
		return (value.Op == "!" || value.Op == "-") && isTypedPermissionCondition(value.Value)
	case *ast.BinaryExpr:
		return typedPermissionOperator(value.Op) && isTypedPermissionCondition(value.Left) && isTypedPermissionCondition(value.Right)
	case *ast.CallExpr:
		return isTypedPermissionTimeCall(value)
	case *ast.MemberExpr:
		return isTypedPermissionMember(value)
	case *ast.Literal:
		switch value.Kind {
		case token.Int, token.Float, token.String, token.True, token.False, token.Duration:
			return true
		}
	}
	return false
}

func isTypedPermissionMember(value *ast.MemberExpr) bool {
	if value.EnumConstant {
		return true
	}
	if value.Object == nil {
		return false
	}
	if checkedDurationUnit(value) != "" {
		return !value.SafeCall && !value.IsNullable() && !value.IsListType() && isTypedPermissionCondition(value.Object)
	}
	if signature, known := dateTimeValueMember(value); known {
		return signature.MaxArgs == 0 && !value.SafeCall && isTypedPermissionCondition(value.Object)
	}
	name, ok := value.Object.(*ast.Ident)
	if !ok || name.Name != "my" || value.IsListType() || value.IsNullable() {
		return false
	}
	if value.IsEnumType() {
		return true
	}
	switch value.GetTypeTag() {
	case "Int", "Float", "String", "Boolean", "DateTime":
		return true
	}
	return false
}

// Check every receiver and argument before routing time calls to typed code generation.
func isTypedPermissionTimeCall(call *ast.CallExpr) bool {
	if name, ok := call.Func.(*ast.Ident); ok {
		return builtinClockAlias(name) && len(call.Args) == 0 && call.TypeArgs == nil && call.GetTypeTag() == "DateTime" && !call.IsNullable() && !call.IsListType()
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Object == nil || member.SafeCall {
		return false
	}
	if isTimeNamespaceMember(member) {
		if _, known := builtin.TimeFunction(member.Field); !known {
			return false
		}
	} else {
		signature, known := dateTimeValueMember(member)
		if !known || signature.MaxArgs == 0 || !isTypedPermissionCondition(member.Object) {
			return false
		}
	}
	for _, arg := range call.Args {
		if arg == nil || !isTypedPermissionCondition(arg.Value) {
			return false
		}
	}
	return true
}

func typedPermissionOperator(op string) bool {
	switch op {
	case "&&", "||", "==", "!=", "<", "<=", ">", ">=", "+", "-", "*":
		return true
	}
	return false
}
