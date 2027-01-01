package semantic

import (
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Pass 4: Check Bodies ==========

func (a *Analyzer) checkGlobalDeclarations(file *ast.File) {
	// global val/var declarations — var is forbidden at global scope
	for _, g := range file.Globals {
		if g.Mutable {
			a.addError(g.Pos, "global 'var' is not allowed, use 'val' for global constants or 'cache' for mutable state / 全局不允许 'var'，使用 'val' 定义全局常量或使用 'cache' 管理可变状态")
		}
		a.checkValStmt(g, a.scope)
	}
}

func (a *Analyzer) checkBodies(file *ast.File, auth *scopeAuthIndex) {
	a.checkScopeQueries(file, auth)
	var previous explicitScopeBinding
	for _, api := range file.APIs {
		scoped := hasNamedDirective(api.Directives, "scope")
		var scopeReturn *ResolvedType
		if scoped {
			scopeReturn = a.beginScopedAPI(api)
		}
		a.checkAuthPermissionConditions(api.Directives)
		if api.Body != nil {
			scope := a.callableScope(api.Params, api.Pos)
			a.injectAuthenticatedIdentity(scope, api.Directives)
			// @stream(EventName): inject `it` with event's field types
			a.injectStreamIt(api, scope, file)
			var expected *ResolvedType
			if !hasNamedDirective(api.Directives, "stream") {
				expected = a.apiBodyReturnType(api)
			}
			a.checkCallableBody(api.Body, scope, expected)
			a.validateStreamMatcherResult(api)
			a.checkUnusedVariables(scope)
		}
		if scoped {
			a.validateScopeDirective(api, scopeReturn, &previous)
			a.scopeModel, a.scopeState = nil, scopeInactive
		}
	}

	for _, fn := range file.Functions {
		a.checkAuthPermissionConditions(fn.Directives)
		if fn.Body != nil {
			scope := a.callableScope(fn.Params, fn.Pos)
			if hasNamedDirective(fn.Directives, "service") {
				a.injectAuthenticatedIdentity(scope, fn.Directives)
			}
			expected := a.symbolReturnType(fn.Name)
			if expected == nil {
				expected = &ResolvedType{Kind: TypeVoid, Name: "Void"}
			}
			a.checkCallableBody(fn.Body, scope, expected)
			a.checkUnusedVariables(scope)
		}
	}

	for _, mw := range file.Middlewares {
		a.checkDirectives(mw.Directives, OnMiddleware)
		// No runtime registers these declarations, including @native ones.
		a.addError(mw.Pos, "middleware '%[1]s' is not executable. Use @auth on the API or call a function explicitly / middleware '%[1]s' 不会执行，请在 API 上使用 @auth 或显式调用函数", mw.Name)
	}

	for _, on := range file.Listeners {
		a.checkListener(on)
	}
}

func (a *Analyzer) callableScope(params []*ast.ParamDecl, pos token.Position) *Scope {
	scope := a.scope.Child()
	// Parameters become reachable and expire together with the body scope.
	symbols := make([]Symbol, len(params))
	for index, param := range params {
		typ := a.resolveTypeRefInContext(param.BindingType(), pos, allowLocalChannel|borrowBodyScalar)
		symbols[index] = Symbol{Name: param.Name, Kind: SymParam, Type: typ, Pos: pos}
		scope.Define(&symbols[index])
	}
	return scope
}

func (a *Analyzer) checkListener(listener *ast.OnDecl) {
	if len(listener.Params) > 1 {
		a.addError(listener.Pos, "listener accepts at most one payload binding")
	}
	if listener.Native && listener.Body != nil {
		a.addError(listener.Pos, "native listener must not declare a body / native 监听器不能声明函数体")
	}
	if !listener.Native && listener.Body == nil {
		a.addError(listener.Pos, "listener requires a body or @native / 监听器必须提供函数体或 @native")
	}
	declaration := a.findEvent(listener.EventName)
	if declaration == nil {
		a.addError(listener.Pos, "unknown event '%s' / 未知事件 '%s'", listener.EventName, listener.EventName)
		return
	}
	if listener.Body == nil {
		return
	}
	eventType := &ResolvedType{Kind: TypeCustom, Name: declaration.Name, Fields: make(map[string]*FieldInfo, len(declaration.Params))}
	for _, parameter := range declaration.Params {
		fieldType := a.resolveTypeRef(parameter.Type, listener.Pos)
		eventType.Fields[parameter.Name] = &FieldInfo{Name: parameter.Name, Type: fieldType}
	}
	scope := a.scope.Child()
	names := listener.Params
	if len(names) == 0 {
		names = []string{"it"}
	}
	for _, name := range names {
		if !scope.Define(&Symbol{Name: name, Kind: SymParam, Type: eventType, Used: true}) {
			a.addError(listener.Pos, "duplicate listener binding '%s' / 监听器绑定 '%s' 重复", name, name)
		}
	}
	a.checkCallableBody(listener.Body, scope, &ResolvedType{Kind: TypeVoid, Name: "Void"})
}

// Only same-named fn/API bodies need a second return-type slot.
func (a *Analyzer) apiBodyReturnType(api *ast.ApiDecl) *ResolvedType {
	if typ, exists := a.apiBodyReturns[api]; exists {
		return typ
	}
	return a.symbolReturnType(api.Name)
}

func (a *Analyzer) symbolReturnType(name string) *ResolvedType {
	symbol := a.valueBinding(a.scope.Lookup(name))
	if symbol == nil {
		return nil
	}
	return symbol.Type
}

func (a *Analyzer) checkCallableBody(body *ast.Block, scope *Scope, expected *ResolvedType) {
	previous := a.expectedReturn
	a.expectedReturn = expected
	defer func() { a.expectedReturn = previous }()

	a.checkResultBlock(body, scope, expected != nil && expected.Kind != TypeVoid)
	if expected == nil || expected.Kind == TypeVoid {
		return
	}
	if len(body.Stmts) == 0 {
		if expected != nil {
			a.addError(body.Pos, "callable must return '%s' / 可调用声明必须返回 '%s'", formatResolvedType(expected), formatResolvedType(expected))
		}
		return
	}
	last := body.Stmts[len(body.Stmts)-1]
	switch statement := last.(type) {
	case *ast.ReturnStmt, *ast.ThrowStmt:
		return
	case *ast.ExprStmt:
		// Exact concrete metadata needs no reconstructed nullable/list type.
		// Generic arguments and inheritance still use full assignability checks.
		expression := statement.Expr
		if expression != nil && expression.IsQueryBuilderType() {
			a.addError(expression.GetPos(), "cannot return a query builder, finish the query with a terminal method such as .all() / 不能返回查询构建器，请调用 .all() 等方法执行查询")
			return
		}
		if expression != nil && expected.Name != "" && len(expected.TypeArgs) == 0 &&
			expected.Name == expression.GetTypeTag() && expected.IsList == expression.IsListType() &&
			(expected.Name != "Void" || !hasNoAwaitResult(expression)) &&
			(expected.Nullable || !expression.IsNullable()) {
			return
		}
		a.validateReturnValue(statement.GetPos(), expected, a.resolvedExprType(statement.Expr))
	default:
		a.addError(last.GetPos(), "callable must return '%s' / 可调用声明必须返回 '%s'", formatResolvedType(expected), formatResolvedType(expected))
	}
}

func (a *Analyzer) validateReturnValue(pos token.Position, expected, actual *ResolvedType) {
	if expected == nil || actual == nil || isTypeAssignable(expected, actual) {
		return
	}
	if conflictingModelChannelABI(expected, actual) {
		a.addError(pos, "return uses an incompatible Go model channel payload representation / 返回值的 Go 模型通道载荷表示不兼容")
		return
	}
	a.addError(pos, "return expects '%s', got '%s' / 返回值需要 '%s'，得到 '%s'",
		formatResolvedType(expected), formatResolvedType(actual),
		formatResolvedType(expected), formatResolvedType(actual))
}

func (a *Analyzer) rejectQueryBuilderResult(pos token.Position, result *ResolvedType) bool {
	if result == nil || result.Kind != TypeQueryBuilder {
		return false
	}
	a.addError(pos, "cannot return a query builder, finish the query with a terminal method such as .all() / 不能返回查询构建器，请调用 .all() 等方法执行查询")
	return true
}

func (a *Analyzer) validateStreamMatcherResult(api *ast.ApiDecl) {
	stream, _ := findAPIDirective(api.Directives, "stream")
	native, _ := findAPIDirective(api.Directives, "native")
	if stream == nil || native != nil || api.Body == nil || len(api.Body.Stmts) != 1 {
		return
	}
	stmt, ok := api.Body.Stmts[0].(*ast.ExprStmt)
	if !ok || stmt.Expr == nil {
		return
	}
	resolved := a.resolvedExprType(stmt.Expr)
	if !resolved.IsNonNullBoolean() {
		actual := "unknown"
		if resolved != nil {
			actual = formatResolvedType(resolved)
		}
		a.addError(stmt.GetPos(), "@stream matcher expression must be Boolean, got '%s' / @stream 匹配器表达式必须是 Boolean，实际为 '%s'", actual, actual)
	}
}

func (a *Analyzer) checkBlock(block *ast.Block, scope *Scope) {
	a.checkResultBlock(block, scope, false)
}

func isTerminating(stmt ast.Stmt) bool {
	switch stmt.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BreakStmt:
		return true
	case *ast.ContinueStmt:
		return true
	case *ast.ThrowStmt:
		return true
	}
	return false
}

