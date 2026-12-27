package codegen

import (
	"slices"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func (a *loadDemandAnalysis) expression(expr ast.Expr) []loadOrigin {
	origins := a.expressionValue(expr)
	if a.objectStorage && len(origins) != 0 && origins[0].demand.object == nil && !expr.IsListType() && inferred.StructuredType(expr.GetTypeTag()) && !expr.IsQueryBuilderType() {
		return []loadOrigin{loadObjectOrigin(newLoadObject(origins))}
	}
	return origins
}

func (a *loadDemandAnalysis) expressionValue(expr ast.Expr) []loadOrigin {
	switch value := expr.(type) {
	case *ast.Ident:
		return a.lookupObject(value)
	case *ast.MemberExpr:
		return a.member(value)
	case *ast.CallExpr:
		return a.call(value)
	case *ast.BinaryExpr:
		a.binary(value)
	case *ast.UnaryExpr:
		origins := a.expression(value.Value)
		if value.Op == "?" {
			return origins
		}
		a.consume(origins)
	case *ast.ElvisExpr:
		return append(slices.Clone(a.expression(value.Left)), a.expression(value.Right)...)
	case *ast.LambdaExpr:
		return a.conditionalBlock(value.Body, lambdaOriginBindings(value, nil), true, false)
	case *ast.ListExpr:
		var origins []loadOrigin
		for _, item := range value.Items {
			origins = append(origins, a.expression(item)...)
		}
		return origins
	case *ast.ObjectExpr:
		return a.object(value)
	case *ast.WhenExpr:
		return a.when(value)
	case *ast.TemplateString:
		for _, part := range value.Parts {
			a.consume(a.expression(part))
		}
	case *ast.RangeExpr:
		a.consume(a.expression(value.Start))
		a.consume(a.expression(value.End))
	case *ast.TransactionExpr:
		return a.block(value.Body, nil, true, false)
	case *ast.AsyncExpr:
		a.consume(a.conditionalBlock(value.Body, nil, true, false))
	case *ast.AwaitExpr:
		return a.awaitValue(value)
	case *ast.YieldExpr:
		origins := a.expression(value.Value)
		a.loopYields = append(a.loopYields, origins...)
		return origins
	case *ast.ForStmt:
		return a.loopValue(value)
	}
	return nil
}

func (a *loadDemandAnalysis) awaitValue(await *ast.AwaitExpr) []loadOrigin {
	var inline [1]loadAwaitResult
	results, returned := a.awaitResults(await.Body, inline[:0], a.valueReturns.public)
	a.valueReturns.origins = append(a.valueReturns.origins, returned...)
	if len(results) == 0 {
		return nil
	}
	return results[len(results)-1].origins
}

func (a *loadDemandAnalysis) binary(value *ast.BinaryExpr) {
	if value.Op == "==" || value.Op == "!=" {
		if isNullLiteral(value.Left) || isNullLiteral(value.Right) {
			a.presence(a.expression(value.Left))
			a.presence(a.expression(value.Right))
		} else {
			seen := a.consumeEquality(a.expression(value.Left), nil)
			a.consumeEquality(a.expression(value.Right), seen)
		}
		return
	}
	a.consume(a.expression(value.Left))
	a.consume(a.expression(value.Right))
}

// Model equality reads identity. Scalar constructor arguments already record
// their value reads; opaque values retain their complete declared contract.
func (a *loadDemandAnalysis) consumeEquality(origins []loadOrigin, seen map[*loadObject]bool) map[*loadObject]bool {
	for _, origin := range origins {
		if object := origin.demand.object; object != nil {
			if seen == nil {
				seen = make(map[*loadObject]bool)
			}
			if seen[object] {
				continue
			}
			seen[object] = true
			seen = a.consumeEquality(object.base, seen)
			object.eachField(func(fields []loadOrigin) { seen = a.consumeEquality(fields, seen) })
		} else if model := a.originModel(origin); model != nil {
			if len(origin.path) > 0 {
				a.add(origin, []string{primaryKeyFieldName(model)})
			}
		} else {
			a.consume([]loadOrigin{origin})
		}
	}
	return seen
}

func (a *loadDemandAnalysis) call(call *ast.CallExpr) []loadOrigin {
	if member, block := scopeLetBlock(call); block != nil {
		origins := a.expression(member.Object)
		a.presence(origins)
		return a.conditionalBlock(block.Body, lambdaOriginBindings(block, origins), true, false)
	}
	if isLoadObjectConstructor(call) {
		return a.constructedObject(call)
	}
	if a.demands == nil {
		if origins, handled := a.selectedQueryCall(call); handled {
			return origins
		}
	}
	if a.writebacks != nil {
		if origins, handled := a.writebackCall(call); handled {
			return origins
		}
	}
	if a.forwardReturns {
		if id, ok := call.Func.(*ast.Ident); ok {
			fn := a.functions[id.Name]
			if isCompiledLocalFunction(fn) && returnsStructuredValue(fn) && traceStructuredArguments(fn, a.models) {
				return a.forwardedResults(call, fn)
			}
		}
	}
	external := a.consumeCallArguments(call)
	if demand := a.callDemand(call); demand != nil {
		if member, ok := call.Func.(*ast.MemberExpr); ok {
			a.expression(member.Object)
		}
		origins := []loadOrigin{{demand: demand}}
		if external {
			object := newLoadObject(origins)
			a.markExternal(object, call.IsNullable() || call.IsListType() || a.models[demand.model] != nil)
			return []loadOrigin{loadObjectOrigin(object)}
		}
		return origins
	}
	if member, ok := call.Func.(*ast.MemberExpr); ok {
		a.consume(a.expression(member.Object))
	} else {
		a.consume(a.expression(call.Func))
	}
	return nil
}

// The call is still the source of reads made inside the helper. In addition,
// trace its returned arguments back to this invocation's actual reads. Using
// the ordinary writeback frames keeps lexical copies and recursion separate.
func (a *loadDemandAnalysis) forwardedResults(call *ast.CallExpr, fn *ast.FnDecl) []loadOrigin {
	bindings := a.writebackArguments(call, fn)
	external := false
	if len(a.external) != 0 {
		for _, args := range bindings {
			if a.hasExternalStorage(args) {
				external = true
				break
			}
		}
	}
	calls := &writebackCalls{inputsOnly: true, current: &writebackInvocation{}}
	trace := loadDemandAnalysis{models: a.models, functions: a.functions, controlDepth: a.controlDepth,
		writebacks: &loadWritebacks{calls: calls}}
	origins := trace.traceBoundCall(call, fn, bindings)
	if !calls.readsInside && !external {
		return origins
	}
	source := loadOrigin{demand: a.callDemand(call)}
	// A base query alongside a returned object needs its own writable slots.
	// Otherwise a later assignment loses the actual source of that field.
	if external || a.objectStorage && !call.IsListType() && len(origins) > 0 && origins[0].demand.object != nil {
		object := newLoadObject([]loadOrigin{source})
		if external {
			a.markExternal(object, call.IsNullable() || call.IsListType() || a.models[source.demand.model] != nil)
		}
		source = loadObjectOrigin(object)
	}
	return append(origins, source)
}

// A scalar helper cannot return a model alias. Trace its parameter reads
// with the same lexical rules as the caller. Other calls consume the model.
func (a *loadDemandAnalysis) consumeCallArguments(call *ast.CallExpr) bool {
	var fn *ast.FnDecl
	if ident, ok := call.Func.(*ast.Ident); ok {
		fn = a.functions[ident.Name]
	}
	external := false
	next := 0
	for _, arg := range call.Args {
		origins := a.expression(arg.Value)
		index := next
		if arg.Name == "" {
			next++
		} else if fn != nil {
			index = slices.IndexFunc(fn.Params, func(p *ast.ParamDecl) bool { return p.Name == arg.Name })
		}
		if len(origins) == 0 {
			continue
		}
		if !external && len(a.external) != 0 && fn != nil && fn.ReturnType != nil && inferred.StructuredType(fn.ReturnType.Name) {
			external = a.hasExternalStorage(origins)
		}
		if !isCompiledLocalFunction(fn) || fn.ReturnType == nil || inferred.StructuredType(fn.ReturnType.Name) || hasVariadicParameter(fn) {
			a.consume(origins)
			continue
		}
		reads := a.functionParameterReads(fn)
		if index < 0 || index >= len(reads) || reads[index] == nil {
			a.consume(origins)
			continue
		}
		a.applyParameterReads(origins, reads[index])
	}
	return external
}

func (a *loadDemandAnalysis) applyParameterReads(origins []loadOrigin, reads *loadDemand) {
	for _, origin := range origins {
		if a.originModel(origin) != a.models[reads.model] {
			a.consume([]loadOrigin{origin})
			continue
		}
		if len(origin.path) != 0 && len(reads.paths) == 0 {
			a.add(origin, []string{primaryKeyFieldName(a.models[reads.model])})
		}
		for _, path := range reads.paths {
			a.add(origin, path)
		}
	}
}

func (a *loadDemandAnalysis) functionParameterReads(fn *ast.FnDecl) []*loadDemand {
	if reads, ok := a.parameterReads[fn]; ok {
		return reads
	}
	if a.parameterReads == nil {
		a.parameterReads = make(map[*ast.FnDecl][]*loadDemand)
	}
	// Recursion and object mutations need the complete parameter contract.
	a.parameterReads[fn] = nil
	if storage, _ := walkLoadInputs(fn.Body, func(ast.Expr) {}); storage {
		return nil
	}
	bindings := make(map[string][]loadOrigin)
	reads := make([]*loadDemand, len(fn.Params))
	for i, param := range fn.Params {
		if param.Type != nil && a.models[param.Type.Name] != nil {
			reads[i] = &loadDemand{model: param.Type.Name}
			bindings[param.Name] = []loadOrigin{{demand: reads[i]}}
		}
	}
	child := loadDemandAnalysis{models: a.models, functions: a.functions, parameterReads: a.parameterReads}
	child.consume(child.block(fn.Body, bindings, true, false))
	a.parameterReads[fn] = reads
	return reads
}

func (a *loadDemandAnalysis) selectedQueryCall(call *ast.CallExpr) ([]loadOrigin, bool) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	if member.Object != nil && member.Object.IsListType() && builtin.CollectionMethod(member.Field) == builtin.CollectionLambda && len(call.Args) == 1 {
		callback, ok := call.Args[0].Value.(*ast.LambdaExpr)
		if !ok {
			return nil, false
		}
		origins := a.expression(member.Object)
		bindings := lambdaOriginBindings(callback, origins)
		result := a.repeatedBlock(bindings, func(scope map[string][]loadOrigin) []loadOrigin {
			return a.conditionalBlock(callback.Body, scope, true, false)
		})
		switch member.Field {
		case "map":
			return result, true
		case "filter", "sortBy":
			a.consume(result)
			return origins, true
		default:
			a.consume(result)
			return nil, true
		}
	}
	return nil, false
}

