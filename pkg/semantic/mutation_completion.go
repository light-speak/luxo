package semantic

import "github.com/light-speak/luxo/internal/inferred"

// VisitMutationSetterFields visits the effective fields accepted as setters by
// create or update. A declaration shadows any inherited field with the same name.
func (r *Result) VisitMutationSetterFields(model *ResolvedType, create bool, yield func(string, *FieldInfo)) {
	visitEffectiveFields(model, func(name string, field *FieldInfo) {
		if canSetMutationField(model, name, field, create) {
			yield(name, field)
		}
	})
}

// Keep diagnostics and completions consistent for overrides and diamond inheritance.
func visitEffectiveFields(model *ResolvedType, yield func(string, *FieldInfo)) {
	var names map[string]bool
	var owners map[*ResolvedType]bool
	if len(model.Parents) != 0 {
		names = make(map[string]bool, len(model.Fields))
		owners = make(map[*ResolvedType]bool)
	}
	var visit func(*ResolvedType)
	visit = func(owner *ResolvedType) {
		if owners != nil {
			if owner == nil || owners[owner] {
				return
			}
			owners[owner] = true
		}
		for name, field := range owner.Fields {
			if names != nil {
				if names[name] {
					continue
				}
				names[name] = true
			}
			yield(name, field)
		}
		for _, parent := range owner.Parents {
			visit(parent)
		}
	}
	visit(model)
}

func canSetMutationField(model *ResolvedType, name string, field *FieldInfo, create bool) bool {
	metadata := resolvedMutationField(field)
	if metadata.TypeName == "" || metadata.Computed || metadata.Relation || name == "where" && !create {
		return false
	}
	immutable, restriction := mutationSetterPolicy(model, name, field, create)
	return !immutable && restriction == mutationFieldWritable
}

func resolvedMutationField(field *FieldInfo) inferred.MutationField {
	if field == nil || field.Type == nil {
		return inferred.MutationField{}
	}
	return inferred.MutationField{TypeName: field.Type.Name, List: field.Type.IsList, Nullable: field.Type.Nullable,
		Computed: field.Computed || field.IsMethod, Relation: field.Type.Kind == TypeModel}
}

type mutationFieldRestriction uint8

const (
	mutationFieldWritable mutationFieldRestriction = iota
	mutationFieldGeneratedInteger
	mutationFieldManaged
	mutationFieldInternal
)

func mutationSetterPolicy(model *ResolvedType, name string, field *FieldInfo, create bool) (immutable bool, restriction mutationFieldRestriction) {
	var generated, internal bool
	for _, directive := range field.Directives {
		switch directive {
		case "auto", "serial":
			generated = true
		case "internal":
			internal = true
		case "immutable":
			immutable = !create
		}
	}
	switch {
	case generated && create && field.Type.Kind == TypeInt:
		restriction = mutationFieldGeneratedInteger
	case generated || field.Type.Kind == TypeDateTime && (name == "createdAt" || name == "updatedAt") && model.managedTimestamps:
		restriction = mutationFieldManaged
	case internal && create:
		restriction = mutationFieldInternal
	}
	return immutable, restriction
}
