package codegen

import (
	"maps"
	"slices"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Object slots follow generated Go storage: values copy top-level slots, model
// and nullable bindings share storage, and structured fields point to children.
// Initial slots are shared so lazy input members preserve nested aliases.
type loadObject struct {
	loadObjectFields
	origin  loadDemand
	initial *loadInitial
	base    []loadOrigin
}

// Keep native aliases with the shared, lazily materialized initial
// fields. Ordinary model wrappers need neither the alias set nor a map.
type loadInitial struct {
	loadObjectFields
	native *nativeReference
}

type loadObjectSlot struct {
	name    string
	origins []loadOrigin
}

// Keep fields in assignment order. Most wrappers have one or two slots,
// so only wide objects pay for a name index.
type loadObjectFields struct {
	fields []loadObjectSlot
	index  map[string]int
}

func newLoadObject(base []loadOrigin) *loadObject {
	object := &loadObject{base: base}
	object.origin.object = object
	return object
}

func loadObjectOrigin(object *loadObject) loadOrigin {
	return loadOrigin{demand: &object.origin}
}

func (object *loadObject) initialFields() *loadInitial {
	if object.initial == nil {
		object.initial = &loadInitial{}
	}
	return object.initial
}

func walkLoadInputs(body *ast.Block, visit func(ast.Expr)) (storage, writes bool) {
	ast.Walk(body, ast.Visitor{
		Stmt: func(statement ast.Stmt) {
			if assignment, ok := statement.(*ast.AssignStmt); ok {
				_, member := assignment.Target.(*ast.MemberExpr)
				storage = storage || member
				writes = writes || inferred.StructuredType(assignment.Target.GetTypeTag())
			}
		},
		Expr: func(expression ast.Expr) {
			switch value := expression.(type) {
			case *ast.ObjectExpr:
				storage = true
			case *ast.CallExpr:
				storage = storage || isLoadObjectConstructor(value)
			case *ast.BinaryExpr:
				if structuredSend(value) {
					storage, writes = true, true
				}
			}
			visit(expression)
		},
	})
	return storage, writes
}

func (object *loadObjectFields) position(name string) int {
	if object.index != nil {
		return object.index[name] - 1
	}
	for i := range object.fields {
		if object.fields[i].name == name {
			return i
		}
	}
	return -1
}

func (object *loadObjectFields) get(name string) ([]loadOrigin, bool) {
	index := object.position(name)
	if index < 0 {
		return nil, false
	}
	return object.fields[index].origins, true
}

func (object *loadObjectFields) values(name string) []loadOrigin {
	origins, _ := object.get(name)
	return origins
}

func (object *loadObjectFields) set(name string, value []loadOrigin) {
	if i := object.position(name); i >= 0 {
		object.fields[i].origins = value
		return
	}
	object.fields = append(object.fields, loadObjectSlot{name, value})
	if object.index != nil {
		object.index[name] = len(object.fields)
	} else if len(object.fields) > 8 {
		object.index = make(map[string]int, len(object.fields))
		for i := range object.fields {
			object.index[object.fields[i].name] = i + 1
		}
	}
}

func (object loadObjectFields) clone() loadObjectFields {
	return loadObjectFields{fields: slices.Clone(object.fields), index: maps.Clone(object.index)}
}

func (object *loadObject) eachField(visit func([]loadOrigin)) {
	object.eachNamedField(func(_ string, fields []loadOrigin) { visit(fields) })
}

func (object *loadObject) eachNamedField(visit func(string, []loadOrigin)) {
	for _, field := range object.fields {
		visit(field.name, field.origins)
	}
	if object.initial == nil {
		return
	}
	for _, field := range object.initial.fields {
		if object.position(field.name) < 0 {
			visit(field.name, field.origins)
		}
	}
}

func (a *loadDemandAnalysis) object(expression *ast.ObjectExpr) []loadOrigin {
	return a.objectFields(expression.Fields)
}

func (a *loadDemandAnalysis) objectFields(fields []*ast.NamedArg) []loadOrigin {
	object := newLoadObject(nil)
	for _, field := range fields {
		// A fresh literal has no inherited fields to shadow. Evaluate every
		// initializer, but only store slots that carry a query origin.
		if origins := a.expression(field.Value); len(origins) != 0 {
			object.set(field.Name, a.bindObject(origins, field.Value, field.ExpectedType))
		}
	}
	return []loadOrigin{loadObjectOrigin(object)}
}

// A list shares its storage, but a record is copied when put into a list,
// bound to an iteration variable or stored as the result of a callback.
func (a *loadDemandAnalysis) storedElement(expr ast.Expr) []loadOrigin {
	return a.bindObject(a.expression(expr), expr, nil)
}

func (a *loadDemandAnalysis) listElements(origins []loadOrigin, list ast.Expr) []loadOrigin {
	if len(origins) != 0 && origins[0].demand.object != nil && a.valueRecord(list.GetTypeTag()) {
		return a.copyLoadObjectSlots(origins, true)
	}
	return origins
}

func (a *loadDemandAnalysis) valueRecord(name string) bool {
	return name != "Channel" && a.models[name] == nil
}

func (a *loadDemandAnalysis) bindObject(origins []loadOrigin, expression ast.Expr, expected *ast.TypeRef) []loadOrigin {
	if !a.loadObjectValue(origins, expression, expected) {
		return origins
	}
	// Literals and channel receives already own their top-level slots.
	if _, fresh := expression.(*ast.ObjectExpr); fresh || structuredReceive(expression) {
		return origins
	}
	if call, ok := expression.(*ast.CallExpr); ok && isLoadObjectConstructor(call) {
		return origins
	}
	return a.copyLoadObjectSlots(origins, false)
}

func (a *loadDemandAnalysis) loadObjectValue(origins []loadOrigin, expression ast.Expr, expected *ast.TypeRef) bool {
	return len(origins) != 0 && origins[0].demand.object != nil && !expression.IsListType() && !expression.IsNullable() && a.valueRecord(expression.GetTypeTag()) && (expected == nil || a.models[expected.Name] == nil)
}

func (a *loadDemandAnalysis) bindLoadAliases(scope map[string][]loadOrigin, names []string, origins []loadOrigin, expression ast.Expr, expected *ast.TypeRef) {
	bound := a.bindObject(origins, expression, expected)
	copySlots := len(names) > 1 && a.loadObjectValue(bound, expression, expected) &&
		(expected == nil || !expected.Nullable && !expected.IsList)
	if copySlots && len(bound) == 1 && bound[0].demand.object.initial == nil {
		bindFreshLoadAliases(scope, names, bound)
		return
	}
	used := false
	for _, name := range names {
		if name == "_" {
			continue
		}
		// Scalar fan-out evaluates the initializer once. Each value alias has
		// its own top-level slots and shares the same reference fields.
		if used && copySlots {
			bound = a.copyLoadObjectSlots(bound, true)
		}
		scope[name] = bound
		used = true
	}
}

type loadAliasSlot struct {
	object  loadObject
	origins [1]loadOrigin
}

func bindFreshLoadAliases(scope map[string][]loadOrigin, names []string, bound []loadOrigin) {
	count := 0
	for _, name := range names {
		if name != "_" {
			count++
		}
	}
	object := bound[0].demand.object
	var slots []loadAliasSlot
	if count > 1 {
		object.shareInitialSlots()
		slots = make([]loadAliasSlot, count-1)
	}
	first := true
	for _, name := range names {
		if name == "_" {
			continue
		}
		if first {
			scope[name] = bound
			first = false
			continue
		}
		slot := &slots[0]
		slots = slots[1:]
		scope[name] = slot.bind(bound[0], true)
	}
}

func (object *loadObject) shareInitialSlots() {
	// Each owner can override the shared initialization in its private slots.
	object.initial = &loadInitial{loadObjectFields: object.loadObjectFields}
	object.loadObjectFields = loadObjectFields{}
}

func (a *loadDemandAnalysis) copyLoadObjectSlots(origins []loadOrigin, shareFresh bool) []loadOrigin {
	bound := copyLoadObjectSlots(origins, shareFresh)
	if len(a.external) == 0 {
		return bound
	}
	for i, origin := range origins {
		if _, external := a.external[origin.demand.object]; external {
			a.markExternal(bound[i].demand.object, false)
		}
	}
	return bound
}

// One record is the common case. Keep its binding and the object it
// points to in a single allocation, as for aliases of a fresh literal.
func (slot *loadAliasSlot) bind(origin loadOrigin, shareFresh bool) []loadOrigin {
	slot.origins[0] = origin
	slot.origins[0].demand = slot.object.copySlotsFrom(origin.demand.object, shareFresh)
	return slot.origins[:]
}

func (dst *loadObject) copySlotsFrom(src *loadObject, shareFresh bool) *loadDemand {
	if shareFresh && src.initial == nil {
		src.shareInitialSlots()
	} else {
		src.initialFields()
	}
	*dst = *src
	dst.loadObjectFields = src.loadObjectFields.clone()
	dst.origin.object = dst
	return &dst.origin
}

func copyLoadObjectSlots(origins []loadOrigin, shareFresh bool) []loadOrigin {
	if len(origins) == 1 && origins[0].demand.object != nil {
		return new(loadAliasSlot).bind(origins[0], shareFresh)
	}
	bound := slices.Clone(origins)
	for index, origin := range bound {
		if object := origin.demand.object; object != nil {
			bound[index].demand = new(loadObject).copySlotsFrom(object, shareFresh)
		}
	}
	return bound
}

func isLoadObjectConstructor(call *ast.CallExpr) bool {
	if call.ConstructorType == nil {
		return false
	}
	_, named := call.Func.(*ast.Ident)
	if member, ok := call.Func.(*ast.MemberExpr); ok {
		return member.SealedConstructor
	}
	return named
}

func (a *loadDemandAnalysis) constructedObject(call *ast.CallExpr) []loadOrigin {
	payload := a.objectFields(call.Args)
	if member, ok := call.Func.(*ast.MemberExpr); ok && member.SealedConstructor {
		object := newLoadObject(nil)
		object.set(member.Field, payload)
		return []loadOrigin{loadObjectOrigin(object)}
	}
	return payload
}

func (a *loadDemandAnalysis) lookupObject(expression *ast.Ident) []loadOrigin {
	if origins, exists := a.lookup(expression.Name); exists {
		return origins
	}
	if !a.objectStorage || !inferred.StructuredType(expression.GetTypeTag()) {
		return nil
	}
	external := slices.ContainsFunc(a.params, func(param *ast.ParamDecl) bool { return param.Name == expression.Name })
	if expression.IsListType() && !external {
		return nil
	}
	object := newLoadObject(nil)
	if external {
		a.markExternal(object, expression.IsNullable() || a.models[expression.GetTypeTag()] != nil)
	}
	origins := []loadOrigin{loadObjectOrigin(object)}
	a.scopes[0][expression.Name] = origins
	return origins
}

func (a *loadDemandAnalysis) objectField(object *loadObject, member *ast.MemberExpr) []loadOrigin {
	if origins, exists := object.get(member.Field); exists {
		return origins
	}
	return a.initialObjectField(object, member)
}

func (a *loadDemandAnalysis) initialObjectField(object *loadObject, member *ast.MemberExpr) []loadOrigin {
	if object.origin.opaqueMembers && a.nativeDecl(member.GetTypeTag()) == nil {
		return nil
	}
	if initial := object.initial; initial != nil {
		if origins, exists := initial.get(member.Field); exists {
			return origins
		}
	}
	var origins []loadOrigin
	if len(object.base) != 0 {
		// Dispatch the original typed model path without re-evaluating its AST.
		origins = a.memberOrigins(object.base, member)
	}
	_, external := a.external[object]
	if (object.origin.opaqueMembers || !member.IsListType() || external) && inferred.StructuredType(member.GetTypeTag()) {
		child := newLoadObject(origins)
		if external {
			a.markExternal(child, true)
		}
		origins = []loadOrigin{loadObjectOrigin(child)}
		child.origin.opaqueMembers = object.origin.opaqueMembers
		if initial := object.initial; initial != nil && initial.native != nil {
			// Resolve references against the same input graph, while retaining
			// the concrete member and its exact path back to a database query.
			child.initialFields().native = initial.native
			initial.set(member.Field, origins)
			origins = a.nativeAliases(initial.native, a.nativeDecl(member.GetTypeTag()), origins)
		}
	}
	if len(origins) != 0 {
		object.initialFields().set(member.Field, origins)
	}
	return origins
}

// Storage holds a set of possible origins. Reassigning a slot to itself
// must not multiply aliases on each conditional path or task replay.
func mergeLoadOrigins(previous, next []loadOrigin) []loadOrigin {
	if len(previous) == 0 && len(next) <= 1 {
		return slices.Clip(next)
	}
	for i, value := range next {
		if !hasLoadOrigin(previous, value) {
			// Stored slots may still be read by other aliases. Allocate
			// exactly once, after the first new row is known.
			combined := make([]loadOrigin, len(previous)+1, len(previous)+len(next)-i)
			copy(combined, previous)
			combined[len(previous)] = value
			return appendDistinctOrigins(combined, next[i+1:])
		}
	}
	return previous
}

// The caller owns the unused capacity. Reuse it when accumulating several
// alias sets, but never write into another slot's backing array.
func appendDistinctOrigins(dst, next []loadOrigin) []loadOrigin {
	for i, value := range next {
		if hasLoadOrigin(dst, value) {
			continue
		}
		if len(dst) == cap(dst) {
			dst = slices.Grow(dst, len(next)-i)
		}
		dst = append(dst, value)
	}
	return dst
}

func hasLoadOrigin(origins []loadOrigin, value loadOrigin) bool {
	return slices.ContainsFunc(origins, func(existing loadOrigin) bool {
		return existing.demand == value.demand && slices.Equal(existing.path, value.path)
	})
}

func (a *loadDemandAnalysis) assignObject(base []loadOrigin, member *ast.MemberExpr, value []loadOrigin, statement *ast.AssignStmt) bool {
	if len(base) == 0 || slices.ContainsFunc(base, func(origin loadOrigin) bool { return origin.demand.object == nil }) {
		return false
	}
	expected := &ast.TypeRef{Name: member.GetTypeTag(), IsList: member.IsListType(), Nullable: member.IsNullable()}
	for _, origin := range base {
		bound := a.bindObject(value, statement.Value, expected)
		object := origin.demand.object
		if a.external[object] {
			a.consume(bound)
			a.propagateExternal(bound)
		}
		// A write through one possible alias cannot replace every target.
		merge := len(base) > 1 || len(object.base) > 0 && object.base[0].demand.nativeSummary || object.origin.nativeSummary || a.controlDepth != 0 || statement.Op != "="
		var prior []loadOrigin
		if merge {
			prior = a.objectField(object, member)
		}
		if a.repeated != nil {
			a.recordRepeatedWrite(object, &statement.Pos, member.Field, -1, bound)
		}
		if a.writebacks != nil {
			a.writebacks.recordRepeatedWrites(object, &statement.Pos, member.Field, bound)
			if calls := a.writebacks.calls; calls != nil && calls.current.fn != nil {
				markStoredOrigins(bound, false)
			}
		}
		if merge {
			bound = mergeLoadOrigins(prior, bound)
		}
		origin.demand.object.set(member.Field, bound)
	}
	return true
}

func (a *loadDemandAnalysis) assignObjectBinding(scope map[string][]loadOrigin, depth int, target *ast.Ident, previous, value []loadOrigin, statement *ast.AssignStmt) bool {
	if !slices.ContainsFunc(previous, func(origin loadOrigin) bool { return origin.demand.object != nil }) && !slices.ContainsFunc(value, func(origin loadOrigin) bool { return origin.demand.object != nil }) {
		return false
	}
	expected := &ast.TypeRef{Name: target.GetTypeTag(), IsList: target.IsListType(), Nullable: target.IsNullable()}
	bound := a.bindObject(value, statement.Value, expected)
	if a.repeated != nil {
		a.recordRepeatedWrite(nil, &statement.Pos, "", depth, bound)
	}
	if a.controlDepth != 0 {
		bound = mergeLoadOrigins(previous, bound)
	}
	scope[target.Name] = bound
	return true
}

func (a *loadDemandAnalysis) conditionalBlock(body *ast.Block, bindings map[string][]loadOrigin, lastValue, publicReturn bool) []loadOrigin {
	a.controlDepth++
	defer func() { a.controlDepth-- }()
	return a.block(body, bindings, lastValue, publicReturn)
}
