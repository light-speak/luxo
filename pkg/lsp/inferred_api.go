package lsp

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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

	typed, tail := inferredAPIName(line)
	if typed == "" || tail != "" && word != typed {
		return nil
	}
	var params []*ast.ParamDecl
	if api := inferredAPIAt(doc, typed, pos.Line); api != nil {
		if !inferred.IsNameDerivedDeclaration(api) {
			return nil
		}
		params = api.Params
	} else if tail != "" {
		return nil
	}

	var models []*ast.ModelDecl
	seen := make(map[string]bool)
	enumNames := make(map[string]bool)
	visitInferredAPIFiles(doc, func(file *ast.File, local bool) {
		for _, e := range file.Enums {
			enumNames[e.Name] = true
		}
		if !local {
			return
		}
		for _, m := range file.Models {
			if !seen[m.Name] {
				seen[m.Name] = true
				models = append(models, m)
			}
		}
	})
	if len(models) == 0 {
		return nil
	}

	var items []CompletionItem
	explicitPage := hasExplicitPageParameter(params)
	for _, m := range models {
		if len(params) == 0 {
			items = appendCompletions(items, buildModelAPICompletions(m, enumNames, typed))
			continue
		}
		candidates := buildModelAPICompletionsWithParams(m, enumNames, typed, false)
		if explicitPage {
			candidates = slices.DeleteFunc(candidates, func(item CompletionItem) bool {
				return inferred.UsesInferredPagination(item.Label)
			})
		}
		items = appendCompletions(items, candidates)
	}
	return items
}

func inferredAPIName(line string) (name, tail string) {
	rest, api := strings.CutPrefix(line, "api ")
	if !api {
		return "", ""
	}
	rest = strings.TrimSpace(rest)
	if end := strings.IndexAny(rest, " \t(:{@/"); end >= 0 {
		return rest[:end], strings.TrimSpace(rest[end:])
	}
	return rest, ""
}

func inferredAPIAt(doc *Document, name string, line int) *ast.ApiDecl {
	if doc.File == nil || doc.Result != nil && doc.analysisRevision == 0 {
		return nil
	}
	line++
	apis := doc.File.APIs
	index, found := slices.BinarySearchFunc(apis, line, func(api *ast.ApiDecl, line int) int {
		return cmp.Compare(api.Pos.Line, line)
	})
	if !found || apis[index].Name != name {
		return nil
	}
	return apis[index]
}

func hasExplicitPageParameter(params []*ast.ParamDecl) bool {
	return slices.ContainsFunc(params, func(param *ast.ParamDecl) bool {
		return inferred.IsPaginationParameter(param.Name)
	})
}

func mayReservePageName(name string) bool {
	return strings.Contains(name, "Page") || strings.Contains(name, "page")
}

// Resolve suffixes without constructing the full query for each candidate.
func reservesPageName(name string, model *ast.ModelDecl) bool {
	reserved := false
	issue := inferred.InspectName(name, map[string]*ast.ModelDecl{model.Name: model}, nil, nil,
		func(_ *ast.ModelDecl, clause inferred.InferClause, _ bool) {
			reserved = reserved || clauseUsesPageName(clause)
		})
	return issue.Kind == inferred.NameValid && reserved
}

func clauseUsesPageName(clause inferred.InferClause) bool {
	first, _ := inferred.ParameterNames(clause)
	return first.Suffix == "" && inferred.IsPaginationParameter(first.Base)
}

func hasInferredPageParameter(query *inferred.InferredAPI, params []*ast.ParamDecl) bool {
	if query.Action != "list" || query.TopN != 0 {
		return false
	}
	if len(params) != 0 {
		return hasExplicitPageParameter(params)
	}
	for _, group := range query.Groups {
		if slices.ContainsFunc(group.Clauses, clauseUsesPageName) {
			return true
		}
	}
	return false
}

// An inferred handler queries owned models. Common visibility also makes enum
// declarations available, without granting access to another module's models.
func visitInferredAPIFiles(doc *Document, visit func(file *ast.File, local bool)) {
	if doc.File == nil {
		return
	}
	visit(doc.File, true)
	if doc.Result == nil || len(doc.Result.Files) == 1 && doc.Result.Files[0] == doc.File {
		return
	}
	current := doc.Result.ModuleForFile(doc.File.Name)
	for _, file := range doc.Result.Files {
		if file == doc.File {
			continue
		}
		module := doc.Result.ModuleForFile(file.Name)
		if module.Name == current.Name {
			visit(file, true)
			continue
		}
		if current.Name != "" && module.Name != "" && (current.IsCommon || module.IsCommon) {
			visit(file, false)
		}
	}
}

