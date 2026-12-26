package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

type mutationInputField struct {
	field    *ast.FieldDecl
	optional bool
}

func isCRUDInputField(field *ast.FieldDecl, model *ast.ModelDecl, enums map[string]bool, update bool) bool {
	// The update route always consumes "id" as its key argument, even when
	// the database primary key has a different name.
	return field.Type != nil && !skipHandlerField(field, enums, model.Directives) &&
		(!update || (field.Name != "id" && field.Name != primaryKeyFieldName(model) && !hasDirective(field.Directives, "immutable")))
}

func optionalMutationField(field *ast.FieldDecl, update bool) bool {
	return update || field.Default != nil || field.Type.Nullable
}

func mutationInputFields(model *ast.ModelDecl, enums map[string]bool, update bool) []mutationInputField {
	var fields []mutationInputField
	for _, field := range model.Fields {
		if !isCRUDInputField(field, model, enums, update) {
			continue
		}
		fields = append(fields, mutationInputField{field, optionalMutationField(field, update)})
	}
	return fields
}

// Keep values in separate locals: taking the address of a nullable scalar must
// not force every input value into one heap-allocated staging struct.
func generateMutationInputRead(b *strings.Builder, input mutationInputField, indent string, enums map[string]bool, update bool, model string) {
	field := input.field
	typ := field.Type
	if typ != nil && typ.Nullable {
		base := *typ
		base.Nullable = false
		typ = &base
	}
	goType, key := resolveGoType(typ), strconv.Quote(field.Name)
	writeStringParts(b, indent, "var ", field.Name, "Val ", goType, "\n")
	condition := ""
	if input.optional {
		condition = field.Name + "Present"
		writeStringParts(b, indent, condition, " := req.HasParam(", key, ")\n")
	}
	if field.Type != nil && field.Type.Nullable {
		prefix := ""
		if input.optional {
			prefix = condition + " && "
		}
		writeStringParts(b, indent, field.Name, "Null := ", prefix, "req.ParamIsNull(", key, ")\n")
		condition = prefix + "!" + field.Name + "Null"
	}
	if condition == "" {
		writeStringParts(b, indent, "{\n")
	} else {
		writeStringParts(b, indent, "if ", condition, " {\n")
	}
	inner, name := indent+"\t", field.Name+"Val"
	if typ != nil && enums[typ.Name] {
		writeEnumParamValue(b, field.Name, name, typ, false, inner)
	} else {
		writeMutationValueRead(b, field.Name, key, goType, inner, update)
	}
	// Unchanged values can be rejected before lookups and other fields' hooks.
	// Encryption owns the whole preparation chain, including validation.
	if validatesWrite(field) && !hasDirective(field.Directives, "beforeSave") && !encryptedField(field) {
		writeScalarCheck(b, model, field, name, inner, "return err")
	}
	writeStringParts(b, indent, "}\n")
}

func writeMutationValueRead(b *strings.Builder, field, key, goType, indent string, update bool) {
	// Updates already declared err when reading the required ID.
	if update {
		writeStringParts(b, indent, field, "Val, err = req.Param")
	} else {
		writeStringParts(b, indent, "_value, err := req.Param")
	}
	writeStringParts(b, paramMethod(goType), "(", key, ")\n", indent,
		"if err != nil { return fmt.Errorf(\"param ", field, ": %w\", err) }\n")
	if !update {
		writeStringParts(b, indent, field, "Val = _value\n")
	}
}

