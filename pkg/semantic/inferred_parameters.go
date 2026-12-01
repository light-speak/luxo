package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// Explicit parameters bind positionally to name-derived clauses. Native and
// body APIs own their arguments; omitted parameters retain automatic inference.
// Signature-bearing declarations also report a missing inferred sort field.
func (a *Analyzer) validateInferredParameters(files []*ast.File) {
	var models map[string]*ast.ModelDecl
	for _, file := range files {
		for _, api := range file.APIs {
			if api.Body != nil || len(api.Params) == 0 && api.ReturnType == nil || hasNamedDirective(api.Directives, "native") {
				continue
			}
			if len(api.Params) == 0 {
				a.validateMissingOrderField(api)
				continue
			}
			if models == nil {
				models = inferred.Models(files)
			}
			query := inferred.Parse(api.Name, models)
			if query == nil {
				a.validateMissingOrderField(api)
				continue
			}
			expected := inferred.Parameters(query, models[query.ModelName])
			a.validateInferredParameterTypes(api, expected)
		}
	}
}

func (a *Analyzer) validateMissingOrderField(api *ast.ApiDecl) {
	index := inferred.MissingOrderField(api.Name)
	if index < 0 {
		return
	}
	rest, ok := extractActionPrefix(api.Name)
	if !ok {
		return
	}
	rest = stripTopFirstPrefix(rest)
	model, _ := a.findModelInName(rest)
	modelEnd := len(api.Name) - len(rest) + len(model)
	if model != "" && modelEnd <= index {
		a.reportIncompleteOrderClause(api.Pos, api.Name, api.Name[modelEnd:index])
	}
}

func (a *Analyzer) reportIncompleteOrderClause(pos token.Position, apiName, beforeOrder string) {
	clause := "OrderBy"
	if beforeOrder == "By" {
		clause = "By"
	}
	a.addError(pos, "inferred API '%s' is incomplete — missing field name after %s", apiName, clause)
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
