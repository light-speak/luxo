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
	return a.replayAwait(body, nil, visit)
}

func (a *loadDemandAnalysis) replayAwait(body *ast.Block, shadows loadAwaitShadows, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	if group := a.enclosingAwait(); group != nil {
		return a.nestedAwait(group, body, shadows, visit)
	}
	return a.storageFlow(nil, body, visit)
}

func (a *loadDemandAnalysis) discardAwait(body *ast.Block, public bool) []loadOrigin {
	if body == nil {
		return nil
	}
	parent := a.valueReturns
	a.valueReturns = loadReturnFlow{public: public}
	_, returned := a.awaitSequence(body, nil, public, false)
	returned = append(returned, a.valueReturns.origins...)
	a.valueReturns = parent
	return returned
}

// Match compileAwaitBodyStatement and compileMixedAwaitBindings. Synchronous
// statements join the preceding tasks. A later assignment must not feed
// either a binding or a member back into that completed batch.
func (a *loadDemandAnalysis) awaitSequence(body *ast.Block, results []loadAwaitResult, public, collect bool) ([]loadAwaitResult, []loadOrigin) {
	if body == nil {
		return results, nil
	}
	depth := len(a.scopes)
	var returned []loadOrigin
	for i := 0; i < len(body.Stmts); {
		if !awaitProjectionTask(body.Stmts[i], collect) {
			statement := body.Stmts[i]
			returned = append(returned, a.statement(statement, public)...)
			if projectionEndsBlock(statement) {
				break
			}
			i++
			continue
		}
		start := i
		i++
		for i < len(body.Stmts) && awaitProjectionTask(body.Stmts[i], collect) {
			i++
		}
		batch := body
		if start != 0 || i != len(body.Stmts) {
			batch = &ast.Block{Stmts: body.Stmts[start:i]}
		}
		var flow []loadOrigin
		results, flow = a.awaitTasks(batch, results, public, collect)
		returned = append(returned, flow...)
	}
	a.scopes = a.scopes[:depth]
	return results, returned
}

func awaitProjectionTask(statement ast.Stmt, collect bool) bool {
	switch statement.(type) {
	case *ast.ValStmt:
		return true
	case *ast.ExprStmt:
		return collect
	}
	return false
}

// Declarations remain visible to later batches, but each replay sees only
// declarations that preceded this batch. Keep result positions in source order.
func (a *loadDemandAnalysis) awaitBatch(body *ast.Block, results []loadAwaitResult, public, collect bool, level *loadAwaitLevel) ([]loadAwaitResult, []loadOrigin) {
	part := results[len(results):]
	var output *[]loadAwaitResult
	if collect {
		output = &part
	}
	var locals map[string][]loadOrigin
	var shadows loadAwaitShadows
	if level != nil {
		shadows = level.shadows
	}
	visit := func(_ map[string][]loadOrigin) []loadOrigin {
		var flow []loadOrigin
		part, flow, locals = a.awaitPass(body, part, public, collect, shadows)
		return flow
	}
	var returned []loadOrigin
	if len(shadows) != 0 {
		returned = a.replayAwait(body, shadows, visit)
	} else {
		returned = a.awaitFlow(body, output, visit)
	}
	if level != nil {
		level.locals = locals
	}
	if locals != nil {
		a.scopes = append(a.scopes, locals)
	}
	if len(results) == 0 {
		return part, returned
	}
	return append(results, part...), returned
}

// Keep source order when the emitter makes the writer wait for all
// earlier reads. Otherwise start with the sole writer so a handoff can reach
// an earlier task without feeding the writer its own final state.
func (a *loadDemandAnalysis) awaitOrder(body *ast.Block) (writerIndex int, replay bool) {
	if body == nil || len(body.Stmts) < 2 || !a.objectStorage || !a.storageWrites {
		return -1, false
	}
	if a.writebacks == nil || a.writebacks.effects == nil {
		return -1, true
	}
	writerIndex = -1
	expressions := true
	writers := 0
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
			writers++
			writerIndex = i
		}
	}
	if writers == 1 && writerIndex > 0 && a.awaitReadersPrecedeWriter(body.Stmts[:writerIndex+1]) {
		return -1, false
	}
	if expressions && writers < 2 {
		return writerIndex, false
	}
	return -1, writers != 0 && a.sharedAwaitInputs(body)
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

