package codegen

import (
	"slices"

	"github.com/light-speak/luxo/pkg/token"
)

// One write in a helper can link several stages of a pipeline.
// Count each caller separately, just as query demands are per invocation.
type loadWriteSite struct {
	position *token.Position // Address of the AST node's position, used as its identity.
	frame    *writebackInvocation
}

type loadStoredSource struct {
	owner *loadObject
	tree  *loadSourceTree
}

// An immutable trie keeps field paths distinct while sharing identical
// subtrees reached through multiple aliases.
type loadSourceTree struct {
	origins []loadOrigin
	fields  []loadSourceField
}

type loadSourceField struct {
	name string
	tree *loadSourceTree
}

func (repeated *loadRepetition) recordSources(statement loadWriteSite, owner *loadObject, origins []loadOrigin) bool {
	sources := repeated.writes[statement]
	index := slices.IndexFunc(sources, func(source loadStoredSource) bool { return source.owner == owner })
	var previous *loadSourceTree
	if index >= 0 {
		previous = sources[index].tree
	}
	var tree *loadSourceTree
	if repeated.await == nil {
		var walk loadSourceWalk
		tree, _ = walk.record(previous, origins)
	} else {
		// Sibling writes and replays can reuse the traversal maps. The
		// underlying slots may change between writes, so retain no entries.
		walk := &repeated.await.group.sources
		tree, _ = walk.record(previous, origins)
		clear(walk.memo)
	}
	if tree == previous {
		return false
	}
	if repeated.writes == nil {
		repeated.writes = make(map[loadWriteSite][]loadStoredSource)
	}
	if index >= 0 {
		sources[index].tree = tree
	} else {
		repeated.writes[statement] = append(sources, loadStoredSource{owner, tree})
	}
	repeated.changed = true
	return true
}

type loadSourceVisit struct {
	previous *loadSourceTree
	object   *loadObject
}

type loadSourceResult struct {
	tree   *loadSourceTree
	cyclic bool
}

type loadSourceWalk struct {
	active map[*loadObject]int
	memo   map[loadSourceVisit]loadSourceResult
}

func (walk *loadSourceWalk) record(tree *loadSourceTree, origins []loadOrigin) (*loadSourceTree, int) {
	cycle := 0
	for _, origin := range origins {
		object := origin.demand.object
		if object == nil {
			tree = tree.withOrigin(origin)
			continue
		}
		// A fresh query wrapper adds only the query leaf until a field is
		// explicitly replaced. It needs no graph or cycle bookkeeping.
		if len(object.base) == 1 && object.base[0].demand.object == nil && len(object.fields) == 0 {
			tree = tree.withOrigin(object.base[0])
			continue
		}
		var cut int
		tree, cut = walk.recordObject(tree, object)
		cycle = firstSourceCycle(cycle, cut)
	}
	return tree, cycle
}

func (walk *loadSourceWalk) recordObject(previous *loadSourceTree, object *loadObject) (*loadSourceTree, int) {
	if cut := walk.active[object]; cut != 0 {
		return previous, cut
	}
	depth := len(walk.active) + 1
	key := loadSourceVisit{previous, object}
	if cached, ok := walk.memo[key]; ok {
		if !cached.cyclic {
			return cached.tree, 0
		}
		// A cut inside this subtree is reusable from a new entry only if
		// the current ancestors cannot cut it at another point.
		if !walk.reachesActive(object) {
			return cached.tree, depth
		}
	}
	if walk.active == nil {
		walk.active = make(map[*loadObject]int)
		walk.memo = make(map[loadSourceVisit]loadSourceResult)
	}
	walk.active[object] = depth
	tree, cycle := walk.record(previous, object.base)
	field := func(name string, values []loadOrigin) {
		index, old := tree.field(name)
		next, cut := walk.record(old, values)
		cycle = firstSourceCycle(cycle, cut)
		if next != old {
			tree = tree.withField(index, loadSourceField{name, next})
		}
	}
	if len(object.base) == 0 {
		object.eachNamedField(field)
	} else {
		// Lazily projected members already belong to the query base.
		for _, slot := range object.fields {
			field(slot.name, slot.origins)
		}
	}
	delete(walk.active, object)
	if cycle == 0 || cycle >= depth {
		walk.memo[key] = loadSourceResult{tree, cycle != 0}
	}
	return tree, cycle
}

func firstSourceCycle(previous, next int) int {
	if previous == 0 || next != 0 && next < previous {
		return next
	}
	return previous
}

func (walk *loadSourceWalk) reachesActive(object *loadObject) bool {
	if len(walk.active) == 0 {
		return false
	}
	var local [8]*loadObject
	seen := local[:0]
	return visitStorageObjects([]loadOrigin{loadObjectOrigin(object)}, &seen, func(candidate *loadObject) bool {
		return walk.active[candidate] != 0
	})
}

func (tree *loadSourceTree) withOrigin(origin loadOrigin) *loadSourceTree {
	if tree == nil {
		return &loadSourceTree{origins: []loadOrigin{origin}}
	}
	if hasLoadOrigin(tree.origins, origin) {
		return tree
	}
	origins := slices.Concat(tree.origins, []loadOrigin{origin})
	return &loadSourceTree{origins: origins, fields: tree.fields}
}

func (tree *loadSourceTree) field(name string) (int, *loadSourceTree) {
	if tree != nil {
		index := slices.IndexFunc(tree.fields, func(field loadSourceField) bool { return field.name == name })
		if index >= 0 {
			return index, tree.fields[index].tree
		}
	}
	return -1, nil
}

func (tree *loadSourceTree) withField(index int, field loadSourceField) *loadSourceTree {
	if tree == nil {
		return &loadSourceTree{fields: []loadSourceField{field}}
	}
	fields := slices.Clone(tree.fields)
	if index < 0 {
		fields = append(fields, field)
	} else {
		fields[index] = field
	}
	return &loadSourceTree{origins: tree.origins, fields: fields}
}

func (a *loadDemandAnalysis) consumeSourceTree(tree *loadSourceTree, seen map[*loadSourceTree]bool) {
	if seen[tree] {
		return
	}
	seen[tree] = true
	a.consume(tree.origins)
	for _, field := range tree.fields {
		a.consumeSourceTree(field.tree, seen)
	}
}
