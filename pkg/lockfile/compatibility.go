package lockfile

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/wire"
)

// BreakingChange describes a protocol change that needs a coordinated rebuild.
type BreakingChange struct {
	Path   string
	Before string
	After  string
}

func (c BreakingChange) String() string {
	if c.After == "" {
		return fmt.Sprintf("%s was removed (was %s)", c.Path, c.Before)
	}
	if c.Before == "" {
		return fmt.Sprintf("%s was added as required (%s)", c.Path, c.After)
	}
	return fmt.Sprintf("%s changed from %s to %s", c.Path, c.Before, c.After)
}

type usage uint8

const (
	input usage = 1 << iota
	output
)

// Each reachable (type, direction) is visited once, including cyclic models.
func (lf *LockFile) collectDirections(reached map[string]usage) {
	if len(lf.Models)+len(lf.Types)+len(lf.Events)+len(lf.Enums) == 0 {
		return
	}
	var visit func(string, usage)
	visit = func(raw string, side usage) {
		name := baseType(raw)
		if reached[name]&side != 0 {
			return
		}
		object := lf.activeObject(name)
		if object == nil && lf.Enums[name] == nil {
			return
		}
		reached[name] |= side
		if object != nil {
			for _, f := range object.Fields {
				if exposed(f) {
					visit(f.Type, side)
				}
			}
		}
	}
	for _, m := range lf.APIs {
		for _, f := range m.Params {
			visit(f.Type, input)
		}
		visit(m.Result, output)
	}
	for _, e := range lf.Events {
		for _, f := range e.Fields {
			visit(f.Type, input)
			visit(f.Type, output)
		}
	}
}

func exposed(f Field) bool {
	access := f.Access()
	return access != wire.Hidden && access != wire.Internal
}

// BreakingChanges compares effective behavior. An extra selectable output does
// not oblige old callers to supply it, even for recursive or shared types.
func (lf *LockFile) BreakingChanges(c Contract) []BreakingChange {
	reach := make(map[string]usage)
	lf.collectDirections(reach)
	var changes []BreakingChange
	for _, group := range []struct {
		name         string
		old, current map[string]*ModelLock
	}{
		{"model", lf.Models, c.Models}, {"type", lf.Types, c.Types}, {"event", lf.Events, c.Events},
	} {
		for name, old := range group.old {
			if old.Service == "" {
				continue
			}
			next := group.current[name]
			if next == nil {
				changes = append(changes, BreakingChange{Path: group.name + " " + name, Before: old.Service})
				changes = compareFields(changes, group.name, name, old.Fields, nil, false)
				continue
			}
			if old.Kind != next.Kind {
				changes = append(changes, BreakingChange{group.name + " " + name + " kind", kindName(old.Kind), kindName(next.Kind)})
			}
			if old.Service != next.Service {
				changes = append(changes, BreakingChange{group.name + " " + name + " service", old.Service, next.Service})
			}
			required := group.name == "event" || old.Kind != "" || reach[name]&input != 0
			changes = compareFields(changes, group.name, name, old.Fields, next.Fields, required)
		}
	}
	for name, values := range lf.Enums {
		next := c.Enums[name]
		if !containsAll(next, values) || reach[name]&output != 0 && !containsAll(values, next) {
			changes = append(changes, BreakingChange{"enum " + name, strings.Join(values, ", "), strings.Join(next, ", ")})
		}
	}
	for name, before := range lf.APIs {
		changes = compareMethod(changes, name, before, c.APIs[name])
	}
	slices.SortFunc(changes, func(a, b BreakingChange) int { return cmp.Compare(a.Path, b.Path) })
	return changes
}

func kindName(kind string) string {
	if kind == "" {
		return "type"
	}
	return kind
}

func compareFields(changes []BreakingChange, group, scope string, previous, current map[string]Field, required bool) []BreakingChange {
	unmatched := len(current)
	for name, old := range previous {
		now, present := current[name]
		if !present {
			changes = append(changes, BreakingChange{Path: group + " " + scope + "." + name, Before: old.Type})
			continue
		}
		unmatched--
		if old.Type != now.Type {
			changes = append(changes, BreakingChange{group + " " + scope + "." + name, old.Type, now.Type})
			continue
		}
		if old.FieldOptions == now.FieldOptions {
			continue
		}
		a, b := old.Options(), now.Options()
		switch {
		case a.Access != b.Access || a.Source != b.Source || a.Role != b.Role:
			changes = append(changes, BreakingChange{group + " " + scope + "." + name, fieldScope(a), fieldScope(b)})
		case a.Missing.Optional() && a.Missing != b.Missing:
			changes = append(changes, BreakingChange{group + " " + scope + "." + name + " default", a.Missing.String(), b.Missing.String()})
		}
	}
	if required && unmatched > 0 {
		for name, current := range current {
			if _, ok := previous[name]; !ok && !current.Missing().Optional() && exposed(current) {
				changes = append(changes, BreakingChange{Path: group + " " + scope + "." + name, After: current.Type})
			}
		}
	}
	return changes
}

func fieldScope(f FieldOptions) string {
	text := f.Access.String()
	if text == "" {
		text = "public"
	}
	if f.Role != wire.Column {
		text += " " + f.Role.String()
	}
	if f.Source != "" {
		text += " from " + f.Source
	}
	return text
}

func compareMethod(changes []BreakingChange, name string, old, next *APILock) []BreakingChange {
	if next == nil {
		return append(changes, BreakingChange{Path: "api " + name, Before: fmt.Sprintf("API ID %d", old.ID)})
	}
	if old.Service != next.Service || old.Mode != next.Mode || old.Access != next.Access {
		changes = append(changes, BreakingChange{"api " + name, old.Service + " " + old.Mode + " " + old.Access, next.Service + " " + next.Mode + " " + next.Access})
	}
	if old.Result != next.Result {
		changes = append(changes, BreakingChange{"api " + name + " return", old.Result, next.Result})
	}
	for field, operators := range old.Filters {
		if !containsAll(next.Filters[field], operators) {
			changes = append(changes, BreakingChange{"api " + name + " filter " + field, strings.Join(operators, ", "), strings.Join(next.Filters[field], ", ")})
		}
	}
	if !containsAll(next.Sorters, old.Sorters) {
		changes = append(changes, BreakingChange{"api " + name + " sorters", strings.Join(old.Sorters, ", "), strings.Join(next.Sorters, ", ")})
	}
	return compareFields(changes, "api", name, old.Params, next.Params, true)
}

func containsAll(current, required []string) bool {
	for _, name := range required {
		if _, ok := slices.BinarySearch(current, name); !ok {
			return false
		}
	}
	return true
}
