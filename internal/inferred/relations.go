package inferred

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/ast"
)

// ColumnKeyDirectives keeps the database key and generated operations in sync.
// Only @serial implies a primary key. An @auto value can be a non-key column.
func ColumnKeyDirectives(directives []*ast.Directive) (primary, serial, automatic bool) {
	for _, directive := range directives {
		switch directive.Name {
		case "id":
			primary = true
		case "serial":
			return true, true, true
		case "auto":
			automatic = true
		}
	}
	return primary, false, automatic
}

// DeclaredPrimaryKeyField finds the explicit row key after inheritance.
// A conventional "id" field does not guarantee uniqueness for writes.
func DeclaredPrimaryKeyField(fields []*ast.FieldDecl) *ast.FieldDecl {
	var key *ast.FieldDecl
	for _, field := range fields {
		if field.Type == nil || field.Type.IsList {
			continue
		}
		if primaryKey, _, _ := ColumnKeyDirectives(field.Directives); primaryKey {
			if key != nil {
				return nil
			}
			key = field
		}
	}
	return key
}

// PrimaryKeyField reads effective fields after inheritance expansion.
func PrimaryKeyField(model *ast.ModelDecl) *ast.FieldDecl {
	if model == nil {
		return nil
	}
	for _, field := range model.Fields {
		if field.Type == nil {
			continue
		}
		if primary, _, _ := ColumnKeyDirectives(field.Directives); primary {
			return field
		}
	}
	for _, field := range model.Fields {
		if field.Name == "id" && field.Type != nil {
			return field
		}
	}
	return nil
}

// PrimaryKeyName retains the conventional name for incomplete internal stubs.
func PrimaryKeyName(model *ast.ModelDecl) string {
	if field := PrimaryKeyField(model); field != nil {
		return field.Name
	}
	return "id"
}

// ForeignKeyName is shared by local and federation relation inference.
func ForeignKeyName(modelName, primaryKey string) string {
	if modelName == "" && primaryKey == "" {
		return ""
	}
	var name strings.Builder
	name.Grow(len(modelName) + len(primaryKey) + 2)
	if modelName != "" {
		first, size := utf8.DecodeRuneInString(modelName)
		name.WriteRune(unicode.ToLower(first))
		name.WriteString(modelName[size:])
	}
	if primaryKey != "" {
		first, size := utf8.DecodeRuneInString(primaryKey)
		name.WriteRune(unicode.ToUpper(first))
		name.WriteString(primaryKey[size:])
	}
	return name.String()
}

// ImplicitRelationKeys prefers a declared local FK for a single relation.
// Otherwise the target stores the owner's effective primary key.
func ImplicitRelationKeys(model *ast.ModelDecl, field *ast.FieldDecl, targetPrimaryKey string) (local, remote string, belongsTo bool) {
	if model == nil || field == nil || field.Type == nil {
		return "", "", false
	}
	if !field.Type.IsList {
		candidate := ForeignKeyName(field.Type.Name, targetPrimaryKey)
		for _, localField := range model.Fields {
			if localField.Name == candidate {
				return candidate, targetPrimaryKey, true
			}
		}
	}
	local = PrimaryKeyName(model)
	return local, ForeignKeyName(model.Name, local), false
}

// ConflictingProjectionKey finds an @by that would be silently ignored.
// Only the owning declaration may establish a mapping. Projections can
// omit it or repeat the same explicit pair.
func ConflictingProjectionKey(owner, projection *ast.FieldDecl) *ast.Directive {
	for _, directive := range projection.Directives {
		if directive.Name != "by" {
			continue
		}
		local, remote := directive.ByFields()
		for _, original := range owner.Directives {
			from, to := original.ByFields()
			if local != nil && from != nil && local.Name == from.Name && remote.Name == to.Name {
				return nil
			}
		}
		return directive
	}
	return nil
}

// RelationKeyType reports the scalar domain supported for relation keys.
func RelationKeyType(name string) bool {
	return name == "Int" || name == "String" || name == "UUID"
}

// BlocksViaHop keeps projections from skipping a visibility check or chaining
// another projection. A direct @by mapping preserves access to the relation.
func BlocksViaHop(directive string) bool {
	switch directive {
	case "via", "internal", "hidden", "visible":
		return true
	}
	return false
}
