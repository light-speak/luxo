package codegen

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// Each invocation gets its own query origins while following writes back to
// the caller. Two calls of the same function can supply different response
// fields. Only compile-time analysis retains this call chain.
type writebackInvocation struct {
	parent  *writebackInvocation
	call    *ast.CallExpr
	fn      *ast.FnDecl
	queries queryDemands
}

type writebackCalls struct {
	current            *writebackInvocation
	frames             []*writebackInvocation
	cycles             []writebackEdge
	pending            []writebackReentry
	replaying          bool
	inputsOnly         bool
	readsInside        bool
	structuredChannels bool
	spare              map[string][]loadOrigin
}

type writebackReentry struct {
	frame    *writebackInvocation
	bindings map[string][]loadOrigin
}

type writebackEdge struct {
	from, to *ast.FnDecl
	call     *ast.CallExpr
}

// Stop object tracing at an active ancestor, but keep the calls that must
// forward its projection, including helpers with no queries of their own.
func (calls *writebackCalls) recursive(call *ast.CallExpr, fn *ast.FnDecl, bindings map[string][]loadOrigin) bool {
	for ancestor := calls.current; ancestor.fn != nil; ancestor = ancestor.parent {
		if ancestor.fn != fn {
			continue
		}
		calls.pending = append(calls.pending, writebackReentry{ancestor, bindings})
		// Direct recursion reuses the same formal slots at emission time.
		if ancestor == calls.current {
			return true
		}
		for frame := calls.current; ; frame = frame.parent {
			edge := writebackEdge{frame.fn, fn, call}
			if !slices.Contains(calls.cycles, edge) {
				calls.cycles = append(calls.cycles, edge)
			}
			if frame == ancestor {
				break
			}
			fn, call = frame.fn, frame.call
		}
		return true
	}
	return false
}

type writebackSite struct {
	frame  *writebackInvocation
	expr   ast.Expr
	demand *loadDemand
}

func (calls *writebackCalls) enter(call *ast.CallExpr, fn *ast.FnDecl, replay bool) queryDemands {
	// A loop replay revisits the same call site. Collect all of its paths in
	// one demand, without emitting a runtime merge for each analysis pass.
	if replay {
		for _, frame := range calls.frames {
			if frame.call == call && frame.parent == calls.current {
				calls.current = frame
				return frame.queries
			}
		}
	}
	frame := &writebackInvocation{parent: calls.current, call: call, fn: fn}
	if !calls.inputsOnly {
		frame.queries = make(queryDemands)
	}
	calls.frames = append(calls.frames, frame)
	calls.current = frame
	return frame.queries
}

func markStoredOrigins(origins []loadOrigin, channel bool) {
	usage := loadStored
	if channel {
		usage |= loadChannelPayload
	}
	for _, origin := range origins {
		if origin.demand.usage&usage == usage {
			continue
		}
		origin.demand.usage |= usage
		if object := origin.demand.object; object != nil {
			markStoredOrigins(object.base, channel)
			object.eachField(func(fields []loadOrigin) { markStoredOrigins(fields, channel) })
		}
	}
}

// An input is either a query's own selection or one argument passed to
// another function. The generated service forwards ordinary typed slices.
type writebackInput struct {
	expr  ast.Expr
	index int
}

const writebackQuery = -1

func writebackParameter(index int) string {
	return "_writeFields" + strconv.Itoa(index)
}

func (w *loadWritebacks) finishClients(body *ast.Block, models map[string]*ast.ModelDecl) {
	calls := w.calls
	for _, frame := range calls.frames {
		block := body
		if frame.fn != nil {
			block = frame.fn.Body
		}
		if block == nil {
			// The scope compiler takes its fixed projections from the root queries.
			frame.queries = nil
			continue
		}
		// Parameter order follows source order, never map iteration order.
		ast.WalkExprs(block, func(expr ast.Expr) {
			demand := frame.queries[expr]
			if demand == nil || !modelHasStoredRelations(models[demand.model], models) {
				return
			}
			if demand.usedAs(loadStored) || returnsStructuredValue(frame.fn) {
				w.sites = append(w.sites, writebackSite{frame, expr, demand})
				if !demand.usedAs(loadStored) {
					return
				}
			}
			queries := w.queries(block)
			shared := queries[expr]
			if shared == nil {
				shared = &loadDemand{model: demand.model}
				queries[expr] = shared
			}
			mergeWritebackPaths(shared, demand.paths)
			shared.includeBranches(demand, nil)
		})
		frame.queries = nil
	}
	// Reuse only the slice storage. Sites keep their own parent chains until
	// routing, and the next entry must never replay a previous invocation.
	calls.current = nil
	clear(calls.frames)
	calls.frames = calls.frames[:0]
}