func (a *Analyzer) checkStmt(stmt ast.Stmt, scope *Scope) {
	switch s := stmt.(type) {
	case *ast.ValStmt:
		a.checkValStmt(s, scope)

	case *ast.IfStmt:
		a.checkIfStmt(s, scope)

	case *ast.ForStmt:
		a.checkForStmt(s, scope)

	case *ast.ReturnStmt:
		if a.expectedReturn == scopeLetReturn {
			a.checkExpr(s.Value, scope)
			a.letReturns = append(a.letReturns, s)
			break
		}
		if a.expectedReturn == transactionResultReturn {
			a.addError(s.Pos, "return cannot exit a transaction expression; use the final expression as its value / return 不能退出事务表达式；请用最后一条表达式提供结果")
			a.checkExpr(s.Value, scope)
			break
		}
		if a.expectedReturn == discardedWhenReturn {
			if !a.checkTransactionStatement(s.Value, scope) {
				a.checkDiscardedWhenValue(s.Value, scope)
			}
			break
		}
		if isVoidResult(a.expectedReturn) && a.checkTransactionStatement(s.Value, scope) {
			break
		}
		if s.Value == nil {
			if a.expectedReturn != nil && a.expectedReturn.Kind != TypeVoid {
				a.addError(s.GetPos(), "return expects '%s', got 'Void' / 返回值需要 '%s'，得到 'Void'", formatResolvedType(a.expectedReturn), formatResolvedType(a.expectedReturn))
			}
			break
		}
		a.validateReturnValue(s.GetPos(), a.expectedReturn, a.checkExpr(s.Value, scope))

	case *ast.ThrowStmt:
		s.Error = a.checkThrownValue(s.Error, scope, s.Pos)

	case *ast.EmitStmt:
		a.checkEmitArguments(s, scope)

	case *ast.AssignStmt:
		a.checkAssignStmt(s, scope)

	case *ast.BreakStmt, *ast.ContinueStmt:
		if a.loopDepth == 0 {
			a.addError(stmt.GetPos(), "loop control requires a local loop scope / 循环跳转必须位于当前执行作用域的 for 内部")
		}

	case *ast.ExprStmt:
		switch expression := s.Expr.(type) {
		case *ast.WhenExpr:
			a.setExprResolvedType(expression, a.checkWhen(expression, scope, whenStatement))
		case *ast.AwaitExpr:
			a.checkAwaitStatement(expression, scope)
		default:
			if !a.checkTransactionStatement(expression, scope) {
				a.checkExpr(expression, scope)
			}
		}
	}
}

