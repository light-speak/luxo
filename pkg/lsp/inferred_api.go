package lsp

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

// getInferredAPICompletions suggests method names when typing after "api ".
// Generates: getUserByField, listModelsByField, countModelsByField, etc.
// Works mid-word: "api getUser|" filters to completions starting with "getuser".
func (s *Server) getInferredAPICompletions(doc *Document, pos Position, word string) []CompletionItem {
	lines := strings.Split(doc.Content, "\n")
	if pos.Line >= len(lines) {
		return nil
	}
	line := strings.TrimSpace(lines[pos.Line])

	// Only trigger after "api " at the start of a line
	if !strings.HasPrefix(line, "api ") {
		return nil
	}

	// Collect models from current file and all analyzed files
	var models []*ast.ModelDecl
	if doc.File != nil {
		models = append(models, doc.File.Models...)
	}
	// Also include models from sibling files (cross-module)
	if doc.Result != nil {
		seen := make(map[string]bool, len(models))
		for _, m := range models {
			seen[m.Name] = true
		}
		for _, f := range doc.Result.Files {
			for _, m := range f.Models {
				if !seen[m.Name] {
					seen[m.Name] = true
					models = append(models, m)
				}
			}
		}
	}
	if len(models) == 0 {
		return nil
	}

	// Extract the text typed after "api " — keep original case for PascalCase parsing.
	typed := line[4:] // strip "api "

	enumNames := make(map[string]bool)
	if doc.File != nil {
		for _, e := range doc.File.Enums {
			enumNames[e.Name] = true
		}
	}

	var items []CompletionItem
	for _, m := range models {
		items = append(items, buildModelAPICompletions(m, enumNames, typed)...)
	}
	return items
}

// buildModelAPICompletions generates incremental completion items for a model.
// Analyzes what the user has typed so far and suggests the next logical segment.
// e.g. "getUserBy" → suggests field names; "getUserByEmailOr" → suggests next field.
// collectQueryableFields extracts scalar/enum fields from a model for API completion.
func collectQueryableFields(m *ast.ModelDecl, enumNames map[string]bool) []fieldMeta {
	var fields []fieldMeta
	for _, f := range m.Fields {
		if f.Type == nil || f.Computed != nil {
			continue
		}
		if !isBuiltinType(f.Type.Name) && !enumNames[f.Type.Name] {
			continue
		}
		fm := fieldMeta{name: f.Name, typeName: f.Type.Name, nullable: f.Type.Nullable}
		for _, d := range f.Directives {
			switch d.Name {
			case "filterable":
				fm.filterable = true
			case "sortable":
				fm.sortable = true
			case "search":
				fm.searchable = true
			}
		}
		fields = append(fields, fm)
	}
	// Implicit timestamp fields
	has := func(n string) bool {
		for _, f := range fields {
			if f.name == n {
				return true
			}
		}
		return false
	}
	if !has("createdAt") {
		fields = append(fields, fieldMeta{name: "createdAt", typeName: "DateTime"})
	}
	if !has("updatedAt") {
		fields = append(fields, fieldMeta{name: "updatedAt", typeName: "DateTime"})
	}
	return fields
}

func buildModelAPICompletions(m *ast.ModelDecl, enumNames map[string]bool, prefix string) []CompletionItem {
	name := m.Name
	plural := inferPlural(name)
	fields := collectQueryableFields(m, enumNames)
	typedLower := strings.ToLower(prefix)
	// Base actions without By (e.g., listUsers, countUsers)
	baseActions := []struct{ match, label, detail string }{
		{"list" + strings.ToLower(plural), "list" + plural, "list all " + name + " (paginated)"},
		{"count" + strings.ToLower(plural), "count" + plural, "count all " + name},
		{"delete" + strings.ToLower(name), "delete" + name, "delete " + name + " by id"},
	}

	// By-actions (e.g., getUserByEmail, listUsersByName)
	byActions := []struct{ match, label string }{
		{"get" + strings.ToLower(name) + "by", "get" + name + "By"},
		{"list" + strings.ToLower(plural) + "by", "list" + plural + "By"},
		{"count" + strings.ToLower(plural) + "by", "count" + plural + "By"},
		{"exists" + strings.ToLower(name) + "by", "exists" + name + "By"},
		{"delete" + strings.ToLower(name) + "by", "delete" + name + "By"},
	}

	var items []CompletionItem

	// Suggest base actions (no By)
	for _, ba := range baseActions {
		if !strings.HasPrefix(typedLower, ba.match) && !strings.HasPrefix(ba.match, typedLower) {
			continue
		}
		items = append(items, CompletionItem{
			Label:      ba.label,
			Kind:       3,
			Detail:     ba.detail,
			InsertText: ba.label,
		})
	}

	// Suggest By-actions with field completions
	for _, action := range byActions {
		if !strings.HasPrefix(typedLower, action.match) && !strings.HasPrefix(action.match, typedLower) {
			continue
		}

		if len(typedLower) <= len(action.match) {
			// User is still typing → show field-level options directly
			items = append(items, buildContinuations(action.label, "", fields)...)
			continue
		}

		// User has typed past "By" → suggest field continuations
		afterBy := prefix[len(action.label):]
		items = append(items, buildContinuations(action.label, afterBy, fields)...)
	}

	return items
}

