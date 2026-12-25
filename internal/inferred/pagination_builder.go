package inferred

import (
	"maps"

	"github.com/light-speak/luxo/pkg/ast"
)

// A site denotes the fresh builder in the current iteration. On a back edge
// all older instances of a site share one identity, distinct from a new one.
type builderOrigin struct {
	site  *ast.CallExpr
	prior bool
}

// Store two ordinary sites inline. Larger unions and loop-carried identities
// are rare. Copies may share the overflow map until a new entry is added.
type builderOrigins struct {
	first, second *ast.CallExpr
	more          map[builderOrigin]bool
}

func (o builderOrigins) empty() bool {
	return o.first == nil && o.more == nil
}

func (o builderOrigins) contains(root builderOrigin) bool {
	return !root.prior && (root.site == o.first || root.site == o.second) || o.more[root]
}

func (o builderOrigins) each(yield func(builderOrigin) bool) {
	if o.first != nil && !yield(builderOrigin{site: o.first}) {
		return
	}
	if o.second != nil && !yield(builderOrigin{site: o.second}) {
		return
	}
	for root := range o.more {
		if !yield(root) {
			return
		}
	}
}

func (o *builderOrigins) add(root builderOrigin, copied *bool) {
	if !root.prior && o.first == nil {
		o.first = root.site
	} else if !root.prior && o.second == nil {
		o.second = root.site
	} else {
		if o.more == nil {
			o.more = make(map[builderOrigin]bool)
		} else if !*copied {
			o.more = maps.Clone(o.more)
		}
		o.more[root] = true
		*copied = true
	}
}

func (o builderOrigins) union(other builderOrigins) (builderOrigins, bool) {
	if o.empty() {
		return other, !other.empty()
	}
	if other.empty() || (other.second == nil && other.more == nil && o.contains(builderOrigin{site: other.first})) {
		return o, false
	}
	var copied, changed bool
	for root := range other.each {
		if !o.contains(root) {
			o.add(root, &copied)
			changed = true
		}
	}
	return o, changed
}

func (o builderOrigins) carried(body *ast.Block) builderOrigins {
	var result builderOrigins
	copied := true
	for root := range o.each {
		if pos := root.site.Pos.Offset; pos > body.Pos.Offset && pos < body.EndPos.Offset {
			root.prior = true
		}
		result.add(root, &copied)
	}
	return result
}

type builderSlot struct {
	scope int
	name  string
}

// Most branches either do not rebind a builder or rebind just one. Record
// the original slot once, then swap it back at the end of that path.
type builderPath struct {
	outer    int
	exits    bool
	slot     builderSlot
	original builderOrigins
	more     map[builderSlot]builderOrigins
	windows  builderOrigins
}

func (path *builderPath) remember(slot builderSlot, original builderOrigins) {
	if path.slot.name == "" {
		path.slot, path.original = slot, original
	} else if path.slot != slot {
		if path.more == nil {
			path.more = make(map[builderSlot]builderOrigins)
		}
		if _, exists := path.more[slot]; !exists {
			path.more[slot] = original
		}
	}
}

func (path *builderPath) wrote(slot builderSlot) bool {
	_, ok := path.more[slot]
	return path.slot == slot || ok
}

func (p *paginationAnalysis) startPath() builderPath {
	parent := p.path
	p.path = builderPath{outer: len(p.scopes), windows: parent.windows}
	return parent
}

func (p *paginationAnalysis) replaceOrigins(slot builderSlot, roots builderOrigins) builderOrigins {
	scope := p.scopes[slot.scope]
	value := scope[slot.name]
	old := value.origins
	value.origins = roots
	scope[slot.name] = value
	return old
}

func (p *paginationAnalysis) bindBuilder(slot builderSlot, roots builderOrigins) {
	old := p.replaceOrigins(slot, roots)
	if slot.scope < p.path.outer {
		p.path.remember(slot, old)
	}
}

func (p *paginationAnalysis) endPath(parent builderPath) builderPath {
	effects := p.path
	p.path = parent
	if effects.slot.name != "" {
		effects.original = p.replaceOrigins(effects.slot, effects.original)
	}
	for slot, before := range effects.more {
		effects.more[slot] = p.replaceOrigins(slot, before)
	}
	return effects
}

func (p *paginationAnalysis) joinSlot(slot builderSlot, roots builderOrigins) bool {
	previous := p.scopes[slot.scope][slot.name].origins
	combined, changed := previous.union(roots)
	if changed {
		p.bindBuilder(slot, combined)
	}
	return changed
}

