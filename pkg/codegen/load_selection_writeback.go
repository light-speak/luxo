package codegen

import (
	"slices"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

type loadWritebacks struct {
	effects map[string]bool
	bodies  map[*ast.Block]queryDemands
	scopes  map[ast.Expr]queryDemands
	loops   []loadWritebackLoop
	calls   *writebackCalls
	sites   []writebackSite
	inputs  map[*ast.FnDecl][]writebackInput
	fields  map[writebackInput]string
}

type loadWritebackLoop struct {
	repeated *loadRepetition
	scopes   []map[string][]loadOrigin
}

func (types generationTypes) analyzeQueryWritebacks(result *semantic.Result, functions map[string]*ast.FnDecl) *loadWritebacks {
	models := types.models
	if len(functions) == 0 || !hasWritebackRelations(models) {
		return nil
	}
	channels := usesStructuredChannels(result)
	effects, channelReaders := queryWritebackFunctions(functions, models, channels)
	if len(effects) == 0 && !channelReaders {
		return nil
	}
	if effects == nil {
		effects = make(map[string]bool)
	}
	writebacks := &loadWritebacks{effects: effects, bodies: make(map[*ast.Block]queryDemands)}
	if channels {
		writebacks.calls = &writebackCalls{structuredChannels: true}
	}
	scopes := make(map[*ast.ScopeDecl]bool)
	for _, file := range result.Files {
		for _, api := range file.APIs {
			writebacks.analyze(api.Body, api.ReturnType, types, functions)
			visitQueryScopes(api, models, "", func(scope *ast.ScopeDecl) bool {
				bound := result.ScopeForAPI(scope, api)
				if !scopes[bound] {
					scopes[bound] = true
					writebacks.analyzeScope(bound, types, functions)
				}
				return false
			})
		}
		for _, fn := range file.Functions {
			if hasDirective(fn.Directives, "service") {
				writebacks.analyze(fn.Body, fn.ReturnType, types, functions)
			}
		}
		for _, listener := range file.Listeners {
			writebacks.analyze(listener.Body, nil, types, functions)
		}
	}
	writebacks.routeSelections(models)
	if writebacks.calls != nil {
		writebacks.routeCycles(functions)
		writebacks.calls = nil
	}
	return writebacks
}

// Scope values run outside the handler body. Analyze each bound declaration
// once, as a separate root, so its calls pass their own field selections.
func (w *loadWritebacks) analyzeScope(scope *ast.ScopeDecl, types generationTypes, functions map[string]*ast.FnDecl) {
	visitScopeValues(scope, func(value ast.Expr) bool {
		found := false
		ast.WalkExpr(value, func(expr ast.Expr) { found = found || w.callsWriter(expr) })
		if found {
			body := &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: value}}}
			analysis := w.rootAnalysis(nil, types, functions)
			analysis.consume(analysis.rootBlock(body, false))
			w.finishClients(nil, types.models)
			if len(analysis.queries) != 0 {
				if w.scopes == nil {
					w.scopes = make(map[ast.Expr]queryDemands)
				}
				w.scopes[value] = analysis.queries
			}
		}
		return false
	})
}

func hasWritebackRelations(models map[string]*ast.ModelDecl) bool {
	for _, model := range models {
		if modelHasStoredRelations(model, models) {
			return true
		}
	}
	return false
}

func usesStructuredChannels(result *semantic.Result) bool {
	for _, ref := range result.GenericExprTypes {
		if ref.Name == "Channel" && len(ref.TypeArgs) == 1 && inferred.StructuredType(ref.TypeArgs[0].Name) && ref.TypeArgs[0].Kind != semantic.TypeEnum {
			return true
		}
	}
	return false
}

