package semantic

import (
	"hash/maphash"
	"math/bits"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Member dispatch excludes lists and admits only model/query-builder receivers before this helper.
// Keep both fallbacks when inconsistent receiver metadata bypasses that dispatch.
func (a *Analyzer) rejectSaveQueryReceiver(member *ast.MemberExpr, receiver *ResolvedType, scope *Scope) bool {
	if receiver.IsList {
		return false
	}
	if receiver.Kind != TypeQueryBuilder {
		if receiver.Kind != TypeModel {
			return false
		}
		name, ok := member.Object.(*ast.Ident)
		if !ok {
			return false
		}
		symbol := scope.Lookup(name.Name)
		if symbol == nil || symbol.Kind != SymModel {
			return false
		}
	}
	a.addError(member.Pos, "save requires a model instance receiver; a model type or query builder has no field values to save / save 要求模型实例；模型类型或查询构建器没有可保存的字段值")
	return true
}

func (a *Analyzer) rejectInstanceQueryReceiver(member *ast.MemberExpr, receiver *ResolvedType, scope *Scope) bool {
	if a.callTarget() != member || receiver.Kind != TypeModel || receiver.IsList || !inferred.RequiresModelQueryReceiver(member.Field) {
		return false
	}
	if name, ok := member.Object.(*ast.Ident); ok {
		if symbol := scope.Lookup(name.Name); symbol != nil && symbol.Kind == SymModel {
			return false
		}
	}
	if field := receiver.LookupField(member.Field); field != nil && field.IsMethod {
		return false
	}
	a.addError(member.Pos, "query method '%s' requires a model type or query builder receiver", member.Field)
	return true
}

// Key on the original symbol so a parameter or local of the same name still wins.
func (a *Analyzer) valueBinding(symbol *Symbol) *Symbol {
	if first := a.firstTypeFunction; first.typ != nil {
		if symbol == first.typ {
			return first.function
		}
		if a.typeFunctions != nil {
			if fn := a.typeFunctions[symbol]; fn != nil {
				return fn
			}
		}
	}
	return symbol
}

func (a *Analyzer) isDeclaredFunctionCall(call *ast.CallExpr, scope *Scope) bool {
	name, ok := call.Func.(*ast.Ident)
	if !ok {
		return false
	}
	symbol := a.valueBinding(scope.Lookup(name.Name))
	return symbol != nil && symbol.Kind == SymFn
}

func modelDeclaration(expression ast.Expr, scope *Scope) *ResolvedType {
	name, ok := expression.(*ast.Ident)
	if !ok {
		return nil
	}
	symbol := scope.Lookup(name.Name)
	if symbol == nil || symbol.Kind != SymModel {
		return nil
	}
	return symbol.Type
}

func (a *Analyzer) checkCreateManyCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	args := call.Args
	var receiver ast.Expr
	switch target := call.Func.(type) {
	case *ast.Ident:
		if target.Name != "createMany" || scope.LookupReadOnly(target.Name) != nil {
			return nil, false
		}
		if len(args) > 0 && args[0].Name == "" {
			receiver, args = args[0].Value, args[1:]
		}
	case *ast.MemberExpr:
		if target.Field != "createMany" {
			return nil, false
		}
		if !target.SafeCall {
			receiver = target.Object
		}
	}
	model := modelDeclaration(receiver, scope)
	if model == nil {
		a.addError(call.Pos, "createMany requires a model declaration and a records list / createMany 需要模型声明与记录列表")
		return nil, true
	}
	a.setExprResolvedType(receiver, model)
	if a.inLambda {
		a.addError(call.Pos, "database query inside collection lambda is forbidden, use batch query instead / 集合 lambda 内禁止数据库查询，请使用批量查询")
	}
	a.checkCrossModuleModelCRUD(call, "createMany", model.Name)
	a.recordCacheModelRead(call, model)
	return a.checkCreateManyRecords(call, model, args, scope), true
}

