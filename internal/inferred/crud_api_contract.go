package inferred

import (
	"fmt"
	"math"
	"strings"

	"github.com/light-speak/luxo/internal/defaultvalue"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// CRUDRoute is a model operation whose name can be redeclared to add route
// metadata without supplying a handler.
type CRUDRoute struct {
	Model     *ast.ModelDecl
	Operation string
}

// CRUDListModel selects the generated list for a bodyless declaration.
// A plain inferred list can supply its missing signature and pagination without
// displacing the model handler. Custom queries retain their own handler.
func (q *InferredAPI) CRUDListModel(api *ast.ApiDecl, models map[string]*ast.ModelDecl) *ast.ModelDecl {
	if !strings.HasPrefix(api.Name, "list") || len(api.Params) != 0 || api.Body != nil {
		return nil
	}
	for _, directive := range api.Directives {
		switch directive.Name {
		case "paginate", "rateLimit", "deprecated":
		default:
			return nil
		}
	}
	route := CRUDRouteInModels(api.Name, models)
	if route.Model == nil || q != nil && (q.ModelName != route.Model.Name || q.TopN != 0 || q.OrderBy != "" || len(q.Groups) != 0) {
		return nil
	}
	return route.Model
}

// CRUDRouteInModels finds an unambiguous generated route in a model catalog.
func CRUDRouteInModels(name string, models map[string]*ast.ModelDecl) CRUDRoute {
	var route CRUDRoute
	if plural, ok := strings.CutPrefix(name, "list"); ok {
		return route.matchPlural(name, plural, models)
	}
	if key, ok := strings.CutPrefix(name, "delete"); ok {
		route.ambiguousWith(name, models[key])
		return route.matchPlural(name, key, models)
	}
	for _, operation := range [...]string{"get", "create", "update"} {
		if key, ok := strings.CutPrefix(name, operation); ok {
			route.ambiguousWith(name, models[key])
			return route
		}
	}
	return route
}

func (r CRUDRoute) matchPlural(name, plural string, models map[string]*ast.ModelDecl) CRUDRoute {
	// These are candidates only. Verify each one with the model's exact
	// generated spelling and enabled operations, including plural collisions.
	for _, suffix := range [...]string{"s", "es"} {
		if stem, ok := strings.CutSuffix(plural, suffix); ok && r.ambiguousWith(name, models[stem]) {
			return CRUDRoute{}
		}
	}
	if stem, ok := strings.CutSuffix(plural, "ies"); ok && r.ambiguousWith(name, modelEndingInY(stem, models)) {
		return CRUDRoute{}
	}
	return r
}

func modelEndingInY(stem string, models map[string]*ast.ModelDecl) *ast.ModelDecl {
	var name [64]byte
	if len(stem) < len(name) {
		end := copy(name[:], stem)
		name[end] = 'y'
		return models[string(name[:end+1])]
	}
	for key, model := range models {
		if prefix, hasY := strings.CutSuffix(key, "y"); hasY && prefix == stem {
			return model
		}
	}
	return nil
}

func (r *CRUDRoute) ambiguousWith(name string, model *ast.ModelDecl) bool {
	operation := model.CRUDOperationForAPI(name)
	if operation == "" {
		return false
	}
	if r.Model != nil {
		return true
	}
	*r = CRUDRoute{Model: model, Operation: operation}
	return false
}

// CRUDContractIssue locates a declaration the generated handler cannot honor.
type CRUDContractIssue struct {
	At      token.Position
	Message string
}

// CheckCRUDContract verifies an explicit declaration on a generated route.
// It runs after handler selection and preserves registration-only directives.
func CheckCRUDContract(api *ast.ApiDecl, route CRUDRoute, isEnum func(string) bool) *CRUDContractIssue {
	if hasDirective(api.Directives, "scope") {
		return &CRUDContractIssue{At: api.Pos, Message: MissingScopeQuery(api.Name)}
	}
	for _, directive := range api.Directives {
		if directive.Name == "cache" {
			return &CRUDContractIssue{At: directive.Pos, Message: fmt.Sprintf("API '%[1]s' uses the generated CRUD handler. Provide an explicit read implementation for @cache / 接口 '%[1]s' 使用自动 CRUD 处理器。请为 @cache 提供显式的只读实现", api.Name)}
		}
		if directive.Name == "auth" {
			message := fmt.Sprintf("API '%[1]s' uses the generated CRUD handler. Declare @auth on model %[2]s or provide an explicit API implementation / 接口 '%[1]s' 使用自动 CRUD 处理器。请在模型 %[2]s 上声明 @auth，或提供显式 API 实现", api.Name, route.Model.Name)
			return &CRUDContractIssue{At: directive.Pos, Message: message}
		}
	}
	if hasDirective(api.Directives, "paginate") != (route.Operation == "list") {
		return crudContractIssue(api.Pos, api.Name, "pagination must match the model operation", "分页必须符合该模型操作")
	}
	result := route.resultType()
	if !matchesCRUDType(api.ReturnType, result) {
		at := api.Pos
		if api.ReturnType != nil {
			at = api.ReturnType.Pos
		}
		return crudContractIssue(at, api.Name, "return type must match the model operation", "返回类型必须符合该模型操作")
	}
	return checkCRUDParams(api, route, isEnum)
}

// MissingScopeQuery is shared by source analysis and generation.
func MissingScopeQuery(api string) string {
	return "@scope has no inferred query for '" + api + "'. Write a query body / 无可用推导查询，请写查询体"
}

func crudContractIssue(pos token.Position, api, reason, localized string) *CRUDContractIssue {
	return &CRUDContractIssue{At: pos, Message: fmt.Sprintf(
		"API '%s' does not match its generated CRUD contract (%s). Match the generated parameters and result or provide an explicit implementation / 接口 '%s' 的声明与自动 CRUD 契约不一致（%s）。请使用生成接口的参数和返回类型，或提供显式实现",
		api, reason, api, localized,
	)}
}

func (r CRUDRoute) resultType() ast.TypeRef {
	switch r.Operation {
	case "delete", "deleteMany":
		return ast.TypeRef{Name: "Int"}
	default:
		return ast.TypeRef{Name: r.Model.Name, IsList: r.Operation == "list"}
	}
}

type crudContractParam struct {
	name           string
	typeName       string
	list, nullable bool
	required       bool
	field          *ast.FieldDecl
}

func (r CRUDRoute) appendParams(params []crudContractParam, isEnum func(string) bool) []crudContractParam {
	switch r.Operation {
	case "list":
		return params // The common pagination directive injects page and pageSize.
	case "deleteMany":
		return append(params, r.keyParam("ids", true))
	case "get", "delete":
		return append(params, r.keyParam("id", false))
	case "update":
		params = append(params, r.keyParam("id", false))
	}
	update := r.Operation == "update"
	for _, field := range r.Model.Fields {
		if field.Type != nil && CRUDInputField(field, r.Model, isEnum(field.Type.Name), update) {
			params = append(params, crudContractParam{
				name: field.Name, typeName: field.Type.Name, list: field.Type.IsList, nullable: field.Type.Nullable,
				required: !OptionalCRUDInput(field, update), field: field,
			})
		}
	}
	return params
}

func (r CRUDRoute) keyParam(name string, list bool) crudContractParam {
	typ := "Int"
	if key := PrimaryKeyField(r.Model); key != nil {
		typ = key.Type.Name
	}
	return crudContractParam{name: name, typeName: typ, list: list, required: true}
}

func checkCRUDParams(api *ast.ApiDecl, route CRUDRoute, isEnum func(string) bool) *CRUDContractIssue {
	// Index compact descriptors instead of copying the parsed type into every map entry.
	var local [8]crudContractParam
	params := local[:0]
	if n := min(len(api.Params), len(route.Model.Fields)+1); n > cap(params) {
		params = make([]crudContractParam, 0, n)
	}
	expected := route.appendParams(params, isEnum)
	unbound := make(map[string]int, len(expected))
	for i, param := range expected {
		unbound[param.name] = i
	}
	for _, param := range api.Params {
		index, exists := unbound[param.Name]
		if !exists {
			return crudContractIssue(param.Pos, api.Name, fmt.Sprintf("parameter '%s' is not read", param.Name),
				fmt.Sprintf("处理器不会读取参数 '%s'", param.Name))
		}
		want := expected[index]
		if param.Spread || !matchesCRUDType(param.Type, ast.TypeRef{Name: want.typeName, IsList: want.list, Nullable: want.nullable}) {
			return crudContractIssue(param.Pos, api.Name, fmt.Sprintf("type of '%s' must match the model operation", param.Name),
				fmt.Sprintf("参数 '%s' 的类型必须符合该模型操作", param.Name))
		}
		if param.Default != nil && !matchesCRUDDefault(param, want.field, route.Operation) {
			return crudContractIssue(param.Pos, api.Name, fmt.Sprintf("default for '%s' is not applied by the model operation", param.Name),
				fmt.Sprintf("该模型操作不会应用参数 '%s' 的默认值", param.Name))
		}
		delete(unbound, param.Name)
	}
	for _, param := range expected {
		if _, missing := unbound[param.name]; missing && param.required {
			return crudContractIssue(api.Pos, api.Name, fmt.Sprintf("required parameter '%s' is missing", param.name),
				fmt.Sprintf("缺少必填参数 '%s'", param.name))
		}
	}
	return nil
}

func matchesCRUDType(declared *ast.TypeRef, actual ast.TypeRef) bool {
	return declared != nil && declared.Name == actual.Name && declared.IsList == actual.IsList &&
		declared.Nullable == actual.Nullable && len(declared.TypeArgs) == 0 && len(declared.Tuple) == 0
}

func matchesCRUDDefault(param *ast.ParamDecl, field *ast.FieldDecl, operation string) bool {
	if operation != "create" || field == nil || field.Default == nil {
		return false
	}
	got, gotErr := defaultvalue.Column(&ast.FieldDecl{Type: param.Type, Default: param.Default})
	expected, wantErr := defaultvalue.Column(field)
	return gotErr == nil && wantErr == nil && got == expected &&
		math.Float64bits(got.Float) == math.Float64bits(expected.Float)
}