func (a *Analyzer) checkIfStmt(s *ast.IfStmt, scope *Scope) {
	condition := a.checkExpr(s.Condition, scope)
	if condition != nil && !condition.IsNonNullBoolean() {
		a.addError(s.Pos, "if condition requires non-null Boolean / if 条件必须是非空 Boolean")
	}
	child := scope.Child()
	narrowCondition(s.Condition, true, scope, child)
	previous := a.sealedProofBoundary
	writes := a.sealedWriteVersion
	a.sealedProofBoundary = child
	a.checkBlock(s.Then, child)
	a.sealedProofBoundary = previous
	literal, _ := s.Condition.(*ast.Literal)
	if a.sealedWriteVersion != writes && (literal == nil || literal.Kind != token.False) {
		a.mergeSealedProofWrites(scope, func(name string) bool {
			return sealedProofBlock(s.Then, name, sealedPlainBlock).writes&sealedNext != 0
		})
	}
}

func (a *Analyzer) checkValStmt(s *ast.ValStmt, scope *Scope) {
	var exprType, binding *ResolvedType
	if a.isChannelInitializer(s.Value, scope) {
		exprType = a.checkChannelInitializer(s, scope)
	} else {
		exprType, binding = a.checkExprBinding(s.Value, scope, valueUse)
	}
	if exprType != nil && exprType.Kind == TypeVoid {
		a.addError(s.Pos, "void operation cannot initialize a variable / 无返回值操作不能初始化变量")
		return
	}
	if a.rejectUntypedNullTransaction(s, exprType) {
		return
	}
	if exprType != nil && exprType.Kind == TypeTuple {
		if await, ok := s.Value.(*ast.AwaitExpr); ok && a.rejectAwaitTupleBinding(s, await, exprType) {
			return
		}
	}
	if s.Type != nil {
		declaredType := a.resolveTypeRef(s.Type, s.Pos)
		if conflictingModelChannelABI(declaredType, exprType) {
			a.addError(s.Pos, "variable '%s' has an incompatible Go model channel payload representation / 变量 '%s' 的 Go 模型通道载荷表示不兼容", s.Name, s.Name)
		} else if exprType != nil && !isTypeAssignable(declaredType, exprType) {
			a.addError(s.Pos, "variable '%s' expects '%s', got '%s' / 变量 '%s' 需要 '%s'，得到 '%s'",
				s.Name, formatResolvedType(declaredType), formatResolvedType(exprType),
				s.Name, formatResolvedType(declaredType), formatResolvedType(exprType))
		}
		exprType = declaredType
		if declaredType != nil && declaredType.IsList && isEmptyListExpr(s.Value) {
			a.setExprResolvedType(s.Value, declaredType)
		}
	} else if isNullType(exprType) {
		a.addError(s.Pos, "null initializer requires a declared nullable type / null 初始化器需要声明可空类型")
		return
	}
	if len(s.Names) > 0 {
		a.defineDestructured(s, exprType, scope)
		return
	}
	a.bindLocalValue(s, scope, exprType, binding)
}

