package semantic

import (
	"fmt"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Built-in names alone do not imply that a storage operation exists. Resolve
// the binding first so declared functions and non-database methods stay valid.
func (a *Analyzer) checkQueryInvocation(call *ast.CallExpr, scope *Scope) {
	var method string
	switch target := call.Func.(type) {
	case *ast.Ident:
		method = target.Name
		if method == "create" {
			if model, _ := a.queryModelArguments(call, scope); model != nil {
				return
			}
		}
	case *ast.MemberExpr:
		if !isQueryWindowReceiver(target) {
			return
		}
		method = target.Field
		switch method {
		case "create":
			if modelDeclaration(target.Object, scope) != nil {
				return
			}
		case "update", "delete", "save":
			if target.Object.IsQueryBuilderType() {
				return
			}
			if modelDeclaration(target.Object, scope) == nil {
				a.checkInstanceMutationKey(target)
				return
			}
			if method != "update" {
				// Delete and save report invalid static receivers separately.
				return
			}
		case "load":
			if target.Object.IsQueryBuilderType() {
				a.addError(call.Pos, "load requires a model type, not a filtered query / load 需要模型类型，不能在已有查询上调用")
			}
			return
		}
	}
	switch method {
	case "upsert", "aggregate", "paginate", "raw":
		a.errors = append(a.errors, Error{Pos: call.Pos, Message: strings.Join([]string{
			method, " is unsupported as a query operation / 暂不支持 ", method, " 查询操作",
		}, "")})
	case "create":
		a.addError(call.Pos, "create requires a model type / create 需要模型类型")
	case "update", "delete":
		a.addError(call.Pos, "%s requires a model instance or a query builder / %s 需要模型实例或查询构建器", method, method)
	case "save":
		a.addError(call.Pos, "save requires a model instance / save 需要模型实例")
	}
}

// A conventionally named field can be queried, but only a database key
// guarantees that an instance mutation affects at most one row.
func (a *Analyzer) checkInstanceMutationKey(member *ast.MemberExpr) {
	name := member.Object.GetTypeTag()
	if !a.types[name].HasDeclaredPrimaryKey() {
		a.errors = append(a.errors, Error{Pos: member.Pos, Message: strings.Join([]string{
			member.Field, " model ", name, " requires a declared primary key (@id or @serial) / 实例写入需要为模型声明 @id 或 @serial 主键",
		}, "")})
	}
}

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
		return a.types[ast.QueryReceiverModelName(target.Object)], call.Args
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
	metadata := resolvedMutationField(field)
	if field == nil || field.Type == nil || metadata.Computed || metadata.Relation {
		return metadata, ""
	}
	immutable, restriction := mutationSetterPolicy(a.files, model.Name, name, field, create)
	metadata.Immutable = immutable
	switch restriction {
	case mutationFieldGeneratedInteger:
		return metadata, fmt.Sprintf(" cannot set database-generated field '%s.%s' in create / 创建记录时不能指定数据库自增字段 '%s.%s'", model.Name, name, model.Name, name)
	case mutationFieldManaged:
		return metadata, " cannot set a database-managed field / 不能设置数据库管理的字段"
	case mutationFieldInternal:
		return metadata, " cannot set an internal field / 不能设置内部字段"
	}
	return metadata, ""
}
