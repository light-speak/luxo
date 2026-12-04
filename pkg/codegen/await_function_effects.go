package codegen

import "github.com/light-speak/luxo/pkg/ast"

// Only local DSL functions have a body to inspect. These summaries belong to
// one handler file and use the same storage regions as its inline task captures.
type awaitFunctionEffects struct {
	types     generationTypes
	functions map[string]*ast.FnDecl
	entries   map[*ast.FnDecl]*awaitFunctionEffect
}

type awaitFunctionEffect struct {
	function       *ast.FnDecl
	regions        map[string]awaitObjectAccess
	rebound        map[string]bool
	callers        []awaitEffectCaller
	writes         bool
	synchronizes   bool
	diagnostic     bool
	sendsOnChannel bool
	advancesPeer   bool
	complete       bool
}

type awaitEffectCaller struct {
	effect *awaitFunctionEffect
	roots  map[string]string
}

type awaitEffectDiscovery struct {
	entry   *awaitFunctionEffect
	pending *[]*awaitFunctionEffect
}

func (c *compiler) awaitEffectSummaries() *awaitFunctionEffects {
	if c.generator == nil || c.generator.awaitHandler == nil {
		effects := c.newAwaitFunctionEffects()
		return &effects
	}
	effects := &c.generator.writableAwaitHandler().effects
	if effects.entries == nil {
		*effects = c.newAwaitFunctionEffects()
	}
	return effects
}

func (c *compiler) newAwaitFunctionEffects() awaitFunctionEffects {
	return awaitFunctionEffects{types: c.generationTypes(), functions: c.functions, entries: make(map[*ast.FnDecl]*awaitFunctionEffect)}
}

func awaitReadOnlyReturn(fn *ast.FnDecl) bool {
	if len(fn.Body.Stmts) != 1 {
		return false
	}
	ret, ok := fn.Body.Stmts[0].(*ast.ReturnStmt)
	return ok && !expressionMayHaveEffects(ret.Value)
}

func awaitLocalFunction(call *ast.CallExpr, functions map[string]*ast.FnDecl) *ast.FnDecl {
	if ident, ok := call.Func.(*ast.Ident); ok {
		if function := functions[ident.Name]; isCompiledLocalFunction(function) {
			return function
		}
	}
	return nil
}

func (s *awaitFunctionEffects) add(function *ast.FnDecl) *awaitFunctionEffect {
	entry := &awaitFunctionEffect{function: function}
	s.entries[function] = entry
	return entry
}

func (s *awaitFunctionEffects) summary(function *ast.FnDecl) *awaitFunctionEffect {
	if entry := s.entries[function]; entry != nil {
		return entry
	}
	root := s.add(function)
	discovered := []*awaitFunctionEffect{root}
	for index := 0; index < len(discovered); index++ {
		s.collect(discovered[index], &discovered)
	}
	// Propagate through reverse call edges until even recursive groups settle.
	queue := discovered
	for index := 0; index < len(queue); index++ {
		current := queue[index]
		for _, caller := range current.callers {
			if caller.effect.merge(current, caller.roots) {
				queue = append(queue, caller.effect)
			}
		}
	}
	for _, entry := range discovered {
		entry.callers = nil
		entry.complete = true
	}
	return root
}

func (s *awaitFunctionEffects) collect(entry *awaitFunctionEffect, pending *[]*awaitFunctionEffect) {
	c := compiler{models: s.types.models, vars: make(map[string]valType, len(entry.function.Params))}
	registerCallableParams(&c, entry.function.Params)
	objects := awaitObjectCaptures{
		types: s.types, vars: c.vars, query: awaitQueryCapture{enabled: true},
		effects: s, discovery: &awaitEffectDiscovery{entry: entry, pending: pending},
	}
	walker := asyncCaptures{shadow: make(map[string]int), trackWrites: true, objects: &objects}
	walker.block(entry.function.Body)
	entry.regions = objects.access
	entry.rebound = objects.rebound
	entry.synchronizes = objects.synchronizes
	entry.diagnostic = objects.diagnostic
	entry.sendsOnChannel = objects.sendsOnChannel
	entry.advancesPeer = objects.advancesPeer
	for name, access := range entry.regions {
		if entry.rebound[access.root] {
			access.root = ""
			entry.regions[name] = access
		}
		entry.writes = entry.writes || access.write
	}
}

