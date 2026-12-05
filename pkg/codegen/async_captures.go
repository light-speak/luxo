package codegen

import (
	"slices"
	"strconv"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// Capture discovery follows lexical scopes, including closures nested in a task.
type asyncCaptures struct {
	outer           map[string]valType
	shadow          map[string]int
	found           map[string]bool
	writes          map[string]bool
	trackWrites     bool
	effectsDisabled bool
	snapshotDepth   int
	objects         *awaitObjectCaptures
}

func capturedAsyncNames(body *ast.Block, outer map[string]valType) []string {
	if body == nil || len(body.Stmts) == 0 || len(outer) == 0 {
		return nil
	}
	walker := asyncCaptures{outer: outer, shadow: make(map[string]int), found: make(map[string]bool)}
	walker.block(body)
	names := make([]string, 0, len(walker.found))
	for name := range walker.found {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (w *asyncCaptures) block(block *ast.Block, bindings ...string) {
	if block == nil {
		return
	}
	locals := append([]string(nil), bindings...)
	for _, name := range bindings {
		w.shadow[name]++
	}
	for _, statement := range block.Stmts {
		w.statement(statement)
		if binding, ok := statement.(*ast.ValStmt); ok {
			names := binding.Names
			if len(names) == 0 {
				names = []string{binding.Name}
			}
			for _, name := range names {
				w.shadow[name]++
				locals = append(locals, name)
			}
		}
	}
	for _, name := range locals {
		w.shadow[name]--
	}
}

func (w *asyncCaptures) statement(statement ast.Stmt) {
	switch value := statement.(type) {
	case *ast.ValStmt:
		w.expression(value.Value)
	case *ast.AssignStmt:
		if w.trackWrites && !w.effectsDisabled && w.snapshotDepth == 0 {
			w.assignment(value.Target)
		}
		w.expression(value.Target)
		w.expression(value.Value)
	case *ast.ExprStmt:
		w.expression(value.Expr)
	case *ast.ReturnStmt:
		w.expression(value.Value)
	case *ast.ThrowStmt:
		w.noteAwaitProgress()
		w.expression(value.Error)
	case *ast.EmitStmt:
		w.noteSynchronization()
		w.arguments(value.Args)
	case *ast.IfStmt:
		w.expression(value.Condition)
		disabled := w.suppressEffectsIf(value.Condition, token.False)
		w.block(value.Then)
		w.effectsDisabled = disabled
	case *ast.ForStmt:
		w.loop(value)
	}
}

func (w *asyncCaptures) assignment(target ast.Expr) {
	if w.tracksObjectEffects() {
		switch value := target.(type) {
		case *ast.MemberExpr:
			w.objects.member(value, w.shadow, true)
		case *ast.Ident:
			w.objects.recordRebind(value, w.shadow)
			w.objects.narrowed(value, w.shadow, true)
		}
	}
	for {
		switch value := target.(type) {
		case *ast.MemberExpr:
			target = value.Object
			continue
		case *ast.Ident:
			if _, captured := w.outer[value.Name]; captured && w.shadow[value.Name] == 0 {
				if w.writes == nil {
					w.writes = make(map[string]bool)
				}
				w.writes[value.Name] = true
			}
		}
		return
	}
}

func (w *asyncCaptures) arguments(arguments []*ast.NamedArg) {
	for _, argument := range arguments {
		w.expression(argument.Value)
	}
}

func (w *asyncCaptures) loop(loop *ast.ForStmt) {
	if loop.Collection != nil && loop.Collection.GetTypeTag() == "Channel" {
		w.noteSynchronization()
	}
	w.expression(loop.Collection)
	w.block(loop.Body, loop.VarName)
}

func (w *asyncCaptures) scoped(expression ast.Expr) bool {
	switch value := expression.(type) {
	case *ast.LambdaExpr:
		w.block(value.Body, value.Params...)
	case *ast.ForStmt:
		w.loop(value)
	case *ast.AsyncExpr:
		// Capturing the snapshot is synchronous; operations in the detached
		// goroutine cannot prevent this task from reaching completion.
		w.noteAwaitProgress()
		w.snapshotDepth++
		w.block(value.Body)
		w.snapshotDepth--
	case *ast.AwaitExpr:
		w.block(value.Body)
	case *ast.TransactionExpr:
		w.noteSynchronization()
		w.block(value.Body)
	default:
		return false
	}
	return true
}

func (w *asyncCaptures) expression(expression ast.Expr) {
	if w.scoped(expression) {
		return
	}
	switch value := expression.(type) {
	case *ast.Ident:
		w.identifier(value)
	case *ast.MemberExpr:
		if w.tracksObjectEffects() && w.snapshotDepth == 0 {
			if builtin.IsDebugProperty(value) {
				w.objects.diagnostic = true
				w.objects.readDiagnostic(value.Object, w.shadow)
			} else {
				w.objects.member(value, w.shadow, false)
			}
		}
		w.expression(value.Object)
	case *ast.CallExpr:
		w.call(value)
	case *ast.BinaryExpr:
		w.binary(value)
	case *ast.UnaryExpr:
		switch value.Op {
		case "<-":
			w.noteSynchronization()
		case "?", "throw":
			w.noteAwaitProgress()
		}
		w.expression(value.Value)
	case *ast.ElvisExpr:
		if w.tracksObjectEffects() && w.snapshotDepth == 0 && !value.IsNullable() {
			w.objects.readNullable(value.Left)
		}
		w.expression(value.Left)
		w.expression(value.Right)
	case *ast.BangElvisExpr:
		w.noteAwaitProgress()
		w.expression(value.Left)
		w.expression(value.Right)
	case *ast.WhenExpr:
		w.when(value)
	case *ast.ListExpr:
		for _, item := range value.Items {
			w.expression(item)
		}
	case *ast.ObjectExpr:
		w.arguments(value.Fields)
	case *ast.TemplateString:
		for _, part := range value.Parts {
			w.expression(part)
		}
	case *ast.RangeExpr:
		w.expression(value.Start)
		w.expression(value.End)
	case *ast.YieldExpr:
		w.expression(value.Value)
	}
}

func (w *asyncCaptures) when(value *ast.WhenExpr) {
	w.expression(value.Subject)
	disabled := w.effectsDisabled
	nonblockingSelect := value.Subject == nil && value.Else != nil
	for _, branch := range value.Branches {
		condition := branch.Condition
		w.compareValues(value.Subject, condition)
		if nonblockingSelect {
			// A select with a default can wait only in its operands or branch bodies.
			if receive, ok := condition.(*ast.UnaryExpr); ok && receive.Op == "<-" {
				condition = receive.Value
			}
		}
		w.expression(condition)
		previous := w.effectsDisabled
		match, known := constantWhenMatch(value.Subject, branch.Condition)
		if branch.IsType != "" && isStaticWhenNullSubject(value.Subject) {
			match, known = false, true
		}
		w.effectsDisabled = previous || known && !match
		w.expression(branch.Body)
		w.effectsDisabled = previous || known && match
	}
	w.expression(value.Else)
	w.effectsDisabled = disabled
}

// Constant branches still need their lexical references for Go lowering.
// Only the effects of arms that cannot execute are excluded.
func constantWhenMatch(subject, condition ast.Expr) (match, known bool) {
	pattern, ok := condition.(*ast.Literal)
	if !ok {
		return false, false
	}
	if subject == nil {
		return pattern.Kind == token.True, pattern.Kind == token.True || pattern.Kind == token.False
	}
	literal, ok := subject.(*ast.Literal)
	if !ok {
		return pattern.Kind == token.Null, isNullAwait(subject)
	}
	if literal.Kind == token.Null {
		return pattern.Kind == token.Null, true
	}
	if literal.Kind == token.True || literal.Kind == token.False {
		return literal.Kind == pattern.Kind, pattern.Kind == token.True || pattern.Kind == token.False
	}
	if literal.Kind != pattern.Kind {
		return false, false
	}
	switch literal.Kind {
	case token.Int:
		return decimalIntegerLiteral(literal.Value) == decimalIntegerLiteral(pattern.Value), true
	case token.String:
		return literal.Value == pattern.Value, true
	case token.Float:
		// Go lowers Float literals to float64 before comparing them.
		left, leftErr := strconv.ParseFloat(literal.Value, 64)
		right, rightErr := strconv.ParseFloat(pattern.Value, 64)
		return left == right, leftErr == nil && rightErr == nil
	case token.Duration:
		left, leftErr := globalDuration(literal.Value)
		right, rightErr := globalDuration(pattern.Value)
		return left == right, leftErr == nil && rightErr == nil
	default:
		return false, false
	}
}

func (w *asyncCaptures) noteSynchronization() {
	if w.tracksObjectEffects() && w.snapshotDepth == 0 {
		w.objects.synchronizes = true
	}
}

// Explicit rejection can cancel a waiting peer. Detached work can also
// unblock a peer after the launching task returns.
func (w *asyncCaptures) noteAwaitProgress() {
	if w.tracksObjectEffects() && w.snapshotDepth == 0 {
		w.objects.advancesPeer = true
	}
}

func (w *asyncCaptures) binary(value *ast.BinaryExpr) {
	if value.Op == "<-" {
		w.noteSynchronization()
		if w.tracksObjectEffects() && w.snapshotDepth == 0 {
			w.objects.sendsOnChannel = true
		}
	}
	if value.Op == "==" || value.Op == "!=" {
		w.compareValues(value.Left, value.Right)
	}
	w.expression(value.Left)
	disabled := w.effectsDisabled
	switch value.Op {
	case "&&":
		w.suppressEffectsIf(value.Left, token.False)
	case "||":
		w.suppressEffectsIf(value.Left, token.True)
	}
	w.expression(value.Right)
	w.effectsDisabled = disabled
}

// Keep lexical Go references in dead code while discarding its storage effects.
func (w *asyncCaptures) suppressEffectsIf(condition ast.Expr, skip token.Type) bool {
	disabled := w.effectsDisabled
	if literal, ok := condition.(*ast.Literal); ok && literal.Kind == skip {
		w.effectsDisabled = true
	}
	return disabled
}

func (w *asyncCaptures) tracksObjectEffects() bool {
	return w.objects != nil && !w.effectsDisabled
}

func (w *asyncCaptures) identifier(value *ast.Ident) {
	if _, exists := w.outer[value.Name]; exists && w.shadow[value.Name] == 0 {
		w.found[value.Name] = true
	}
	if w.tracksObjectEffects() {
		if w.snapshotDepth != 0 {
			w.objects.readArgument(value, w.shadow)
		}
		w.objects.narrowed(value, w.shadow, false)
	}
}

func (w *asyncCaptures) compareValues(left, right ast.Expr) {
	if w.tracksObjectEffects() && w.snapshotDepth == 0 && left != nil && right != nil && left.GetTypeTag() == right.GetTypeTag() {
		w.objects.readNullable(left)
		w.objects.readNullable(right)
		if !left.IsListType() && !right.IsListType() && w.objects.isSealed(left.GetTypeTag()) {
			w.objects.readGraph(left.GetTypeTag(), true)
		}
	}
}

func (w *asyncCaptures) call(value *ast.CallExpr) {
	if w.tracksObjectEffects() && w.snapshotDepth == 0 {
		w.readCallArguments(value)
	}
	w.expression(value.Func)
	if name, ok := value.Func.(*ast.Ident); ok && name.Name == "transaction" {
		w.arguments(value.Args)
	} else {
		w.callArguments(value.Args)
	}
}

func (w *asyncCaptures) readCallArguments(call *ast.CallExpr) {
	if w.objects.observeCall(call, w.shadow) {
		// The argument expressions are still visited normally. A generated
		// callable reads shared storage only where its body accesses it.
		return
	}
	if w.objects.query.enabled {
		if receiver := awaitInstanceSaveReceiver(call, w.objects.types.models); receiver != nil {
			name := receiver.GetTypeTag()
			w.objects.recordRoot(name, w.objects.pointerRoot(receiver, name, w.shadow), true)
		}
		if alias, write := w.objects.types.awaitQueryAliasAccess(call); alias != nil {
			name := alias.GetTypeTag()
			w.objects.recordRoot(name, w.objects.pointerRoot(alias, name, w.shadow), write)
		}
		if w.objects.preparesQueryBuilder(call) {
			// Builder construction evaluates its operands here, but it
			// does not execute the database call.
			return
		}
	}
	// Calls to declared functions have already been resolved above. Builtin
	// now and value constructors cannot coordinate with another task.
	name, named := call.Func.(*ast.Ident)
	if named && name.Name == "now" && w.shadow[name.Name] == 0 && w.outer[name.Name].name == "" {
		return
	}
	member, method := call.Func.(*ast.MemberExpr)
	if call.ConstructorType == nil && call.ErrorConstructor == nil && (!named || name.Name != "Channel") &&
		(!method || !awaitLocalBuiltinMethod(member)) {
		w.noteSynchronization()
	}
	if method {
		w.objects.readArgument(member.Object, w.shadow)
	}
	for _, argument := range call.Args {
		w.objects.readArgument(argument.Value, w.shadow)
	}
}

// Generated collection loops execute their lambdas here, so the surrounding
// capture walk, rather than the method name, classifies their operations.
func awaitLocalBuiltinMethod(member *ast.MemberExpr) bool {
	if member.Object.IsListType() {
		return builtin.CollectionMethod(member.Field) != builtin.NotCollectionMethod
	}
	if member.Object.GetTypeTag() == "String" {
		_, known := builtin.StringMethod(member.Field)
		return known || member.Field == "size" || member.Field == "length"
	}
	return false
}

// Only a callable lambda introduces implicit it; a when branch block does not.
func (w *asyncCaptures) callArguments(arguments []*ast.NamedArg) {
	for _, argument := range arguments {
		if lambda, ok := argument.Value.(*ast.LambdaExpr); ok && len(lambda.Params) == 0 {
			w.block(lambda.Body, "it")
		} else {
			w.expression(argument.Value)
		}
	}
}