// Explicit parameters preserve an outer it; only an implicit parameter or an
// explicit parameter named it shadows that binding.
func lambdaOriginBindings(callback *ast.LambdaExpr, origins []loadOrigin) map[string][]loadOrigin {
	if len(callback.Params) == 0 {
		return map[string][]loadOrigin{"it": origins}
	}
	bindings := make(map[string][]loadOrigin, len(callback.Params))
	for _, name := range callback.Params {
		bindings[name] = nil
	}
	bindings[callback.Params[0]] = origins
	return bindings
}

func (a *loadDemandAnalysis) callDemand(call *ast.CallExpr) *loadDemand {
	if a.queries != nil {
		if demand := a.queries[call]; demand != nil {
			return demand
		}
		if model := selectedQuerySource(call, a.models, a.functions); model != "" {
			demand := &loadDemand{model: model}
			a.queries[call] = demand
			return demand
		}
	} else if a.writebacks != nil {
		calls := a.writebacks.calls
		calls.readsInside = calls.readsInside || selectedQuerySource(call, a.models, a.functions) != ""
	} else if model, ok := directLoadModel(call); ok && len(call.Args) > 0 && a.demands != nil {
		argument := call.Args[0]
		if a.demands[argument] == nil {
			a.demands[argument] = &loadDemand{model: model}
		}
		return a.demands[argument]
	}
	return nil
}