// Applying fields never reads the request again; presence and null decisions
// belong to the completed validation phase.
func generateMutationInputApply(b *strings.Builder, input mutationInputField, setter, indent string, modelNames ...string) {
	field, outer := input.field, indent
	if (preparedMutationField(field) || validatesWrite(field)) && !encryptedField(field) && strings.HasPrefix(setter, "Set") {
		setter = "setPrepared" + strings.TrimPrefix(setter, "Set")
	}
	if input.optional {
		fmt.Fprintf(b, "%sif %sPresent {\n", indent, field.Name)
		indent += "\t"
	}
	nullable := field.Type != nil && field.Type.Nullable
	if nullable {
		fmt.Fprintf(b, "%sif %sNull {\n%s\tbuilder.%s(nil)\n%s} else {\n", indent, field.Name, indent, setter, indent)
		indent += "\t"
	}
	name := field.Name + "Val"
	if !encryptedField(field) {
		validateResult := validatesWrite(field) && hasDirective(field.Directives, "beforeSave")
		fallible := fallibleSave(field)
		if (fallible || validateResult) && len(modelNames) == 0 {
			panic(&InternalCompilerError{Detail: "missing save model name"})
		}
		if fallible {
			fmt.Fprintf(b, "%[1]sif _prepared, err := %[2]s(%[3]s); err != nil {\n%[1]s\treturn err\n%[1]s} else {\n%[1]s\t%[3]s = _prepared\n%[1]s}\n",
				indent, saveBodyName(modelNames[0], field), name)
		} else {
			generateBeforeSave(b, field, name, indent)
		}
		if validateResult {
			writeScalarCheck(b, modelNames[0], field, name, indent, "return err")
		}
		generateMutationHash(b, field, name, indent)
	}
	arg := name
	if nullable && !field.Type.IsList {
		// Only a present, non-null value needs an escaping setter argument.
		fmt.Fprintf(b, "%s_value := %s\n", indent, name)
		arg = "&_value"
	}
	fmt.Fprintf(b, "%sbuilder.%s(%s)\n", indent, setter, arg)
	if nullable {
		indent = indent[:len(indent)-1]
		fmt.Fprintf(b, "%s}\n", indent)
	}
	if input.optional {
		fmt.Fprintf(b, "%s}\n", outer)
	}
}

func generateMutationHash(b *strings.Builder, field *ast.FieldDecl, value, indent string) {
	if !hasDirective(field.Directives, "hash") {
		return
	}
	fmt.Fprintf(b, "%s{\n%s\t_hashed, err := luxocrypto.HashPassword(%s)\n", indent, indent, value)
	fmt.Fprintf(b, "%s\tif err != nil { return fmt.Errorf(\"hash %s: %%w\", err) }\n", indent, field.Name)
	fmt.Fprintf(b, "%s\t%s = _hashed\n%s}\n", indent, value, indent)
}

// Save preparation owns nullable scalar storage before applying field transforms.
func generateSavePreparation(b *strings.Builder, model string, field *ast.FieldDecl) {
	if validatesWrite(field) {
		generateCheckedSave(b, model, field)
		return
	}
	if field.Type == nil || !hasDirective(field.Directives, "beforeSave") {
		return
	}
	if fallibleSave(field) {
		generateFallibleSavePreparation(b, model, field)
		return
	}
	typ := resolveGoType(field.Type)
	fmt.Fprintf(b, "func %s(value %s) %s {\n", savePreparationName(model, field.Name), typ, typ)
	value := "value"
	if field.Type.Nullable && !field.Type.IsList {
		b.WriteString("\tif value == nil { return nil }\n\tprepared := *value\n")
		value = "prepared"
	}
	generateBeforeSave(b, field, value, "\t")
	if value == "prepared" {
		value = "&prepared"
	}
	fmt.Fprintf(b, "\treturn %s\n}\n\n", value)
}

func savePreparationName(model, field string) string {
	return fmt.Sprintf("prepareSave%d%s%s", len(model), model, str.Capitalize(field))
}

// Compiled mutations apply conversion before hashing or encryption and preserve nullable storage.
func (c *compiler) compileMutationValue(model *ast.ModelDecl, field *ast.FieldDecl, argument *ast.NamedArg) (string, bool) {
	if field == nil || !(hasDirective(field.Directives, "beforeSave") || validatesWrite(field)) {
		if field != nil && field.Type != nil && (field.Type.IsList || field.Type.Nullable && (hasDirective(field.Directives, "hash") || encryptedField(field))) {
			return c.compileAssignedValue(argument.Value, field.Type), false
		}
		return c.compileExpr(argument.Value), false
	}
	value := c.compileAssignedValue(argument.Value, field.Type)
	c.resultTmp++
	name := fmt.Sprintf("_saveValue%d", c.resultTmp)
	if checksScalarInPlace(field) {
		c.write("var %s %s = %s", name, resolveGoType(field.Type), value)
		c.write("if err := %s(%s); err != nil {", validationName(model.Name, field), name)
		c.writeErrorReturn("\t", "err")
		c.write("}")
	} else if checkedSave(field) {
		c.write("%s, err := %s(%s)", name, savePreparationName(model.Name, field.Name), value)
		c.writeErrorGuard()
	} else {
		c.write("%s := %s(%s)", name, savePreparationName(model.Name, field.Name), value)
	}
	return name, true
}

