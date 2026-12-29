package codegen

import (
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
)

// Only model values that flow from a read into a response need refreshing.
// A scalar copied from a model remains the value observed by the function.
type responseAggregate struct {
	path   []string
	fields []responseAggregateField
}

type aggregatePlanner struct {
	generationTypes
	functions map[string]*ast.FnDecl
	root      *ast.TypeRef
	paths     []responseAggregate
	memo      map[*ast.FnDecl][]responseAggregate
	inHelper  bool
	recursive bool
	replaying bool
}

// One API may return an explicitly populated snapshot on one branch and a
// stored model on another. Recompute only paths sourced from the latter.
type aggregateSites map[ast.Expr]map[*loadDemand]*loadDemand

func (s aggregateSites) record(result ast.Expr, d *loadDemand, source, response []string) {
	site := s[result]
	if site == nil {
		site = make(map[*loadDemand]*loadDemand)
		s[result] = site
	}
	if site[d] == nil {
		site[d] = &loadDemand{model: d.model}
	}
	site[d].addClientPath(source, response)
}

type aggregateResponsePlan struct {
	bindings *strings.Builder
	reads    map[string]string
	returns  map[ast.Expr][]responseAggregate
	helpers  map[*ast.FnDecl][]responseAggregate
	current  []responseAggregate
}

func (c *compiler) planAPIQueries() {
	var sites aggregateSites
	result := c.api.ReturnType
	if plan := c.generator.bindingPlan; result != nil && (plan == nil || len(plan.computed) != 0) {
		container := c.generationTypes().aggregateResponseContainer(result.Name)
		if container || modelHasComputedAggregates(c.models[result.Name]) {
			c.deferAggregates = c.mayChangeQueryState(c.api.Body, nil)
			if container && c.deferAggregates {
				sites = make(aggregateSites)
			}
		}
	}
	c.querySelections = sites.analyzeQueries(c.api.Body, result, c.generator.querySources(c.models, c.functions))
	c.generator.queryWritebacks.merge(c.api.Body, c.querySelections, c.models)
	// Finish per-read decisions before taking the relation projections.
	if c.deferAggregates && len(c.querySelections) != 0 {
		c.planResponseAggregates(sites)
	}
	c.planQueryRelations(c.api.Body, c.api.Params)
}

func (c *compiler) planResponseAggregates(sites aggregateSites) {
	c.responseAggregates = &aggregateResponsePlan{}
	if len(sites) == 0 {
		return
	}
	plan := aggregatePlanner{generationTypes: c.generationTypes(), functions: c.functions, root: c.api.ReturnType}
	plan.collect(c.querySelections, true)
	c.responseAggregates.returns = make(map[ast.Expr][]responseAggregate, len(sites))
	// Without a writeback the client demand is the union of the return sites.
	// A single stored return already has exactly that plan.
	writes := c.generator.queryWritebacks
	reuse := len(sites) == 1 && (writes == nil || len(writes.bodies[c.api.Body]) == 0)
	for expr, site := range sites {
		if !reuse {
			plan.paths = nil
			for read, demand := range c.querySelections {
				if value := site[demand]; value != nil {
					plan.collectOne(read, value, false)
				}
			}
		}
		slices.SortFunc(plan.paths, func(a, b responseAggregate) int { return slices.Compare(a.path, b.path) })
		c.responseAggregates.returns[expr] = plan.paths
	}
	c.responseAggregates.helpers = plan.memo
}

// Reads and DTO construction need no second lookup. Assigning an aggregate's
// local key can change its result even without a database write. Parameter
// defaults are compile-time constants, so only supplied arguments have effects.
func (c *compiler) mayChangeQueryState(body *ast.Block, seen map[*ast.FnDecl]bool) bool {
	changed := false
	ast.Walk(body, ast.Visitor{Stmt: func(s ast.Stmt) {
		if !changed {
			changed = c.assignsAggregateKey(s)
		}
	}, Expr: func(e ast.Expr) {
		call, ok := e.(*ast.CallExpr)
		if !ok || changed || call.IsQueryBuilderType() || isLoadObjectConstructor(call) || selectedQueryModel(call, c.models) != "" {
			return
		}
		if _, loaded := directLoadModel(call); loaded {
			return
		}
		// The visitor also checks the body of every collection callback.
		if member, ok := call.Func.(*ast.MemberExpr); ok && member.Object.IsListType() && builtin.CollectionMethod(member.Field) == builtin.CollectionLambda {
			return
		}
		if id, ok := call.Func.(*ast.Ident); ok {
			if fn := c.functions[id.Name]; isCompiledLocalFunction(fn) {
				if !seen[fn] {
					if seen == nil {
						seen = make(map[*ast.FnDecl]bool)
					}
					seen[fn] = true
					changed = c.mayChangeQueryState(fn.Body, seen)
				}
				return
			}
		}
		// Unknown calls, including native functions, may write indirectly.
		changed = true
	}})
	return changed
}

