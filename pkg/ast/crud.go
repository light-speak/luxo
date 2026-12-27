package ast

import (
	"slices"
	"strings"
)

var allCRUDOperations = [...]string{"get", "list", "create", "update", "delete", "deleteMany"}

// IsCRUDOperation reports whether the generator has a handler for this name.
func IsCRUDOperation(name string) bool {
	return containsCRUDOperation(allCRUDOperations[:], name)
}

// CRUDAPIName is shared by stable-ID assignment and route generation.
func CRUDAPIName(modelName, operation string) string {
	prefix, name, suffix := crudAPINameParts(modelName, operation)
	return prefix + name + suffix
}

func crudAPINameParts(modelName, operation string) (prefix, name, suffix string) {
	switch operation {
	case "list":
		name, suffix = pluralModelNameParts(modelName)
		return "list", name, suffix
	case "deleteMany":
		name, suffix = pluralModelNameParts(modelName)
		return "delete", name, suffix
	default:
		return operation, modelName, ""
	}
}

// PluralModelName preserves the DSL's simple, deterministic plural naming rules.
func PluralModelName(name string) string {
	stem, suffix := pluralModelNameParts(name)
	return stem + suffix
}

func pluralModelNameParts(name string) (string, string) {
	if strings.HasSuffix(name, "s") || strings.HasSuffix(name, "x") || strings.HasSuffix(name, "z") {
		return name, "es"
	}
	if strings.HasSuffix(name, "y") && len(name) >= 2 {
		// Only consonant+y → ies (e.g. History→Histories)
		// Vowel+y → just add s (e.g. Gateway→Gateways, Key→Keys)
		prev := name[len(name)-2]
		if prev != 'a' && prev != 'e' && prev != 'i' && prev != 'o' && prev != 'u' &&
			prev != 'A' && prev != 'E' && prev != 'I' && prev != 'O' && prev != 'U' {
			return name[:len(name)-1], "ies"
		}
	}
	return name, "s"
}

// CRUDOperations returns the operations enabled by a model's @crud directive.
func (m *ModelDecl) CRUDOperations() []string {
	return m.appendCRUDOperations(nil)
}

func (m *ModelDecl) appendCRUDOperations(operations []string) []string {
	if m == nil {
		return operations
	}
	for _, directive := range m.Directives {
		if directive.Name != "crud" {
			continue
		}
		for _, arg := range directive.Args {
			switch arg.Name {
			case "only":
				return appendCRUDOperationList(operations, arg.Value)
			case "except":
				var excluded [len(allCRUDOperations)]string
				list := appendCRUDOperationList(excluded[:0], arg.Value)
				operations = slices.Grow(operations, len(allCRUDOperations))
				for _, op := range allCRUDOperations {
					if !containsCRUDOperation(list, op) {
						operations = append(operations, op)
					}
				}
				return operations
			}
		}
		return append(operations, allCRUDOperations[:]...)
	}
	return operations
}

// CRUDOperationForAPI finds an enabled operation without allocating its route
// name or an operation list for a valid model declaration.
func (m *ModelDecl) CRUDOperationForAPI(apiName string) string {
	var operations [len(allCRUDOperations)]string
	for _, op := range m.appendCRUDOperations(operations[:0]) {
		prefix, name, suffix := crudAPINameParts(m.Name, op)
		rest, ok := strings.CutPrefix(apiName, prefix)
		if ok {
			rest, ok = strings.CutPrefix(rest, name)
			if ok && rest == suffix {
				return op
			}
		}
	}
	return ""
}

func appendCRUDOperationList(operations []string, expr Expr) []string {
	list, ok := expr.(*ListExpr)
	if !ok {
		return operations
	}
	if operations == nil {
		operations = make([]string, 0, len(list.Items))
	} else {
		operations = slices.Grow(operations, len(list.Items))
	}
	for _, item := range list.Items {
		if ident, ok := item.(*Ident); ok {
			operations = append(operations, ident.Name)
		}
	}
	return operations
}

func containsCRUDOperation(operations []string, target string) bool {
	for _, operation := range operations {
		if operation == target {
			return true
		}
	}
	return false
}