func (a *Analyzer) bindLocalValue(s *ast.ValStmt, scope *Scope, exprType, binding *ResolvedType) {
	pos := s.NamePos
	if pos.Line == 0 {
		pos = s.Pos // fallback for older AST without NamePos
	}
	constructed := !s.Mutable && exprType != nil && exprType.Kind == TypeModel && constructedModel(s.Value, scope)
	var bounds writeBounds
	if !s.Mutable && exprType != nil && exprType.Kind == TypeQueryBuilder {
		bounds = a.queryWriteBounds(s.Value, scope, true)
	}
	if !a.defineVariable(scope, s.Name, exprType, pos, s.Mutable) {
		return
	}
	if bounds != 0 {
		scope.LookupLocal(s.Name).queryBounds = bounds
	}
	if constructed {
		scope.LookupLocal(s.Name).constructedModel = true
	}
	if s.Type == nil && hasSealedPayloadView(binding) {
		scope.Narrow(s.Name, binding)
	}
}

func (a *Analyzer) rejectAwaitTupleBinding(statement *ast.ValStmt, await *ast.AwaitExpr, result *ResolvedType) bool {
	for _, item := range result.Tuple {
		if isVoidResult(item) {
			a.addError(await.Pos, "await result cannot be void / await 结果不能是无返回值操作")
			return true
		}
	}
	if len(statement.Names) == 0 && statement.Type == nil {
		a.addError(await.Pos, "multiple await results require a destructuring declaration / 多个 await 结果需要解构声明")
		return true
	}
	return false
}