// Slot zero means absent; all stored indices are one-based.
func generateMutationSlots(b *strings.Builder, fields []*ast.FieldDecl, fallible bool) {
	for _, field := range fields {
		writeStringParts(b, "\t_setSlot", str.Capitalize(field.Name), " int\n")
	}
	b.WriteString(saveErrorField(fallible))
}

func mutationSetterFields(fields []*ast.FieldDecl, primaryKey *ast.FieldDecl, update bool, modelDirectives ...[]*ast.Directive) []*ast.FieldDecl {
	result := make([]*ast.FieldDecl, 0, len(fields))
	for _, field := range fields {
		if field.Computed != nil || hasDirective(field.Directives, "internal") || isAutoManaged(field, modelDirectives...) {
			continue
		}
		if update && ((primaryKey != nil && field.Name == primaryKey.Name) || hasDirective(field.Directives, "immutable")) {
			continue
		}
		result = append(result, field)
	}
	return result
}

func (g *GeneratorContext) generateMutationSetter(b *strings.Builder, model, kind string, field *ast.FieldDecl, fallible, private bool) {
	builder := model + kind + "Builder"
	name, typ := str.Capitalize(field.Name), resolveGoType(field.Type)
	writeStringParts(b, "func (b *", builder, ") Set", name, "(v ", typ, ") *", builder, " {\n")
	if fallible {
		b.WriteString("\tif b._prepareErr != nil { return b }\n")
	}
	if preparedMutationField(field) || validatesWrite(field) {
		writeSetterPreparation(b, model, field)
		writeStringParts(b, "\treturn b.setPrepared", name, "(v)\n}\n\n")
		writeStringParts(b, "func (b *", builder, ") setPrepared", name, "(v ", typ, ") *", builder, " {\n")
	}
	if kind == "Create" {
		writeStringParts(b, "\tpg.SetCreateSlot(&b.", mutationBase("Create", private), ", &b._setSlot")
	} else if kind == "QueryUpdate" {
		b.WriteString("\tpg.SetUpdateSlot(&b.sets, &b._setSlot")
	} else {
		writeStringParts(b, "\tpg.SetUpdateSlot(&b.", mutationSets(private), ", &b._setSlot")
	}
	writeStringParts(b, name, ", ")
	writeGoString(b, g.sqlColumn(field.Name))
	b.WriteString(", v)\n\treturn b\n}\n\n")
}

func generateCreateManyAdd(b *strings.Builder, model string, fields []*ast.FieldDecl) {
	fmt.Fprintf(b, "// Add prepares and stores one input without changing the caller's scalar values.\nfunc (b *%sCreateManyBuilder) Add(input %sCreateInput) *%sCreateManyBuilder {\n", model, model, model)
	if hasFallibleSave(fields) {
		b.WriteString("\tif b._prepareErr != nil { return b }\n")
	}
	for _, field := range fields {
		if checksScalarInPlace(field) {
			writeScalarCheck(b, model, field, "input."+str.Capitalize(field.Name), "\t", "b._prepareErr = err; return b")
		} else if checkedSave(field) {
			name := str.Capitalize(field.Name)
			fmt.Fprintf(b, "\t{ prepared, err := %s(input.%s); if err != nil { b._prepareErr = err; return b }; input.%s = prepared }\n", savePreparationName(model, field.Name), name, name)
		} else if hasDirective(field.Directives, "beforeSave") {
			name := str.Capitalize(field.Name)
			fmt.Fprintf(b, "\tinput.%s = %s(input.%s)\n", name, savePreparationName(model, field.Name), name)
		}
		if hasDirective(field.Directives, "hash") {
			name := str.Capitalize(field.Name)
			fmt.Fprintf(b, "\t{ hashed, err := %s(input.%s); if err != nil { b._prepareErr = err; return b }; input.%s = hashed }\n", hashPreparationName(model, field), name, name)
		}
		if encryptedField(field) {
			writePrepareEncryption(b, model, field, "input."+str.Capitalize(field.Name), "\t", "b._prepareErr = err; return b")
		}
	}
	b.WriteString("\tb.rows = append(b.rows, input)\n\treturn b\n}\n\n")
}