func (a *Analyzer) checkCreateManyRecords(call *ast.CallExpr, model *ResolvedType, args []*ast.NamedArg, scope *Scope) *ResolvedType {
	expected := model.AsList()
	if member, ok := call.Func.(*ast.MemberExpr); ok {
		member.DeclaredField = false
		a.setExprResolvedType(member, expected)
	}
	if len(args) != 1 || args[0].Name != "" {
		if a.columnChecks&checkEncryptedColumns != 0 && len(effectiveStorageFields(expected, "encrypt")) > 0 {
			a.addError(call.Pos, "createMany with @encrypt requires one positional records argument of type [%s] / 含 @encrypt 的模型必须通过一个位置参数传入 [%s] 记录列表", expected.Name, expected.Name)
		} else {
			a.addError(call.Pos, "createMany requires one positional records argument / createMany 需要一个按位置传入的记录列表")
		}
		return expected
	}
	value := args[0].Value
	if isEmptyListExpr(value) {
		a.setExprResolvedType(value, expected)
		return expected
	}
	before := len(a.errors)
	actual := a.checkExpr(value, scope)
	if len(a.errors) != before {
		return expected
	}
	if actual != nil && sameResolvedType(expected, actual) {
		if a.columnChecks&checkInternalColumns != 0 {
			a.warnInternalCreateFields(call.Pos, model)
		}
		return expected
	}
	if actual == nil {
		a.addError(value.GetPos(), "createMany expects a non-null [%s] value / createMany 需要非空 [%s] 值", expected.Name, expected.Name)
		return expected
	}
	a.addError(value.GetPos(), "createMany expects a non-null [%s], got '%s' / createMany 需要非空 [%s]，得到 '%s'", expected.Name, formatResolvedType(actual), expected.Name, formatResolvedType(actual))
	return expected
}

func (a *Analyzer) checkQueryWhereArguments(call *ast.CallExpr, scope *Scope) {
	arguments, method, model := a.queryWhereArguments(call, scope)
	if model == nil {
		return
	}
	if method == "updateMany" {
		a.checkModelMutationArguments(call, model, arguments, method)
		return
	}
	_, index, message := inferred.QueryWhere(arguments)
	if message == "" {
		return
	}
	position := call.Pos
	if argument := arguments[index]; argument != nil && argument.Value != nil {
		position = argument.Value.GetPos()
	}
	a.addError(position, "%s%s", method, message)
}

func (a *Analyzer) queryWhereArguments(call *ast.CallExpr, scope *Scope) ([]*ast.NamedArg, string, *ResolvedType) {
	switch target := call.Func.(type) {
	case *ast.Ident:
		if inferred.ModelTerminalType(target.Name) == "" || scope.Lookup(target.Name) != nil {
			return nil, "", nil
		}
		if len(call.Args) > 0 && call.Args[0] != nil && call.Args[0].Name == "" {
			if model, ok := call.Args[0].Value.(*ast.Ident); ok {
				if symbol := scope.Lookup(model.Name); symbol != nil && symbol.Kind == SymModel {
					return call.Args[1:], target.Name, symbol.Type
				}
			}
		}
		a.addError(call.Pos, "%s requires a positional model argument", target.Name)
	case *ast.MemberExpr:
		if inferred.ModelTerminalType(target.Field) == "" || target.DeclaredField || target.Object.IsListType() {
			return nil, "", nil
		}
		if model := a.resolveChainModelType(call, scope); model != nil {
			return call.Args, target.Field, model
		}
	}
	return nil, "", nil
}

var queryArgumentHashSeed = maphash.MakeSeed()

type queryArgumentMode uint8

const (
	createArguments queryArgumentMode = iota
	updateArguments
	findArguments
)

// Updates can combine predicates. Reads can also supply multiple sort keys.
// On create, both where and order are ordinary field names.
func (a *Analyzer) checkDuplicateQueryArguments(arguments []*ast.NamedArg, mode queryArgumentMode) {
	if len(arguments) < 2 {
		return
	}
	// Keep common calls on the stack and bound probing to a half-full table.
	var local [256]int
	slots := local[:]
	if len(arguments) > len(local)/2 {
		slots = make([]int, 1<<(bits.Len(uint(len(arguments)-1))+1))
	}
	mask := uint64(len(slots) - 1)
	for position, argument := range arguments {
		if argument == nil || argument.Name == "" || argument.Value == nil {
			continue
		}
		if mode != createArguments && argument.Name == "where" || mode == findArguments && argument.Name == "order" {
			continue
		}
		index := maphash.String(queryArgumentHashSeed, argument.Name) & mask
		for slots[index] != 0 {
			previous := arguments[slots[index]-1]
			if argument.Name == previous.Name {
				a.addError(argument.Value.GetPos(), "duplicate argument '%s' / 参数 '%s' 重复", argument.Name, argument.Name)
				break
			}
			index = (index + 1) & mask
		}
		slots[index] = position + 1
	}
}