// Failed declarations preserve the earlier binding; discards bind no name.
func (a *Analyzer) defineVariable(scope *Scope, name string, typ *ResolvedType, pos token.Position, mutable bool) bool {
	if name == "_" {
		return false
	}
	if !scope.Define(&Symbol{Name: name, Kind: SymVariable, Type: typ, Pos: pos, Mutable: mutable}) {
		a.addError(pos, "duplicate variable binding '%s' in the same scope / 同一作用域重复声明变量 '%s'", name, name)
		return false
	}
	return true
}

// defineDestructured unpacks a tuple type into individual variables.
// val (a, b, c) = await { expr1; expr2; expr3 }
// a gets type of expr1, b gets type of expr2, c gets type of expr3.
func (a *Analyzer) defineDestructured(s *ast.ValStmt, exprType *ResolvedType, scope *Scope) {
	if _, await := s.Value.(*ast.AwaitExpr); await && len(s.Names) > 1 && exprType != nil && exprType.Kind != TypeTuple {
		a.addWarning(s.Pos, "one await result is shared by %d bindings, the expression runs once / await 只有一个结果，表达式仅执行一次，多个名称共用该结果", len(s.Names))
	}
	for i, name := range s.Names {
		var varType *ResolvedType
		if exprType != nil && exprType.Kind == TypeTuple && i < len(exprType.Tuple) {
			varType = exprType.Tuple[i]
		} else if exprType != nil && exprType.Kind != TypeTuple {
			// non-tuple assigned to destructuring — all get same type
			varType = exprType
		}
		a.defineVariable(scope, name, varType, s.Pos, s.Mutable)
	}
	if exprType != nil && exprType.Kind == TypeTuple && len(s.Names) != len(exprType.Tuple) {
		a.addError(s.Pos,
			"destructuring count mismatch: %d variables but tuple has %d elements / 解构数量不匹配：%d 个变量但元组有 %d 个元素",
			len(s.Names), len(exprType.Tuple), len(s.Names), len(exprType.Tuple))
	}
}