// Unique temporaries keep repeated writes valid in the same generated Go scope.
func (c *compiler) compileProtectedValue(model *ast.ModelDecl, field *ast.FieldDecl, value string) string {
	c.resultTmp++
	var name string
	if encryptedField(field) {
		name = fmt.Sprintf("_sealed%d", c.resultTmp)
		c.write("%s, err := %s(%s)", name, sealFieldName(model.Name, field), value)
	} else {
		name = fmt.Sprintf("hashed%s%d", str.Capitalize(field.Name), c.resultTmp)
		if field.Type != nil && field.Type.Nullable {
			c.write("%s, err := %s(%s)", name, hashPreparationName(model.Name, field), value)
		} else {
			c.write("%s, err := luxocrypto.HashPassword(%s)", name, value)
		}
	}
	c.writeErrorGuard()
	return name
}

type compiledMutation struct {
	field     *ast.FieldDecl
	value     string
	prepared  bool // The setter must not apply the hook or storage conversion again.
	protected bool // A hash or ciphertext already owns its storage.
}

// Retain ordinary values before later arguments can modify their source storage.
func (c *compiler) compileMutationArgument(model *ast.ModelDecl, argument *ast.NamedArg, capture bool) compiledMutation {
	field := modelField(model, argument.Name)
	value, prepared := c.compileMutationValue(model, field, argument)
	if isHashField(field) || (field != nil && encryptedField(field)) {
		return compiledMutation{field: field, value: c.compileProtectedValue(model, field, value), prepared: true, protected: true}
	}
	if capture && !prepared {
		typ := c.goTypeForExpr(argument.Value)
		if field != nil && field.Type != nil {
			declared := *field.Type
			declared.Nullable = argument.Value.IsNullable()
			typ = resolveGoType(&declared)
		}
		value = c.captureExpressionValue(argument.Value, value, typ)
	}
	return compiledMutation{field: field, value: value, prepared: prepared}
}

func (c *compiler) captureMutationStorage(value string, typ *ast.TypeRef) string {
	c.resultTmp++
	captured := "_awaitSetter" + strconv.Itoa(c.resultTmp)
	c.write("var %s %s = %s", captured, resolveGoType(typ), value)
	writeSaveClone(c.b, captured, captured, typ, c.indent)
	return captured
}

func preparedMutationField(field *ast.FieldDecl) bool {
	return hasDirective(field.Directives, "beforeSave") || hasDirective(field.Directives, "hash") || encryptedField(field)
}

func writeSetterPreparation(b *strings.Builder, model string, field *ast.FieldDecl) {
	writeMutationPreparation(b, model, field, "v", "\t", "b._prepareErr = err; return b")
}

// Reuse static preparation steps while preserving each caller's error boundary.
func writeMutationPreparation(b *strings.Builder, model string, field *ast.FieldDecl, value, indent, onError string) {
	if checksScalarInPlace(field) {
		writeScalarCheck(b, model, field, value, indent, onError)
	} else if checkedSave(field) {
		fmt.Fprintf(b, "%sprepared, err := %s(%s)\n%sif err != nil { %s }\n%s%s = prepared\n", indent, savePreparationName(model, field.Name), value, indent, onError, indent, value)
	} else if hasDirective(field.Directives, "beforeSave") {
		fmt.Fprintf(b, "%s%s = %s(%s)\n", indent, value, savePreparationName(model, field.Name), value)
	}
	if hasDirective(field.Directives, "hash") {
		fmt.Fprintf(b, "%shashed, err := %s(%s)\n%sif err != nil { %s }\n%s%s = hashed\n", indent, hashPreparationName(model, field), value, indent, onError, indent, value)
	}
	if encryptedField(field) {
		writePrepareEncryption(b, model, field, value, indent, onError)
	}
}
