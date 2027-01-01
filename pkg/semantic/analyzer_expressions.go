package semantic

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func (a *Analyzer) checkExpr(expr ast.Expr, scope *Scope) *ResolvedType {
	if expr == nil {
		return nil
	}

	var resolved *ResolvedType
	switch e := expr.(type) {
	case *ast.Literal:
		resolved = a.checkLiteralExpr(e)
	case *ast.Ident:
		resolved = a.nominalValueType(a.checkIdentExpr(e, scope, valueUse))
	case *ast.MemberExpr:
		e.EnumConstant = false
		e.DeclaredField = false
		e.SealedConstructor = false
		resolved = a.checkMemberExpr(e, scope)
		if resolved != nil {
			e.EnumConstant = isEnumDeclarationMember(e, resolved, scope)
			e.ValueNullable = resolved.Nullable
			if e.SafeCall && a.callTarget() != e && resolved.Kind != TypeQueryBuilder {
				resolved = resolved.AsNullable()
			}
		} else if a.inScopeWhere {
			e.ValueNullable = false
		}
	case *ast.CallExpr:
		resolved = a.checkCallExpr(e, scope)
		if member, ok := e.Func.(*ast.MemberExpr); ok && member.SafeCall && resolved != nil && resolved.Kind != TypeQueryBuilder {
			member.ValueNullable = resolved.Nullable
			resolved = resolved.AsNullable()
		}
	case *ast.BinaryExpr:
		resolved = a.checkBinaryExpr(e, scope)
	case *ast.UnaryExpr:
		resolved = a.checkUnaryExpr(e, scope)
	case *ast.ElvisExpr:
		resolved = a.checkElvisExpr(e, scope)
	case *ast.WhenExpr:
		resolved = a.checkWhenExpr(e, scope)
	case *ast.LambdaExpr:
		resolved = a.checkLambdaExpr(e, scope)
	default:
		resolved = a.checkCompositeExpr(expr, scope)
	}

	a.recordCheckedExpression(expr, resolved)
	return resolved
}

type identifierUse uint8

const (
	valueUse identifierUse = iota
	memberReceiver
)

// Only a lexical identifier can carry a payload view into a member or alias.
func (a *Analyzer) checkExprBinding(expr ast.Expr, scope *Scope, use identifierUse) (resolved, binding *ResolvedType) {
	if ident, ok := expr.(*ast.Ident); ok {
		binding = a.checkIdentExpr(ident, scope, use)
		resolved = a.nominalValueType(binding)
		a.recordCheckedExpression(ident, resolved)
		return resolved, binding
	}
	return a.checkExpr(expr, scope), nil
}

// Write the nominal type tag used by codegen, then check its value constraints.
func (a *Analyzer) recordCheckedExpression(expr ast.Expr, resolved *ResolvedType) {
	if resolved != nil {
		a.setExprResolvedType(expr, resolved)
		if !resolved.Nullable && !resolved.IsList {
			switch resolved.Kind {
			case TypeInt, TypeDuration:
				a.checkIntegerConstant(expr)
			}
		}
		if resolved.Kind == TypeGeneric && resolved.Name == "Result" && expr != a.callTarget() && expr != a.resultOperand {
			a.addError(expr.GetPos(), "Result<T> must be consumed directly with '?' / Result<T> 必须直接使用 '?' 解包")
		}
	} else if a.inScopeWhere || expr.IsQueryBuilderType() {
		expr.SetTypeMetadata("", false, false, false, false)
		if a.inScopeWhere {
			delete(a.genericExprTypes, expr)
		}
	}
}

// checkCompositeExpr handles composite expression types (list, object, range, transaction, template).
func (a *Analyzer) checkCompositeExpr(expr ast.Expr, scope *Scope) (resolved *ResolvedType) {
	switch e := expr.(type) {
	case *ast.ListExpr:
		resolved = a.checkListExpr(e, scope)
	case *ast.ObjectExpr:
		resolved = a.checkObjectExpr(e, scope)
	case *ast.RangeExpr:
		resolved = a.checkRangeExpr(e, scope)
	case *ast.TransactionExpr:
		resolved = a.checkTransactionBlock(e.Body, scope, e.Pos, true)
	case *ast.TemplateString:
		resolved = a.checkTemplateString(e, scope)
	case *ast.YieldExpr:
		resolved = a.checkExpr(e.Value, scope)
		if a.rejectQueryBuilderResult(e.Pos, resolved) {
			return nil
		}
	case *ast.AsyncExpr:
		resolved = a.checkAsyncExpr(e, scope)
	case *ast.AwaitExpr:
		resolved = a.checkAwaitExpr(e, scope)
	case *ast.ForStmt:
		startErrors := len(a.errors)
		resolved = a.checkForBody(e, scope, true)
		if isVoidResult(resolved) || resolved == nil && len(a.errors) == startErrors {
			a.addError(e.Pos, "for expression must produce a value / for 值表达式必须产生结果")
		}
	}
	return resolved
}

func (a *Analyzer) checkListExpr(e *ast.ListExpr, scope *Scope) *ResolvedType {
	if len(e.Items) == 0 {
		return &ResolvedType{Kind: TypeUnknown, IsList: true}
	}

	var elementType *ResolvedType
	for _, item := range e.Items {
		actual := a.checkExpr(item, scope)
		// Every expression still needs its own diagnostics and type tags.
		// Only models need a value check beyond the already accepted type.
		if actual == nil || actual == elementType && actual.Kind != TypeModel {
			continue
		}
		if isVoidResult(actual) {
			a.addError(item.GetPos(), "void operation cannot be a list element / 无返回值操作不能作为列表元素")
			continue
		}
		if actual.Kind == TypeQueryBuilder {
			a.addError(item.GetPos(), "query builder cannot be a list element / 查询构建器不能作为列表元素")
			continue
		}
		if actual.Kind == TypeUnknown && actual.Name == "null" {
			a.addError(item.GetPos(), "list elements cannot be null / 列表元素不能为 null")
			continue
		}
		if !a.checkListElement(item, actual) {
			continue
		}
		if elementType == nil {
			elementType = actual
			continue
		}
		if !sameResolvedType(elementType, actual) {
			if conflictingModelChannelABI(elementType, actual) {
				a.addError(item.GetPos(), "list elements use incompatible Go model channel payload representations / 列表元素的 Go 模型通道载荷表示不兼容")
				continue
			}
			a.addError(item.GetPos(), "list element type mismatch: expected '%s', got '%s' / 列表元素类型不匹配：需要 '%s'，得到 '%s'",
				formatResolvedType(elementType), formatResolvedType(actual),
				formatResolvedType(elementType), formatResolvedType(actual))
		}
	}
	if elementType == nil {
		return &ResolvedType{Kind: TypeUnknown, IsList: true}
	}
	result := cloneResolvedType(elementType)
	result.IsList = true
	result.Nullable = false
	return result
}

func (a *Analyzer) checkListElement(value ast.Expr, typ *ResolvedType) bool {
	if typ.Kind != TypeModel {
		if typ.Nullable || typ.IsList {
			a.addError(value.GetPos(), "list elements must be non-null single values, got '%[1]s' / 列表元素必须是单个非空值，得到 '%[1]s'", formatResolvedType(typ))
			return false
		}
		return true
	}
	if typ.Nullable || typ.IsList {
		a.addError(value.GetPos(), "model list elements must be non-null model values, got '%s' / 模型列表元素必须是非空模型值，得到 '%s'", formatResolvedType(typ), formatResolvedType(typ))
		return false
	}
	return true
}

func (a *Analyzer) setExprResolvedType(expr ast.Expr, resolved *ResolvedType) {
	if expr == nil || resolved == nil {
		return
	}
	setExprTypeTags(expr, resolved)
	// Result is a transient error ABI; only its unwrapped value reaches codegen.
	if len(resolved.TypeArgs) > 0 && resolved.Name != "Result" {
		if a.genericExprTypes == nil {
			a.genericExprTypes = make(map[ast.Expr]*ResolvedType)
		}
		a.genericExprTypes[expr] = resolved
	} else if a.genericExprTypes != nil {
		delete(a.genericExprTypes, expr)
	}
}

func setExprTypeTags(expr ast.Expr, resolved *ResolvedType) {
	if resolved.Kind == TypeQueryBuilder {
		expr.SetQueryBuilderTypeMetadata(resolved.Name, resolved.Nullable, resolved.IsList)
		return
	}
	expr.SetTypeMetadata(resolved.Name, resolved.Nullable, resolved.IsList,
		resolved.Kind == TypeModel, resolved.Kind == TypeEnum)
}

func isEmptyListExpr(expr ast.Expr) bool {
	list, ok := expr.(*ast.ListExpr)
	return ok && len(list.Items) == 0
}

func cloneResolvedType(typ *ResolvedType) *ResolvedType {
	if typ == nil {
		return nil
	}
	result := *typ
	return &result
}

func collectionElementType(collection *ResolvedType) *ResolvedType {
	if collection == nil {
		return nil
	}
	if collection.Kind == TypeGeneric && collection.Name == "Channel" && len(collection.TypeArgs) > 0 {
		return cloneResolvedType(collection.TypeArgs[0])
	}
	if !collection.IsList {
		return nil
	}
	result := cloneResolvedType(collection)
	result.IsList = false
	result.Nullable = false
	return result
}

func sameResolvedType(left, right *ResolvedType) bool {
	if left == nil || right == nil {
		return true
	}
	return left.Nullable == right.Nullable && sameResolvedTypeIgnoringNullability(left, right)
}

func sameResolvedTypeIgnoringNullability(left, right *ResolvedType) bool {
	return left.Name == right.Name && left.Kind == right.Kind && left.IsList == right.IsList &&
		left.legacyModelChannel == right.legacyModelChannel &&
		typeArgsMatch(left.TypeArgs, right.TypeArgs)
}

func (a *Analyzer) inferForExprType(body *ast.Block, required bool) *ResolvedType {
	var yieldType *ResolvedType
	hasYield := false
	ast.WalkYields(body, func(yieldExpr *ast.YieldExpr) {
		hasYield = true
		actual := a.resolvedExprType(yieldExpr.Value)
		// The operand retains its type after the yield itself was rejected.
		if actual == nil || actual.Kind == TypeQueryBuilder || actual.Kind == TypeUnknown && actual.Name == "null" {
			return
		}
		if yieldType == nil {
			yieldType = actual
			return
		}
		if !sameResolvedType(yieldType, actual) {
			a.addError(yieldExpr.GetPos(), "yield type mismatch: expected '%s', got '%s' / yield 类型不匹配：需要 '%s'，得到 '%s'",
				formatResolvedType(yieldType), formatResolvedType(actual),
				formatResolvedType(yieldType), formatResolvedType(actual))
		}
	})
	if hasYield {
		if yieldType == nil {
			return nil
		}
		result := cloneResolvedType(yieldType)
		result.Nullable = true
		result.IsList = false
		return result
	}

	if !required {
		return nil
	}
	value := blockResultExpr(body)
	actual := a.resolvedExprType(value)
	if actual == nil || a.rejectQueryBuilderResult(value.GetPos(), actual) || !a.checkListElement(value, actual) {
		return nil
	}
	result := cloneResolvedType(actual)
	result.IsList = true
	result.Nullable = false
	return result
}

func blockResultExpr(body *ast.Block) ast.Expr {
	if body == nil || len(body.Stmts) == 0 {
		return nil
	}
	switch stmt := body.Stmts[len(body.Stmts)-1].(type) {
	case *ast.ExprStmt:
		return stmt.Expr
	case *ast.ReturnStmt:
		return stmt.Value
	default:
		return nil
	}
}

func (a *Analyzer) resolvedExprType(expr ast.Expr) *ResolvedType {
	if expr == nil {
		return nil
	}
	tag := expr.GetTypeTag()
	if tag == "" {
		return nil
	}
	if tag == "Void" && hasNoAwaitResult(expr) {
		return a.voidResultType()
	}
	if generic := a.genericExprTypes[expr]; generic != nil {
		return generic
	}
	if expr.IsQueryBuilderType() {
		model := a.types[ast.QueryReceiverModelName(expr)]
		if model == nil || model.Kind != TypeModel {
			return nil
		}
		builder := queryBuilderType(tag, model)
		builder.Nullable = expr.IsNullable()
		return builder
	}
	base := a.types[tag]
	if base == nil {
		base = &ResolvedType{Kind: TypeUnknown, Name: tag}
	}
	nullable := expr.IsNullable()
	isList := expr.IsListType()
	if base.Nullable == nullable && base.IsList == isList {
		return base
	}
	result := cloneResolvedType(base)
	result.Nullable = nullable
	result.IsList = isList
	return result
}

func (a *Analyzer) checkObjectExpr(e *ast.ObjectExpr, scope *Scope) *ResolvedType {
	if e.TypeName == "" {
		a.checkObjectExprValues(e.Fields, scope)
		return nil
	}

	typ, ok := a.types[e.TypeName]
	if !ok {
		a.checkObjectExprValues(e.Fields, scope)
		a.addErrorWithSuggestion(e.Pos, unknownTypeError, e.TypeName, "unknown type '%s' / 未知类型 '%s'", e.TypeName, e.TypeName)
		return nil
	}
	if a.isBuiltinIdentityDataType(typ) {
		a.reportIdentityDataType(e.Pos)
		a.checkObjectExprValues(e.Fields, scope)
		return nil
	}
	if a.genericConstructorType(typ) {
		a.requireConstructorTypeArguments(e.TypeName, e, e.Fields, scope)
		return nil
	}
	if typ.Kind == TypeSealed {
		a.rejectSealedConstructor(e, e.TypeName, e.Fields, scope)
		return nil
	}
	if typ.Kind != TypeModel && typ.Kind != TypeCustom {
		a.addError(e.Pos, "type '%[1]s' cannot be constructed with an object literal / 类型 '%[1]s' 不能使用对象字面量构造", e.TypeName)
		a.checkObjectExprValues(e.Fields, scope)
		return nil
	}
	if a.moduleMap != nil && a.currentFile != nil {
		if mi := a.moduleMap[a.currentFile.Name]; mi != nil {
			a.checkNameVisibility(e.TypeName, mi, e.Pos)
		}
	}
	a.validateObjectExprFields(e, typ, scope)
	return typ.AsNonNull()
}

