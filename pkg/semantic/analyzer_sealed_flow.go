package semantic

import (
	"slices"

	"github.com/light-speak/luxo/internal/arith"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// Assignment drops facts for this binding within the current control-flow path.
// A nil fact at a boundary hides an inherited proof until the paths merge.
func (a *Analyzer) invalidateSealedProof(scope *Scope, name string) {
	if scope.LookupNarrowed(name) == nil {
		return
	}
	for current := scope; current != nil; current = current.parent {
		delete(current.narrowed, name)
		if current.LookupLocal(name) != nil {
			return
		}
		if current == a.sealedProofBoundary {
			if current.parent.LookupNarrowed(name) != nil {
				current.Narrow(name, nil)
			}
			return
		}
	}
}

func (s *Scope) hasSealedProof() bool {
	return s.eachSealedProof(func(string) bool { return true })
}

func (a *Analyzer) tracksSealedProofs() bool {
	return a.valueTypes != nil && a.valueTypes.sealed
}

// Simple reads cannot rebind a local while evaluating an operand or a branch.
func sealedProofReadsOnly(expr ast.Expr) bool {
	for {
		switch value := expr.(type) {
		case nil, *ast.Ident, *ast.Literal:
			return true
		case *ast.MemberExpr:
			expr = value.Object
		default:
			return false
		}
	}
}

func (s *Scope) eachSealedProof(visit func(string) bool) bool {
	for scope := s; scope != nil; scope = scope.parent {
		for name, proof := range scope.narrowed {
			if proof == nil || proof.Kind != TypeSealed {
				continue
			}
			first := s
			for first != scope {
				_, narrowed := first.narrowed[name]
				if narrowed || first.LookupLocal(name) != nil {
					break
				}
				first = first.parent
			}
			if first == scope && visit(name) {
				return true
			}
		}
	}
	return false
}

func (a *Analyzer) mergeSealedProofWrites(scope *Scope, writes func(string) bool) {
	scope.eachSealedProof(func(name string) bool {
		if writes(name) {
			a.invalidateSealedProof(scope, name)
		}
		return false
	})
}

func (a *Analyzer) maskLoopSealedProofs(loop *ast.ForStmt, scope *Scope, result bool) {
	if !a.tracksSealedProofs() || loop.VarName != "" && !a.sealedCollectionMayRepeat(loop.Collection) {
		return
	}
	scope.eachSealedProof(func(name string) bool {
		if sealedProofIteration(loop, name, result, sealedPlainBlock).writes&(sealedNext|sealedContinue) != 0 {
			scope.Narrow(name, nil)
		}
		return false
	})
}

func (a *Analyzer) sealedCollectionMayRepeat(collection ast.Expr) bool {
	switch values := collection.(type) {
	case *ast.ListExpr:
		return len(values.Items) > 1
	case *ast.RangeExpr:
		start, startKnown := a.integerConstantValue(values.Start)
		end, endKnown := a.integerConstantValue(values.End)
		return !startKnown || !endKnown || end.value > start.value
	default:
		return true
	}
}

func sealedCollectionEmpty(collection ast.Expr) bool {
	switch values := collection.(type) {
	case *ast.ListExpr:
		return len(values.Items) == 0
	case *ast.RangeExpr:
		start, startKnown := sealedRangeBound(values.Start)
		end, endKnown := sealedRangeBound(values.End)
		return startKnown && endKnown && start.value > end.value
	default:
		return false
	}
}

// Repeated-execution checks may reach a nested range before type checking
// records its constant bounds. Fold integer literals with the same arithmetic.
func sealedRangeBound(expr ast.Expr) (integerConstant, bool) {
	if value, ok := literalIntegerConstant(expr); ok {
		return value, value.kind == "Int"
	}
	switch value := expr.(type) {
	case *ast.BinaryExpr:
		left, leftKnown := sealedRangeBound(value.Left)
		right, rightKnown := sealedRangeBound(value.Right)
		if leftKnown && rightKnown {
			result, err, known := foldIntegerBinary(value.Op, left, right)
			return result, known && err == nil
		}
	case *ast.UnaryExpr:
		if value.Op == "-" {
			if operand, known := sealedRangeBound(value.Value); known {
				result, err := arith.Neg(operand.value)
				return integerConstant{result, operand.kind}, err == nil
			}
		}
	}
	return integerConstant{}, false
}

type sealedExit uint8

const (
	sealedNext sealedExit = 1 << iota
	sealedBreak
	sealedContinue
	sealedReturn
	sealedYield
	sealedMatch // An any callback returned true, completing that collection call.
)

// Each bit denotes a reachable exit, or an exit reachable after a write to
// the outer binding being tracked. Unchanged paths preserve the entry proof.
type sealedFlow struct {
	exits, writes sealedExit
}

func (f sealedFlow) then(next sealedFlow) sealedFlow {
	if f.exits&sealedNext == 0 {
		return f
	}
	writes := next.writes
	if f.writes&sealedNext != 0 {
		writes |= next.exits
	}
	return sealedFlow{f.exits&^sealedNext | next.exits, f.writes&^sealedNext | writes}
}

func (f sealedFlow) either(other sealedFlow) sealedFlow {
	return sealedFlow{f.exits | other.exits, f.writes | other.writes}
}

func (f sealedFlow) returnToCaller(exits sealedExit) sealedFlow {
	if f.exits&exits != 0 {
		f.exits = f.exits&^exits | sealedNext
	}
	if f.writes&exits != 0 {
		f.writes = f.writes&^exits | sealedNext
	}
	return f
}

type sealedBlockMode uint8

const (
	sealedPlainBlock sealedBlockMode = iota
	sealedCollectingBlock
	sealedMatchingCallback
	sealedMatchingNestedBlock
)

func (m sealedBlockMode) nested() sealedBlockMode {
	if m == sealedMatchingCallback || m == sealedMatchingNestedBlock {
		return sealedMatchingNestedBlock
	}
	return sealedPlainBlock
}

func sealedProofBlock(block *ast.Block, name string, mode sealedBlockMode) sealedFlow {
	flow := sealedFlow{exits: sealedNext}
	if block == nil {
		return flow
	}
	for i, s := range block.Stmts {
		if flow.exits&sealedNext == 0 {
			break
		}
		flow = flow.then(sealedProofStmt(s, name, mode, i == len(block.Stmts)-1))
		if declaration, ok := s.(*ast.ValStmt); ok && (declaration.Name == name || slices.Contains(declaration.Names, name)) {
			name = ""
		}
	}
	return flow
}

func sealedProofStmt(stmt ast.Stmt, name string, mode sealedBlockMode, last bool) sealedFlow {
	next := sealedFlow{exits: sealedNext}
	switch s := stmt.(type) {
	case *ast.ValStmt:
		return sealedProofExpr(s.Value, name)
	case *ast.AssignStmt:
		if ident, ok := s.Target.(*ast.Ident); ok && ident.Name == name {
			next.writes = sealedNext
		}
		return sealedProofExpr(s.Target, name).then(sealedProofExpr(s.Value, name)).then(next)
	case *ast.ReturnStmt:
		exit := sealedReturn
		if last && mode == sealedCollectingBlock {
			// A trailing return in a collecting loop appends one element.
			exit = sealedNext
		} else if mode.nested() == sealedMatchingNestedBlock && sealedIsTrue(s.Value) {
			exit = sealedMatch
		}
		return sealedProofExpr(s.Value, name).then(sealedFlow{exits: exit})
	case *ast.ThrowStmt:
		return sealedProofExpr(s.Error, name).then(sealedFlow{})
	case *ast.ExprStmt:
		if last && mode == sealedMatchingCallback && sealedIsTrue(s.Expr) {
			return sealedFlow{exits: sealedMatch}
		}
		return sealedProofExpr(s.Expr, name)
	case *ast.IfStmt:
		then := sealedProofBlock(s.Then, name, mode.nested())
		if literal, ok := s.Condition.(*ast.Literal); ok {
			if literal.Kind == token.True {
				return then
			}
			if literal.Kind == token.False {
				return next
			}
		}
		return sealedProofExpr(s.Condition, name).then(then.either(next))
	case *ast.ForStmt:
		return sealedProofLoop(s, name, false, mode.nested())
	case *ast.EmitStmt:
		return sealedProofArguments(s.Args, name, next)
	case *ast.BreakStmt:
		return sealedFlow{exits: sealedBreak}
	case *ast.ContinueStmt:
		return sealedFlow{exits: sealedContinue}
	default:
		return next
	}
}

func sealedIsTrue(expr ast.Expr) bool {
	literal, ok := expr.(*ast.Literal)
	return ok && literal.Kind == token.True
}

// A loop condition is reevaluated. A range or collection expression is not,
// and the iteration binding is introduced only after that expression.
func sealedProofIteration(loop *ast.ForStmt, name string, result bool, mode sealedBlockMode) sealedFlow {
	if loop.VarName != "" && sealedCollectionEmpty(loop.Collection) {
		return sealedFlow{}
	}
	if loop.VarName != "" && loop.VarName == name {
		name = ""
	}
	if result {
		mode = sealedCollectingBlock
		ast.WalkYields(loop.Body, func(*ast.YieldExpr) { mode = sealedPlainBlock })
	}
	if loop.VarName == "" {
		if literal, ok := loop.Collection.(*ast.Literal); ok && literal.Kind == token.False {
			return sealedFlow{}
		}
		return sealedProofExpr(loop.Collection, name).then(sealedProofBlock(loop.Body, name, mode))
	}
	return sealedProofBlock(loop.Body, name, mode)
}

func sealedProofLoop(loop *ast.ForStmt, name string, result bool, mode sealedBlockMode) sealedFlow {
	iteration := sealedProofIteration(loop, name, result, mode)
	exits := sealedBreak | sealedYield
	after := iteration.returnToCaller(exits)
	after.exits &^= sealedContinue
	after.writes &^= sealedContinue
	if iteration.exits&exits == 0 {
		after.exits &^= sealedNext
		after.writes &^= sealedNext
	}
	condition, _ := loop.Collection.(*ast.Literal)
	if loop.Collection != nil && (loop.VarName != "" || condition == nil || condition.Kind != token.True) {
		after.exits |= sealedNext
		if loop.VarName == "" {
			after.writes |= sealedProofExpr(loop.Collection, name).writes & sealedNext
		}
	}
	if iteration.writes&(sealedNext|sealedContinue) != 0 {
		after.writes |= after.exits
	}
	if result {
		after = after.returnToCaller(sealedReturn)
	}
	if loop.VarName != "" {
		return sealedProofExpr(loop.Collection, name).then(after)
	}
	return after
}

func sealedProofWhen(expr *ast.WhenExpr, name string) sealedFlow {
	pending := sealedProofExpr(expr.Subject, name)
	var selected sealedFlow
	if isChannelSelect(expr) {
		for _, branch := range expr.Branches {
			pending = pending.then(sealedProofExpr(branch.Condition, name))
			selected = selected.either(sealedProofBranch(branch.Body, name, true))
		}
		return pending.then(selected.either(sealedProofBranch(expr.Else, name, false)))
	}
	for _, branch := range expr.Branches {
		pending = pending.then(sealedProofExpr(branch.Condition, name))
		if literal, ok := branch.Condition.(*ast.Literal); ok && expr.Subject == nil && literal.Kind == token.False {
			continue
		}
		selected = selected.either(pending.then(sealedProofBranch(branch.Body, name, false)))
		if literal, ok := branch.Condition.(*ast.Literal); ok && expr.Subject == nil && literal.Kind == token.True {
			return selected
		}
	}
	return selected.either(pending.then(sealedProofBranch(expr.Else, name, false)))
}

func sealedProofBranch(expr ast.Expr, name string, bindsElement bool) sealedFlow {
	if block, ok := expr.(*ast.LambdaExpr); ok {
		if bindsElement && slices.Contains(block.Params, name) {
			name = ""
		}
		return sealedProofBlock(block.Body, name, sealedPlainBlock).returnToCaller(sealedReturn)
	}
	return sealedProofExpr(expr, name)
}

func sealedProofArguments(args []*ast.NamedArg, name string, flow sealedFlow) sealedFlow {
	for _, arg := range args {
		if arg != nil {
			flow = flow.then(sealedProofExpr(arg.Value, name))
		}
	}
	return flow
}

func sealedProofExpr(expr ast.Expr, name string) sealedFlow {
	next := sealedFlow{exits: sealedNext}
	switch e := expr.(type) {
	case *ast.MemberExpr:
		return sealedProofExpr(e.Object, name)
	case *ast.CallExpr:
		return sealedProofArguments(e.Args, name, sealedProofExpr(e.Func, name))
	case *ast.BinaryExpr:
		left := sealedProofExpr(e.Left, name)
		evaluated, known := logicalRightEvaluated(e)
		if known && !evaluated {
			return left
		}
		right := sealedProofExpr(e.Right, name)
		if !known {
			right = right.either(next)
		}
		return left.then(right)
	case *ast.UnaryExpr:
		operand := sealedProofExpr(e.Value, name)
		if e.Op == "throw" {
			return operand.then(sealedFlow{})
		}
		return operand
	case *ast.ElvisExpr:
		return sealedProofExpr(e.Left, name).then(next.either(sealedProofExpr(e.Right, name)))
	case *ast.BangElvisExpr:
		return sealedProofExpr(e.Left, name).then(next.either(sealedProofExpr(e.Right, name)))
	case *ast.WhenExpr:
		return sealedProofWhen(e, name)
	case *ast.LambdaExpr:
		if len(e.Params) == 0 && name == "it" || slices.Contains(e.Params, name) {
			return next
		}
		return next.either(sealedProofBlock(e.Body, name, sealedPlainBlock).returnToCaller(sealedReturn))
	case *ast.TransactionExpr:
		return sealedProofBlock(e.Body, name, sealedPlainBlock).returnToCaller(sealedReturn)
	case *ast.AwaitExpr:
		return sealedProofBlock(e.Body, name, sealedPlainBlock).returnToCaller(sealedReturn)
	case *ast.ForStmt:
		return sealedProofLoop(e, name, true, sealedPlainBlock)
	case *ast.YieldExpr:
		return sealedProofExpr(e.Value, name).then(sealedFlow{exits: sealedYield})
	default:
		return sealedProofValueExpr(expr, name, next)
	}
}

func sealedProofValueExpr(expr ast.Expr, name string, flow sealedFlow) sealedFlow {
	switch e := expr.(type) {
	case *ast.ListExpr:
		for _, item := range e.Items {
			flow = flow.then(sealedProofExpr(item, name))
		}
	case *ast.ObjectExpr:
		return sealedProofArguments(e.Fields, name, flow)
	case *ast.TemplateString:
		for _, part := range e.Parts {
			flow = flow.then(sealedProofExpr(part, name))
		}
	case *ast.RangeExpr:
		return sealedProofExpr(e.Start, name).then(sealedProofExpr(e.End, name))
		// Async takes snapshots of its outer bindings; nothing escapes to the caller.
	}
	return flow
}
