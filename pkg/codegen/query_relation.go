package codegen

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// RelationLoad describes a checked query's potential relation hydration.
// Client contains source-side request selection prefixes. An empty prefix
// permits selection across the model. Indirect results have no proven query boundary.
type RelationLoad struct {
	Model    string
	At       token.Position
	Business [][]string
	Client   [][]string
	Indirect bool
}

// RelationLoadInputs holds the read-only lookup tables for one module and
// caches local selection requirements during one sequential behavior analysis.
type RelationLoadInputs struct {
	models       map[string]*ast.ModelDecl
	functions    map[string]*ast.FnDecl
	selected     map[string]bool
	selectionSet bool
}

// NewRelationLoadInputs borrows lookup tables that remain read-only during
// inspection. The inputs are private to a single behavior build.
func NewRelationLoadInputs(models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl) *RelationLoadInputs {
	return &RelationLoadInputs{models: models, functions: functions}
}

// Inspect reads the demand analysis and copies the resulting paths.
// Results follow the source traversal order.
func (inputs *RelationLoadInputs) Inspect(body *ast.Block, result *ast.TypeRef, params ...*ast.ParamDecl) []RelationLoad {
	if body == nil {
		return nil
	}
	demands := analyzeQueryDemand(body, result, inputs.models, inputs.functions, params...)
	projections := inputs.relationProjections(demands)
	if len(projections) == 0 {
		return nil
	}
	var loads []RelationLoad
	ast.WalkExprs(body, func(expr ast.Expr) {
		projection, ok := projections[expr]
		if !ok {
			return
		}
		_, direct := relationQueryModel(expr, inputs.models)
		load := RelationLoad{Model: demands[expr].model, At: expr.GetPos(), Indirect: !direct}
		for _, path := range projection.columns {
			load.Business = append(load.Business, slices.Clone(path))
		}
		if projection.client {
			load.Client = [][]string{nil}
			if projection.clientSelection != nil {
				load.Client = load.Client[:0]
				for _, path := range projection.clientSelection.paths {
					load.Client = append(load.Client, slices.Clone(path.source))
				}
			}
		}
		loads = append(loads, load)
	})
	return loads
}

func (inputs *RelationLoadInputs) relationProjections(demands queryDemands) map[ast.Expr]loadProjection {
	projections := demands.relations(inputs.models)
	for expr, demand := range demands {
		// A wrapper can carry a queried model even though the wrapper has
		// no loaders of its own. Only report a local call that receives selection.
		if inputs.models[demand.model] != nil || !demand.client && len(demand.paths) == 0 {
			continue
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			continue
		}
		name, ok := call.Func.(*ast.Ident)
		if !ok || !isCompiledLocalFunction(inputs.functions[name.Name]) || !inputs.receivesSelection(name.Name) {
			continue
		}
		if projections == nil {
			projections = make(map[ast.Expr]loadProjection)
		}
		projections[expr] = loadProjection{columns: demand.paths, client: demand.client, clientSelection: demand.clientSelection}
	}
	return projections
}

func (inputs *RelationLoadInputs) receivesSelection(name string) bool {
	if !inputs.selectionSet {
		inputs.selectionSet = true
		compiled := make(map[string]*ast.FnDecl)
		for name, fn := range inputs.functions {
			if isCompiledLocalFunction(fn) {
				compiled[name] = fn
			}
		}
		inputs.selected = collectSelectionAwareFunctions(compiled, inputs.models)
	}
	return inputs.selected[name]
}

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
		if field != nil && field.Computed != nil {
			paths = append(paths, path)
			continue
		}
		if field == nil || field.Type == nil || models[field.Type.Name] == nil {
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
	projection := c.queryRelations[expr]
	aggregates, relations := c.queryHydration(expr, resultType.name, projection)
	if !aggregates && !relations {
		return value
	}
	selection := c.clientSelection
	if selection == "" {
		selection = "nil"
	}
	if projection.logic != "" {
		selection = projectionSelection(projection, c.queryClient(expr))
	}
	method, prefix, present := "", "*", "result != nil"
	if resultType.isList {
		method, prefix, present = "List", "[]*", "len(result) > 0"
	}
	result, failure, returned, extra := "result, err", "nil, err", "result, nil", ""
	if c.isPagedQuery(expr) {
		result, failure, returned, extra = "result, total, err", "nil, 0, err", "result, total, nil", ", int64"
	}
	// Assemble each query wrapper once, including the potentially large selection.
	parts := make([]string, 0, 50)
	parts = append(parts, "func() (", prefix, resultType.name, extra, ", error) {\n", result, " := ", value,
		"\nif err != nil { return ", failure, " }\n")
	if aggregates {
		computedSelection := selection
		deferred := c.deferQueryResponseAggregates(expr, resultType.name, projection)
		if deferred {
			computedSelection = projection.logic
		} else if projection.client && selection != "nil" && selection != functionSelectionParameter {
			parts = append(parts, "fields := ", selection, "\n")
			selection, computedSelection = "fields", "fields"
		}
		parts = append(parts, "if ", present)
		if projection.client && !deferred && computedSelection != "nil" {
			parts = append(parts, " && (", computedSelection, " == nil || len(", computedSelection, ") > 0)")
		}
		parts = append(parts, " {\nif err := resolve", resultType.name, "ComputedFields(ctx, app, ")
		if resultType.isList {
			parts = append(parts, "result")
		} else {
			parts = append(parts, "[]*", resultType.name, "{result}")
		}
		parts = append(parts, ", ", computedSelection, "); err != nil { return ", failure, " }\n}\n")
	}
	if relations {
		parts = append(parts, "if ", present, " && has", resultType.name, "SelectedRelations(", selection,
			") {\nif err := resolve", resultType.name, method, "Relations(ctx, app, result, ", selection,
			"); err != nil { return ", failure, " }\n}\n")
	}
	return strings.Join(append(parts, "return ", returned, "\n}()"), "")
}

// Business reads keep their own selection when the response refreshes aggregates
// after a possible write. Relation hydration still receives the client subtree.
func (c *compiler) deferQueryResponseAggregates(expr ast.Expr, model string, projection loadProjection) bool {
	if !projection.client || c.clientSelection != "req.Select" || c.generator.writebackFields(expr) != "" {
		return false
	}
	if projection.clientSelection != nil {
		return projection.responseOnly
	}
	return c.deferAggregates && !c.inFunction && c.api != nil && c.api.ReturnType != nil && c.api.ReturnType.Name == model
}

// API response fields are resolved at encoding time. A function or writeback
// may receive additional business fields selected by its caller. Local load
// batches resolve their own aggregates before returning individual rows.
func (c *compiler) queryHydration(expr ast.Expr, model string, projection loadProjection) (aggregates, relations bool) {
	m := c.models[model]
	if !modelHasComputedAggregates(m) {
		return false, true
	}
	_, load := directLoadModel(expr)
	if projection.client && ((projection.clientSelection != nil && !projection.responseOnly) || c.clientSelection == functionSelectionParameter || c.generator.writebackFields(expr) != "") {
		return !load, true
	}
	relations = projection.client
	for _, path := range projection.columns {
		if field := modelField(m, path[0]); field != nil && field.Computed != nil {
			aggregates = !load
		} else {
			relations = true
		}
	}
	return aggregates, relations
}

func (c *compiler) functionSelection(call *ast.CallExpr) string {
	if demand := c.querySelections[call]; demand != nil {
		return c.readSelection(call, demand, projectionForDemand(demand, pruneSelectionPrefixes(demand.paths)))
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
