package codegen

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

// Native calls copy non-null models by value. Nested model fields are
// pointers and may flow into any compatible field of the result. Keep only
// references actually passed here. The native result itself can be fresh.
type nativeReference struct {
	model   nativeReferenceModel
	origins []loadOrigin
	next    *nativeReference
}

type nativeReferenceModel struct {
	decl        *ast.ModelDecl
	field       *ast.FieldDecl // An unopened field in a native argument's initial slots.
	descendants *loadInitial   // Lazily shared by the input and the returned model.
}

func (a *loadDemandAnalysis) nativeAliases(r *nativeReference, model *ast.ModelDecl, result []loadOrigin) []loadOrigin {
	var local [8]*loadInitial
	seen := local[:0]
	// A chain of native echoes retains the previous choices. Reserve
	// those rows before walking the unopened slots, which come first.
	result = slices.Clip(result)
	for ref := r; ref != nil; ref = ref.next {
		if ref.model.decl == model && ref.model.field == nil && len(ref.origins) > 1 {
			result = slices.Grow(result, len(ref.origins)+1)
			break
		}
	}
	return a.resolveNativeAliases(r, model, result, &seen)
}

func (a *loadDemandAnalysis) resolveNativeAliases(r *nativeReference, model *ast.ModelDecl, result []loadOrigin, seen *[]*loadInitial) []loadOrigin {
	for ; r != nil; r = r.next {
		if slots := r.model.descendants; slots != nil {
			if slices.Contains(*seen, slots) {
				continue
			}
			if r.model.decl == model || a.nativeReaches(r.model.decl, model) {
				*seen = append(*seen, slots)
				result = appendDistinctOrigins(result, r.model.nativeSlot(model.Name))
				result = a.resolveNativeAliases(slots.native, model, result, seen)
			}
			continue
		}
		if r.model.decl != model {
			continue
		}
		if r.model.field == nil {
			result = appendDistinctOrigins(result, r.origins)
			continue
		}
		member := ast.MemberExpr{Field: r.model.field.Name}
		member.SetTypeTag(model.Name)
		member.SetListType(r.model.field.Type.IsList)
		for _, source := range r.origins {
			// The original slot is shared with a later read of the input. A
			// write to the input after the call must not change this reference.
			bound := a.nativeInputField(source.demand.object, &member)
			for _, candidate := range bound {
				candidate.demand.nativeIndirect = true
			}
			result = appendDistinctOrigins(result, bound)
		}
	}
	return result
}

func (a *loadDemandAnalysis) nativeWriteback(call *ast.CallExpr, fn *ast.FnDecl) ([]loadOrigin, bool) {
	if fn == nil || fn.Body != nil || !hasDirective(fn.Directives, "native") {
		return nil, false
	}
	result := unwrapResultType(fn.ReturnType)
	if result == nil || a.nativeDecl(result.Name) == nil {
		return nil, false
	}
	object := newLoadObject(nil)
	object.origin.opaqueMembers = true
	var local [8]*loadObject
	var groups [8]nativeReferenceModel
	seen, next := nativeWalk{objects: local[:0], groups: groups[:0]}, 0
	var refs *nativeReference
	for _, arg := range call.Args {
		values := a.expression(arg.Value)
		index := loadArgumentIndex(fn, arg, &next)
		if len(values) == 0 {
			continue
		}
		if a.channels != nil {
			a.exposeChannels(values)
		}
		a.consumeOrigins(values, nil, true)
		if index >= 0 && index < len(fn.Params) {
			typ := fn.Params[index].Type
			// A native receiver can return a queued pointer, including
			// one nested in a record. Follow this channel's own sends.
			for structuredChannel(typ) {
				typ = typ.TypeArgs[0]
				values = channelPayloads(values)
			}
			if len(values) == 0 {
				continue
			}
			if a.nativeDecl(typ.Name) != nil {
				if typ.IsList {
					values = a.nativeListOrigins(values, true)
				} else {
					values = nativeValueOrigins(values)
				}
			}
			refs = a.nativeReferences(values, typ.Name, typ.Nullable || typ.IsList, refs, &seen)
		}
	}
	origins := []loadOrigin{loadObjectOrigin(object)}
	if refs != nil {
		object.initialFields().native = refs
		if result.Nullable || result.IsList {
			origins = a.nativeAliases(refs, a.nativeDecl(result.Name), origins)
		}
	}
	return origins, true
}

