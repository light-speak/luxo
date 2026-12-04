package codegen

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
)

type awaitPhaseKind uint8

const (
	awaitWholeTask awaitPhaseKind = iota
	awaitNativeBoundary
	awaitQueryBoundary
	awaitAggregateBoundary
	awaitDiagnosticBoundary
	awaitResumableBoundary
)

type awaitPhaseCut struct {
	kind               awaitPhaseKind
	channelRange       bool
	cancelChannelSends bool
	prefix             *awaitPhasePrefix
	beforeIO           int // one-based offset in the generated body
	suspensions        []awaitSuspension
}

type awaitSuspension struct {
	beforeIO, afterIO int
	restore           string
	channelSend       bool
}

type awaitPhasePrefix struct {
	call          *ast.CallExpr
	terminalQuery *ast.CallExpr
	preparedQuery ast.Expr
	awaitForwardingSites
	forwarders map[*ast.CallExpr]*ast.FnDecl
	saveLocks  []string
	binding    *awaitDeferredBinding
	cut        awaitPhaseCut
}

type awaitForwardingSites struct {
	diagnostics []*ast.MemberExpr
	nativeCalls []*ast.CallExpr
	queries     []*ast.CallExpr
	saves       []*ast.CallExpr
	channels    []ast.Expr
	valueWhens  []*ast.WhenExpr
}

type awaitTaskPhase struct {
	waitFor, resumeAfter []string
	signal               string
	cut                  awaitPhaseCut
	memoryLock           int
	conditional          bool
}

// A deferred range is eligible for a resumable cut if its complete prefix
// later passes verification. Never send this marker to code generation.
var deferredAwaitRange = &awaitPhasePrefix{cut: awaitPhaseCut{kind: awaitResumableBoundary}}

// Follow local functions whose potentially blocking operations can be split
// from their generated memory accesses without changing which calls execute.
func (c *compiler) awaitPrefixFor(source ast.Expr) *awaitPhasePrefix {
	return c.planAwaitPrefix(source, false)
}

func (c *compiler) planAwaitPrefix(source ast.Expr, deferRange bool) *awaitPhasePrefix {
	var forwarders map[*ast.CallExpr]*ast.FnDecl
	var visited map[*ast.FnDecl]bool
	var sites awaitForwardingSites
	for {
		if sites.hasSuspensions() && !expressionMayHaveEffects(source) {
			return awaitSuspendingPrefix(sites, forwarders)
		}
		switch expr := source.(type) {
		case *ast.BinaryExpr:
			source = terminalAwaitArithmeticOperand(expr)
		case *ast.UnaryExpr:
			return c.awaitUnaryPrefix(expr, sites, forwarders)
		case *ast.WhenExpr:
			switch c.awaitForwardingWhen(expr, &sites, deferRange, true) {
			case awaitForwardingDeferred:
				return deferredAwaitRange
			case awaitForwardingReady:
				if sites.hasSuspensions() {
					return awaitSuspendingPrefix(sites, forwarders)
				}
			}
			return nil
		case *ast.CallExpr:
			if c.recordAwaitSaveBoundary(expr, &sites) {
				return awaitSuspendingPrefix(sites, forwarders)
			}
			if c.recordAwaitQueryBoundary(expr, &sites) {
				if sites.hasSuspensions() {
					sites.queries = append(sites.queries, expr)
					return awaitSuspendingPrefix(sites, forwarders)
				}
				return &awaitPhasePrefix{terminalQuery: expr, forwarders: forwarders, cut: awaitPhaseCut{kind: awaitQueryBoundary}}
			}
			function := awaitLocalFunction(expr, c.functions)
			if function == nil || visited[function] || c.selectionFunctions[function.Name] ||
				hasVariadicParameter(function) {
				return nil
			}
			if !awaitNonblockingArguments(expr, function) {
				return c.awaitArgumentPrefix(expr, function, sites, forwarders, deferRange)
			}
			returned, deferred := c.awaitForwardingReturn(function, &sites, deferRange)
			if deferred {
				return deferredAwaitRange
			}
			if returned == nil {
				return nil
			}
			if visited == nil {
				visited = make(map[*ast.FnDecl]bool)
				forwarders = make(map[*ast.CallExpr]*ast.FnDecl)
			}
			visited[function] = true
			forwarders[expr] = function
			source = returned.Value
		case *ast.MemberExpr:
			if awaitDiagnosticMember(expr) {
				sites.diagnostics = append(sites.diagnostics, expr)
				return awaitSuspendingPrefix(sites, forwarders)
			}
			source = awaitFieldOperand(expr)
		default:
			return nil
		}
	}
}

func (c *compiler) awaitArgumentPrefix(call *ast.CallExpr, function *ast.FnDecl, sites awaitForwardingSites, forwarders map[*ast.CallExpr]*ast.FnDecl, deferRange bool) *awaitPhasePrefix {
	switch c.awaitReadOnlyCallArguments(call, function, &sites, deferRange) {
	case awaitForwardingDeferred:
		return deferredAwaitRange
	case awaitForwardingReady:
		if sites.hasSuspensions() {
			return awaitSuspendingPrefix(sites, forwarders)
		}
	}
	return nil
}

func (c *compiler) awaitUnaryPrefix(expr *ast.UnaryExpr, sites awaitForwardingSites, forwarders map[*ast.CallExpr]*ast.FnDecl) *awaitPhasePrefix {
	if expr.Op != "?" {
		if rememberAwaitChannel(expr, &sites) {
			return awaitSuspendingPrefix(sites, forwarders)
		}
		return nil
	}
	call, ok := expr.Value.(*ast.CallExpr)
	if !ok || !c.nativeAwaitTerminal(call) {
		return nil
	}
	if sites.hasSuspensions() {
		sites.nativeCalls = append(sites.nativeCalls, call)
		return awaitSuspendingPrefix(sites, forwarders)
	}
	return &awaitPhasePrefix{call: call, forwarders: forwarders, cut: awaitPhaseCut{kind: awaitNativeBoundary}}
}