func (c *compiler) assignsAggregateKey(stmt ast.Stmt) bool {
	assignment, ok := stmt.(*ast.AssignStmt)
	if !ok {
		return false
	}
	target, ok := assignment.Target.(*ast.MemberExpr)
	if !ok {
		return false
	}
	model := c.models[target.Object.GetTypeTag()]
	if !modelHasComputedAggregates(model) {
		return false
	}
	relations := c.generator.analyzeRelations(model, c.enums)
	for _, field := range model.Fields {
		if field.Computed == nil {
			continue
		}
		if relation, ok := computedFieldRelation(field, relations); ok && relation.LocalKey == target.Field {
			return true
		}
	}
	return false
}

func (p *aggregatePlanner) collect(queries queryDemands, handler bool) {
	for expr, d := range queries {
		p.collectOne(expr, d, handler)
	}
}

func (p *aggregatePlanner) collectOne(expr ast.Expr, demand *loadDemand, handler bool) {
	if !demand.client {
		return
	}
	if p.aggregateResponseContainer(demand.model) {
		p.forward(expr, demand.clientPaths())
		return
	}
	selection := demand.clientPaths()
	if selection == nil || !modelHasComputedAggregates(p.models[demand.model]) {
		return
	}
	complete := true
	for _, path := range selection.paths {
		if len(path.source) != 0 || !p.add(path.response, demand.model) {
			complete = false
		}
	}
	// Leave business columns in the original read. The SQL projection
	// still fetches the keys required by the final grouped lookup.
	if complete && handler {
		demand.responseOnly = true
	}
}

func (p *aggregatePlanner) forward(expr ast.Expr, selection *loadSelectionMapping) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return
	}
	id, ok := call.Func.(*ast.Ident)
	if !ok || !isCompiledLocalFunction(p.functions[id.Name]) {
		return
	}
	fn := p.functions[id.Name]
	for _, item := range p.helperPaths(fn) {
		model := item.fields[len(item.fields)-1].typ.Name
		if selection == nil {
			p.add(item.path, model)
			continue
		}
		for _, path := range selection.paths {
			n := len(path.source)
			if n <= len(item.path) && slices.Equal(path.source, item.path[:n]) {
				response := item.path[n:]
				if len(path.response) != 0 {
					response = slices.Concat(path.response, response)
				}
				p.add(response, model)
			}
		}
	}
}

func (p *aggregatePlanner) helperPaths(fn *ast.FnDecl) []responseAggregate {
	if paths, known := p.memo[fn]; known {
		// Only an active invocation has a nil entry. An analyzed helper
		// with no direct or forwarded paths keeps an empty slice.
		if paths == nil {
			p.recursive = true
		}
		return paths
	}
	if p.memo == nil {
		p.memo = make(map[*ast.FnDecl][]responseAggregate)
	}
	p.memo[fn] = nil
	child := aggregatePlanner{generationTypes: p.generationTypes, functions: p.functions, root: fn.ReturnType, memo: p.memo, inHelper: true}
	child.collect(p.helperQueries(fn), false)
	if child.paths == nil {
		child.paths = []responseAggregate{}
	}
	p.memo[fn] = child.paths
	if child.recursive {
		if !p.inHelper {
			p.completeRecursiveHelpers()
			return p.memo[fn]
		}
		p.recursive = true
	}
	return child.paths
}

func (p *aggregatePlanner) helperQueries(fn *ast.FnDecl) queryDemands {
	return aggregateSites(nil).analyzeQueries(fn.Body, fn.ReturnType, p.generator.querySources(p.models, p.functions), fn.Params...)
}

