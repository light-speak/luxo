package codegen

import (
	"fmt"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

func isTimeNamespaceMember(member *ast.MemberExpr) bool {
	name, ok := member.Object.(*ast.Ident)
	return ok && name.Name == "time" && name.GetTypeTag() == ""
}

// A user declaration with the same name has a bound callee type.
func builtinClockAlias(name *ast.Ident) bool {
	return name.GetTypeTag() == "" && (name.Name == "now" || name.Name == "today")
}

func dateTimeValueMember(member *ast.MemberExpr) (builtin.TimeCall, bool) {
	if member.Object.GetTypeTag() != "DateTime" || member.Object.IsListType() || member.DeclaredField {
		return builtin.TimeCall{}, false
	}
	return builtin.DateTimeMember(member.Field)
}

func fieldExpressionNeedsTypedTime(expression ast.Expr) bool {
	switch value := expression.(type) {
	case *ast.MemberExpr:
		if _, known := dateTimeValueMember(value); known {
			return true
		}
		if isTimeNamespaceMember(value) {
			_, known := builtin.TimeFunction(value.Field)
			return known
		}
	case *ast.CallExpr:
		name, ok := value.Func.(*ast.Ident)
		return ok && builtinClockAlias(name)
	}
	return false
}

func (c *compiler) compileTimeNamespaceCall(call *ast.CallExpr) string {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || !isTimeNamespaceMember(member) || c.vars["time"].name != "" {
		return ""
	}
	signature, known := builtin.TimeFunction(member.Field)
	if !known {
		panic(&InternalCompilerError{Detail: fmt.Sprintf("%s: unvalidated time.%s call", call.Pos, member.Field)})
	}
	positions, issue := signature.Bind(call.Args)
	if issue.Kind != "" || call.TypeArgs != nil || member.SafeCall {
		panic(&InternalCompilerError{Detail: fmt.Sprintf("%s: invalid time.%s arguments", call.Pos, member.Field)})
	}
	if member.Field == "now" {
		return "time.Now()"
	}
	if member.Field == "parse" {
		text := c.compileMaterializedValue(call.Args[0].Value, nil)
		text = c.captureExpressionValue(call.Args[0].Value, text, "string")
		layout := c.compileMaterializedValue(call.Args[1].Value, nil)
		if positions[0] != 0 {
			text, layout = layout, text
		}
		return c.compileCheckedTimeCall("time.ParseInLocation("+layout+", "+text+", time.UTC)", "time.parse", "date does not match the supplied layout")
	}
	start := call.Args[0].Value
	value := c.compileMaterializedValue(start, nil)
	if member.Field == "since" {
		// Since samples the clock after evaluating the supplied start time.
		value = c.captureExpressionValue(start, value, "time.Time")
		return c.compileCheckedTimeCall("lux.DateTimeDifference(time.Now(), "+value+")", "time.since", "duration is outside the Int64 nanosecond range")
	}
	return c.compileCheckedTimeCall("lux.DateTimeDifference("+value+", time.Now())", "time.until", "duration is outside the Int64 nanosecond range")
}

func (c *compiler) compileCheckedTimeCall(call, operation, message string) string {
	c.resultTmp++
	name := fmt.Sprintf("_timeValue%d", c.resultTmp)
	c.write("%s, %sErr := %s", name, name, call)
	c.write("if %sErr != nil {", name)
	c.writeErrorReturn("\t", fmt.Sprintf(`errors.BadRequest.WithData(&errors.ParamError{Param: %q, Error: %q}).WithCause(%sErr)`, operation, message, name))
	c.write("}")
	return name
}

func (c *compiler) compileDateTimeCall(call *ast.CallExpr) string {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return ""
	}
	signature, known := dateTimeValueMember(member)
	if !known || signature.MaxArgs == 0 {
		return ""
	}
	if _, issue := signature.Bind(call.Args); issue.Kind != "" || call.TypeArgs != nil {
		panic(&InternalCompilerError{Detail: fmt.Sprintf("%s: invalid DateTime.%s arguments", call.Pos, member.Field)})
	}
	receiver := c.compileMaterializedValue(member.Object, nil)
	argument := call.Args[0].Value
	if expressionNeedsOrderedEvaluation(argument) {
		receiver = c.captureExpressionValue(member.Object, receiver, "time.Time")
	}
	value := c.compileMaterializedValue(argument, nil)
	if member.Field == "sub" {
		return compileDateOffset(receiver, value, "-")
	}
	return "(" + receiver + ")." + str.Capitalize(member.Field) + "(" + value + ")"
}

func (c *compiler) compileDateTimeProperty(member *ast.MemberExpr) string {
	if signature, known := dateTimeValueMember(member); !known || signature.MaxArgs != 0 {
		return ""
	}
	value := c.compileMaterializedValue(member.Object, nil)
	return "int64((" + value + ")." + str.Capitalize(member.Field) + "())"
}
