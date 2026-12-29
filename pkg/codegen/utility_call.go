package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

func builtinUtilityMember(expression ast.Expr) (*ast.MemberExpr, string) {
	member, ok := expression.(*ast.MemberExpr)
	if !ok {
		return nil, ""
	}
	namespace, ok := member.Object.(*ast.Ident)
	if !ok || namespace.GetTypeTag() != "" || !builtin.UtilityNamespace(namespace.Name) {
		return nil, ""
	}
	return member, namespace.Name
}

func (c *compiler) compileUtilityCall(call *ast.CallExpr) (string, bool) {
	member, namespace := builtinUtilityMember(call.Func)
	if member == nil {
		return "", false
	}
	if _, local := c.vars[namespace]; local {
		return "", false
	}
	signature, found := builtin.UtilityMethod(namespace, member.Field)
	if !found || member.SafeCall || len(call.TypeArgs) != 0 || len(call.Args) != signature.Count {
		panic(&InternalCompilerError{Detail: fmt.Sprintf("%s: unvalidated %s.%s call", call.Pos, namespace, member.Field)})
	}
	if namespace == "convert" {
		argument := call.Args[0].Value
		value := c.compileMaterializedValue(argument, nil)
		if argument.IsListType() && signature.Arguments[0] == builtin.Stringable {
			source := argument.GetTypeTag()
			switch source {
			case "Int":
				return "convert.IntegerListToString(" + value + ")", true
			case "Float":
				return "convert.FloatListToString(" + value + ")", true
			}
			return "convert.ListToString(" + value + ", func(v " + mapBaseType(source) + ") string { return " + c.utilityToString(source, "v") + " })", true
		}
		expression, fallible := c.utilityConversion(member.Field, signature, argument.GetTypeTag(), value)
		if signature.Try && fallible {
			return "convert.Nullable(" + expression + ")", true
		}
		if signature.Try {
			return "new(" + expression + ")", true
		}
		if fallible {
			return c.compileCheckedConversion(expression), true
		}
		return expression, true
	}
	return c.compileUtilityMath(call, member.Field, signature), true
}

func (c *compiler) compileUtilityMath(call *ast.CallExpr, field string, signature builtin.UtilityCall) string {
	name := str.Capitalize(field)
	switch name {
	case "Nan":
		name = "NaN"
	case "Fma":
		name = "FMA"
	}
	target := "math." + name
	if signature.Runtime {
		target = "luxomath." + name
	}
	var arguments [3]string
	lastEffect := c.lastEffectfulArgument(call.Args)
	for index, argument := range call.Args {
		value := c.compileMaterializedValue(argument.Value, nil)
		if index < lastEffect {
			value = c.captureExpressionValue(argument.Value, value, c.goTypeForExpr(argument.Value))
		}
		switch signature.Arguments[index] {
		case builtin.Number:
			if isIntScalar(argument.Value) {
				value = "float64(" + value + ")"
			}
		case builtin.GoInteger:
			value = "int(" + value + ")"
		}
		arguments[index] = value
	}
	expression := target + "(" + strings.Join(arguments[:len(call.Args)], ", ") + ")"
	if !signature.Runtime && signature.Result == "Int" {
		return "int64(" + expression + ")"
	}
	return expression
}

func (c *compiler) utilityConversion(field string, signature builtin.UtilityCall, source, value string) (string, bool) {
	name := str.Capitalize(field)
	if name == "StringToInt" || name == "StringToFloat" {
		return "convert." + name + "(" + value + ")", true
	}
	if name == "IntToString" || name == "BoolToString" || name == "FloatToString" {
		return "convert." + name + "(" + value + ")", false
	}
	switch signature.Result {
	case "Int":
		return utilityToInt(source, value)
	case "Float":
		return utilityToFloat(source, value)
	case "Boolean":
		return utilityToBool(source, value)
	case "String":
		return c.utilityToString(source, value), false
	default:
		panic(&InternalCompilerError{Detail: "unvalidated conversion result " + signature.Result})
	}
}

func utilityToInt(source, value string) (string, bool) {
	switch source {
	case "String":
		return "convert.StringToInt(" + value + ")", true
	case "Float":
		return "convert.FloatToInt(" + value + ")", true
	case "Boolean":
		return "convert.BoolToInt(" + value + ")", false
	default:
		return "int64(" + value + ")", false
	}
}

func utilityToFloat(source, value string) (string, bool) {
	switch source {
	case "String":
		return "convert.StringToFloat(" + value + ")", true
	case "Float":
		return "convert.FiniteFloat(" + value + ")", true
	case "Boolean":
		return "float64(convert.BoolToInt(" + value + "))", false
	default:
		return "float64(" + value + ")", false
	}
}

func utilityToBool(source, value string) (string, bool) {
	switch source {
	case "String":
		return "strconv.ParseBool(" + value + ")", true
	case "Boolean":
		return value, false
	default:
		return "(" + value + " != 0)", false
	}
}

func (c *compiler) utilityToString(source, value string) string {
	switch source {
	case "String":
		return value
	case "Int":
		return "convert.IntToString(" + value + ")"
	case "Float":
		return "strconv.FormatFloat(" + value + ", 'g', -1, 64)"
	case "Boolean":
		return "convert.BoolToString(" + value + ")"
	case "Bytes":
		return "convert.IntegerListToString(" + value + ")"
	case "DateTime", "Duration", "UUID", "Decimal":
		return "(" + value + ").String()"
	default:
		if c.enums[source] {
			return "string(" + value + ")"
		}
		panic(&InternalCompilerError{Detail: "unvalidated toString operand " + source})
	}
}

func (c *compiler) compileCheckedConversion(expression string) string {
	c.resultTmp++
	value := fmt.Sprintf("_converted%d", c.resultTmp)
	c.write("%s, err := %s", value, expression)
	c.writeErrorGuard()
	return value
}