type fieldMeta struct {
	name       string
	typeName   string
	filterable bool // has @filterable
	sortable   bool // has @sortable
	searchable bool // has @search
	nullable   bool // is nullable (T?)
}

// buildContinuations suggests the next segment after the current typed text.
// afterBy is the text after "By" — could be "", "Email", "EmailOr", "EmailOrName", etc.
func buildContinuations(base, afterBy string, fields []fieldMeta) []CompletionItem {
	var items []CompletionItem
	afterLower := strings.ToLower(afterBy)

	// Check if afterBy ends with "And" or "Or" → suggest next field
	endsWithAnd := strings.HasSuffix(afterBy, "And")
	endsWithOr := strings.HasSuffix(afterBy, "Or")

	if afterBy == "" || endsWithAnd || endsWithOr {
		// Suggest field names
		for _, f := range fields {
			label := base + afterBy + capitalize(f.name)
			items = append(items, CompletionItem{
				Label:      label,
				Kind:       3,
				Detail:     f.name + ": " + f.typeName,
				InsertText: label,
			})
		}
		return items
	}

	// Check if afterBy ends with a complete field name → suggest operators + And/Or
	for _, f := range fields {
		capField := capitalize(f.name)
		if !strings.HasSuffix(afterBy, capField) {
			// Check if user is mid-typing a field name
			if strings.HasPrefix(strings.ToLower(capField), afterLower) ||
				(len(afterBy) > 0 && strings.HasPrefix(strings.ToLower(capField), lastSegmentLower(afterBy))) {
				label := base + afterBy[:len(afterBy)-len(lastSegment(afterBy))] + capField
				items = append(items, CompletionItem{
					Label:      label,
					Kind:       3,
					Detail:     f.name + ": " + f.typeName,
					InsertText: label,
				})
			}
			continue
		}

		// Field is complete — suggest operators, And/Or, OrderBy
		items = append(items, suggestAfterField(base, afterBy, f, fields)...)
		break
	}

	return items
}

// lastSegment extracts the last PascalCase segment from a string.
// "EmailOr" → "Or", "EmailOrName" → "Name", "Email" → "Email"
func lastSegment(s string) string {
	for i := len(s) - 1; i > 0; i-- {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return s[i:]
		}
	}
	return s
}

// suggestAfterField generates completions after a complete field name.
func suggestAfterField(base, afterBy string, f fieldMeta, fields []fieldMeta) []CompletionItem {
	var items []CompletionItem
	fieldBase := base + afterBy

	// And/Or + next field
	for _, sep := range []string{"And", "Or"} {
		for _, f2 := range fields {
			if f2.name == f.name {
				continue
			}
			label := fieldBase + sep + capitalize(f2.name)
			items = append(items, CompletionItem{
				Label: label, Kind: 3, Detail: sep + " " + f2.name, InsertText: label,
			})
		}
	}

	// Type-appropriate operators
	for _, op := range getFieldOperators(f) {
		label := fieldBase + op.name
		items = append(items, CompletionItem{
			Label: label, Kind: 3, Detail: op.detail, InsertText: label,
		})
	}

	// OrderBy for list actions
	if strings.HasPrefix(base, "list") {
		for _, f2 := range fields {
			for _, dir := range []string{"Asc", "Desc"} {
				label := fieldBase + "OrderBy" + capitalize(f2.name) + dir
				items = append(items, CompletionItem{
					Label: label, Kind: 3, Detail: "order by " + f2.name + " " + strings.ToLower(dir), InsertText: label,
				})
			}
		}
	}

	return items
}

