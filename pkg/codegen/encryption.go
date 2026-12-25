package codegen

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

func hasEncryptedFields(fields []*ast.FieldDecl) bool {
	for _, field := range fields {
		if encryptedField(field) {
			return true
		}
	}
	return false
}

func modulesUseFieldEncryption(modules []moduleInfo) bool {
	for _, m := range modules {
		if m.hasFieldEncryption {
			return true
		}
	}
	return false
}

func writeEncryptionImport(b *bytes.Buffer, encrypted bool) {
	if encrypted {
		b.WriteString("\tluxocrypto \"github.com/light-speak/luxo/pkg/lux/crypto\"\n")
	}
}

func writeEncryptionPreflight(b *bytes.Buffer, encrypted bool) {
	if encrypted {
		b.WriteString("\tentrypoint.ExitOnError(\"fatal: field encryption:\", luxocrypto.CheckFieldEncryption())\n")
	}
}

// FieldBinding uses the same physical identity as the offline migration.
// Wire IDs and Go identifiers can change without changing the database.
func fieldBinding(model, field string) string {
	return modelTableName(model) + "." + str.ToSnakeCase(field)
}

func encryptedField(field *ast.FieldDecl) bool {
	return hasDirective(field.Directives, "encrypt")
}

func sealFieldName(model string, field *ast.FieldDecl) string {
	return "seal" + savePreparationName(model, field.Name)
}

func generateSealPreparation(b *strings.Builder, model string, field *ast.FieldDecl) {
	if !encryptedField(field) {
		return
	}
	typ := resolveGoType(field.Type)
	fmt.Fprintf(b, "func %s(value %s) (%s,error) {\n", sealFieldName(model, field), typ, typ)
	binding := fieldBinding(model, field.Name)
	if field.Type.Nullable {
		b.WriteString("if value == nil {return nil,nil}\n")
		fmt.Fprintf(b, "sealed,err:=luxocrypto.SealField(%q,*value)\n", binding)
		b.WriteString("if err!=nil{return nil,err}\nreturn &sealed,nil\n")
	} else {
		fmt.Fprintf(b, "return luxocrypto.SealField(%q,value)\n", binding)
	}
	b.WriteString("}\n\n")
}

// Open only selected columns, before instance dirty tracking captures originals.
func writeOpenField(b *strings.Builder, model, receiver string, f *ast.FieldDecl) {
	name := str.Capitalize(f.Name)
	value := receiver + "." + name
	fmt.Fprintf(b, "\tif _check%s", name)
	if f.Type.Nullable {
		fmt.Fprintf(b, " && %s != nil", value)
		value = "*" + value
	}
	fmt.Fprintf(b, " {\n\tplain,err:=luxocrypto.OpenField(%q,%s)\n", fieldBinding(model, f.Name), value)
	fmt.Fprintf(b, "\tif err!=nil{return nil,err}\n\t%s=plain\n\t}\n", value)
}

func writePrepareEncryption(b *strings.Builder, model string, field *ast.FieldDecl, value, indent, onError string) {
	fmt.Fprintf(b, "%s{ sealed,err:=%s(%s); if err!=nil { %s }; %s=sealed }\n", indent, sealFieldName(model, field), value, onError, value)
}

// Keep raw driver state private for protected models. Otherwise Go's
// promoted Set method could insert plaintext without a typed setter.
func mutationBase(kind string, encrypted bool) string {
	if encrypted {
		return "storage"
	}
	if kind == "Create" {
		return "CreateBase"
	}
	return "UpdateBase"
}

func mutationBaseDecl(encrypted bool) string {
	if encrypted {
		return "storage "
	}
	return ""
}

func mutationSets(encrypted bool) string {
	if encrypted {
		return "storage.Sets"
	}
	return "Sets"
}

func filesUseFieldEncryption(files []*ast.File) bool {
	for _, file := range files {
		for _, m := range file.Models {
			if hasEncryptedFields(m.Fields) {
				return true
			}
		}
	}
	return false
}

// A protected write can return a corrupt prior field or trigger result.
// Only commit after the generated scanner verifies every returned value.
func writeReturningExec(b *strings.Builder, receiver string, withConditions, encrypted bool) {
	method := "Exec"
	args := "(ctx)"
	if withConditions {
		method = "ExecWhere"
		args = "(ctx, conditions...)"
	}
	if encrypted {
		writeMutationKeyCheck(b)
		method = "ExecChecked"
	}
	writeStringParts(b, "\treturn ", receiver, ".", method, args, "\n")
}

func writeMutationKeyCheck(b *strings.Builder) {
	b.WriteString("\tif err := luxocrypto.CheckFieldEncryption(); err != nil { return nil, err }\n")
}
