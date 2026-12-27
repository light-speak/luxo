package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestRejectTypedUtilityAST(t *testing.T) {
	a := newAnalyzer()
	call := &ast.CallExpr{
		Func:     &ast.MemberExpr{Object: &ast.Ident{Name: "math"}, Field: "random"},
		TypeArgs: []*ast.TypeRef{{Name: "Int"}},
	}
	if _, handled := a.checkUtilityCall(call, a.scope); !handled || len(a.errors) != 1 {
		t.Fatalf("unvalidated type arguments: %+v", a.errors)
	}
}

func TestUtilityCallSignatures(t *testing.T) {
	for _, expr := range []string{
		"convert.toInt()", "convert.toFloat([])", "convert.toBool(null)",
		"convert.tryInt(\"1\", \"2\")", "convert.toString(Field { value: 1 })",
		"convert.unknown(1)", "math.unknown(1)", "math.clamp(1, 2)", "math.abs(\"2\")",
		"math.pow(base: 2, exp: 3)", "convert.toInt(value: \"1\")", "math.abs",
		"math.max([1], 2)", "math.abs<Int>(1)", "math.random(1)", "math?.abs(1)", "convert.toInt",
	} {
		t.Run(expr, func(t *testing.T) {
			result := analyze(t, "type Field { value: Int } fn sample(): Int { val unused = "+expr+" return 0 }")
			if len(result.Errors) == 0 {
				t.Fatal("invalid utility expression was accepted")
			}
		})
	}
	expectNoErrors(t, analyze(t, `
type Value { pi: Float name: String }
fn shadow(math: Value, convert: Value): Float { val name = convert.name return math.pi }
fn circle(radius: Float): Float { return math.pi * math.pow(radius, 2) }
fn valid(value: String, limit: Int): Int {
  val parsed = convert.toInt(value)
  val fallback = convert.tryInt(value) ?: 0
  val clamped = math.clamp(convert.toFloat(parsed), 0, limit)
  return fallback
}
`))
}
