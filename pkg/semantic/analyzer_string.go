package semantic

import (
	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
)

func (a *Analyzer) checkStringCallArguments(call *ast.CallExpr, argumentTypes []*ResolvedType) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Object.IsListType() || member.Object.GetTypeTag() != "String" {
		return
	}
	signature, found := builtin.StringMethod(member.Field)
	if !found {
		return
	}
	positions, issue := signature.Bind(call.Args)
	if issue.Kind != "" {
		a.reportCallBindingIssue(call, "String."+member.Field, signature, issue)
		return
	}
	for position, index := range positions {
		if index < 0 {
			continue
		}
		argument := call.Args[index]
		actual := argumentTypes[index]
		_, lambda := argument.Value.(*ast.LambdaExpr)
		if actual == nil && !lambda {
			continue
		}
		expected := signature.Parameters[position].Type
		if lambda || actual.Name != expected || actual.IsList || actual.Nullable {
			a.addError(argument.Value.GetPos(), "String.%s argument %d requires non-null %s / String.%s 第 %d 个参数必须为非空 %s", member.Field, position+1, expected, member.Field, position+1, expected)
		}
	}
}

func (a *Analyzer) reportCallBindingIssue(call *ast.CallExpr, name string, signature builtin.CallSignature, issue builtin.CallBindingIssue) {
	switch issue.Kind {
	case "count":
		obtained := len(call.Args)
		switch {
		case signature.MinArgs != signature.MaxArgs:
			a.addError(call.Pos, "%[1]s expects %[2]d..%[3]d arguments, got %[4]d / %[1]s 需要 %[2]d 到 %[3]d 个参数，实际收到 %[4]d 个", name, signature.MinArgs, signature.MaxArgs, obtained)
		case signature.MaxArgs == 1:
			a.addError(call.Pos, "%[1]s expects 1 argument, got %[2]d / %[1]s 需要 1 个参数，实际收到 %[2]d 个", name, obtained)
		default:
			a.addError(call.Pos, "%[1]s expects %[2]d arguments, got %[3]d / %[1]s 需要 %[2]d 个参数，实际收到 %[3]d 个", name, signature.MaxArgs, obtained)
		}
	case "positional after named":
		a.addError(call.Pos, "%[1]s has a positional after named argument / %[1]s 的位置参数必须写在具名参数之前", name)
	case "duplicate":
		a.addError(call.Pos, "%[1]s has duplicate argument %[2]q / %[1]s 的参数 %[2]q 重复", name, issue.Name)
	case "missing":
		a.addError(call.Pos, "%[1]s is missing argument %[2]q / %[1]s 缺少参数 %[2]q", name, issue.Name)
	default:
		a.addError(call.Pos, "%[1]s has unknown argument %[2]q / %[1]s 有未知参数 %[2]q", name, issue.Name)
	}
}
