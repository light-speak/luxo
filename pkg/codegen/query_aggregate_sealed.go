package codegen

import (
	"slices"
	"strconv"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

type responseAggregateField struct {
	accessor string
	typ      *ast.TypeRef
	pointer  bool
}

func (c generationTypes) aggregateResponseContainer(name string) bool {
	return c.generator.typeDeclarations[name] != nil || c.generator.sealedDeclaration(name) != nil
}

// Source and selection paths use Luxo names. The planned accessors follow the
// generated Go representation, including guarded variant payloads.
func (c generationTypes) aggregateResponseFields(root *ast.TypeRef, path []string) []responseAggregateField {
	if len(path) == 0 {
		return nil
	}
	fields := make([]responseAggregateField, 0, len(path))
	current := root
	for len(path) > 0 {
		if current == nil {
			return nil
		}
		if decl := c.generator.typeDeclarations[current.Name]; decl != nil {
			index := slices.IndexFunc(decl.Fields, func(field *ast.FieldDecl) bool { return field.Name == path[0] })
			if index < 0 || decl.Fields[index].Type == nil {
				return nil
			}
			field := decl.Fields[index]
			current = field.Type
			fields = append(fields, responseAggregateField{
				accessor: "." + str.Capitalize(field.Name),
				typ:      current,
				pointer:  !current.IsList && (current.Nullable || isRelationField(field, c.enums)),
			})
			path = path[1:]
			continue
		}
		variant, payload, ok := c.aggregateSealedResponseFields(current.Name, path)
		if !ok {
			return nil
		}
		fields = append(fields, variant, payload)
		current = payload.typ
		path = path[2:]
	}
	return fields
}

func (c generationTypes) aggregateSealedResponseFields(name string, path []string) (variant, payload responseAggregateField, ok bool) {
	owner := c.generator.sealedDeclaration(name)
	if owner == nil || len(path) < 2 {
		return variant, payload, false
	}
	index := slices.IndexFunc(owner.Variants, func(item *ast.SealedVariant) bool { return item.Name == path[0] })
	if index < 0 {
		return variant, payload, false
	}
	selected := owner.Variants[index]
	index = slices.IndexFunc(selected.Fields, func(field *ast.ParamDecl) bool { return field.Name == path[1] })
	if index < 0 || selected.Fields[index].Type == nil {
		return variant, payload, false
	}
	field := selected.Fields[index]
	variantName := owner.Name + "." + selected.Name
	tag := strconv.Itoa(c.generator.modelFieldID(owner.Name, selected.Name))
	id := strconv.Itoa(c.generator.modelFieldID(variantName, field.Name))
	variant = responseAggregateField{accessor: ".AsVariant" + tag + "()", typ: &ast.TypeRef{Name: variantName, Nullable: true}, pointer: true}
	payload = responseAggregateField{
		accessor: ".F" + id,
		typ:      field.Type,
		pointer:  !field.Type.IsList && (field.Type.Nullable || c.models[field.Type.Name] != nil),
	}
	return variant, payload, true
}
