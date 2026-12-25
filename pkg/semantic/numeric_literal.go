package semantic

import (
	"math"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/arith"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type rangeEndpoint struct {
	integer  int64
	floating float64
}

func (a *Analyzer) checkRangeDirective(d *ast.Directive, field *ast.TypeRef) {
	if field.IsList || field.Name != "Int" && field.Name != "Float" {
		a.addError(d.Pos, "@range can only be used on numeric scalar fields (Int or Float) / @range 只能用于 Int 或 Float 标量字段")
		return
	}
	if len(d.Args) != 2 || !positionalRangeEndpoint(d.Args[0]) || !positionalRangeEndpoint(d.Args[1]) {
		a.addError(d.Pos, "@range requires exactly two positional endpoints / @range 需要两个位置参数作为端点")
		return
	}
	lower, lowerOK := a.checkRangeEndpoint(d.Args[0].Value, field.Name)
	upper, upperOK := a.checkRangeEndpoint(d.Args[1].Value, field.Name)
	if !lowerOK || !upperOK {
		return
	}
	reversed := lower.floating > upper.floating
	if field.Name == "Int" {
		reversed = lower.integer > upper.integer
	}
	if reversed {
		a.addError(d.Pos, "@range lower endpoint must not exceed the upper endpoint / @range 下界不能大于上界")
	}
}

func positionalRangeEndpoint(argument *ast.NamedArg) bool {
	return argument != nil && argument.Name == "" && argument.Value != nil
}

func (a *Analyzer) checkRangeEndpoint(expression ast.Expr, fieldType string) (rangeEndpoint, bool) {
	literal, negations := rangeSignedLiteral(expression)
	if literal != nil && literal.Kind == token.Int {
		value, ok := a.checkRangeIntEndpoint(expression, literal, negations)
		return rangeEndpoint{integer: value, floating: float64(value)}, ok
	}
	if literal != nil && literal.Kind == token.Float && fieldType == "Float" {
		value, ok := a.validateFloatLiteral(literal)
		if negations%2 != 0 {
			value = -value
		}
		return rangeEndpoint{floating: value}, ok
	}
	if fieldType == "Int" {
		a.addError(expression.GetPos(), "@range requires Int literal endpoints for an Int field / Int 字段的 @range 端点必须是 Int 字面量")
	} else {
		a.addError(expression.GetPos(), "@range requires Int or Float literal endpoints for a Float field / Float 字段的 @range 端点必须是 Int 或 Float 字面量")
	}
	return rangeEndpoint{}, false
}

func rangeSignedLiteral(expression ast.Expr) (*ast.Literal, int) {
	negations := 0
	for unary, ok := expression.(*ast.UnaryExpr); ok; unary, ok = expression.(*ast.UnaryExpr) {
		if unary.Op != "-" {
			return nil, 0
		}
		negations++
		expression = unary.Value
	}
	literal, _ := expression.(*ast.Literal)
	return literal, negations
}

func (a *Analyzer) checkRangeIntEndpoint(expression ast.Expr, literal *ast.Literal, negations int) (int64, bool) {
	// The innermost minus may form MinInt64. Any later minus would overflow it.
	constant, ok := integralConstantLiteral(literal, negations != 0)
	if !ok {
		a.addError(literal.Pos, "Int literal must fit its Int64 range / Int 字面量必须在对应的 Int64 范围内")
		return 0, false
	}
	if negations > 1 && constant.value == math.MinInt64 {
		a.addError(expression.GetPos(), "constant Int arithmetic fails: %s / 常量 Int 运算失败：%s", arith.ErrOverflow, arith.ErrOverflow)
		return 0, false
	}
	if negations > 0 && negations%2 == 0 {
		return -constant.value, true
	}
	return constant.value, true
}

func signedIntegralLiteral(expression *ast.UnaryExpr) (*ast.Literal, bool) {
	if expression.Op != "-" {
		return nil, false
	}
	literal, ok := expression.Value.(*ast.Literal)
	return literal, ok && (literal.Kind == token.Int || literal.Kind == token.Duration)
}

func (a *Analyzer) integralLiteralType(literal *ast.Literal, negate bool) *ResolvedType {
	value := literal.Value
	if len(value) > 0 && (value[0] == '-' || value[0] == '+') {
		negate = negate != (value[0] == '-')
		value = value[1:]
	}
	limit := uint64(math.MaxInt64)
	if negate {
		limit++
	}
	kind := "Int"
	if literal.Kind == token.Duration {
		kind = "Duration"
		var unit uint64
		value, unit = durationLiteralMagnitude(value)
		if unit == 0 {
			value = ""
		} else {
			limit /= unit
		}
	}
	magnitude, err := strconv.ParseUint(value, 10, 64)
	if err != nil || magnitude > limit {
		a.addError(literal.Pos, "%s literal must fit its Int64 range / %s 字面量必须在对应的 Int64 范围内", kind, kind)
	}
	return a.types[kind]
}

func durationLiteralMagnitude(value string) (string, uint64) {
	if strings.HasSuffix(value, "ms") {
		return value[:len(value)-2], 1_000_000
	}
	if len(value) < 2 {
		return "", 0
	}
	var unit uint64
	switch value[len(value)-1] {
	case 's':
		unit = 1_000_000_000
	case 'm':
		unit = 60_000_000_000
	case 'h':
		unit = 3_600_000_000_000
	case 'd':
		unit = 86_400_000_000_000
	}
	return value[:len(value)-1], unit
}

// Defaults and directive arguments do not use ordinary expression checking.
// A literal directly beneath '-' may use the extra magnitude of Int64.min.
func (a *Analyzer) checkNumericLiteralTree(expression ast.Expr) {
	var signed *ast.Literal
	ast.WalkExpr(expression, func(value ast.Expr) {
		if unary, ok := value.(*ast.UnaryExpr); ok {
			if literal, ok := signedIntegralLiteral(unary); ok {
				a.integralLiteralType(literal, true)
				signed = literal
			}
		}
		if literal, ok := value.(*ast.Literal); ok {
			if literal == signed {
				signed = nil
				return
			}
			switch literal.Kind {
			case token.Int, token.Duration:
				a.integralLiteralType(literal, false)
			case token.Float:
				a.validateFloatLiteral(literal)
			}
		}
	})
	a.checkIntegerConstantTree(expression)
}
