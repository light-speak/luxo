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
			if len(api.Params) != 0 || a.hasEncryptedFields {
				parsed = &query
			}
			issue := inferred.CheckName(api.Name, models, parsed, fieldLookup.find)
			if issue.Kind == inferred.NameValid {
				if a.hasEncryptedFields {
					a.checkEncryptedInferredFields(api, parsed)
				}
				if len(api.Params) != 0 {
					expected := inferred.Parameters(parsed, models[parsed.ModelName])
					a.validateInferredParameterTypes(api, expected)
				}
			} else if issue.Kind != inferred.NameUnrecognized {
				a.reportRejectedInferredName(api.Pos, api.Name, issue)
			} else if len(api.Params) == 0 && api.ReturnType == nil {
				a.reportUnrecognizedBareInferredName(api)
			}
		}
	}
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
