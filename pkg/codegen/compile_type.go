package codegen

import (
	"fmt"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Data has a static concrete type. Null is not an instance of a non-null type.
// Even a statically known result must evaluate the subject and propagate errors.
func (c *compiler) compileTypeTest(expr *ast.BinaryExpr) string {
	result := inferred.ClassifyTypeTest(expr, c.typeTestInherits)
	switch result {
	case inferred.TypeTestInvalid:
		panic(&InternalCompilerError{Detail: fmt.Sprintf("%s: type test requires analyzed value and type operands", expr.Pos)})
	case inferred.TypeTestLiteralFalse:
		return "false"
	}
	return c.emitTypeTest(result, c.compileBooleanValue(expr.Left))
}

func (c *compiler) typeTestInherits(actual, target string) bool {
	return c.generator.modelInherits(c.models, actual, target)
}

func (c *compiler) compileTypeMatch(subject ast.Expr, target, value string) string {
	return c.emitTypeTest(inferred.ClassifyTypePattern(subject, target, c.typeTestInherits), value)
}

func (c *compiler) emitTypeTest(result inferred.TypeTestResult, value string) string {
	if value == "nil" {
		return "false"
	}
	if result == inferred.TypeTestIfPresent {
		return "(" + value + " != nil)"
	}
	c.write("_ = %s", value)
	if result == inferred.TypeTestAlways {
		return "true"
	}
	return "false"
}

func (g *GeneratorContext) modelInherits(models map[string]*ast.ModelDecl, actual, target string) bool {
	// A service may see only the projection of a model defined in another
	// service. Its analyzed type still describes the original inheritance.
	if g != nil && g.bindingSource != nil {
		if resolved := g.bindingSource.Types[actual]; resolved != nil {
			return resolved.ModelInherits(target)
		}
	}
	return inferred.ModelInherits(models, actual, target)
}
