package lockfile

import (
	"fmt"
	"maps"
	"slices"

	"github.com/light-speak/luxo/internal/wire"
)

// Update constructs a fresh numbered snapshot and commits it only after full
// validation. Neither a failure nor a later edit can mutate the previous tree.
func (lf *LockFile) Update(c Contract) error {
	return lf.UpdateAgainst(c, nil)
}

// UpdateAgainst protects the input and the resulting assignments. A name
// removed on the working branch can reappear with a new ID during allocation.
func (lf *LockFile) UpdateAgainst(c Contract, base *LockFile) error {
	if base != nil {
		if err := lf.ValidateAgainst(base); err != nil {
			return err
		}
	} else if err := lf.Validate(); err != nil {
		return err
	}
	next := &LockFile{Version: currentVersion, NextAPIID: lf.NextAPIID}
	var fieldNames []string
	next.Models = assignObjects(lf.Models, c.Models, &fieldNames)
	next.Types = assignObjects(lf.Types, c.Types, &fieldNames)
	next.Events = assignObjects(lf.Events, c.Events, &fieldNames)
	next.Enums = cloneValues(c.Enums)
	next.APIs = make(map[string]*APILock, len(c.APIs))
	next.RetiredParams = maps.Clone(lf.RetiredParams)
	for name, before := range lf.APIs {
		if _, active := c.APIs[name]; !active && before.NextID > 1 {
			if next.RetiredParams == nil {
				next.RetiredParams = make(map[string]int64)
			}
			next.RetiredParams[name] = before.NextID
		}
	}
	fresh := make([]string, 0, max(0, len(c.APIs)-len(lf.APIs)))
	for name, method := range c.APIs {
		if method == nil {
			return fmt.Errorf("nil wire method %s", name)
		}
		item := *method
		item.Sorters = slices.Clone(method.Sorters)
		item.Filters = cloneValues(method.Filters)
		var previous map[string]Field
		item.NextID = 1
		if before := lf.APIs[name]; before != nil {
			item.ID = before.ID
			item.NextID = before.NextID
			previous = before.Params
		} else {
			fresh = append(fresh, name)
			if nextID, ok := next.RetiredParams[name]; ok {
				item.NextID = nextID
				delete(next.RetiredParams, name)
			}
		}
		item.Params = assignFields(previous, method.Params, &item.NextID, &fieldNames)
		next.APIs[name] = &item
	}
	slices.Sort(fresh)
	for _, name := range fresh {
		next.APIs[name].ID = int(next.NextAPIID)
		next.NextAPIID++
	}
	if err := next.Validate(); err != nil {
		return err
	}
	if base != nil {
		if err := next.checkLineage(base); err != nil {
			return err
		}
	}
	*lf = *next
	return nil
}

// Empty spaces retain their watermark. An ID below it that is not live is
// retired, even after deleting and reintroducing the entire declaration.
func assignObjects(old, current map[string]*ModelLock, fieldNames *[]string) map[string]*ModelLock {
	if current == nil && old == nil {
		return nil
	}
	result := make(map[string]*ModelLock, max(len(old), len(current)))
	for name, o := range current {
		if o == nil {
			result[name] = nil
			continue
		}
		next := *o
		next.NextID = 1
		var previous map[string]Field
		if before := old[name]; before != nil {
			next.NextID = before.NextID
			previous = before.Fields
		}
		next.Fields = assignFields(previous, o.Fields, &next.NextID, fieldNames)
		result[name] = &next
	}
	for name, before := range old {
		if _, exists := result[name]; !exists {
			result[name] = &ModelLock{NextID: before.NextID, Fields: map[string]Field{}}
		}
	}
	return result
}

func assignFields(old, current map[string]Field, next *int64, fieldNames *[]string) map[string]Field {
	var options wire.FieldOptionsBuffer
	assigned := make(map[string]Field, len(current))
	fresh := slices.Grow((*fieldNames)[:0], max(0, len(current)-len(old)))
	if len(old) == 0 {
		for name := range current {
			fresh = append(fresh, name)
		}
	} else {
		for name, f := range current {
			if previous, exists := old[name]; exists {
				f.ID = previous.ID
				if f.FieldOptions != nil {
					f.FieldOptions = options.Copy(*f.FieldOptions, len(current)-len(assigned))
				}
				assigned[name] = f
			} else {
				fresh = append(fresh, name)
			}
		}
	}
	slices.Sort(fresh)
	for _, name := range fresh {
		item := current[name]
		item.ID = int(*next)
		if item.FieldOptions != nil {
			item.FieldOptions = options.Copy(*item.FieldOptions, len(current)-len(assigned))
		}
		assigned[name] = item
		*next++
	}
	*fieldNames = fresh
	return assigned
}

func cloneValues(source map[string][]string) map[string][]string {
	result := maps.Clone(source)
	for name, values := range result {
		result[name] = slices.Clone(values)
	}
	return result
}