func (a *loadDemandAnalysis) member(member *ast.MemberExpr) []loadOrigin {
	origins := a.expression(member.Object)
	if builtin.IsDebugProperty(member) {
		return origins
	}
	return a.memberOrigins(origins, member)
}

func (a *loadDemandAnalysis) memberOrigins(origins []loadOrigin, member *ast.MemberExpr) []loadOrigin {
	result := make([]loadOrigin, 0, len(origins))
	for _, origin := range origins {
		if origin.demand.object != nil {
			result = append(result, a.objectField(origin.demand.object, member)...)
			continue
		}
		path := append(slices.Clone(origin.path), member.Field)
		structured := a.models[origin.demand.model] == nil
		if structured || validModelSelectionPath(origin.demand.model, path, a.models) {
			value := loadOrigin{demand: origin.demand, path: path}
			if structured && !inferred.StructuredType(member.GetTypeTag()) || !structured && a.originModel(value) == nil {
				a.add(value, nil)
			}
			result = append(result, value)
		} else {
			a.consume([]loadOrigin{origin})
		}
	}
	return result
}

func (a *loadDemandAnalysis) when(value *ast.WhenExpr) []loadOrigin {
	a.consume(a.expression(value.Subject))
	var result []loadOrigin
	for _, branch := range value.Branches {
		a.consume(a.expression(branch.Condition))
		result = append(result, a.branch(branch.Body)...)
	}
	return append(result, a.branch(value.Else)...)
}

func (a *loadDemandAnalysis) branch(expr ast.Expr) []loadOrigin {
	if block, ok := expr.(*ast.LambdaExpr); ok {
		return a.conditionalBlock(block.Body, nil, true, false)
	}
	return a.expression(expr)
}