func (a *Analyzer) checkAssignStmt(s *ast.AssignStmt, scope *Scope) {
	before := len(a.errors)
	targetType := a.checkExpr(s.Target, scope)
	if len(a.errors) == before && !a.isWritableTarget(s.Target, scope) {
		a.addError(s.Pos, "assignment target is not writable / 赋值目标不可写")
	}
	operandType := targetType
	valueType := a.checkExpr(s.Value, scope)
	if ident, ok := s.Target.(*ast.Ident); ok {
		if s.Op == "=" {
			ident.NarrowedTag = false
		}
		sym := scope.Lookup(ident.Name)
		if sym != nil && sym.Type != nil && sym.Type.Kind == TypeSealed {
			a.sealedWriteVersion++
			a.invalidateSealedProof(scope, ident.Name)
		} else {
			scope.invalidateNarrowing(ident.Name)
		}
		if sym != nil {
			if sym.Type != nil {
				if s.Op == "=" {
					a.setExprResolvedType(s.Target, sym.Type)
				}
				targetType = sym.Type
			}
			if sym.Kind == SymVariable && !sym.Mutable {
				a.addError(s.Pos, "cannot assign to immutable variable '%s' (declared with val) / 不能给不可变变量 '%s' 赋值（使用 val 声明）", ident.Name, ident.Name)
			}
		}
	}
	if s.Op != "=" {
		valueType = a.checkBinaryOp(strings.TrimSuffix(s.Op, "="), operandType, valueType, s.Pos, valueComparison)
	}
	emptyList := s.Op == "=" && isEmptyListExpr(s.Value) && targetType != nil && targetType.IsList
	if conflictingModelChannelABI(targetType, valueType) {
		a.addError(s.Pos, "assignment uses an incompatible Go model channel payload representation / 赋值的 Go 模型通道载荷表示不兼容")
	} else if !emptyList && !isTypeAssignable(targetType, valueType) {
		a.addError(s.Pos, "assignment expects '%s', got '%s' / 赋值需要 '%s'，得到 '%s'",
			formatResolvedType(targetType), formatResolvedType(valueType),
			formatResolvedType(targetType), formatResolvedType(valueType))
	}
	// 1.4: mark compound assignment on model member as atomic
	if s.Op == "+=" || s.Op == "-=" {
		if member, ok := s.Target.(*ast.MemberExpr); ok {
			if objType := a.resolvedExprType(member.Object); objType != nil && objType.Kind == TypeModel {
				s.Atomic = true
			}
		}
	}
}

// Assignment requires a storage location, not a computed property or declaration.
func (a *Analyzer) isWritableTarget(target ast.Expr, scope *Scope) bool {
	switch value := target.(type) {
	case *ast.Ident:
		symbol := scope.Lookup(value.Name)
		return symbol != nil && (symbol.Kind == SymVariable || symbol.Kind == SymParam)
	case *ast.MemberExpr:
		if value.SafeCall {
			return false
		}
		if receiver, ok := value.Object.(*ast.Ident); ok {
			symbol := scope.Lookup(receiver.Name)
			if symbol == nil || (symbol.Kind != SymVariable && symbol.Kind != SymParam) {
				return false
			}
		}
		receiver := a.resolvedExprType(value.Object)
		if receiver == nil || receiver.IsList || receiver.Nullable {
			return false
		}
		if receiver.Kind != TypeModel && receiver.Kind != TypeCustom && receiver.Kind != TypeInterface {
			return false
		}
		field := receiver.LookupField(value.Field)
		return field != nil && !field.IsMethod
	default:
		return false
	}
}

func (a *Analyzer) checkForStmt(s *ast.ForStmt, scope *Scope) *ResolvedType {
	return a.checkForBody(s, scope, false)
}

func (a *Analyzer) checkForBody(s *ast.ForStmt, scope *Scope, required bool) *ResolvedType {
	childScope := scope.Child()
	previous := a.sealedProofBoundary
	writes := a.sealedWriteVersion
	a.sealedProofBoundary = childScope
	if s.VarName == "" {
		a.maskLoopSealedProofs(s, childScope, required)
	}
	if s.Collection != nil {
		collType := a.checkExpr(s.Collection, childScope)
		if s.VarName == "" && collType != nil && !collType.IsNonNullBoolean() {
			a.addError(s.Pos, "for condition requires non-null Boolean / for 条件必须是非空 Boolean")
		}
		if s.VarName != "" {
			itemType := collectionElementType(collType)
			childScope.Define(&Symbol{
				Name: s.VarName,
				Kind: SymVariable,
				Type: itemType,
				Pos:  s.Pos,
			})
			a.maskLoopSealedProofs(s, childScope, required)
		}
	}
	a.loopDepth++
	a.checkResultBlock(s.Body, childScope, required)
	a.loopDepth--
	a.sealedProofBoundary = previous
	if a.sealedWriteVersion != writes {
		a.mergeSealedProofWrites(scope, func(name string) bool {
			return sealedProofLoop(s, name, required, sealedPlainBlock).writes&sealedNext != 0
		})
	}
	return a.inferForExprType(s.Body, required)
}