// A back edge can see an incomplete ancestor. Replay the analyzed return
// edges until every helper sees the paths its callees have accumulated.
func (p *aggregatePlanner) completeRecursiveHelpers() {
	queries := make(map[*ast.FnDecl]queryDemands, len(p.memo))
	for fn := range p.memo {
		queries[fn] = p.helperQueries(fn)
	}
	child := aggregatePlanner{generationTypes: p.generationTypes, functions: p.functions, memo: p.memo, inHelper: true, replaying: true}
	for changed := true; changed; {
		changed = false
		for fn, demands := range queries {
			previous := p.memo[fn]
			child.root, child.paths = fn.ReturnType, previous
			child.collect(demands, false)
			p.memo[fn] = child.paths
			changed = changed || len(child.paths) != len(previous)
		}
	}
}

func (p *aggregatePlanner) add(path []string, name string) bool {
	for _, item := range p.paths {
		if slices.Equal(item.path, path) {
			return true
		}
	}
	fields := p.aggregateResponseFields(p.root, path)
	if len(fields) == 0 || fields[len(fields)-1].typ.Name != name {
		return false
	}
	if p.replaying && repeatsAggregateContainer(p.root.Name, fields[:len(fields)-1]) {
		return false
	}
	p.paths = append(p.paths, responseAggregate{path, fields})
	return true
}

// A recursive return can keep prepending fields of the same DTO type. Limit
// paths discovered by replay to a single visit to each container type.
func repeatsAggregateContainer(root string, fields []responseAggregateField) bool {
	for i, field := range fields {
		if field.typ.Name == root || slices.ContainsFunc(fields[:i], func(previous responseAggregateField) bool {
			return previous.typ.Name == field.typ.Name
		}) {
			return true
		}
	}
	return false
}

func (c *compiler) writeStructuredResponse(name, expr string, list bool) {
	if plan := c.responseAggregates; plan != nil && len(plan.current) > 0 {
		result := c.nextPaginationName("Response")
		c.write("%s := %s", result, expr)
		for _, item := range plan.current {
			c.writeResponseAggregate(item, result, list)
		}
		expr = result
	}
	if list {
		c.writeBinaryCall("WriteColumnar%s(req.Buf, %s, req.FieldMask)", name, expr)
	} else {
		c.writeBinaryCall("%s.WriteLuxo(req.Buf, req.FieldMask)", expr)
	}
}

func (c *compiler) writeResponseAggregate(item responseAggregate, root string, list bool) {
	last := item.fields[len(item.fields)-1]
	var selection strings.Builder
	selection.WriteString("selection.At(req.Select")
	for _, part := range item.path {
		fmt.Fprintf(&selection, ", %q", part)
	}
	c.write("if selected := %s); selected == nil || len(selected) > 0 {", selection.String())
	c.indent += "\t"
	if !list && len(item.fields) == 1 {
		rows := root + last.accessor
		if !last.typ.IsList {
			rows = "[]*" + last.typ.Name + "{" + rows + "}"
		}
		c.write("if err := resolve%sComputedFields(ctx, app, %s, selected); err != nil { return err }", last.typ.Name, rows)
	} else {
		c.write("var rows []*%s", last.typ.Name)
		if list {
			c.write("for i := range %s {", root)
			c.writeResponseRows(item.fields, root+"[i]")
			c.write("}")
		} else {
			c.writeResponseRows(item.fields, root)
		}
		c.write("if err := resolve%sComputedFields(ctx, app, rows, selected); err != nil { return err }", last.typ.Name)
	}
	c.indent = c.indent[:len(c.indent)-1]
	c.write("}")
}

func (c *compiler) writeResponseRows(fields []responseAggregateField, parent string) {
	field := fields[0]
	value := parent + field.accessor
	if len(fields) == 1 {
		if field.typ.IsList {
			value += "..."
		}
		c.write("rows = append(rows, %s)", value)
		return
	}
	if field.typ.IsList {
		index := c.nextPaginationName("Index")
		c.write("for %s := range %s {", index, value)
		value += "[" + index + "]"
	} else if field.pointer {
		child := c.nextPaginationName("Child")
		c.write("if %s := %s; %s != nil {", child, value, child)
		value = child
	} else {
		c.writeResponseRows(fields[1:], value)
		return
	}
	c.writeResponseRows(fields[1:], value)
	c.write("}")
}