func queryWritebackFunctions(functions map[string]*ast.FnDecl, models map[string]*ast.ModelDecl, channels bool) (map[string]bool, bool) {
	var effects map[string]bool
	channelReaders := false
	for name, fn := range functions {
		if !isCompiledLocalFunction(fn) {
			continue
		}
		writes, readsChannel := querySourceEffects(fn, channels)
		channelReaders = channelReaders || readsChannel || channels && structuredChannel(fn.ReturnType)
		if !writes {
			continue
		}
		if effects == nil {
			effects = make(map[string]bool)
		}
		effects[name] = true
	}
	if effects == nil {
		return nil, channelReaders
	}
	callers := make(map[string][]string, len(functions))
	for name, fn := range functions {
		// An inlined helper can return the same query to a writer and to an
		// ordinary reader. Include its callers in this traversal only once.
		returnsQuery := isCompiledLocalFunction(fn) && returnsStructuredValue(fn) && traceStructuredArguments(fn, models)
		ast.WalkExprs(fn.Body, func(expr ast.Expr) {
			call, ok := expr.(*ast.CallExpr)
			if !ok {
				return
			}
			if returnsQuery && !effects[name] && modelHasStoredRelations(models[selectedQuerySource(call, models, functions)], models) {
				effects[name] = true
			}
			if ident, ok := call.Func.(*ast.Ident); ok && functions[ident.Name] != nil {
				callers[ident.Name] = append(callers[ident.Name], name)
			}
		})
	}
	propagateSelectionFunctions(effects, callers)
	return effects, channelReaders
}

func returnsStructuredValue(fn *ast.FnDecl) bool {
	return fn != nil && fn.ReturnType != nil && inferred.StructuredType(fn.ReturnType.Name)
}

// A direct database read returns a fresh row, never an alias of its inputs.
// Keep that source at the call site and reuse its ordinary return selection.
// Functions with actual writes are always traced, including argument effects.
func traceStructuredArguments(fn *ast.FnDecl, models map[string]*ast.ModelDecl) bool {
	if !hasStructuredLoadParameter(fn) {
		return false
	}
	if len(fn.Body.Stmts) == 1 {
		if returned, ok := fn.Body.Stmts[0].(*ast.ReturnStmt); ok {
			if call, ok := returned.Value.(*ast.CallExpr); ok && selectedQueryModel(call, models) != "" {
				return false
			}
		}
	}
	return true
}

func hasStructuredLoadParameter(fn *ast.FnDecl) bool {
	return slices.ContainsFunc(fn.Params, func(param *ast.ParamDecl) bool {
		return param.Type != nil && inferred.StructuredType(param.Type.Name)
	})
}

func querySourceEffects(fn *ast.FnDecl, channels bool) (writes, readsChannel bool) {
	input := hasStructuredLoadParameter(fn)
	// A helper can pass the queue to a native reader without receiving
	// a value itself. Follow the actual argument to that opaque boundary.
	if channels && input {
		readsChannel = slices.ContainsFunc(fn.Params, func(param *ast.ParamDecl) bool {
			return structuredChannel(param.Type)
		})
	}
	if !input && !channels {
		return false, false
	}
	visitor := ast.Visitor{
		Stmt: func(statement ast.Stmt) {
			if channels {
				if loop, ok := statement.(*ast.ForStmt); ok && loop.Collection != nil && loop.Collection.GetTypeTag() == "Channel" {
					readsChannel = true
				}
			}
			if !input || writes {
				return
			}
			if assignment, ok := statement.(*ast.AssignStmt); ok {
				member, ok := assignment.Target.(*ast.MemberExpr)
				writes = ok && inferred.StructuredType(member.GetTypeTag())
			}
		},
	}
	if channels {
		visitor.Expr = func(expr ast.Expr) {
			writes = writes || structuredSend(expr)
			readsChannel = readsChannel || structuredReceive(expr)
		}
	}
	ast.Walk(fn.Body, visitor)
	return writes, readsChannel
}

