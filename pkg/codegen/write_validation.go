package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

// The stored business value is the result of @beforeSave, before any storage
// encoding. Keep this separate from preparedMutationField: validation alone
// does not change the DDL default or the wire contract.
func validatesWrite(f *ast.FieldDecl) bool {
	if f.Type == nil || f.Type.IsList || f.Computed != nil {
		return false
	}
	for _, d := range f.Directives {
		switch d.Name {
		case "email", "notBlank", "minLength", "maxLength", "pattern", "range":
			return true
		}
	}
	return false
}

func privateMutationStorage(fields []*ast.FieldDecl) bool {
	return hasEncryptedFields(fields) || hasWriteChecks(fields)
}

func hasWriteChecks(fields []*ast.FieldDecl) bool {
	for _, field := range fields {
		if validatesWrite(field) {
			return true
		}
	}
	return false
}

func checkedSave(field *ast.FieldDecl) bool {
	return validatesWrite(field) || fallibleSave(field)
}

// A scalar without a transform needs no temporary or preparation wrapper.
// Nullable setters must still capture an independent copy of the pointee.
func checksScalarInPlace(field *ast.FieldDecl) bool {
	return validatesWrite(field) && !field.Type.Nullable && !hasDirective(field.Directives, "beforeSave")
}

func validationName(model string, field *ast.FieldDecl) string {
	return fmt.Sprintf("_validate%d%s%s", len(model), model, str.Capitalize(field.Name))
}

func writeScalarCheck(b *strings.Builder, model string, field *ast.FieldDecl, value, indent, onError string) {
	writeStringParts(b, indent, "if err := ", validationName(model, field), "(", value, "); err != nil { ", onError, " }\n")
}

// The analyzer has already checked the pattern using Go's regexp syntax.
// Use the field's qualified name and the directive ordinal for repeated rules.
func writeCompiledPatterns(b *strings.Builder, name string, field *ast.FieldDecl) string {
	var checks strings.Builder
	for i, d := range field.Directives {
		if d.Name != "pattern" {
			continue
		}
		id := fmt.Sprintf("_pattern%d%s", i, name)
		fmt.Fprintf(b, "var %s = regexp.MustCompile(%q)\n", id, d.Args[0].Value.(*ast.Literal).Value)
		writeValidationCheckParts(&checks, "\t", field.Name, "invalid format", "!", id, ".MatchString(value)")
	}
	return checks.String()
}

// All write paths use this static, non-null validator. Keep a private scalar
// copy for nullable setters so a caller cannot mutate a checked argument.
func generateCheckedSave(b *strings.Builder, model string, field *ast.FieldDecl) {
	scalar := *field.Type
	scalar.Nullable = false
	name := validationName(model, field)
	patterns := writeCompiledPatterns(b, name, field)
	fmt.Fprintf(b, "func %s(value %s) error {\n", name, resolveGoType(&scalar))
	generateFieldValidation(b, field, "value", "\t")
	b.WriteString(patterns)
	b.WriteString("\treturn nil\n}\n\n")
	if checksScalarInPlace(field) {
		return
	}
	typ := resolveGoType(field.Type)
	fmt.Fprintf(b, "func %s(value %s) (%s, error) {\n", savePreparationName(model, field.Name), typ, typ)
	value := "value"
	if field.Type.Nullable {
		b.WriteString("\tif value == nil { return nil, nil }\n\tprepared := *value\n")
		value = "prepared"
	}
	if fallibleSave(field) {
		fmt.Fprintf(b, "\t%s, err := %s(%s)\n\tif err != nil { return value, err }\n", value, saveBodyName(model, field), value)
	} else {
		generateBeforeSave(b, field, value, "\t")
	}
	result := value
	if field.Type.Nullable {
		result = "&" + value
	}
	fmt.Fprintf(b, "\treturn %s, %s(%s)\n}\n\n", result, name, value)
}
