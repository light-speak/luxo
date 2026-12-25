package codegen

import (
	"maps"
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

type loadRepetition struct {
	parent    *loadRepetition
	bindings  map[string][]loadOrigin
	writes    map[*ast.AssignStmt][]loadStoredSource
	depth     int
	changed   bool
	replaying bool
}

type loadStoredSource struct {
	owner  *loadObject
	fields []string
	source loadOrigin
}

func (a *loadDemandAnalysis) repeatedBlock(bindings map[string][]loadOrigin, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	parent := a.repeated
	if !a.objectStorage || !a.storageWrites || parent != nil && parent.replaying ||
		a.writebacks != nil && a.writebacks.replaying() {
		return visit(bindings)
	}
	repeated := loadRepetition{parent: parent, depth: len(a.scopes), bindings: bindings}
	a.repeated = &repeated
	result := visit(maps.Clone(bindings))
	repeated.replaying = true
	// Each replay exposes a prior iteration's writes to statements before
	// them. Compare query provenance, not the new wrappers allocated on a
	// replay. The number of distinct write sites bounds the replays.
	for replayed := 0; repeated.changed && replayed < len(repeated.writes); replayed++ {
		repeated.changed = false
		result = append(result, visit(maps.Clone(bindings))...)
	}
	if repeated.changed {
		// Cyclic or growing paths can still carry aliases. Keep the complete
		// model contract of each affected stored source.
		for _, sources := range repeated.writes {
			for _, source := range sources {
				a.consume([]loadOrigin{source.source})
			}
		}
	}
	a.repeated = parent
	return result
}

func (a *loadDemandAnalysis) recordRepeatedWrite(object *loadObject, statement *ast.AssignStmt, depth int, value []loadOrigin) {
	a.repeated.recordWrite(a.scopes, object, statement, depth, value)
}

func (repeated *loadRepetition) recordWrite(scopes []map[string][]loadOrigin, object *loadObject, statement *ast.AssignStmt, depth int, value []loadOrigin) {
	if len(value) == 0 {
		return
	}
	// Nested loops use the outermost loop that can carry the destination.
	// An independently carried inner slot needs its own replay. Replaying
	// the outer body never initiates another round of inner replays.
	var owner *loadRepetition
	for repeat := repeated; repeat != nil; repeat = repeat.parent {
		if depth < repeat.depth && (object == nil || repeat.containsObject(scopes[:repeat.depth], object)) {
			owner = repeat
		}
	}
	if owner != nil {
		var local [8]*loadObject
		owner.recordSources(statement, object, value, nil, local[:0])
	}
}

func (repeated *loadRepetition) recordSources(statement *ast.AssignStmt, owner *loadObject, origins []loadOrigin, fields []string, parents []*loadObject) {
	for _, origin := range origins {
		object := origin.demand.object
		if object == nil {
			repeated.recordSource(statement, loadStoredSource{owner, fields, origin})
			continue
		}
		if slices.Contains(parents, object) {
			continue
		}
		ancestors := append(parents, object)
		repeated.recordSources(statement, owner, object.base, fields, ancestors)
		if len(object.base) == 0 {
			object.eachNamedField(func(name string, values []loadOrigin) {
				repeated.recordSources(statement, owner, values, append(fields, name), ancestors)
			})
		} else {
			// Lazily projected members of a query already belong to its
			// base. Only explicit overrides can introduce another source.
			for _, name := range object.keys {
				repeated.recordSources(statement, owner, object.fields[name], append(fields, name), ancestors)
			}
		}
	}
}

func (repeated *loadRepetition) recordSource(statement *ast.AssignStmt, source loadStoredSource) {
	previous := repeated.writes[statement]
	for _, stored := range previous {
		if stored.owner == source.owner && stored.source.demand == source.source.demand &&
			slices.Equal(stored.fields, source.fields) && slices.Equal(stored.source.path, source.source.path) {
			return
		}
	}
	if repeated.writes == nil {
		repeated.writes = make(map[*ast.AssignStmt][]loadStoredSource)
	}
	source.fields = slices.Clone(source.fields)
	repeated.writes[statement] = append(previous, source)
	repeated.changed = true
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
