package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

type embeddedFieldAccess uint8

const (
	embeddedFieldRead embeddedFieldAccess = 1 << iota
	embeddedFieldWrite
)

// Go leaves leading underscores unexported after field capitalization.
func hasPrivateGoField(name string) bool {
	return strings.HasPrefix(name, "_")
}

func embeddedCopyField(original *ast.FieldDecl) bool {
	return original != nil && !hasDirective(original.Directives, "hidden") && !hasDirective(original.Directives, "internal")
}

func (ctx *EventContext) usesEmbeddedPrivateFields(files []*ast.File) bool {
	for _, file := range files {
		for _, ext := range file.Extends {
			if hasPrivateGoField(ctx.ModelIDField[ext.Name]) {
				return true
			}
			for _, field := range ext.Fields {
				if hasPrivateGoField(field.Name) {
					return true
				}
			}
		}
	}
	for _, calls := range ctx.remoteLoadCalls {
		for _, call := range calls {
			for _, name := range call.argNames {
				if hasPrivateGoField(name) {
					return true
				}
			}
		}
	}
	return false
}

func (ctx *EventContext) recordEmbeddedPrivateFields(files []*ast.File) {
	if len(ctx.embeddedModels) == 0 || !ctx.usesEmbeddedPrivateFields(files) {
		return
	}
	g := &GeneratorContext{events: ctx}
	plan := embeddedLoaderPlan{models: g.embeddedModelViews(files, nil), owners: ctx.ModelModule}
	seen := make(map[embeddedModelCopy]bool)
	for _, file := range files {
		target := moduleNameFromFile(file.Name)
		for _, ext := range file.Extends {
			source := ctx.ModelModule[ext.Name]
			if source == target || ctx.embeddedModels[ext.Name].owner == nil ||
				len(plan.projectedRelations(ctx.ModelFields[ext.Name], target, ext.Name)) == 0 {
				continue
			}
			copy := embeddedModelCopy{source: source, target: target, model: ext.Name}
			ctx.recordPrivateCopyFields(plan, copy, seen)
			ctx.recordPrivateLookupFields(plan.models[source][ext.Name], copy)
		}
	}
}

func (ctx *EventContext) recordPrivateCopyFields(plan embeddedLoaderPlan, copy embeddedModelCopy, seen map[embeddedModelCopy]bool) {
	if seen[copy] {
		return
	}
	seen[copy] = true
	source, target := plan.models[copy.source][copy.model], plan.models[copy.target][copy.model]
	for _, field := range target.Fields {
		if field.Type == nil || !plan.canCopyEmbeddedField(copy, modelField(source, field.Name)) {
			continue
		}
		if hasPrivateGoField(field.Name) {
			ctx.addEmbeddedFieldAccess(copy.source, copy.model, field.Name, embeddedFieldRead)
			ctx.addEmbeddedFieldAccess(copy.target, copy.model, field.Name, embeddedFieldWrite)
		}
		if plan.copiesEmbeddedRelation(copy, field.Type.Name) {
			child := embeddedModelCopy{source: copy.source, target: copy.target, model: field.Type.Name}
			ctx.recordPrivateCopyFields(plan, child, seen)
		}
	}
}

func (ctx *EventContext) recordPrivateLookupFields(model *ast.ModelDecl, copy embeddedModelCopy) {
	if key := primaryKeyFieldName(model); hasPrivateGoField(key) && embeddedCopyField(modelField(model, key)) {
		ctx.addEmbeddedFieldAccess(copy.source, copy.model, key, embeddedFieldRead)
	}
	for _, call := range ctx.remoteLoadCalls[copy.source] {
		if call.modelName != copy.model || embeddedPrivateLookup(model, call) {
			continue
		}
		for _, name := range call.argNames {
			if hasPrivateGoField(name) && embeddedCopyField(modelField(model, name)) {
				ctx.addEmbeddedFieldAccess(copy.source, copy.model, name, embeddedFieldRead)
			}
		}
	}
}

func (ctx *EventContext) addEmbeddedFieldAccess(module, model, field string, access embeddedFieldAccess) {
	projection := ctx.embeddedModels[model]
	if projection.privateFields == nil {
		projection.privateFields = make(map[string]map[string]embeddedFieldAccess)
		ctx.embeddedModels[model] = projection
	}
	fields := projection.privateFields[module]
	if fields == nil {
		fields = make(map[string]embeddedFieldAccess)
		projection.privateFields[module] = fields
	}
	fields[field] |= access
}

func (g *GeneratorContext) writeEmbeddedPrivateFieldMethods(b *strings.Builder, file string, model *ast.ModelDecl, enums map[string]bool) {
	if g.events == nil {
		return
	}
	modules := g.events.embeddedModels[model.Name].privateFields
	if len(modules) == 0 {
		return
	}
	accessors := modules[moduleNameFromFile(file)]
	for _, field := range model.Fields {
		access := accessors[field.Name]
		if access == 0 {
			continue
		}
		infos, _, _ := g.collectFieldInfos([]*ast.FieldDecl{field}, enums)
		typ := infos[0].goType
		if access&embeddedFieldRead != 0 {
			fmt.Fprintf(b, "\nfunc (row *%s) %s() %s { return row.%s }\n", model.Name, embeddedPolicyMethod(model, field.Name, "LoadGet"), typ, field.Name)
		}
		if access&embeddedFieldWrite != 0 {
			fmt.Fprintf(b, "\nfunc (row *%s) %s(value %s) { row.%s = value }\n", model.Name, embeddedPolicyMethod(model, field.Name, "LoadSet"), typ, field.Name)
		}
	}
}

func readEmbeddedModelField(receiver string, model *ast.ModelDecl, field string) string {
	if hasPrivateGoField(field) {
		return receiver + "." + embeddedPolicyMethod(model, field, "LoadGet") + "()"
	}
	return receiver + "." + str.Capitalize(field)
}

func writeEmbeddedModelField(receiver string, model *ast.ModelDecl, field, value string) string {
	if hasPrivateGoField(field) {
		return receiver + "." + embeddedPolicyMethod(model, field, "LoadSet") + "(" + value + ")"
	}
	return receiver + "." + str.Capitalize(field) + " = " + value
}

// Hidden named keys are used only while grouping matches for the supplied
// query keys. They are never exposed through a general field accessor.
func embeddedPrivateLookup(model *ast.ModelDecl, call loadCallInfo) bool {
	for _, name := range call.argNames {
		if hasPrivateGoField(name) && !embeddedCopyField(modelField(model, name)) {
			return true
		}
	}
	return false
}