func (a *Analyzer) checkOrderByArguments(call *ast.CallExpr, resolved *ResolvedType) bool {
	if !isOrderByMethod(call) || resolved == nil || resolved.Kind != TypeQueryBuilder {
		return false
	}
	a.recordCacheModelRead(call, resolved.ModelType)
	a.checkOrderSelectors(call.Args, resolved.ModelType)
	return true
}

func (a *Analyzer) checkOrderSelectors(args []*ast.NamedArg, model *ResolvedType) {
	for _, argument := range args {
		if argument.Name != "" {
			a.addError(argument.Value.GetPos(), "orderBy expects positional fields, e.g. orderBy(id.asc) / orderBy 只接受位置参数，例如 orderBy(id.asc)")
			continue
		}
		a.checkQueryOrder(argument.Value, model)
	}
}

func (a *Analyzer) checkCRUDOrderArgument(argument *ast.NamedArg, fields, outer *Scope) {
	if argument.Name == "order" && fields != outer {
		a.checkQueryOrder(argument.Value, fields.LookupLocal("it").Type)
	}
}

func (a *Analyzer) checkScopeQueries(file *ast.File, auth *scopeAuthIndex) {
	for _, declaration := range file.Models {
		var names map[string]bool
		if len(declaration.Scopes) > 1 {
			names = make(map[string]bool, len(declaration.Scopes))
		}
		for _, scope := range declaration.Scopes {
			if names != nil {
				if names[scope.Name] {
					a.addError(scope.Pos, "duplicate scope '%[1]s' in model '%[2]s' / 模型 '%[2]s' 中的作用域 '%[1]s' 重复", scope.Name, declaration.Name)
					continue
				}
				names[scope.Name] = true
			}
			a.scopeClaims = noScopeClaims
			a.checkScopeQueryExpression(scope, a.types[declaration.Name], a.scope)
			if a.scopeClaims != noScopeClaims && len(scope.Params) == 0 {
				auth.recordScopeClaims(scopeAuthSource{scope, file, declaration, a.scopeClaims})
			}
		}
	}
}

func (a *Analyzer) checkScopeQueryExpression(scope *ast.ScopeDecl, model *ResolvedType, values *Scope) {
	var window inferredScopeWindow
	for expression := scope.Expr; expression != nil; {
		method, args, receiver, problem := inferred.ScopeQueryModifier(expression)
		if problem != "" {
			a.addError(expression.GetPos(), "%s", problem)
			return
		}
		switch method {
		case "orderBy":
			a.checkOrderSelectors(args, model)
		case "where":
			if len(args) != 0 {
				if len(scope.Params) != 0 && values == a.scope {
					values = a.callableScope(scope.Params, scope.Pos)
				}
				a.checkScopeWhereArguments(args, values, model)
			}
		case "limit", "offset":
			if !window.claim(method) {
				a.addError(expression.GetPos(), "scope query window repeats %s / 作用域查询窗口重复指定 %s", method, method)
			}
			if len(scope.Params) != 0 && values == a.scope {
				values = a.callableScope(scope.Params, scope.Pos)
			}
			value := args[0].Value
			a.checkQueryWindowValue(method, value, a.checkExpr(value, values))
		}
		expression = receiver
	}
}

func (a *Analyzer) checkScopeWhereArguments(args []*ast.NamedArg, scope *Scope, model *ResolvedType) {
	previous := a.inScopeWhere
	a.inScopeWhere = true
	for _, arg := range args {
		if arg.Name != "" {
			a.checkNamedWhereArgument(arg, scope, model)
		} else {
			// Scope columns come directly from the model, without building
			// a second symbol table for all its fields.
			a.checkWhereArgument(arg.Value, nil, scope, model)
		}
	}
	a.inScopeWhere = previous
}

