package semantic

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func (a *Analyzer) validateEncryptionField(field *ast.FieldDecl, storedModel bool) {
	if !storedModel || field.Computed != nil {
		a.addError(field.Pos, "@encrypt requires a field declared on a persisted model / @encrypt 只能用于持久化模型中声明的字段")
		return
	}
	if field.Type == nil || field.Type.IsList || field.Type.Name != "String" {
		a.addError(field.Pos, "@encrypt can only be used on String or String? scalars / @encrypt 只支持 String 或 String? 标量")
		return
	}
	a.hasEncryptedFields = true
	seen := false
	for _, directive := range field.Directives {
		switch directive.Name {
		case "encrypt":
			if seen {
				a.addError(directive.Pos, "duplicate @encrypt directive / @encrypt 不能重复声明")
			}
			seen = true
		case "id", "auto", "serial", "hash", "unique", "index", "brin", "search", "sortable", "filterable",
			"varchar", "length", "bigint", "smallint", "decimal", "uuid", "inet", "point", "date", "time", "vector", "upload":
			a.addError(directive.Pos, "@encrypt cannot be combined with @%s / @encrypt 不能与 @%s 并用", directive.Name, directive.Name)
		}
	}
}

func (a *Analyzer) validateEncryptedModelConstraints(model *ast.ModelDecl) {
	// Explicit keys were checked on their declarations. The conventional id
	// needs the effective model to know whether another key takes precedence.
	if key := a.types[model.Name].LookupField("id"); key != nil && key.encrypted && inferred.PrimaryKeyName(model) == "id" {
		a.addError(key.Pos, "@encrypt field '%s.%s' cannot be the primary key / @encrypt 字段 '%s.%s' 不能用作主键",
			model.Name, key.Name, model.Name, key.Name)
	}
	for _, directive := range model.Directives {
		if directive.Name == "index" || directive.Name == "unique" {
			for _, arg := range directive.Args {
				a.checkEncryptedIndexArgument(model, arg.Value)
			}
		}
	}
}

func (a *Analyzer) checkEncryptedIndexArgument(model *ast.ModelDecl, value ast.Expr) {
	if list, ok := value.(*ast.ListExpr); ok {
		for _, item := range list.Items {
			a.checkEncryptedIndexArgument(model, item)
		}
		return
	}
	name := authOwnershipName(value)
	if field := findModelField(model, name); field != nil && hasModelDirective(field.Directives, "encrypt") {
		a.addError(value.GetPos(), "@encrypt field '%s.%s' cannot be part of a database index / @encrypt 字段 '%s.%s' 不能用于数据库索引",
			model.Name, name, model.Name, name)
	}
}

func (a *Analyzer) rejectEncryptedColumn(field *FieldInfo, pos token.Position, operation string) bool {
	if field == nil || !field.encrypted {
		return false
	}
	a.addError(pos, "@encrypt field '%s' cannot be used in %s / @encrypt 字段 '%s' 不能用于该数据库操作",
		field.Name, operation, field.Name)
	return true
}

// Only typed mutation paths can guarantee preparation before SQL. Model.create
// and instance or filtered updates enter those paths. Function-style aliases,
// unfiltered Model.update, upsert and createMany have no such lowering.
func unsupportedStorageWrite(method string, call *ast.CallExpr, scope *Scope) bool {
	switch method {
	case "createMany", "upsert":
		return true
	case "create", "update":
		member, ok := call.Func.(*ast.MemberExpr)
		if !ok {
			return true
		}
		receiver, plain := member.Object.(*ast.Ident)
		var modelReceiver bool
		if plain {
			sym := scope.LookupReadOnly(receiver.Name)
			modelReceiver = sym != nil && sym.Kind == SymModel
		}
		if method == "create" {
			return !modelReceiver
		}
		return modelReceiver
	}
	return false
}

