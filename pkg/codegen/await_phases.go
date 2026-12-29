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
	completion *awaitCompletionPrelude
}

type awaitCompletionPrelude struct {
	first                awaitCompletionSite
	following            []awaitCompletionSite
	after                ast.Stmt
	waitFrom             int
	waits                []string
	conditional          bool
	emitted              bool
	independentRejection bool
}

type awaitCompletionSite struct {
	expression ast.Expr
	when       *awaitWhenCompletion
}

type awaitWhenCompletion struct {
	branches   []awaitWhenCompletionBranch
	beforeElse bool
}

type awaitWhenCompletionBranch struct {
	beforeCondition bool
	beforeBody      bool
}

func (prefix *awaitPhasePrefix) completionSite(expression ast.Expr) *awaitCompletionSite {
	if prefix == nil || prefix.completion == nil {
		return nil
	}
	completion := prefix.completion
	if completion.first.expression == expression {
		return &completion.first
	}
	for index := range completion.following {
		if completion.following[index].expression == expression {
			return &completion.following[index]
		}
	}
	return nil
}

func (completion *awaitCompletionPrelude) add(site awaitCompletionSite) {
	if completion.first.expression == nil {
		completion.first = site
		return
	}
	completion.following = append(completion.following, site)
}

func (completion *awaitCompletionPrelude) merge(other *awaitCompletionPrelude) {
	completion.add(other.first)
	completion.following = append(completion.following, other.following...)
}

func (c *compiler) emitAwaitCompletionWait() {
	completion := c.awaitPhasePrefix.completion
	c.emitAwaitPhaseWait(completion.waits, completion.conditional)
	completion.emitted = true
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
			if function == nil || visited[function] || c.usesFunctionSelection(function) ||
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
	if function == nil || c.usesFunctionSelection(function) || hasVariadicParameter(function) ||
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
		if completion := sub.awaitPhasePrefix.completion; completion != nil && completion.after == statement {
			sub.emitAwaitCompletionWait()
		}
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
// Whole-task completion for tasks that cannot advance a peer is planned separately.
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
		if awaitPublishesPhase(awaitCutAt(cuts, index), effect.synchronizes, effect.diagnostic) {
			recordAwaitPhase(history, effect.accesses, index)
		}
	}
	c.awaitDiagnosticContinuations(phases, cuts, effects)
	return c.awaitWholeWriterCompletions(tasks, phases, cuts, effects)
}

func awaitPublishesPhase(cut awaitPhaseCut, synchronizes, diagnostic bool) bool {
	return cut.kind != awaitWholeTask || !synchronizes && !diagnostic
}

// A whole writer may need another task to complete a rendezvous. Overlapping
// tasks wait for the writer unless they can advance a peer or gate such a task.
func (c *compiler) awaitWholeWriterCompletions(tasks []awaitTask, phases []awaitTaskPhase, cuts []awaitPhaseCut, effects []awaitTaskEffects) []awaitTaskPhase {
	var localProgress [8]bool
	var progress []bool
	for writer, effect := range effects {
		if awaitCutAt(cuts, writer).kind != awaitWholeTask || !effect.synchronizes && !effect.diagnostic {
			continue
		}
		for observer := writer + 1; observer < len(effects); observer++ {
			if !awaitWritesOverlap(effect.accesses, effects[observer].accesses) {
				continue
			}
			if progress == nil {
				progress = awaitProgressPrerequisites(phases, effects, localProgress[:])
			}
			prefix, mayWait := c.awaitWriterObserver(tasks[observer], phases, effects, observer, progress[observer])
			if !mayWait {
				continue
			}
			if phases == nil {
				phases = make([]awaitTaskPhase, len(effects))
			}
			signal := c.awaitPhaseSignal(&phases[writer], awaitPhaseCut{})
			phase := &phases[observer]
			if prefix != nil {
				prefix.completion.waitFrom = len(phase.waitFor)
				prefix.cut.prefix = prefix
				phase.cut.prefix = prefix
			}
			phase.waitFor = append(phase.waitFor, signal)
		}
	}
	return phases
}

