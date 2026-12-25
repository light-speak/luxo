package schema

import (
	"fmt"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

// Each set checks a single declaration of known size. Use a bounded scan
// for short declarations and maps for larger ones.
const inlineIdentifiers = 8

type identifierSet struct {
	smallIDs   [inlineIdentifiers]int
	smallNames [inlineIdentifiers]string
	count      int
	ids        map[int]struct{}
	names      map[string]struct{}
	maximum    int
}

func newIdentifierSet(maximum, count int) identifierSet {
	if count <= inlineIdentifiers {
		return identifierSet{maximum: maximum}
	}
	return identifierSet{ids: make(map[int]struct{}, count), names: make(map[string]struct{}, count), maximum: maximum}
}

type declarationPath struct {
	name, variant string
}

func (p declarationPath) String() string {
	if p.variant == "" {
		return p.name
	}
	return p.name + "." + p.variant
}

// Keep diagnostic strings separate so a failed check can format the owner
// without making both scratch maps escape on the successful path.
func (set *identifierSet) add(owner declarationPath, name string, id int) error {
	if name == "" || id <= 0 || id > set.maximum {
		return fmt.Errorf("schema: %s member %q ID %d must be in 1..%d with a nonempty name", owner, name, id, set.maximum)
	}
	if set.ids == nil {
		if slices.Contains(set.smallIDs[:set.count], id) {
			return owner.duplicateID(id)
		}
		if slices.Contains(set.smallNames[:set.count], name) {
			return owner.duplicateName(name)
		}
		set.smallIDs[set.count], set.smallNames[set.count] = id, name
		set.count++
		return nil
	}
	if _, exists := set.ids[id]; exists {
		return owner.duplicateID(id)
	}
	if _, exists := set.names[name]; exists {
		return owner.duplicateName(name)
	}
	set.ids[id], set.names[name] = struct{}{}, struct{}{}
	return nil
}

func (p declarationPath) duplicateID(id int) error {
	return fmt.Errorf("schema: %s has duplicate ID %d", p, id)
}

func (p declarationPath) duplicateName(name string) error {
	return fmt.Errorf("schema: %s has duplicate name %q", p, name)
}

func validateFields(name string, fields []Field) error {
	if name == "" {
		return fmt.Errorf("schema: declaration must have a nonempty name")
	}
	set := newIdentifierSet(codec.MaxSelectionFieldID, len(fields))
	for i := range fields {
		field := &fields[i]
		if err := set.add(declarationPath{name: name}, field.Name, field.ID); err != nil {
			return err
		}
		if !field.Type.valid() {
			return fmt.Errorf("schema: %s.%s has unknown field type %d", name, field.Name, field.Type)
		}
	}
	return nil
}

func validateAPIDefinition(a *API) error {
	if a == nil {
		return fmt.Errorf("schema: nil API declaration")
	}
	if a.Name == "" || a.ID <= 0 || a.ID > codec.MaxAPIID {
		return fmt.Errorf("schema: API %q ID %d must be in 1..%d with a nonempty name", a.Name, a.ID, codec.MaxAPIID)
	}
	set := newIdentifierSet(codec.MaxParameterID, len(a.Params))
	for _, param := range a.Params {
		if err := set.add(declarationPath{name: a.Name}, param.Name, param.ID); err != nil {
			return err
		}
		if !param.Type.valid() {
			return fmt.Errorf("schema: API %s parameter %s has unknown field type %d", a.Name, param.Name, param.Type)
		}
	}
	return nil
}

func (s *Schema) validatedAPIIndex() (map[int]string, error) {
	ids := make(map[int]string, len(s.APIs))
	for name, api := range s.APIs {
		if err := validateAPIDefinition(api); err != nil {
			return nil, err
		}
		if name != api.Name {
			return nil, fmt.Errorf("schema: API key %q does not match %q", name, api.Name)
		}
		if previous, ok := ids[api.ID]; ok {
			return nil, fmt.Errorf("schema: API ID %d is shared by %q and %q", api.ID, previous, name)
		}
		ids[api.ID] = name
	}
	return ids, nil
}

// ValidateDeclarations checks model, type and sealed declarations, via paths
// and sealed references without building runtime indexes. Use Prepare to also
// validate API identities and make a decoded Schema ready to serve requests.
func (s *Schema) ValidateDeclarations() error {
	if s == nil {
		return fmt.Errorf("schema: nil runtime schema")
	}
	for name, model := range s.Models {
		if model == nil || model.Name != name {
			return fmt.Errorf("schema: model %q is nil or has a different name", name)
		}
		if err := validateFields(name, model.Fields); err != nil {
			return err
		}
		if err := s.validateModelViaPaths(model); err != nil {
			return err
		}
	}
	for name, decl := range s.Types {
		if decl == nil || decl.Name != name {
			return fmt.Errorf("schema: type %q is nil or has a different name", name)
		}
		if err := validateFields(name, decl.Fields); err != nil {
			return err
		}
		for i := range decl.Fields {
			if decl.Fields[i].RelationKind == RelationVia {
				return fmt.Errorf("schema: via path %s.%s must declare a model list relation", name, decl.Fields[i].Name)
			}
		}
	}
	return s.validateSealedDeclarations()
}