func (sites *awaitForwardingSites) hasSuspensions() bool {
	return len(sites.diagnostics) != 0 || sites.resumesAfterIO()
}

func (sites *awaitForwardingSites) resumesAfterIO() bool {
	return len(sites.nativeCalls) != 0 || len(sites.queries) != 0 || len(sites.saves) != 0 || len(sites.channels) != 0
}

func awaitSuspendingPrefix(sites awaitForwardingSites, forwarders map[*ast.CallExpr]*ast.FnDecl) *awaitPhasePrefix {
	kind := awaitDiagnosticBoundary
	if sites.resumesAfterIO() {
		kind = awaitResumableBoundary
	}
	channelRange := slices.ContainsFunc(sites.channels, func(site ast.Expr) bool {
		_, rangeLoop := site.(*ast.ForStmt)
		return rangeLoop
	})
	return &awaitPhasePrefix{awaitForwardingSites: sites, forwarders: forwarders,
		cut: awaitPhaseCut{kind: kind, channelRange: channelRange}}
}

func (prefix *awaitPhasePrefix) splitsDiagnostic(member *ast.MemberExpr) bool {
	return prefix != nil && slices.Contains(prefix.diagnostics, member)
}

func (prefix *awaitPhasePrefix) splitsNative(value ast.Expr) bool {
	call, ok := value.(*ast.CallExpr)
	return ok && prefix != nil && slices.Contains(prefix.nativeCalls, call)
}

func (prefix *awaitPhasePrefix) splitsQuery(value ast.Expr) bool {
	if prefix == nil {
		return false
	}
	call, ok := value.(*ast.CallExpr)
	return ok && (prefix.terminalQuery == call || slices.Contains(prefix.queries, call))
}

func (prefix *awaitPhasePrefix) splitsSave(value ast.Expr) bool {
	call, ok := value.(*ast.CallExpr)
	return ok && prefix != nil && slices.Contains(prefix.saves, call)
}

func (prefix *awaitPhasePrefix) splitsChannel(value ast.Expr) bool {
	return prefix != nil && slices.Contains(prefix.channels, value)
}

func (prefix *awaitPhasePrefix) inlinesWhen(value *ast.WhenExpr) bool {
	return prefix != nil && slices.Contains(prefix.valueWhens, value)
}

func awaitDiagnosticMember(expr *ast.MemberExpr) bool {
	supported := !expr.SafeCall || expr.Object.IsModelType() && !expr.Object.IsListType()
	return supported && builtin.IsDebugProperty(expr) && !isLogTarget(expr.Object) && !expressionMayHaveEffects(expr.Object)
}

func terminalAwaitArithmeticOperand(expr *ast.BinaryExpr) ast.Expr {
	if expr.IsNullable() || expr.IsListType() || expr.GetTypeTag() != "Int" && expr.GetTypeTag() != "Float" {
		return nil
	}
	switch expr.Op {
	case "+", "-", "*", "/", "%":
		if _, literal := expr.Right.(*ast.Literal); literal {
			return expr.Left
		}
		// Lowering materializes a non-literal left operand before an
		// effectful right operand, including a call that unwraps a result.
		if !expressionMayHaveEffects(expr.Left) {
			return expr.Right
		}
	}
	return nil
}

func (c *compiler) nativeAwaitTerminal(call *ast.CallExpr) bool {
	name, ok := call.Func.(*ast.Ident)
	if !ok || !c.nativeFunctions[name.Name] {
		return false
	}
	declaration := c.functions[name.Name]
	return declaration != nil && awaitNonblockingArguments(call, declaration)
}

func awaitNonblockingArguments(call *ast.CallExpr, declaration *ast.FnDecl) bool {
	if !awaitNonblockingDefaults(declaration) {
		return false
	}
	for _, arg := range call.Args {
		if expressionMayHaveEffects(arg.Value) {
			return false
		}
	}
	return true
}

func awaitNonblockingDefaults(declaration *ast.FnDecl) bool {
	for _, param := range declaration.Params {
		if param.Default != nil && expressionMayHaveEffects(param.Default) {
			return false
		}
	}
	return true
}

type awaitForwardingStatus uint8

const (
	awaitForwardingBlocked awaitForwardingStatus = iota
	awaitForwardingReady
	awaitForwardingDeferred
)

func (c *compiler) awaitForwardingReturn(fn *ast.FnDecl, sites *awaitForwardingSites, deferRange bool) (*ast.ReturnStmt, bool) {
	body := fn.Body.Stmts
	if fn.ReturnType == nil || len(body) == 0 {
		return nil, false
	}
	ret, ok := body[len(body)-1].(*ast.ReturnStmt)
	if !ok {
		return nil, false
	}
	switch c.awaitForwardingStatements(body[:len(body)-1], sites, deferRange) {
	case awaitForwardingReady:
		return ret, false
	case awaitForwardingDeferred:
		return nil, true
	default:
		return nil, false
	}
}

