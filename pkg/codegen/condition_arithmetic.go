package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

func conditionHasCheckedArithmetic(expression ast.Expr) bool {
	found := false
	ast.WalkExpr(expression, func(value ast.Expr) {
		found = found || fieldExpressionMayFail(value)
	})
	return found
}

// Check both requirements during the same walk. A literal has no dependencies.
func visibleConditionRequirements(expression ast.Expr) (typed, identity bool) {
	if _, literal := expression.(*ast.Literal); literal {
		return false, false
	}
	ast.WalkExpr(expression, func(value ast.Expr) {
		typed = typed || visibleExpressionNeedsCompiler(value)
		if member, ok := value.(*ast.MemberExpr); ok && isIdentityMember(member) {
			identity = true
		}
	})
	return typed, identity
}

// Only direct comparisons and simple Boolean operations can use the inline
// condition writer. Nested expressions need the same lowering as a function.
func visibleExpressionNeedsCompiler(value ast.Expr) bool {
	switch e := value.(type) {
	case *ast.WhenExpr, *ast.ElvisExpr, *ast.TemplateString, *ast.ListExpr, *ast.RangeExpr:
		return true
	case *ast.CallExpr:
		if e.GetTypeTag() != "" {
			return true
		}
	case *ast.MemberExpr:
		if isVisibleDateTimeClaim(e) || needsTypedConditionClaim(e) {
			return true
		}
		if !e.EnumConstant && !isIdentityMember(e) && e.GetTypeTag() != "" {
			return true
		}
	case *ast.BinaryExpr:
		if e.Op == "in" || e.Op == "is" {
			return true
		}
	}
	return fieldExpressionMayFail(value) || fieldExpressionNeedsTypedTime(value)
}

func isVisibleDateTimeClaim(member *ast.MemberExpr) bool {
	return member.GetTypeTag() == "DateTime" && !member.IsListType() && !member.IsNullable() && isIdentityMember(member)
}

// Retain the direct reader for simple scalar conditions. Complex claims use
// the same typed read and optional-value rules as expressions in an API body.
func needsTypedConditionClaim(member *ast.MemberExpr) bool {
	if !isIdentityMember(member) {
		return false
	}
	if member.IsNullable() || member.IsListType() {
		return true
	}
	switch member.GetTypeTag() {
	case "", "Int", "Float", "String", "Boolean", "Duration", "DateTime":
		return false
	default:
		return !member.IsEnumType()
	}
}

func (c *compiler) typedConditionClaim(member *ast.MemberExpr) string {
	var body strings.Builder
	sub := compiler{
		b: &body, indent: "\t", inFunction: true, functionResult: c.valueTypeRef(member),
		generator: c.generator, models: c.models, types: c.types, enums: c.enums,
	}
	value := sub.compileIdentityField(member)
	return "api.ReadConditionValue(&_identity, func(identity auth.Claims) (_value " +
		compiledFunctionGoType(sub.functionResult, c.models) + ", _err error) {\n" +
		body.String() + "\treturn " + value + ", nil\n})"
}

// Reuse ordinary typed lowering and its short-circuit/error boundaries. Only
// condition leaves differ: claims, event fields and prepared parameters.
func compileCheckedCondition(expression ast.Expr, leaf func(ast.Expr) (string, bool), identityReader string) string {
	return compileConditionWithCompiler(&compiler{}, expression, leaf, identityReader)
}

func compileConditionWithCompiler(c *compiler, expression ast.Expr, leaf func(ast.Expr) (string, bool), identityReader string) string {
	var bindings map[ast.Expr]string
	ast.WalkExpr(expression, func(value ast.Expr) {
		switch value.(type) {
		case *ast.Ident, *ast.MemberExpr:
			if code, ok := leaf(value); ok {
				if value.GetTypeTag() == "Duration" && !value.IsListType() && !value.IsNullable() {
					code = "time.Duration(" + code + ")"
				}
				if bindings == nil {
					bindings = make(map[ast.Expr]string)
				}
				bindings[value] = code
			}
		}
	})
	var body strings.Builder
	c.b, c.indent, c.inFunction = &body, "\t", true
	c.functionResult, c.expressionBindings = &ast.TypeRef{Name: "Boolean"}, bindings
	value := c.compileExpr(expression)
	const header = "func() (_value bool, _err error) {\n"
	if identityReader != "" {
		return header + "\t_identity := " + identityReader + "\n" + body.String() + "\treturn _identity.Allowed(" + value + "), nil\n}()"
	}
	return header + body.String() + "\treturn " + value + ", nil\n}()"
}