func (a *Analyzer) checkObjectExprValues(fields []*ast.NamedArg, scope *Scope) {
	for _, field := range fields {
		if field != nil {
			a.checkExpr(field.Value, scope)
		}
	}
}

func (a *Analyzer) validateObjectExprFields(e *ast.ObjectExpr, typ *ResolvedType, scope *Scope) map[string]bool {
	provided := make(map[string]bool, len(e.Fields))
	for _, value := range e.Fields {
		if value == nil {
			a.addError(e.Pos, "object field entry requires a name and value / 对象字段项需要名称和值")
			continue
		}
		pos := e.Pos
		if value.Value != nil {
			pos = value.Value.GetPos()
		}
		if provided[value.Name] {
			a.addError(pos, "duplicate field '%s' in '%s' / '%s' 中字段 '%s' 重复", value.Name, typ.Name, typ.Name, value.Name)
			continue
		}
		provided[value.Name] = true
		if value.Value == nil {
			a.addError(pos, "field '%s' requires a value / 字段 '%s' 需要值", value.Name, value.Name)
			continue
		}

		actual := a.checkExpr(value.Value, scope)
		field := typ.LookupField(value.Name)
		if field == nil {
			a.addFieldError(pos, typ, value.Name)
			continue
		}
		value.ExpectedType = field.Type.TypeRef()
		if field.Type != nil && actual != nil && !isTypeAssignable(field.Type, actual) {
			a.addError(pos, "field '%s' expects '%s', got '%s' / 字段 '%s' 需要 '%s'，得到 '%s'",
				value.Name, formatResolvedType(field.Type), formatResolvedType(actual),
				value.Name, formatResolvedType(field.Type), formatResolvedType(actual))
		}
	}

	if typ.Kind == TypeCustom {
		a.checkRequiredObjectFields(e, typ, provided)
	}
	return provided
}

func (a *Analyzer) checkRequiredObjectFields(e *ast.ObjectExpr, typ *ResolvedType, provided map[string]bool) {
	names := make([]string, 0, len(typ.Fields))
	for name := range typ.Fields {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		field := typ.Fields[name]
		if provided[name] || field.Nullable || field.HasDefault || field.Computed || field.IsMethod {
			continue
		}
		a.addError(e.Pos, "missing required field '%s' in '%s' / '%s' 缺少必填字段 '%s'", name, typ.Name, typ.Name, name)
	}
}

func isTypeAssignable(expected, actual *ResolvedType) bool {
	if expected == nil || actual == nil {
		return true
	}
	if actual.Kind == TypeUnknown {
		// An empty list still has a known shape, even without an element type.
		if actual.IsList {
			return expected.IsList || expected.Kind == TypeUnknown
		}
		return actual.Name != "null" || expected.Nullable
	}
	if expected.Kind == TypeUnknown {
		return true
	}
	if actual.Nullable && !expected.Nullable {
		return false
	}
	if expected.IsList != actual.IsList {
		return false
	}
	if expected.Name == actual.Name {
		if expected.Kind != actual.Kind && (expected.Kind == TypeVoid || actual.Kind == TypeVoid ||
			expected.Kind == TypeQueryBuilder || actual.Kind == TypeQueryBuilder) {
			return false
		}
		return expected.legacyModelChannel == actual.legacyModelChannel &&
			typeArgsMatch(expected.TypeArgs, actual.TypeArgs)
	}
	return actual.inheritsFrom(expected.Name)
}

// Type arguments are invariant. Missing arguments on either side match
// during recovery, so one symmetric comparison per pair is sufficient.
func typeArgsMatch(left, right []*ResolvedType) bool {
	if len(left) == 0 || len(right) == 0 {
		return true
	}
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if !sameResolvedType(left[i], right[i]) {
			return false
		}
	}
	return true
}

func formatResolvedType(typ *ResolvedType) string {
	if len(typ.TypeArgs) != 0 || len(typ.Tuple) != 0 {
		var result strings.Builder
		writeGenericTypeKey(&result, typ, true)
		return result.String()
	}
	name := typ.Name
	if typ.IsList {
		name = "[" + name + "]"
	}
	if typ.Nullable {
		name += "?"
	}
	return name
}

func (a *Analyzer) checkRangeExpr(e *ast.RangeExpr, scope *Scope) *ResolvedType {
	start := a.checkExpr(e.Start, scope)
	end := a.checkExpr(e.End, scope)
	intType := a.types["Int"]
	if start != nil && !isTypeAssignable(intType, start) {
		a.addError(e.Start.GetPos(), "range start must be Int, got '%s' / range 起点必须是 Int，得到 '%s'", formatResolvedType(start), formatResolvedType(start))
	}
	if end != nil && !isTypeAssignable(intType, end) {
		a.addError(e.End.GetPos(), "range end must be Int, got '%s' / range 终点必须是 Int，得到 '%s'", formatResolvedType(end), formatResolvedType(end))
	}
	return intType.AsList()
}

func (a *Analyzer) checkTemplateString(e *ast.TemplateString, scope *Scope) *ResolvedType {
	for _, part := range e.Parts {
		typ := a.checkExpr(part, scope)
		if typ != nil && !templateScalar(typ) {
			a.addError(part.GetPos(), "template interpolation requires a non-null scalar or enum, got '%s'; convert explicitly to String / 模板插值要求非空标量或枚举，得到 '%s'；请显式转换为 String", formatResolvedType(typ), formatResolvedType(typ))
		}
	}
	return a.types["String"]
}

func templateScalar(typ *ResolvedType) bool {
	if typ.Nullable || typ.IsList {
		return false
	}
	switch typ.Kind {
	case TypeString, TypeInt, TypeFloat, TypeBool, TypeDateTime, TypeDuration, TypeUUID, TypeDecimal, TypeEnum:
		return true
	default:
		return false
	}
}

func (a *Analyzer) checkLiteralExpr(e *ast.Literal) *ResolvedType {
	return a.literalType(e)
}

func (a *Analyzer) checkIdentExpr(e *ast.Ident, scope *Scope, use identifierUse) *ResolvedType {
	e.NarrowedTag = false
	sym, narrowed := scope.lookupBinding(e.Name)
	if use == valueUse {
		sym = a.valueBinding(sym)
	}
	if sym != nil {
		switch sym.Kind {
		case SymQueryRow:
			a.addError(e.Pos, "query value must be row-independent / 查询绑定值不能引用当前行: '%s'", e.Name)
			return nil
		case SymApi:
			a.addError(e.Pos, "API '%s' cannot be called locally; extract a fn for shared logic / API '%s' 不能在本地调用；请将复用逻辑抽成 fn", e.Name, e.Name)
			return nil
		case SymSealed:
			a.reportSealedValue(e.Pos, e.Name)
			return nil
		case SymEnum:
			if use != memberReceiver {
				a.addError(e.Pos, "enum '%[1]s' requires a member; use %[1]s.VALUE / 需要枚举 '%[1]s' 的成员，请使用 %[1]s.VALUE", e.Name)
				// Keep the element type for recovery in lists and SQL membership.
				return sym.Type
			}
		case SymFn:
			if a.callTarget() != e {
				a.addError(e.Pos, "'%s' must be called directly; callable values are not supported / '%s' 必须直接调用，不能作为函数值使用", e.Name, e.Name)
				return nil
			}
		case SymType, SymModel, SymInterface:
			return a.checkTypeIdentifier(e, sym.Type, use)
		}
	}
	// Preserve lexical shadowing and null narrowing without treating a function's
	// return type as the type of an uncalled function value.
	if narrowed != nil {
		e.NarrowedTag = sym != nil && sym.Type != nil && sym.Type.Nullable && !narrowed.Nullable
		return a.checkQueryBuilderCapture(e, scope, narrowed)
	}
	if sym != nil {
		if sym.queryBounds == offsetWindow {
			a.invalidateSharedOffset(e, sym)
		}
		return a.checkQueryBuilderCapture(e, scope, sym.Type)
	}
	// Normal type registration also defines the root-scope symbol; child scopes retain that root.
	// Keep the missing-symbol fallback for inconsistent analyzer state.
	if typ, ok := a.types[e.Name]; ok {
		return a.checkTypeIdentifier(e, typ, use)
	}
	if e.Name == "_" {
		a.addError(e.Pos, "discard binding '_' cannot be read / 丢弃绑定 '_' 不能被读取")
		return nil
	}
	if e.Name == "my" {
		a.addError(e.Pos, "my requires an authenticated API scope / my 只能在已鉴权的 API 作用域中使用")
		return nil
	}
	// Built-ins are call targets or namespace receivers, never implicit values.
	if use := classifyBuiltin(e.Name); use != unknownBuiltin {
		if a.callTarget() != e {
			a.addError(e.Pos, "built-in '%s' cannot be used as a value; call a function or select a member / 内建 '%s' 不能作为值使用；请调用函数或访问成员", e.Name, e.Name)
		} else if use != builtinFunction {
			a.addError(e.Pos, "'%[1]s' is not a built-in function / '%[1]s' 不能作为内建函数调用", e.Name)
		}
		return nil
	}
	a.addErrorWithSuggestion(e.Pos, undefinedNameError, e.Name, "undefined: '%s' / 未定义: '%s'", e.Name, e.Name)
	return nil
}

func (a *Analyzer) checkTypeIdentifier(e *ast.Ident, typ *ResolvedType, use identifierUse) *ResolvedType {
	if a.isBuiltinIdentityDataType(typ) {
		a.reportIdentityDataType(e.Pos)
		return nil
	}
	if use == valueUse {
		if a.callTarget() == e && (typ.Kind == TypeModel || typ.Kind == TypeCustom) {
			a.addError(e.Pos, "type '%[1]s' cannot be used as a value; construct it with %[1]s { ... } / 类型 '%[1]s' 不能作为值使用，请用 %[1]s { ... } 构造实例", e.Name)
		} else {
			a.addError(e.Pos, "type '%[1]s' cannot be used as a value / 类型 '%[1]s' 不能作为值使用", e.Name)
		}
	}
	// Retain the checked type so contextual diagnostics can recover.
	return typ
}

func isEnumDeclarationMember(expression *ast.MemberExpr, resolved *ResolvedType, scope *Scope) bool {
	name, ok := expression.Object.(*ast.Ident)
	if !ok || resolved.Kind != TypeEnum {
		return false
	}
	symbol := scope.Lookup(name.Name)
	return symbol != nil && symbol.Kind == SymEnum
}

func (a *Analyzer) warnRedundantSafeCall(e *ast.MemberExpr, receiver *ResolvedType) {
	a.addWarning(e.Pos, "unnecessary safe call (?.) on non-null type '%s' / 对非空类型 '%s' 使用了不必要的安全调用 (?.)", receiver.Name, receiver.Name)
}

func (a *Analyzer) rejectSafeQueryBuilderAccess(member *ast.MemberExpr) bool {
	if !member.SafeCall {
		return false
	}
	a.addError(member.Pos, "query builder operations require '.'; replace '?.' with '.' / 查询构建器操作必须用 '.'，请将 '?.' 改为 '.'")
	return true
}

func (a *Analyzer) checkMemberExpr(e *ast.MemberExpr, scope *Scope) *ResolvedType {
	if a.inScopeWhere {
		if resolved, handled := a.checkScopeIdentityField(e, scope); handled {
			return resolved
		}
	}
	if result, handled := a.checkBuiltinNamespaceMember(e, scope); handled {
		return result
	}
	objType, binding := a.checkExprBinding(e.Object, scope, memberReceiver)
	if objType == nil {
		return nil
	}
	if isEnumDeclarationMember(e, objType, scope) {
		return a.resolveEnumMember(e, objType)
	}
	if isDebugNamespace(e, objType, scope) {
		a.addError(e.Pos, "debug receiver requires a runtime value / 日志接收者必须是运行时值，请访问具体字段或实例")
		return nil
	}

	if objType.Nullable && !e.SafeCall {
		a.addError(e.Pos, "cannot access member '%s' on nullable '%s?', guard or use ?. / 不能直接访问可空类型 '%s?' 的成员 '%s'，请先判空或使用 ?.", e.Field, objType.Name, objType.Name, e.Field)
	}

	if e.SafeCall {
		constructsBuilder := objType.Kind == TypeModel && a.callTarget() == e && isQueryBuilderMethod(e.Field) && modelDeclaration(e.Object, scope) != nil
		if objType.Kind == TypeQueryBuilder || constructsBuilder {
			// Keep the query signature so SQL arguments are still checked in the right scope.
			a.rejectSafeQueryBuilderAccess(e)
		} else if !objType.Nullable {
			a.warnRedundantSafeCall(e, objType)
		}
	}

	a.warnStringContains(e, objType)

	// Duration properties: Int.days, Int.hours, Int.minutes, Int.seconds, Int.milliseconds
	// Only Int, not Float — duration multiplier must be integer
	if objType.Kind == TypeInt && !objType.IsList {
		switch e.Field {
		case "days", "hours", "minutes", "seconds", "milliseconds":
			if memberUsesTypeName(e, "Int", scope) {
				a.addError(e.Pos, "member '%[1]s' requires an Int value / 成员 '%[1]s' 需要 Int 值", e.Field)
				return nil
			}
			if a.callTarget() == e {
				a.reportNonCallableMember(e)
				return nil
			}
			return a.types["Duration"]
		}
	}

	if result, handled := a.resolveDateTimeMember(e, objType, scope); handled {
		return result
	}

	if a.rejectInstanceQueryReceiver(e, objType, scope) {
		return nil
	}
	if result, ok := a.resolveMemberMethod(e, objType, binding, scope); ok {
		return result
	}

	return a.resolveFieldAccess(e, objType)
}

