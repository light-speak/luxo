package codegen

import (
	"fmt"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func validateExecutableInferredQueries(result *semantic.Result, apis []*ast.ApiDecl, models map[string]*ast.ModelDecl) error {
	if len(apis) == 0 || !hasExtensions(result) {
		return nil
	}
	for _, api := range apis {
		issue := inferred.InspectExecutableName(api.Name, models, nil, nil, nil)
		if issue.Kind == inferred.NameProjectedModel {
			return fmt.Errorf("%s:%d: %s", api.Pos.File, api.Pos.Line, inferred.ProjectionQueryProblem(api.Name, issue.Detail))
		}
	}
	return nil
}

func validateGeneratedCRUDContracts(files []*ast.File, models map[string]*ast.ModelDecl, enums map[string]bool) error {
	if !hasCRUDModel(files) {
		return nil
	}
	isEnum := func(name string) bool { return enums[name] }
	for _, file := range files {
		for _, api := range file.APIs {
			if !inferred.IsNameDerivedDeclaration(api) {
				continue
			}
			route := inferred.CRUDRouteInModels(api.Name, models)
			if route.Model == nil {
				continue
			}
			if inferred.CheckName(api.Name, models, nil, nil).Kind == inferred.NameValid {
				continue
			}
			if problem := inferred.CheckCRUDContract(api, route, isEnum); problem != nil {
				return fmt.Errorf("%s:%d: %s", problem.At.File, problem.At.Line, problem.Message)
			}
		}
	}
	return nil
}

func hasCRUDModel(files []*ast.File) bool {
	for _, file := range files {
		for _, model := range file.Models {
			if hasCrud(model) {
				return true
			}
		}
	}
	return false
}
