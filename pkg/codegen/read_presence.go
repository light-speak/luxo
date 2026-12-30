package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

type inputFieldMode uint8

const (
	inputFieldOptional inputFieldMode = iota
	inputFieldRequired
	inputFieldDefaulted
)

func (g *GeneratorContext) readableObjectFieldID(model string, field *ast.FieldDecl) int {
	if field.Type == nil || hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
		return 0
	}
	return g.modelFieldID(model, field.Name)
}

func (g *GeneratorContext) inputFieldPresence(model *ast.ModelDecl, field *ast.FieldDecl, enums map[string]bool) inputFieldMode {
	if hasObjectDefault(field) {
		return g.defaultInputMode(model)
	}
	if g.isModelReference(model.Name) && (unloadedColumn(model, field) || isRelationField(field, enums)) {
		return inputFieldOptional
	}
	return inputFieldRequired
}

func (g *GeneratorContext) defaultInputMode(model *ast.ModelDecl) inputFieldMode {
	if len(g.objectDefaults[model.Name]) != 0 {
		return inputFieldDefaulted
	}
	return inputFieldOptional
}

// Model columns may be unloaded. In particular, omitting a nullable
// column must not mark it as an explicit write of NULL. Plain input
// types still require nullable fields without a declared default.
func unloadedColumn(model *ast.ModelDecl, field *ast.FieldDecl) bool {
	return field.Type.Nullable || field.Computed != nil || managedInputColumn(model, field)
}

func managedInputColumn(model *ast.ModelDecl, field *ast.FieldDecl) bool {
	return (field.Name == "deletedAt" && isSoftDelete(model)) || isAutoManaged(field, model.Directives)
}

type rowInputField struct {
	field *ast.FieldDecl
	mode  inputFieldMode
}

func (g *GeneratorContext) trackedInputFields(model *ast.ModelDecl, enums map[string]bool, tracked []rowInputField) []rowInputField {
	// Save readers already record one bit per stored column. Preserve holes
	// for unreadable and optional columns so their slots cannot shift.
	fields := model.Fields
	save := g.instanceSaves[model.Name]
	if save != nil {
		fields = save.fields
	}
	if len(fields) > cap(tracked) {
		tracked = make([]rowInputField, 0, len(fields))
	}
	for _, field := range fields {
		mode := inputFieldOptional
		if g.readableObjectFieldID(model.Name, field) != 0 {
			mode = g.inputFieldPresence(model, field, enums)
		}
		if save != nil || mode != inputFieldOptional {
			tracked = append(tracked, rowInputField{field: field, mode: mode})
		}
	}
	return tracked
}

func (g *GeneratorContext) writeBinaryInputPresence(b *strings.Builder, model, receiver string, tracked []rowInputField, enums map[string]bool) {
	plan := g.instanceSaves[model]
	if plan != nil {
		plan.write(b, "%s._luxoSaveExplicit = %s._luxoSaveLoaded\n", receiver, receiver)
		key := primaryKeyFieldName(plan.model)
		slot := plan.index[key]
		fmt.Fprintf(b, "\tif patch { dec.RequireFields(%q, %q, %#x, %s.%sLoaded[%d]); return }\n",
			model, key+"\x00", uint64(1)<<(slot%64), receiver, plan.prefix, slot/64)
	}
	for start := 0; start < len(tracked); start += 64 {
		writeBinaryRequiredWord(b, model, start/64, tracked[start:min(start+64, len(tracked))], plan, receiver)
	}
	if len(g.objectDefaults[model]) == 0 {
		return
	}
	b.WriteString("\tif dec.Err() != nil { return }\n")
	for index, slot := range tracked {
		if slot.mode == inputFieldDefaulted {
			fmt.Fprintf(b, "\tif _inputSeen%d & %#x == 0 {\n", index/64, uint64(1)<<(index%64))
			writeObjectDefaultAssignment(b, slot.field, receiver+"."+str.Capitalize(slot.field.Name), "\t\t", enums)
			b.WriteString("\t}\n")
		}
	}
	g.writeUnaddressableInputDefaults(b, model, receiver, enums)
}

func writeBinaryRequiredWord(b *strings.Builder, model string, word int, fields []rowInputField, plan *instanceSavePlan, receiver string) {
	var required uint64
	var names strings.Builder
	for index, slot := range fields {
		if slot.mode == inputFieldRequired {
			required |= uint64(1) << index
			names.WriteString(slot.field.Name)
			names.WriteByte(0)
		}
	}
	if required == 0 {
		return
	}
	if plan != nil {
		fmt.Fprintf(b, "\tdec.RequireFields(%q, %q, %#x, %s.%sLoaded[%d])\n", model, names.String(), required, receiver, plan.prefix, word)
		return
	}
	fmt.Fprintf(b, "\tdec.RequireFields(%q, %q, %#x, _inputSeen%d)\n", model, names.String(), required, word)
}