// Namespace syntax does not override local bindings or authenticated identity.
func (a *Analyzer) checkBuiltinNamespaceMember(expression *ast.MemberExpr, scope *Scope) (*ResolvedType, bool) {
	name, ok := expression.Object.(*ast.Ident)
	if !ok {
		return nil, false
	}
	use := classifyBuiltin(name.Name)
	if use == unknownBuiltin || scope.Lookup(name.Name) != nil {
		return nil, false
	}
	if use != builtinNamespace {
		a.addError(name.Pos, "'%[1]s' is not a built-in namespace / '%[1]s' 不能作为内建命名空间使用", name.Name)
		return nil, true
	}
	if name.Name == "crypto" && a.callTarget() != expression {
		a.addError(expression.Pos, "crypto.%[1]s must be called / crypto.%[1]s 必须通过函数调用使用", expression.Field)
	}
	if name.Name == "time" {
		a.reportTimeNamespaceMember(expression)
		return nil, true
	}
	if builtin.UtilityNamespace(name.Name) {
		return a.checkUtilityMember(expression, name.Name), true
	}
	if builtin.TransportNamespace(name.Name) {
		a.checkTransportNamespaceMember(expression, name.Name)
		return nil, true
	}
	if name.Name == "error" && !isBuiltinErrorName(expression.Field) {
		a.addError(expression.Pos, "unknown built-in error '%s' / 未知内建错误 '%s'", expression.Field, expression.Field)
	}
	return nil, true
}

func isDebugNamespace(member *ast.MemberExpr, receiver *ResolvedType, scope *Scope) bool {
	if !isDebugMethod(member.Field) {
		return false
	}
	name, ok := member.Object.(*ast.Ident)
	if !ok {
		return false
	}
	if name.Name == "my" && receiver.Name == "Identity" {
		return receiver.LookupField(member.Field) == nil
	}
	return isTypeDeclaration(name, scope)
}

func isTypeDeclaration(name *ast.Ident, scope *Scope) bool {
	symbol := scope.LookupReadOnly(name.Name)
	if symbol == nil {
		return false
	}
	switch symbol.Kind {
	case SymModel, SymType, SymInterface, SymSealed:
		return true
	default:
		return false
	}
}

// warnStringContains warns about .contains() on String (non-list) without @search.
func (a *Analyzer) warnStringContains(e *ast.MemberExpr, objType *ResolvedType) {
	if e.Field == "contains" && objType.Kind == TypeString && !objType.IsList {
		if !a.hasSearchDirective(e.Object) {
			a.addWarning(e.Pos, "'contains' generates LIKE '%%%%...%%%%' which causes full table scan, consider @search for full-text index / 'contains' 会生成 LIKE 模糊查询导致全表扫描，建议使用 @search 全文索引")
		}
	}
}

// resolveMemberMethod checks lexically proven sealed fields and built-in members.
// Returns (result, true) if resolved, (nil, false) if it should fall through to field access.
func (a *Analyzer) resolveMemberMethod(e *ast.MemberExpr, objType, binding *ResolvedType, scope *Scope) (*ResolvedType, bool) {
	if e.Field == "let" && a.callTarget() == e {
		return nil, true
	}
	if hasSealedPayloadView(binding) && binding.Fields[e.Field] != nil {
		return a.resolveFieldAccess(e, binding), true
	}
	// Debug chains preserve the receiver, including lists.
	if isDebugMethod(e.Field) {
		if !objType.IsList && objType.LookupField(e.Field) != nil {
			return a.resolveFieldAccess(e, objType), true
		}
		if a.callTarget() == e {
			a.addError(e.Pos, "debug chain is a property; remove parentheses / 日志链是属性，请移除调用括号")
		}
		if e.SafeCall {
			return objType.AsNonNull(), true
		}
		return objType, true
	}
	// List element kinds never grant scalar or database receiver methods.
	if objType.IsList {
		kind := builtin.CollectionMethod(e.Field)
		if kind == builtin.NotCollectionMethod {
			return nil, false
		}
		if a.callTarget() != e && (kind == builtin.CollectionLambda || kind == builtin.CollectionJoin) {
			a.addError(e.Pos, "collection method requires an invocation / 集合方法必须显式调用")
			return nil, true
		}
		return a.resolveCollectionMethod(e.Field, objType), true
	}
	// Grouped projections are resolved before ordinary calls. Preserve a real
	// field named select, and recover the builder type after an obsolete call.
	if e.Field == "select" && a.callTarget() == e &&
		(objType.Kind == TypeQueryBuilder || objType.Kind == TypeModel && modelDeclaration(e.Object, scope) != nil) {
		a.errors = append(a.errors, Error{metadata: removedSelectError, Pos: e.Pos,
			Message: "query fields are inferred automatically; remove the obsolete select call or use .where() when a query builder is needed / 查询字段已自动推导，请移除旧 select 调用，需要查询构建器时可用 .where()"})
		return a.resolveQueryMethod("where", objType, e, scope), true
	}
	// query builder chain methods — Model.where(...).sum(...) etc.
	if (objType.Kind == TypeModel || objType.Kind == TypeQueryBuilder) && isQueryMethod(e.Field) {
		return a.resolveModelQueryMember(e, objType, scope), true
	}
	// Model queries were handled above. Ordinary fields need a runtime receiver.
	if name, ok := e.Object.(*ast.Ident); ok && name.Name == objType.Name && isTypeDeclaration(name, scope) {
		if field := objType.LookupField(e.Field); field != nil {
			a.addError(e.Pos, "field '%[1]s.%[2]s' requires an instance / 字段 '%[1]s.%[2]s' 需要实例", name.Name, e.Field)
			return field.Type, true
		}
	}
	return nil, false
}

func (a *Analyzer) resolveModelQueryMember(member *ast.MemberExpr, receiver *ResolvedType, scope *Scope) *ResolvedType {
	// createMany calls are checked before member resolution. save also checks
	// its receiver when read without parentheses.
	if member.Field != "createMany" && (a.callTarget() == member || member.Field == "save") {
		return a.resolveQueryMethod(member.Field, receiver, member, scope)
	}
	if receiver.Kind == TypeModel && receiver.LookupField(member.Field) != nil && modelDeclaration(member.Object, scope) == nil {
		return a.resolveFieldAccess(member, receiver)
	}
	a.addError(member.Pos, "%[1]s requires an invocation; callable values are not supported / %[1]s 必须显式调用，不能作为函数值使用", member.Field)
	return nil
}

func (a *Analyzer) resolveEnumMember(e *ast.MemberExpr, typ *ResolvedType) *ResolvedType {
	if !slices.Contains(typ.EnumValues, e.Field) {
		a.addFieldError(e.Pos, typ, e.Field)
		return nil
	}
	if a.callTarget() == e {
		a.reportNonCallableMember(e)
		return nil
	}
	if e.SafeCall {
		a.addError(e.Pos, "enum members require '.'; use %[1]s.%[2]s / 枚举成员需要通过 '.' 访问，请使用 %[1]s.%[2]s", typ.Name, e.Field)
		return nil
	}
	return typ
}

func (a *Analyzer) resolveFieldAccess(e *ast.MemberExpr, objType *ResolvedType) *ResolvedType {
	if objType.IsList {
		a.addError(e.Pos, "list has no field '%s'; access an element first / 列表没有字段 '%s'，请先访问列表元素", e.Field, e.Field)
		return nil
	}
	field := objType.LookupField(e.Field)
	if field == nil {
		if objType.Kind == TypeEnum && slices.Contains(objType.EnumValues, e.Field) {
			if name, ok := e.Object.(*ast.Ident); ok && name.Name == objType.Name {
				a.addError(e.Pos, "rename local binding '%[1]s' before using %[1]s.%[2]s / 局部名称 '%[1]s' 遮蔽了枚举类型，请先重命名再使用 %[1]s.%[2]s", objType.Name, e.Field)
				return nil
			}
			a.addError(e.Pos, "enum member '%[2]s' requires the enum type; use %[1]s.%[2]s / 枚举成员 '%[2]s' 需要通过枚举类型访问，请使用 %[1]s.%[2]s", objType.Name, e.Field)
			return nil
		}
		a.addFieldError(e.Pos, objType, e.Field)
		return nil
	}

	// Cross-module field visibility: only extend-declared fields are accessible
	e.DeclaredField = true
	a.checkExtendFieldVisibility(e, objType)
	if objType.Kind == TypeModel {
		a.recordCacheModelRead(e, field.Type)
	}

	// String length properties also have an existing explicit-call spelling.
	if a.callTarget() == e && !field.IsMethod &&
		!(objType.Kind == TypeString && (e.Field == "length" || e.Field == "size" || e.Field == "isEmpty")) {
		a.reportNonCallableMember(e)
		return nil
	}

	// method fields require () to call
	if field.IsMethod && a.callTarget() != e {
		a.addError(e.Pos, "'%s' is a method, use %s() / '%s' 是方法，请使用 %s()", e.Field, e.Field, e.Field, e.Field)
		return field.Type
	}

	return field.Type
}

func (a *Analyzer) reportNonCallableMember(e *ast.MemberExpr) {
	a.addError(e.Pos, "member '%s' is not callable / 成员 '%s' 不能调用", e.Field, e.Field)
}

// checkExtendFieldVisibility checks that field access on cross-module model types
// only accesses fields declared in the extend block.
func (a *Analyzer) checkExtendFieldVisibility(e *ast.MemberExpr, objType *ResolvedType) {
	if a.moduleMap == nil || a.currentFile == nil || objType.Kind != TypeModel {
		return
	}
	ownerMod := a.typeOwners.ownerOf(objType.Name)
	if ownerMod == "" {
		return
	}
	mi := a.moduleMap[a.currentFile.Name]
	if mi == nil || ownerMod == mi.Name || a.isCommonModule(ownerMod) || mi.IsCommon {
		return
	}
	// Cross-module model: check if field is declared in extend
	fields := a.extendFieldVisible[mi.Name]
	if fields == nil || fields[objType.Name] == nil || !fields[objType.Name][e.Field] {
		a.addError(e.Pos,
			"field '%s' not declared in extend %s — add it to your extend block / 字段 '%s' 未在 extend %s 中声明",
			e.Field, objType.Name, e.Field, objType.Name)
	}
}

// callTarget returns the exact callee, excluding its nested receivers.
func (a *Analyzer) callTarget() ast.Expr {
	if a.activeCall == nil {
		return nil
	}
	return a.activeCall.Func
}

func (a *Analyzer) checkCallExpr(e *ast.CallExpr, scope *Scope) *ResolvedType {
	e.ConstructorType = nil
	if member, ok := e.Func.(*ast.MemberExpr); ok {
		member.SealedConstructor = false
		if member.Field == "load" && a.rejectIdentityLoad(member, scope) {
			return nil
		}
	}
	if result, handled := a.checkStaticBuiltinCall(e, scope); handled {
		return result
	}
	if !a.checkCallTarget(e, scope) {
		return nil
	}
	if result, handled := a.checkGenericConstructor(e, scope); handled {
		return result
	}
	if result, handled := a.checkSealedConstructor(e, scope); handled {
		return result
	}
	if result, handled := a.checkChannelCall(e, scope); handled {
		return result
	}
	if result, handled := a.checkGroupedQuery(e, scope); handled {
		a.recordScopedGroup(e.Group)
		return result
	}
	if result, handled := a.checkCreateManyCall(e, scope); handled {
		return result
	}
	prev := a.activeCall
	a.activeCall = e
	callType := a.checkExpr(e.Func, scope)
	a.activeCall = prev
	if callType != nil && callType.Kind == TypeQueryBuilder {
		a.trackQueryBuilderUse(e, scope)
	}
	if result, handled := a.checkDateTimeMemberCall(e, scope); handled {
		return result
	}
	if result, handled := a.checkCollectionCall(e, scope); handled {
		return result
	}
	declaredFunction := a.isDeclaredFunctionCall(e, scope)

	// check CRUD inside lambda (function-style and chain-style)
	if a.inLambda && isCRUDCall(e) && !declaredFunction {
		a.addError(e.Pos, "database query inside collection lambda is forbidden, use batch query instead / 集合 lambda 内禁止数据库查询，请使用批量查询")
	}

	if result, handled := a.checkBuiltinValueCall(e, scope); handled {
		return result
	}

	if member, ok := e.Func.(*ast.MemberExpr); ok && member.Field == "load" && !member.DeclaredField {
		if model := modelDeclaration(member.Object, scope); model != nil {
			return a.checkModelLoad(e, model, scope)
		}
	}

	// Cross-module model restriction: only load() allowed, not find/where/create etc.
	if !declaredFunction {
		a.checkCrossModuleCRUD(e, scope)
	}

	// Sort selectors need only the resolved row, not an injected field scope.
	if a.checkOrderByArguments(e, callType) {
		return a.inferCheckedCallReturnType(e, callType)
	}
	return a.checkResolvedCall(e, scope, callType, declaredFunction)
}

