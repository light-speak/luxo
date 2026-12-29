package lockfile

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/semantic"
)

// Validate rejects corrupt live IDs and incomplete descriptors. An absent ID
// below next is retired. Validation against a previous snapshot is separate.
func (lf *LockFile) Validate() error {
	if lf == nil {
		return fmt.Errorf("luxo.lock must be an object")
	}
	if lf.Version != currentVersion {
		return versionError(lf.Version)
	}
	if lf.Models == nil || lf.APIs == nil {
		return fmt.Errorf("luxo.lock models and apis must not be null")
	}
	for _, group := range []struct {
		name   string
		spaces map[string]*ModelLock
		limit  int
	}{
		{"models", lf.Models, codec.MaxSelectionFieldID}, {"types", lf.Types, codec.MaxSelectionFieldID}, {"events", lf.Events, codec.MaxEventFieldID},
	} {
		for name, o := range group.spaces {
			if err := lf.validateObject(group.name, name, o, group.limit); err != nil {
				return err
			}
		}
	}
	for name, members := range lf.Enums {
		if name == "" || !orderedNames(members) || len(members) == 0 {
			return fmt.Errorf("luxo.lock invalid enum %q", name)
		}
	}
	return lf.validateMethods()
}

func (lf *LockFile) validateObject(group, name string, o *ModelLock, limit int) error {
	if name == "" || o == nil || o.Fields == nil {
		return fmt.Errorf("luxo.lock %s has an empty name or missing declaration %q", group, name)
	}
	if err := lf.validateSealed(group, name, o); err != nil {
		return err
	}
	if group == "types" && o.Service != "" && lf.Models[name] != nil && lf.Models[name].Service != "" {
		return fmt.Errorf("luxo.lock duplicate field space %s", name)
	}
	if o.Service == "" && len(o.Fields) > 0 {
		return fmt.Errorf("luxo.lock %s.%s is missing its service", group, name)
	}
	if err := lf.validateFields(name, o.Fields, o.NextID, limit); err != nil {
		return fmt.Errorf("%s: %w", group, err)
	}
	return nil
}

func (lf *LockFile) validateMethods() error {
	for name, m := range lf.APIs {
		if m == nil || m.Service == "" || m.Params == nil || m.Result == "" || m.Access != "public" && m.Access != "internal" {
			return fmt.Errorf("luxo.lock incomplete API %q", name)
		}
		if m.Mode != "unary" && m.Mode != "page" && m.Mode != "stream" && m.Mode != "nativeStream" {
			return fmt.Errorf("luxo.lock invalid mode for %s", name)
		}
		if m.Result != "Void" && !lf.validType(m.Result) {
			return fmt.Errorf("luxo.lock api %s has unknown result %q", name, m.Result)
		}
		if err := lf.validateFields(name, m.Params, m.NextID, MaxParameterID); err != nil {
			return fmt.Errorf("API parameters: %w", err)
		}
		if !orderedNames(m.Sorters) {
			return fmt.Errorf("luxo.lock invalid sorters for %s", name)
		}
		for field, operators := range m.Filters {
			if field == "" || !orderedNames(operators) || len(operators) == 0 {
				return fmt.Errorf("luxo.lock invalid filters for %s.%s", name, field)
			}
		}
	}
	for name, next := range lf.RetiredParams {
		if name == "" || lf.APIs[name] != nil || next <= 1 || next > MaxParameterID+1 {
			return fmt.Errorf("luxo.lock invalid retired parameter counter for %q", name)
		}
	}
	return validateSpace("apis", lf.APIs, func(m *APILock) int { return m.ID }, lf.NextAPIID, codec.MaxAPIID, nil)
}

func orderedNames(values []string) bool {
	for i, v := range values {
		if v == "" || i > 0 && v <= values[i-1] {
			return false
		}
	}
	return true
}

func (lf *LockFile) validateFields(scope string, fields map[string]Field, next int64, limit int) error {
	check := func(name string, f Field) error {
		if !lf.validType(f.Type) {
			return fmt.Errorf("luxo.lock %s.%s has unknown type %q", scope, name, f.Type)
		}
		if o := f.FieldOptions; o != nil && (!o.Access.Valid() || !o.Role.Valid() || !o.Missing.Policy.Valid() ||
			o.Missing.Default != "" && (o.Missing.Policy != wire.Required || !lf.validDefault(f.Type, o.Missing.Default))) {
			return fmt.Errorf("luxo.lock invalid field metadata for %s.%s", scope, name)
		}
		return nil
	}
	return validateSpace(scope, fields, func(f Field) int { return f.ID }, next, limit, check)
}

// Defaults use the same typed, canonical literals as the compiler. In
// particular, "null" is a string, while null is a distinct wire value.
func (lf *LockFile) validDefault(typ, value string) bool {
	if value == "null" {
		return strings.HasSuffix(typ, "?") || typ == "JSON"
	}
	name := strings.TrimSuffix(typ, "?")
	switch name {
	case "Int", "Duration":
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && strconv.FormatInt(n, 10) == value
	case "Float":
		n, err := strconv.ParseFloat(value, 64)
		return err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && strconv.FormatFloat(n, 'g', -1, 64) == value
	case "Boolean":
		return value == "true" || value == "false"
	default:
		text, err := strconv.Unquote(value)
		return err == nil && strconv.Quote(text) == value && (name == "String" || slices.Contains(lf.Enums[name], text))
	}
}

func validateSpace[T any](scope string, values map[string]T, idOf func(T) int, next int64, limit int, check func(string, T) error) error {
	maximum, err := wire.ValidateSpace(scope, values, idOf, limit, check)
	if err != nil {
		return err
	}
	if next <= int64(maximum) || next > int64(limit)+1 {
		return fmt.Errorf("luxo.lock %s next %d must exceed assigned ID %d and not exceed %d", scope, next, maximum, int64(limit)+1)
	}
	return nil
}

func baseType(raw string) string {
	name := strings.TrimSuffix(raw, "?")
	if len(name) > 2 && name[0] == '[' && name[len(name)-1] == ']' {
		name = name[1 : len(name)-1]
	}
	return name
}

func (lf *LockFile) validType(raw string) bool {
	name := baseType(raw)
	if semantic.IsBuiltinTypeName(name) {
		return true
	}
	if lf.activeObject(name) != nil {
		return true
	}
	_, ok := lf.Enums[name]
	return ok
}

func (lf *LockFile) activeObject(name string) *ModelLock {
	for _, group := range []map[string]*ModelLock{lf.Models, lf.Types, lf.Events} {
		if o := group[name]; o != nil && o.Service != "" {
			return o
		}
	}
	return nil
}