func (c *compiler) awaitWriterObserver(task awaitTask, phases []awaitTaskPhase, effects []awaitTaskEffects, index int, progress bool) (*awaitPhasePrefix, bool) {
	if progress {
		effect := &effects[index]
		if !effect.advancesPeer || effect.synchronizes || effect.diagnostic || awaitPhaseHasDependent(phases, index) {
			return nil, false
		}
	}
	if phases != nil {
		phase := &phases[index]
		if phase.cut.kind != awaitWholeTask || phase.memoryLock != 0 {
			return nil, !progress
		}
		if prefix := phase.cut.prefix; prefix != nil {
			return nil, !progress || prefix.completion != nil && prefix.completion.independentRejection
		}
	}
	prefix := c.awaitCompletionPreludeAt(task, effects, index, progress)
	return prefix, !progress || prefix != nil
}

// A downstream task might supply the signal that allows the writer to finish.
func awaitPhaseHasDependent(phases []awaitTaskPhase, index int) bool {
	if phases == nil || phases[index].signal == "" {
		return false
	}
	signal := phases[index].signal
	for _, phase := range phases {
		if slices.Contains(phase.waitFor, signal) || slices.Contains(phase.resumeAfter, signal) {
			return true
		}
	}
	return false
}

func (c *compiler) awaitCompletionPreludeAt(task awaitTask, effects []awaitTaskEffects, index int, rejection bool) *awaitPhasePrefix {
	var prefix *awaitPhasePrefix
	if task.body == "" {
		if rejection {
			prefix = c.planAwaitIndependentWhenRejection(task.source)
		} else {
			prefix = c.planAwaitCompletionPrelude(task.source)
		}
	} else if cut := effects[index].cut; cut != nil && cut.prefix != nil && cut.prefix.completion != nil {
		prefix = cut.prefix
	}
	if prefix == nil || rejection && !prefix.completion.independentRejection || !awaitCompletionBindingsStable(effects, index) {
		return nil
	}
	return prefix
}

func awaitCompletionBindingsStable(effects []awaitTaskEffects, index int) bool {
	for _, read := range effects[index].accesses {
		if read.region.object {
			continue
		}
		for peer, effect := range effects {
			if peer != index && awaitWritesOverlap(effect.accesses, []awaitAccess{read}) {
				return false
			}
		}
	}
	return true
}

// A failed check on independent values can cancel a writer which is waiting
// for a peer. Delay the shared-storage part of the reader, leaving the check
// in source order and keeping the reader's publication at task completion.
func (c *compiler) planAwaitCompletionPrelude(source ast.Expr) *awaitPhasePrefix {
	if completion, _ := c.planAwaitValueCompletion(source, nil, nil); completion != nil {
		return &awaitPhasePrefix{completion: completion}
	}
	call, ok := source.(*ast.CallExpr)
	if !ok {
		return nil
	}
	return c.planAwaitForwardedCompletion(call, false)
}

// A return that only forwards a call can preserve the innermost checked
// prefix. Each hop evaluates its own arguments in the ordinary parameter scope.
func (c *compiler) planAwaitForwardedCompletion(call *ast.CallExpr, independentRejection bool) *awaitPhasePrefix {
	var callStorage [8]*ast.CallExpr
	var functionStorage [8]*ast.FnDecl
	calls, functions := callStorage[:0], functionStorage[:0]
	scope := c
	var nested compiler
	for {
		fn := awaitLocalFunction(call, c.functions)
		if fn == nil || c.usesFunctionSelection(fn) || len(fn.Body.Stmts) == 0 ||
			slices.Contains(functions, fn) {
			return nil
		}
		calls, functions = append(calls, call), append(functions, fn)
		completion, next := scope.planAwaitFunctionCompletion(fn, functions, independentRejection)
		if completion == nil && next == nil || !independentRejection && !scope.awaitCompletionArguments(call, fn) {
			return nil
		}
		if completion != nil {
			if independentRejection && !c.awaitForwardedCompletionArguments(calls, functions) {
				return nil
			}
			forwarders := make(map[*ast.CallExpr]*ast.FnDecl, len(calls))
			for index, site := range calls {
				forwarders[site] = functions[index]
			}
			return &awaitPhasePrefix{forwarders: forwarders, completion: completion}
		}
		call = next
		if independentRejection {
			continue
		}
		if scope == c {
			nested = *c
			nested.vars = make(map[string]valType, len(fn.Params))
			nested.expressionBindings = nil
			scope = &nested
		}
		clear(scope.vars)
		registerCallableParams(scope, fn.Params)
	}
}

