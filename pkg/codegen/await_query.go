package codegen

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func (c *compiler) awaitQueryBuilder(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	return ok && strings.HasSuffix(call.GetTypeTag(), "QueryBuilder") && c.awaitQueryReceiver(call, nil)
}

func (t generationTypes) awaitQueryAlias(expr ast.Expr) *ast.Ident {
	for {
		switch receiver := expr.(type) {
		case *ast.CallExpr:
			member, ok := receiver.Func.(*ast.MemberExpr)
			if !ok {
				return nil
			}
			expr = member.Object
		case *ast.Ident:
			model, found := strings.CutSuffix(receiver.GetTypeTag(), "QueryBuilder")
			if found && t.models[model] != nil {
				return receiver
			}
			return nil
		default:
			return nil
		}
	}
}

func (c *compiler) awaitQueryAliasAccess(call *ast.CallExpr) (alias *ast.Ident, write bool) {
	return c.generationTypes().awaitQueryAliasAccess(call)
}

func (t generationTypes) awaitQueryAliasAccess(call *ast.CallExpr) (alias *ast.Ident, write bool) {
	if call.Group != nil {
		return t.awaitQueryAlias(call.Group.Input), false
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	alias = t.awaitQueryAlias(member.Object)
	if alias == nil {
		return nil, false
	}
	switch member.Field {
	case "where", "select", "orderBy", "limit", "offset":
		write = true
	case "find", "findMany", "findFirst":
		write = len(call.Args) != 0
	case "count", "exists", "deleteMany", "updateMany":
		for _, arg := range call.Args {
			if arg.Name == "where" {
				write = true
				break
			}
		}
	}
	return alias, write
}

// Only generated query terminals with locally prepared operands can publish
// a completed memory phase before the database operation.
func (c *compiler) awaitQueryTerminal(call *ast.CallExpr) bool {
	return c.awaitQueryTerminalWithSites(call, nil)
}

func (c *compiler) recordAwaitQueryBoundary(call *ast.CallExpr, sites *awaitForwardingSites) bool {
	// An unrecognized operand must leave the caller's previous plan intact.
	next := *sites
	if !c.awaitQueryTerminalWithSites(call, &next) {
		return false
	}
	*sites = next
	return true
}

func (c *compiler) awaitQueryTerminalWithSites(call *ast.CallExpr, sites *awaitForwardingSites) bool {
	if plan := call.Group; plan != nil {
		return c.awaitQueryReceiver(plan.Input, sites) && c.awaitGroupConditions(plan.Having, sites)
	}
	switch fn := call.Func.(type) {
	case *ast.Ident:
		if c.functions[fn.Name] != nil || c.nativeFunctions[fn.Name] {
			return false
		}
		switch fn.Name {
		case "count", "exists", "deleteMany":
			model, _ := c.modelTerminalFunctionModel(call)
			return model != nil && c.awaitQueryArguments(call.Args[1:], sites) && c.awaitQueryScopes(model.Name)
		case "updateMany":
			model, _ := c.modelTerminalFunctionModel(call)
			return model != nil && c.awaitUpdateArguments(call.Args[1:], sites, true) && c.awaitQueryScopes(model.Name)
		case "find", "findMany", "findFirst":
			model, _ := functionFindModel(call)
			if model == nil || !c.awaitGlobalQueryModel(model.Name) {
				return false
			}
			return c.awaitFindArguments(call.Args[1:], sites) && c.awaitQueryScopes(model.Name)
		default:
			return false
		}
	case *ast.MemberExpr:
		if fn.SafeCall {
			return false
		}
		switch fn.Field {
		case "update":
			return c.awaitMutationReceiver(fn.Object, sites) && c.awaitUpdateArguments(call.Args, sites, false)
		case "delete":
			return len(call.Args) == 0 && c.awaitMutationReceiver(fn.Object, sites)
		case "updateMany":
			return c.awaitQueryReceiver(fn.Object, sites) && c.awaitUpdateArguments(call.Args, sites, true)
		default:
			return c.awaitReadTerminalArguments(fn.Field, call.Args, sites) && c.awaitQueryReceiver(fn.Object, sites)
		}
	default:
		return false
	}
}

func (c *compiler) awaitReadTerminalArguments(method string, args []*ast.NamedArg, sites *awaitForwardingSites) bool {
	switch method {
	case "count", "exists", "load", "deleteMany":
		return c.awaitQueryArguments(args, sites)
	case "find", "findMany", "findFirst":
		return c.awaitFindArguments(args, sites)
	case "all", "first":
		return len(args) == 0
	case "sum", "avg", "min", "max":
		return len(args) == 1 && aggregateFieldName(args[0].Value) != ""
	default:
		return false
	}
}

func (c *compiler) awaitMutationReceiver(receiver ast.Expr, sites *awaitForwardingSites) bool {
	if c.awaitQueryReceiver(receiver, sites) {
		return true
	}
	name, identifier := receiver.(*ast.Ident)
	if !identifier || name.IsListType() || name.IsNullable() {
		return false
	}
	if name.IsModelType() && name.Name != name.GetTypeTag() {
		return true
	}
	value, local := c.vars[name.Name]
	return local && value.isModel && !value.isList
}

func (c *compiler) awaitFindArguments(args []*ast.NamedArg, sites *awaitForwardingSites) bool {
	for _, arg := range args {
		if arg.Name != "order" && !c.awaitQueryArgument(arg.Value, sites) {
			return false
		}
	}
	return true
}

func (c *compiler) awaitQueryReceiver(receiver ast.Expr, sites *awaitForwardingSites) bool {
	for {
		switch value := receiver.(type) {
		case *ast.Ident:
			if model, alias := strings.CutSuffix(value.GetTypeTag(), "QueryBuilder"); alias && c.models[model] != nil {
				return true
			}
			return c.queryAliasModel(value.Name) != "" || c.awaitGlobalQueryModel(value.Name) && c.awaitQueryScopes(value.Name)
		case *ast.CallExpr:
			member, ok := value.Func.(*ast.MemberExpr)
			if !ok || member.SafeCall {
				return false
			}
			switch member.Field {
			case "where", "limit", "offset":
				if !c.awaitQueryArguments(value.Args, sites) {
					return false
				}
			case "select", "orderBy":
				// These modifiers lower validated selectors to Go data.
			default:
				return false
			}
			receiver = member.Object
		default:
			return false
		}
	}
}

func (c *compiler) awaitGroupConditions(conditions []*ast.GroupCondition, sites *awaitForwardingSites) bool {
	for _, condition := range conditions {
		if !c.awaitGroupCondition(condition, sites) {
			return false
		}
	}
	return true
}

func (c *compiler) awaitGroupCondition(condition *ast.GroupCondition, sites *awaitForwardingSites) bool {
	if condition.Operator == "&&" || condition.Operator == "||" {
		return c.awaitGroupCondition(condition.Left, sites) && c.awaitGroupCondition(condition.Right, sites)
	}
	return c.awaitQueryOperand(condition.Value, sites)
}

func (c *compiler) awaitGlobalQueryModel(name string) bool {
	_, local := c.vars[name]
	return !local && c.models[name] != nil
}

func (c *compiler) awaitQueryScopes(model string) bool {
	if c.api == nil {
		return true
	}
	for _, directive := range c.api.Directives {
		if directive.Name != "scope" {
			continue
		}
		if len(directive.Args) == 0 {
			return false
		}
		for _, argument := range directive.Args {
			name := inferred.ScopeApplicationName(argument)
			if name == "" || !c.awaitQueryScope(model, name) {
				return false
			}
		}
	}
	return true
}

func (c *compiler) awaitQueryScope(model, name string) bool {
	for _, scope := range c.models[model].Scopes {
		if scope.Name != name {
			continue
		}
		for expression := scope.Expr; expression != nil; {
			method, args, receiver, problem := inferred.ScopeQueryModifier(expression)
			if problem != "" || method != "orderBy" && !c.awaitQueryArguments(args, nil) {
				return false
			}
			expression = receiver
		}
	}
	return true
}

func (c *compiler) awaitQueryArguments(args []*ast.NamedArg, sites *awaitForwardingSites) bool {
	for _, arg := range args {
		if !c.awaitQueryArgument(arg.Value, sites) {
			return false
		}
	}
	return true
}

func (c *compiler) awaitUpdateArguments(args []*ast.NamedArg, sites *awaitForwardingSites, bulk bool) bool {
	for _, arg := range args {
		if c.awaitQueryArgument(arg.Value, sites) {
			continue
		}
		if bulk && arg.Name == "where" || !c.awaitMutableUpdateOperand(arg.Value, sites) {
			return false
		}
	}
	return true
}

func isMutableUpdateValue(value ast.Expr) bool {
	return value != nil && !isNullLiteral(value) && (value.IsNullable() || value.IsListType() ||
		value.GetTypeTag() == "Bytes" || value.GetTypeTag() == "JSON")
}

func updateValueNeedsSnapshot(value ast.Expr) bool {
	if list, fresh := value.(*ast.ListExpr); fresh {
		// The literal owns its slice. Only an element with backing storage
		// from another expression can still reach memory shared with a peer.
		return slices.ContainsFunc(list.Items, isMutableUpdateValue)
	}
	return isMutableUpdateValue(value)
}

func (prefix *awaitPhasePrefix) detachesUpdateSetters() bool {
	return updateHasMutableSetters(prefix.terminalQuery) ||
		slices.ContainsFunc(prefix.queries, updateHasMutableSetters)
}

func updateHasMutableSetters(call *ast.CallExpr) bool {
	if call == nil {
		return false
	}
	args := call.Args
	bulk := true
	switch fn := call.Func.(type) {
	case *ast.Ident:
		if fn.Name != "updateMany" || len(args) == 0 {
			return false
		}
		args = args[1:]
	case *ast.MemberExpr:
		if fn.Field != "update" && fn.Field != "updateMany" {
			return false
		}
		bulk = fn.Field == "updateMany"
	default:
		return false
	}
	for _, arg := range args {
		if (!bulk || arg.Name != "where") && updateValueNeedsSnapshot(arg.Value) {
			return true
		}
	}
	return false
}

// Setter arguments outlive statement preparation. Admit mutable values only
// when the lowering can evaluate them and detach their storage in the phase.
func (c *compiler) awaitMutableUpdateOperand(value ast.Expr, sites *awaitForwardingSites) bool {
	if !isMutableUpdateValue(value) || value.IsModelType() {
		return false
	}
	switch expr := value.(type) {
	case *ast.ListExpr:
		for _, item := range expr.Items {
			if !c.awaitQueryOperand(item, nil) && !c.awaitMutableUpdateOperand(item, nil) {
				return false
			}
		}
		return true
	case *ast.Ident, *ast.MemberExpr:
		return !expressionMayHaveEffects(value)
	case *ast.UnaryExpr:
		if expr.Op == "?" && sites != nil {
			if call, ok := expr.Value.(*ast.CallExpr); ok && c.nativeAwaitTerminal(call) {
				sites.nativeCalls = append(sites.nativeCalls, call)
				return true
			}
		}
	}
	return false
}

func (c *compiler) awaitQueryArgument(value ast.Expr, sites *awaitForwardingSites) bool {
	if lambda, ok := value.(*ast.LambdaExpr); ok {
		value, _ = lambda.SingleExpression()
	}
	return c.awaitQueryOperand(value, sites)
}

// Query preparation captures scalar values, not backing storage of mutable
// operands. A predicate must not hide a call that could wait for another task.
func (c *compiler) awaitQueryOperand(expr ast.Expr, sites *awaitForwardingSites) bool {
	if _, literal := expr.(*ast.Literal); literal {
		return true
	}
	if expr == nil || expr.IsListType() || expr.IsNullable() || expr.IsModelType() || expr.GetTypeTag() == "Bytes" || expr.GetTypeTag() == "JSON" {
		return false
	}
	switch value := expr.(type) {
	case *ast.BinaryExpr:
		return c.awaitQueryBinaryOperand(value)
	case *ast.UnaryExpr:
		if value.Op == "?" && sites != nil {
			if call, ok := value.Value.(*ast.CallExpr); ok && c.nativeAwaitTerminal(call) {
				sites.nativeCalls = append(sites.nativeCalls, call)
				return true
			}
		}
		return (value.Op == "!" || value.Op == "+" || value.Op == "-") && c.awaitQueryOperand(value.Value, nil)
	case *ast.Ident, *ast.MemberExpr:
		return !expressionMayHaveEffects(expr)
	case *ast.CallExpr:
		function := awaitLocalFunction(value, c.functions)
		return function != nil && !c.selectionFunctions[function.Name] && awaitReadOnlyReturn(function) &&
			awaitNonblockingArguments(value, function) && c.awaitQueryArguments(value.Args, nil)
	default:
		return false
	}
}

func (c *compiler) awaitQueryBinaryOperand(value *ast.BinaryExpr) bool {
	switch value.Op {
	case "in":
		return !expressionMayHaveEffects(value.Left) && c.awaitQueryMembership(value.Right)
	case "==", "!=":
		return c.awaitQueryComparisonOperand(value.Left) && c.awaitQueryComparisonOperand(value.Right)
	default:
		return value.Op != "<-" && c.awaitQueryOperand(value.Left, nil) && c.awaitQueryOperand(value.Right, nil)
	}
}

// The comparison consumes the optional value before the terminal starts.
// A nullable setter, by contrast, can retain a pointer in its SQL arguments.
func (c *compiler) awaitQueryComparisonOperand(value ast.Expr) bool {
	if _, literal := value.(*ast.Literal); literal || value == nil || !value.IsNullable() {
		return c.awaitQueryOperand(value, nil)
	}
	if value.IsListType() || expressionMayHaveEffects(value) {
		return false
	}
	switch name := value.GetTypeTag(); name {
	case "Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal":
		return true
	default:
		return c.enums[name]
	}
}

// Membership conditions copy scalar bindings when they are built, so the
// terminal does not retain the input list's backing storage.
func (c *compiler) awaitQueryMembership(expr ast.Expr) bool {
	if expr == nil || expr.IsNullable() {
		return false
	}
	switch value := expr.(type) {
	case *ast.RangeExpr:
		return c.awaitQueryOperand(value.Start, nil) && c.awaitQueryOperand(value.End, nil)
	case *ast.ListExpr:
		for _, item := range value.Items {
			if !c.awaitQueryOperand(item, nil) {
				return false
			}
		}
		return true
	case *ast.Ident, *ast.MemberExpr:
		return expr.IsListType() && !expressionMayHaveEffects(expr)
	case *ast.CallExpr:
		if member, method := value.Func.(*ast.MemberExpr); method && member.Object.IsListType() &&
			!member.SafeCall && (member.Field == "filter" || member.Field == "map") {
			return len(value.Args) == 1 && c.awaitQueryMembership(member.Object) && c.awaitQueryArgument(value.Args[0].Value, nil)
		}
		function := awaitLocalFunction(value, c.functions)
		return expr.IsListType() && function != nil && !c.selectionFunctions[function.Name] && awaitReadOnlyReturn(function) &&
			awaitNonblockingArguments(value, function) && c.awaitQueryArguments(value.Args, nil)
	default:
		return false
	}
}

func (c *compiler) prepareAwaitQueryReceiver(b *strings.Builder, expr ast.Expr) {
	if !c.awaitPhasePrefix.splitsQuery(expr) {
		return
	}
	call := expr.(*ast.CallExpr)
	alias, _ := c.awaitQueryAliasAccess(call)
	c.captureAwaitQueryReceiver(b, alias != nil)
	c.awaitPhasePrefix.preparedQuery = expr
}

func (c *compiler) captureAwaitQueryReceiver(b *strings.Builder, alias bool) {
	c.resultTmp++
	name := "_awaitQuery" + strconv.Itoa(c.resultTmp)
	if alias {
		// Capture a read-only header while access to the original builder
		// is ordered. Later modifiers only append to or replace its slices.
		c.write("%s := *(%s)", name, b.String())
		b.Reset()
		b.WriteString("(&")
		b.WriteString(name)
		b.WriteByte(')')
	} else {
		c.write("%s := %s", name, b.String())
		b.Reset()
		b.WriteString(name)
	}
}

func (c *compiler) prepareAwaitLoadArgument(query, operand ast.Expr, value string) string {
	if !c.awaitPhasePrefix.splitsQuery(query) {
		return value
	}
	c.awaitPhasePrefix.preparedQuery = query
	return c.captureExpressionValue(operand, value, "")
}

func (c *compiler) recordAwaitQueryOperation(expr ast.Expr, beforeIO int) {
	phase := c.awaitPhasePrefix
	if !phase.splitsQuery(expr) {
		return
	}
	if phase.preparedQuery != expr {
		panic(&InternalCompilerError{Detail: "await query published before its receiver was prepared"})
	}
	phase.preparedQuery = nil
	if phase.terminalQuery == expr {
		phase.cut.beforeIO = beforeIO
		return
	}
	phase.cut.suspensions = append(phase.cut.suspensions, awaitSuspension{
		beforeIO: beforeIO, afterIO: c.b.Len() + 1,
	})
}
