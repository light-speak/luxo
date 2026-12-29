package semantic

import (
	"strconv"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type whenResultUsage uint8

const (
	whenStatement whenResultUsage = iota
	whenDiscardedValue
	whenMergedValue
)

// A return in a discarded when arm exits that arm and discards its operand.
// Keep this marker in the existing scoped return context.
var discardedWhenReturn = &ResolvedType{}

// Compare literal values after typing. Expressions with effects must still run
// in source order, even when their source text happens to be identical.
type whenConstant struct {
	kind     token.Type
	text     string
	integer  int64
	floating float64
}

func (a *Analyzer) checkDistinctWhenValues(branches []*ast.WhenBranch) {
	seen := make(map[whenConstant]int)
	for _, branch := range branches {
		key, ok := a.whenConstantValue(branch.Condition)
		if !ok {
			continue
		}
		pos := branch.Condition.GetPos()
		if line, duplicate := seen[key]; duplicate {
			a.addError(pos, "duplicate when value, first matched on line %d / when 匹配值重复，第一次出现在第 %d 行", line, line)
		} else {
			seen[key] = pos.Line
		}
	}
}

func (a *Analyzer) whenConstantValue(condition ast.Expr) (whenConstant, bool) {
	if member, ok := condition.(*ast.MemberExpr); ok && member.EnumConstant {
		return whenConstant{kind: token.Ident, text: member.Field}, true
	}
	if value, ok := a.integerConstantValue(condition); ok {
		return whenConstant{kind: token.Int, text: value.kind, integer: value.value}, true
	}
	literal, negations := rangeSignedLiteral(condition)
	if literal == nil {
		return whenConstant{}, false
	}
	if literal.Kind == token.Float {
		number, err := strconv.ParseFloat(literal.Value, 64)
		if negations%2 != 0 {
			number = -number
		}
		return whenConstant{kind: token.Float, floating: number}, err == nil
	}
	return whenConstant{kind: literal.Kind, text: literal.Value}, true
}

func (a *Analyzer) checkIsolatedLoopBlock(block *ast.Block, scope *Scope, value bool) {
	previous := a.loopDepth
	a.loopDepth = 0
	a.checkResultBlock(block, scope, value)
	a.loopDepth = previous
}

func (a *Analyzer) checkAsyncExpr(expr *ast.AsyncExpr, scope *Scope) *ResolvedType {
	result := a.voidResultType()
	previous := a.expectedReturn
	proofBoundary := a.sealedProofBoundary
	captureScope, captureInTransaction := a.queryCaptureScope, a.queryCaptureInTransaction
	writes := a.sealedWriteVersion
	child := a.takeQueryScope(scope)
	a.expectedReturn = result
	a.sealedProofBoundary = child
	a.queryCaptureScope, a.queryCaptureInTransaction = child, false
	a.checkIsolatedLoopBlock(expr.Body, child, false)
	a.queryCaptureScope, a.queryCaptureInTransaction = captureScope, captureInTransaction
	a.sealedProofBoundary = proofBoundary
	a.sealedWriteVersion = writes
	a.expectedReturn = previous
	a.releaseQueryScope(child)
	return result
}

func (a *Analyzer) checkQueryBuilderCapture(ident *ast.Ident, scope *Scope, typ *ResolvedType) *ResolvedType {
	if a.queryCaptureScope == nil || typ == nil || typ.Kind != TypeQueryBuilder {
		return typ
	}
	return a.checkLocalQueryBuilder(ident, scope, typ)
}

func (a *Analyzer) checkLocalQueryBuilder(ident *ast.Ident, scope *Scope, typ *ResolvedType) *ResolvedType {
	for current := scope; current != nil; current = current.parent {
		if current.LookupLocal(ident.Name) != nil {
			return typ
		}
		if current == a.queryCaptureScope {
			break
		}
	}
	if a.queryCaptureInTransaction {
		a.addError(ident.Pos, "transaction cannot capture a query builder; build the query inside transaction / transaction 不能捕获查询构建器，请在 transaction 内构建查询")
	} else {
		a.addError(ident.Pos, "async cannot capture a query builder; build the query inside async / async 不能捕获查询构建器，请在 async 内构建查询")
	}
	return nil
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
	if usage == whenStatement && a.checkTransactionStatement(expr, scope) {
		return a.voidResultType()
	}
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

func (a *Analyzer) checkResultBlock(block *ast.Block, scope *Scope, required bool) *ResolvedType {
	return a.checkBlockTail(block, scope, required, false)
}

// Only a direct, final return can supply the local transaction value.
// Checking nested statements keeps the enclosing return restrictions intact.
func (a *Analyzer) checkBlockTail(block *ast.Block, scope *Scope, required, transaction bool) (result *ResolvedType) {
	if block == nil {
		return nil
	}
	terminated := false
	for i, statement := range block.Stmts {
		if terminated {
			a.addWarning(statement.GetPos(), "unreachable code / 不可达代码")
			break
		}
		if transaction && i == len(block.Stmts)-1 {
			if last, ok := statement.(*ast.ReturnStmt); ok {
				return a.checkExpr(last.Value, scope)
			}
		}
		if last, ok := statement.(*ast.ExprStmt); ok && required && i == len(block.Stmts)-1 {
			if a.expectedReturn == discardedWhenReturn {
				result = a.checkDiscardedWhenValue(last.Expr, scope)
			} else {
				result = a.checkExpr(last.Expr, scope)
			}
		} else {
			a.checkStmt(statement, scope)
		}
		terminated = isTerminating(statement)
	}
	return result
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