// Rejection planning uses the callee's private locals. Resolve forwarded
// argument scopes only once a terminal when has a safe completion plan.
func (c *compiler) awaitForwardedCompletionArguments(calls []*ast.CallExpr, functions []*ast.FnDecl) bool {
	if !c.awaitCompletionArguments(calls[0], functions[0]) {
		return false
	}
	if len(calls) == 1 {
		return true
	}
	scope := *c
	scope.vars = make(map[string]valType, len(functions[0].Params))
	scope.expressionBindings = nil
	for index := 1; index < len(calls); index++ {
		clear(scope.vars)
		registerCallableParams(&scope, functions[index-1].Params)
		if !scope.awaitCompletionArguments(calls[index], functions[index]) {
			return false
		}
	}
	return true
}

func (c *compiler) planAwaitFunctionCompletion(fn *ast.FnDecl, calls []*ast.FnDecl, independentRejection bool) (*awaitCompletionPrelude, *ast.CallExpr) {
	last := len(fn.Body.Stmts) - 1
	var returned *ast.ReturnStmt
	if independentRejection {
		returned, _ = fn.Body.Stmts[last].(*ast.ReturnStmt)
	} else {
		var sites awaitForwardingSites
		returned, _ = c.awaitForwardingReturn(fn, &sites, false)
		if sites.hasSuspensions() {
			return nil, nil
		}
	}
	if returned == nil {
		return nil, nil
	}
	if last == 0 {
		if next, ok := returned.Value.(*ast.CallExpr); ok {
			return nil, next
		}
	}
	if independentRejection {
		if _, isWhen := returned.Value.(*ast.WhenExpr); !isWhen {
			return nil, nil
		}
	}
	locals := awaitCompletionLocals(fn.Params)
	split, canFail := c.awaitPrivateCompletionStatements(fn.Body.Stmts[:last], locals, calls)
	if independentRejection {
		if split != last {
			return nil, nil
		}
		return c.planAwaitWhenRejection(returned.Value, locals, calls), nil
	}
	if canFail {
		return &awaitCompletionPrelude{after: fn.Body.Stmts[split-1]}, nil
	}
	if split != last {
		return nil, nil
	}
	completion, _ := c.planAwaitValueCompletion(returned.Value, locals, calls)
	return completion, nil
}

// Follow the same evaluation order as lowering. An independent later operand
// can supply the check only if the preceding operand has no unguarded reads.
func (c *compiler) planAwaitValueCompletion(expr ast.Expr, locals map[string]bool, calls []*ast.FnDecl) (completion *awaitCompletionPrelude, waited bool) {
	switch value := expr.(type) {
	case *ast.WhenExpr:
		return c.planAwaitWhenCompletion(value, locals, calls, false), false
	case *ast.BinaryExpr:
		return c.planAwaitBinaryCompletion(value, locals, calls)
	case *ast.UnaryExpr:
		if value.Op == "!" || value.Op == "+" || value.Op == "-" {
			return c.planAwaitValueCompletion(value.Value, locals, calls)
		}
	}
	return nil, false
}

func (c *compiler) planAwaitBinaryCompletion(expr *ast.BinaryExpr, locals map[string]bool, calls []*ast.FnDecl) (*awaitCompletionPrelude, bool) {
	switch expr.Op {
	case "is", "<-":
		return nil, false
	}
	always := expr.Op != "&&" && expr.Op != "||"
	privateLeft, leftError := c.awaitPrivateCompletionValue(expr.Left, locals, calls)
	var completion *awaitCompletionPrelude
	if !privateLeft {
		var waited bool
		completion, waited = c.planAwaitValueCompletion(expr.Left, locals, calls)
		if completion == nil || waited {
			return completion, waited
		}
	}
	if privateRight, _ := c.awaitPrivateCompletionValue(expr.Right, locals, calls); privateRight {
		return completion, false
	}
	if right, waited := c.planAwaitValueCompletion(expr.Right, locals, calls); right != nil {
		if completion == nil {
			return right, always && waited
		}
		completion.merge(right)
		return completion, always && waited
	}
	if completion == nil {
		if !leftError {
			return nil, false
		}
		return &awaitCompletionPrelude{first: awaitCompletionSite{expression: expr}}, always
	}
	completion.add(awaitCompletionSite{expression: expr})
	return completion, always
}