func (a *Analyzer) checkNamedWhereArgument(arg *ast.NamedArg, scope *Scope, model *ResolvedType) *ResolvedType {
	if a.columnChecks&checkEncryptedColumns != 0 && model != nil {
		a.rejectEncryptedColumn(model.LookupField(arg.Name), arg.Value.GetPos(), "where")
	}
	actual := a.checkExpr(arg.Value, scope)
	a.checkFilterField(model, arg.Name, arg.Value, actual)
	return actual
}

func (a *Analyzer) checkQueryOrder(expression ast.Expr, model *ResolvedType) {
	if model == nil || model.Kind != TypeModel {
		return
	}
	name, _, alternate := inferred.ParseOrderExpression(expression)
	if name != "" {
		field := model.LookupField(name)
		if alternate != "" && !field.IsStoredQueryColumn() {
			name = alternate
			field = model.LookupField(name)
		}
		if field != nil {
			if field.IsStoredQueryColumn() {
				a.rejectEncryptedColumn(field, expression.GetPos(), "order")
				return
			}
		} else if a.managedOrderField(model.Name, name) {
			return
		}
	}
	a.addError(expression.GetPos(), "order requires a stored field of model '%s' with optional .asc/.desc / 排序需要当前模型的持久字段，可选 .asc/.desc", model.Name)
}

// Managed timestamps have database columns without declared wire fields. Only
// these missing names need a declaration lookup; normal fields use their type.
func (a *Analyzer) managedOrderField(model, name string) bool {
	return managedOrderFieldIn(a.files, model, name)
}

func managedOrderFieldIn(files []*ast.File, model, name string) bool {
	if name != "createdAt" && name != "updatedAt" && name != "deletedAt" {
		return false
	}
	for _, file := range files {
		for _, declaration := range file.Models {
			if declaration.Name == model {
				return inferred.ManagedTimestampName(declaration, name) != ""
			}
		}
	}
	return false
}

func (a *Analyzer) checkQueryArgument(call *ast.CallExpr, argument *ast.NamedArg, scope, outer *Scope, callType, queryModel *ResolvedType, isCRUD bool) *ResolvedType {
	member, ok := call.Func.(*ast.MemberExpr)
	if ok && member.Field == "where" && callType != nil && callType.Kind == TypeQueryBuilder {
		if argument.Name != "" {
			return a.checkNamedWhereArgument(argument, outer, callType.ModelType)
		}
		return a.checkWhereArgument(argument.Value, scope, outer, callType.ModelType)
	}
	if argument.Name == "where" && isCRUD && queryModel != nil && scope != outer {
		return a.checkWhereArgument(argument.Value, scope, outer, queryModel)
	}
	return a.checkExpr(argument.Value, scope)
}

func (a *Analyzer) checkWhereArgument(expression ast.Expr, fields, outer *Scope, model *ResolvedType) *ResolvedType {
	parameter := "it"
	if lambda, ok := expression.(*ast.LambdaExpr); ok {
		expression, parameter = lambda.SingleExpression()
		if expression == nil {
			a.addError(lambda.Pos, "where requires a single predicate expression / where 需要单个条件表达式")
			return nil
		}
		if fields != nil {
			// Inline predicates use an injected symbol table. Scope predicates
			// may also bind independent queries in the enclosing caller.
			row := fields.LookupLocal(parameter)
			if fields == outer || row == nil || row.Kind != SymVariable || row.Type != model {
				fields = fields.Child()
				fields.Define(&Symbol{Name: parameter, Kind: SymVariable, Type: model})
			}
			a.rejectPredicateQueries(lambda.Body, fields)
		}
	}
	values := queryValueScope{parent: outer, parameter: parameter, model: model}
	previous := a.inLambda
	a.inLambda = previous || fields != nil
	result := a.checkWhereExpression(expression, fields, &values)
	a.inLambda = previous
	a.checkWhereMembership(expression, parameter, model)
	if result != nil && !result.IsNonNullBoolean() {
		a.addError(expression.GetPos(), "where predicate must return non-null Boolean / where 条件必须返回非空 Boolean")
	}
	return result
}

// Simple constants and other identifiers cannot reference the query row. Only
// complex values need the guarded child; never mutate caller-owned bindings.
type queryValueScope struct {
	parent    *Scope
	parameter string
	model     *ResolvedType
	guarded   *Scope
}

