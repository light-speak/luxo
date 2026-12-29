package semantic

import (
	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
)

func (a *Analyzer) checkTimeNamespaceCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	name, ok := member.Object.(*ast.Ident)
	if !ok || name.Name != "time" || scope.LookupReadOnly(name.Name) != nil {
		return nil, false
	}
	if call.TypeArgs != nil {
		a.rejectGenericConstructor(call, scope)
		return nil, true
	}
	if signature, known := builtin.TimeFunction(member.Field); known {
		if member.SafeCall {
			a.addError(member.Pos, "time.%s does not accept safe access / time.%s 不支持安全访问", member.Field, member.Field)
		}
		a.checkTimeArguments(call, scope, "time", member.Field, signature)
		return a.types[signature.Result], true
	}
	a.reportTimeNamespaceMember(member)
	for _, argument := range call.Args {
		a.checkExpr(argument.Value, scope)
	}
	return nil, true
}

func (a *Analyzer) reportTimeNamespaceMember(member *ast.MemberExpr) {
	if member.Field == "today" {
		a.addError(member.Pos, "time.today is not supported; use today() / time.today 不受支持，请使用 today()")
		return
	}
	if _, known := builtin.TimeFunction(member.Field); known {
		a.addError(member.Pos, "time.%s must be called / time.%s 必须通过函数调用使用", member.Field, member.Field)
		return
	}
	a.addError(member.Pos, "time.%s is not supported / time.%s 不受支持", member.Field, member.Field)
}

func (a *Analyzer) resolveDateTimeMember(member *ast.MemberExpr, receiver *ResolvedType, scope *Scope) (*ResolvedType, bool) {
	if receiver.Kind != TypeDateTime || receiver.IsList {
		return nil, false
	}
	signature, known := builtin.DateTimeMember(member.Field)
	if !known {
		return nil, false
	}
	if memberUsesTypeName(member, "DateTime", scope) {
		a.addError(member.Pos, "member '%[1]s' requires a DateTime value / 成员 '%[1]s' 需要 DateTime 值", member.Field)
		return nil, true
	}
	called := a.callTarget() == member
	if called && signature.MaxArgs == 0 {
		a.reportNonCallableMember(member)
	}
	if !called && signature.MaxArgs != 0 {
		a.addError(member.Pos, "DateTime.%s must be called / DateTime.%s 必须通过函数调用使用", member.Field, member.Field)
	}
	return a.types[signature.Result], true
}

// Built-in scalar names can be shadowed by runtime variables of the same type.
func memberUsesTypeName(member *ast.MemberExpr, typeName string, scope *Scope) bool {
	name, ok := member.Object.(*ast.Ident)
	if !ok || name.Name != typeName {
		return false
	}
	symbol := scope.LookupReadOnly(typeName)
	return symbol == nil || symbol.Kind == SymType
}

func (a *Analyzer) checkDateTimeMemberCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Object.IsListType() || member.Object.GetTypeTag() != "DateTime" {
		return nil, false
	}
	signature, known := builtin.DateTimeMember(member.Field)
	if !known || signature.MaxArgs == 0 {
		return nil, false
	}
	a.checkTimeArguments(call, scope, "DateTime", member.Field, signature)
	return a.types[signature.Result], true
}

func (a *Analyzer) checkTimeArguments(call *ast.CallExpr, scope *Scope, receiver, method string, signature builtin.TimeCall) {
	positions, issue := signature.Bind(call.Args)
	if issue.Kind != "" {
		a.reportCallBindingIssue(call, receiver+"."+method, signature.CallSignature, issue)
	}
	var types [2]*ResolvedType
	for index, argument := range call.Args {
		actual := a.checkExpr(argument.Value, scope)
		if index < len(types) {
			types[index] = actual
		}
	}
	if issue.Kind != "" {
		return
	}
	for position, index := range positions {
		if index < 0 {
			continue
		}
		argument, actual := call.Args[index], types[index]
		_, lambda := argument.Value.(*ast.LambdaExpr)
		if actual == nil && !lambda {
			continue
		}
		expected := signature.Parameters[position].Type
		if lambda || actual.Name != expected || actual.IsList || actual.Nullable {
			a.addError(argument.Value.GetPos(), "%s.%s argument %d requires non-null %s / 时间函数第 %d 个参数必须为非空 %s", receiver, method, position+1, expected, position+1, expected)
		}
	}
}
