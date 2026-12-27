package codegen

import (
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

// Field directives have an inline emitter separate from ordinary calls.
func compileFieldJSONCall(call *ast.CallExpr, method, field string) string {
	if len(call.Args) != 1 || call.Args[0] == nil {
		return ""
	}
	value := "nil"
	if argument := call.Args[0].Value; !isNullLiteral(argument) {
		value = compileFieldExpr(argument, field)
		if value == "" {
			return ""
		}
	}
	return "json." + str.Capitalize(method) + "(" + value + ")"
}