func (a *Analyzer) checkEncryptedDatabaseCall(call *ast.CallExpr, scope *Scope) {
	var method string
	switch target := call.Func.(type) {
	case *ast.MemberExpr:
		if target.DeclaredField || target.Object.IsListType() {
			return
		}
		method = target.Field
	case *ast.Ident:
		if scope.LookupReadOnly(target.Name) != nil {
			return
		}
		method = target.Name
	}
	read := method == "find" || method == "findMany" || method == "findFirst"
	if !read && !unsupportedStorageWrite(method, call, scope) {
		return
	}
	args := call.Args
	model := a.resolveChainModelType(call, scope)
	if model == nil && len(args) > 0 {
		if _, direct := call.Func.(*ast.Ident); direct {
			if name, ok := args[0].Value.(*ast.Ident); ok {
				if symbol := scope.LookupReadOnly(name.Name); symbol != nil && symbol.Kind == SymModel {
					model, args = symbol.Type, args[1:]
				}
			}
		}
	}
	if model == nil {
		return
	}
	if !read {
		if len(effectiveStorageFields(model, "encrypt")) > 0 {
			a.addError(call.Pos, "%s is unavailable in this form on %s with @encrypt; use Model.create(...), a filtered update or the generated Go CreateMany builder / 含 @encrypt 的模型不支持这种写法，请用模型创建、带条件的更新或生成的 Go 批量创建构建器", method, model.Name)
		}
		return
	}
	for _, arg := range args {
		switch arg.Name {
		case "", "where", "order", "limit", "offset":
		default:
			a.rejectEncryptedColumn(model.LookupField(arg.Name), arg.Value.GetPos(), "find filter")
		}
	}
}

func (a *Analyzer) checkEncryptedScopePredicate(arg *ast.NamedArg, model *ResolvedType) {
	if arg.Name != "" {
		a.rejectEncryptedColumn(model.LookupField(arg.Name), arg.Value.GetPos(), "scope where")
		return
	}
	value, parameter := arg.Value, "it"
	if lambda, ok := value.(*ast.LambdaExpr); ok {
		value, parameter = lambda.SingleExpression()
	}
	a.checkEncryptedScopeExpression(value, parameter, model)
}

func (a *Analyzer) checkEncryptedScopeExpression(value ast.Expr, parameter string, model *ResolvedType) {
	switch expr := value.(type) {
	case *ast.BinaryExpr:
		switch expr.Op {
		case "&&", "||":
			a.checkEncryptedScopeExpression(expr.Left, parameter, model)
			a.checkEncryptedScopeExpression(expr.Right, parameter, model)
			return
		default:
			value = expr.Left
		}
	case *ast.UnaryExpr:
		if expr.Op == "!" {
			a.checkEncryptedScopeExpression(expr.Value, parameter, model)
		}
		return
	case *ast.CallExpr:
		if member, ok := expr.Func.(*ast.MemberExpr); ok {
			value = member.Object
		}
	}
	if value != nil {
		a.rejectEncryptedColumn(membershipField(value, parameter, model), value.GetPos(), "scope where")
	}
}

func (a *Analyzer) checkEncryptedInferredFields(api *ast.ApiDecl, query *inferred.InferredAPI) {
	model := a.types[query.ModelName]
	if model == nil {
		return
	}
	for _, group := range query.Groups {
		for _, clause := range group.Clauses {
			if a.rejectEncryptedColumn(model.LookupField(clause.Field), api.Pos, "inferred API filter") {
				return
			}
		}
	}
	if query.OrderBy != "" {
		a.rejectEncryptedColumn(model.LookupField(query.OrderBy), api.Pos, "inferred API order")
	}
}

// Embedded projections read the column directly. They cannot rely on the
// owner's response writer to omit, authorize or mask a decrypted value.
func (a *Analyzer) validateEncryptedProjection(model string, field *ast.FieldDecl, owner *FieldInfo) {
	for _, name := range owner.Directives {
		switch name {
		case "hidden", "internal", "visible", "mask":
			a.addError(field.Pos,
				"cannot project @encrypt field '%s.%s' with @%s across modules; expose a safe result from the owner / 不能跨模块投影带 @%s 的 @encrypt 字段 '%s.%s'，请由所属模块提供可公开的结果",
				model, field.Name, name, name, model, field.Name)
			return
		}
	}
}