func compileCheckedVisibleCondition(expression ast.Expr, enums map[string]bool, reader string) string {
	return compileVisibleWithCompiler(&compiler{enums: enums}, expression, enums, reader)
}

func compileVisibleWithCompiler(c *compiler, expression ast.Expr, enums map[string]bool, reader string) string {
	c.bindings = c.scopeBindings(expression)
	identity := "buf.Identity"
	if reader != "" {
		identity = "_identity"
	}
	return compileConditionWithCompiler(c, expression, func(value ast.Expr) (string, bool) {
		// Keep local identifiers under the compiler's lexical name bindings.
		member, ok := value.(*ast.MemberExpr)
		if !ok {
			return "", false
		}
		if needsTypedConditionClaim(member) {
			return c.typedConditionClaim(member), true
		}
		code := compileVisibleCondition(value, enums, identity)
		return code, code != ""
	}, reader)
}

func writeVisibleConditionAt(b *strings.Builder, field *ast.FieldDecl, enums map[string]bool, indent string) string {
	return writeVisibleConditionPlanAt(b, compileVisibleDirectivePlan(field, enums), indent)
}

func writeVisibleConditionPlanAt(b *strings.Builder, plan visibleConditionPlan, indent string) string {
	if !plan.fallible {
		return plan.code
	}
	b.WriteString(indent + "_visible, _visibleErr := " + plan.code + "\n")
	b.WriteString(indent + "if _visibleErr != nil { return _visibleErr }\n")
	return "_visible"
}

// Typed visibility plans belong to this generated file, never to a shared generator.
// Copy configuration by value; own one compiler context only when a typed condition needs it.
type writeJSONContext struct {
	GeneratorContext
	enums            map[string]bool
	typedVisible     map[*ast.FieldDecl]visibleConditionPlan
	typedGenerator   *GeneratorContext
	visibleFunctions map[string]*ast.FnDecl
	visibleTargets   map[string]string
	embeddedOutput   map[*ast.FieldDecl]embeddedOutputPolicy
	embeddedModels   map[string]string
}

type visibleConditionPlan struct {
	code     string
	fallible bool
}

func (w *writeJSONContext) prepareVisibleCondition(field *ast.FieldDecl, directive *ast.Directive, usesIdentity bool) visibleConditionPlan {
	if plan, ok := w.typedVisible[field]; ok {
		return plan
	}
	reader := ""
	if usesIdentity {
		reader = "api.NewIdentityReader(buf.Identity)"
		if directive.AuthSubject != "" {
			reader = fmt.Sprintf("api.NewIdentityReaderForSubject(buf.Identity, %q)", directive.AuthSubject)
		}
	}
	if w.typedGenerator == nil {
		generation := w.GeneratorContext
		w.typedGenerator = &generation
	}
	c := &compiler{
		generator: w.typedGenerator, models: w.modelDeclarations, enums: w.enums,
		functions: w.visibleFunctions, staticFunctions: w.visibleTargets,
	}
	plan := visibleConditionPlan{code: compileVisibleWithCompiler(c, directive.SingleExpression(), w.enums, reader), fallible: true}
	if w.typedVisible == nil {
		w.typedVisible = make(map[*ast.FieldDecl]visibleConditionPlan)
	}
	w.typedVisible[field] = plan
	return plan
}

func (w *writeJSONContext) writeVisibleConditionAt(b *strings.Builder, field *ast.FieldDecl, enums map[string]bool, indent string) string {
	if w.typedVisible != nil {
		if plan, ok := w.typedVisible[field]; ok {
			return writeVisibleConditionPlanAt(b, plan, indent)
		}
	}
	return writeVisibleConditionAt(b, field, enums, indent)
}