func lastSegmentLower(s string) string {
	return strings.ToLower(lastSegment(s))
}

type opSuggestion struct {
	name   string
	detail string
}

// getFieldOperators returns type-appropriate operators for a field.
func getFieldOperators(f fieldMeta) []opSuggestion {
	var ops []opSuggestion

	switch f.typeName {
	case "String":
		// String: Like/Containing always available, @search makes them indexed
		ops = append(ops,
			opSuggestion{"Containing", "LIKE %...% (text search)"},
			opSuggestion{"StartingWith", "LIKE ...%"},
			opSuggestion{"EndingWith", "LIKE %..."},
			opSuggestion{"Like", "LIKE pattern"},
			opSuggestion{"IgnoreCase", "ILIKE (case-insensitive)"},
			opSuggestion{"NotContaining", "NOT LIKE"},
			opSuggestion{"In", "IN (...)"},
			opSuggestion{"NotIn", "NOT IN (...)"},
		)
	case "Int", "Float", "Decimal":
		ops = append(ops,
			opSuggestion{"GreaterThan", "> value"},
			opSuggestion{"GreaterThanEqual", ">= value"},
			opSuggestion{"LessThan", "< value"},
			opSuggestion{"LessThanEqual", "<= value"},
			opSuggestion{"Between", "BETWEEN from AND to"},
			opSuggestion{"In", "IN (...)"},
			opSuggestion{"NotIn", "NOT IN (...)"},
			opSuggestion{"Not", "!= value"},
		)
	case "Boolean":
		ops = append(ops,
			opSuggestion{"True", "= true"},
			opSuggestion{"False", "= false"},
		)
	case "DateTime":
		ops = append(ops,
			opSuggestion{"After", "> time"},
			opSuggestion{"Before", "< time"},
			opSuggestion{"Between", "BETWEEN from AND to"},
			opSuggestion{"GreaterThan", "> time"},
			opSuggestion{"LessThan", "< time"},
		)
	default:
		// Enum or other: equality + In
		ops = append(ops,
			opSuggestion{"In", "IN (...)"},
			opSuggestion{"NotIn", "NOT IN (...)"},
			opSuggestion{"Not", "!= value"},
		)
	}

	// Null check for nullable fields
	if f.nullable {
		ops = append(ops,
			opSuggestion{"IsNull", "IS NULL"},
			opSuggestion{"IsNotNull", "IS NOT NULL"},
		)
	}

	return ops
}

// matchesPrefix checks if suggestion matches the typed prefix (case-insensitive).
func matchesPrefix(suggestion, prefix string) bool {
	if prefix == "" {
		return true
	}
	return strings.HasPrefix(strings.ToLower(suggestion), prefix)
}

func inferPlural(name string) string {
	if strings.HasSuffix(name, "y") {
		return name[:len(name)-1] + "ies"
	}
	if strings.HasSuffix(name, "s") || strings.HasSuffix(name, "x") || strings.HasSuffix(name, "z") {
		return name + "es"
	}
	return name + "s"
}

func capitalize(s string) string {
	return str.Capitalize(s)
}

func isBuiltinType(name string) bool {
	switch name {
	case "Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes":
		return true
	}
	return false
}

func fieldTypeStr(m *ast.ModelDecl, name string) string {
	for _, f := range m.Fields {
		if f.Name == name && f.Type != nil {
			return f.Type.Name
		}
	}
	return "String"
}

