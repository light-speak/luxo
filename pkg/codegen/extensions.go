package codegen

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

type extensionPosition struct{ file, declaration int }
type extensionScope struct{ module, model string }
type extensionGroup struct {
	first       extensionPosition
	declaration *ast.ExtendDecl
	merged      bool
}

// Merge only within a service; preserve cross-service field ownership and source ASTs.
func mergeModuleExtensions(files []*ast.File) []*ast.File {
	var groups map[extensionScope]*extensionGroup
	var skipped map[extensionPosition]bool
	for fi, file := range files {
		for ei, extension := range file.Extends {
			if groups == nil {
				groups = make(map[extensionScope]*extensionGroup)
			}
			key := extensionScope{moduleNameFromFile(file.Name), extension.Name}
			position := extensionPosition{fi, ei}
			group := groups[key]
			if group == nil {
				groups[key] = &extensionGroup{first: position, declaration: extension}
				continue
			}
			if !group.merged {
				copy := *group.declaration
				copy.Fields = slices.Clone(copy.Fields)
				group.declaration = &copy
				group.merged = true
			}
			group.declaration.Fields = append(group.declaration.Fields, extension.Fields...)
			if skipped == nil {
				skipped = make(map[extensionPosition]bool)
			}
			skipped[position] = true
		}
	}
	if len(skipped) == 0 {
		return files
	}
	output := slices.Clone(files)
	for fi, file := range files {
		extensions, changed := mergedFileExtensions(fi, file, groups, skipped)
		if changed {
			copy := *file
			copy.Extends = extensions
			output[fi] = &copy
		}
	}
	return output
}

func mergedFileExtensions(fi int, file *ast.File, groups map[extensionScope]*extensionGroup, skipped map[extensionPosition]bool) ([]*ast.ExtendDecl, bool) {
	var output []*ast.ExtendDecl
	changed := false
	for ei, extension := range file.Extends {
		position := extensionPosition{fi, ei}
		group := groups[extensionScope{moduleNameFromFile(file.Name), extension.Name}]
		omit := skipped[position]
		replace := group.merged && group.first == position
		if !changed && (omit || replace) {
			output = append(make([]*ast.ExtendDecl, 0, len(file.Extends)), file.Extends[:ei]...)
			changed = true
		}
		if !changed {
			continue
		}
		if omit {
			continue
		}
		if replace {
			extension = group.declaration
		}
		output = append(output, extension)
	}
	return output, changed
}

// Keep the owner's storage and error policies separate from the consumer's
// declarations. Only the local database scanner opens a stored value.
type projectionPolicy struct {
	hideFromSchema bool
	omit           bool
	encrypted      bool
	mask           fieldMaskRule
}

func (context *EventContext) recordProjectedFieldPolicies(files []*ast.File) {
	if len(context.remotePKModels) == 0 {
		return
	}
	for _, file := range files {
		for _, model := range file.Models {
			if !context.remotePKModels[model.Name] {
				continue
			}
			for _, field := range model.Fields {
				context.recordProjectedFieldPolicy(model.Name, field)
			}
		}
	}
}

func (context *EventContext) recordProjectedFieldPolicy(model string, field *ast.FieldDecl) {
	if len(field.Directives) == 0 {
		return
	}
	policy := errorPolicyFor(field, true)
	policy.encrypted = encryptedField(field)
	if policy == (projectionPolicy{}) {
		return
	}
	if context.modelFieldPolicies == nil {
		context.modelFieldPolicies = make(map[string]map[string]projectionPolicy)
	}
	fields := context.modelFieldPolicies[model]
	if fields == nil {
		fields = make(map[string]projectionPolicy)
		context.modelFieldPolicies[model] = fields
	}
	fields[field.Name] = policy
}

type projectionFields map[string]projectionPolicy

func (g *GeneratorContext) projectionFields(model string) projectionFields {
	if g.events == nil {
		return nil
	}
	return g.events.modelFieldPolicies[model]
}
