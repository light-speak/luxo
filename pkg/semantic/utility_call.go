package semantic

import (
	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
)

func (a *Analyzer) checkUtilityMember(member *ast.MemberExpr, namespace string) *ResolvedType {
	if constant := builtin.MathConstant(member.Field); namespace == "math" && !member.SafeCall && constant.GoName != "" {
		return a.types[constant.Result]
	}
	a.addError(member.Pos, "utility member '%s.%s' must be a supported constant or be called / 工具成员 '%s.%s' 必须为已支持的常量或函数调用", namespace, member.Field, namespace, member.Field)
	return nil
}

func utilityMember(target ast.Expr, scope *Scope) (*ast.MemberExpr, string) {
	member, ok := target.(*ast.MemberExpr)
	if !ok {
		return nil, ""
	}
	namespace, ok := member.Object.(*ast.Ident)
	if !ok || !builtin.UtilityNamespace(namespace.Name) || scope.Lookup(namespace.Name) != nil {
		return nil, ""
	}
	return member, namespace.Name
}

func (a *Analyzer) checkUtilityCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	member, namespace := utilityMember(call.Func, scope)
	if member == nil {
		return nil, false
	}
	signature, found := builtin.UtilityMethod(namespace, member.Field)
	if !found {
		a.addError(member.Pos, "unknown or unsupported utility '%s.%s' / 工具函数 '%s.%s' 未实现", namespace, member.Field, namespace, member.Field)
	} else if member.SafeCall {
		a.addError(member.Pos, "utility namespace '%s' cannot use ?. / 工具命名空间 '%s' 不支持安全访问", namespace, namespace)
	} else if len(call.TypeArgs) != 0 {
		a.addError(call.Pos, "%s.%s does not accept type arguments / 工具函数不接受类型实参", namespace, member.Field)
	} else if len(call.Args) != signature.Count {
		a.addError(call.Pos, "%s.%s expects %d arguments, got %d / 内建函数参数数量不匹配", namespace, member.Field, signature.Count, len(call.Args))
	}
	for index, argument := range call.Args {
		actual := a.checkExpr(argument.Value, scope)
		if argument.Name != "" {
			a.addError(argument.Value.GetPos(), "%s.%s only accepts positional arguments / 工具函数只接受位置参数", namespace, member.Field)
		}
		if actual != nil && index < signature.Count && !utilityArgumentAccepts(signature.Arguments[index], actual) {
			a.addError(argument.Value.GetPos(), "%s.%s does not accept '%s' at argument %d / 工具函数参数类型不匹配", namespace, member.Field, formatResolvedType(actual), index+1)
		}
	}
	result := a.types[signature.Result]
	if signature.Try {
		result = result.AsNullable()
	}
	return result, true
}

func utilityArgumentAccepts(argument builtin.UtilityArgument, actual *ResolvedType) bool {
	if actual.Nullable || actual.Kind == TypeUnknown || actual.IsList && argument != builtin.Stringable {
		return false
	}
	return argument == builtin.Stringable && actual.Kind == TypeEnum || builtin.UtilityArgumentAccepts(argument, actual.Name)
}