func (c *compiler) awaitForwardingStatements(body []ast.Stmt, sites *awaitForwardingSites, deferRange bool) awaitForwardingStatus {
	var mutableLocal, channelRange bool
	for _, statement := range body {
		switch s := statement.(type) {
		case *ast.ValStmt:
			if s.Mutable && !expressionMayHaveEffects(s.Value) {
				mutableLocal = true
				continue
			}
			if !s.Mutable {
				if status := c.awaitForwardingValue(s.Value, sites, deferRange); status != awaitForwardingReady {
					return status
				}
				continue
			}
		case *ast.AssignStmt:
			if (len(sites.diagnostics) == 0 || sites.resumesAfterIO()) &&
				!expressionMayHaveEffects(s.Target) && !expressionMayHaveEffects(s.Value) {
				continue
			}
		case *ast.ExprStmt:
			if status := c.awaitForwardingStatementExpr(s.Expr, sites, deferRange); status != awaitForwardingReady {
				return status
			}
			continue
		case *ast.IfStmt:
			if s.Then != nil && !expressionMayHaveEffects(s.Condition) {
				switch c.awaitForwardingStatements(s.Then.Stmts, sites, deferRange) {
				case awaitForwardingReady:
					continue
				case awaitForwardingDeferred:
					return awaitForwardingDeferred
				}
			}
		case *ast.ForStmt:
			if awaitChannelRange(s) {
				if deferRange {
					return awaitForwardingDeferred
				}
				sites.channels = append(sites.channels, s)
				channelRange = true
				continue
			}
		}
		return awaitForwardingBlocked
	}
	// A supported range may keep a mutable accumulator in the forwarded task.
	if mutableLocal && !channelRange {
		return awaitForwardingBlocked
	}
	return awaitForwardingReady
}

func (c *compiler) awaitForwardingValue(value ast.Expr, sites *awaitForwardingSites, deferRange bool) awaitForwardingStatus {
	if value == nil || !expressionMayHaveEffects(value) || c.awaitQueryBuilder(value) || c.rememberAwaitSuspension(value, sites) {
		return awaitForwardingReady
	}
	var operand ast.Expr
	switch expr := value.(type) {
	case *ast.WhenExpr:
		return c.awaitForwardingWhen(expr, sites, deferRange, true)
	case *ast.UnaryExpr:
		if expr.Op == "throw" && !expressionMayHaveEffects(expr.Value) {
			return awaitForwardingReady
		}
	case *ast.BinaryExpr:
		operand = terminalAwaitArithmeticOperand(expr)
	case *ast.MemberExpr:
		operand = awaitFieldOperand(expr)
	case *ast.CallExpr:
		return c.awaitReadOnlyCallArguments(expr, awaitLocalFunction(expr, c.functions), sites, deferRange)
	}
	if operand != nil {
		return c.awaitForwardingValue(operand, sites, deferRange)
	}
	return awaitForwardingBlocked
}

func awaitFieldOperand(expr *ast.MemberExpr) ast.Expr {
	if expr.DeclaredField && !expr.SafeCall {
		return expr.Object
	}
	return nil
}

func (c *compiler) awaitReadOnlyCallArguments(call *ast.CallExpr, function *ast.FnDecl, sites *awaitForwardingSites, deferRange bool) awaitForwardingStatus {
	if function == nil || c.selectionFunctions[function.Name] || hasVariadicParameter(function) ||
		!awaitReadOnlyReturn(function) || !awaitNonblockingDefaults(function) {
		return awaitForwardingBlocked
	}
	// The regular call captures explicit arguments in source order before
	// assigning named argument positions or filling omitted defaults.
	for _, argument := range call.Args {
		if status := c.awaitForwardingValue(argument.Value, sites, deferRange); status != awaitForwardingReady {
			return status
		}
	}
	return awaitForwardingReady
}

func (c *compiler) awaitForwardingStatementExpr(value ast.Expr, sites *awaitForwardingSites, deferRange bool) awaitForwardingStatus {
	if branch, ok := value.(*ast.WhenExpr); ok {
		return c.awaitForwardingWhen(branch, sites, deferRange, false)
	}
	if c.rememberAwaitSuspension(value, sites) || awaitNonblockingChannelClose(value) {
		return awaitForwardingReady
	}
	return awaitForwardingBlocked
}

func (c *compiler) awaitForwardingWhen(expr *ast.WhenExpr, sites *awaitForwardingSites, deferRange, asValue bool) awaitForwardingStatus {
	if expr.Subject != nil && expressionMayHaveEffects(expr.Subject) {
		return awaitForwardingBlocked
	}
	before := sites.suspensionCount()
	for _, branch := range runtimeWhenBranches(expr) {
		if branch.IsType == "" && expressionMayHaveEffects(branch.Condition) {
			return awaitForwardingBlocked
		}
		if status := c.awaitForwardingWhenBody(branch.Body, sites, deferRange, asValue); status != awaitForwardingReady {
			return status
		}
	}
	status := c.awaitForwardingWhenBody(expr.Else, sites, deferRange, asValue)
	if status == awaitForwardingReady && asValue && sites.suspensionCount() != before {
		sites.valueWhens = append(sites.valueWhens, expr)
	}
	return status
}

func (sites *awaitForwardingSites) suspensionCount() int {
	return len(sites.diagnostics) + len(sites.nativeCalls) + len(sites.queries) + len(sites.saves) + len(sites.channels)
}

func (c *compiler) awaitForwardingWhenBody(value ast.Expr, sites *awaitForwardingSites, deferRange, asValue bool) awaitForwardingStatus {
	if value == nil || !expressionMayHaveEffects(value) {
		return awaitForwardingReady
	}
	if branch, ok := value.(*ast.LambdaExpr); ok && len(branch.Params) == 0 && branch.Body != nil {
		if asValue {
			return c.awaitForwardingValueBlock(branch.Body.Stmts, sites, deferRange)
		}
		return c.awaitForwardingStatements(branch.Body.Stmts, sites, deferRange)
	}
	if asValue {
		return c.awaitForwardingValue(value, sites, deferRange)
	}
	return c.awaitForwardingStatementExpr(value, sites, deferRange)
}

