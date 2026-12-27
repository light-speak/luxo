package semantic

import (
	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func (a *Analyzer) checkStaticBuiltinCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	if result, handled := a.checkTimeNamespaceCall(call, scope); handled {
		return result, true
	}
	if result, handled := a.checkUtilityCall(call, scope); handled {
		return result, true
	}
	return a.checkSupportedJSONCall(call, scope)
}

func (a *Analyzer) checkSupportedJSONCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	namespace, ok := member.Object.(*ast.Ident)
	if !ok || namespace.Name != "json" || scope.Lookup(namespace.Name) != nil {
		return nil, false
	}
	result, supported := builtin.JSONMethod(member.Field)
	if !supported {
		return nil, false
	}
	if member.SafeCall || len(call.TypeArgs) != 0 {
		a.addError(call.Pos, "json.%s does not accept safe access or type arguments / json.%s 不支持安全访问或类型实参", member.Field, member.Field)
	}
	if len(call.Args) != 1 {
		a.addError(call.Pos, "json.%s expects one Bytes or JSON argument / json.%s 需要一个 Bytes 或 JSON 参数", member.Field, member.Field)
	}
	for _, argument := range call.Args {
		actual := a.checkExpr(argument.Value, scope)
		if argument.Name != "" {
			a.addError(argument.Value.GetPos(), "json.%s only accepts a positional argument / JSON 工具函数只接受位置参数", member.Field)
		}
		if actual != nil && !jsonNamespaceArgument(argument.Value, actual) {
			a.addError(argument.Value.GetPos(), "json.%s expects Bytes, JSON, or a null literal, got '%s' / json.%s 需要 Bytes、JSON 或 null 字面量", member.Field, formatResolvedType(actual), member.Field)
		}
	}
	return a.types[result], true
}

// A null literal is a valid nil slice argument. Nullable variables are Go
// pointers and must be narrowed before they can pass to encoding/json.
func jsonNamespaceArgument(expression ast.Expr, actual *ResolvedType) bool {
	if literal, ok := expression.(*ast.Literal); ok && literal.Kind == token.Null {
		return true
	}
	return !actual.IsList && !actual.Nullable && (actual.Kind == TypeBytes || actual.Kind == TypeJSON)
}

func (a *Analyzer) checkTransportNamespaceMember(member *ast.MemberExpr, namespace string) {
	if namespace == "json" {
		if _, supported := builtin.JSONMethod(member.Field); supported {
			a.addError(member.Pos, "json.%s must be called / json.%s 必须通过函数调用使用", member.Field, member.Field)
			return
		}
	}
	a.addError(member.Pos, "built-in '%[1]s.%[2]s' is not supported / 当前编译器不支持内建 '%[1]s.%[2]s'", namespace, member.Field)
}
