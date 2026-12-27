package codegen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

// Field helpers are emitted once; row and column writers share their targets.
func (w *writeJSONContext) withFieldFunctions(g *GeneratorContext, result *semantic.Result, declarations []*ast.ModelDecl) (*GeneratorContext, string) {
	copy := *g
	copy.fieldTransforms = nil
	plan := fieldFunctionPlan{functions: collectFunctionDeclarations(result), prefix: "_luxoFieldFn"}
	var helpers []*ast.FnDecl
	for _, declaration := range declarations {
		for _, field := range declaration.Fields {
			if field.Type == nil || hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
				continue
			}
			if len(plan.functions) != 0 {
				if visible := findDirective(field.Directives, "visible"); visible != nil {
					ast.WalkExpr(visible.SingleExpression(), plan.visit)
				}
			}
			directive := findDirective(field.Directives, "transform")
			if directive == nil || !transformNeedsHelper(directive.Body, plan.functions) {
				continue
			}
			name := fmt.Sprintf("_luxoTransform%d", len(helpers))
			if copy.fieldTransforms == nil {
				copy.fieldTransforms = make(map[*ast.FieldDecl]string)
			}
			copy.fieldTransforms[field] = name
			helpers = append(helpers, fieldDirectiveFunction(field, directive, name))
		}
	}
	if len(helpers) == 0 && len(plan.targets) == 0 {
		return g, ""
	}
	if len(plan.targets) != 0 {
		w.visibleFunctions = plan.functions
		w.visibleTargets = plan.targets
	}
	var body strings.Builder
	plan.emit(&copy, &body, helpers, w.enums)
	return &copy, body.String()
}

func fieldBodyPropagatesError(body *ast.Block) bool {
	found := false
	ast.Walk(body, ast.Visitor{
		Stmt: func(statement ast.Stmt) {
			if assignment, ok := statement.(*ast.AssignStmt); ok && assignment.Op != "=" {
				found = true
			}
		},
		Expr: func(expression ast.Expr) { found = found || fieldExpressionMayFail(expression) },
	})
	return found
}

// Route checked expressions and lexical blocks through the typed compiler.
func fieldExpressionMayFail(expression ast.Expr) bool {
	switch value := expression.(type) {
	case *ast.UnaryExpr:
		method, _ := checkedIntegerNegationMethod(value)
		return value.Op == "?" || method != ""
	case *ast.BinaryExpr:
		method, _ := checkedIntegerMethod(value.Op, value.Left, value.Right)
		return method != "" || value.Left.GetTypeTag() == "Decimal" && value.Right.GetTypeTag() == "Decimal" && decimalArithmeticMethod(value.Op) != ""
	case *ast.MemberExpr:
		if _, namespace := builtinUtilityMember(value); namespace == "math" {
			return true
		}
		return checkedDurationUnit(value) != ""
	case *ast.CallExpr:
		if _, block := scopeLetBlock(value); block != nil {
			return true
		}
		if member, _ := builtinUtilityMember(value.Func); member != nil {
			return true
		}
		member, ok := value.Func.(*ast.MemberExpr)
		return ok && (member.Field == "repeat" || member.Field == "substring") && member.Object.GetTypeTag() == "String"
	}
	return false
}

func transformNeedsHelper(body *ast.Block, functions map[string]*ast.FnDecl) bool {
	found := false
	ast.WalkExprs(body, func(expression ast.Expr) {
		if found || fieldExpressionNeedsTypedTime(expression) {
			found = true
			return
		}
		switch value := expression.(type) {
		case *ast.TemplateString:
			found = true
		case *ast.CallExpr:
			if name, ok := value.Func.(*ast.Ident); ok && functions[name.Name] != nil {
				found = true
			}
		}
	})
	return found || fieldBodyPropagatesError(body)
}

type fieldFunctionPlan struct {
	functions map[string]*ast.FnDecl
	targets   map[string]string
	prefix    string
}