// A split batch gets a new wrapper on each pass. Its first statement
// identifies the same source position across those passes.
type loadAwaitSite struct {
	first ast.Stmt
	frame *writebackInvocation
}

type loadAwaitGroup struct {
	root     *loadRepetition
	captures map[loadAwaitSite]loadAwaitCapture
	sources  loadSourceWalk
	tasks    loadAwaitTasks
}

type loadAwaitCapture struct {
	inputs []loadAwaitInput
	tasks  loadAwaitTasks
}

type loadAwaitInput struct {
	scope   int
	name    string
	origins []loadOrigin
}

// Carry only names the nested tasks can read or write. Replaying an
// unrelated local here would introduce a second copy into the caller.
func (a *loadDemandAnalysis) awaitInputs(body *ast.Block, shadows loadAwaitShadows) []loadAwaitInput {
	var inputs []loadAwaitInput
	visit := func(expr ast.Expr) {
		id, ok := expr.(*ast.Ident)
		if !ok {
			return
		}
		for i, scope := range slices.Backward(a.scopes) {
			if _, ok := scope[id.Name]; ok {
				if !slices.ContainsFunc(inputs, func(input loadAwaitInput) bool {
					return input.scope == i && input.name == id.Name
				}) {
					inputs = append(inputs, loadAwaitInput{scope: i, name: id.Name})
				}
				return
			}
		}
	}
	if len(shadows) == 0 {
		ast.WalkExprs(body, visit)
		return inputs
	}
	for i := range body.Stmts {
		shadows.hide(i)
		ast.WalkExprs(&ast.Block{Stmts: body.Stmts[i : i+1]}, visit)
		shadows.reveal(i)
	}
	return inputs
}

type loadAwaitField struct {
	object *loadObject
	name   string
}

type loadAwaitSlot struct {
	field  loadAwaitField
	entry  []loadOrigin
	writes []loadAwaitWrite
	first  [1]loadAwaitWrite
}

type loadAwaitWrite struct {
	task    int
	origins []loadOrigin
}

type loadAwaitTasks struct {
	group    *loadAwaitGroup
	body     *ast.Block
	slots    []*loadAwaitSlot
	index    *loadAwaitIndex
	active   int
	replayed bool
}

func (a *loadDemandAnalysis) enterAwaitTask(body *ast.Block, index int) *loadAwaitTasks {
	if a.repeated == nil || a.repeated.await == nil || a.repeated.await.body != body {
		return nil
	}
	tasks := a.repeated.await
	tasks.active = index + 1
	tasks.replayed = tasks.restore(index, index)
	return tasks
}

func (tasks *loadAwaitTasks) leaveTask() {
	if tasks.replayed {
		tasks.restore(tasks.active-1, -1)
		tasks.replayed = false
	}
	tasks.active = 0
}

// Re-enter with the group's entry value and writes from siblings. Join the
// task's outputs back only after its reads and nested groups have been traced.
func (tasks *loadAwaitTasks) restore(task, exclude int) bool {
	slots := tasks.slots
	if tasks.index != nil {
		slots = tasks.index.byTask[task]
	}
	touched := false
	for _, slot := range slots {
		if tasks.index == nil && !slices.ContainsFunc(slot.writes, func(w loadAwaitWrite) bool { return w.task == task }) {
			continue
		}
		touched = true
		origins := slot.entry
		for _, write := range slot.writes {
			if write.task != exclude {
				origins = mergeLoadOrigins(origins, write.origins)
			}
		}
		slot.field.object.set(slot.field.name, origins)
	}
	return touched
}

