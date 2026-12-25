package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func collectScopeAwareFunctions(functions map[string]*ast.FnDecl) map[string]bool {
	return collectFunctionRequirements(functions, func(call *ast.CallExpr) bool {
		_, load := directLoadModel(call)
		return load
	})
}

func bodyCallsScopedFunction(body *ast.Block, functions map[string]bool) bool {
	if len(functions) == 0 {
		return false
	}
	found := false
	ast.WalkExprs(body, func(expr ast.Expr) {
		found = found || callsScopedFunction(expr, functions)
	})
	return found
}

func callsScopedFunction(expr ast.Expr, functions map[string]bool) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	if name, ok := call.Func.(*ast.Ident); ok {
		return functions[name.Name]
	}
	_, load := directLoadModel(call)
	return load
}

// Scope arguments are evaluated by the query handler, outside the API body AST.
func queryScopesCallScopedFunction(api *ast.ApiDecl, models map[string]*ast.ModelDecl, inferredModel string, functions map[string]bool) bool {
	for _, directive := range api.Directives {
		if directive.Name != "scope" {
			continue
		}
		for _, argument := range directive.Args {
			name := inferred.ScopeApplicationName(argument)
			if name == "" {
				continue
			}
			model := inferredModel
			if model == "" {
				model = argument.Value.GetTypeTag()
			}
			if queryScopeMatchesModel(argument, model) && selectedScopeCallsScopedFunction(name, model, models, functions) {
				return true
			}
		}
	}
	return false
}

func selectedScopeCallsScopedFunction(name, model string, models map[string]*ast.ModelDecl, functions map[string]bool) bool {
	if model != "" {
		return modelScopeCallsScopedFunction(models[model], name, functions)
	}
	// A scope reference without analysis metadata can match any queried model.
	for _, candidate := range models {
		if modelScopeCallsScopedFunction(candidate, name, functions) {
			return true
		}
	}
	return false
}

func modelScopeCallsScopedFunction(model *ast.ModelDecl, name string, functions map[string]bool) bool {
	if model == nil {
		return false
	}
	for _, scope := range model.Scopes {
		if scope.Name == name && scopeArgumentsCallScopedFunction(scope.Expr, functions) {
			return true
		}
	}
	return false
}

func scopeArgumentsCallScopedFunction(expr ast.Expr, functions map[string]bool) bool {
	found := false
	visit := func(value ast.Expr) { found = found || callsScopedFunction(value, functions) }
	for expr != nil {
		_, args, receiver, _ := inferred.ScopeQueryModifier(expr)
		for _, argument := range args {
			if argument == nil {
				continue
			}
			ast.WalkExpr(argument.Value, visit)
			if found {
				return true
			}
		}
		expr = receiver
	}
	return false
}

// A block isolates temporary bindings from every user parameter and local.
func writeRequestScope(b *strings.Builder, indent, contextName string) {
	fmt.Fprintf(b, "%s{\n%sscopeCtx, scopeErr := dataloader.NewScope(%s)\n", indent, indent+"\t", contextName)
	fmt.Fprintf(b, "%s\tif scopeErr != nil { return scopeErr }\n", indent)
	fmt.Fprintf(b, "%s\t%s = scopeCtx\n%s}\n", indent, contextName, indent)
}

func generateRelationSelectionCheck(b *strings.Builder, modelName string, relations []Relation) {
	fmt.Fprintf(b, "func has%sSelectedRelations(fields []*selection.Field) bool {\n", modelName)
	b.WriteString("\tfor _, field := range fields {\n\t\tif field.Children == nil { continue }\n\t\tswitch field.Name {\n\t\tcase ")
	for i, relation := range relations {
		if i != 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", relation.FieldName)
	}
	b.WriteString(":\n\t\t\treturn true\n\t\t}\n\t}\n\treturn false\n}\n\n")
}

// Trace paths are framework value changes. Rebase only when tracing is active;
// ordinary relation traversal preserves the existing request scope unchanged.
func writeTraceScope(b *strings.Builder, indent string) {
	fmt.Fprintf(b, "%sif api.DebugTrace(traceCtx) != nil {\n", indent)
	writeRequestScope(b, indent+"\t", "traceCtx")
	fmt.Fprintf(b, "%s}\n", indent)
}