func (s *queryValueScope) forExpr(expr ast.Expr) *Scope {
	switch value := expr.(type) {
	case *ast.Literal:
		return s.parent
	case *ast.Ident:
		if value.Name != s.parameter {
			return s.parent
		}
	}
	if s.guarded == nil {
		referencesRow := false
		ast.WalkExpr(expr, func(expression ast.Expr) {
			if identifier, ok := expression.(*ast.Ident); ok && identifier.Name == s.parameter {
				referencesRow = true
			}
		})
		if !referencesRow {
			return s.parent
		}
		s.guarded = s.parent.Child()
		s.guarded.Define(&Symbol{Name: s.parameter, Kind: SymQueryRow, Type: s.model})
	}
	return s.guarded
}

func (a *Analyzer) checkWhereExpression(expression ast.Expr, fields *Scope, values *queryValueScope) *ResolvedType {
	if unary, ok := expression.(*ast.UnaryExpr); ok && unary.Op == "!" {
		resolved := a.checkBooleanNegation(a.checkWhereExpression(unary.Value, fields, values), unary.Pos)
		a.setExprResolvedType(unary, resolved)
		return resolved
	}
	if call, ok := expression.(*ast.CallExpr); ok {
		if result, handled := a.checkWhereStringCall(call, fields, values); handled {
			return result
		}
	}
	binary, ok := expression.(*ast.BinaryExpr)
	if !ok {
		return a.checkWhereValue(expression, fields, values)
	}
	var left, right *ResolvedType
	if binary.Op == "&&" || binary.Op == "||" {
		left = a.checkWhereExpression(binary.Left, fields, values)
		right = a.checkWhereExpression(binary.Right, fields, values)
	} else {
		if !isColumnComparison(binary.Op) {
			return a.checkExpr(expression, values.forExpr(expression))
		}
		left = a.checkPredicateColumn(binary.Left, fields, values)
		right = a.checkExpr(binary.Right, values.forExpr(binary.Right))
	}
	resolved := a.checkWhereBinary(binary, left, right)
	if resolved != nil {
		a.setExprResolvedType(expression, resolved)
	}
	return resolved
}

func isColumnComparison(op string) bool {
	switch op {
	case "==", "!=", ">", ">=", "<", "<=", "in":
		return true
	}
	return false
}

func (a *Analyzer) checkPredicateColumn(expr ast.Expr, fields *Scope, values *queryValueScope) *ResolvedType {
	name := inferred.PredicateField(expr, values.parameter)
	if name == "" || values.model == nil {
		// Keep diagnostics from inside an invalid operand, such as decimal arithmetic.
		if fields != nil {
			a.checkExpr(expr, fields)
		}
		a.addError(expr.GetPos(), "predicate requires a stored column on the left / 查询比较左侧需要当前行的存储列")
		return nil
	}
	field := values.model.LookupField(name)
	if field == nil {
		if typ := a.managedQueryColumn(values.model.Name, name); typ != nil {
			a.setExprResolvedType(expr, typ)
			return typ
		}
		a.addError(expr.GetPos(), "undefined filter field '%[1]s' on '%[2]s' / 模型 '%[2]s' 没有筛选字段 '%[1]s'", name, values.model.Name)
		return nil
	}
	a.rejectEncryptedColumn(field, expr.GetPos(), "where")
	if !field.IsStoredQueryColumn() || field.Type.IsList {
		a.addError(expr.GetPos(), "predicate requires a stored scalar field / 查询条件需要已存储的标量字段")
		return nil
	}
	return a.recordWhereColumn(expr, fields, field, values.model)
}

// A validated SQL column binds directly to the model, including bare it and
// it.field. The two forms remain distinct when the model has a field named it.
func (a *Analyzer) recordWhereColumn(expr ast.Expr, fields *Scope, field *FieldInfo, model *ResolvedType) *ResolvedType {
	resolved := field.Type
	if fields != nil {
		switch value := expr.(type) {
		case *ast.Ident:
			value.NarrowedTag = false
		case *ast.MemberExpr:
			resolved = a.recordWhereColumnMember(value, model, resolved)
		}
	}
	a.setExprResolvedType(expr, resolved)
	return resolved
}