func (tasks *loadAwaitTasks) recordField(object *loadObject, field string, origins []loadOrigin) {
	if field == "" && !object.origin.usedAs(loadChannelReference) {
		return
	}
	before, written := object.get(field)
	if !written && object.initial != nil {
		before = object.initial.values(field)
	}
	tasks.record(tasks.active-1, object, field, before, origins)
}

// Most groups hand off one field. Index the writers only when the number
// of fields or tasks grows beyond a short bounded scan.
type loadAwaitIndex struct {
	fields map[loadAwaitField]*loadAwaitSlot
	byTask [][]*loadAwaitSlot
}

func (tasks *loadAwaitTasks) slot(field loadAwaitField) *loadAwaitSlot {
	if tasks.index != nil {
		return tasks.index.fields[field]
	}
	for _, slot := range tasks.slots {
		if slot.field == field {
			return slot
		}
	}
	return nil
}

func (tasks *loadAwaitTasks) indexWrites() {
	if tasks.index == nil {
		tasks.index = &loadAwaitIndex{
			fields: make(map[loadAwaitField]*loadAwaitSlot, len(tasks.slots)),
			byTask: make([][]*loadAwaitSlot, len(tasks.body.Stmts)),
		}
	} else {
		clear(tasks.index.fields)
		for i, writes := range tasks.index.byTask {
			clear(writes)
			tasks.index.byTask[i] = writes[:0]
		}
	}
	for _, slot := range tasks.slots {
		tasks.index.fields[slot.field] = slot
		for _, write := range slot.writes {
			tasks.index.byTask[write.task] = append(tasks.index.byTask[write.task], slot)
		}
	}
}

func (tasks *loadAwaitTasks) record(task int, object *loadObject, name string, before, origins []loadOrigin) {
	field := loadAwaitField{object, name}
	slot := tasks.slot(field)
	if slot == nil {
		slot = &loadAwaitSlot{field: field, entry: before}
		slot.writes = slot.first[:0]
		tasks.slots = append(tasks.slots, slot)
		if tasks.index != nil {
			tasks.index.fields[field] = slot
		}
	}
	for i := range slot.writes {
		if write := &slot.writes[i]; write.task == task {
			write.origins = mergeLoadOrigins(write.origins, origins)
			return
		}
	}
	slot.writes = append(slot.writes, loadAwaitWrite{task, origins})
	if len(slot.writes) == 2 {
		// The slice outgrew its inline slot. Do not pin stale objects in
		// snapshots when the two writers move on to different values.
		slot.first[0] = loadAwaitWrite{}
	}
	if tasks.index != nil {
		tasks.index.byTask[task] = append(tasks.index.byTask[task], slot)
	} else if len(tasks.slots) > 8 || len(tasks.body.Stmts) > 8 {
		tasks.indexWrites()
	}
}

// Keep only captured slots, then re-key the writer index to the copies.
func (tasks *loadAwaitTasks) freeze(frozen loadCapture) {
	tasks.slots = slices.DeleteFunc(tasks.slots, func(slot *loadAwaitSlot) bool {
		slot.field.object = frozen.objects[slot.field.object]
		return slot.field.object == nil
	})
	for _, slot := range tasks.slots {
		slot.entry = frozen.origins(slot.entry)
		for i := range slot.writes {
			write := &slot.writes[i]
			write.origins = frozen.origins(write.origins)
		}
	}
	if tasks.index != nil {
		tasks.indexWrites()
	}
}

func (a *loadDemandAnalysis) enclosingAwait() *loadAwaitGroup {
	for r := a.repeated; r != nil; r = r.parent {
		if r.await != nil {
			return r.await.group
		}
	}
	if a.writebacks != nil {
		for _, loop := range a.writebacks.loops {
			for r := loop.repeated; r != nil; r = r.parent {
				if r.await != nil {
					return r.await.group
				}
			}
		}
	}
	return nil
}