type awaitCheckContext uint8

const (
	awaitValueContext awaitCheckContext = iota
	awaitStatementContext
	awaitBodyContext
)

func (a *Analyzer) checkAwaitStatement(e *ast.AwaitExpr, scope *Scope) {
	previous := a.awaitContext
	if previous == awaitValueContext {
		a.awaitContext = awaitStatementContext
	}
	a.checkExpr(e, scope)
	a.awaitContext = previous
}

// checkAwaitExpr collects the type of each expression statement in the await
// block and returns a tuple type so that destructuring can assign each variable
// its own type: val (user, posts) = await { getUser(id); getPosts(uid) }
func (a *Analyzer) checkAwaitExpr(e *ast.AwaitExpr, scope *Scope) *ResolvedType {
	e.NoAwaitResult = false
	previous := a.awaitContext
	if previous == awaitBodyContext {
		a.addError(e.Pos, "nested await is not allowed / 不允许嵌套 await")
		return nil
	}
	previousDepth := a.loopDepth
	a.awaitContext = awaitBodyContext
	a.loopDepth = 0
	defer func() { a.awaitContext, a.loopDepth = previous, previousDepth }()
	childScope := scope.Child()
	var elements []*ResolvedType
	if e.Body != nil {
		for _, stmt := range e.Body.Stmts {
			if es, ok := stmt.(*ast.ExprStmt); ok && es.Expr != nil {
				t := a.checkExpr(es.Expr, childScope)
				if previous != awaitStatementContext && t != nil && t.Kind == TypeQueryBuilder {
					a.addError(es.GetPos(), "await cannot return a query builder; finish the query inside await / await 不能返回查询构建器，请在 await 内执行查询")
				}
				elements = append(elements, t)
			} else {
				a.checkStmt(stmt, childScope)
				if local, ok := stmt.(*ast.ValStmt); ok && local.Value != nil && local.Value.IsQueryBuilderType() {
					a.addError(local.Pos, "await task cannot bind a query builder; finish the query in the task expression / await 任务不能绑定查询构建器，请在任务表达式中执行查询")
				}
			}
		}
	}
	// single expression — return its type directly, not a tuple
	if len(elements) == 1 {
		result := elements[0]
		e.NoAwaitResult = result != nil && result.Kind == TypeVoid
		return result
	}
	if len(elements) > 1 {
		return &ResolvedType{
			Kind:  TypeTuple,
			Name:  "Tuple",
			Tuple: elements,
		}
	}
	e.NoAwaitResult = true
	if previous != awaitStatementContext {
		return a.voidResultType()
	}
	e.SetTypeMetadata("Void", false, false, false, false)
	delete(a.genericExprTypes, e)
	return nil
}

func hasNoAwaitResult(expression ast.Expr) bool {
	await, ok := expression.(*ast.AwaitExpr)
	return ok && await.NoAwaitResult
}

// Only authenticated handlers provide a validated identity.
func (a *Analyzer) injectAuthenticatedIdentity(scope *Scope, directives []*ast.Directive) {
	if hasNamedDirective(directives, "auth") {
		scope.Define(&Symbol{Name: "my", Kind: SymVariable, Type: a.authIdentity(directives)})
	}
}

// Identity store types are complete before field conditions are checked.
func (a *Analyzer) checkFieldConditions(file *ast.File, check *fieldRuntimeCheck) {
	for _, model := range file.Models {
		a.checkAuthPermissionConditions(model.Directives)
		a.checkFieldConditionsForFields(model.Fields, check)
	}
	for _, declaration := range file.Types {
		previous := a.activeType
		a.activeType = declaration
		a.checkFieldConditionsForFields(declaration.Fields, check)
		a.activeType = previous
	}
	for _, declaration := range file.Interfaces {
		a.checkFieldConditionsForFields(declaration.Fields, check)
	}
	for _, declaration := range file.Extends {
		a.checkFieldConditionsForFields(declaration.Fields, check)
	}
}

