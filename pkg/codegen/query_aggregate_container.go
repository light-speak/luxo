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
			c.deferAggregates = c.mayChangeAggregates(c.api.Body, nil)
			if container && c.deferAggregates {
				sites = make(aggregateSites)
			}
		}
	}
	c.querySelections = sites.analyzeQueries(c.api.Body, result, c.models, c.functions)
	c.generator.queryWritebacks.merge(c.api.Body, c.querySelections, c.models)
	// Finish per-read decisions before taking the relation projections.
	if c.deferAggregates && len(c.querySelections) != 0 {
		c.planResponseAggregates(sites)
	}
	c.queryRelations = c.querySelections.relations(c.models)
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

// Reads and DTO construction need no second lookup. Unknown calls, including
// native functions, may write through a different model or a transaction.
func (c *compiler) mayChangeAggregates(body *ast.Block, seen map[*ast.FnDecl]bool) bool {
	changed := false
	ast.WalkExprs(body, func(e ast.Expr) {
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
					changed = c.mayChangeAggregates(fn.Body, seen)
				}
				return
			}
		}
		changed = true
	})
	return changed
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
		p.forward(expr, demand.clientSelection)
		return
	}
	selection := demand.clientSelection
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

// Analyze helpers once, including helpers called from several branches. A
// recursive edge contributes no new paths until its own direct reads are known.
func (p *aggregatePlanner) forward(expr ast.Expr, selection *loadClientSelection) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return
	}
	id, ok := call.Func.(*ast.Ident)
	if !ok || !isCompiledLocalFunction(p.functions[id.Name]) {
		return
	}
	fn := p.functions[id.Name]
	inner, known := p.memo[fn]
	if !known {
		if p.memo == nil {
			p.memo = make(map[*ast.FnDecl][]responseAggregate)
		}
		p.memo[fn] = nil
		child := aggregatePlanner{generationTypes: p.generationTypes, functions: p.functions, root: fn.ReturnType, memo: p.memo}
		child.collect(analyzeQueryDemand(fn.Body, fn.ReturnType, p.models, p.functions, fn.Params...), false)
		inner = child.paths
		p.memo[fn] = inner
	}
	for _, item := range inner {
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
	p.paths = append(p.paths, responseAggregate{path, fields})
	return true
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
