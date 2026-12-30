package inferred

import "github.com/light-speak/luxo/pkg/ast"

// ScalarColumnType reports the types handled by generated CRUD parameters.
// Declared enums are handled separately from built-in scalar columns.
func ScalarColumnType(name string) bool {
	switch name {
	case "Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes", "JSON":
		return true
	default:
		return false
	}
}

// AutoManagedColumn identifies values supplied by the database or service.
func AutoManagedColumn(field *ast.FieldDecl, modelDirectives []*ast.Directive) bool {
	for _, d := range field.Directives {
		switch d.Name {
		case "auto", "serial":
			return true
		}
	}
	return field.Type != nil && field.Type.Name == "DateTime" &&
		(field.Name == "createdAt" || field.Name == "updatedAt") && !hasDirective(modelDirectives, "noTime")
}

// SkipCRUDField excludes fields that generated write handlers never read.
func SkipCRUDField(field *ast.FieldDecl, modelDirectives []*ast.Directive, enum bool) bool {
	return AutoManagedColumn(field, modelDirectives) || hasDirective(field.Directives, "internal") ||
		field.Computed != nil || (field.Type != nil && !ScalarColumnType(field.Type.Name) && !enum)
}

// CRUDInputField applies the same field policy to registration and decoding.
func CRUDInputField(field *ast.FieldDecl, model *ast.ModelDecl, enum, update bool) bool {
	// The row identifier always uses the separate "id" parameter on update.
	if field.Type == nil || SkipCRUDField(field, model.Directives, enum) {
		return false
	}
	if !update {
		return true
	}
	primary, _, _ := ColumnKeyDirectives(field.Directives)
	return field.Name != "id" && !primary && !hasDirective(field.Directives, "immutable")
}

// OptionalCRUDInput applies to the generated signature, before any explicit redeclaration.
func OptionalCRUDInput(field *ast.FieldDecl, update bool) bool {
	return update || field.Default != nil || field.Type.Nullable
}
