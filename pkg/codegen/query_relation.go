package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// Hydrate relations at the query boundary, before business mutations.
func (queries queryDemands) relations(models map[string]*ast.ModelDecl) map[ast.Expr]loadProjection {
	var selected map[ast.Expr]loadProjection
	for expr, demand := range queries {
		if !modelHasStoredRelations(models[demand.model], models) {
			continue
		}
		paths := relationBusinessPaths(demand, models)
		if demand.client || len(paths) > 0 {
			if selected == nil {
				selected = make(map[ast.Expr]loadProjection)
			}
			selected[expr] = projectionForDemand(demand, pruneSelectionPrefixes(paths))
		}
	}
	return selected
}

// A whole related value needs concrete stored fields. A leaf selection has no
// children and would erase an existing client subtree when the trees merge.
func relationBusinessPaths(demand *loadDemand, models map[string]*ast.ModelDecl) [][]string {
	var paths [][]string
	for _, path := range demand.paths {
		field := modelField(models[demand.model], path[0])
		if field == nil || field.Type == nil || models[field.Type.Name] == nil || field.Computed != nil {
			continue
		}
		target := models[demand.model]
		for _, name := range path {
			field := modelField(target, name)
			if field == nil || field.Type == nil {
				target = nil
				break
			}
			target = models[field.Type.Name]
		}
		if target == nil {
			paths = append(paths, path)
			continue
		}
		for _, field := range target.Fields {
			if field.Type != nil && field.Computed == nil && models[field.Type.Name] == nil {
				child := append([]string(nil), path...)
				paths = append(paths, append(child, field.Name))
			}
		}
	}
	return paths
}

func modelHasStoredRelations(model *ast.ModelDecl, models map[string]*ast.ModelDecl) bool {
	if model == nil {
		return false
	}
	for _, field := range model.Fields {
		if field.Type != nil && field.Computed == nil && models[field.Type.Name] != nil {
			return true
		}
	}
	return false
}

func relationQueryModel(expr ast.Expr, models map[string]*ast.ModelDecl) (string, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return "", false
	}
	name, load := directLoadModel(call)
	if !load {
		name = selectedQueryModel(call, models)
	}
	return name, modelHasStoredRelations(models[name], models)
}

func (c *compiler) compileExpr(expr ast.Expr) string {
	if c.expressionBindings != nil {
		if value, found := c.expressionBindings[expr]; found {
			return value
		}
	}
	if !c.paginate && c.pagePlan == nil && !c.pagingQuery && c.queryRelations == nil {
		return c.compileExprValue(expr)
	}
	previous := c.pagingQuery
	c.pagingQuery = c.isPagedQuery(expr)
	value := c.compileExprValue(expr)
	c.pagingQuery = previous
	if _, selected := c.queryRelations[expr]; !selected {
		return value
	}
	if _, query := relationQueryModel(expr, c.models); !query {
		return value // Local functions hydrate their own query branches.
	}
	return c.hydratedQuery(expr, value)
}

// The typed pair remains a query expression in every nullable/branch/await ABI.
// No runtime provenance map, model flag or serialization roundtrip is needed.
func (c *compiler) hydratedQuery(expr ast.Expr, value string) string {
	resultType := c.resolveQueryType(expr)
	method, goType := "", "*"+resultType.name
	if resultType.isList {
		method, goType = "List", "[]*"+resultType.name
	}
	selection := c.clientSelection
	if selection == "" {
		selection = "nil"
	}
	if projection := c.queryRelations[expr]; projection.logic != "" {
		selection = projectionSelection(projection, c.queryClient(expr))
	}
	result, failure, returned := "result, err", "nil, err", "result, nil"
	returns := goType + ", error"
	if c.isPagedQuery(expr) {
		result, failure, returned = "result, total, err", "nil, 0, err", "result, total, nil"
		returns = goType + ", int64, error"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "func() (%s) {\n%s := %s\nif err != nil { return %s }\n", returns, result, value, failure)
	present := "result != nil"
	if resultType.isList {
		present = "len(result) > 0"
	}
	fmt.Fprintf(&b, "if %s && has%sSelectedRelations(%s) {\n", present, resultType.name, selection)
	fmt.Fprintf(&b, "if err := resolve%s%sRelations(ctx, app, result, %s); err != nil { return %s }\n", resultType.name, method, selection, failure)
	fmt.Fprintf(&b, "}\nreturn %s\n}()", returned)
	return b.String()
}

func (c *compiler) functionSelection(call *ast.CallExpr) string {
	if demand := c.querySelections[call]; demand != nil {
		return projectionSelection(projectionForDemand(demand, pruneSelectionPrefixes(demand.paths)), c.queryClient(call))
	}
	if projection, selected := c.queryRelations[call]; selected && projection.logic != "" {
		return c.compiledProjectionSelection(projection)
	}
	_, selected := c.queryRelations[call]
	if c.clientSelection != "" && selected {
		return c.clientSelection
	}
	return "nil"
}