func (p *paginationAnalysis) joinPath(effects builderPath) bool {
	if effects.exits {
		return false
	}
	changed := false
	if effects.slot.name != "" {
		changed = p.joinSlot(effects.slot, effects.original)
	}
	for slot, roots := range effects.more {
		changed = p.joinSlot(slot, roots) || changed
	}
	p.path.windows, _ = p.path.windows.union(effects.windows)
	return changed
}

// An exhaustive when discards the incoming value of a variable if every
// continuing arm replaces it. No arm observes the effects of a sibling.
func (p *paginationAnalysis) joinChoices(paths []builderPath, count int) {
	if len(paths) == 0 {
		return
	}
	if len(paths) == count {
		first := &paths[0]
		replace := func(slot builderSlot, roots builderOrigins) {
			for i := 1; i < len(paths); i++ {
				if !paths[i].wrote(slot) {
					return
				}
			}
			p.bindBuilder(slot, roots)
		}
		if first.slot.name != "" {
			replace(first.slot, first.original)
		}
		for slot, roots := range first.more {
			replace(slot, roots)
		}
	}
	for _, effects := range paths {
		p.joinPath(effects)
	}
}

// A bound is a mutation of a particular builder. Reading a variable that
// can name several builders must not transfer that bound to every alias.
func (p *paginationAnalysis) recordBuilderWindow(value pageValue) bool {
	if value.limited {
		p.path.windows, _ = p.path.windows.union(value.origins)
		return true
	}
	if !p.path.windows.empty() {
		for root := range value.origins.each {
			if p.path.windows.contains(root) {
				return true
			}
		}
	}
	return false
}

// Jumps bypass the rest of the current path. Capture only the bindings
// visible at the destination, independently of intervening lexical scopes.
func (p *paginationAnalysis) snapshot(outer int) builderPath {
	path := builderPath{windows: p.path.windows}
	for index, scope := range p.scopes[:outer] {
		for name, value := range scope {
			if value.builder {
				path.remember(builderSlot{index, name}, value.origins)
			}
		}
	}
	return path
}

type builderLoop struct {
	outer             int
	breaks, continues []builderPath
}

func (p *paginationAnalysis) joinBackEdge(path builderPath, body *ast.Block) bool {
	if path.exits {
		return false
	}
	path.original = path.original.carried(body)
	for slot, roots := range path.more {
		path.more[slot] = roots.carried(body)
	}
	path.windows = path.windows.carried(body)
	return p.joinPath(path)
}

// Zero iterations preserve the incoming values. Only fallthrough and
// continue feed the next iteration. Break reaches the loop exit directly.
func (p *paginationAnalysis) loop(loop *ast.ForStmt, collect bool) {
	if loop.Body == nil {
		return
	}
	enclosing := p.iteration
	initialQueries, initialReturns := len(p.queries), len(p.returns)
	initialValues, initialLocals := len(p.values), len(p.localReturns)
	for {
		p.iteration = builderLoop{outer: len(p.scopes)}
		parent := p.startPath()
		bindings := map[string]pageValue{loop.VarName: p.iterationItem(loop.Collection)}
		if collect {
			p.forValueBody(loop.Body, bindings)
		} else {
			p.conditionalBlock(loop.Body, bindings, false, p.returnTarget)
		}
		changed := p.joinBackEdge(p.endPath(parent), loop.Body)
		for _, path := range p.iteration.continues {
			changed = p.joinBackEdge(path, loop.Body) || changed
		}
		if !p.retainLoopWindows(parent.windows) && !changed {
			break
		}
		p.queries = p.queries[:initialQueries]
		p.returns = p.returns[:initialReturns]
		p.values = p.values[:initialValues]
		p.localReturns = p.localReturns[:initialLocals]
	}
	for _, path := range p.iteration.breaks {
		p.joinPath(path)
	}
	p.iteration = enclosing
}

func (p *paginationAnalysis) retainLoopWindows(before builderOrigins) bool {
	if p.path.windows.empty() {
		return false
	}
	var copied, changed bool
	for _, scope := range p.scopes {
		for _, binding := range scope {
			for root := range binding.origins.each {
				if p.path.windows.contains(root) && !before.contains(root) {
					before.add(root, &copied)
					changed = true
				}
			}
		}
	}
	p.path.windows = before
	return changed
}