// Each branch waits only on a path that evaluates a potentially shared value.
// In the else chain, an unproven condition requires one wait for the remaining
// conditions and bodies on that path.
func (c *compiler) planAwaitWhenCompletion(expr *ast.WhenExpr, locals map[string]bool, calls []*ast.FnDecl, independentRejection bool) *awaitCompletionPrelude {
	plan := awaitWhenProgress{completion: awaitCompletionPrelude{independentRejection: independentRejection}}
	subjectWaited := false
	if expr.Subject != nil {
		subject := expr.Subject
		if !awaitPrivateScalar(subject.GetTypeTag()) || subject.IsNullable() || subject.IsListType() || hasWhenTypeBranch(expr) {
			return nil
		}
		var beforeSubject bool
		beforeSubject, subjectWaited = c.planAwaitWhenValue(subject, &plan, locals, calls)
		if beforeSubject {
			return nil
		}
	} else if c.hasChannelBranch(expr) {
		return nil
	}
	branches := make([]awaitWhenCompletionBranch, len(expr.Branches))
	beforeElse := false
	if !subjectWaited {
		beforeElse = c.planAwaitWhenBranches(expr, branches, &plan, locals, calls)
	}
	if !plan.canFail || !plan.needsWait {
		return nil
	}
	plan.completion.add(awaitCompletionSite{
		expression: expr,
		when:       &awaitWhenCompletion{branches: branches, beforeElse: beforeElse},
	})
	return &plan.completion
}

type awaitWhenProgress struct {
	completion awaitCompletionPrelude
	canFail    bool
	needsWait  bool
}

func (c *compiler) planAwaitWhenValue(expr ast.Expr, plan *awaitWhenProgress, locals map[string]bool, calls []*ast.FnDecl) (before, waited bool) {
	if plan.completion.independentRejection && c.awaitIndependentThrow(expr, locals) {
		plan.canFail = true
		return false, false
	}
	if private, fallible := c.awaitPrivateCompletionValue(expr, locals, calls); private {
		plan.canFail = plan.canFail || fallible
		return false, false
	}
	plan.needsWait = true
	if nested, waited := c.planAwaitValueCompletion(expr, locals, calls); nested != nil {
		plan.completion.merge(nested)
		plan.canFail = true
		return false, waited
	}
	return true, true
}

// A private rejection can cancel the writer immediately. A branch that only
// reads shared values can wait without blocking any other peer.
func (c *compiler) planAwaitIndependentWhenRejection(source ast.Expr) *awaitPhasePrefix {
	if completion := c.planAwaitWhenRejection(source, nil, nil); completion != nil {
		return &awaitPhasePrefix{completion: completion}
	}
	if call, ok := source.(*ast.CallExpr); ok {
		return c.planAwaitForwardedCompletion(call, true)
	}
	return nil
}

func (c *compiler) planAwaitWhenRejection(source ast.Expr, locals map[string]bool, calls []*ast.FnDecl) *awaitCompletionPrelude {
	branch, ok := source.(*ast.WhenExpr)
	if !ok || !c.awaitPureOrRejectingWhen(branch, locals, calls) {
		return nil
	}
	return c.planAwaitWhenCompletion(branch, locals, calls, true)
}

func (c *compiler) awaitPureOrRejectingWhen(branch *ast.WhenExpr, locals map[string]bool, calls []*ast.FnDecl) bool {
	if branch.Subject != nil {
		if private, _ := c.awaitPrivateCompletionValue(branch.Subject, locals, calls); !private {
			return false
		}
	}
	for _, arm := range branch.Branches {
		private, _ := c.awaitPrivateCompletionValue(arm.Condition, locals, calls)
		if !private || expressionMayHaveEffects(arm.Body) && !c.awaitIndependentThrow(arm.Body, locals) {
			return false
		}
	}
	return branch.Else == nil || !expressionMayHaveEffects(branch.Else) || c.awaitIndependentThrow(branch.Else, locals)
}

func (c *compiler) awaitIndependentThrow(expr ast.Expr, locals map[string]bool) bool {
	var thrown ast.Expr
	switch value := expr.(type) {
	case *ast.UnaryExpr:
		if value.Op == "throw" {
			thrown = value.Value
		}
	case *ast.LambdaExpr:
		if len(value.Body.Stmts) == 1 {
			if statement, ok := value.Body.Stmts[0].(*ast.ThrowStmt); ok {
				thrown = statement.Error
			}
		}
	}
	if constructor, ok := thrown.(*ast.CallExpr); ok && constructor.ErrorConstructor != nil {
		private, _ := c.awaitPrivateCompletionOperands(constructor.Args, locals, nil)
		return private
	}
	member, ok := thrown.(*ast.MemberExpr)
	if !ok || member.SafeCall {
		return false
	}
	root, ok := member.Object.(*ast.Ident)
	if !ok || root.Name != "error" {
		return false
	}
	if locals != nil {
		_, locallyBound := locals[root.Name]
		return !locallyBound
	}
	return c.vars[root.Name].name == ""
}

