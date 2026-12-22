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
func (lf *LockFile) directions() map[string]usage {
	reached := make(map[string]usage)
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
	return reached
}

func exposed(f Field) bool { return f.Access != wire.Hidden && f.Access != wire.Internal }

// BreakingChanges compares effective behavior. An extra selectable output does
// not oblige old callers to supply it, even for recursive or shared types.
func (lf *LockFile) BreakingChanges(c Contract) []BreakingChange {
	reach := lf.directions()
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
			label := group.name + " " + name
			if next == nil {
				changes = append(changes, BreakingChange{Path: label, Before: old.Service})
				changes = compareFields(changes, label, old.Fields, nil, false)
				continue
			}
			if old.Kind != next.Kind {
				changes = append(changes, BreakingChange{label + " kind", kindName(old.Kind), kindName(next.Kind)})
			}
			if old.Service != next.Service {
				changes = append(changes, BreakingChange{label + " service", old.Service, next.Service})
			}
			required := group.name == "event" || old.Kind != "" || reach[name]&input != 0
			changes = compareFields(changes, label, old.Fields, next.Fields, required)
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

func compareFields(changes []BreakingChange, label string, previous, current map[string]Field, required bool) []BreakingChange {
	for name, old := range previous {
		now, present := current[name]
		switch {
		case !present:
			changes = append(changes, BreakingChange{Path: label + "." + name, Before: old.Type})
		case old.Type != now.Type:
			changes = append(changes, BreakingChange{label + "." + name, old.Type, now.Type})
		case old.Access != now.Access || old.Source != now.Source || old.Role != now.Role:
			changes = append(changes, BreakingChange{label + "." + name, fieldScope(old), fieldScope(now)})
		case old.Missing.Optional() && old.Missing != now.Missing:
			changes = append(changes, BreakingChange{label + "." + name + " default", old.Missing.String(), now.Missing.String()})
		}
	}
	if required {
		for name, current := range current {
			if _, ok := previous[name]; !ok && !current.Missing.Optional() && exposed(current) {
				changes = append(changes, BreakingChange{Path: label + "." + name, After: current.Type})
			}
		}
	}
	return changes
}

func fieldScope(f Field) string {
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
	label := "api " + name
	if next == nil {
		return append(changes, BreakingChange{Path: label, Before: fmt.Sprintf("API ID %d", old.ID)})
	}
	if old.Service != next.Service || old.Mode != next.Mode || old.Access != next.Access {
		changes = append(changes, BreakingChange{label, old.Service + " " + old.Mode + " " + old.Access, next.Service + " " + next.Mode + " " + next.Access})
	}
	if old.Result != next.Result {
		changes = append(changes, BreakingChange{label + " return", old.Result, next.Result})
	}
	for field, operators := range old.Filters {
		if !containsAll(next.Filters[field], operators) {
			changes = append(changes, BreakingChange{label + " filter " + field, strings.Join(operators, ", "), strings.Join(next.Filters[field], ", ")})
		}
	}
	if !containsAll(next.Sorters, old.Sorters) {
		changes = append(changes, BreakingChange{label + " sorters", strings.Join(old.Sorters, ", "), strings.Join(next.Sorters, ", ")})
	}
	return compareFields(changes, label, old.Params, next.Params, true)
}

func containsAll(current, required []string) bool {
	for _, name := range required {
		if _, ok := slices.BinarySearch(current, name); !ok {
			return false
		}
	}
	return true
}
