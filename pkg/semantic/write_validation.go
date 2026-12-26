package semantic

import (
	"regexp/syntax"
	"strconv"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type stringLimits struct {
	minimum, maximum int64
	hasMaximum       bool
}

// Integer generation, including @serial, is checked on the stored model.
func (a *Analyzer) checkAutomaticValue(d *ast.Directive, f *ast.FieldDecl) {
	if f.Type.Name != "Int" && (f.Type.Name != "UUID" || f.Type.IsList || f.Default != nil) {
		a.addError(d.Pos, "@auto requires a non-null Int or a scalar UUID without a default / @auto 只支持无默认值的非空 Int 或标量 UUID")
	}
}

// Check declarations before generating typed validators. A skipped directive
// would otherwise make the actual write contract weaker than the source.
func (a *Analyzer) checkStringRule(d *ast.Directive, typ *ast.TypeRef, limits *stringLimits) {
	if typ.IsList {
		a.addError(d.Pos, "@%s requires a String scalar, not a list / @%s 需要 String 标量字段，不支持列表", d.Name, d.Name)
		return
	}
	if d.Name == "email" || d.Name == "notBlank" {
		return
	}
	var literal *ast.Literal
	if len(d.Args) == 1 && d.Args[0].Name == "" {
		literal, _ = d.Args[0].Value.(*ast.Literal)
	}
	if d.Name == "pattern" {
		if literal == nil || literal.Kind != token.String {
			a.addError(d.Pos, "@pattern requires a string literal / @pattern 需要字符串字面量")
		} else if _, err := syntax.Parse(literal.Value, syntax.Perl); err != nil {
			a.addError(d.Pos, "@pattern invalid regular expression / @pattern 正则表达式无效")
		}
		return
	}
	if literal == nil || literal.Kind != token.Int {
		a.addError(d.Pos, "@%s requires a non-negative integer literal / @%s 需要非负整数字面量", d.Name, d.Name)
		return
	}
	bound, err := strconv.ParseInt(literal.Value, 10, 64)
	if err != nil {
		// Numeric literal validation reports the overflow.
		return
	}
	if d.Name == "minLength" {
		limits.minimum = max(limits.minimum, bound)
	} else if !limits.hasMaximum || bound < limits.maximum {
		limits.maximum, limits.hasMaximum = bound, true
	}
	if limits.hasMaximum && limits.minimum > limits.maximum {
		a.addError(d.Pos, "@minLength exceeds @maxLength / 字符串最小长度超过最大长度")
	}
}