// resolveInferredAPIHover generates SQL preview for inferred API declarations.
func (s *Server) resolveInferredAPIHover(doc *Document, word string, pos Position) string {
	if doc.File == nil {
		return ""
	}

	// Check if cursor is on an API name (line starts with "api ")
	lines := strings.Split(doc.Content, "\n")
	if pos.Line >= len(lines) {
		return ""
	}
	line := strings.TrimSpace(lines[pos.Line])
	if !strings.HasPrefix(line, "api ") {
		return ""
	}
	// Only for bare API declarations (no params, no return type, no body)
	rest := strings.TrimSpace(line[4:])
	if strings.ContainsAny(rest, "(:{") {
		return ""
	}

	// Extract API name from line
	apiName := strings.TrimSpace(line[4:])
	// Strip params/return type if present
	if idx := strings.IndexAny(apiName, "(:{ "); idx > 0 {
		apiName = apiName[:idx]
	}
	if apiName == "" || apiName != word {
		return ""
	}

	// Collect all models from analyzed files
	modelMap := make(map[string]*ast.ModelDecl)
	if doc.Result != nil {
		for _, f := range doc.Result.Files {
			for _, m := range f.Models {
				modelMap[m.Name] = m
			}
		}
	}
	// Also from current file
	for _, m := range doc.File.Models {
		modelMap[m.Name] = m
	}

	if len(modelMap) == 0 {
		return ""
	}

	// Try to parse as inferred API
	inf := inferred.Parse(apiName, modelMap)
	if inf == nil {
		return ""
	}

	// Build SQL preview
	return buildSQLPreview(inf, modelMap)
}

// buildSQLPreview generates a SQL preview for an inferred API.
func buildSQLPreview(inf *inferred.InferredAPI, models map[string]*ast.ModelDecl) string {
	model := models[inf.ModelName]
	if model == nil {
		return ""
	}

	tableName := str.ToSnakeCase(inf.ModelName) + "s"

	// Check if model has @soft
	soft := false
	for _, d := range model.Directives {
		if d.Name == "soft" {
			soft = true
			break
		}
	}

	var b strings.Builder

	// Header
	b.WriteString("**Inferred API** `")
	b.WriteString(inf.Action)
	b.WriteString("` on `")
	b.WriteString(inf.ModelName)
	b.WriteString("`\n\n")

	// SQL preview
	b.WriteString("```sql\n")

	switch inf.Action {
	case "count":
		b.WriteString("SELECT COUNT(*) FROM ")
		b.WriteString(tableName)
		writeWherePreview(&b, inf, model, soft)
	case "exists":
		b.WriteString("SELECT EXISTS(\n  SELECT 1 FROM ")
		b.WriteString(tableName)
		writeWherePreview(&b, inf, model, soft)
		b.WriteString("\n  LIMIT 1\n)")
	case "delete":
		if soft {
			b.WriteString("UPDATE ")
			b.WriteString(tableName)
			b.WriteString("\nSET deleted_at = NOW()")
			writeWherePreview(&b, inf, model, soft)
		} else {
			b.WriteString("DELETE FROM ")
			b.WriteString(tableName)
			writeWherePreview(&b, inf, model, soft)
		}
	case "list":
		b.WriteString("SELECT ")
		b.WriteString(selectCols(model))
		b.WriteString("\nFROM ")
		b.WriteString(tableName)
		writeWherePreview(&b, inf, model, soft)
		if inf.OrderBy != "" {
			b.WriteString("\nORDER BY ")
			b.WriteString(str.ToSnakeCase(inf.OrderBy))
			if inf.OrderDesc {
				b.WriteString(" DESC")
			} else {
				b.WriteString(" ASC")
			}
		}
		if inf.TopN > 0 {
			fmt.Fprintf(&b, "\nLIMIT %d", inf.TopN)
		} else {
			b.WriteString("\nLIMIT $N OFFSET $M")
		}
		b.WriteString("\n\n-- + COUNT(*) for pagination")
	default: // get
		b.WriteString("SELECT ")
		b.WriteString(selectCols(model))
		b.WriteString("\nFROM ")
		b.WriteString(tableName)
		writeWherePreview(&b, inf, model, soft)
		b.WriteString("\nLIMIT 1")
	}

	b.WriteString("\n```")

	// Parameters
	if len(inf.Groups) > 0 {
		b.WriteString("\n\n**Parameters:**\n")
		paramIdx := 1
		for _, group := range inf.Groups {
			for _, clause := range group.Clauses {
				switch clause.Op {
				case "true", "false", "isNull", "isNotNull":
					continue
				case "between":
					fmt.Fprintf(&b, "- `$%d` — %s (from)\n", paramIdx, clause.Field)
					paramIdx++
					fmt.Fprintf(&b, "- `$%d` — %s (to)\n", paramIdx, clause.Field)
					paramIdx++
				default:
					fmt.Fprintf(&b, "- `$%d` — %s\n", paramIdx, clause.Field)
					paramIdx++
				}
			}
		}
	}

	return b.String()
}