func (c *compiler) planAwaitWhenBranches(expr *ast.WhenExpr, branches []awaitWhenCompletionBranch, plan *awaitWhenProgress, locals map[string]bool, calls []*ast.FnDecl) bool {
	for index, branch := range expr.Branches {
		before, waited := c.planAwaitWhenValue(branch.Condition, plan, locals, calls)
		branches[index].beforeCondition = before
		if waited {
			return false
		}
		branches[index].beforeBody, _ = c.planAwaitWhenValue(branch.Body, plan, locals, calls)
	}
	if expr.Else == nil {
		return false
	}
	beforeElse, _ := c.planAwaitWhenValue(expr.Else, plan, locals, calls)
	return beforeElse
}

func (c *compiler) awaitCompletionArguments(call *ast.CallExpr, fn *ast.FnDecl) bool {
	var names [8]string
	if len(call.Args) <= len(names) && c.directAwaitArguments(call, fn, names[:len(call.Args)]) {
		return true
	}
	if hasVariadicParameter(fn) {
		return false
	}
	position := 0
	provided := make(map[*ast.ParamDecl]bool, len(call.Args))
	for _, arg := range call.Args {
		param := awaitParameter(fn.Params, arg.Name, &position)
		if param == nil || provided[param] {
			return false
		}
		provided[param] = true
		switch value := arg.Value.(type) {
		case *ast.Literal:
		case *ast.Ident:
			local, known := c.vars[value.Name]
			_, substituted := c.expressionBindings[value]
			if !known || substituted || value.NarrowedTag || c.localGoTypeForValType(local) != compiledFunctionGoType(param.Type, c.models) {
				return false
			}
		default:
			if private, _ := c.awaitPrivateCompletionValue(arg.Value, nil, nil); !private {
				return false
			}
		}
	}
	for _, param := range fn.Params {
		// Semantic analysis permits only compile-time constants here.
		if !provided[param] && param.Default == nil {
			return false
		}
	}
	return true
}

func awaitPrivateScalar(tag string) bool {
	switch tag {
	case "Int", "Duration", "Float", "Decimal", "Boolean", "String", "DateTime", "UUID":
		return true
	}
	return false
}

func awaitCompletionLocals(params []*ast.ParamDecl) map[string]bool {
	locals := make(map[string]bool, len(params))
	for _, param := range params {
		locals[param.Name] = !param.Type.Nullable && !param.Type.IsList && awaitPrivateScalar(param.Type.Name)
	}
	return locals
}

func (c *compiler) awaitPrivateCompletionStatements(statements []ast.Stmt, locals map[string]bool, calls []*ast.FnDecl) (split int, canFail bool) {
	for _, statement := range statements {
		value, ok := statement.(*ast.ValStmt)
		if !ok || value.Mutable || len(value.Names) != 0 || value.Type != nil && value.Type.Nullable {
			break
		}
		valid, fallible := c.awaitPrivateCompletionValue(value.Value, locals, calls)
		if !valid {
			break
		}
		locals[value.Name] = true
		canFail = canFail || fallible
		split++
	}
	return split, canFail
}

func (c *compiler) awaitPrivateCompletionValue(expr ast.Expr, locals map[string]bool, calls []*ast.FnDecl) (safe, fallible bool) {
	if expr == nil || expr.IsNullable() || expr.IsListType() || !awaitPrivateScalar(expr.GetTypeTag()) {
		return false, false
	}
	switch value := expr.(type) {
	case *ast.Ident:
		if locals != nil {
			return locals[value.Name] && !value.NarrowedTag, false
		}
		local, found := c.vars[value.Name]
		return found && !local.nullable && !local.isList && !value.NarrowedTag, false
	case *ast.Literal:
		return true, false
	case *ast.UnaryExpr:
		if value.Op == "+" || value.Op == "-" || value.Op == "!" {
			safe, fallible := c.awaitPrivateCompletionValue(value.Value, locals, calls)
			return safe, fallible || fieldExpressionMayFail(value)
		}
	case *ast.BinaryExpr:
		return c.awaitPrivateCompletionBinary(value, locals, calls)
	case *ast.MemberExpr:
		if !value.SafeCall && fieldExpressionMayFail(value) {
			safe, _ := c.awaitPrivateCompletionValue(value.Object, locals, calls)
			return safe, true
		}
	case *ast.CallExpr:
		return c.awaitPrivateCompletionCall(value, locals, calls)
	}
	return false, false
}