// buildModelAPICompletions generates incremental completion items for a model.
// Analyzes what the user has typed so far and suggests the next logical segment.
// e.g. "getUserBy" → suggests field names; "getUserByEmailOr" → suggests next field.
// collectQueryableFields extracts scalar/enum fields from a model for API completion.
func collectQueryableFields(m *ast.ModelDecl, enumNames map[string]bool) []fieldMeta {
	var fields []fieldMeta
fieldLoop:
	for _, f := range m.Fields {
		if f.Type == nil || f.Computed != nil {
			continue
		}
		if !isBuiltinType(f.Type.Name) && !enumNames[f.Type.Name] {
			continue
		}
		fm := fieldMeta{name: f.Name, typeName: f.Type.Name, nullable: f.Type.Nullable, list: f.Type.IsList}
		for _, d := range f.Directives {
			switch d.Name {
			case "encrypt":
				continue fieldLoop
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
	for _, name := range []string{"createdAt", "updatedAt", "deletedAt"} {
		if inferred.ManagedTimestampName(m, name) != "" && relationField(m, name) == nil {
			fields = append(fields, fieldMeta{name: name, typeName: "DateTime", nullable: name == "deletedAt"})
		}
	}
	return fields
}

func buildModelAPICompletions(m *ast.ModelDecl, enumNames map[string]bool, prefix string) []CompletionItem {
	return buildModelAPICompletionsWithParams(m, enumNames, prefix, true)
}

// Both slices are owned by this completion request.
func appendCompletions(items, candidates []CompletionItem) []CompletionItem {
	if len(items) == 0 {
		return candidates
	}
	return append(items, candidates...)
}

func buildModelAPICompletionsWithParams(m *ast.ModelDecl, enumNames map[string]bool, prefix string, implicitParams bool) []CompletionItem {
	name := m.Name
	plural := ast.PluralModelName(name)
	fields := collectQueryableFields(m, enumNames)
	typedLower := strings.ToLower(prefix)
	// Base actions without By (e.g., listUsers, countUsers)
	baseActions := []struct{ match, label, detail string }{
		{"list" + strings.ToLower(plural), "list" + plural, "list all " + name + " (paginated)"},
		{"count" + strings.ToLower(plural), "count" + plural, "count all " + name},
	}

	// By-actions (e.g., getUserByEmail, listUsersByName)
	byActions := []struct{ match, label string }{
		{"get" + strings.ToLower(name) + "by", "get" + name + inferred.NameBySeparator},
		{"list" + strings.ToLower(plural) + "by", "list" + plural + inferred.NameBySeparator},
		{"count" + strings.ToLower(plural) + "by", "count" + plural + inferred.NameBySeparator},
		{"exists" + strings.ToLower(name) + "by", "exists" + name + inferred.NameBySeparator},
		{"delete" + strings.ToLower(name) + "by", "delete" + name + inferred.NameBySeparator},
	}

	var items []CompletionItem

	// Suggest base actions (no By)
	for _, ba := range baseActions {
		if !strings.HasPrefix(typedLower, ba.match) && !strings.HasPrefix(ba.match, typedLower) {
			continue
		}
		if strings.HasPrefix(ba.label, "list") && len(typedLower) > len(ba.match) {
			suffix := inferredActionSuffix(prefix, ba.label)
			if order, ok := strings.CutPrefix(suffix, inferred.NameOrderSeparator); ok {
				items = appendOrderCompletions(items, ba.label, order, fields)
				continue
			}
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

		// An empty suffix requests all field names.
		afterBy := ""
		if len(typedLower) > len(action.match) {
			afterBy = inferredActionSuffix(prefix, action.label)
		}
		var paginationModel *ast.ModelDecl
		if implicitParams && inferred.UsesInferredPagination(action.label) {
			paginationModel = m
		}
		candidates := buildContinuations(action.label, afterBy, fields, paginationModel)
		if paginationModel != nil {
			candidates = slices.DeleteFunc(candidates, func(item CompletionItem) bool {
				return mayReservePageName(item.Label) && reservesPageName(item.Label, m)
			})
		}
		items = appendCompletions(items, candidates)
	}

	return items
}

// The label already matched case-insensitively. Its spelling can use a
// different number of UTF-8 bytes from the corresponding typed prefix.
func inferredActionSuffix(typed, label string) string {
	if suffix, ok := strings.CutPrefix(typed, label); ok {
		return suffix
	}
	for range label {
		_, size := utf8.DecodeRuneInString(typed)
		typed = typed[size:]
	}
	return typed
}

type fieldMeta struct {
	name       string
	typeName   string
	filterable bool // has @filterable
	sortable   bool // has @sortable
	searchable bool // has @search
	nullable   bool // is nullable (T?)
	list       bool // is a stored list
}

// buildContinuations suggests the next segment after the current typed text.
// afterBy is the text after "By" — could be "", "Email", "EmailOr", "EmailOrName", etc.
func buildContinuations(base, afterBy string, fields []fieldMeta, paginationModel *ast.ModelDecl) []CompletionItem {
	if predicate, order, hasOrder := inferred.CutNameOrder(afterBy); hasOrder {
		if !strings.HasPrefix(base, "list") {
			return nil
		}
		return appendOrderCompletions(nil, base+predicate, order, fields)
	}
	previous, clause := inferred.LastNameClause(afterBy)
	trailingSeparator := len(clause) > len(inferred.NameAndSeparator) && strings.HasSuffix(clause, inferred.NameAndSeparator) ||
		len(clause) > len(inferred.NameOrSeparator) && strings.HasSuffix(clause, inferred.NameOrSeparator)
	if afterBy == "" || trailingSeparator {
		// Suggest field names
		items := make([]CompletionItem, 0, len(fields))
		for _, f := range fields {
			// An exact, unsuffixed pagination field would consume the
			// handler's own argument. Operator completions are checked later.
			reserved := paginationModel != nil && !f.list && inferred.IsPaginationParameter(f.name)
			if reserved && !trailingSeparator {
				continue
			}
			field := capitalize(f.name)
			if trailingSeparator && strings.HasPrefix(field, clause) {
				items = appendFieldPredicate(items, base+previous+field, f, "")
			}
			if !reserved && (!trailingSeparator || inferred.StartsNameClause(field)) {
				items = appendFieldPredicate(items, base+afterBy+field, f, "")
			}
		}
		return items
	}

	var items []CompletionItem
	clauseLower := strings.ToLower(clause)
	for _, f := range fields {
		capField := capitalize(f.name)
		if previous != "" && !inferred.StartsNameClause(capField) {
			continue
		}
		// Field is complete — suggest operators, And/Or, OrderBy
		if clause == capField {
			return appendCompletions(items, suggestAfterField(base, afterBy, f, fields, paginationModel))
		}
		if matchesPrefix(capField, clauseLower) {
			items = appendFieldPredicate(items, base+previous+capField, f, "")
		}
	}

	return items
}

// Stored lists may be sorted and tested for null. A bare predicate on a list
// is invalid, including on the right side of a new And/Or segment.
func appendFieldPredicate(items []CompletionItem, label string, field fieldMeta, separator string) []CompletionItem {
	if field.list {
		return appendOperatorCompletions(items, label, getFieldOperators(field))
	}
	var detail string
	if separator == "" {
		detail = field.name + ": " + field.typeName
	} else {
		detail = separator + " " + field.name
	}
	return append(items, CompletionItem{Label: label, Kind: 3, Detail: detail, InsertText: label})
}

// suggestAfterField generates completions after a complete field name.
func suggestAfterField(base, afterBy string, f fieldMeta, fields []fieldMeta, paginationModel *ast.ModelDecl) []CompletionItem {
	var items []CompletionItem
	fieldBase := base + afterBy
	if f.list {
		return appendOperatorCompletions(items, fieldBase, getFieldOperators(f))
	}
	// A new clause or sort leaves the parameters of this complete predicate intact.
	// An operator can change them, so its candidates still go through name resolution.
	reserved := paginationModel != nil && mayReservePageName(afterBy) &&
		inferred.UsesInferredPagination(fieldBase) && reservesPageName(fieldBase, paginationModel)

	// And/Or + next field
	for _, sep := range [...]string{inferred.NameAndSeparator, inferred.NameOrSeparator} {
		for _, f2 := range fields {
			if f2.name == f.name {
				continue
			}
			field := capitalize(f2.name)
			label := fieldBase + sep + field
			if !inferred.StartsNameClause(field) {
				// A spelling without a separator can still name a single
				// declared field, e.g. PageAnd_rank.
				whole := capitalize(f.name) + sep + field
				if index := slices.IndexFunc(fields, func(candidate fieldMeta) bool {
					return capitalize(candidate.name) == whole
				}); index >= 0 {
					items = appendFieldPredicate(items, label, fields[index], "")
				}
			} else if !reserved {
				items = appendFieldPredicate(items, label, f2, sep)
			}
		}
	}

	// Type-appropriate operators
	items = appendOperatorCompletions(items, fieldBase, getFieldOperators(f))

	// OrderBy for list actions
	if !reserved && strings.HasPrefix(base, "list") {
		items = appendOrderCompletions(items, fieldBase, "", fields)
	}

	return items
}

func appendOrderCompletions(items []CompletionItem, base, typed string, fields []fieldMeta) []CompletionItem {
	lower := strings.ToLower(typed)
	for _, field := range fields {
		spelling := capitalize(field.name)
		for _, direction := range [...]struct{ name, detail string }{{"Asc", " asc"}, {"Desc", " desc"}} {
			if lower != "" && !matchesPrefix(spelling+direction.name, lower) {
				continue
			}
			label := base + inferred.NameOrderSeparator + spelling + direction.name
			items = append(items, CompletionItem{
				Label: label, Kind: 3, Detail: "order by " + field.name + direction.detail, InsertText: label,
			})
		}
	}
	return items
}

type opSuggestion struct {
	name   string
	detail string
}

var nullFieldOperators = [...]opSuggestion{{"IsNull", "IS NULL"}, {"IsNotNull", "IS NOT NULL"}}

func appendOperatorCompletions(items []CompletionItem, base string, ops []opSuggestion) []CompletionItem {
	for _, op := range ops {
		label := base + op.name
		items = append(items, CompletionItem{Label: label, Kind: 3, Detail: op.detail, InsertText: label})
	}
	return items
}

// getFieldOperators returns type-appropriate operators for a field.
func getFieldOperators(f fieldMeta) []opSuggestion {
	if f.list {
		if f.nullable {
			return nullFieldOperators[:]
		}
		return nil
	}
	ops := make([]opSuggestion, 0, 8)

	switch f.typeName {
	case "String":
		// String: Like/Containing always available, @search makes them indexed
		ops = append(ops,
			opSuggestion{"Containing", "LIKE %...% (text search)"},
			opSuggestion{"StartingWith", "LIKE ...%"},
			opSuggestion{"EndingWith", "LIKE %..."},
			opSuggestion{"Like", "LIKE pattern"},
			opSuggestion{"NotLike", "NOT LIKE pattern"},
			opSuggestion{"IgnoreCase", "case-insensitive literal match"},
			opSuggestion{"NotContaining", "NOT LIKE"},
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
		)
	}
	switch f.typeName {
	case "String", "Int", "Float", "Decimal", "DateTime":
		ops = append(ops,
			opSuggestion{"GreaterThan", "> value"},
			opSuggestion{"GreaterThanEqual", ">= value"},
			opSuggestion{"LessThan", "< value"},
			opSuggestion{"LessThanEqual", "<= value"},
			opSuggestion{"Between", "BETWEEN from AND to"},
		)
	}
	if f.typeName != "Duration" && f.typeName != "Bytes" && f.typeName != "JSON" {
		ops = append(ops,
			opSuggestion{"In", "IN (...)"},
			opSuggestion{"NotIn", "NOT IN (...)"},
		)
	}
	ops = append(ops, opSuggestion{"Not", "!= value"})

	// Null check for nullable fields
	if f.nullable {
		ops = append(ops, nullFieldOperators[:]...)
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

func capitalize(s string) string {
	return str.Capitalize(s)
}

func isBuiltinType(name string) bool {
	switch name {
	case "Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes", "JSON":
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
	name, tail := inferredAPIName(strings.TrimSpace(lines[pos.Line]))
	if name == "" || name != word {
		return ""
	}
	api := inferredAPIAt(doc, name, pos.Line)
	if api == nil {
		if tail != "" && !strings.HasPrefix(tail, "//") {
			return ""
		}
		api = &ast.ApiDecl{Name: name}
	}
	if !inferred.IsNameDerivedDeclaration(api) {
		return ""
	}

	modelMap := make(map[string]*ast.ModelDecl)
	visitInferredAPIFiles(doc, func(file *ast.File, local bool) {
		if !local {
			return
		}
		for _, m := range file.Models {
			if modelMap[m.Name] == nil {
				modelMap[m.Name] = m
			}
		}
	})

	if len(modelMap) == 0 {
		return ""
	}

	query := inferred.Parse(name, modelMap)
	if query == nil || query.ReturnTypeProblem(api) != "" || hasInferredPageParameter(query, api.Params) {
		return ""
	}
	model := modelMap[query.ModelName]
	if query.QueryProblem(api, model, nil) != "" || inferredHoverHasErrors(doc, api) {
		return ""
	}
	if slices.ContainsFunc(api.Directives, func(d *ast.Directive) bool { return d.Name == "scope" }) {
		return inferredScopePreview(query, api, model)
	}
	return buildSQLPreview(query, modelMap)
}

// Reuse the analyzer's arity, positional type and scope checks. Until its
// snapshot arrives, only names without explicit arguments can be previewed.
func inferredHoverHasErrors(doc *Document, api *ast.ApiDecl) bool {
	if doc.Result == nil {
		return len(api.Params) != 0
	}
	for _, issue := range doc.Result.Errors {
		if issue.Pos.File != api.Pos.File {
			continue
		}
		if issue.Pos == api.Pos || slices.ContainsFunc(api.Params, func(param *ast.ParamDecl) bool {
			return issue.Pos == param.Pos
		}) {
			return true
		}
		for _, directive := range api.Directives {
			if directive.Name != "scope" {
				continue
			}
			if issue.Pos == directive.Pos || slices.ContainsFunc(directive.Args, func(arg *ast.NamedArg) bool {
				return issue.Pos == arg.Value.GetPos()
			}) {
				return true
			}
		}
	}
	return false
}

// The scope declaration can include caller-dependent expressions. Describe
// its query clauses without inventing SQL or evaluating its arguments.
func inferredScopePreview(query *inferred.InferredAPI, api *ast.ApiDecl, model *ast.ModelDecl) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Inferred API** `%s` on `%s`\n\n", query.Action, query.ModelName)
	b.WriteString("**Declared scopes**\n")
	for _, directive := range api.Directives {
		if directive.Name != "scope" {
			continue
		}
		if len(directive.Args) == 0 {
			return ""
		}
		for _, arg := range directive.Args {
			name := inferred.ScopeApplicationName(arg)
			index := slices.IndexFunc(model.Scopes, func(scope *ast.ScopeDecl) bool { return scope.Name == name })
			if index < 0 {
				return ""
			}
			var modifiers []string
			for expr := model.Scopes[index].Expr; expr != nil; {
				method, _, receiver, problem := inferred.ScopeQueryModifier(expr)
				if problem != "" {
					return ""
				}
				modifiers = append(modifiers, method)
				expr = receiver
			}
			slices.Reverse(modifiers)
			fmt.Fprintf(&b, "\n- `%s` (%s)", name, strings.Join(modifiers, ", "))
		}
	}
	if query.OrderBy != "" {
		direction := "asc"
		if query.OrderDesc {
			direction = "desc"
		}
		fmt.Fprintf(&b, "\n\nAppends `%s.%s` from the API name.", query.OrderBy, direction)
	}
	if query.TopN > 0 {
		fmt.Fprintf(&b, "\n\nFixed row limit of %d.", query.TopN)
	} else if query.Action == "list" {
		b.WriteString("\n\nThe API name requests pagination with a filtered total.")
	}
	return b.String()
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
			b.WriteString("\n\n-- + COUNT(*) for pagination")
		}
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
	b.WriteString(str.ToSnakeCase(clause.Field))
	prefix, suffix := " = $", ""
	switch clause.Op {
	case "ne":
		prefix = " != $"
	case "gt":
		prefix = " > $"
	case "gte":
		prefix = " >= $"
	case "lt":
		prefix = " < $"
	case "lte":
		prefix = " <= $"
	case "containing":
		prefix, suffix = " LIKE '%' || $", " || '%'"
	case "notContaining":
		prefix, suffix = " NOT LIKE '%' || $", " || '%'"
	case "startswith":
		prefix, suffix = " LIKE $", " || '%'"
	case "endswith":
		prefix = " LIKE '%' || $"
	case "like":
		prefix = " LIKE $"
	case "notLike":
		prefix = " NOT LIKE $"
	case "ignoreCase":
		prefix = " ILIKE $"
	case "between":
		b.WriteString(" BETWEEN $")
		b.WriteString(strconv.Itoa(*paramIdx))
		*paramIdx++
		prefix = " AND $"
	case "in":
		prefix, suffix = " IN ($", "...)"
	case "notIn":
		prefix, suffix = " NOT IN ($", "...)"
	case "true", "false":
		b.WriteString(" = ")
		b.WriteString(clause.Op)
		return
	case "isNull":
		b.WriteString(" IS NULL")
		return
	case "isNotNull":
		b.WriteString(" IS NOT NULL")
		return
	}
	b.WriteString(prefix)
	b.WriteString(strconv.Itoa(*paramIdx))
	b.WriteString(suffix)
	*paramIdx++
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
