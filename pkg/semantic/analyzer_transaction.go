package semantic

import (
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// A successful transaction expression must reach its final value.
var transactionResultReturn = &ResolvedType{}

func isTransactionExpression(expression ast.Expr) bool {
	switch expression := expression.(type) {
	case *ast.TransactionExpr:
		return true
	case *ast.CallExpr:
		name, ok := expression.Func.(*ast.Ident)
		return ok && name.Name == "transaction"
	default:
		return false
	}
}

func (a *Analyzer) rejectUntypedNullTransaction(statement *ast.ValStmt, result *ResolvedType) bool {
	if statement.Type != nil || result == nil || result.Name != "null" || !isTransactionExpression(statement.Value) {
		return false
	}
	a.addError(statement.Pos, "null transaction result requires a declared nullable type / 事务结果为 null 时须声明可空类型")
	return true
}

func (a *Analyzer) checkTransactionStatement(expression ast.Expr, scope *Scope) bool {
	var result *ResolvedType
	switch expression := expression.(type) {
	case *ast.TransactionExpr:
		result = a.checkTransactionBlock(expression.Body, scope, expression.Pos, false)
	case *ast.CallExpr:
		if !isTransactionExpression(expression) || a.isDeclaredFunctionCall(expression, scope) {
			return false
		}
		result = a.checkTransactionCall(expression, scope, false)
	default:
		return false
	}
	a.recordCheckedExpression(expression, result)
	return true
}

// The parser represents a transaction block as a call with a trailing lambda.
func (a *Analyzer) checkTransactionCall(call *ast.CallExpr, scope *Scope, value bool) *ResolvedType {
	if len(call.Args) == 1 {
		if block, ok := call.Args[0].Value.(*ast.LambdaExpr); ok && len(block.Params) == 0 {
			return a.checkTransactionBlock(block.Body, scope, call.Pos, value)
		}
	}
	a.addError(call.Pos, "transaction requires one block without parameters / transaction 需要一个无参数块")
	return nil
}

func (a *Analyzer) checkTransactionBlock(body *ast.Block, scope *Scope, pos token.Position, value bool) *ResolvedType {
	captureScope, captureInTransaction := a.queryCaptureScope, a.queryCaptureInTransaction
	depth, expected := a.loopDepth, a.expectedReturn
	child := a.takeQueryScope(scope)
	a.queryCaptureScope, a.queryCaptureInTransaction = child, true
	a.loopDepth, a.expectedReturn = 0, a.voidResultType()
	if value {
		a.expectedReturn = transactionResultReturn
	}
	result := a.checkBlockTail(body, child, value, value)
	a.queryCaptureScope, a.queryCaptureInTransaction = captureScope, captureInTransaction
	a.loopDepth, a.expectedReturn = depth, expected
	a.releaseQueryScope(child)
	if !value {
		return a.voidResultType()
	}
	if result == nil || isVoidResult(result) {
		a.addError(pos, "transaction expression must end with a value / 事务表达式最后一条必须产生值")
		return nil
	}
	if result.Name == "" || result.Kind == TypeQueryBuilder || result.Kind == TypeTuple {
		a.addError(pos, "transaction expression must produce one concrete value / 事务表达式必须产生一个具体类型的值")
		return nil
	}
	return result
}