// The receiver and member have already been checked, including nullable
// access, the existing lambda checks and module visibility. These reads need no
// argument binding. Cache analysis still records the original receiver.
func (a *Analyzer) resolvedRead(call *ast.CallExpr, result *ResolvedType) bool {
	if result == nil || len(call.Args) != 0 || a.cacheModelReads != nil {
		return false
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.DeclaredField {
		return false
	}
	if member.Field == "all" || member.Field == "first" {
		return isQueryWindowReceiver(member)
	}
	return builtin.CollectionMethod(member.Field) == builtin.CollectionProperty && member.Object.IsListType()
}

func (a *Analyzer) checkResolvedCall(e *ast.CallExpr, scope *Scope, callType *ResolvedType, declaredFunction bool) *ResolvedType {
	if a.resolvedRead(e, callType) {
		if a.scopeState.tracking() {
			a.recordScopedQuery(e, scope, false)
		}
		return callType
	}
	isCRUD := isCRUDIdent(e) && !declaredFunction
	callScope := scope
	var queryModel *ResolvedType
	if !declaredFunction {
		callScope, queryModel = a.injectCRUDScope(e, scope, !isQueryWindowModifier(e) && callNeedsModelFields(e.Args, isCRUD))
	}

	argTypes := make([]*ResolvedType, len(e.Args))
	a.checkCallArguments(e, scope, callScope, callType, queryModel, isCRUD, argTypes)
	a.checkQueryWindowArguments(e, scope, argTypes)
	if isCRUD {
		a.checkMutationSetters(e, scope)
		a.checkQueryInvocation(e, scope)
	}
	if a.hasEncryptedFields && !declaredFunction {
		a.checkEncryptedDatabaseCall(e, scope)
	}
	a.checkQueryWhereArguments(e, scope)
	if a.scopeState.tracking() {
		a.recordScopedQuery(e, scope, declaredFunction)
	}
	if native := a.checkDeclaredFunctionCall(e, argTypes); native != nil {
		a.warnNativeModelRead(e, native, argTypes, scope)
	}
	a.checkErrorConstructor(e, argTypes, scope)
	a.checkStringCallArguments(e, argTypes)
	a.checkAuthMethodArguments(e, argTypes)

	if declaredFunction && callType == nil {
		return a.voidResultType()
	}
	if !declaredFunction {
		a.checkCallCreateFields(e)
		if result, handled := a.checkScalarAggregate(e, scope); handled {
			return result
		}
	}
	return a.inferCheckedCallReturnType(e, callType)
}

// Named CRUD values use caller bindings. Only predicates, modifiers, and
// positional arguments can read injected model fields.
func callNeedsModelFields(args []*ast.NamedArg, crud bool) bool {
	if !crud {
		return len(args) != 0
	}
	for _, arg := range args {
		if arg.Name == "" || arg.Name == "where" || isQueryModifierArg(arg.Name) {
			return true
		}
	}
	return false
}

func (a *Analyzer) checkCallArguments(e *ast.CallExpr, scope, callScope *Scope, callType, queryModel *ResolvedType, isCRUD bool, argTypes []*ResolvedType) {
	var setterMethod string
	if isCRUD {
		if method := findQueryMethod(e); method != "" {
			a.checkFindArguments(e, method, scope, callScope, argTypes)
			return
		}
		setterMethod = mutationSetterMethod(e)
	}
	for i, arg := range e.Args {
		if isCRUD && i == 0 && arg.Name == "" && queryModel != nil {
			if _, functionStyle := e.Func.(*ast.Ident); functionStyle {
				// injectCRUDScope has resolved the model in the caller's scope.
				a.setExprResolvedType(arg.Value, queryModel)
				argTypes[i] = queryModel
				continue
			}
		}
		// Setters with names such as order or limit are ordinary caller values.
		if isCRUD && setterMethod == "" && isQueryModifierArg(arg.Name) {
			a.checkCRUDOrderArgument(arg, callScope, scope)
			continue
		}
		if setterMethod == "update" && arg.Name == "where" {
			// checkMutationSetters diagnoses predicates on the wrong method.
			continue
		}
		argScope := callScope
		if isCRUD && arg.Name != "" && (arg.Name != "where" || setterMethod == "create") {
			// Named CRUD values come from the caller. Resolving them in the
			// injected model scope makes a same-named nullable field overwrite
			// the actual parameter type (create(detail: detail)).
			argScope = scope
		}
		argTypes[i] = a.checkQueryArgument(e, arg, argScope, scope, callType, queryModel, isCRUD)
		// Named args in CRUD create: also mark variable usage in outer scope
		// (callScope may shadow variables with model fields)
		if isCRUD && arg.Name != "" {
			if ident, ok := arg.Value.(*ast.Ident); ok {
				// Lookup already marks the resolved outer binding as used.
				scope.Lookup(ident.Name)
			}
		}
	}
}

func (a *Analyzer) checkCallCreateFields(e *ast.CallExpr) {
	// 1.3: check create required fields (function-style and chain-style)
	if ident, ok := e.Func.(*ast.Ident); ok && ident.Name == "create" {
		a.checkCreateRequiredFields(e)
	}
	if method, _ := chainCRUDInfo(e); method == "create" {
		a.checkChainCreateRequiredFields(e)
	}

}

// Calls name a declaration or select a method, never invoke a computed value.
func (a *Analyzer) checkCallTarget(call *ast.CallExpr, scope *Scope) bool {
	ident, ok := call.Func.(*ast.Ident)
	if !ok {
		if _, member := call.Func.(*ast.MemberExpr); member {
			return true
		}
		a.checkExpr(call.Func, scope)
		a.addError(call.Pos, "expression is not callable; function values are not supported / 表达式不能调用，当前不支持函数值")
	} else {
		symbol := scope.Lookup(ident.Name)
		if symbol == nil || (symbol.Kind != SymParam && symbol.Kind != SymVariable) {
			return true
		}
		a.addError(call.Pos, "'%s' is not callable; function values are not supported / '%s' 不能调用，当前不支持函数值", ident.Name, ident.Name)
	}
	for _, argument := range call.Args {
		a.checkExpr(argument.Value, scope)
	}
	return false
}

func (a *Analyzer) inferCheckedCallReturnType(call *ast.CallExpr, checked *ResolvedType) *ResolvedType {
	if checked != nil {
		return checked
	}
	return a.inferCallReturnType(call)
}

// Transaction blocks establish transaction scope rather than collection scope.
func (a *Analyzer) checkBuiltinValueCall(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	if result, handled := a.checkRandomBuiltin(call, scope); handled {
		return result, true
	}
	if member, ok := call.Func.(*ast.MemberExpr); ok && member.Field == "let" {
		return a.checkScopeLet(call, member, scope), true
	}
	name, ok := call.Func.(*ast.Ident)
	if !ok {
		return nil, false
	}
	switch name.Name {
	case "print":
		if scope.Lookup(name.Name) != nil {
			return nil, false
		}
		a.checkPrintArguments(call, scope)
		return a.voidResultType(), true
	case "now", "today":
		if scope.Lookup(name.Name) != nil {
			return nil, false
		}
		if len(call.Args) != 0 {
			a.addError(call.Pos, "%[1]s accepts no arguments / %[1]s 不接受参数", name.Name)
			for _, argument := range call.Args {
				a.checkExpr(argument.Value, scope)
			}
		}
		return a.types["DateTime"], true
	case "transaction":
		if a.isDeclaredFunctionCall(call, scope) {
			return nil, false
		}
		return a.checkTransactionCall(call, scope, true), true
	default:
		return nil, false
	}
}

// print has no result. Structured values require an explicit representation.
func (a *Analyzer) checkPrintArguments(call *ast.CallExpr, scope *Scope) {
	for _, argument := range call.Args {
		if argument.Name != "" {
			a.addError(argument.Value.GetPos(), "print accepts only positional arguments / print 只接受位置参数")
		}
		actual := a.checkExpr(argument.Value, scope)
		if actual == nil {
			continue
		}
		if !actual.Nullable && !actual.IsList {
			switch actual.Kind {
			case TypeString, TypeInt, TypeFloat, TypeBool, TypeDuration, TypeEnum:
				continue
			}
		}
		a.addError(argument.Value.GetPos(), "print expects a non-null scalar (String, Int, Float, Boolean, Duration or enum) / print 需要非空字符串、整数、浮点、布尔、时长或枚举")
	}
}

// Random generators return concrete values and propagate failures through the callable error channel.
func (a *Analyzer) checkRandomBuiltin(call *ast.CallExpr, scope *Scope) (*ResolvedType, bool) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	module, ok := member.Object.(*ast.Ident)
	if !ok || module.Name != "crypto" || scope.Lookup(module.Name) != nil {
		return nil, false
	}
	resultName := ""
	switch member.Field {
	case "randomHex":
		resultName = "String"
	case "randomBytes":
		resultName = "Bytes"
	default:
		a.errors = append(a.errors, Error{Pos: member.Pos, metadata: unknownFieldError,
			Message: "unknown crypto." + member.Field + ". Available methods are crypto.randomHex and crypto.randomBytes / crypto 方法不存在，仅支持 randomHex 和 randomBytes",
		})
		// Continue ordinary argument checking so independent errors still surface.
		return nil, false
	}
	if len(call.Args) > 1 {
		a.addError(call.Pos, "crypto.%s accepts at most one length argument / 随机数函数最多接受一个长度参数", member.Field)
	}
	parameter := ast.ParamDecl{Name: "n", Type: &ast.TypeRef{Name: "Int"}}
	for _, argument := range call.Args {
		actual := a.checkExpr(argument.Value, scope)
		if argument.Name != "" && argument.Name != "n" {
			a.addError(argument.Value.GetPos(), "unknown random length argument '%s', expected n / 随机数长度参数名必须为n", argument.Name)
		}
		a.checkFunctionArgumentType(argument, actual, &parameter)
	}
	return a.types[resultName], true
}

// Return the native declaration only for a valid call.
func (a *Analyzer) checkDeclaredFunctionCall(call *ast.CallExpr, argTypes []*ResolvedType) *ast.FnDecl {
	ident, ok := call.Func.(*ast.Ident)
	if !ok {
		return nil
	}
	symbol := a.valueBinding(a.scope.LookupLocal(ident.Name))
	if symbol != nil && symbol.serviceFunction {
		a.addError(call.Pos, "@service fn '%s' cannot be called as a local function / @service fn '%s' 不能作为本地函数调用", ident.Name, ident.Name)
		return nil
	}
	if a.functions == nil {
		if symbol == nil || symbol.Kind != SymFn {
			return nil
		}
		a.indexFunctionDeclarations()
	}
	fn := a.functions[ident.Name]
	if fn == nil {
		return nil
	}
	before := len(a.errors)
	a.checkFunctionArguments(call, fn, argTypes)
	if len(a.errors) == before && fn.Body == nil && hasNamedDirective(fn.Directives, "native") {
		return fn
	}
	return nil
}

func constructedModel(expr ast.Expr, scope *Scope) bool {
	switch value := expr.(type) {
	case *ast.ObjectExpr:
		return true
	case *ast.ListExpr:
		for _, item := range value.Items {
			if !constructedModel(item, scope) {
				return false
			}
		}
		return true
	case *ast.Ident:
		symbol := scope.LookupReadOnly(value.Name)
		return symbol != nil && symbol.constructedModel
	}
	return false
}

// A native implementation can read any stored field of a model argument.
// Never suggest changing a function signature automatically.
func (a *Analyzer) warnNativeModelRead(call *ast.CallExpr, fn *ast.FnDecl, types []*ResolvedType, scope *Scope) {
	for i, typ := range types {
		if typ == nil || typ.Kind != TypeModel {
			continue
		}
		if constructedModel(call.Args[i].Value, scope) {
			continue
		}
		a.warnings = append(a.warnings, Warning{
			Kind: WarningNativeModelRead, Pos: call.Func.GetPos(),
			Message: fmt.Sprintf("@native %s receives a whole %s. Queries supplying it need all stored columns. Pass only the required fields when possible / @native %s 接收完整的 %s，提供该模型的查询需要读取全部存储列，若只用部分字段可改传这些字段", fn.Name, typ.Name, fn.Name, typ.Name),
		})
		return
	}
}

// A bare declared error has the same argument contract as an empty constructor call.
func (a *Analyzer) normalizeErrorConstructor(value ast.Expr, scope *Scope) ast.Expr {
	name, ok := value.(*ast.Ident)
	if !ok {
		return value
	}
	if symbol := scope.Lookup(name.Name); symbol != nil && symbol.Kind == SymError {
		return &ast.CallExpr{Pos: name.Pos, Func: name}
	}
	return value
}

func (a *Analyzer) checkThrownValue(value ast.Expr, scope *Scope, pos token.Position) ast.Expr {
	if value == nil {
		a.addError(pos, "throw requires an error value / throw 缺少错误值")
		return nil
	}
	value = a.normalizeErrorConstructor(value, scope)
	a.checkExpr(value, scope)
	switch expression := value.(type) {
	case *ast.MemberExpr:
		if name, ok := expression.Object.(*ast.Ident); ok && name.Name == "error" && scope.Lookup(name.Name) == nil {
			return value
		}
	case *ast.CallExpr:
		if name, ok := expression.Func.(*ast.Ident); ok {
			if symbol := scope.Lookup(name.Name); symbol != nil && symbol.Kind == SymError {
				return value
			}
		}
	}
	a.addError(value.GetPos(), "throw requires a built-in error or declared error constructor / throw 需要内建错误或已声明的错误构造")
	return value
}

func (a *Analyzer) checkErrorConstructor(call *ast.CallExpr, argTypes []*ResolvedType, scope *Scope) {
	name, ok := call.Func.(*ast.Ident)
	if !ok {
		return
	}
	symbol := scope.Lookup(name.Name)
	if symbol == nil || symbol.Kind != SymError {
		return
	}
	if declaration := a.errorConstructors[name.Name]; declaration != nil {
		call.ErrorConstructor = declaration
		a.checkFunctionArguments(call, &ast.FnDecl{Name: declaration.Name, Params: declaration.Fields}, argTypes)
	}
}

func (a *Analyzer) checkFunctionArguments(call *ast.CallExpr, fn *ast.FnDecl, argTypes []*ResolvedType) {
	positions := functionParameterPositions(fn.Params)
	var localAssigned [16]bool
	assigned := localAssigned[:]
	if len(fn.Params) > len(localAssigned) {
		assigned = make([]bool, len(fn.Params))
	}
	assigned = assigned[:len(fn.Params)]
	variadic := functionVariadicParameter(fn.Params)
	nextPosition, namedSeen := 0, false
	for index, argument := range call.Args {
		position, repeated, valid := a.resolveFunctionArgumentPosition(fn.Name, len(call.Args), argument, positions, assigned, variadic, &nextPosition, &namedSeen)
		if !valid {
			continue
		}
		if !repeated {
			assigned[position] = true
		}
		a.checkDeclaredFunctionArgumentType(argument, argTypes[index], fn, fn.Params[position])
	}
	a.checkMissingFunctionArguments(call, fn, assigned)
}

func (a *Analyzer) checkDeclaredFunctionArgumentType(argument *ast.NamedArg, actual *ResolvedType, fn *ast.FnDecl, param *ast.ParamDecl) {
	if actual == nil || actual.Name != builtinChannelName || param.Type == nil || param.Type.Name != builtinChannelName {
		a.checkFunctionArgumentType(argument, actual, param)
		return
	}
	context := allowLocalChannel
	if hasNamedDirective(fn.Directives, "native") {
		context |= nativeChannelModelValues
	}
	expected := a.resolveTypeRefInContext(param.Type, param.Pos, context)
	if conflictingModelChannelABI(expected, actual) {
		a.addError(argument.Value.GetPos(), "channel argument '%s' has an incompatible Go model payload representation / 通道参数 '%s' 的 Go 模型载荷表示不兼容", param.Name, param.Name)
		return
	}
	a.checkResolvedFunctionArgumentType(argument, actual, expected, param.Name)
}