func (c *compiler) awaitPrivateCompletionBinary(expr *ast.BinaryExpr, locals map[string]bool, calls []*ast.FnDecl) (safe, fallible bool) {
	if expr.Op == "<-" || expr.Left == nil {
		return false, false
	}
	left, leftError := c.awaitPrivateCompletionValue(expr.Left, locals, calls)
	right, rightError := c.awaitPrivateCompletionValue(expr.Right, locals, calls)
	return left && right, leftError || rightError || fieldExpressionMayFail(expr)
}

func (c *compiler) awaitPrivateCompletionCall(call *ast.CallExpr, locals map[string]bool, calls []*ast.FnDecl) (safe, fallible bool) {
	if member, ok := call.Func.(*ast.MemberExpr); ok && !member.SafeCall && fieldExpressionMayFail(call) {
		receiver, _ := c.awaitPrivateCompletionValue(member.Object, locals, calls)
		operands, _ := c.awaitPrivateCompletionOperands(call.Args, locals, calls)
		return receiver && operands, true
	}
	fn := awaitLocalFunction(call, c.functions)
	if fn == nil || c.usesFunctionSelection(fn) || len(call.Args) != len(fn.Params) || hasVariadicParameter(fn) || slices.Contains(calls, fn) {
		return false, false
	}
	body := fn.Body.Stmts
	operands, argumentError := c.awaitPrivateCompletionOperands(call.Args, locals, calls)
	if len(body) == 0 || !operands {
		return false, false
	}
	returned, ok := body[len(body)-1].(*ast.ReturnStmt)
	if !ok {
		return false, false
	}
	callee := awaitCompletionLocals(fn.Params)
	calls = append(calls, fn)
	split, canFail := c.awaitPrivateCompletionStatements(body[:len(body)-1], callee, calls)
	if split != len(body)-1 {
		return false, false
	}
	safe, fallible = c.awaitPrivateCompletionValue(returned.Value, callee, calls)
	return safe, argumentError || canFail || fallible
}

func (c *compiler) awaitPrivateCompletionOperands(args []*ast.NamedArg, locals map[string]bool, calls []*ast.FnDecl) (safe, fallible bool) {
	for _, argument := range args {
		valid, argumentError := c.awaitPrivateCompletionValue(argument.Value, locals, calls)
		if !valid {
			return false, false
		}
		fallible = fallible || argumentError
	}
	return true, fallible
}

// Synchronization, diagnostics, explicit rejection and detached work can
// advance a peer. Keep their prerequisites runnable, including after I/O.
func awaitProgressPrerequisites(phases []awaitTaskPhase, effects []awaitTaskEffects, storage []bool) []bool {
	progress := slices.Grow(storage[:0], len(effects))[:len(effects)]
	var localPending [8]int
	pending := localPending[:0]
	bySignal := make(map[string]int)
	for index, effect := range effects {
		progress[index] = effect.synchronizes || effect.diagnostic || effect.advancesPeer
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
		c.b.WriteString(c.indent)
		c.b.WriteByte('\t')
		c.b.WriteString(name)
		c.b.WriteByte('.')
		c.b.WriteString(wait)
		c.b.WriteString("()\n")
	}
}

func (c *compiler) emitAwaitSplitBody(body string, phase awaitTaskPhase, cut awaitPhaseCut) {
	if cut.kind == awaitDiagnosticBoundary || cut.kind == awaitResumableBoundary {
		c.emitAwaitSuspendingBody(body, phase, cut.suspensions)
		return
	}
	before, after := awaitPhaseBodyParts(body, cut.beforeIO)
	c.b.WriteString(before)
	c.releaseAwaitMemory(phase)
	if phase.signal != "" {
		c.write("\t%s.Publish()", phase.signal)
	}
	c.b.WriteString(after)
}

func awaitPhaseBodyParts(body string, end int) (string, string) {
	requireAwaitPhaseBoundary(end > 0 && end <= len(body)+1)
	return body[:end-1], body[end-1:]
}

func requireAwaitPhaseBoundary(emitted bool) {
	if !emitted {
		panic(&InternalCompilerError{Detail: "await memory phase completion was not emitted"})
	}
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