func (e *awaitFunctionEffect) merge(callee *awaitFunctionEffect, roots map[string]string) bool {
	changed := false
	for name, access := range callee.regions {
		access.root = roots[access.root]
		if e.rebound[access.root] {
			access.root = ""
		}
		previous, exists := e.regions[name]
		access = mergeAwaitObjectAccess(previous, access, exists)
		if exists && previous == access {
			continue
		}
		if e.regions == nil {
			e.regions = make(map[string]awaitObjectAccess)
		}
		e.regions[name] = access
		changed = true
	}
	e.writes = e.writes || callee.writes
	if callee.synchronizes && !e.synchronizes {
		e.synchronizes = true
		changed = true
	}
	if callee.diagnostic && !e.diagnostic {
		e.diagnostic = true
		changed = true
	}
	if callee.sendsOnChannel && !e.sendsOnChannel {
		e.sendsOnChannel = true
		changed = true
	}
	if callee.advancesPeer && !e.advancesPeer {
		e.advancesPeer = true
		changed = true
	}
	return changed
}

func (a *awaitObjectCaptures) observeCall(call *ast.CallExpr, shadow map[string]int) bool {
	effects := a.effects
	if effects == nil {
		return false
	}
	function := awaitLocalFunction(call, effects.functions)
	if function == nil {
		return effects.observeNative(call, a, shadow)
	}
	roots := awaitCallRoots(call, function, a, shadow)
	discovery := a.discovery
	if discovery == nil {
		effects.summary(function).apply(a, roots)
		return true
	}
	callee := effects.entries[function]
	if callee == nil {
		callee = effects.add(function)
		*discovery.pending = append(*discovery.pending, callee)
	}
	if callee.complete {
		callee.apply(a, roots)
	} else {
		callee.callers = append(callee.callers, awaitEffectCaller{effect: discovery.entry, roots: roots})
	}
	return true
}

func awaitCallRoots(call *ast.CallExpr, function *ast.FnDecl, objects *awaitObjectCaptures, shadow map[string]int) map[string]string {
	position := 0
	var roots map[string]string
	for _, argument := range call.Args {
		param := awaitParameter(function.Params, argument.Name, &position)
		if param == nil || param.Type == nil || param.Type.IsList || param.Spread {
			continue
		}
		if root := objects.pointerRoot(argument.Value, param.Type.Name, shadow); root != "" {
			if roots == nil {
				roots = make(map[string]string)
			}
			roots[param.Name] = root
		}
	}
	return roots
}

// Passing a native reference does not itself access its pointee. The resolver
// owns that access and its synchronization. Compiler-inserted Go value copies
// still participate in the dependency analysis.
func (s *awaitFunctionEffects) observeNative(call *ast.CallExpr, objects *awaitObjectCaptures, shadow map[string]int) bool {
	name, ok := call.Func.(*ast.Ident)
	if !ok {
		return false
	}
	fn := s.functions[name.Name]
	if fn == nil || !hasDirective(fn.Directives, "native") {
		return false
	}
	objects.synchronizes = true
	position := 0
	for _, argument := range call.Args {
		param := awaitParameter(fn.Params, argument.Name, &position)
		if param != nil && nativeCopiesModelValue(param.Type, s.types.models) {
			root := objects.pointerRoot(argument.Value, param.Type.Name, shadow)
			objects.recordRoot(param.Type.Name, root, false)
			objects.readModelSlots(s.types.models[param.Type.Name], root)
		}
	}
	return true
}

func awaitParameter(params []*ast.ParamDecl, name string, position *int) *ast.ParamDecl {
	if name != "" {
		for _, param := range params {
			if param.Name == name {
				return param
			}
		}
		return nil
	}
	if *position >= len(params) {
		return nil
	}
	param := params[*position]
	if !param.Spread {
		*position = *position + 1
	}
	return param
}

func (e *awaitFunctionEffect) apply(objects *awaitObjectCaptures, roots map[string]string) {
	objects.synchronizes = objects.synchronizes || e.synchronizes
	objects.diagnostic = objects.diagnostic || e.diagnostic
	objects.sendsOnChannel = objects.sendsOnChannel || e.sendsOnChannel
	objects.advancesPeer = objects.advancesPeer || e.advancesPeer
	for name, access := range e.regions {
		access.root = roots[access.root]
		objects.recordAccess(name, access)
	}
}