// Keep the static projection for a single fixed access pattern. A query
// feeding different callers needs a selection argument only when its fields
// depend on the call site or the incoming request.
func (w *loadWritebacks) routeSelections(models map[string]*ast.ModelDecl) {
	dynamic := make(map[ast.Expr]bool)
	first := make(map[ast.Expr]*loadDemand)
	for _, site := range w.sites {
		if !site.demand.usedAs(loadStored) {
			// Ordinary calls keep their own demands if this query also
			// writes back elsewhere. Otherwise use normal return selection.
			dynamic[site.expr] = true
			continue
		}
		previous := first[site.expr]
		// Loaders need the relation key in the batch selection itself, before
		// hydration can run. Always carry their caller's projection.
		// A sender compiled on its own does not see the receiver's projection.
		_, loader := directLoadModel(site.expr)
		if loader || site.demand.usedAs(loadChannelPayload) || site.demand.client || previous != nil && (previous.branches() != nil || site.demand.branches() != nil || !slices.EqualFunc(previous.paths, site.demand.paths, slices.Equal[[]string])) {
			dynamic[site.expr] = true
		}
		first[site.expr] = site.demand
	}
	for _, site := range w.sites {
		if !dynamic[site.expr] || first[site.expr] == nil {
			continue
		}
		demand := site.demand
		paths := append(demand.paths, relationBusinessPaths(demand, models)...)
		projection := projectionForDemand(demand, pruneSelectionPrefixes(paths))
		w.routeClient(site.frame, site.expr, projectionSelection(projection, "req.Select"))
	}
	w.sites = nil
}

func mergeWritebackPaths(target *loadDemand, paths [][]string) {
	for _, path := range paths {
		if !slices.ContainsFunc(target.paths, func(previous []string) bool { return slices.Equal(previous, path) }) {
			target.paths = append(target.paths, path)
		}
	}
}

func (w *loadWritebacks) routeClient(frame *writebackInvocation, expr ast.Expr, client string) {
	if w.inputs == nil {
		w.inputs = make(map[*ast.FnDecl][]writebackInput)
		w.fields = make(map[writebackInput]string)
	}
	input := writebackInput{expr, writebackQuery}
	for ; frame.fn != nil; frame = frame.parent {
		input = writebackInput{frame.call, w.inputIndex(frame.fn, input)}
	}
	w.fields[input] = client
}

func (w *loadWritebacks) inputIndex(fn *ast.FnDecl, input writebackInput) int {
	params := w.inputs[fn]
	if index := slices.Index(params, input); index >= 0 {
		return index
	}
	index := len(params)
	w.inputs[fn] = append(params, input)
	w.fields[input] = writebackParameter(index)
	return index
}

// Grow only simple paths to a query. When a path already passes through
// the caller, reuse its slot instead of unrolling another lap. Intersecting
// cycles may introduce slots on an edge that was visited earlier.
func (w *loadWritebacks) routeCycles(functions map[string]*ast.FnDecl) {
	for changed := true; changed; {
		changed = false
		for _, edge := range w.calls.cycles {
			for index := range w.inputs[edge.to] {
				input := writebackInput{edge.call, index}
				if w.fields[input] != "" {
					continue
				}
				if slot := w.pathIndex(functions, edge.from, edge.to, index); slot >= 0 {
					w.fields[input] = writebackParameter(slot)
				} else {
					w.inputIndex(edge.from, input)
					changed = true
				}
			}
		}
	}
}

func (w *loadWritebacks) pathIndex(functions map[string]*ast.FnDecl, caller, current *ast.FnDecl, index int) int {
	for current != caller {
		input := w.inputs[current][index]
		if input.index == writebackQuery {
			return -1
		}
		// Only writebackCall creates non-query inputs, for named local calls.
		call := input.expr.(*ast.CallExpr)
		current = functions[call.Func.(*ast.Ident).Name]
		index = input.index
	}
	return index
}

func (g *GeneratorContext) writebackParams(fn *ast.FnDecl) int {
	if g == nil || g.queryWritebacks == nil {
		return 0
	}
	return len(g.queryWritebacks.inputs[fn])
}

func (c *compiler) usesFunctionSelection(fn *ast.FnDecl) bool {
	return c.selectionFunctions[fn.Name] || c.generator.writebackParams(fn) != 0
}

func emitWritebackParameters(b *strings.Builder, count int) {
	for index := range count {
		b.WriteString(", ")
		b.WriteString(writebackParameter(index))
		b.WriteString(" []*selection.Field")
	}
}

func (c *compiler) writebackArguments(args []string, call *ast.CallExpr, fn *ast.FnDecl) []string {
	for index := range c.generator.writebackParams(fn) {
		arg := c.generator.queryWritebacks.fields[writebackInput{call, index}]
		if arg == "" {
			arg = "[]*selection.Field{}"
			if c.api != nil && c.api.Body == fn.Body {
				arg = writebackParameter(index)
			}
		}
		args = append(args, arg)
	}
	return args
}

func (g *GeneratorContext) writebackFields(expr ast.Expr) string {
	if g == nil || g.queryWritebacks == nil {
		return ""
	}
	return g.queryWritebacks.fields[writebackInput{expr, writebackQuery}]
}

func (c *compiler) queryClient(expr ast.Expr) string {
	if fields := c.generator.writebackFields(expr); fields != "" {
		return fields
	}
	return c.clientSelection
}