func functionParameterPositions(params []*ast.ParamDecl) map[string]int {
	positions := make(map[string]int, len(params))
	for index, param := range params {
		positions[param.Name] = index
	}
	return positions
}

// Build the secondary index only when a declared function is actually called.
func (a *Analyzer) indexFunctionDeclarations() {
	for _, file := range a.files {
		for _, fn := range file.Functions {
			symbol := a.valueBinding(a.scope.LookupLocal(fn.Name))
			if symbol == nil || symbol.Kind != SymFn {
				continue
			}
			if a.functions == nil {
				a.functions = make(map[string]*ast.FnDecl, len(file.Functions))
			}
			if _, exists := a.functions[fn.Name]; !exists {
				a.functions[fn.Name] = fn
			}
		}
	}
}

func functionVariadicParameter(params []*ast.ParamDecl) int {
	for index, param := range params {
		if param.Spread {
			return index
		}
	}
	return -1
}

func (a *Analyzer) resolveFunctionArgumentPosition(functionName string, argumentCount int, argument *ast.NamedArg, positions map[string]int, assigned []bool, variadic int, nextPosition *int, namedSeen *bool) (int, bool, bool) {
	if argument.Name != "" {
		*namedSeen = true
		position, exists := positions[argument.Name]
		if !exists {
			a.addError(argument.Value.GetPos(), "unknown argument '%s' in call to '%s' / 调用 '%s' 时存在未知参数 '%s'", argument.Name, functionName, functionName, argument.Name)
			return 0, false, false
		}
		position, valid := a.rejectDuplicateFunctionArgument(argument, position, assigned)
		return position, false, valid
	}
	if *namedSeen {
		a.addError(argument.Value.GetPos(), "positional argument cannot follow named arguments in call to '%s' / 调用 '%s' 时位置参数不能出现在命名参数之后", functionName, functionName)
		return 0, false, false
	}
	if *nextPosition >= len(assigned) {
		a.addError(argument.Value.GetPos(), "%s expects at most %d argument(s), got %d / %s 最多接受 %d 个参数，实际得到 %d 个", functionName, len(assigned), argumentCount, functionName, len(assigned), argumentCount)
		return 0, false, false
	}
	position := *nextPosition
	if position == variadic {
		return position, true, true
	}
	*nextPosition++
	position, valid := a.rejectDuplicateFunctionArgument(argument, position, assigned)
	return position, false, valid
}

func (a *Analyzer) rejectDuplicateFunctionArgument(argument *ast.NamedArg, position int, assigned []bool) (int, bool) {
	if assigned[position] {
		a.addError(argument.Value.GetPos(), "duplicate argument '%s' / 参数 '%s' 重复", argument.Name, argument.Name)
		return 0, false
	}
	return position, true
}

func (a *Analyzer) checkFunctionArgumentType(argument *ast.NamedArg, actual *ResolvedType, param *ast.ParamDecl) {
	if _, lambda := argument.Value.(*ast.LambdaExpr); lambda {
		a.addError(argument.Value.GetPos(), "lambda cannot be passed to parameter '%s'; function values are not supported / 参数 '%s' 不接受 lambda，当前不支持函数值", param.Name, param.Name)
		return
	}
	if ref := param.Type; ref != nil && len(ref.Tuple) == 0 && len(ref.TypeArgs) == 0 {
		if base := a.types[ref.Name]; base != nil {
			// Assignment checks only read the type; keep qualifiers on the stack.
			expected := *base
			expected.Nullable, expected.IsList = ref.Nullable, ref.IsList
			a.checkResolvedFunctionArgumentType(argument, actual, &expected, param.Name)
			return
		}
	}
	expected := a.resolveTypeRef(param.Type, param.Pos)
	a.checkResolvedFunctionArgumentType(argument, actual, expected, param.Name)
}

func (a *Analyzer) checkResolvedFunctionArgumentType(argument *ast.NamedArg, actual, expected *ResolvedType, name string) {
	if actual == nil || expected == nil || isTypeAssignable(expected, actual) {
		return
	}
	a.addError(argument.Value.GetPos(), "argument '%s' expects '%s', got '%s' / 参数 '%s' 需要 '%s'，实际得到 '%s'", name, formatResolvedType(expected), formatResolvedType(actual), name, formatResolvedType(expected), formatResolvedType(actual))
}

func (a *Analyzer) checkMissingFunctionArguments(call *ast.CallExpr, fn *ast.FnDecl, assigned []bool) {
	for index, param := range fn.Params {
		if assigned[index] || param.Default != nil || param.Spread {
			continue
		}
		a.addError(call.Pos, "missing required argument '%s' in call to '%s' / 调用 '%s' 时缺少必填参数 '%s'", param.Name, fn.Name, fn.Name, param.Name)
	}
}

// The reserved my receiver exposes claims. Database loads use a model receiver.
func (a *Analyzer) rejectIdentityLoad(member *ast.MemberExpr, scope *Scope) bool {
	receiver, ok := member.Object.(*ast.Ident)
	if !ok || receiver.Name != "my" {
		return false
	}
	if scope.LookupReadOnly(receiver.Name) == nil {
		a.checkExpr(receiver, scope)
		return true
	}
	a.addError(member.Pos, "my.load is not supported. Load the model explicitly with Model.load(key) / my.load 不受支持，请使用 Model.load(key) 显式加载模型")
	return true
}

// injectCRUDScope returns the predicate scope and its resolved model.
// Reuse the caller scope when arguments do not read row fields.
func (a *Analyzer) injectCRUDScope(e *ast.CallExpr, scope *Scope, needsFields bool) (*Scope, *ResolvedType) {
	var modelType *ResolvedType

	// function-style: find(User, where: ...)
	if ident, ok := e.Func.(*ast.Ident); ok && isCRUDOp(ident.Name) && len(e.Args) > 0 {
		modelType = modelDeclaration(e.Args[0].Value, scope)
	}

	// Resolve chain receivers through their actual binding, including query aliases.
	if modelType == nil {
		modelType = a.resolveChainModelType(e, scope)
	}

	if modelType == nil {
		return scope, nil
	}
	a.recordCacheModelRead(e, modelType)
	if !needsFields {
		return scope, modelType
	}

	if comparison := comparisonScope(scope, modelType, e); comparison != nil {
		return comparison, modelType
	}
	callScope := newCRUDScope(scope, modelType)
	// warn about ambiguous identifiers: field name shadows an outer scope symbol
	a.warnAmbiguousCRUDFields(e, callScope, scope)
	return callScope, modelType
}

// warnAmbiguousCRUDFields warns when a CRUD-injected field name shadows a symbol from the outer scope.
// Only checks "where:" args — other named args (id:, title:, etc.) have clear semantics.
func (a *Analyzer) warnAmbiguousCRUDFields(e *ast.CallExpr, callScope *Scope, outerScope *Scope) {
	for _, arg := range e.Args {
		if arg.Name == "where" {
			a.collectAmbiguousIdents(arg.Value, callScope, outerScope)
		}
	}
}

// collectAmbiguousIdents walks an expression tree and warns about identifiers
// that match both a CRUD-injected field and an outer scope symbol.
func (a *Analyzer) collectAmbiguousIdents(expr ast.Expr, callScope *Scope, outerScope *Scope) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.Ident:
		// bare ident is not ambiguous on its own — only same-name comparison (x == x) is.
		// No executable code here; Go coverage considers this switch branch uncoverable.
	case *ast.BinaryExpr:
		a.checkBinaryAmbiguity(e, callScope, outerScope)
	case *ast.UnaryExpr:
		a.collectAmbiguousIdents(e.Value, callScope, outerScope)
	case *ast.CallExpr:
		for _, arg := range e.Args {
			a.collectAmbiguousIdents(arg.Value, callScope, outerScope)
		}
	case *ast.MemberExpr:
		a.collectAmbiguousIdents(e.Object, callScope, outerScope)
	}
}

func (a *Analyzer) checkBinaryAmbiguity(e *ast.BinaryExpr, callScope *Scope, outerScope *Scope) {
	if itMemberField(e.Left) != "" || itMemberField(e.Right) != "" {
		return
	}
	leftIdent, leftOk := e.Left.(*ast.Ident)
	rightIdent, rightOk := e.Right.(*ast.Ident)
	if leftOk && rightOk && leftIdent.Name == rightIdent.Name {
		fieldSym := callScope.LookupLocal(leftIdent.Name)
		outerSym := outerScope.Lookup(leftIdent.Name)
		if fieldSym != nil && fieldSym.Kind == SymField && outerSym != nil {
			a.addWarning(leftIdent.Pos,
				"ambiguous: '%s' == '%s' — both refer to same name, use 'it.%s' for field / 歧义：'%s' == '%s'，请用 'it.%s' 指定字段",
				leftIdent.Name, rightIdent.Name, leftIdent.Name, leftIdent.Name, rightIdent.Name, leftIdent.Name)
		}
		return
	}
	a.collectAmbiguousIdents(e.Left, callScope, outerScope)
	a.collectAmbiguousIdents(e.Right, callScope, outerScope)
}

// itMemberField returns the field name if expr is `it.fieldName`, empty string otherwise.
func itMemberField(expr ast.Expr) string {
	m, ok := expr.(*ast.MemberExpr)
	if !ok {
		return ""
	}
	ident, ok := m.Object.(*ast.Ident)
	if !ok || ident.Name != "it" {
		return ""
	}
	return m.Field
}