func (a *Analyzer) recordWhereColumnMember(member *ast.MemberExpr, model, resolved *ResolvedType) *ResolvedType {
	if row, ok := member.Object.(*ast.Ident); ok {
		row.NarrowedTag = false
		a.setExprResolvedType(row, model)
	}
	member.DeclaredField = true
	member.EnumConstant = false
	member.SealedConstructor = false
	member.ValueNullable = resolved.Nullable
	a.checkExtendFieldVisibility(member, model)
	if member.SafeCall {
		a.warnRedundantSafeCall(member, model)
		return resolved.AsNullable()
	}
	return resolved
}

// SQL column equality is independent of ordinary value equality. The database
// compares binary data and JSON, and applies SQL NULL semantics.
func (a *Analyzer) checkWhereBinary(binary *ast.BinaryExpr, left, right *ResolvedType) *ResolvedType {
	if (binary.Op == "==" || binary.Op == "!=") && left != nil && isBinaryOrJSONColumn(left) {
		if !sqlFilterComparable(left, right) {
			actual := formatResolvedType(right)
			a.addError(binary.Right.GetPos(), "operator '%[1]s' cannot compare incompatible types '%[2]s' and '%[3]s' / 运算符 '%[1]s' 不能比较不兼容类型 '%[2]s' 与 '%[3]s'", binary.Op, left.Name, actual)
		}
		return a.types["Boolean"]
	}
	return a.checkBinaryOp(binary.Op, left, right, binary.Pos, sqlComparison)
}

func (a *Analyzer) checkWhereValue(expression ast.Expr, fields *Scope, values *queryValueScope) *ResolvedType {
	if field := membershipField(expression, values.parameter, values.model); field != nil {
		a.rejectEncryptedColumn(field, expression.GetPos(), "where")
		if !groupScalarField(field) {
			a.addError(expression.GetPos(), "predicate requires a stored scalar field / 查询条件需要已存储的标量字段")
			return nil
		}
		resolved := a.recordWhereColumn(expression, fields, field, values.model)
		if resolved.Kind == TypeBool && resolved.Nullable {
			// A bare Boolean column denotes a SQL truth condition.
			return a.types["Boolean"]
		}
		return resolved
	}
	return a.checkExpr(expression, values.forExpr(expression))
}

func isWhereStringPredicate(method string) bool {
	return method == "contains" || method == "startsWith" || method == "endsWith"
}

func (a *Analyzer) checkWhereStringCall(call *ast.CallExpr, fields *Scope, values *queryValueScope) (*ResolvedType, bool) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || !isWhereStringPredicate(member.Field) {
		return nil, false
	}
	field := membershipField(member.Object, values.parameter, values.model)
	if field == nil || !groupScalarField(field) || field.Type.Kind != TypeString {
		a.addError(call.Pos, "string predicate requires a stored String field / 字符串条件需要已存储的 String 字段")
		return nil, true
	}
	a.rejectEncryptedColumn(field, member.Object.GetPos(), "where")
	// SQL predicates inspect nullable columns; they do not dereference Go values.
	a.recordWhereColumn(member.Object, fields, field, values.model)
	a.warnStringContains(member, field.Type)
	result := a.types["Boolean"]
	a.setExprResolvedType(member, result)
	if len(call.Args) != 1 || call.Args[0].Name != "" {
		a.addError(call.Pos, "string predicate requires one unnamed String argument / 字符串条件需要一个未命名 String 参数")
		return nil, true
	}
	argument := call.Args[0].Value
	actual := a.checkExpr(argument, values.forExpr(argument))
	if actual == nil || actual.Kind != TypeString || actual.IsList || actual.Nullable {
		a.addError(argument.GetPos(), "string predicate requires a non-null String value / 字符串条件需要非空 String 值")
	}
	a.setExprResolvedType(call, result)
	return result, true
}

// Aggregate methods are valid inside group projections but nested database
// queries cannot be used as a row predicate's expression.
func (a *Analyzer) rejectPredicateQueries(body *ast.Block, scope *Scope) {
	ast.WalkExprs(body, func(expression ast.Expr) {
		call, ok := expression.(*ast.CallExpr)
		if !ok {
			return
		}
		if member, ok := call.Func.(*ast.MemberExpr); ok && isQueryMethod(member.Field) {
			if a.resolveModelFromExpr(member.Object, scope) != nil {
				a.addError(call.Pos, "database query inside query predicate is forbidden / 查询条件内禁止数据库查询")
			}
		}
	})
}
