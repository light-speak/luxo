package semantic

import (
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type inferredDeleteScopeCheck struct {
	api   *ast.ApiDecl
	model *ast.ModelDecl
}

// All inferred declarations share the generator's name grammar. Explicit
// parameters bind positionally; omitted parameters retain automatic inference.
func (a *Analyzer) validateInferredParameters(files []*ast.File, hasModelInheritance bool) []inferredDeleteScopeCheck {
	directModels := make(map[string]*ast.ModelDecl)
	var singleServiceModels map[string]*ast.ModelDecl
	catalogs := inferredCatalogs{files: files, modules: a.moduleMap, inheritance: hasModelInheritance}
	fieldLookup := inferredNameFieldResolver{analyzer: a}
	var scopedDeletes []inferredDeleteScopeCheck
	for _, file := range files {
		var models map[string]*ast.ModelDecl
		for _, api := range file.APIs {
			if !inferred.IsNameDerivedDeclaration(api) {
				continue
			}
			if models == nil {
				models = catalogs.forFile(file)
				if models == nil {
					if singleServiceModels == nil {
						singleServiceModels = catalogs.singleServiceModels(directModels)
					}
					models = singleServiceModels
				}
			}
			var query inferred.InferredAPI
			var parsed *inferred.InferredAPI
			scoped := hasNamedDirective(api.Directives, "scope")
			if len(api.Params) != 0 || scoped || api.ReturnType != nil || strings.HasPrefix(api.Name, "delete") ||
				hasNamedDirective(api.Directives, "paginate") {
				parsed = &query
			}
			fieldLookup.api = api
			fieldLookup.parameters.reset()
			issue := inferred.InspectExecutableName(api.Name, models, parsed, fieldLookup.find, fieldLookup.check)
			if issue.Kind == inferred.NameValid {
				if fieldLookup.parameters.duplicate != "" || fieldLookup.parameters.reserved != "" || len(api.Params) != 0 {
					a.checkInferredParameterNames(api, &fieldLookup.parameters)
				}
				if parsed != nil {
					model := models[parsed.ModelName]
					if a.checkInferredContract(api, parsed, model, scoped) {
						scopedDeletes = append(scopedDeletes, inferredDeleteScopeCheck{api, model})
					}
				}
			} else if issue.Kind != inferred.NameUnrecognized {
				a.reportRejectedInferredName(api.Pos, api.Name, issue)
			} else if scoped {
				a.errors = append(a.errors, Error{Pos: api.Pos, Message: inferred.MissingScopeQuery(api.Name)})
			} else if len(api.Params) == 0 && api.ReturnType == nil {
				a.reportUnrecognizedBareInferredName(api)
			} else if route := inferred.CRUDRouteInModels(api.Name, models); route.Model != nil {
				if problem := inferred.CheckCRUDContract(api, route, a.isCRUDEnum); problem != nil {
					a.errors = append(a.errors, Error{Pos: problem.At, Message: problem.Message})
				}
			}
		}
	}
	return scopedDeletes
}

func (a *Analyzer) isCRUDEnum(name string) bool {
	typ := a.types[name]
	return typ != nil && typ.Kind == TypeEnum
}

// Bind scopes to the queried model even when the API returns a count or a flag.
func (a *Analyzer) checkInferredContract(api *ast.ApiDecl, query *inferred.InferredAPI, model *ast.ModelDecl, scoped bool) bool {
	if scoped {
		a.checkQueryScopes(api, model.Name, model.Scopes, query)
	}
	// A scope can prove that a delete is bounded only after its predicates
	// have been analyzed, even when the scope is declared in a later file.
	deferScopeCheck := scoped && query.Action == "delete" && len(query.Groups) == 0
	if !deferScopeCheck {
		if problem := query.QueryProblem(api, model, nil); problem != "" {
			a.addError(api.Pos, "%s", problem)
		}
	}
	if problem := query.ReturnTypeProblem(api); problem != "" {
		a.addError(api.ReturnType.Pos, "%s", problem)
	}
	if len(api.Params) != 0 {
		a.validateInferredParameterTypes(api, inferred.Parameters(query, model))
	}
	return deferScopeCheck
}

func (a *Analyzer) checkInferredDeleteScopes(checks []inferredDeleteScopeCheck) {
	query := inferred.InferredAPI{Action: "delete"}
	facts := inferred.QueryFacts{
		Files: a.files,
		Inherits: func(actual, target string) bool {
			return a.types[actual].ModelInherits(target)
		},
	}
	for _, check := range checks {
		if problem := query.QueryProblem(check.api, check.model, &facts); problem != "" {
			a.addError(check.api.Pos, "%s", problem)
		}
	}
}

// A window may only have one owner. Pagination, TopN and First set their
// own limits. Count and Exists operate on all rows matching the predicates.
type inferredScopeWindow struct{ limit, offset bool }

func (w *inferredScopeWindow) claim(method string) bool {
	claimed := &w.offset
	if method == "limit" {
		claimed = &w.limit
	}
	if *claimed {
		return false
	}
	*claimed = true
	return true
}

func (w *inferredScopeWindow) conflict(scope *ast.ScopeDecl, query *inferred.InferredAPI) string {
	for expr := scope.Expr; expr != nil; {
		method, _, receiver, _ := inferred.ScopeQueryModifier(expr)
		switch method {
		case "limit":
			if query != nil && query.Action != "delete" || !w.claim(method) {
				return method
			}
		case "offset":
			if query != nil && (query.Action == "count" || query.Action == "exists" || query.Action == "list" && query.TopN == 0) || !w.claim(method) {
				return method
			}
		}
		expr = receiver
	}
	return ""
}

// One type pass owns this resolver. Declaration metadata and resolved field
// maps are complete before validation and remain unchanged until it returns.
type inferredNameFieldResolver struct {
	analyzer   *Analyzer
	model      *ast.ModelDecl
	fields     map[string]*FieldInfo
	api        *ast.ApiDecl
	matched    *FieldInfo
	parameters inferredParameterNames
}

func (lookup *inferredNameFieldResolver) find(model *ast.ModelDecl, name string) (string, bool) {
	lookup.matched = nil
	if lookup.model != model {
		lookup.model, lookup.fields = model, nil
		resolved := lookup.analyzer.types[model.Name]
		// Only reuse the index for this exact declaration. Effective inherited
		// models and extension stubs retain their declaration-field lookup.
		if len(model.Parents) == 0 && model.Pos.File != "" && resolved != nil && resolved.Kind == TypeModel &&
			resolved.Pos == model.Pos && len(resolved.Fields) == len(model.Fields) {
			lookup.fields = resolved.Fields
		}
	}
	if lookup.fields == nil {
		return inferred.MatchNameField(model, name)
	}
	if field, ok := inferred.LookupNameField(lookup.fields, name); ok {
		lookup.matched = field
		return field.Name, true
	}
	return "", false
}

func (lookup *inferredNameFieldResolver) check(model *ast.ModelDecl, clause inferred.InferClause, multiplePredicates bool) {
	if (multiplePredicates || inferred.IsPaginationParameter(clause.Field)) && lookup.api != nil && len(lookup.api.Params) == 0 {
		first, second := inferred.ParameterNames(clause)
		lookup.parameters.addClause(first, second)
	}
	field := lookup.matched
	if field == nil {
		// Inherited declarations and external projections do not share the
		// direct model index. Managed timestamps have no declared FieldInfo.
		resolved := lookup.analyzer.types[model.Name]
		if resolved == nil {
			return
		}
		field = resolved.LookupField(clause.Field)
		if field == nil && inferred.ManagedTimestampName(model, clause.Field) != "" {
			return
		}
	}
	a, api := lookup.analyzer, lookup.api
	if !field.IsStoredQueryColumn() {
		a.addError(api.Pos, "inferred API '%[1]s' requires a stored column for %[2]s.%[3]s / 推导接口 '%[1]s' 需要持久化字段 %[2]s.%[3]s", api.Name, model.Name, clause.Field)
		return
	}
	if clause.Op == "order" {
		a.rejectEncryptedColumn(field, api.Pos, "inferred API order")
		return
	}
	if a.rejectEncryptedColumn(field, api.Pos, "inferred API filter") {
		return
	}
	if !supportsInferredPredicate(field.Type, clause.Op) {
		a.addError(api.Pos, "inferred API '%[1]s' cannot apply '%[2]s' to %[3]s.%[4]s (%[5]s) / 推导接口 '%[1]s' 的操作 '%[2]s' 不适用于 %[3]s.%[4]s（%[5]s）",
			api.Name, clause.Op, model.Name, field.Name, formatResolvedType(field.Type))
	}
}

// Apply the same column contract to typed conditions and OR expressions.
func supportsInferredPredicate(field *ResolvedType, operation string) bool {
	if operation == "isNull" || operation == "isNotNull" {
		return true
	}
	if field.IsList {
		return false
	}
	switch operation {
	case "eq", "ne":
		return true
	case "true", "false":
		return field.Kind == TypeBool
	case "lt", "lte", "gt", "gte", "between":
		return field.IsOrderable()
	case "in", "notIn":
		return field.IsComparable()
	case "containing", "notContaining", "startswith", "endswith", "like", "notLike", "ignoreCase":
		return field.Kind == TypeString
	}
	return false
}

// Most inferred names use a handful of parameters. Only longer names need
// the map, which is reused across declarations in the same analysis.
type inferredParameterNames struct {
	first     [8]inferred.ParameterName
	count     int
	extra     map[string]bool
	duplicate string
	reserved  string
}

func (names *inferredParameterNames) reset() {
	names.count, names.duplicate, names.reserved = 0, "", ""
	clear(names.extra)
}

func (names *inferredParameterNames) addClause(first, second inferred.ParameterName) {
	if first.Base == "" || names.duplicate != "" {
		return
	}
	two := second.Base != ""
	firstLength, secondLength := first.Len(), second.Len()
	// Compare only against earlier clauses. A Between clause generates
	// distinct From and To names, so its own pair needs no comparison.
	for _, previous := range names.first[:names.count] {
		length := previous.Len()
		if firstLength == length && first.Equal(previous) {
			names.duplicate = first.String()
			return
		}
		if two && secondLength == length && second.Equal(previous) {
			names.duplicate = second.String()
			return
		}
	}
	if first.Suffix == "" && inferred.IsPaginationParameter(first.Base) {
		names.reserved = first.Base
	}
	names.store(first)
	if two && names.duplicate == "" {
		names.store(second)
	}
}

func (names *inferredParameterNames) store(name inferred.ParameterName) {
	if names.count < len(names.first) {
		names.first[names.count] = name
		names.count++
		return
	}
	if names.extra == nil {
		names.extra = make(map[string]bool)
	}
	spelling := name.String()
	if names.extra[spelling] {
		names.duplicate = spelling
		return
	}
	names.extra[spelling] = true
}

func (a *Analyzer) checkInferredParameterNames(api *ast.ApiDecl, implicit *inferredParameterNames) {
	if implicit.duplicate != "" {
		a.addError(api.Pos, "duplicate inferred parameter '%[1]s' in API '%[2]s'. Declare distinct parameter names for its By clauses / 推导接口 '%[2]s' 的参数 '%[1]s' 重复，请为 By 条件显式指定不同名称", implicit.duplicate, api.Name)
		return
	}
	if implicit.reserved != "" && inferred.UsesInferredPagination(api.Name) {
		a.reportInferredPaginationParameter(api.Name, implicit.reserved, api.Pos)
	}
	if len(api.Params) == 0 || hasNamedDirective(api.Directives, "paginate") {
		return
	}
	for _, param := range api.Params {
		if inferred.IsPaginationParameter(param.Name) && inferred.UsesInferredPagination(api.Name) {
			a.reportInferredPaginationParameter(api.Name, param.Name, param.Pos)
		}
	}
}

func (a *Analyzer) reportInferredPaginationParameter(apiName, paramName string, pos token.Position) {
	a.addError(pos, "inferred API '%[1]s': pagination reserves parameter '%[2]s'. Give the By parameter a different name / 推导接口 '%[1]s' 的分页保留参数 '%[2]s'，请为 By 条件指定其他参数名", apiName, paramName)
}

func (a *Analyzer) reportRejectedInferredName(pos token.Position, name string, issue inferred.NameIssue) {
	switch issue.Kind {
	case inferred.NameInvalidLimit:
		a.addError(pos, "inferred API '%[1]s' has an invalid limit after Top or First. Use a positive Int in range / 推导接口 '%[1]s' 的 Top 或 First 需要范围内的正整数", name)
	case inferred.NameMissingField:
		a.addError(pos, "inferred API '%s' is incomplete — missing field name after %s", name, issue.Detail)
	case inferred.NameUnknownField:
		a.addError(pos, "inferred API '%s' — unknown field '%s'", name, issue.Detail)
	case inferred.NameInvalidOrder:
		a.addError(pos, "inferred API '%[1]s': OrderBy requires a list query; write an explicit query body for other actions / 推导接口 '%[1]s' 仅列表查询支持 OrderBy，其他操作请显式编写查询体", name)
	case inferred.NameProjectedModel:
		a.addError(pos, "%s", inferred.ProjectionQueryProblem(name, issue.Detail))
	}
}

func (a *Analyzer) reportUnrecognizedBareInferredName(api *ast.ApiDecl) {
	rest, ok := extractActionPrefix(api.Name)
	if !ok {
		a.addError(api.Pos, "inferred API '%s' must start with get/list/count/exists/delete + ModelName", api.Name)
		return
	}
	rest = stripTopFirstPrefix(rest)
	name, _ := a.findModelInName(rest)
	switch {
	case name == "":
		a.addError(api.Pos, "inferred API '%s' does not reference a known model", api.Name)
	case len(name) < len(rest):
		a.addError(api.Pos, "inferred API '%s' — expected 'By' after model name", api.Name)
	default:
		a.addError(api.Pos, "inferred API '%s' cannot be inferred; use an explicit body or @native", api.Name)
	}
}

func (a *Analyzer) validateInferredParameterTypes(api *ast.ApiDecl, expected []*ast.ParamDecl) {
	if len(api.Params) != len(expected) {
		a.addError(api.Pos, "inferred API '%s' declares %d parameters but its name consumes %d; use matching By clauses, an explicit body, or @native", api.Name, len(api.Params), len(expected))
		return
	}
	for index, param := range api.Params {
		if !sameTypeRefExact(param.Type, expected[index].Type) {
			a.addError(param.Pos, "inferred parameter '%s' in API '%s' has type %s, expected %s for its positional query clause", param.Name, api.Name, formatTypeRef(param.Type), formatTypeRef(expected[index].Type))
		}
	}
}