// writeWherePreview writes the WHERE clause preview.
func writeWherePreview(b *strings.Builder, inf *inferred.InferredAPI, model *ast.ModelDecl, soft bool) {
	hasConditions := len(inf.Groups) > 0 || soft

	if !hasConditions {
		return
	}
	b.WriteString("\nWHERE ")

	paramIdx := 1
	if len(inf.Groups) == 1 {
		// Simple AND group
		for i, clause := range inf.Groups[0].Clauses {
			if i > 0 {
				b.WriteString("\n  AND ")
			}
			writeClausePreview(b, clause, &paramIdx)
		}
	} else if len(inf.Groups) > 1 {
		// OR groups
		b.WriteString("(")
		for gi, group := range inf.Groups {
			if gi > 0 {
				b.WriteString("\n  OR ")
			}
			b.WriteString("(")
			for ci, clause := range group.Clauses {
				if ci > 0 {
					b.WriteString(" AND ")
				}
				writeClausePreview(b, clause, &paramIdx)
			}
			b.WriteString(")")
		}
		b.WriteString(")")
	}

	if soft {
		if len(inf.Groups) > 0 {
			b.WriteString("\n  AND ")
		}
		b.WriteString("deleted_at IS NULL")
	}
}

// writeClausePreview writes a single WHERE clause.
func writeClausePreview(b *strings.Builder, clause inferred.InferClause, paramIdx *int) {
	col := str.ToSnakeCase(clause.Field)
	switch clause.Op {
	case "eq":
		fmt.Fprintf(b, "%s = $%d", col, *paramIdx)
		*paramIdx++
	case "ne":
		fmt.Fprintf(b, "%s != $%d", col, *paramIdx)
		*paramIdx++
	case "gt":
		fmt.Fprintf(b, "%s > $%d", col, *paramIdx)
		*paramIdx++
	case "gte":
		fmt.Fprintf(b, "%s >= $%d", col, *paramIdx)
		*paramIdx++
	case "lt":
		fmt.Fprintf(b, "%s < $%d", col, *paramIdx)
		*paramIdx++
	case "lte":
		fmt.Fprintf(b, "%s <= $%d", col, *paramIdx)
		*paramIdx++
	case "containing":
		fmt.Fprintf(b, "%s LIKE '%%' || $%d || '%%'", col, *paramIdx)
		*paramIdx++
	case "startswith":
		fmt.Fprintf(b, "%s LIKE $%d || '%%'", col, *paramIdx)
		*paramIdx++
	case "endswith":
		fmt.Fprintf(b, "%s LIKE '%%' || $%d", col, *paramIdx)
		*paramIdx++
	case "between":
		fmt.Fprintf(b, "%s BETWEEN $%d AND $%d", col, *paramIdx, *paramIdx+1)
		*paramIdx += 2
	case "in":
		fmt.Fprintf(b, "%s IN ($%d...)", col, *paramIdx)
		*paramIdx++
	case "notIn":
		fmt.Fprintf(b, "%s NOT IN ($%d...)", col, *paramIdx)
		*paramIdx++
	case "true":
		fmt.Fprintf(b, "%s = true", col)
	case "false":
		fmt.Fprintf(b, "%s = false", col)
	case "isNull":
		fmt.Fprintf(b, "%s IS NULL", col)
	case "isNotNull":
		fmt.Fprintf(b, "%s IS NOT NULL", col)
	case "ignoreCase":
		fmt.Fprintf(b, "%s ILIKE $%d", col, *paramIdx)
		*paramIdx++
	default:
		fmt.Fprintf(b, "%s = $%d", col, *paramIdx)
		*paramIdx++
	}
}

// selectCols returns a comma-separated list of column names for preview.
func selectCols(m *ast.ModelDecl) string {
	var cols []string
	for _, f := range m.Fields {
		if f.Type == nil || f.Computed != nil {
			continue
		}
		// Skip relation fields
		if f.Type.IsList || (!isBuiltinType(f.Type.Name) && f.Type.Name != "Boolean") {
			continue
		}
		cols = append(cols, str.ToSnakeCase(f.Name))
	}
	if len(cols) == 0 {
		return "*"
	}
	if len(cols) > 5 {
		return strings.Join(cols[:5], ", ") + ", ..."
	}
	return strings.Join(cols, ", ")
}
