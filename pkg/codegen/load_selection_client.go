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
	current *writebackInvocation
	frames  []*writebackInvocation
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
	frame := &writebackInvocation{parent: calls.current, call: call, fn: fn, queries: make(queryDemands)}
	calls.frames = append(calls.frames, frame)
	calls.current = frame
	return frame.queries
}

func markStoredOrigins(origins []loadOrigin) {
	for _, origin := range origins {
		if origin.demand.stored {
			continue
		}
		origin.demand.stored = true
		if object := origin.demand.object; object != nil {
			markStoredOrigins(object.base)
			object.eachField(markStoredOrigins)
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
		// Parameter order follows source order, never map iteration order.
		ast.WalkExprs(block, func(expr ast.Expr) {
			demand := frame.queries[expr]
			if demand == nil || !modelHasStoredRelations(models[demand.model], models) {
				return
			}
			if demand.stored || returnsStructuredValue(frame.fn) {
				w.sites = append(w.sites, writebackSite{frame, expr, demand})
				if !demand.stored {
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
		if !site.demand.stored {
			// Ordinary calls keep their own demands if this query also
			// writes back elsewhere. Otherwise use normal return selection.
			dynamic[site.expr] = true
			continue
		}
		previous := first[site.expr]
		// Loaders need the relation key in the batch selection itself, before
		// hydration can run. Always carry their caller's projection.
		_, loader := directLoadModel(site.expr)
		if loader || site.demand.client || previous != nil && !slices.EqualFunc(previous.paths, site.demand.paths, slices.Equal[[]string]) {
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
		params := w.inputs[frame.fn]
		index := slices.Index(params, input)
		if index == -1 {
			index = len(params)
			w.inputs[frame.fn] = append(params, input)
			w.fields[input] = writebackParameter(index)
		}
		input = writebackInput{frame.call, index}
	}
	w.fields[input] = client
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