// A direct comparison can only refer to its two operand roots and the
// implicit row. Keep caller bindings, field precedence and per-query usage
// tracking without copying every relation into each predicate's scope.
func comparisonScope(parent *Scope, model *ResolvedType, call *ast.CallExpr) *Scope {
	if len(call.Args) != 1 || call.Args[0].Name != "" || len(model.Parents) != 0 || len(model.Fields) < 3 {
		return nil
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Field != "where" {
		return nil
	}
	comparison, ok := call.Args[0].Value.(*ast.BinaryExpr)
	if !ok || !isComparisonOp(comparison.Op) {
		return nil
	}
	left, simpleLeft := comparisonRoot(comparison.Left)
	right, simpleRight := comparisonRoot(comparison.Right)
	if !simpleLeft || !simpleRight {
		return nil
	}

	scope := &Scope{parent: parent, symbols: make(map[string]*Symbol, 3)}
	var symbols [3]Symbol
	for i, name := range [...]string{"it", left, right} {
		if field := model.Fields[name]; field != nil {
			symbols[i] = Symbol{Name: name, Kind: SymField, Type: field.Type}
		} else if i == 0 {
			symbols[i] = Symbol{Name: "it", Kind: SymVariable, Type: model}
		} else {
			continue
		}
		scope.symbols[name] = &symbols[i]
	}
	return scope
}

func comparisonRoot(expr ast.Expr) (string, bool) {
	switch value := expr.(type) {
	case *ast.Literal:
		return "", true
	case *ast.Ident:
		return value.Name, true
	case *ast.MemberExpr:
		if root, ok := value.Object.(*ast.Ident); ok {
			return root.Name, true
		}
	}
	return "", false
}

func newCRUDScope(parent *Scope, model *ResolvedType) *Scope {
	count := len(model.Fields) + 1
	for _, ancestor := range model.Parents {
		count += len(ancestor.Fields)
	}
	scope := &Scope{parent: parent, symbols: make(map[string]*Symbol, count)}
	// Each query owns its symbols because lookup records usage.
	symbols := make([]Symbol, count)
	symbols = defineFieldsInScope(scope, model, symbols, false)
	for _, ancestor := range model.Parents {
		symbols = defineFieldsInScope(scope, ancestor, symbols, true)
	}
	if scope.symbols["it"] == nil {
		// Inject 'it' after the fields to preserve same-name field precedence.
		symbols[0] = Symbol{Name: "it", Kind: SymVariable, Type: model}
		scope.symbols["it"] = &symbols[0]
	}
	return scope
}

func defineFieldsInScope(scope *Scope, typ *ResolvedType, symbols []Symbol, inherited bool) []Symbol {
	index := 0
	for fieldName, field := range typ.Fields {
		if inherited && scope.symbols[fieldName] != nil {
			continue
		}
		symbols[index] = Symbol{
			Name: fieldName,
			Kind: SymField,
			Type: field.Type,
		}
		scope.symbols[fieldName] = &symbols[index]
		index++
	}
	return symbols[index:]
}

// inferCallReturnType infers the return type of a call expression.
func (a *Analyzer) inferCallReturnType(e *ast.CallExpr) *ResolvedType {
	// function-style CRUD: find(User, ...)
	if ident, ok := e.Func.(*ast.Ident); ok {
		if isCRUDOp(ident.Name) && len(e.Args) > 0 {
			return a.inferCRUDReturnType(e, ident.Name)
		}
		sym := a.valueBinding(a.scope.Lookup(ident.Name))
		if sym != nil {
			return sym.Type
		}
		return nil
	}
	// chain-style CRUD: User.find(...)
	if method, modelName := chainCRUDInfo(e); method != "" {
		return a.inferChainCRUDReturnType(e, method, modelName)
	}
	return nil
}

// inferCRUDReturnType infers the return type for CRUD operations.
func (a *Analyzer) inferCRUDReturnType(e *ast.CallExpr, opName string) *ResolvedType {
	// aggregate/groupBy/raw/paginate have dynamic return types
	if isDynamicReturnCRUD(opName) {
		return nil
	}
	modelIdent, ok := e.Args[0].Value.(*ast.Ident)
	if !ok {
		return nil
	}
	modelType, ok := a.types[modelIdent.Name]
	if !ok {
		return nil
	}
	switch opName {
	case "find":
		return a.inferFindReturnType(e, modelType)
	case "findFirst":
		return modelType.AsNullable()
	case "findMany", "createMany":
		return modelType.AsList()
	case "create", "update", "upsert", "delete", "save":
		return modelType
	case "deleteMany", "updateMany", "count":
		return a.types["Int"]
	case "exists":
		return a.types["Boolean"]
	}
	// unreachable: all known CRUD ops are handled above or filtered by isDynamicReturnCRUD;
	// kept as defensive fallback.
	return modelType
}

// isDynamicReturnCRUD returns true for CRUD ops with dynamic return types.
func isDynamicReturnCRUD(opName string) bool {
	switch opName {
	case "aggregate", "groupBy", "raw", "paginate":
		return true
	}
	return false
}

// inferFindReturnType returns list type for where queries, non-nullable for id queries
// (find auto-throws NotFound when record is missing; use first() for nullable).
func (a *Analyzer) inferFindReturnType(e *ast.CallExpr, modelType *ResolvedType) *ResolvedType {
	for _, arg := range e.Args {
		if arg.Name == "where" {
			return modelType.AsList()
		}
	}
	return modelType
}

// Every load argument is a key in the caller's scope, including fields
// named order or limit. Loads never take query modifiers or predicates.
func (a *Analyzer) checkModelLoad(call *ast.CallExpr, model *ResolvedType, scope *Scope) *ResolvedType {
	argTypes := make([]*ResolvedType, len(call.Args))
	for i, arg := range call.Args {
		argTypes[i] = a.checkExpr(arg.Value, scope)
	}
	if a.scopeState.tracking() {
		a.recordScopedQuery(call, scope, false)
	}
	a.checkLoadArguments(call, model, argTypes)
	return a.inferLoadReturnType(call, model)
}

// inferLoadReturnType infers the return type for Model.load(...).
// No named args → PK load → nullable model (single result)
// Named args → FK/multi-condition load → list of models
func (a *Analyzer) inferLoadReturnType(e *ast.CallExpr, modelType *ResolvedType) *ResolvedType {
	hasNamedArgs := false
	for _, arg := range e.Args {
		if arg.Name != "" {
			hasNamedArgs = true
			break
		}
	}
	if hasNamedArgs {
		return modelType.AsList() // FK load returns list
	}
	return modelType.AsNullable() // Missing primary keys are represented explicitly.
}

func (a *Analyzer) checkLoadArguments(e *ast.CallExpr, modelType *ResolvedType, argTypes []*ResolvedType) {
	if modelType == nil {
		return
	}
	modelName := modelType.Name
	a.recordCacheModelRead(e, modelType)
	if len(e.Args) == 0 {
		a.addError(e.Pos, "%s.load requires one primary key or named lookup fields / %s.load 需要主键或命名查询字段", modelName, modelName)
		return
	}
	namedCount := 0
	for _, arg := range e.Args {
		if arg.Name != "" {
			namedCount++
		}
	}
	if namedCount == 0 {
		a.checkPrimaryKeyLoadArguments(e, modelType, argTypes)
		return
	}
	if namedCount != len(e.Args) {
		a.addError(e.Pos, "%s.load cannot mix positional and named arguments / %s.load 不能混用位置参数和命名参数", modelName, modelName)
		return
	}
	a.checkNamedLoadArguments(e, modelType, argTypes)
}

func (a *Analyzer) checkPrimaryKeyLoadArguments(e *ast.CallExpr, modelType *ResolvedType, argTypes []*ResolvedType) {
	if len(e.Args) != 1 {
		a.addError(e.Pos, "%s.load primary-key form expects exactly one argument / %s.load 主键形式只接受一个参数", modelType.Name, modelType.Name)
		return
	}
	idField := resolvedPrimaryKeyField(modelType)
	if idField == nil || idField.Type == nil {
		a.addError(e.Pos, "%s.load requires a declared primary key / %s.load 需要声明有效主键", modelType.Name, modelType.Name)
		return
	}
	if argTypes[0] == nil {
		return
	}
	if !isTypeAssignable(idField.Type, argTypes[0]) {
		a.addError(e.Args[0].Value.GetPos(), "load key expects '%s', got '%s' / load 主键需要 '%s'，得到 '%s'",
			formatResolvedType(idField.Type), formatResolvedType(argTypes[0]), formatResolvedType(idField.Type), formatResolvedType(argTypes[0]))
	}
}

// HasDeclaredPrimaryKey checks the effective fields, including inherited keys.
func (modelType *ResolvedType) HasDeclaredPrimaryKey() bool {
	return resolvedPrimaryKeyField(modelType) != nil
}

func resolvedPrimaryKeyField(modelType *ResolvedType) *FieldInfo {
	if modelType == nil {
		return nil
	}
	for _, field := range modelType.Fields {
		if declaresPrimaryKey(field) {
			return field
		}
	}
	if len(modelType.Parents) > 0 {
		visited := map[*ResolvedType]bool{modelType: true}
		for _, parent := range modelType.Parents {
			if field := inheritedPrimaryKeyField(modelType, parent, visited); field != nil {
				return field
			}
		}
	}
	return nil
}

func declaresPrimaryKey(field *FieldInfo) bool {
	return field != nil && (slices.Contains(field.Directives, "id") || slices.Contains(field.Directives, "serial"))
}

// Match expanded-field precedence: local names and earlier parents shadow later
// declarations. An overridden @id must not reappear through another ancestor.
func inheritedPrimaryKeyField(root, current *ResolvedType, visited map[*ResolvedType]bool) *FieldInfo {
	if current == nil || visited[current] {
		return nil
	}
	visited[current] = true
	for _, field := range current.Fields {
		if declaresPrimaryKey(field) && root.LookupField(field.Name) == field {
			return field
		}
	}
	for _, parent := range current.Parents {
		if field := inheritedPrimaryKeyField(root, parent, visited); field != nil {
			return field
		}
	}
	return nil
}

func (a *Analyzer) checkNamedLoadArguments(e *ast.CallExpr, modelType *ResolvedType, argTypes []*ResolvedType) {
	seen := make(map[string]bool, len(e.Args))
	for i, arg := range e.Args {
		if seen[arg.Name] {
			a.addError(arg.Value.GetPos(), "duplicate load field '%s' / load 字段 '%s' 重复", arg.Name, arg.Name)
			continue
		}
		seen[arg.Name] = true
		field := modelType.LookupField(arg.Name)
		if field == nil || field.Type == nil {
			a.addError(arg.Value.GetPos(), "model '%s' has no load field '%s' / 模型 '%s' 没有 load 字段 '%s'", modelType.Name, arg.Name, modelType.Name, arg.Name)
			continue
		}
		if a.rejectEncryptedColumn(field, arg.Value.GetPos(), "load key") {
			continue
		}
		if !isLoadKeyType(field) {
			a.addError(arg.Value.GetPos(), "load field '%s' must be Int, String, or UUID / load 字段 '%s' 必须是 Int、String 或 UUID", arg.Name, arg.Name)
			continue
		}
		if !a.isLoadFieldVisible(modelType.Name, arg.Name) {
			a.addError(arg.Value.GetPos(), "load field '%s' not declared in extend %s / load 字段 '%s' 未在 extend %s 中声明", arg.Name, modelType.Name, arg.Name, modelType.Name)
			continue
		}
		if argTypes[i] != nil && !isTypeAssignable(field.Type, argTypes[i]) {
			a.addError(arg.Value.GetPos(), "load field '%s' expects '%s', got '%s' / load 字段 '%s' 需要 '%s'，得到 '%s'",
				arg.Name, formatResolvedType(field.Type), formatResolvedType(argTypes[i]), arg.Name, formatResolvedType(field.Type), formatResolvedType(argTypes[i]))
		}
	}
}

func isLoadKeyType(field *FieldInfo) bool {
	if field.Nullable || field.Computed || field.Type.Nullable || field.Type.IsList {
		return false
	}
	switch field.Type.Kind {
	case TypeInt, TypeString, TypeUUID:
		return true
	default:
		return false
	}
}

func (a *Analyzer) isLoadFieldVisible(modelName, fieldName string) bool {
	if a.moduleMap == nil || a.currentFile == nil {
		return true
	}
	ownerModule := a.typeOwners.ownerOf(modelName)
	currentModule := a.moduleMap[a.currentFile.Name]
	if currentModule == nil || ownerModule == "" || ownerModule == currentModule.Name || a.isCommonModule(ownerModule) || currentModule.IsCommon {
		return true
	}
	return a.extendFieldVisible[currentModule.Name] != nil && a.extendFieldVisible[currentModule.Name][modelName] != nil &&
		a.extendFieldVisible[currentModule.Name][modelName][fieldName]
}

// inferChainCRUDReturnType infers the return type for chain-style CRUD: Model.find(...), Model.create(...), etc.
func (a *Analyzer) inferChainCRUDReturnType(e *ast.CallExpr, method string, modelName string) *ResolvedType {
	if isDynamicReturnCRUD(method) {
		return nil
	}
	modelType, ok := a.types[modelName]
	if !ok {
		return nil
	}
	switch method {
	case "find":
		return a.inferFindReturnType(e, modelType)
	case "load":
		return a.inferLoadReturnType(e, modelType)
	default:
		return a.resolveQueryMethod(method, modelType, nil, nil)
	}
}

// checkChainCreateRequiredFields checks required fields for chain-style User.create(...).
func (a *Analyzer) checkChainCreateRequiredFields(e *ast.CallExpr) {
	_, modelName := chainCRUDInfo(e)
	modelType, ok := a.types[modelName]
	if !ok || modelType.Fields == nil {
		return
	}
	provided := providedCreateFields(e.Args)
	for _, field := range modelType.Fields {
		if isAutoManagedField(field) || provided[field.Name] {
			continue
		}
		a.addWarning(e.Pos, "missing required field '%s' in %s.create(...) / %s.create(...) 缺少必填字段 '%s'",
			field.Name, modelName, modelName, field.Name)
	}
}

// checkCreateRequiredFields checks that all required fields are provided in create().
func (a *Analyzer) checkCreateRequiredFields(e *ast.CallExpr) {
	if len(e.Args) == 0 {
		return
	}
	modelIdent, ok := e.Args[0].Value.(*ast.Ident)
	if !ok {
		return
	}
	modelType, ok := a.types[modelIdent.Name]
	if !ok || modelType.Fields == nil {
		return
	}
	provided := providedCreateFields(e.Args[1:])
	for _, field := range modelType.Fields {
		if isAutoManagedField(field) || provided[field.Name] {
			continue
		}
		a.addWarning(e.Pos, "missing required field '%s' in create(%s, ...) / create(%s, ...) 缺少必填字段 '%s'",
			field.Name, modelIdent.Name, modelIdent.Name, field.Name)
	}
}

func providedCreateFields(args []*ast.NamedArg) map[string]bool {
	provided := make(map[string]bool, len(args))
	for _, arg := range args {
		provided[arg.Name] = true
	}
	return provided
}

// isAutoManagedField returns true for fields that don't need explicit values in create().
func isAutoManagedField(field *FieldInfo) bool {
	if field.Nullable || field.HasDefault || field.Computed || field.IsMethod {
		return true
	}
	if hasDirective(field.Directives, "auto") || declaresPrimaryKey(field) {
		return true
	}
	// Relation fields (model type or list of model) are not database columns
	if field.Type != nil && (field.Type.Kind == TypeModel || field.Type.IsList) {
		return true
	}
	return field.Name == "createdAt" || field.Name == "updatedAt" || field.Name == "deletedAt" || field.Name == "id"
}

func hasDirective(directives []string, name string) bool {
	for _, d := range directives {
		if d == name {
			return true
		}
	}
	return false
}

// isCRUDIdent returns true if the call is a CRUD operation (function-style or chain-style).
// isCRUDCall returns true if the call is a CRUD operation (function-style or chain-style).
func isCRUDCall(e *ast.CallExpr) bool {
	if ident, ok := e.Func.(*ast.Ident); ok && isDBQueryOp(ident.Name) {
		return true
	}
	if member, ok := e.Func.(*ast.MemberExpr); ok && isDBQueryOp(member.Field) {
		return true
	}
	return false
}

func isCRUDIdent(e *ast.CallExpr) bool {
	if ident, ok := e.Func.(*ast.Ident); ok {
		return isCRUDOp(ident.Name)
	}
	// chain-style: Model.find(...), User.create(...)
	if member, ok := e.Func.(*ast.MemberExpr); ok {
		return isCRUDOp(member.Field)
	}
	return false
}

// chainCRUDInfo extracts the CRUD method name and model name from a chain-style call.
// Supports both direct chain (User.find(...)) and query chain (User.where(...)).
// Returns ("", "") if not a chain-style CRUD/query call.
func chainCRUDInfo(e *ast.CallExpr) (method string, modelName string) {
	member, ok := e.Func.(*ast.MemberExpr)
	if !ok {
		return "", ""
	}
	if !isCRUDOp(member.Field) && !isQueryMethod(member.Field) {
		return "", ""
	}
	// direct: User.where(...)
	if ident, ok := member.Object.(*ast.Ident); ok {
		return member.Field, ident.Name
	}
	return member.Field, ""
}

// checkCrossModuleCRUD restricts cross-module models to load() only.
// e.g., User.find(id) in post module → error; User.load(id) → ok.
func (a *Analyzer) checkCrossModuleCRUD(e *ast.CallExpr, scope *Scope) {
	if a.moduleMap == nil || a.currentFile == nil {
		return
	}
	switch target := e.Func.(type) {
	case *ast.MemberExpr:
		if isQueryMethod(target.Field) && !target.DeclaredField {
			a.checkCrossModuleModelCRUD(e, target.Field, ast.QueryReceiverModelName(target.Object))
		}
	case *ast.Ident:
		if isCRUDOp(target.Name) {
			if model, _ := a.queryModelArguments(e, scope); model != nil {
				a.checkCrossModuleModelCRUD(e, target.Name, model.Name)
			}
		}
	}
}

func (a *Analyzer) checkCrossModuleModelCRUD(e *ast.CallExpr, method, modelName string) {
	if a.moduleMap == nil || a.currentFile == nil || modelName == "" || method == "load" {
		return
	}
	ownerMod := a.typeOwners.ownerOf(modelName)
	if ownerMod == "" {
		return
	}
	mi := a.moduleMap[a.currentFile.Name]
	if mi == nil {
		return
	}
	// Same module or common module — all ops allowed
	if ownerMod == mi.Name || a.isCommonModule(ownerMod) || mi.IsCommon {
		return
	}
	// Cross-module: only load is allowed
	a.addError(e.Pos,
		"cross-module model '%s' can only use 'load', not '%s' — use %s.load(id) / 跨模块 model '%s' 只能用 load，不能用 '%s'",
		modelName, method, modelName, modelName, method)
}

// resolveChainModelType resolves the underlying model type from a chain call on a variable.
// e.g., orders.sum(total) where orders: TypeQueryBuilder → returns the model type.
func (a *Analyzer) resolveChainModelType(e *ast.CallExpr, scope *Scope) *ResolvedType {
	member, ok := e.Func.(*ast.MemberExpr)
	if !ok {
		return nil
	}
	return a.resolveModelFromExpr(member.Object, scope)
}

// resolveModelFromExpr extracts the underlying model type from an expression.
// Handles: Ident (variable), MemberExpr (Model.where), CallExpr (Order.where(...).sum).
func (a *Analyzer) resolveModelFromExpr(expr ast.Expr, scope *Scope) *ResolvedType {
	switch obj := expr.(type) {
	case *ast.Ident:
		// variable: orders.sum(total) — look up variable type
		sym := scope.Lookup(obj.Name)
		if sym != nil && sym.Type != nil {
			if sym.Type.Kind == TypeQueryBuilder && sym.Type.ModelType != nil {
				return sym.Type.ModelType
			}
			if sym.Type.Kind == TypeModel {
				return sym.Type
			}
		}
		// model name directly: Order.sum(total)
		if t := a.types[obj.Name]; t != nil && t.Kind == TypeModel {
			return t
		}
	case *ast.CallExpr:
		// chained call: Order.where(...).sum(total) — recurse into the call's func
		if m, ok := obj.Func.(*ast.MemberExpr); ok {
			return a.resolveModelFromExpr(m.Object, scope)
		}
	}
	return nil
}

// isQueryModifierArg returns true for CRUD named args that use query modifier syntax.
// isOrderByMethod returns true if the call is an orderBy chain method
// whose args are sort expressions (field.desc, field.asc), not normal expressions.
func isOrderByMethod(e *ast.CallExpr) bool {
	member, ok := e.Func.(*ast.MemberExpr)
	if !ok {
		return false
	}
	return member.Field == "orderBy"
}

func isQueryModifierArg(name string) bool {
	switch name {
	case "order", "select", "include", "distinct",
		"by", "sum", "avg", "min", "max",
		"having", "page", "pageSize", "cursor", "limit",
		"params":
		return true
	}
	return false
}

func isCRUDOp(name string) bool {
	switch name {
	case "find", "findFirst", "findMany",
		"create", "createMany",
		"update", "updateMany",
		"delete", "deleteMany",
		"upsert", "count", "exists",
		"aggregate", "groupBy", "raw", "paginate",
		"save", "load":
		return true
	}
	return false
}

// isDBQueryOp returns true for operations that trigger a database query.
// Used to forbid DB queries inside collection lambdas.
// Excludes aggregate methods (sum, avg, count, etc.) which are valid in groupBy lambdas.
func isDBQueryOp(name string) bool {
	switch name {
	case "find", "findFirst", "findMany",
		"create", "createMany",
		"update", "updateMany",
		"delete", "deleteMany",
		"upsert", "raw", "load":
		return true
	}
	return false
}

// isAggregateFieldRefCall returns true for aggregate/groupBy calls whose args
// are field name references (not variables) and should not be expression-checked.
func isAggregateFieldRefCall(e *ast.CallExpr) bool {
	if ident, ok := e.Func.(*ast.Ident); ok {
		return ident.Name == "aggregate" || ident.Name == "groupBy"
	}
	if member, ok := e.Func.(*ast.MemberExpr); ok {
		return member.Field == "aggregate" || member.Field == "groupBy"
	}
	return false
}

func (a *Analyzer) checkBinaryExpr(e *ast.BinaryExpr, scope *Scope) *ResolvedType {
	left := a.checkExpr(e.Left, scope)
	if e.Op == "is" {
		return a.checkTypeTestExpr(e, left)
	}
	var right *ResolvedType
	if e.Op == "&&" || e.Op == "||" {
		right = a.checkLogicalRightOperand(e, scope)
	} else {
		right = a.checkExpr(e.Right, scope)
	}
	if e.Op == "<-" {
		return a.checkChannelSend(left, right, e.Pos)
	}
	if e.Op == "in" {
		return a.checkValueMembership(e, left, right)
	}
	if (e.Op == "==" || e.Op == "!=") && sealedComparisonLacksValue(e.Left, e.Right, left, right) {
		a.reportUnresolvedSealedComparison(e.Pos)
		return a.types["Boolean"]
	}
	return a.checkBinaryOp(e.Op, left, right, e.Pos, valueComparison)
}

func (a *Analyzer) checkLogicalRightOperand(expr *ast.BinaryExpr, scope *Scope) *ResolvedType {
	if narrowed := narrowCondition(expr.Left, expr.Op == "&&", scope, nil); narrowed != nil {
		scope = narrowed
	}
	if !a.tracksSealedProofs() {
		return a.checkExpr(expr.Right, scope)
	}
	evaluated, known := logicalRightEvaluated(expr)
	if !known || evaluated || sealedProofReadsOnly(expr.Right) {
		return a.checkExpr(expr.Right, scope)
	}
	// Keep syntax and type diagnostics on the skipped path without merging its writes.
	previous, writes := a.sealedProofBoundary, a.sealedWriteVersion
	right := a.checkSkippedLogicalOperand(expr.Right, scope)
	a.sealedProofBoundary, a.sealedWriteVersion = previous, writes
	return right
}

func (a *Analyzer) checkSkippedLogicalOperand(expr ast.Expr, scope *Scope) *ResolvedType {
	// A root when already isolates effects between its branches and merges only at the end.
	if branch, ok := expr.(*ast.WhenExpr); ok && scope.hasSealedProof() {
		result := a.checkWhenFlow(branch, scope, whenMergedValue, false)
		a.recordCheckedExpression(branch, result)
		return result
	}
	child := scope.Child()
	a.sealedProofBoundary = child
	return a.checkExpr(expr, child)
}

func (a *Analyzer) checkUnaryExpr(e *ast.UnaryExpr, scope *Scope) *ResolvedType {
	if literal, ok := signedIntegralLiteral(e); ok {
		resolved := a.integralLiteralType(literal, true)
		a.setExprResolvedType(literal, resolved)
		return resolved
	}
	if e.Op == "throw" {
		e.Value = a.checkThrownValue(e.Value, scope, e.Pos)
		return nil // throw never returns
	}
	previous := a.resultOperand
	if e.Op == "?" {
		a.resultOperand, _ = e.Value.(*ast.CallExpr)
	}
	inner := a.checkExpr(e.Value, scope)
	if e.Op == "<-" {
		return a.checkChannelReceive(inner, e.Pos)
	}
	if e.Op == "?" {
		a.resultOperand = previous
		if _, ok := e.Value.(*ast.CallExpr); !ok {
			a.addError(e.Pos, "operator '?' must be applied directly to a Result<T> call / 运算符 '?' 必须直接用于 Result<T> 调用")
		}
		if inner == nil || inner.Kind != TypeGeneric || inner.Name != "Result" || len(inner.TypeArgs) != 1 {
			name := "unknown"
			if inner != nil && inner.Name != "" {
				name = inner.Name
			}
			a.addError(e.Pos, "operator '?' requires Result<T>, got '%s' / 运算符 '?' 需要 Result<T>，得到 '%s'", name, name)
			return &ResolvedType{Kind: TypeUnknown, Name: "Unknown"}
		}
		result := cloneResolvedType(inner.TypeArgs[0])
		e.ResultValueNullable = result.Nullable
		result.Nullable = result.Nullable || inner.Nullable
		return result
	}
	if e.Op == "!" {
		return a.checkBooleanNegation(inner, e.Pos)
	}
	if e.Op == "-" && inner != nil {
		if inner.Nullable || inner.IsList || inner.Kind != TypeInt && inner.Kind != TypeFloat && inner.Kind != TypeDecimal && inner.Kind != TypeDuration {
			a.addError(e.Pos, "numeric negation requires non-null Int, Float, Decimal or Duration / 数值取负需要非空 Int、Float、Decimal 或 Duration")
		}
	}
	return inner
}

func (a *Analyzer) checkBooleanNegation(inner *ResolvedType, pos token.Position) *ResolvedType {
	if inner != nil && !inner.IsNonNullBoolean() {
		a.addError(pos, "operator '!' requires non-null Boolean, got '%s' / 运算符 '!' 需要非空 Boolean，得到 '%s'", formatResolvedType(inner), formatResolvedType(inner))
	}
	return inner
}

func (a *Analyzer) checkElvisExpr(e *ast.ElvisExpr, scope *Scope) *ResolvedType {
	leftType := a.checkExpr(e.Left, scope)
	rightType := a.checkExpr(e.Right, scope.Child())
	if leftType == nil {
		return nil
	}
	// A throwing guard proves the original is present; a fallback does not.
	if thrown, ok := e.Right.(*ast.UnaryExpr); ok && thrown.Op == "throw" {
		if leftType.IsNonNullBoolean() {
			a.errors = append(a.errors, Error{metadata: removedBooleanElvisGuardError, Pos: e.Pos,
				Message: "Boolean '?: throw' guards have been removed; use an explicit if guard, e.g. if !allowed { throw ... } / Boolean 的 '?: throw' 守卫已移除，请用显式 if 守卫，如 if !allowed { throw ... }"})
			return leftType
		}
		if ident, ok := e.Left.(*ast.Ident); ok {
			scope.Narrow(ident.Name, leftType.AsNonNull())
		}
		return leftType.AsNonNull()
	}
	if leftType.Kind == TypeUnknown && leftType.Name == "null" {
		return rightType
	}
	if rightType == nil {
		return leftType
	}
	if !isTypeAssignable(leftType.AsNullable(), rightType) {
		a.addError(e.Right.GetPos(), "default value type mismatch: expected '%s', got '%s' / 默认值类型不匹配：需要 '%s'，得到 '%s'", formatResolvedType(leftType), formatResolvedType(rightType), formatResolvedType(leftType), formatResolvedType(rightType))
	}
	result := cloneResolvedType(leftType)
	result.Nullable = leftType.Nullable && rightType.Nullable
	return result
}

func (a *Analyzer) checkWhenExpr(e *ast.WhenExpr, scope *Scope) *ResolvedType {
	return a.checkWhen(e, scope, whenMergedValue)
}

func (a *Analyzer) checkWhen(e *ast.WhenExpr, scope *Scope, usage whenResultUsage) *ResolvedType {
	if !a.tracksSealedProofs() || !scope.hasSealedProof() {
		return a.checkWhenBranches(e, scope, usage)
	}
	return a.checkWhenFlow(e, scope, usage, true)
}

func (a *Analyzer) checkWhenFlow(e *ast.WhenExpr, scope *Scope, usage whenResultUsage, mergeProofs bool) *ResolvedType {
	conditionScope := scope
	previous := a.sealedProofBoundary
	writes := a.sealedWriteVersion
	if !sealedProofReadsOnly(e.Subject) {
		conditionScope = scope.Child()
	} else {
		for _, branch := range e.Branches {
			if !sealedProofReadsOnly(branch.Condition) {
				conditionScope = scope.Child()
				break
			}
		}
	}
	if conditionScope != scope {
		a.sealedProofBoundary = conditionScope
	}
	result := a.checkWhenBranches(e, conditionScope, usage)
	a.sealedProofBoundary = previous
	if mergeProofs && a.sealedWriteVersion != writes {
		a.mergeSealedProofWrites(scope, func(name string) bool {
			return sealedProofWhen(e, name).writes&sealedNext != 0
		})
	}
	return result
}

func (a *Analyzer) checkWhenBranches(e *ast.WhenExpr, scope *Scope, usage whenResultUsage) *ResolvedType {
	if isChannelSelect(e) {
		return a.checkChannelSelect(e, scope, usage)
	}
	var subjectType *ResolvedType
	var resultType *ResolvedType
	if e.Subject != nil {
		subjectType = a.checkExpr(e.Subject, scope)
	}
	boundSubject, _ := e.Subject.(*ast.Ident)
	narrowSubject := boundSubject != nil && subjectType != nil && subjectType.Kind == TypeSealed
	// check duplicate branches
	seenBranches := map[string]bool{}
	for _, b := range e.Branches {
		if b.IsType != "" {
			if seenBranches[b.IsType] {
				a.addError(e.Pos, "duplicate when branch 'is %s' / 重复的 when 分支 'is %s'", b.IsType, b.IsType)
			}
			seenBranches[b.IsType] = true
			a.checkWhenTypePattern(e, b.IsType, subjectType)
		}
		if b.Condition != nil {
			a.checkWhenCondition(b.Condition, e.Subject, subjectType, scope)
			// Patterns still compare the originally evaluated subject. A
			// condition that may have replaced the binding cannot prove it.
			if narrowSubject && sealedProofExpr(b.Condition, boundSubject.Name).writes&sealedNext != 0 {
				narrowSubject = false
			}
		}
		if b.Body != nil {
			// sealed variant narrowing: inject variant fields into subject
			branchScope := scope
			if b.IsType != "" && narrowSubject {
				branchScope = a.injectSealedVariantFields(scope, subjectType, b.IsType, e.Subject)
			}
			bodyType := a.checkWhenBranchInScope(b.Body, branchScope, usage, branchScope != scope)
			resultType = a.mergeWhenBranchType(resultType, bodyType, b.Body.GetPos(), usage == whenMergedValue)
		}
	}
	if len(seenBranches) != 0 {
		a.rejectMixedWhenPatterns(e.Branches)
	}
	if subjectType != nil && len(e.Branches) > 1 {
		a.checkDistinctWhenValues(e.Branches)
	}
	if e.Else != nil {
		elseType := a.checkWhenBranch(e.Else, scope, usage)
		resultType = a.mergeWhenBranchType(resultType, elseType, e.Else.GetPos(), usage == whenMergedValue)
	}
	a.checkWhenExhaustive(e, subjectType)
	a.checkEmptySealedWhen(e, subjectType, usage != whenStatement)
	return resultType
}

func (a *Analyzer) checkWhenCondition(condition, subjectExpr ast.Expr, subject *ResolvedType, scope *Scope) {
	if membership, ok := condition.(*ast.BinaryExpr); ok && membership.Op == "in" && membership.Left == nil {
		values := a.checkExpr(membership.Right, scope)
		if subjectExpr == nil {
			a.addError(membership.Pos, "an 'in' pattern requires a when subject / 'in' 模式需要 when 主体")
			return
		}
		a.recordCheckedExpression(condition, a.checkValueMembership(membership, subject, values))
		return
	}
	actual := a.checkExpr(condition, scope)
	if subject != nil {
		pos := condition.GetPos()
		if sealedComparisonLacksValue(subjectExpr, condition, subject, actual) {
			a.reportUnresolvedSealedComparison(pos)
			return
		}
		a.checkBinaryOp("==", subject, actual, pos, valueComparison)
	} else if actual != nil && !actual.IsNonNullBoolean() {
		a.addError(condition.GetPos(), "when condition requires non-null Boolean / when 条件必须是非空 Boolean")
	}
}

func (a *Analyzer) mergeWhenBranchType(current, next *ResolvedType, pos token.Position, merged bool) *ResolvedType {
	if merged && a.rejectQueryBuilderResult(pos, next) {
		return current
	}
	if next == nil {
		return current
	}
	if current == nil {
		return next
	}
	if isNullType(current) {
		return next.AsNullable()
	}
	if isNullType(next) {
		return current.AsNullable()
	}
	compatible := sameResolvedTypeIgnoringNullability(current, next)
	if !compatible && conflictingModelChannelABI(current, next) {
		if merged {
			a.addError(pos, "when branches use incompatible Go model channel payload representations / when 分支的 Go 模型通道载荷表示不兼容")
			return current
		}
		// Each discarded branch evaluates independently of the other Go result types.
		compatible = sameTypeIgnoringModelChannelABI(current, next)
	}
	if !compatible {
		a.addError(pos, "when branches must return compatible types, got '%s' and '%s' / when 分支必须返回兼容类型，得到 '%s' 和 '%s'",
			formatResolvedType(current), formatResolvedType(next), formatResolvedType(current), formatResolvedType(next))
		return current
	}
	if next.Nullable {
		return current.AsNullable()
	}
	return current
}

func isNullType(typ *ResolvedType) bool {
	return typ != nil && typ.Kind == TypeUnknown && typ.Name == "null"
}

func (a *Analyzer) checkWhenExhaustive(e *ast.WhenExpr, subject *ResolvedType) {
	if subject != nil && subject.Kind == TypeSealed {
		a.checkSealedWhenExhaustive(e, subject)
		return
	}
	if e.Else != nil {
		return
	}
	if subject != nil && !subject.IsList {
		switch subject.Kind {
		case TypeEnum:
			a.checkEnumWhenExhaustive(e, subject)
			return
		case TypeBool:
			a.checkBooleanWhenExhaustive(e, subject)
			return
		}
	}
	a.addError(e.Pos, "when expression must have 'else' branch / when 表达式必须有 'else' 分支")
}

func (a *Analyzer) checkEnumWhenExhaustive(e *ast.WhenExpr, subject *ResolvedType) {
	matched := make(map[string]bool, len(subject.EnumValues))
	for _, branch := range e.Branches {
		if member, ok := branch.Condition.(*ast.MemberExpr); ok && member.EnumConstant && member.GetTypeTag() == subject.Name {
			matched[member.Field] = true
		}
	}
	for _, name := range subject.EnumValues {
		if !matched[name] {
			a.addError(e.Pos,
				"when on enum '%s' is not exhaustive, missing value '%s' / when 未穷举枚举 '%s'，缺少值 '%s'",
				subject.Name, name, subject.Name, name)
		}
	}
	a.checkWhenNullCoverage(e, subject)
}

func (a *Analyzer) checkBooleanWhenExhaustive(e *ast.WhenExpr, subject *ResolvedType) {
	var matchedTrue, matchedFalse bool
	for _, branch := range e.Branches {
		literal, ok := branch.Condition.(*ast.Literal)
		if ok {
			matchedTrue = matchedTrue || literal.Kind == token.True
			matchedFalse = matchedFalse || literal.Kind == token.False
		}
	}
	if !matchedTrue {
		a.addError(e.Pos, "when on Boolean is not exhaustive, missing true / when 未穷举 Boolean，缺少 true")
	}
	if !matchedFalse {
		a.addError(e.Pos, "when on Boolean is not exhaustive, missing false / when 未穷举 Boolean，缺少 false")
	}
	a.checkWhenNullCoverage(e, subject)
}

func (a *Analyzer) checkWhenNullCoverage(e *ast.WhenExpr, subject *ResolvedType) {
	if !subject.Nullable {
		return
	}
	for _, branch := range e.Branches {
		if literal, ok := branch.Condition.(*ast.Literal); ok && literal.Kind == token.Null {
			return
		}
	}
	a.addError(e.Pos, "when on nullable '%s' is not exhaustive, missing null / when 未穷举可空类型 '%s'，缺少 null", subject.Name, subject.Name)
}

func (a *Analyzer) checkLambdaExpr(e *ast.LambdaExpr, scope *Scope) *ResolvedType {
	childScope := scope.Child()
	if len(e.Params) > 0 {
		// named params: { x -> ... } or { a, b -> ... }
		for _, name := range e.Params {
			childScope.Define(&Symbol{Name: name, Kind: SymVariable})
		}
	} else {
		// implicit 'it' parameter
		childScope.Define(&Symbol{Name: "it", Kind: SymVariable})
	}
	prev := a.inLambda
	previousReturn := a.expectedReturn
	a.inLambda = true
	a.expectedReturn = nil
	a.checkIsolatedLoopBlock(e.Body, childScope, false)
	a.inLambda = prev
	a.expectedReturn = previousReturn
	return nil
}

func (a *Analyzer) literalType(lit *ast.Literal) *ResolvedType {
	switch lit.Kind {
	case token.Int, token.Duration:
		return a.integralLiteralType(lit, false)
	case token.Float:
		a.validateFloatLiteral(lit)
		return a.types["Float"]
	case token.String:
		return a.types["String"]
	case token.True, token.False:
		return a.types["Boolean"]
	case token.Null:
		return &ResolvedType{Kind: TypeUnknown, Name: "null", Nullable: true}
	}
	return nil
}

type comparisonContext uint8

const (
	valueComparison comparisonContext = iota
	sqlComparison
)

func (context comparisonContext) orderable(t *ResolvedType) bool {
	// Duration values have a signed nanosecond order. SQL intervals only
	// expose equality filters through the current backend field contract.
	return !t.IsList && (t.IsOrderable() || context == valueComparison && t.Kind == TypeDuration)
}

func (a *Analyzer) checkBinaryOp(op string, left, right *ResolvedType, pos token.Position, context comparisonContext) *ResolvedType {
	if left == nil || right == nil {
		return nil
	}

	switch op {
	case "+", "-", "*", "/", "%":
		return a.checkArithmeticOp(op, left, right, pos)

	case "==", "!=":
		a.checkComparisonTypes(op, left, right, pos, context)
		return a.types["Boolean"]

	case ">", ">=", "<", "<=":
		// SQL handles a null stored column without dereferencing it. The
		// bound value still needs a non-null operand for the generated call.
		if right.Nullable || left.Nullable && context == valueComparison {
			a.addError(pos, "operator '%s' requires non-null operands, unwrap first / 运算符 '%s' 要求非可空操作数，请先解除可空性", op, op)
		}
		if !context.orderable(left) || !context.orderable(right) {
			a.addError(pos, "operator '%s' requires orderable type on both sides / 运算符 '%s' 的两侧都需要可排序的标量类型", op, op)
		}
		a.checkComparisonTypes(op, left, right, pos, context)
		return a.types["Boolean"]

	case "&&", "||":
		if !left.IsNonNullBoolean() || !right.IsNonNullBoolean() {
			a.addError(pos, "operator '%s' requires non-null Boolean operands / 运算符 '%s' 的两侧都必须是非空 Boolean", op, op)
		}
		return a.types["Boolean"]

	case "in":
		return a.types["Boolean"]

	}

	return nil
}

func (a *Analyzer) checkComparisonTypes(op string, left, right *ResolvedType, pos token.Position, context comparisonContext) {
	equality := op == "==" || op == "!="
	requireValueEquality := equality && context == valueComparison
	if left.Kind == TypeUnknown || right.Kind == TypeUnknown {
		// An empty list has no element type but still cannot be compared as a value.
		if equality && !isNullType(left) && !isNullType(right) {
			a.checkValueEqualityRepresentation(left, right, pos)
		}
		return
	}
	if left.IsList == right.IsList {
		if left.Kind == right.Kind && left.Name == right.Name {
			if !equality || a.checkEqualityTypes(left, right, pos, requireValueEquality) {
				return
			}
		} else if !requireValueEquality && (left.inheritsFrom(right.Name) || right.inheritsFrom(left.Name)) {
			return
		}
	}
	a.reportComparisonMismatch(op, left, right, pos)
}

func (a *Analyzer) reportComparisonMismatch(op string, left, right *ResolvedType, pos token.Position) {
	// A scalar enum literal is not a replacement for a list operand.
	if (op == "==" || op == "!=") && !left.IsList && !right.IsList {
		if left.Kind == TypeEnum && right.Kind == TypeString {
			a.addError(pos, "cannot compare enum '%[1]s' with String, use %[1]s.VALUE / 不能用 String 和枚举 '%[1]s' 比较，请使用 %[1]s.VALUE", left.Name)
			return
		}
		if left.Kind == TypeString && right.Kind == TypeEnum {
			a.addError(pos, "cannot compare String with enum '%[1]s', use %[1]s.VALUE / 不能用 String 和枚举 '%[1]s' 比较，请使用 %[1]s.VALUE", right.Name)
			return
		}
	}
	a.addError(pos, "operator '%[1]s' cannot compare incompatible types '%[2]s' and '%[3]s' / 运算符 '%[1]s' 不能比较不兼容类型 '%[2]s' 与 '%[3]s'",
		op, formatResolvedType(left), formatResolvedType(right))
}

func (a *Analyzer) checkEqualityTypes(left, right *ResolvedType, pos token.Position, requireValueEquality bool) bool {
	if left.Kind == TypeSealed {
		a.checkSealedEquality(left, pos)
		return true
	}
	if left.Name == builtinChannelName && conflictingModelChannelABI(left, right) {
		a.addError(pos, "comparison uses an incompatible Go model channel payload representation / 比较使用了不兼容的 Go 模型通道载荷表示")
		return true
	}
	if !requireValueEquality {
		return true
	}
	if !sameResolvedTypeIgnoringNullability(left, right) {
		return false
	}
	a.checkValueEqualityRepresentation(left, right, pos)
	return true
}

func (a *Analyzer) checkValueEqualityRepresentation(left, right *ResolvedType, pos token.Position) {
	unsupported := left
	if supportsValueEquality(left) {
		if supportsValueEquality(right) {
			return
		}
		unsupported = right
	}
	name := formatResolvedType(unsupported)
	a.addError(pos, "type '%[1]s' does not support equality / 类型 '%[1]s' 不支持相等比较", name)
}

func supportsValueEquality(typ *ResolvedType) bool {
	if typ.IsList {
		return false
	}
	switch typ.Kind {
	case TypeBytes, TypeJSON:
		return false
	case TypeGeneric:
		return typ.Name != builtinPageName && typ.Name != builtinCursorName
	case TypeCustom:
		for _, field := range typ.Fields {
			// Nested object fields are references. Direct slices make the Go value non-comparable.
			if !field.IsMethod && field.Type != nil &&
				(field.Type.IsList || !field.Type.Nullable && (field.Type.Kind == TypeBytes || field.Type.Kind == TypeJSON)) {
				return false
			}
		}
	}
	return true
}

func (a *Analyzer) checkArithmeticOp(op string, left, right *ResolvedType, pos token.Position) *ResolvedType {
	if left.IsList || right.IsList {
		a.addError(pos, "operator '%s' requires scalar operands / 运算符 '%s' 需要标量操作数", op, op)
		return nil
	}
	// 1.2: nullable cannot be used in arithmetic
	if left.Nullable {
		a.addError(pos, "cannot use '%s' on nullable '%s?', unwrap first with ?: / 不能对可空类型 '%s?' 使用 '%s'，请先用 ?: 解包", op, left.Name, left.Name, op)
	}
	if right.Nullable {
		a.addError(pos, "cannot use '%s' on nullable '%s?', unwrap first with ?: / 不能对可空类型 '%s?' 使用 '%s'，请先用 ?: 解包", op, right.Name, right.Name, op)
	}
	// Exact Decimal arithmetic retains the declared decimal result type.
	if left.Kind == TypeDecimal || right.Kind == TypeDecimal {
		if left.Kind == right.Kind {
			switch op {
			case "+", "-", "*":
				return a.types["Decimal"]
			}
		}
		a.addError(pos, "operator '%s' does not support Decimal operands / 运算符 '%s' 不支持 Decimal 操作数", op, op)
		return nil
	}
	// DateTime +/- Duration → DateTime
	if left.Kind == TypeDateTime && right.Kind == TypeDuration && (op == "+" || op == "-") {
		return a.types["DateTime"]
	}
	// Duration + Duration → Duration
	if left.Kind == TypeDuration && right.Kind == TypeDuration && (op == "+" || op == "-") {
		return a.types["Duration"]
	}
	if !left.IsNumeric() || !right.IsNumeric() {
		if op == "+" && left.Kind == TypeString && right.Kind == TypeString {
			return left // string concatenation
		}
		a.addError(pos, "operator '%s' requires numeric types, got '%s' and '%s' / 运算符 '%s' 需要数字类型，得到 '%s' 和 '%s'", op, left.Name, right.Name, op, left.Name, right.Name)
	}
	if left.Kind == TypeFloat || right.Kind == TypeFloat {
		return a.types["Float"]
	}
	return a.types["Int"]
}