func (p *fieldFunctionPlan) visit(expression ast.Expr) {
	call, ok := expression.(*ast.CallExpr)
	if !ok {
		return
	}
	name, ok := call.Func.(*ast.Ident)
	if !ok || p.functions[name.Name] == nil || p.targets[name.Name] != "" {
		return
	}
	dependency := p.functions[name.Name]
	if dependency.Body == nil || hasDirective(dependency.Directives, "native") || hasDirective(dependency.Directives, "service") {
		panic(&InternalCompilerError{Detail: "field function requires unavailable runtime dependency " + name.Name})
	}
	if p.targets == nil {
		p.targets = make(map[string]string)
	}
	p.targets[name.Name] = fmt.Sprintf("%s%d%s", p.prefix, len(name.Name), name.Name)
	p.collect(dependency)
}

func (p *fieldFunctionPlan) collect(fn *ast.FnDecl) {
	ast.WalkExprs(fn.Body, p.visit)
	for _, parameter := range fn.Params {
		ast.WalkExpr(parameter.Default, p.visit)
	}
}

func (p *fieldFunctionPlan) emit(g *GeneratorContext, body *strings.Builder, helpers []*ast.FnDecl, enums map[string]bool) {
	for _, helper := range helpers {
		p.collect(helper)
	}
	names := make([]string, 0, len(p.targets))
	for name := range p.targets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		g.compileStaticFunction(body, p.functions[name], nil, enums, p.functions, p.targets, p.targets[name])
	}
	for _, helper := range helpers {
		g.compileStaticFunction(body, helper, nil, enums, p.functions, p.targets, helper.Name)
	}
}

func (g *GeneratorContext) writeFieldTransform(b *strings.Builder, field *ast.FieldDecl, source, indent string) string {
	helper := g.fieldTransforms[field]
	if helper == "" {
		return writeTransformDirectiveAt(b, field, source, indent)
	}
	name := field.Name + "Transformed"
	if !field.Type.Nullable {
		writeFieldTransformCall(b, helper, name, source, indent)
		return name
	}
	fmt.Fprintf(b, "%svar %s %s\n%sif %s != nil {\n", indent, name, resolveGoType(field.Type), indent, source)
	input := source
	output := name + "Value"
	if !field.Type.IsList {
		input = "*" + source
	}
	writeFieldTransformCall(b, helper, output, input, indent+"\t")
	if !field.Type.IsList {
		output = "&" + output
	}
	fmt.Fprintf(b, "%s\t%s = %s\n%s}\n", indent, name, output, indent)
	return name
}

func writeFieldTransformCall(b *strings.Builder, helper, target, input, indent string) {
	fmt.Fprintf(b, "%s%s, err := %s(%s)\n%sif err != nil { return err }\n", indent, target, helper, input, indent)
}

func mergeFieldFunctionImportNeeds(needs *writeJSONImportNeeds, packages generatedImports) {
	needs.strings = needs.strings || packages.has("strings")
	needs.time = needs.time || packages.has("time")
	needs.str = needs.str || packages.has("str")
	needs.uuid = needs.uuid || packages.has("uuid")
	needs.decimal = needs.decimal || packages.has("decimal")
}

func writeFieldFunctionExtraImports(b *strings.Builder, packages generatedImports) {
	writeRuntimeMathImport(b, packages)
	writeOptionalStandardImports(b, packages, "strconv", "math", "slices", "sync")
	for _, name := range []string{"errors", "convert", "lux"} {
		if packages.has(name) {
			path := "github.com/light-speak/luxo/pkg/lux"
			if name != "lux" {
				path += "/" + name
			}
			fmt.Fprintf(b, "\t%q\n", path)
		}
	}
}