func (w *loadWritebacks) callsWriter(expr ast.Expr) bool {
	if w.calls != nil && w.calls.structuredChannels && structuredSend(expr) {
		return true
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	ident, ok := call.Func.(*ast.Ident)
	return ok && w.effects[ident.Name]
}

func (writebacks *loadWritebacks) analyze(body *ast.Block, result *ast.TypeRef, types generationTypes, functions map[string]*ast.FnDecl) {
	found := false
	ast.WalkExprs(body, func(expr ast.Expr) { found = found || writebacks.callsWriter(expr) })
	if found {
		analysis := writebacks.rootAnalysis(result, types, functions)
		analysis.rootBlock(body, result != nil && inferred.StructuredType(result.Name))
		writebacks.finishClients(body, types.models)
	}
}

func (writebacks *loadWritebacks) rootAnalysis(result *ast.TypeRef, types generationTypes, functions map[string]*ast.FnDecl) loadDemandAnalysis {
	if writebacks.calls == nil {
		writebacks.calls = &writebackCalls{}
	}
	sources := types.generator.querySources(types.models, functions)
	return loadDemandAnalysis{records: sources.records, models: sources.models, functions: sources.functions,
		writebacks: writebacks, awaitTypes: types,
		queries: writebacks.calls.enter(nil, nil, false), objectStorage: true, storageWrites: true, resultType: result}
}

func (writebacks *loadWritebacks) queries(body *ast.Block) queryDemands {
	queries := writebacks.bodies[body]
	if queries == nil {
		queries = make(queryDemands)
		writebacks.bodies[body] = queries
	}
	return queries
}

func (a *loadDemandAnalysis) writebackCall(call *ast.CallExpr) ([]loadOrigin, bool) {
	ident, ok := call.Func.(*ast.Ident)
	if !ok {
		return nil, false
	}
	fn := a.functions[ident.Name]
	if !isCompiledLocalFunction(fn) {
		return nil, false
	}
	channel := a.writebacks.calls.structuredChannels && structuredChannel(fn.ReturnType)
	if !channel && !a.writebacks.effects[ident.Name] && !traceStructuredArguments(fn, a.models) {
		return nil, false
	}
	bindings := a.writebackArguments(call, fn)
	return a.traceBoundCall(call, fn, bindings), true
}

func (a *loadDemandAnalysis) traceBoundCall(call *ast.CallExpr, fn *ast.FnDecl, bindings map[string][]loadOrigin) []loadOrigin {
	calls := a.writebacks.calls
	if calls.recursive(call, fn, bindings) {
		return nil
	}
	depth := len(a.writebacks.loops)
	if a.repeated != nil {
		a.writebacks.loops = append(a.writebacks.loops, loadWritebackLoop{a.repeated, a.scopes})
	}
	child := loadDemandAnalysis{records: a.records, models: a.models, functions: a.functions,
		writebacks: a.writebacks, awaitTypes: a.awaitTypes, nativeState: a.nativeState, channels: a.channels,
		queries: calls.enter(call, fn, a.writebacks.replaying() || a.channels != nil && a.channels.replaying), objectStorage: true, storageWrites: true, controlDepth: a.controlDepth}
	results := child.block(fn.Body, bindings, true, false)
	if len(calls.pending) != 0 {
		results = child.replayWritebacks(fn, bindings, results)
	}
	a.nativeState = child.nativeState
	// The caller retains origins, never the completed function's lexical
	// scope. Keep one map for the next sibling in this analysis only.
	calls.spare = bindings
	calls.current = calls.current.parent
	a.writebacks.loops = a.writebacks.loops[:depth]
	a.channels = child.channels
	return results
}

// Recursive calls may walk a chain of caller-owned objects much deeper than
// the parameter list. Track each reachable destination once per parameter.
// Snapshot the graph before replay so newly constructed or lazily expanded
// values cannot make the analysis chase an unbounded chain.
func (a *loadDemandAnalysis) replayWritebacks(fn *ast.FnDecl, bindings map[string][]loadOrigin, results []loadOrigin) []loadOrigin {
	calls := a.writebacks.calls
	previous := calls.replaying
	var reachable []*loadObject
	for next := calls.nextReentry(); next != nil; next = calls.nextReentry() {
		if !a.newWritebackTargets(fn, bindings, next, reachable) {
			calls.spare = next
			continue
		}
		if reachable == nil {
			var local [8]*loadObject
			reachable = local[:0]
			for _, param := range fn.Params {
				visitStorageObjects(bindings[param.Name], &reachable, func(*loadObject) bool { return false })
			}
		}
		calls.replaying = true
		// Replay just the incoming arguments. Revisiting all earlier receivers
		// at each hop would duplicate their writes and mix separate call sites.
		results = append(results, a.conditionalBlock(fn.Body, next, true, false)...)
		calls.spare = next
	}
	calls.replaying = previous
	return results
}

func (calls *writebackCalls) nextReentry() map[string][]loadOrigin {
	for i, entry := range calls.pending {
		if entry.frame == calls.current {
			calls.pending = slices.Delete(calls.pending, i, i+1)
			return entry.bindings
		}
	}
	return nil
}

func (a *loadDemandAnalysis) newWritebackTargets(fn *ast.FnDecl, seen, next map[string][]loadOrigin, reachable []*loadObject) bool {
	changed := false
	for _, param := range fn.Params {
		name := param.Name
		for _, origin := range next[name] {
			if hasLoadOrigin(seen[name], origin) {
				continue
			}
			if reachable != nil && !slices.Contains(reachable, origin.demand.object) {
				if !a.writebacks.calls.inputsOnly {
					a.consume([]loadOrigin{origin})
					continue
				}
				if !newForwardedInput(seen[name], origin, reachable) {
					continue
				}
			}
			seen[name] = append(seen[name], origin)
			changed = true
		}
	}
	return changed
}

// Recursion can move the same row into a newly constructed argument. Only
// caller-owned inputs can introduce a new source here. A new wrapper by
// itself must not keep the recursive traversal running indefinitely.
func newForwardedInput(seen []loadOrigin, next loadOrigin, reachable []*loadObject) bool {
	var previous, incoming [8]*loadObject
	known := previous[:0]
	visitStorageObjects(seen, &known, func(*loadObject) bool { return false })
	visited := incoming[:0]
	return visitStorageObjects([]loadOrigin{next}, &visited, func(object *loadObject) bool {
		return slices.Contains(reachable, object) && !slices.Contains(known, object)
	})
}

func (writebacks *loadWritebacks) recordRepeatedWrites(object *loadObject, position *token.Position, field string, value []loadOrigin) {
	for _, loop := range writebacks.loops {
		loop.repeated.recordWrite(loop.scopes, object, loadWriteSite{position, writebacks.calls.current}, field, -1, value)
	}
}

func (writebacks *loadWritebacks) replaying() bool {
	if writebacks.calls.replaying {
		return true
	}
	for _, loop := range writebacks.loops {
		if loop.repeated.replaying {
			return true
		}
	}
	return false
}

func (a *loadDemandAnalysis) writebackArguments(call *ast.CallExpr, fn *ast.FnDecl) map[string][]loadOrigin {
	var bindings map[string][]loadOrigin
	if a.writebacks != nil {
		bindings, a.writebacks.calls.spare = a.writebacks.calls.spare, nil
	}
	if bindings == nil {
		bindings = make(map[string][]loadOrigin, len(fn.Params))
	} else {
		clear(bindings)
	}
	next := 0
	for _, arg := range call.Args {
		origins := a.expression(arg.Value)
		index := loadArgumentIndex(fn, arg, &next)
		if index < 0 || index >= len(fn.Params) {
			a.consume(origins)
			continue
		}
		param := fn.Params[index]
		bound := a.bindObject(origins, arg.Value, param.Type)
		bindings[param.Name] = append(bindings[param.Name], bound...)
	}
	for _, param := range fn.Params {
		if _, bound := bindings[param.Name]; !bound {
			if param.Default != nil {
				bindings[param.Name] = a.bindObject(a.expression(param.Default), param.Default, param.Type)
			} else {
				bindings[param.Name] = nil
			}
		}
	}
	return bindings
}

func (writebacks *loadWritebacks) merge(body *ast.Block, queries queryDemands, models map[string]*ast.ModelDecl) {
	if writebacks == nil {
		return
	}
	for expr, propagated := range writebacks.bodies[body] {
		query := queries[expr]
		if query == nil || !modelHasStoredRelations(models[query.model], models) {
			continue
		}
		if writebacks.fields[writebackInput{expr, writebackQuery}] != "" {
			// The caller supplies its own business and response fields. A union
			// across all callers would hydrate unrelated relations on every call.
			query.paths = nil
			query.client = true
			query.mapping = nil
			continue
		}
		query.includeBranches(propagated, nil)
		for _, path := range propagated.paths {
			if len(path) == 0 {
				continue
			}
			field := modelField(models[query.model], path[0])
			if field != nil && (field.Computed != nil || len(path) >= 2 && field.Type != nil && models[field.Type.Name] != nil) {
				if !slices.ContainsFunc(query.paths, func(existing []string) bool { return slices.Equal(path, existing) }) {
					query.paths = append(query.paths, path)
				}
			}
		}
	}
}