func (c *compiler) awaitForwardingValueBlock(body []ast.Stmt, sites *awaitForwardingSites, deferRange bool) awaitForwardingStatus {
	for index, statement := range body {
		switch s := statement.(type) {
		case *ast.ReturnStmt:
			return c.awaitForwardingValueResult(body[:index], s.Value, sites, deferRange)
		case *ast.ThrowStmt:
			if expressionMayHaveEffects(s.Error) {
				return awaitForwardingBlocked
			}
			return c.awaitForwardingStatements(body[:index], sites, deferRange)
		case *ast.ExprStmt:
			if index == len(body)-1 {
				return c.awaitForwardingValueResult(body[:index], s.Expr, sites, deferRange)
			}
		}
	}
	return c.awaitForwardingStatements(body, sites, deferRange)
}

func (c *compiler) awaitForwardingValueResult(body []ast.Stmt, value ast.Expr, sites *awaitForwardingSites, deferRange bool) awaitForwardingStatus {
	if status := c.awaitForwardingStatements(body, sites, deferRange); status != awaitForwardingReady {
		return status
	}
	return c.awaitForwardingValue(value, sites, deferRange)
}

func awaitNonblockingChannelClose(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	member, ok := call.Func.(*ast.MemberExpr)
	return ok && member.Field == "close" && !member.SafeCall &&
		member.Object.GetTypeTag() == "Channel" && !member.Object.IsListType() &&
		!expressionMayHaveEffects(member.Object)
}

func awaitChannelRange(loop *ast.ForStmt) bool {
	return loop.VarName != "" && loop.Collection != nil && loop.Collection.GetTypeTag() == "Channel" &&
		!loop.Collection.IsListType() && !expressionMayHaveEffects(loop.Collection) &&
		awaitNonblockingLoopBody(loop.Body)
}

// Repeated memory accesses may run under the phase lock only when every
// operation in the body is known to complete without waiting for a peer.
func awaitNonblockingLoopBody(body *ast.Block) bool {
	if body == nil {
		return false
	}
	for _, statement := range body.Stmts {
		switch s := statement.(type) {
		case *ast.ValStmt:
			if !expressionMayHaveEffects(s.Value) {
				continue
			}
		case *ast.AssignStmt:
			if !expressionMayHaveEffects(s.Target) && !expressionMayHaveEffects(s.Value) {
				continue
			}
		case *ast.IfStmt:
			if !expressionMayHaveEffects(s.Condition) && awaitNonblockingLoopBody(s.Then) {
				continue
			}
		case *ast.ThrowStmt:
			if !expressionMayHaveEffects(s.Error) {
				continue
			}
		case *ast.BreakStmt, *ast.ContinueStmt:
			continue
		}
		return false
	}
	return true
}

func (c *compiler) rememberAwaitSuspension(expr ast.Expr, sites *awaitForwardingSites) bool {
	switch value := expr.(type) {
	case *ast.CallExpr:
		if c.recordAwaitSaveBoundary(value, sites) {
			return true
		}
		if c.recordAwaitQueryBoundary(value, sites) {
			sites.queries = append(sites.queries, value)
			return true
		}
	case *ast.MemberExpr:
		if awaitDiagnosticMember(value) {
			sites.diagnostics = append(sites.diagnostics, value)
			return true
		}
	case *ast.UnaryExpr:
		if call, ok := value.Value.(*ast.CallExpr); value.Op == "?" && ok && c.nativeAwaitTerminal(call) {
			sites.nativeCalls = append(sites.nativeCalls, call)
			return true
		}
	}
	return rememberAwaitChannel(expr, sites)
}

func rememberAwaitChannel(expr ast.Expr, sites *awaitForwardingSites) bool {
	switch value := expr.(type) {
	case *ast.UnaryExpr:
		if value.Op != "<-" || expressionMayHaveEffects(value.Value) {
			return false
		}
	case *ast.BinaryExpr:
		if value.Op != "<-" || expressionMayHaveEffects(value.Left) || expressionMayHaveEffects(value.Right) {
			return false
		}
	default:
		return false
	}
	sites.channels = append(sites.channels, expr)
	return true
}

// Lower the verified prefix in the task's existing error boundary. Formal
// arguments are materialized by the ordinary call ABI before entering its scope.
func (c *compiler) compileAwaitForwarder(call *ast.CallExpr, fn *ast.FnDecl, result string) string {
	var local [8]string
	var args []string
	var captured []bool
	if len(call.Args) <= len(local) && c.directAwaitArguments(call, fn, local[:len(call.Args)]) {
		args = local[:len(call.Args)]
	} else {
		captured = make([]bool, len(fn.Params))
		args = c.compileFunctionArguments(call, fn, captured)
	}
	var reserved []string
	if result == "" {
		c.resultTmp++
		result = "_awaitForwarded" + strconv.Itoa(c.resultTmp)
		c.write("var %s %s", result, compiledFunctionGoType(fn.ReturnType, c.models))
	} else {
		reserved = []string{result}
	}
	c.write("{")
	sub := *c
	sub.indent += "\t"
	if c.awaitPhasePrefix.terminalQuery != nil || len(c.awaitPhasePrefix.queries) != 0 {
		// Keep the ordinary local function's query shape. Its calls do not
		// inherit the enclosing API's scope, pagination, or client selection.
		sub.api = functionCompilerAPI(fn)
		sub.paginate = false
		sub.pagingQuery = false
		sub.pagePlan = nil
		sub.pageQueries = nil
		sub.pageSlots = nil
		sub.paginationTotals = nil
		sub.clientSelection = ""
		sub.useFunctionQueryMetadata(fn)
	}
	sub.bindings = c.generator.parameterBindings(fn.Params, fn.Body, c.models, c.enums, reserved...)
	sub.vars = make(map[string]valType, len(fn.Params))
	registerCallableParams(&sub, fn.Params)
	sub.bindAwaitForwarderArguments(fn, args, captured)
	body := fn.Body.Stmts
	for _, statement := range body[:len(body)-1] {
		sub.compileStmt(statement)
	}
	ret := body[len(body)-1].(*ast.ReturnStmt)
	value := sub.compileAssignedValue(ret.Value, fn.ReturnType)
	sub.write("%s = %s", result, value)
	c.resultTmp = sub.resultTmp
	c.write("}")
	return result
}

