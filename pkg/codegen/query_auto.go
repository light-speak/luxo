package codegen

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

func automaticValueName(field *ast.FieldDecl) string {
	return "_auto" + str.Capitalize(field.Name)
}

func isAutomaticUUID(field *ast.FieldDecl) bool {
	return field.Type != nil && field.Type.Name == "UUID" && hasDirective(field.Directives, "auto")
}

func automaticValueReference(field *ast.FieldDecl, expression string) string {
	if expression == "" || preparedMutationField(field) {
		return automaticValueName(field)
	}
	if isAutomaticUUID(field) {
		return automaticValueName(field) + "Raw"
	}
	return expression
}

// Automatic values and internal defaults share typed preparation with explicit setters.
// A nested scope keeps the shared preparation temporaries local to each field.
func writeAutomaticValue(b *strings.Builder, model string, field *ast.FieldDecl, expression, indent, onError string, enums map[string]bool) string {
	if expression == "" {
		value := automaticValueName(field)
		fmt.Fprintf(b, "%svar %s %s\n%s{\n", indent, value, resolveGoType(field.Type), indent)
		writeObjectDefaultAssignment(b, field, value, indent+"\t", enums)
		writeMutationPreparation(b, model, field, value, indent+"\t", onError)
		fmt.Fprintf(b, "%s}\n", indent)
		return value
	}
	if isAutomaticUUID(field) {
		raw := automaticValueName(field) + "Raw"
		fmt.Fprintf(b, "%s%s, err := %s\n%sif err != nil { %s }\n", indent, raw, expression, indent, onError)
		expression = raw
	}
	if !preparedMutationField(field) {
		return expression
	}
	value := automaticValueName(field)
	if field.Type.Nullable && !field.Type.IsList {
		fmt.Fprintf(b, "%s%sStorage := %s\n%s%s := &%sStorage\n", indent, value, expression, indent, value, value)
	} else {
		fmt.Fprintf(b, "%s%s := %s\n", indent, value, expression)
	}
	fmt.Fprintf(b, "%s{\n", indent)
	writeMutationPreparation(b, model, field, value, indent+"\t", onError)
	fmt.Fprintf(b, "%s}\n", indent)
	return value
}

func automaticUpdateField(fields []*ast.FieldDecl, directives ...[]*ast.Directive) *ast.FieldDecl {
	for _, field := range fields {
		if isAutoOnUpdate(field, directives...) {
			return field
		}
	}
	return nil
}

func (g *GeneratorContext) writeAutomaticSet(b *strings.Builder, model string, field *ast.FieldDecl, expression, receiver, indent, onError string) {
	value := writeAutomaticValue(b, model, field, expression, indent, onError, nil)
	fmt.Fprintf(b, "%s%s.Set(%q, %s)\n", indent, receiver, g.sqlColumn(field.Name), value)
}

// Both DSL writes and the public query builder enter this method exactly once.
func (g *GeneratorContext) generatePreparedQueryUpdate(b *strings.Builder, model, terminalSuffix, keyArgument string, fields []*ast.FieldDecl, directives ...[]*ast.Directive) {
	writeQueryFacadeParts(b, "func (q *", model, "Query) updatePrepared(ctx context.Context, sets ...lux.SetField) (int64,error) {\n")
	if hasEncryptedFields(fields) {
		b.WriteString("\tif err:=luxocrypto.CheckFieldEncryption();err!=nil{return 0,err}\n")
	}
	if field := automaticUpdateField(fields, directives...); field != nil {
		value := writeAutomaticValue(b, model, field, "time.Now()", "\t", "return 0, err", nil)
		fmt.Fprintf(b, "\tsets = append(sets, lux.SetField{Col: %q, Val: %s})\n", g.sqlColumn(field.Name), value)
	}
	writeQueryFacadeParts(b, "\treturn (*pg.Query[", model, "])(q).Update", terminalSuffix, "(ctx", keyArgument, ",sets...)\n}\n")
}