// A branch can return an in-memory value or a bare query. Keep their
// identities separate regardless of which branch occurs first.
func nativeValueOrigins(values []loadOrigin) []loadOrigin {
	var rows []loadOrigin
	for i, value := range values {
		if value.demand.object != nil {
			continue
		}
		if rows == nil {
			rows = slices.Clone(values)
		}
		rows[i] = loadObjectOrigin(newLoadObject(values[i : i+1 : i+1]))
	}
	if rows == nil {
		return values
	}
	return rows
}

// One traversal per call. A group may be visible through disjoint model
// types, so its identity alone cannot tell us which children were visited.
type nativeWalk struct {
	objects []*loadObject
	groups  []nativeReferenceModel
}

func (a *loadDemandAnalysis) nativeReferences(values []loadOrigin, model string, reference bool, refs *nativeReference, seen *nativeWalk) *nativeReference {
	decl := a.nativeDecl(model)
	if decl == nil {
		return refs
	}
	if reference && len(values) != 0 {
		refs = &nativeReference{nativeReferenceModel{decl: decl}, values, refs}
	}
	for index, value := range values {
		object := value.demand.object
		if object == nil || slices.Contains(seen.objects, object) {
			continue
		}
		seen.objects = append(seen.objects, object)
		object.eachNamedField(func(name string, children []loadOrigin) {
			field := modelField(decl, name)
			if field != nil && field.Type != nil {
				if field.Type.IsList {
					children = a.nativeListOrigins(children, true)
				}
				refs = a.nativeReferences(children, field.Type.Name, true, refs, seen)
			}
		})
		if _, external := a.external[object]; object.origin.opaqueMembers || len(object.base) != 0 || external {
			refs = a.nativeInitialReferences(decl, object, values[index:index+1:index+1], refs, seen)
		}
	}
	return refs
}

func (a *loadDemandAnalysis) nativeInitialReferences(model *ast.ModelDecl, object *loadObject, origin []loadOrigin, refs *nativeReference, seen *nativeWalk) *nativeReference {
	// Earlier resolvers may have placed a concrete pointer under an unopened
	// field. Keep those inputs separate from the slots added by this call.
	var inputs *nativeReference
	if object.initial != nil {
		inputs = object.initial.native
	}
	for _, field := range model.Fields {
		target := a.nativeTarget(field)
		if target == nil {
			continue
		}
		if _, written := object.get(field.Name); written {
			continue
		}
		if object.initial != nil {
			if _, opened := object.initial.get(field.Name); opened {
				continue
			}
		}
		if object.origin.nativeSummary || a.nativeGroupField(object, target) {
			group := object.nativeGroup(target, inputs)
			if next := group.addTo(refs); next != refs {
				refs = a.nativeArgumentChildren(target, inputs, next, seen)
			}
			continue
		}
		refs = &nativeReference{nativeReferenceModel{decl: target, field: field}, origin, refs}
	}
	return refs
}

func (a *loadDemandAnalysis) nativeGroupField(object *loadObject, target *ast.ModelDecl) bool {
	return (object.origin.opaqueMembers || object.origin.nativeIndirect && len(object.base) == 0) && slices.ContainsFunc(target.Fields, a.nativeRelation)
}

