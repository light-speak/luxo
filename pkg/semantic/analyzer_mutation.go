package semantic

import (
	"fmt"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func mutationSetterMethod(call *ast.CallExpr) string {
	switch target := call.Func.(type) {
	case *ast.Ident:
		if target.Name == "create" || target.Name == "updateMany" {
			return target.Name
		}
	case *ast.MemberExpr:
		if target.DeclaredField || target.Object.IsListType() {
			return ""
		}
		switch target.Field {
		case "create", "update", "updateMany":
			return target.Field
		}
	}
	return ""
}

func (a *Analyzer) checkMutationSetters(call *ast.CallExpr, scope *Scope) {
	method := mutationSetterMethod(call)
	if method != "create" && method != "update" {
		return
	}
	model, arguments := a.queryModelArguments(call, scope)
	if model != nil {
		a.checkModelMutationArguments(call, model, arguments, method)
	}
}

func (a *Analyzer) queryModelArguments(call *ast.CallExpr, scope *Scope) (*ResolvedType, []*ast.NamedArg) {
	if target, ok := call.Func.(*ast.MemberExpr); ok {
		if !target.Object.IsModelType() {
			return nil, nil
		}
		model := a.types[target.Object.GetTypeTag()]
		if model == nil {
			model = a.resolveChainModelType(call, scope)
		}
		return model, call.Args
	}
	if len(call.Args) > 0 && call.Args[0].Name == "" {
		if name, ok := call.Args[0].Value.(*ast.Ident); ok {
			if symbol := scope.LookupReadOnly(name.Name); symbol != nil && symbol.Kind == SymModel {
				return symbol.Type, call.Args[1:]
			}
		}
	}
	return nil, nil
}

func (a *Analyzer) checkModelMutationArguments(call *ast.CallExpr, model *ResolvedType, args []*ast.NamedArg, method string) {
	before := len(a.errors)
	mode := updateArguments
	if method == "create" {
		mode = createArguments
	}
	a.checkDuplicateQueryArguments(args, mode)
	hasSetter := false
	for _, argument := range args {
		if !hasSetter && argument != nil && argument.Name != "" && (method == "create" || argument.Name != "where") {
			hasSetter = true
		}
		if message := a.modelMutationArgumentError(model, argument, method); message != "" {
			position := call.Pos
			if argument != nil && argument.Value != nil {
				position = argument.Value.GetPos()
			}
			a.addError(position, "%s%s", method, message)
		}
	}
	if method != "create" && !hasSetter && len(a.errors) == before {
		a.addError(call.Pos, "%s requires at least one field setter / %s 至少需要一个字段赋值", method, method)
	}
}

func (a *Analyzer) modelMutationArgumentError(model *ResolvedType, argument *ast.NamedArg, method string) string {
	if argument == nil || argument.Name == "" {
		if method == "create" {
			return " requires named field arguments / create 必须按字段名传参"
		}
		return inferred.MutationSetter(argument, inferred.MutationField{})
	}
	if argument.Name == "where" && method != "create" {
		if method == "update" {
			return " accepts only field setters; put the predicate in .where(...).update(...) / update 只接受字段赋值，条件请放入 .where(...).update(...)"
		}
		_, message := inferred.MutationArgument(argument, inferred.MutationField{})
		return message
	}
	field, message := a.mutationSetterField(model, argument.Name, method == "create")
	if message != "" {
		return message
	}
	return inferred.MutationSetter(argument, field)
}

func (a *Analyzer) mutationSetterField(model *ResolvedType, name string, create bool) (inferred.MutationField, string) {
	field := model.LookupField(name)
	if field == nil || field.Type == nil {
		return inferred.MutationField{}, ""
	}
	metadata := inferred.MutationField{TypeName: field.Type.Name, List: field.Type.IsList, Nullable: field.Type.Nullable,
		Computed: field.Computed || field.IsMethod, Relation: field.Type.Kind == TypeModel}
	if metadata.Computed || metadata.Relation {
		return metadata, ""
	}
	var generated, internal bool
	for _, directive := range field.Directives {
		switch directive {
		case "auto", "serial":
			generated = true
		case "internal":
			internal = true
		case "immutable":
			metadata.Immutable = !create
		}
	}
	if generated && create && field.Type.Kind == TypeInt {
		return metadata, fmt.Sprintf(" cannot set database-generated field '%s.%s' in create / 创建记录时不能指定数据库自增字段 '%s.%s'", model.Name, name, model.Name, name)
	}
	if generated || field.Type.Kind == TypeDateTime && (name == "createdAt" || name == "updatedAt") && a.managedOrderField(model.Name, name) {
		return metadata, " cannot set a database-managed field / 不能设置数据库管理的字段"
	}
	if internal && create {
		return metadata, " cannot set an internal field / 不能设置内部字段"
	}
	return metadata, ""
}