// Save hooks that use the typed compiler share its error-returning ABI.
func fallibleSave(field *ast.FieldDecl) bool {
	directive := findDirective(field.Directives, "beforeSave")
	if directive == nil {
		return false
	}
	if fieldBodyPropagatesError(directive.Body) {
		return true
	}
	found := false
	ast.WalkExprs(directive.Body, func(expression ast.Expr) {
		if found || fieldExpressionNeedsTypedTime(expression) {
			found = true
			return
		}
		if call, ok := expression.(*ast.CallExpr); ok {
			if _, ok := call.Func.(*ast.Ident); ok {
				found = true
			}
		}
	})
	return found
}

func hasFallibleSave(fields []*ast.FieldDecl) bool {
	for _, field := range fields {
		if checkedSave(field) || hasDirective(field.Directives, "hash") || encryptedField(field) {
			return true
		}
	}
	return false
}

func saveBodyName(model string, field *ast.FieldDecl) string {
	return savePreparationName(model, field.Name) + "Body"
}

func (g *GeneratorContext) generateSaveFunctions(result *semantic.Result, enums map[string]bool) string {
	var body strings.Builder
	var helpers []*ast.FnDecl
	for _, file := range result.Files {
		for _, model := range file.Models {
			for _, field := range model.Fields {
				generateSavePreparation(&body, model.Name, field)
				generateHashPreparation(&body, model.Name, field)
				generateSealPreparation(&body, model.Name, field)
				if fallibleSave(field) {
					helpers = append(helpers, fieldDirectiveFunction(field, findDirective(field.Directives, "beforeSave"), saveBodyName(model.Name, field)))
				}
			}
		}
	}
	if len(helpers) == 0 {
		return body.String()
	}
	plan := fieldFunctionPlan{functions: collectFunctionDeclarations(result), prefix: "_luxoSaveFn"}
	plan.emit(g, &body, helpers, enums)
	return body.String()
}

func generateFallibleSavePreparation(b *strings.Builder, model string, field *ast.FieldDecl) {
	typ := resolveGoType(field.Type)
	fmt.Fprintf(b, "func %s(value %s) (%s, error) {\n", savePreparationName(model, field.Name), typ, typ)
	input := "value"
	if field.Type.Nullable {
		b.WriteString("\tif value == nil { return nil, nil }\n")
		if !field.Type.IsList {
			input = "*value"
		}
	}
	if field.Type.Nullable && !field.Type.IsList {
		fmt.Fprintf(b, "\tprepared, err := %s(%s)\n\tif err != nil { return nil, err }\n\treturn &prepared, nil\n}\n\n", saveBodyName(model, field), input)
		return
	}
	fmt.Fprintf(b, "\treturn %s(%s)\n}\n\n", saveBodyName(model, field), input)
}

func writeSaveFunctionImports(b *strings.Builder, packages generatedImports) {
	if packages.has("luxocrypto") {
		b.WriteString("\tluxocrypto \"github.com/light-speak/luxo/pkg/lux/crypto\"\n")
	}
	writeOptionalStandardImports(b, packages, "fmt", "strings", "strconv", "math", "slices", "sync", "regexp")
	if packages.has("errors") {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/errors\"\n")
	}
	writeRuntimeUtilityImports(b, packages)
}

func hashPreparationName(model string, field *ast.FieldDecl) string {
	return "hash" + savePreparationName(model, field.Name)
}

func generateHashPreparation(b *strings.Builder, model string, field *ast.FieldDecl) {
	if field.Type == nil || !hasDirective(field.Directives, "hash") {
		return
	}
	typ := resolveGoType(field.Type)
	fmt.Fprintf(b, "func %s(value %s) (%s,error) {\n", hashPreparationName(model, field), typ, typ)
	if field.Type.Nullable {
		b.WriteString("if value == nil { return nil,nil }\nhashed,err := luxocrypto.HashPassword(*value)\nif err != nil { return nil,err }\nreturn &hashed,nil\n}\n\n")
	} else {
		b.WriteString("return luxocrypto.HashPassword(value)\n}\n\n")
	}
}
