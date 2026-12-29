package codegen

import (
	"maps"
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type loadRepetition struct {
	parent    *loadRepetition
	bindings  map[string][]loadOrigin
	writes    map[loadWriteSite][]loadStoredSource
	depth     int
	changed   bool
	replaying bool
	await     *loadAwaitTasks
}

func (a *loadDemandAnalysis) repeatedBlock(bindings map[string][]loadOrigin, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	return a.storageFlow(bindings, nil, visit)
}

func (a *loadDemandAnalysis) storageFlow(bindings map[string][]loadOrigin, await *ast.Block, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	if !a.objectStorage || !a.storageWrites {
		return visit(bindings)
	}
	parent := a.repeated
	inherited := parent != nil && parent.replaying || a.writebacks != nil && a.writebacks.replaying()
	if inherited && await == nil && !a.replayLoopInAwait() {
		return visit(bindings)
	}
	// A loop-carried input may first reach a task-local object on replay.
	repeated := loadRepetition{parent: parent, depth: len(a.scopes), bindings: bindings, replaying: inherited}
	if await != nil {
		group := &loadAwaitGroup{root: &repeated}
		group.tasks = loadAwaitTasks{group: group, body: await}
		repeated.await = &group.tasks
	}
	a.repeated = &repeated
	result := visit(maps.Clone(bindings))
	if repeated.changed {
		result = a.replayStorage(&repeated, result, visit)
	}
	a.repeated = parent
	return result
}

func (a *loadDemandAnalysis) replayStorage(repeated *loadRepetition, result []loadOrigin, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	repeated.replaying = true
	// Each replay exposes a prior iteration's writes to statements before
	// them. Compare query provenance, not the new wrappers allocated on a
	// replay. The number of distinct write sites bounds the replays.
	for replayed := 0; repeated.changed && replayed < len(repeated.writes); replayed++ {
		repeated.changed = false
		result = append(result, visit(maps.Clone(repeated.bindings))...)
	}
	if repeated.changed {
		// Cyclic or growing paths can still carry aliases. Keep the complete
		// model contract of each affected stored source.
		seen := make(map[*loadSourceTree]bool)
		for _, sources := range repeated.writes {
			for _, source := range sources {
				a.consumeSourceTree(source.tree, seen)
			}
		}
	}
	return result
}

// An await task starts from its own entry again, so its loop has to recover
// loop-carried values locally. An enclosing loop still owns its own replay.
func (a *loadDemandAnalysis) replayLoopInAwait() bool {
	if repeat := a.repeated.replayingOwner(); repeat != nil {
		return repeat.await != nil && repeat.await.active != 0
	}
	if a.writebacks == nil || a.writebacks.calls.replaying {
		return false
	}
	for _, loop := range slices.Backward(a.writebacks.loops) {
		if repeat := loop.repeated.replayingOwner(); repeat != nil {
			return repeat.await != nil && repeat.await.active != 0
		}
	}
	return false
}

func (repeated *loadRepetition) replayingOwner() *loadRepetition {
	for repeat := repeated; repeat != nil; repeat = repeat.parent {
		if repeat.replaying {
			return repeat
		}
	}
	return nil
}

func (a *loadDemandAnalysis) writeSite(position *token.Position) loadWriteSite {
	site := loadWriteSite{position: position}
	if a.writebacks != nil {
		site.frame = a.writebacks.calls.current
	}
	return site
}

func (a *loadDemandAnalysis) recordRepeatedWrite(object *loadObject, position *token.Position, field string, depth int, value []loadOrigin) {
	site := a.writeSite(position)
	a.repeated.recordWrite(a.scopes, object, site, field, depth, value)
}

func (repeated *loadRepetition) recordWrite(scopes []map[string][]loadOrigin, object *loadObject, statement loadWriteSite, field string, depth int, value []loadOrigin) {
	if len(value) == 0 {
		return
	}
	// Nested loops use the outermost loop that can carry the destination.
	// An independently carried slot in a task group needs its own replay,
	// even if its value came from a previous loop iteration.
	var owner *loadRepetition
	for repeat := repeated; repeat != nil; repeat = repeat.parent {
		if depth < repeat.depth && (object == nil || repeat.containsObject(scopes[:repeat.depth], object)) {
			owner = repeat
			if object != nil && repeat.await != nil && repeat.await.active != 0 {
				repeat.await.recordField(object, field, value)
			}
		}
	}
	if owner == nil {
		return
	}
	if owner.await != nil && owner.await.group.root != owner {
		// The call site, not a fresh wrapper, identifies a nested write.
		// Retain a snapshot only when it will carry a new source forward.
		if owner.await.group.root.recordSources(statement, nil, value) {
			owner.changed = true
		}
		return
	}
	owner.recordSources(statement, object, value)
}

func (repeated *loadRepetition) containsObject(scopes []map[string][]loadOrigin, target *loadObject) bool {
	var local [8]*loadObject
	seen := local[:0]
	match := func(object *loadObject) bool { return object == target }
	for _, scope := range scopes {
		for _, origins := range scope {
			if visitStorageObjects(origins, &seen, match) {
				return true
			}
		}
	}
	for _, origins := range repeated.bindings {
		if visitStorageObjects(origins, &seen, match) {
			return true
		}
	}
	return false
}

// A false entry is a value copy whose pointer-valued fields still alias the
// caller. A true entry also exposes writes to this object's direct fields.
func (a *loadDemandAnalysis) markExternal(object *loadObject, reference bool) {
	if a.external == nil {
		a.external = make(map[*loadObject]bool)
	}
	a.external[object] = reference || a.external[object]
}

func (a *loadDemandAnalysis) hasExternalStorage(origins []loadOrigin) bool {
	var local [8]*loadObject
	seen := local[:0]
	return visitStorageObjects(origins, &seen, func(object *loadObject) bool {
		_, exists := a.external[object]
		return exists
	})
}

func (a *loadDemandAnalysis) propagateExternal(origins []loadOrigin) {
	var local [8]*loadObject
	seen := local[:0]
	visitStorageObjects(origins, &seen, func(object *loadObject) bool {
		a.markExternal(object, true)
		return false
	})
}

func visitStorageObjects(origins []loadOrigin, seen *[]*loadObject, visit func(*loadObject) bool) bool {
	for _, origin := range origins {
		object := origin.demand.object
		if object == nil {
			continue
		}
		if visit(object) {
			return true
		}
		alreadySeen := false
		for _, prior := range *seen {
			if prior == object {
				alreadySeen = true
				break
			}
		}
		if alreadySeen {
			continue
		}
		*seen = append(*seen, object)
		if visitStorageObjects(object.base, seen, visit) {
			return true
		}
		found := false
		object.eachField(func(fields []loadOrigin) {
			if !found {
				found = visitStorageObjects(fields, seen, visit)
			}
		})
		if found {
			return true
		}
	}
	return false
}
