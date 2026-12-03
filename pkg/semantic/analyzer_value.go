package semantic

import "github.com/light-speak/luxo/pkg/ast"

type whenResultUsage uint8

const (
	whenStatement whenResultUsage = iota
	whenDiscardedValue
	whenMergedValue
)

// A return in a discarded when arm exits that arm and discards its operand.
// Keep this marker in the existing scoped return context.
var discardedWhenReturn = &ResolvedType{}

func (a *Analyzer) checkIsolatedLoopBlock(block *ast.Block, scope *Scope) {
	previous := a.loopDepth
	a.loopDepth = 0
	a.checkBlock(block, scope)
	a.loopDepth = previous
}

func (a *Analyzer) checkAsyncExpr(expr *ast.AsyncExpr, scope *Scope) *ResolvedType {
	result := a.voidResultType()
	previous := a.expectedReturn
	proofBoundary := a.sealedProofBoundary
	writes := a.sealedWriteVersion
	child := scope.Child()
	a.expectedReturn = result
	a.sealedProofBoundary = child
	a.checkIsolatedLoopBlock(expr.Body, child)
	a.sealedProofBoundary = proofBoundary
	a.sealedWriteVersion = writes
	a.expectedReturn = previous
	return result
}

func (a *Analyzer) voidResultType() *ResolvedType {
	if a.voidResult == nil {
		a.voidResult = &ResolvedType{Kind: TypeVoid, Name: "Void"}
	}
	return a.voidResult
}

// A branch block has its own return boundary. Its result is the first
// unconditional return or the final expression, never an implicit zero value.
func (a *Analyzer) checkWhenBranch(expr ast.Expr, scope *Scope, usage whenResultUsage) *ResolvedType {
	return a.checkWhenBranchInScope(expr, scope, usage, false)
}

func (a *Analyzer) checkWhenBranchInScope(expr ast.Expr, scope *Scope, usage whenResultUsage, ownsScope bool) *ResolvedType {
	if block, ok := expr.(*ast.LambdaExpr); ok {
		if !ownsScope {
			scope = scope.Child()
		}
		return a.checkWhenBlock(block, scope, usage)
	}
	if a.tracksSealedProofs() && !sealedProofReadsOnly(expr) && scope.hasSealedProof() {
		if !ownsScope {
			scope = scope.Child()
		}
		previous := a.sealedProofBoundary
		a.sealedProofBoundary = scope
		defer func() { a.sealedProofBoundary = previous }()
	}
	var result *ResolvedType
	if usage == whenMergedValue {
		result = a.checkExpr(expr, scope)
	} else {
		result = a.checkDiscardedWhenValue(expr, scope)
	}
	if usage != whenStatement && isVoidResult(result) {
		a.addError(expr.GetPos(), "when branch must produce a value / when 值分支必须产生结果")
	}
	return result
}

func (a *Analyzer) checkDiscardedWhenValue(expr ast.Expr, scope *Scope) *ResolvedType {
	if branch, ok := expr.(*ast.WhenExpr); ok {
		// Preserve the DSL value requirements of this expression position.
		result := a.checkWhen(branch, scope, whenDiscardedValue)
		a.recordCheckedExpression(branch, result)
		return result
	}
	return a.checkExpr(expr, scope)
}

func (a *Analyzer) checkWhenBlock(block *ast.LambdaExpr, child *Scope, usage whenResultUsage) *ResolvedType {
	previousReturn, previousDepth := a.expectedReturn, a.loopDepth
	proofBoundary := a.sealedProofBoundary
	a.sealedProofBoundary = child
	a.expectedReturn = nil
	if usage != whenMergedValue {
		a.expectedReturn = discardedWhenReturn
	}
	required := usage != whenStatement
	if required {
		a.loopDepth = 0
	}
	a.checkResultBlock(block.Body, child, required)
	a.sealedProofBoundary = proofBoundary
	a.expectedReturn, a.loopDepth = previousReturn, previousDepth
	var result *ResolvedType
	var value ast.Expr
	if block.Body != nil {
		value = collectionResultExpr(block.Body)
		result = a.resolvedExprType(value)
	}
	if required && (value == nil || isVoidResult(result)) && !blockThrows(block.Body) {
		a.addError(block.Pos, "when branch must produce a value / when 值分支必须产生结果")
	}
	if result != nil {
		if required {
			a.checkCollectionReturns(block.Body, result, usage == whenMergedValue)
		}
		a.setExprResolvedType(block, result)
	}
	return result
}

func (a *Analyzer) checkResultBlock(block *ast.Block, scope *Scope, required bool) {
	if block == nil {
		return
	}
	terminated := false
	for i, statement := range block.Stmts {
		if terminated {
			a.addWarning(statement.GetPos(), "unreachable code / 不可达代码")
			break
		}
		if last, ok := statement.(*ast.ExprStmt); ok && required && i == len(block.Stmts)-1 {
			if a.expectedReturn == discardedWhenReturn {
				a.checkDiscardedWhenValue(last.Expr, scope)
			} else {
				a.checkExpr(last.Expr, scope)
			}
		} else {
			a.checkStmt(statement, scope)
		}
		terminated = isTerminating(statement)
	}
}

// The normal caller supplies a parsed lambda body, including a non-nil empty block.
// Retain the nil-body fallback for incomplete metadata.
func blockThrows(block *ast.Block) bool {
	if block == nil {
		return false
	}
	for _, statement := range block.Stmts {
		if _, ok := statement.(*ast.ThrowStmt); ok {
			return true
		}
		if isTerminating(statement) {
			return false
		}
	}
	return false
}

// Void call metadata has no registered user type; reconstruction retains its
// name with TypeUnknown. It still cannot supply an expression result.
func isVoidResult(result *ResolvedType) bool {
	return result != nil && (result.Kind == TypeVoid || result.Kind == TypeUnknown && result.Name == "Void")
}
