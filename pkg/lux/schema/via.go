package schema

import "fmt"

// validateViaEntries rejects stale metadata even when its field cannot be
// selected. The dependency builder also calls this independently of Prepare.
func validateViaEntries(model *Model) error {
	for name := range model.ViaPaths {
		field := declaredViaField(model, name)
		if field == nil || field.RelationKind != RelationVia {
			return fmt.Errorf("schema: via path %s.%s does not identify a via field", model.Name, name)
		}
	}
	return nil
}

func (s *Schema) validateModelViaPaths(model *Model) error {
	if err := validateViaEntries(model); err != nil {
		return err
	}
	for _, field := range model.Fields {
		if field.RelationKind == RelationVia {
			if _, _, err := s.resolveViaPath(model, field); err != nil {
				return err
			}
		}
	}
	return nil
}

func declaredViaField(model *Model, name string) *Field {
	// Prepare validates decoded or edited declarations before rebuilding
	// indexes, so read the actual fields rather than any prior index.
	for i := range model.Fields {
		if model.Fields[i].Name == name {
			return &model.Fields[i]
		}
	}
	return nil
}

func (s *Schema) resolveViaPath(model *Model, field Field) (intermediate, target *Model, err error) {
	if s.Models[model.Name] != model || !field.Relation || !field.IsList || field.Type != FieldModel || field.Computed || field.Nullable {
		return nil, nil, fmt.Errorf("schema: via path %s.%s must declare a model list relation without nullability or a computed body", model.Name, field.Name)
	}
	path, ok := model.ViaPaths[field.Name]
	if !ok {
		return nil, nil, fmt.Errorf("schema: via path %s.%s is missing its collection and member", model.Name, field.Name)
	}
	intermediate, target, err = s.resolveViaHops(model, field, path)
	if err != nil {
		return nil, nil, fmt.Errorf("schema: via path %s.%s: %w", model.Name, field.Name, err)
	}
	return intermediate, target, nil
}

func (s *Schema) resolveViaHops(model *Model, field Field, path ViaPath) (*Model, *Model, error) {
	collection := declaredViaField(model, path.Collection)
	if !directViaHop(collection) || !collection.IsList || collection.RelationKind != RelationHasMany {
		return nil, nil, fmt.Errorf("collection %q must be a direct list relation on %s", path.Collection, model.Name)
	}
	intermediate, err := s.viaHopTarget(model, collection)
	if err != nil {
		return nil, nil, err
	}
	member := declaredViaField(intermediate, path.Member)
	if !directViaHop(member) || member.IsList || (member.RelationKind != RelationBelongsTo && member.RelationKind != RelationHasOne) {
		return nil, nil, fmt.Errorf("member %q must be a direct single relation on %s", path.Member, intermediate.Name)
	}
	target, err := s.viaHopTarget(intermediate, member)
	if err != nil {
		return nil, nil, err
	}
	if field.TypeName != target.Name {
		return nil, nil, fmt.Errorf("member %s.%s targets %s, expected %s", intermediate.Name, member.Name, target.Name, field.TypeName)
	}
	if field.LocalKey != collection.LocalKey {
		return nil, nil, fmt.Errorf("local key %q must match collection %s.%s local key %q", field.LocalKey, model.Name, collection.Name, collection.LocalKey)
	}
	if field.RemoteKey != "" {
		return nil, nil, fmt.Errorf("remote key must be empty for a via relation")
	}
	if outsideViaModule(field.Module, model.Module) || outsideViaModule(field.TargetModule, target.Module) {
		return nil, nil, fmt.Errorf("module mismatch for via relation")
	}
	return intermediate, target, nil
}

func directViaHop(field *Field) bool {
	if field == nil || !field.Relation || field.Type != FieldModel || field.Computed {
		return false
	}
	for _, directive := range field.Directives {
		switch directive {
		case "hidden", "internal", "visible":
			return false
		}
	}
	return true
}

func outsideViaModule(declared, owner string) bool {
	return declared != "" && declared != owner
}

func (s *Schema) viaHopTarget(owner *Model, hop *Field) (*Model, error) {
	target := s.Models[hop.TypeName]
	if target == nil {
		return nil, fmt.Errorf("%s.%s references unregistered model %q", owner.Name, hop.Name, hop.TypeName)
	}
	if target.Module != owner.Module || outsideViaModule(hop.Module, owner.Module) || outsideViaModule(hop.TargetModule, target.Module) {
		return nil, fmt.Errorf("module mismatch for %s.%s targeting %s", owner.Name, hop.Name, target.Name)
	}
	if hop.LocalKey == "" || hop.RemoteKey == "" {
		return nil, fmt.Errorf("%s.%s is missing a local or remote join key", owner.Name, hop.Name)
	}
	return target, nil
}
