package codegen

import (
	"fmt"
	"maps"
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
	return visitQueryScopes(api, models, inferredModel, func(scope *ast.ScopeDecl) bool {
		return visitScopeValues(scope, func(value ast.Expr) bool {
			found := false
			ast.WalkExpr(value, func(expr ast.Expr) { found = found || callsScopedFunction(expr, functions) })
			return found
		})
	})
}

func visitQueryScopes(api *ast.ApiDecl, models map[string]*ast.ModelDecl, inferredModel string, visit func(*ast.ScopeDecl) bool) bool {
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
			if queryScopeMatchesModel(argument, model) && visitSelectedScope(name, model, models, visit) {
				return true
			}
		}
	}
	return false
}

func visitSelectedScope(name, model string, models map[string]*ast.ModelDecl, visit func(*ast.ScopeDecl) bool) bool {
	if model != "" {
		return visitModelScope(models[model], name, visit)
	}
	// A scope reference without analysis metadata can match any queried model.
	for _, candidate := range models {
		if visitModelScope(candidate, name, visit) {
			return true
		}
	}
	return false
}

func visitModelScope(model *ast.ModelDecl, name string, visit func(*ast.ScopeDecl) bool) bool {
	if model == nil {
		return false
	}
	for _, scope := range model.Scopes {
		if scope.Name == name && visit(scope) {
			return true
		}
	}
	return false
}

// Only modifier values are executable expressions. The modifier names
// themselves can coincide with user functions.
func visitScopeValues(scope *ast.ScopeDecl, visit func(ast.Expr) bool) bool {
	expr := scope.Expr
	for expr != nil {
		_, args, receiver, _ := inferred.ScopeQueryModifier(expr)
		for _, argument := range args {
			if argument == nil {
				continue
			}
			if visit(argument.Value) {
				return true
			}
		}
		expr = receiver
	}
	return false
}

type scopeReadPlan struct {
	queries   queryDemands
	relations map[ast.Expr]loadProjection
	loads     map[*ast.NamedArg]loadProjection
}

// Scope arguments run outside any handler body. Share this read plan with
// callers inspecting the generated queries, without inheriting handler locals.
func scopeQueryDemands(scope *ast.ScopeDecl, sources querySources, writes *loadWritebacks) queryDemands {
	models, functions := sources.models, sources.functions
	var result queryDemands
	shared := false
	visitScopeValues(scope, func(value ast.Expr) bool {
		var queries queryDemands
		if writes != nil {
			queries = writes.scopes[value]
		}
		if queries == nil {
			found := false
			ast.WalkExpr(value, func(expr ast.Expr) {
				if call, ok := expr.(*ast.CallExpr); ok && !found {
					found = selectedQuerySource(call, models, functions) != ""
				}
			})
			if !found {
				return false
			}
			body := &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: value}}}
			queries = aggregateSites(nil).analyzeQueries(body, nil, sources)
		}
		if len(result) == 0 {
			result = queries
			shared = true
		} else {
			if shared {
				result = maps.Clone(result)
				shared = false
			}
			maps.Copy(result, queries)
		}
		return false
	})
	return result
}

// Each bound scope owns its query expressions even when several handlers apply it.
func (c *compiler) scopeReads(scope *ast.ScopeDecl) scopeReadPlan {
	state := c.generator.scopeExpansion
	if plan, ok := state.reads[scope]; ok {
		return plan
	}
	queries := scopeQueryDemands(scope, c.generator.querySources(c.models, c.functions), c.generator.queryWritebacks)
	if len(queries) == 0 {
		return scopeReadPlan{}
	}
	plan := scopeReadPlan{queries: queries}
	plan.relations = plan.queries.relations(c.models)
	for expr, demand := range plan.queries {
		if _, load := directLoadModel(expr); !load {
			continue
		}
		call := expr.(*ast.CallExpr)
		if len(call.Args) != 0 {
			if plan.loads == nil {
				plan.loads = make(map[*ast.NamedArg]loadProjection)
			}
			plan.loads[call.Args[0]] = projectionForDemand(demand, pruneSelectionPrefixes(demand.paths))
		}
	}
	if state.reads == nil {
		state.reads = make(map[*ast.ScopeDecl]scopeReadPlan)
	}
	state.reads[scope] = plan
	return plan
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
