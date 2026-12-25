package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// All inferred declarations share the generator's name grammar. Explicit
// parameters bind positionally; omitted parameters retain automatic inference.
func (a *Analyzer) validateInferredParameters(files []*ast.File, hasModelInheritance bool) {
	directModels := make(map[string]*ast.ModelDecl)
	fieldLookup := inferredNameFieldResolver{analyzer: a}
	var models map[string]*ast.ModelDecl
	for _, file := range files {
		for _, api := range file.APIs {
			if !inferred.IsNameDerivedDeclaration(api) {
				continue
			}
			if models == nil {
				if hasModelInheritance {
					models = inferred.Models(files)
				} else {
					inferred.IndexModelDeclarations(files, directModels)
					models = directModels
				}
			}
			var query inferred.InferredAPI
			var parsed *inferred.InferredAPI
			scoped := hasNamedDirective(api.Directives, "scope")
			if len(api.Params) != 0 || a.hasEncryptedFields || scoped {
				parsed = &query
			}
			issue := inferred.CheckName(api.Name, models, parsed, fieldLookup.find)
			if issue.Kind == inferred.NameValid {
				if scoped {
					a.checkInferredScope(api, parsed, models[parsed.ModelName])
				}
				if a.hasEncryptedFields {
					a.checkEncryptedInferredFields(api, parsed)
				}
				if len(api.Params) != 0 {
					expected := inferred.Parameters(parsed, models[parsed.ModelName])
					a.validateInferredParameterTypes(api, expected)
				}
			} else if issue.Kind != inferred.NameUnrecognized {
				a.reportRejectedInferredName(api.Pos, api.Name, issue)
			} else if scoped {
				a.addError(api.Pos, "@scope has no inferred query for '%s'. Write an explicit query body / '%s' 没有可应用 @scope 的推导查询，请显式编写查询体", api.Name, api.Name)
			} else if len(api.Params) == 0 && api.ReturnType == nil {
				a.reportUnrecognizedBareInferredName(api)
			}
		}
	}
}

// Bind scopes to the queried model even when the API returns a count or a flag.
func (a *Analyzer) checkInferredScope(api *ast.ApiDecl, query *inferred.InferredAPI, model *ast.ModelDecl) {
	a.checkQueryScopes(api, model.Name, model.Scopes, query)
	if result := api.ReturnType; result != nil {
		want := model.Name
		switch query.Action {
		case "count", "delete":
			want = "Int"
		case "exists":
			want = "Boolean"
		}
		if result.Name != want || result.IsList != (query.Action == "list") || result.Nullable {
			a.addError(result.Pos, "scoped API '%s' targets '%s' with an incompatible return type '%s' / 带作用域的 API '%s' 查询 '%s'，返回类型 '%s' 不匹配", api.Name, model.Name, formatTypeRef(result), api.Name, model.Name, formatTypeRef(result))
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
	analyzer *Analyzer
	model    *ast.ModelDecl
	fields   map[string]*FieldInfo
}

func (lookup *inferredNameFieldResolver) find(model *ast.ModelDecl, name string) (string, bool) {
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
		return field.Name, true
	}
	return "", false
}

func (a *Analyzer) reportRejectedInferredName(pos token.Position, name string, issue inferred.NameIssue) {
	switch issue.Kind {
	case inferred.NameInvalidLimit:
		a.addError(pos, "inferred API '%s' has an invalid limit after Top or First", name)
	case inferred.NameMissingField:
		a.addError(pos, "inferred API '%s' is incomplete — missing field name after %s", name, issue.Detail)
	case inferred.NameUnknownField:
		a.addError(pos, "inferred API '%s' — unknown field '%s'", name, issue.Detail)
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