// Revisit a nested group with its enclosing tasks, never recursively
// multiply their passes. A helper can allocate fresh local slots each
// time. Retain its shared inputs only within this invocation and group.
func (a *loadDemandAnalysis) nestedAwait(group *loadAwaitGroup, body *ast.Block, shadows loadAwaitShadows, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	key := loadAwaitSite{first: body.Stmts[0]}
	if a.writebacks != nil {
		key.frame = a.writebacks.calls.current
	}
	capture := group.captures[key]
	for _, input := range capture.inputs {
		scope := a.scopes[input.scope]
		scope[input.name] = mergeLoadOrigins(scope[input.name], input.origins)
	}
	capture.tasks.group = group
	capture.tasks.body = body
	current := loadRepetition{parent: a.repeated, depth: len(a.scopes), replaying: group.root.replaying, await: &capture.tasks}
	a.repeated = &current
	result := visit(nil)
	a.repeated = current.parent
	if current.changed || capture.inputs != nil {
		if group.captures == nil {
			group.captures = make(map[loadAwaitSite]loadAwaitCapture)
		}
		if capture.inputs == nil {
			capture.inputs = a.awaitInputs(body, shadows)
		}
		frozen := newLoadCapture()
		for i := range capture.inputs {
			input := &capture.inputs[i]
			// A stable pass can still expose saved objects to later statements.
			// Freeze them again without retaining fresh, equivalent wrappers.
			if current.changed {
				input.origins = a.scopes[input.scope][input.name]
			}
			input.origins = frozen.origins(input.origins)
		}
		capture.tasks.freeze(frozen)
		group.captures[key] = capture
	}
	return result
}

// Later writes in the same task must not become inputs to a completed
// inner group. Copy its mutable slots while preserving aliases and cycles.
// The underlying query demands remain shared with the caller.
type loadCapture struct {
	objects map[*loadObject]*loadObject
	initial map[*loadInitial]*loadInitial
}

func newLoadCapture() loadCapture {
	return loadCapture{objects: make(map[*loadObject]*loadObject), initial: make(map[*loadInitial]*loadInitial)}
}

func (frozen loadCapture) origins(origins []loadOrigin) []loadOrigin {
	var result []loadOrigin
	for i, origin := range origins {
		object := origin.demand.object
		if object == nil || object.origin.usedAs(loadChannelReference) {
			continue
		}
		if frozen.objects[object] == nil {
			saved := newLoadObject(nil)
			saved.origin.opaqueMembers = object.origin.opaqueMembers
			saved.origin.nativeSummary = object.origin.nativeSummary
			saved.origin.nativeIndirect = object.origin.nativeIndirect
			frozen.objects[object] = saved
			saved.base = frozen.origins(object.base)
			saved.loadObjectFields = frozen.fields(object.loadObjectFields)
			saved.initial = frozen.initialFields(object.initial)
		}
		if result == nil {
			result = slices.Clone(origins)
		}
		result[i].demand = &frozen.objects[object].origin
	}
	if result == nil {
		return slices.Clip(origins)
	}
	return result
}

// Value copies share lazy input members, even before the first read.
// Register the copy before descending so cycles resolve to the same slots.
func (frozen loadCapture) initialFields(initial *loadInitial) *loadInitial {
	if initial == nil {
		return nil
	}
	if saved := frozen.initial[initial]; saved != nil {
		return saved
	}
	saved := &loadInitial{}
	frozen.initial[initial] = saved
	saved.loadObjectFields = frozen.fields(initial.loadObjectFields)
	for ref := initial.native; ref != nil; ref = ref.next {
		model := ref.model
		model.descendants = frozen.initialFields(model.descendants)
		saved.native = &nativeReference{model, frozen.origins(ref.origins), saved.native}
	}
	return saved
}

func (frozen loadCapture) fields(values loadObjectFields) loadObjectFields {
	result := values.clone()
	for i := range result.fields {
		field := &result.fields[i]
		field.origins = frozen.origins(field.origins)
	}
	return result
}
