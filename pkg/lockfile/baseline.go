package lockfile

import "fmt"

// ValidateAgainst checks that prior assignments and retired slots have not
// been rebound. Both snapshots must be v3. This check is independent of the
// opt-in for changing a method's types or defaults.
func (lf *LockFile) ValidateAgainst(base *LockFile) error {
	if err := base.Validate(); err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	if err := lf.Validate(); err != nil {
		return err
	}
	return lf.checkLineage(base)
}

func (lf *LockFile) checkLineage(base *LockFile) error {
	if err := checkSpace("apis", base.NextAPIID, lf.NextAPIID, base.APIs, lf.APIs, func(m *APILock) int { return m.ID }); err != nil {
		return err
	}
	for name, before := range base.APIs {
		if err := lf.checkParams(name, before.NextID, before.Params); err != nil {
			return err
		}
	}
	for name, next := range base.RetiredParams {
		if err := lf.checkParams(name, next, nil); err != nil {
			return err
		}
	}
	for _, group := range []struct {
		key               string
		previous, current map[string]*ModelLock
	}{{"models", base.Models, lf.Models}, {"types", base.Types, lf.Types}, {"events", base.Events, lf.Events}} {
		for name, before := range group.previous {
			path := group.key + "." + name
			after := group.current[name]
			if after == nil {
				return fmt.Errorf("luxo.lock %s lost its numbering space", path)
			}
			if err := checkSpace(path, before.NextID, after.NextID, before.Fields, after.Fields, fieldNumber); err != nil {
				return err
			}
		}
	}
	return nil
}

func fieldNumber(f Field) int { return f.ID }

func (lf *LockFile) checkParams(name string, previous int64, fields map[string]Field) error {
	next := max(1, lf.RetiredParams[name])
	var params map[string]Field
	if current := lf.APIs[name]; current != nil {
		next = current.NextID
		params = current.Params
	}
	return checkSpace("apis."+name+".params", previous, next, fields, params, fieldNumber)
}

func checkSpace[T any](scope string, previous, next int64, old, live map[string]T, idOf func(T) int) error {
	if next < previous {
		return fmt.Errorf("luxo.lock %s counter went backwards from %d to %d", scope, previous, next)
	}
	for name, item := range live {
		id := idOf(item)
		if original, ok := old[name]; ok {
			if before := idOf(original); before != id {
				return fmt.Errorf("luxo.lock %s.%s changed ID from %d to %d", scope, name, before, id)
			}
		} else if int64(id) < previous {
			return fmt.Errorf("luxo.lock %s.%s reuses ID %d (baseline next %d)", scope, name, id, previous)
		}
	}
	return nil
}
