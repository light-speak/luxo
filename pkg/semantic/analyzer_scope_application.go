package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Track a scoped API only while its body can establish a query model.
type scopeQueryState uint8

const (
	scopeInactive scopeQueryState = iota
	scopeFindingModel
	scopeFoundModel
	scopeFindingReturnModel
	scopeFoundReturnModel
	scopeAmbiguous
)

func (state scopeQueryState) tracking() bool {
	return state == scopeFindingModel || state == scopeFoundModel || state == scopeFindingReturnModel
}

func (a *Analyzer) recordScopeModel(model *ResolvedType) {
	if model == nil {
		return
	}
	switch a.scopeState {
	case scopeFindingModel:
		a.scopeModel, a.scopeState = model, scopeFoundModel
	case scopeFoundModel:
		if a.scopeModel.Name != model.Name {
			a.scopeState = scopeAmbiguous
		}
	case scopeFindingReturnModel:
		if a.scopeModel.Name == model.Name {
			a.scopeState = scopeFoundReturnModel
		}
	}
}

func (a *Analyzer) recordScopedGroup(group *ast.GroupProjection) {
	if a.scopeState.tracking() && group != nil {
		a.recordScopeModel(a.types[group.Model])
	}
}

func (a *Analyzer) boundScopedModel() string {
	if a.scopeState == scopeFoundModel || a.scopeState == scopeFoundReturnModel {
		return a.scopeModel.Name
	}
	return ""
}

func (a *Analyzer) beginScopedAPI(api *ast.ApiDecl) *ResolvedType {
	if api.ReturnType == nil {
		return nil
	}
	typ := a.types[api.ReturnType.Name]
	if typ == nil || api.Body == nil || hasNamedDirective(api.Directives, "native") {
		return typ
	}
	if typ.Kind == TypeModel {
		a.scopeModel, a.scopeState = typ, scopeFindingReturnModel
	} else {
		a.scopeState = scopeFindingModel
	}
	return typ
}

func scopedQueryTerminal(method string) bool {
	switch method {
	case "find", "findFirst", "findMany", "first", "all", "sum", "avg", "min", "max", "delete", "update":
		return true
	}
	return inferred.ModelTerminalType(method) != ""
}

func (a *Analyzer) recordScopedQuery(call *ast.CallExpr, scope *Scope, declaredFunction bool) {
	if declaredFunction {
		return
	}
	var receiver ast.Expr
	switch target := call.Func.(type) {
	case *ast.Ident:
		method := target.Name
		if inferred.ModelTerminalType(method) == "" && method != "find" && method != "findFirst" && method != "findMany" {
			return
		}
		if scope.LookupReadOnly(method) != nil || len(call.Args) == 0 || call.Args[0].Name != "" {
			return
		}
		if name, ok := call.Args[0].Value.(*ast.Ident); ok {
			if symbol := scope.LookupReadOnly(name.Name); symbol != nil && symbol.Kind == SymModel && symbol.Type != nil {
				a.recordScopeModel(symbol.Type)
			}
		}
		return
	case *ast.MemberExpr:
		if target.SafeCall || target.DeclaredField || !scopedQueryTerminal(target.Field) {
			return
		}
		receiver = target.Object
	}
	if model := boundScopeQueryModel(receiver, scope); model != nil {
		a.recordScopeModel(model)
	}
}

func boundScopeQueryModel(receiver ast.Expr, scope *Scope) *ResolvedType {
	for {
		call, ok := receiver.(*ast.CallExpr)
		if !ok {
			break
		}
		member, ok := call.Func.(*ast.MemberExpr)
		if !ok || member.SafeCall || member.DeclaredField {
			return nil
		}
		switch member.Field {
		case "where", "orderBy", "limit", "offset":
			receiver = member.Object
		default:
			return nil
		}
	}
	name, ok := receiver.(*ast.Ident)
	if !ok {
		return nil
	}
	symbol := scope.LookupReadOnly(name.Name)
	if symbol == nil || symbol.Type == nil {
		return nil
	}
	if symbol.Kind == SymModel {
		return symbol.Type
	}
	if symbol.Type.Kind == TypeQueryBuilder && symbol.Type.ModelType != nil {
		return symbol.Type.ModelType
	}
	return nil
}