// A query-backed child needs its real relation path even when the model
// recurs. A typed native return may choose any of several parallel edges.
// Carry those paths on one row per target without opening a new object
// for every combination of edges in a chain of calls.
func (a *loadDemandAnalysis) nativeInputField(object *loadObject, member *ast.MemberExpr) []loadOrigin {
	if member.IsListType() {
		return a.nativeListOrigins(a.initialObjectField(object, member), true)
	}
	if !object.origin.nativeIndirect || len(object.base) == 0 {
		return a.initialObjectField(object, member)
	}
	initial := object.initialFields()
	if values, ok := initial.get(member.Field); ok {
		return values
	}
	// A reference captured before an override still reads the original slot,
	// on its own path instead of sharing current sibling inputs.
	if _, written := object.get(member.Field); written {
		return a.initialObjectField(object, member)
	}
	model := a.originModel(object.base[0])
	if model == nil {
		// A record returned by a helper has no stored relation path.
		return a.initialObjectField(object, member)
	}
	var names []string
	for _, field := range model.Fields {
		target := a.nativeTarget(field)
		if target == nil || target.Name != member.GetTypeTag() || field.Type.IsList {
			continue
		}
		if _, written := object.get(field.Name); written {
			continue
		}
		if _, opened := initial.get(field.Name); opened {
			continue
		}
		names = append(names, field.Name)
	}
	if len(names) < 2 {
		return a.initialObjectField(object, member)
	}
	child := &loadDemand{model: member.GetTypeTag(), nativeSummary: true}
	for _, source := range object.base {
		source.demand.addBranch(nativeBranch{prefix: source.path, names: names, child: child}, a.models)
	}
	row := newLoadObject([]loadOrigin{{demand: child}})
	values := []loadOrigin{loadObjectOrigin(row)}
	for _, name := range names {
		initial.set(name, values)
	}
	return values
}

// An earlier call can have stored a pointer in the wrapper. Look at its
// current children at this call boundary, before a later write can replace
// them. An unopened slot is still resolved lazily through its original owner.
func (a *loadDemandAnalysis) nativeArgumentChildren(root *ast.ModelDecl, inputs, refs *nativeReference, seen *nativeWalk) *nativeReference {
	for ref := inputs; ref != nil; ref = ref.next {
		target := ref.model.decl
		if target != root && !a.nativeReaches(root, target) {
			continue
		}
		if slots := ref.model.descendants; slots != nil {
			if slices.Contains(seen.groups, ref.model) {
				continue
			}
			seen.groups = append(seen.groups, ref.model)
			for _, slot := range slots.fields {
				name := slot.name
				if name == target.Name || a.nativeReaches(target, a.nativeDecl(name)) {
					refs = a.nativeReferences(slot.origins, name, false, refs, seen)
				}
			}
			refs = a.nativeArgumentChildren(target, slots.native, refs, seen)
			continue
		}
		values := ref.origins
		if field := ref.model.field; field != nil {
			owner := values[0].demand.object
			if owner.initial == nil {
				continue
			}
			values = owner.initial.values(field.Name)
		}
		refs = a.nativeReferences(values, target.Name, false, refs, seen)
	}
	return refs
}

// An opaque input can return a grandchild before a single relation is
// opened. Keep a shared slot per reachable model rather than enumerating
// paths through a possibly cyclic graph. Opening an actual field still
// creates its own direct slot, with the shared row as an alternative.
func (object *loadObject) nativeGroup(target *ast.ModelDecl, inputs *nativeReference) nativeReferenceModel {
	if object.origin.nativeSummary {
		// A child passed on its own cannot return an unrelated sibling.
		return nativeReferenceModel{decl: target, descendants: inputs.model.descendants}
	}
	initial := object.initialFields()
	for saved := initial.native; saved != nil; saved = saved.next {
		if saved.model.decl == target && saved.model.descendants != nil {
			return saved.model
		}
	}
	model := nativeReferenceModel{decl: target, descendants: &loadInitial{native: inputs}}
	initial.native = &nativeReference{model: model, next: initial.native}
	return model
}

