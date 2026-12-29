package codegen

import (
	"slices"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// A receiver may observe a later task's write through a channel. The same
// handoff applies to discarded tasks and tuple results.
func (a *loadDemandAnalysis) awaitFlow(body *ast.Block, results *[]loadAwaitResult, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	first, replay := a.awaitOrder(body)
	if first >= 0 {
		a.awaitExpressions(body, first, results)
		return nil
	}
	if !replay {
		return visit(nil)
	}
	if group := a.enclosingAwait(); group != nil {
		return a.nestedAwait(group, body, visit)
	}
	return a.storageFlow(nil, true, visit)
}

// A sole writer has no inputs from other tasks. Analyze it first so readers
// see all its possible writes without feeding the writer its own final state.
// Bindings and assignments still need the normal block traversal.
func (a *loadDemandAnalysis) awaitOrder(body *ast.Block) (first int, replay bool) {
	if body == nil || len(body.Stmts) < 2 || !a.objectStorage || !a.storageWrites {
		return -1, false
	}
	if a.writebacks == nil || a.writebacks.effects == nil {
		return -1, true
	}
	first = -1
	expressions := true
	for i, task := range body.Stmts {
		expr, ok := task.(*ast.ExprStmt)
		expressions = expressions && ok && expr.Expr != nil
		var writer bool
		_, writes := walkLoadInputs(&ast.Block{Stmts: body.Stmts[i : i+1]}, func(value ast.Expr) {
			writer = writer || a.writebacks.callsWriter(value)
		})
		if writes {
			return -1, true
		}
		if writer {
			if first >= 0 {
				expressions = false
			}
			first = i
		}
	}
	if expressions {
		return first, false
	}
	return -1, first >= 0 && a.sharedAwaitInputs(body)
}

// Only the analysis order changes. Tuple bindings and the generated task
// order always refer to the original source positions.
func (a *loadDemandAnalysis) awaitExpressions(body *ast.Block, first int, results *[]loadAwaitResult) {
	a.controlDepth++
	count := len(body.Stmts)
	if results != nil {
		*results = slices.Grow(*results, count)[:count]
	}
	for offset := range count {
		i := (first + offset) % count
		expr := body.Stmts[i].(*ast.ExprStmt).Expr
		origins := a.expression(expr)
		if results != nil {
			(*results)[i] = loadAwaitResult{expr, origins}
		}
	}
	a.controlDepth--
}

// Replaying an isolated task against its own final state would make an
// earlier read see later writes. Only siblings that can share storage need
// a handoff. Walk the reachable slots, including aliases inside value copies.
func (a *loadDemandAnalysis) sharedAwaitInputs(body *ast.Block) bool {
	var local [8]*loadObject
	seen := local[:0]
	for i := range body.Stmts {
		prior := seen
		shared := false
		ast.WalkExprs(&ast.Block{Stmts: body.Stmts[i : i+1]}, func(expr ast.Expr) {
			id, ok := expr.(*ast.Ident)
			if !ok || shared {
				return
			}
			origins, bound := a.lookup(id.Name)
			if !bound {
				// Parameters and captured objects may be materialized lazily.
				shared = inferred.StructuredType(id.GetTypeTag())
				return
			}
			shared = visitStorageObjects(origins, &seen, func(object *loadObject) bool {
				return slices.ContainsFunc(prior, func(other *loadObject) bool {
					return object == other || object.initial != nil && object.initial == other.initial
				})
			})
		})
		if shared {
			return true
		}
	}
	return false
}

type loadAwaitSite struct {
	body  *ast.Block
	frame *writebackInvocation
}

type loadAwaitGroup struct {
	root     *loadRepetition
	captures map[loadAwaitSite][]map[string][]loadOrigin
	sources  loadSourceWalk
}

func (a *loadDemandAnalysis) enclosingAwait() *loadAwaitGroup {
	for r := a.repeated; r != nil; r = r.parent {
		if r.await != nil {
			return r.await
		}
	}
	if a.writebacks != nil {
		for _, loop := range a.writebacks.loops {
			for r := loop.repeated; r != nil; r = r.parent {
				if r.await != nil {
					return r.await
				}
			}
		}
	}
	return nil
}

// Revisit a nested group with its enclosing tasks, never recursively
// multiply their passes. A helper can allocate fresh local slots each
// time. Retain its shared inputs only within this invocation and group.
func (a *loadDemandAnalysis) nestedAwait(group *loadAwaitGroup, body *ast.Block, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	key := loadAwaitSite{body: body}
	if a.writebacks != nil {
		key.frame = a.writebacks.calls.current
	}
	scopes := group.captures[key]
	for i, saved := range scopes {
		for name, origins := range saved {
			a.scopes[i][name] = mergeLoadOrigins(a.scopes[i][name], origins)
		}
	}
	current := loadRepetition{parent: a.repeated, depth: len(a.scopes), replaying: group.root.replaying, await: group}
	a.repeated = &current
	result := visit(nil)
	a.repeated = current.parent
	if current.changed {
		if group.captures == nil {
			group.captures = make(map[loadAwaitSite][]map[string][]loadOrigin)
		}
		if scopes == nil {
			scopes = make([]map[string][]loadOrigin, len(a.scopes))
		}
		frozen := make(loadCapture)
		for i, scope := range a.scopes {
			saved := make(map[string][]loadOrigin, len(scope))
			for name, origins := range scope {
				saved[name] = frozen.origins(origins)
			}
			scopes[i] = saved
		}
		group.captures[key] = scopes
	}
	return result
}

// Later writes in the same task must not become inputs to a completed
// inner group. Copy its mutable slots while preserving aliases and cycles.
// The underlying query demands remain shared with the caller.
type loadCapture map[*loadObject]*loadObject

func (frozen loadCapture) origins(origins []loadOrigin) []loadOrigin {
	result := slices.Clone(origins)
	for i, origin := range origins {
		object := origin.demand.object
		if object == nil {
			continue
		}
		if frozen[object] == nil {
			saved := newLoadObject(nil)
			frozen[object] = saved
			saved.base = frozen.origins(object.base)
			saved.loadObjectFields = frozen.fields(object.loadObjectFields)
			if object.initial != nil {
				initial := frozen.fields(*object.initial)
				saved.initial = &initial
			}
		}
		result[i].demand = &frozen[object].origin
	}
	return result
}

func (frozen loadCapture) fields(values loadObjectFields) loadObjectFields {
	var result loadObjectFields
	for _, name := range values.keys {
		result.set(name, frozen.origins(values.fields[name]))
	}
	return result
}