func (a *Analyzer) checkAuthPermissionConditions(directives []*ast.Directive) {
	for _, directive := range directives {
		if directive.Name != "auth" {
			continue
		}
		for _, argument := range directive.Args {
			if argument.Name != "permission" {
				continue
			}
			lambda, ok := argument.Value.(*ast.LambdaExpr)
			if !ok {
				continue // The declaration pass reports an invalid argument type.
			}
			condition := (&ast.Directive{Body: lambda.Body}).SingleExpression()
			if condition == nil {
				a.addError(directive.Pos, "@auth permission requires one condition expression / @auth permission 必须包含一个条件表达式")
				continue
			}
			scope := a.scope.Child()
			scope.Define(&Symbol{Name: "my", Kind: SymVariable, Type: a.authIdentity(directives)})
			resolved := a.checkExpr(condition, scope)
			if resolved == nil || resolved.Name != "Boolean" || resolved.IsList || resolved.Nullable {
				a.addError(directive.Pos, "@auth permission must be a non-null Boolean / @auth permission 必须为非空 Boolean")
			}
		}
	}
}

func (a *Analyzer) checkFieldConditionsForFields(fields []*ast.FieldDecl, check *fieldRuntimeCheck) {
	for _, field := range fields {
		a.checkResolvedTransform(field)
		a.checkBeforeSaveDirective(field)
		for _, directive := range field.Directives {
			if directive.Name != "visible" {
				if directive.Name == "beforeSave" || directive.Name == "transform" {
					check.directive(directive)
				}
				continue
			}
			expression := directive.SingleExpression()
			if expression == nil {
				continue // The declaration pass reports malformed directive bodies.
			}
			a.bindVisibleSubject(directive, expression)
			scope := a.scope.Child()
			scope.Define(&Symbol{Name: "my", Kind: SymVariable, Type: a.types["Identity"]})
			condition := a.checkExpr(expression, scope)
			if condition == nil || condition.Name != "Boolean" || condition.IsList || condition.Nullable {
				a.addError(directive.Pos, "@visible condition must be a non-null Boolean / @visible 条件必须为非空 Boolean")
				continue
			}
			check.directive(directive)
		}
	}
}

// Parsed and defaulted event arguments always carry values; retain the guard for incomplete metadata.
func (a *Analyzer) checkEmitArguments(statement *ast.EmitStmt, scope *Scope) {
	event := a.findEvent(statement.EventName)
	if event == nil {
		a.addError(statement.Pos, "unknown event '%s' / 未知事件 '%s'", statement.EventName, statement.EventName)
		a.checkObjectExprValues(statement.Args, scope)
		return
	}
	positions := functionParameterPositions(event.Params)
	assigned := make([]bool, len(event.Params))
	for _, argument := range statement.Args {
		if argument == nil || argument.Value == nil {
			a.addError(statement.Pos, "event argument requires a name and value / 事件参数需要名称和值")
			continue
		}
		actual := a.checkExpr(argument.Value, scope)
		position, exists := positions[argument.Name]
		if !exists {
			a.addError(argument.Value.GetPos(), "unknown argument '%s' in event '%s' / 事件 '%s' 中存在未知参数 '%s'", argument.Name, event.Name, event.Name, argument.Name)
			continue
		}
		if _, valid := a.rejectDuplicateFunctionArgument(argument, position, assigned); !valid {
			continue
		}
		assigned[position] = true
		parameter := event.Params[position]
		argument.ExpectedType = parameter.Type
		a.checkFunctionArgumentType(argument, actual, parameter)
	}
	a.checkMissingFunctionArguments(&ast.CallExpr{Pos: statement.Pos}, &ast.FnDecl{Name: event.Name, Params: event.Params}, assigned)
	for index, parameter := range event.Params {
		if !assigned[index] && parameter.Default != nil {
			statement.Args = append(statement.Args, &ast.NamedArg{
				Name: parameter.Name, Value: parameter.Default, ExpectedType: parameter.Type,
			})
		}
	}
}