// A direct scalar task result can be assigned inside the inlined call. Reserve
// the caller's name so a callee parameter or local cannot shadow its destination.
func (c *compiler) compileAwaitForwarderToTaskResult(task awaitTask) bool {
	if c.awaitPhasePrefix == nil || task.isQuery || task.goType != "int64" {
		return false
	}
	call, ok := task.source.(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := c.awaitPhasePrefix.forwarders[call]
	if fn == nil || compiledFunctionGoType(fn.ReturnType, c.models) != task.goType {
		return false
	}
	destination := c.bindings.name(task.varName)
	if destination == "" || runtimeLocalName(destination) {
		return false
	}
	c.compileAwaitForwarder(call, fn, destination)
	return true
}

func (c *compiler) bindAwaitForwarderArguments(fn *ast.FnDecl, args []string, captured []bool) {
	if captured == nil {
		c.bindAwaitForwarderLocals(fn, args)
		return
	}
	for index, param := range fn.Params {
		name := c.bindings.name(param.Name)
		if captured[index] {
			// The caller's fresh slot already has the callee's parameter type.
			name = args[index]
			if c.bindings == nil {
				c.bindings = make(localBindings, len(fn.Params))
			}
			c.bindings[param.Name] = name
		} else {
			c.write("var %s %s = %s", name, compiledFunctionGoType(param.Type, c.models), args[index])
		}
		c.write("_ = %s", name)
	}
}

func (c *compiler) bindAwaitForwarderLocals(fn *ast.FnDecl, args []string) {
	if len(args) == 0 {
		return
	}
	// One declaration reads every caller value before any callee name can
	// shadow it. Exact argument types allow short declarations here.
	var local [8]string
	names := local[:len(args)]
	for index, param := range fn.Params {
		names[index] = c.bindings.name(param.Name)
	}
	bindings := strings.Join(names, ", ")
	c.write("%s := %s", bindings, strings.Join(args, ", "))
	c.write("%s_ = %s", strings.Repeat("_, ", len(names)-1), bindings)
}

type awaitPhaseAccess struct {
	writer  int // one-based task index
	readers []int
}

// Ordinary phase history tracks prerequisites that can publish without a peer.
// Whole-task completion for passive observers is planned separately.
func (c *compiler) planAwaitPhases(tasks []awaitTask, effects []awaitTaskEffects) []awaitTaskPhase {
	var localCuts [8]awaitPhaseCut
	cuts := c.awaitPhaseCuts(tasks, effects, localCuts[:])
	var localLocks [8]int
	locks := awaitMemoryLocks(cuts, effects, localLocks[:])
	if c.finalizeAwaitRanges(tasks, cuts, locks) {
		locks = awaitMemoryLocks(cuts, effects, locks)
	}
	if !cancelAwaitRangeSends(cuts, locks, effects) {
		locks = awaitMemoryLocks(cuts, effects, locks)
	}
	retainAwaitCuts(cuts, locks, effects)
	history := make(map[awaitRegion]awaitPhaseAccess)
	var phases []awaitTaskPhase
	for index, cut := range cuts {
		lock := 0
		if locks != nil {
			lock = locks[index]
		}
		if lock == 0 && !cut.cancelChannelSends {
			continue
		}
		if phases == nil {
			phases = make([]awaitTaskPhase, len(tasks))
		}
		phases[index].cut = cut
		phases[index].memoryLock = lock
	}
	var localPrior [8]int
	prior := localPrior[:0]
	for index := range tasks {
		effect := effects[index]
		prior = appendAwaitPhasePrerequisites(prior[:0], history, effect.accesses)
		if len(prior) != 0 && phases == nil {
			phases = make([]awaitTaskPhase, len(tasks))
		}
		for _, dependency := range prior {
			name := c.awaitPhaseSignal(&phases[dependency], awaitCutAt(cuts, dependency))
			phases[index].waitFor = append(phases[index].waitFor, name)
		}
		// A diagnostic whose cut was not retained may wait for the same
		// peers as an opaque native call, including for a pipe reader.
		if awaitCutAt(cuts, index).kind != awaitWholeTask || !effect.synchronizes && !effect.diagnostic {
			recordAwaitPhase(history, effect.accesses, index)
		}
	}
	c.awaitDiagnosticContinuations(phases, cuts, effects)
	return c.awaitWholeWriterCompletions(tasks, phases, cuts, effects)
}

// A whole writer may need another task to complete a rendezvous. A passive
// observer that does not gate such a task can safely wait for writer completion.
func (c *compiler) awaitWholeWriterCompletions(tasks []awaitTask, phases []awaitTaskPhase, cuts []awaitPhaseCut, effects []awaitTaskEffects) []awaitTaskPhase {
	var localProgress [8]bool
	var progress []bool
	for writer, effect := range effects {
		if awaitCutAt(cuts, writer).kind != awaitWholeTask || !effect.synchronizes && !effect.diagnostic {
			continue
		}
		for observer := writer + 1; observer < len(tasks); observer++ {
			if !awaitWritesOverlap(effect.accesses, effects[observer].accesses) || !c.awaitPassiveObserver(tasks[observer].source) {
				continue
			}
			if progress == nil {
				progress = c.awaitProgressPrerequisites(tasks, phases, effects, localProgress[:])
			}
			if progress[observer] {
				continue
			}
			if phases == nil {
				phases = make([]awaitTaskPhase, len(tasks))
			}
			signal := c.awaitPhaseSignal(&phases[writer], awaitPhaseCut{})
			phases[observer].waitFor = append(phases[observer].waitFor, signal)
		}
	}
	return phases
}

// Keep prerequisites of effectful tasks runnable, even if those edges pass
// through an otherwise passive observer. Include waits after diagnostic I/O.
func (c *compiler) awaitProgressPrerequisites(tasks []awaitTask, phases []awaitTaskPhase, effects []awaitTaskEffects, storage []bool) []bool {
	progress := slices.Grow(storage[:0], len(tasks))[:len(tasks)]
	var localPending [8]int
	pending := localPending[:0]
	bySignal := make(map[string]int)
	for index, task := range tasks {
		effect := effects[index]
		progress[index] = effect.synchronizes || effect.diagnostic || !c.awaitPassiveObserver(task.source)
		if phases != nil {
			if signal := phases[index].signal; signal != "" {
				bySignal[signal] = index
			}
			if progress[index] {
				pending = append(pending, index)
			}
		}
	}
	for index := 0; index < len(pending); index++ {
		phase := phases[pending[index]]
		for _, waits := range [...][]string{phase.waitFor, phase.resumeAfter} {
			for _, signal := range waits {
				if predecessor, ok := bySignal[signal]; ok && !progress[predecessor] {
					progress[predecessor] = true
					pending = append(pending, predecessor)
				}
			}
		}
	}
	return progress
}

// A projection cannot help a peer by failing, starting asynchronous work, or
// performing I/O. A local helper with one projection return has the same role.
func (c *compiler) awaitPassiveObserver(source ast.Expr) bool {
	call, ok := source.(*ast.CallExpr)
	if !ok {
		return awaitPassiveProjection(source)
	}
	fn := awaitLocalFunction(call, c.functions)
	if fn == nil || len(fn.Body.Stmts) != 1 || c.selectionFunctions[fn.Name] {
		return false
	}
	ret, ok := fn.Body.Stmts[0].(*ast.ReturnStmt)
	if !ok || !awaitPassiveProjection(ret.Value) {
		return false
	}
	for _, parameter := range fn.Params {
		if parameter.Default != nil && !awaitPassiveProjection(parameter.Default) {
			return false
		}
	}
	for _, argument := range call.Args {
		if !awaitPassiveProjection(argument.Value) {
			return false
		}
	}
	return true
}

func awaitPassiveProjection(expr ast.Expr) bool {
	switch value := expr.(type) {
	case *ast.Ident:
		return value.Name != "my"
	case *ast.Literal:
		return true
	case *ast.MemberExpr:
		return value.DeclaredField && !builtin.IsDebugProperty(value) && awaitPassiveProjection(value.Object)
	default:
		return false
	}
}

// Blocking peers can already rule out a range. Recheck the conflict graph
// only if a range that could have used a lock fails full prefix verification.
func (c *compiler) finalizeAwaitRanges(tasks []awaitTask, cuts []awaitPhaseCut, locks []int) bool {
	recheck := false
	for index, cut := range cuts {
		if cut.prefix != deferredAwaitRange {
			continue
		}
		cuts[index] = awaitPhaseCut{}
		if locks == nil || locks[index] == 0 {
			continue
		}
		if prefix := c.awaitPrefixFor(tasks[index].source); prefix != nil {
			cuts[index] = prefix.cut
			cuts[index].prefix = prefix
		} else {
			recheck = true
		}
	}
	return recheck
}

// A cancellable range requires its generated senders to observe the same
// cancellation. Keep ordinary channel semantics when a sender cannot be split.
func cancelAwaitRangeSends(cuts []awaitPhaseCut, locks []int, effects []awaitTaskEffects) bool {
	hasRange := false
	for index, lock := range locks {
		if lock != 0 && cuts[index].channelRange {
			hasRange = true
			break
		}
	}
	if !hasRange {
		return true
	}
	for index, effect := range effects {
		if effect.sendsOnChannel && !awaitCutHasSend(cuts[index]) {
			for index, cut := range cuts {
				if cut.channelRange {
					cuts[index] = awaitPhaseCut{}
				}
			}
			return false
		}
	}
	// Channel operands may alias even if their tasks share no other storage.
	for index, effect := range effects {
		if effect.sendsOnChannel && awaitCutHasSend(cuts[index]) {
			cuts[index].cancelChannelSends = true
		}
	}
	return true
}

func awaitCutHasSend(cut awaitPhaseCut) bool {
	if slices.ContainsFunc(cut.suspensions, func(site awaitSuspension) bool { return site.channelSend }) {
		return true
	}
	return cut.prefix != nil && slices.ContainsFunc(cut.prefix.channels, func(site ast.Expr) bool {
		_, send := site.(*ast.BinaryExpr)
		return send
	})
}

func (c *compiler) awaitDiagnosticContinuations(phases []awaitTaskPhase, cuts []awaitPhaseCut, effects []awaitTaskEffects) {
	for index := range phases {
		source := &phases[index]
		if source.signal == "" || source.cut.kind != awaitDiagnosticBoundary {
			continue
		}
		// After writing the already rendered record, the task may resume
		// reading. Wait for each later writer's memory phase, even writers
		// whose prerequisite is transitively ordered by an intervening task.
		for peer := index + 1; peer < len(phases); peer++ {
			// Protected continuations may reach their writes after a native
			// call. The logger resumes under the same lock without waiting
			// for that external operation to return.
			if awaitCutAt(cuts, peer).kind != awaitResumableBoundary &&
				awaitWritesOverlap(effects[peer].accesses, effects[index].accesses) {
				signal := c.awaitPhaseSignal(&phases[peer], awaitCutAt(cuts, peer))
				source.resumeAfter = append(source.resumeAfter, signal)
			}
		}
	}
}

func awaitCutAt(cuts []awaitPhaseCut, index int) awaitPhaseCut {
	if cuts == nil {
		return awaitPhaseCut{}
	}
	return cuts[index]
}

func (c *compiler) awaitPhaseCuts(tasks []awaitTask, effects []awaitTaskEffects, scratch []awaitPhaseCut) []awaitPhaseCut {
	var cuts []awaitPhaseCut
	for index := range tasks {
		effect := effects[index]
		var cut awaitPhaseCut
		if effect.cut != nil {
			cut = *effect.cut
		} else if tasks[index].body == "" && (effect.synchronizes || effect.diagnostic) {
			if prefix := c.planAwaitPrefix(tasks[index].source, true); prefix != nil {
				cut = prefix.cut
				cut.prefix = prefix
			}
		}
		if cut.kind != awaitWholeTask {
			if cuts == nil {
				if len(tasks) <= len(scratch) {
					cuts = scratch[:len(tasks)]
				} else {
					cuts = make([]awaitPhaseCut, len(tasks))
				}
			}
			cuts[index] = cut
		}
	}
	return cuts
}

func retainAwaitCuts(cuts []awaitPhaseCut, locks []int, effects []awaitTaskEffects) {
	if cuts == nil {
		return
	}
	var blocked map[awaitRegion]bool
	for index := len(cuts) - 1; index >= 0; index-- {
		cut, effect := &cuts[index], effects[index]
		switch cut.kind {
		case awaitResumableBoundary:
			if !cut.cancelChannelSends && (locks == nil || locks[index] == 0) {
				*cut = awaitPhaseCut{}
			}
		case awaitDiagnosticBoundary:
			if awaitAccessesBlocked(effect.accesses, blocked) {
				*cut = awaitPhaseCut{}
			}
		}
		if cut.kind == awaitWholeTask && (effect.synchronizes || effect.diagnostic) {
			for _, access := range effect.accesses {
				if access.write {
					if blocked == nil {
						blocked = make(map[awaitRegion]bool)
					}
					blocked[access.region] = true
				}
			}
		}
	}
}

func awaitAccessesBlocked(accesses []awaitAccess, blocked map[awaitRegion]bool) bool {
	for _, access := range accesses {
		if blocked[access.region] {
			return true
		}
	}
	return false
}

func awaitWritesOverlap(writer, other []awaitAccess) bool {
	for _, write := range writer {
		if write.write {
			for _, access := range other {
				if write.region == access.region {
					return true
				}
			}
		}
	}
	return false
}

func (c *compiler) awaitPhaseSignal(phase *awaitTaskPhase, cut awaitPhaseCut) string {
	if phase.signal == "" {
		c.resultTmp++
		phase.signal = "_awaitReady" + strconv.Itoa(c.resultTmp)
		phase.cut = cut
	}
	return phase.signal
}

func appendAwaitPhasePrerequisites(result []int, history map[awaitRegion]awaitPhaseAccess, accesses []awaitAccess) []int {
	for _, access := range accesses {
		prior := history[access.region]
		if prior.writer != 0 {
			result = append(result, prior.writer-1)
		}
		if access.write {
			result = append(result, prior.readers...)
		}
	}
	slices.Sort(result)
	return slices.Compact(result)
}

func recordAwaitPhase(history map[awaitRegion]awaitPhaseAccess, accesses []awaitAccess, index int) {
	for _, access := range accesses {
		prior := history[access.region]
		if access.write {
			prior.writer = index + 1
			prior.readers = prior.readers[:0]
		} else {
			prior.readers = append(prior.readers, index)
		}
		history[access.region] = prior
	}
}

func (c *compiler) emitAwaitPhaseStart(phase awaitTaskPhase) {
	c.emitAwaitPhaseWait(phase.waitFor, phase.conditional)
	if len(phase.resumeAfter) != 0 {
		c.write("\t%sResumed := false", phase.signal)
	}
	if phase.memoryLock != 0 {
		c.write("\t_awaitGuard := api.AcquireTaskMemory(_awaitMemory%d)", phase.memoryLock)
		c.write("\tdefer _awaitGuard.Release()")
	}
}

func (c *compiler) emitAwaitPhaseWait(signals []string, conditional bool) {
	wait := "Wait"
	if conditional {
		wait = "WaitIfEnabled"
	}
	for _, name := range signals {
		c.write("\t%s.%s()", name, wait)
	}
}

func (c *compiler) emitAwaitSplitBody(body string, phase awaitTaskPhase, cut awaitPhaseCut) {
	if cut.kind == awaitDiagnosticBoundary || cut.kind == awaitResumableBoundary {
		c.emitAwaitSuspendingBody(body, phase, cut.suspensions)
		return
	}
	end := cut.beforeIO
	if end <= 0 || end > len(body)+1 {
		panic(&InternalCompilerError{Detail: "await memory phase completion was not emitted"})
	}
	c.b.WriteString(body[:end-1])
	c.releaseAwaitMemory(phase)
	if phase.signal != "" {
		c.write("\t%s.Publish()", phase.signal)
	}
	c.b.WriteString(body[end-1:])
}

func (c *compiler) releaseAwaitMemory(phase awaitTaskPhase) {
	if phase.memoryLock != 0 {
		c.write("\t_awaitGuard.Release()")
	}
}

func (c *compiler) emitAwaitSuspendingBody(body string, phase awaitTaskPhase, sites []awaitSuspension) {
	read := 0
	if len(sites) == 0 {
		panic(&InternalCompilerError{Detail: "await suspension was not emitted"})
	}
	for _, site := range sites {
		start, end := site.beforeIO-1, site.afterIO-1
		if start < read || end < start || end > len(body) {
			panic(&InternalCompilerError{Detail: "invalid await suspension offsets"})
		}
		c.b.WriteString(body[read:start])
		pending := c.emitAwaitSuspensionRestore(phase, site.restore)
		c.releaseAwaitMemory(phase)
		if phase.signal != "" {
			c.write("\t%s.Publish()", phase.signal)
		}
		if phase.cut.cancelChannelSends && site.channelSend {
			c.write("\tif ctx.Err() != nil { return context.Cause(ctx) }")
			c.write("\tselect {")
			c.write("\tcase %s:", strings.TrimSpace(body[start:end]))
			c.write("\tcase <-ctx.Done(): return context.Cause(ctx)")
			c.write("\t}")
		} else {
			c.b.WriteString(body[start:end])
		}
		if len(phase.resumeAfter) != 0 {
			c.write("\tif !%sResumed {", phase.signal)
			c.emitAwaitPhaseWait(phase.resumeAfter, phase.conditional)
			c.write("\t\t%sResumed = true", phase.signal)
			c.write("\t}")
		}
		if phase.memoryLock != 0 {
			c.write("\t_awaitGuard.Acquire()")
		}
		if pending != "" {
			c.write("\t%s = false", pending)
		}
		read = end
	}
	c.b.WriteString(body[read:])
}

func (c *compiler) emitAwaitSuspensionRestore(phase awaitTaskPhase, restore string) string {
	if restore == "" {
		return ""
	}
	c.resultTmp++
	pending := "_awaitInterrupted" + strconv.Itoa(c.resultTmp)
	c.write("\t%s := true", pending)
	c.write("\tdefer func() {")
	c.write("\t\tif !%s { return }", pending)
	if phase.memoryLock != 0 {
		c.write("\t\tif _awaitGuard.Acquire() {")
		c.write("\t\t\tdefer _awaitGuard.Release()")
		c.write("\t\t}")
	}
	c.write("\t\t%s", restore)
	c.write("\t}()")
	return pending
}

func (group *awaitAggregateGroup) canFuseAwaitPhases(phases []awaitTaskPhase) bool {
	if phases == nil || phases[group.tasks[0].taskIndex].cut.kind == awaitAggregateBoundary {
		return true
	}
	for _, task := range group.tasks {
		phase := phases[task.taskIndex]
		if phase.signal != "" || phase.memoryLock != 0 || len(phase.waitFor) != 0 {
			return false
		}
	}
	return true
}

// A consecutive group with the same prerequisites can prepare every predicate,
// publish once, and then execute the original fused database operation.
func (c *compiler) planAwaitAggregatePhases(tasks []awaitTask, phases []awaitTaskPhase, groups []awaitAggregateGroup) {
	for _, group := range groups {
		if group.canFuseAwaitPhases(phases) {
			continue
		}
		signal := c.awaitAggregatePhaseSignal(tasks, phases, group.tasks)
		if signal == "" {
			continue
		}
		for _, member := range group.tasks {
			phase := &phases[member.taskIndex]
			if phase.signal != "" && phase.signal != signal {
				mergeAwaitPhaseSignal(phases, phase.signal, signal)
			}
			phase.signal = ""
		}
		first := &phases[group.tasks[0].taskIndex]
		first.signal = signal
		first.cut = awaitPhaseCut{kind: awaitAggregateBoundary}
	}
}

func (c *compiler) awaitAggregatePhaseSignal(tasks []awaitTask, phases []awaitTaskPhase, members []awaitAggregate) string {
	first := members[0].taskIndex
	leader := phases[first]
	signal := ""
	for offset, member := range members {
		index := member.taskIndex
		phase := phases[index]
		call, query := tasks[index].source.(*ast.CallExpr)
		if index != first+offset || phase.memoryLock != leader.memoryLock || len(phase.resumeAfter) != 0 ||
			!slices.Equal(leader.waitFor, phase.waitFor) || !query || !c.awaitQueryTerminal(call) {
			return ""
		}
		if phase.signal != "" {
			if phase.cut.kind != awaitQueryBoundary {
				return ""
			}
			if signal == "" {
				signal = phase.signal
			}
		}
	}
	return signal
}

func mergeAwaitPhaseSignal(phases []awaitTaskPhase, removed, shared string) {
	for index := range phases {
		phase := &phases[index]
		phase.waitFor = replaceAwaitPhaseSignal(phase.waitFor, removed, shared)
		phase.resumeAfter = replaceAwaitPhaseSignal(phase.resumeAfter, removed, shared)
	}
}

func replaceAwaitPhaseSignal(signals []string, removed, shared string) []string {
	result := signals[:0]
	seen := false
	for _, signal := range signals {
		if signal == removed || signal == shared {
			if seen {
				continue
			}
			seen = true
			signal = shared
		}
		result = append(result, signal)
	}
	return result
}