func (model nativeReferenceModel) addTo(refs *nativeReference) *nativeReference {
	for r := refs; r != nil; r = r.next {
		if r.model == model {
			return refs
		}
	}
	return &nativeReference{model: model, next: refs}
}

func (model nativeReferenceModel) nativeSlot(name string) []loadOrigin {
	s := model.descendants
	if values := s.values(name); values != nil {
		return values
	}
	row := newLoadObject(nil)
	row.origin.opaqueMembers = true
	row.origin.nativeSummary = true
	row.initialFields().native = &nativeReference{model: model}
	values := []loadOrigin{loadObjectOrigin(row)}
	s.set(name, values)
	return values
}

func (a *loadDemandAnalysis) nativeRelation(field *ast.FieldDecl) bool {
	return a.nativeTarget(field) != nil
}

func (a *loadDemandAnalysis) nativeTarget(field *ast.FieldDecl) *ast.ModelDecl {
	if field.Type == nil || field.Computed != nil {
		return nil
	}
	return a.nativeDecl(field.Type.Name)
}

// Direct fields are handled separately. A match here requires at least
// one edge, including for a self-reference. Keep small walks on the stack.
func (a *loadDemandAnalysis) nativeReaches(root, target *ast.ModelDecl) bool {
	var local [32]*ast.ModelDecl
	local[0] = root
	queue := local[:1]
	for i := 0; i < len(queue); i++ {
		for _, field := range queue[i].Fields {
			child := a.nativeTarget(field)
			if child == nil {
				continue
			}
			if child == target {
				return true
			}
			if !slices.Contains(queue, child) {
				if len(queue) == cap(queue) {
					return a.largeNativeGraph(root, target)
				}
				queue = append(queue, child)
			}
		}
	}
	return false
}

// Reuse one workspace across a large resolver graph. The mark set tracks
// only real children, so a root without a cycle does not reach itself.
type nativeGraph struct {
	queue  []*ast.ModelDecl
	marked map[*ast.ModelDecl]bool
}

func (a *loadDemandAnalysis) largeNativeGraph(root, target *ast.ModelDecl) bool {
	if a.nativeState == nil {
		a.nativeState = &loadNativeState{}
	}
	if a.nativeState.graph == nil {
		a.nativeState.graph = &nativeGraph{marked: make(map[*ast.ModelDecl]bool)}
	}
	g := a.nativeState.graph
	clear(g.marked)
	g.queue = append(g.queue[:0], root)
	for i := 0; i < len(g.queue); i++ {
		for _, field := range g.queue[i].Fields {
			child := a.nativeTarget(field)
			if child == nil || g.marked[child] {
				continue
			}
			if child == target {
				return true
			}
			g.marked[child] = true
			if child != root {
				g.queue = append(g.queue, child)
			}
		}
	}
	return false
}

// Follow a concrete record path without classifying that record as a
// database model. Both single values and list elements can hold model pointers.
func (a *loadDemandAnalysis) nativeOrigin(origin loadOrigin) *ast.ModelDecl {
	decl := a.nativeDecl(origin.demand.model)
	for _, part := range origin.path {
		field := modelField(decl, part)
		if field == nil || field.Type == nil {
			return nil
		}
		decl = a.nativeDecl(field.Type.Name)
	}
	return decl
}

