package behavior

import (
	"cmp"
	"slices"
	"strings"
)

// Change compares executable AST facts at a declaration. Entry points and
// references are the union of both snapshots, including removed callers.
type Change struct {
	ID                 string
	Before, After      []Step
	Entries, Contracts []string
	// Prefix resolves Within references to enclosing steps outside the diff.
	Prefix []Step
}

func (g *Graph) Diff(next *Graph) []Change {
	var changes []Change
	compare := func(id string) {
		beforeNode, afterNode := g.nodes[id], next.nodes[id]
		// A visibility change alone does not change the join.
		keepRelation := beforeNode != nil && beforeNode.privateRelation ||
			afterNode != nil && afterNode.privateRelation
		previous := program(beforeNode, keepRelation)
		old, current := previous, program(afterNode, keepRelation)
		for len(old) > 0 && len(current) > 0 && equivalent(old[0], current[0]) {
			old, current = old[1:], current[1:]
		}
		prefix := previous[:len(previous)-len(old)]
		for len(old) > 0 && len(current) > 0 && equivalent(old[len(old)-1], current[len(current)-1]) {
			old, current = old[:len(old)-1], current[:len(current)-1]
		}
		if len(old)+len(current) == 0 {
			return
		}
		if keepRelation && g.aggregateJoinOnly(id) && next.aggregateJoinOnly(id) {
			return
		}
		change := Change{ID: id, Before: old, After: current, Prefix: prefix}
		g.affects(&change)
		next.affects(&change)
		slices.Sort(change.Entries)
		change.Entries = slices.Compact(change.Entries)
		slices.Sort(change.Contracts)
		change.Contracts = slices.Compact(change.Contracts)
		changes = append(changes, change)
	}
	for id := range g.nodes {
		compare(id)
	}
	for id := range next.nodes {
		if g.nodes[id] == nil {
			compare(id)
		}
	}
	slices.SortFunc(changes, func(a, b Change) int { return cmp.Compare(a.ID, b.ID) })
	return changes
}

// A computed aggregate already records its join keys in the executable
// expression. Keep the separate relation change for direct and via readers.
func (g *Graph) aggregateJoinOnly(id string) bool {
	g.indexOnce.Do(g.index)
	callers := g.callers[id]
	for _, caller := range callers {
		// A via declaration starts with a relation, an aggregate with a query.
		if caller.kind != "relation" || g.nodes[caller.from].Steps[0].Kind == "relation" {
			return false
		}
	}
	return len(callers) > 0
}

func equivalent(a, b Step) bool {
	return a.Kind == b.Kind && a.Target == b.Target && a.Value == b.Value && a.private == b.private && a.Within == b.Within
}

// The public schema covers exported relation keys and response projections.
// Keep private joins and generated storage operations in the behavior diff.
func program(n *Node, keepRelation bool) []Step {
	if n == nil || strings.HasPrefix(n.ID, "projection:") {
		return nil
	}
	steps := n.Steps
	if len(steps) > 0 && steps[0].Kind == "relation" && !keepRelation {
		return nil
	}
	if len(steps) > 0 && steps[len(steps)-1].Kind == "projection" {
		return steps[:len(steps)-1]
	}
	return steps
}

func (g *Graph) affects(d *Change) {
	if g.nodes[d.ID] == nil {
		return
	}
	kind := "self"
	if strings.HasPrefix(d.ID, "event:") {
		// Wire metadata describes the event payload. The executable steps
		// at the event node describe listener registration.
		kind = "dispatch"
	} else if strings.HasPrefix(d.ID, "field:") {
		// A behavior diff on a computed field describes its computation.
		kind = "computation"
	}
	reached := g.ancestors([]string{d.ID}, kind)
	if len(g.contracts) == 0 {
		for id := range reached {
			if g.nodes[id].Entry {
				d.Entries = append(d.Entries, id)
			}
		}
		return
	}
	r := g.report(d.ID, reached)
	for _, entry := range r.Entries {
		d.Entries = append(d.Entries, entry.ID)
	}
	for _, c := range r.Contracts {
		d.Contracts = append(d.Contracts, c.ID)
	}
}
