// Package wire describes the effective protocol after type checking and
// expansion. The compiler supplies names and behavior. The lock supplies IDs.
package wire

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// Catalog is built before assigning any identifiers. No runtime loads this data.
type Catalog struct {
	Models map[string]*Object  `json:"models"`
	Types  map[string]*Object  `json:"types,omitempty"`
	Events map[string]*Object  `json:"events,omitempty"`
	Enums  map[string][]string `json:"enums,omitempty"`
	APIs   map[string]*Method  `json:"apis"`
}

type Object struct {
	Service string           `json:"service,omitempty"`
	Kind    string           `json:"kind,omitempty"`
	NextID  int64            `json:"next"`
	Fields  map[string]Field `json:"fields"`
}

type Method struct {
	ID      int                 `json:"id"`
	Service string              `json:"service"`
	Access  string              `json:"access"`
	Mode    string              `json:"mode"`
	NextID  int64               `json:"next"`
	Params  map[string]Field    `json:"params"`
	Result  string              `json:"result"`
	Filters map[string][]string `json:"filters,omitempty"`
	Sorters []string            `json:"sorters,omitempty"`
}

// Field belongs to one numbering space. The absence of Missing means required
// for input. Response fields are projected independently of that rule.
type Field struct {
	ID   int    `json:"id"`
	Type string `json:"type"`
	*FieldOptions
}

// The ordinary required field needs only an identifier and a type. Keep
// non-default rules inline in JSON, without reserving them in every map slot.
type FieldOptions struct {
	Missing Missing `json:"missing,omitzero"`
	Source  string  `json:"source,omitempty"`
	Access  Access  `json:"access,omitzero"`
	Role    Role    `json:"role,omitzero"`
}

func (f Field) Options() FieldOptions {
	if f.FieldOptions == nil {
		return FieldOptions{}
	}
	return *f.FieldOptions
}

// Shadow the promoted names so callers cannot accidentally dereference the
// absent options of an ordinary field. The JSON names remain unchanged.
func (f Field) Missing() Missing { return f.Options().Missing }
func (f Field) Source() string   { return f.Options().Source }
func (f Field) Access() Access   { return f.Options().Access }
func (f Field) Role() Role       { return f.Options().Role }

// FieldOptionsBuffer groups metadata owned by one set of fields. Bound the
// reservation for sparse models and keep every returned address stable.
type FieldOptionsBuffer struct {
	free []FieldOptions
}

func (b *FieldOptionsBuffer) Copy(options FieldOptions, remaining int) *FieldOptions {
	if options == (FieldOptions{}) {
		return nil
	}
	if len(b.free) == 0 {
		b.free = make([]FieldOptions, min(max(remaining, 1), 32))
	}
	slot := &b.free[0]
	b.free = b.free[1:]
	*slot = options
	return slot
}

// A default is a typed literal, stored as text to preserve exact integers,
// fractional values, negative zero and the difference between null and "null".
type Missing struct {
	Default string `json:"default,omitempty"`
	Policy  Policy `json:"policy,omitzero"`
}

// String is for diagnostics. Compare the original values and keep their
// canonical representation in the contract, but never log a string literal.
func (m Missing) String() string {
	if strings.HasPrefix(m.Default, "\"") {
		return "default <redacted>"
	}
	if m.Default != "" {
		return "default " + m.Default
	}
	if m.Policy != Required {
		return m.Policy.String()
	}
	return "required"
}

func (m Missing) Optional() bool { return m != Missing{} }

func TypeName(ref *ast.TypeRef) string {
	if ref == nil {
		return "Void"
	}
	name := ref.Name
	if len(ref.Tuple) > 0 {
		name = "(" + typeList(ref.Tuple) + ")"
	}
	if len(ref.TypeArgs) > 0 {
		name += "<" + typeList(ref.TypeArgs) + ">"
	}
	if ref.IsList {
		name = "[" + name + "]"
	}
	if ref.Nullable {
		name += "?"
	}
	return name
}
func typeList(types []*ast.TypeRef) string {
	parts := make([]string, len(types))
	for i, item := range types {
		parts[i] = TypeName(item)
	}
	return strings.Join(parts, ",")
}

// IDs is the projection used for code generation. It does not retain the lock.
type IDs struct {
	EventFields map[string]map[string]int
	ModelFields map[string]map[string]int
	APIs        map[string]int
	APIParams   map[string]map[string]int
}

func (c Catalog) IDs() IDs {
	ids := IDs{EventFields: make(map[string]map[string]int, len(c.Events)), ModelFields: make(map[string]map[string]int, len(c.Models)+len(c.Types)), APIs: make(map[string]int, len(c.APIs)), APIParams: make(map[string]map[string]int, len(c.APIs))}
	for name, object := range c.Events {
		if object.Service != "" {
			ids.EventFields[name] = object.IDs()
		}
	}
	for _, spaces := range []map[string]*Object{c.Models, c.Types} {
		for name, object := range spaces {
			if object.Service != "" {
				ids.ModelFields[name] = object.IDs()
			}
		}
	}
	for name, method := range c.APIs {
		ids.APIs[name] = method.ID
		ids.APIParams[name] = fieldIDs(method.Params)
	}
	return ids
}

func (o *Object) IDs() map[string]int { return fieldIDs(o.Fields) }
func fieldIDs(fields map[string]Field) map[string]int {
	ids := make(map[string]int, len(fields))
	for name, f := range fields {
		ids[name] = f.ID
	}
	return ids
}

// ValidateSpace checks a single identifier space without allocating a bitmap
// proportional to its highest ID. Limits can be as large as 2^31-1.
// An optional check validates declarations before reporting identifier errors.
func ValidateSpace[T any](scope string, items map[string]T, idOf func(T) int, limit int, check func(string, T) error) (int, error) {
	maximum := 0
	// Most field and parameter sets fit in four words. Allocate only for
	// IDs outside this prefix, including sparse IDs from old declarations.
	var local [4]uint64
	var sparse map[int]bool
	var identifierErr error
	for name, item := range items {
		if check != nil {
			if err := check(name, item); err != nil {
				return 0, err
			}
		}
		if identifierErr != nil {
			if check == nil {
				break
			}
			continue
		}
		if name == "" {
			identifierErr = fmt.Errorf("luxo.lock %s contains an empty declaration name", scope)
			continue
		}
		id := idOf(item)
		if id <= 0 || id > limit {
			identifierErr = fmt.Errorf("luxo.lock %s ID %d is outside 1..%d", scope, id, limit)
			continue
		}
		// A single declaration cannot collide, even if its ID is sparse.
		if len(items) == 1 {
			return id, nil
		}
		var duplicate bool
		if id <= len(local)*64 {
			word, bit := (id-1)/64, uint64(1)<<((id-1)%64)
			duplicate = local[word]&bit != 0
			local[word] |= bit
		} else {
			if sparse == nil {
				sparse = make(map[int]bool, max(0, len(items)-len(local)*64))
			}
			duplicate = sparse[id]
			sparse[id] = true
		}
		if duplicate {
			var previous string
			for other, value := range items {
				if other != name && idOf(value) == id {
					previous = other
					break
				}
			}
			identifierErr = fmt.Errorf("luxo.lock %s ID %d is shared by %q and %q", scope, id, previous, name)
			continue
		}
		maximum = max(maximum, id)
	}
	if identifierErr != nil {
		return 0, identifierErr
	}
	return maximum, nil
}

func IntegerDefault(n int) Missing { return Missing{Default: strconv.Itoa(n)} }