// A helper returning a record receives a selection for the record's
// contents. Passing nil would fetch all columns but erase deeper reads
// through the resolver's return value. Preserve those reads independently.
func (a *loadDemandAnalysis) nativeRecordRead(origin loadOrigin) {
	decl := a.nativeOrigin(origin)
	if decl == nil {
		a.add(origin, nil)
		return
	}
	// The root record was registered by nativeOrigin. Cache only complete
	// layouts here. A recursive child can be truncated by its current parent.
	views := a.nativeState.records
	view := views[decl.Name]
	if view.stored == nil {
		view.decl = decl
		view.stored = a.nativeStoredFields(decl.Name, make(map[string]*loadDemand))
		views[decl.Name] = view
	}
	if branches := origin.demand.branches(); branches != nil {
		for _, edge := range branches.edges {
			if edge.child == view.stored && len(edge.names) == 0 && slices.Equal(edge.prefix, origin.path) {
				return
			}
		}
	}
	origin.demand.addBranch(nativeBranch{prefix: origin.path, child: view.stored}, a.models)
}

// Store one layout per concrete record. On recursion the field itself
// remains selected, without enumerating an unbounded chain of wrappers.
func (a *loadDemandAnalysis) nativeStoredFields(name string, seen map[string]*loadDemand) *loadDemand {
	if cached, known := seen[name]; known {
		return cached
	}
	seen[name] = nil
	row := &loadDemand{model: name}
	for _, field := range a.nativeDecl(name).Fields {
		if field.Type == nil || field.Computed != nil {
			continue
		}
		if a.records[name] != nil && a.nativeTarget(field) != nil {
			if child := a.nativeStoredFields(field.Type.Name, seen); child != nil {
				row.addBranch(nativeBranch{names: []string{field.Name}, child: child}, a.models)
				continue
			}
		} else if a.models[field.Type.Name] != nil {
			continue
		}
		row.paths = append(row.paths, []string{field.Name})
	}
	seen[name] = row
	return row
}

// Only the native alias walk needs a uniform view of concrete records
// and models. Reuse each view for pointer comparisons within the walk and
// never register it as a model for SQL or relation loading.
func (a *loadDemandAnalysis) nativeDecl(name string) *ast.ModelDecl {
	if model := a.models[name]; model != nil {
		return model
	}
	record := a.records[name]
	if record == nil {
		return nil
	}
	if a.nativeState == nil {
		a.nativeState = &loadNativeState{}
	}
	if a.nativeState.records == nil {
		a.nativeState.records = make(map[string]nativeRecordView)
	}
	if view := a.nativeState.records[name].decl; view != nil {
		return view
	}
	view := &ast.ModelDecl{Name: record.Name, Fields: record.Fields}
	a.nativeState.records[name] = nativeRecordView{decl: view}
	return view
}

type nativeRecordView struct {
	decl   *ast.ModelDecl
	stored *loadDemand
}

type loadNativeState struct {
	records map[string]nativeRecordView
	queries queryDemands
	rows    map[*loadDemand][]*loadObject
	graph   *nativeGraph
}

// A native slice can contain model pointers or records with pointer
// fields. Track the slots that a resolver can expose through either path.
func (a *loadDemandAnalysis) nativeListOrigins(origins []loadOrigin, create bool) []loadOrigin {
	var result []loadOrigin
	for index, origin := range origins {
		if origin.demand.object != nil || create && a.nativeOrigin(origin) == nil {
			continue
		}
		var rows []*loadObject
		if a.nativeState != nil {
			rows = a.nativeState.rows[origin.demand]
		}
		match := slices.IndexFunc(rows, func(row *loadObject) bool { return slices.Equal(row.base[0].path, origin.path) })
		if match < 0 && !create {
			continue
		}
		if result == nil {
			result = slices.Clone(origins)
		}
		if match >= 0 {
			result[index] = loadObjectOrigin(rows[match])
			continue
		}
		if a.nativeState == nil {
			a.nativeState = &loadNativeState{}
		}
		if a.nativeState.rows == nil {
			a.nativeState.rows = make(map[*loadDemand][]*loadObject)
		}
		row := newLoadObject(origins[index : index+1 : index+1])
		a.nativeState.rows[origin.demand] = append(rows, row)
		origin.demand.nativeList = true
		result[index] = loadObjectOrigin(row)
	}
	if result != nil {
		return result
	}
	return origins
}
