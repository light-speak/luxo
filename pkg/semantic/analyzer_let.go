package semantic

import "github.com/light-speak/luxo/pkg/ast"

// A let block's return type is inferred from its result expression.
var scopeLetReturn = &ResolvedType{}

func (a *Analyzer) checkScopeLet(call *ast.CallExpr, member *ast.MemberExpr, scope *Scope) *ResolvedType {
	receiver := a.resolvedExprType(member.Object)
	if receiver == nil || receiver.Kind == TypeUnknown || receiver.Kind == TypeQueryBuilder ||
		isScopeLetDeclaration(member.Object, scope) {
		a.addError(member.Pos, "let requires a typed runtime receiver / let 需要有具体类型的运行时接收者")
		return nil
	}
	if len(call.Args) == 1 && call.Args[0].Name == "" {
		if block, ok := call.Args[0].Value.(*ast.LambdaExpr); ok && block.Body != nil && len(block.Params) <= 1 {
			return a.checkScopeLetBlock(block, receiver.AsNonNull(), scope)
		}
	}
	a.addError(call.Pos, "let requires one block with at most one parameter / let 需要一个至多有一个参数的块")
	return nil
}

func isScopeLetDeclaration(expression ast.Expr, scope *Scope) bool {
	name, ok := expression.(*ast.Ident)
	if !ok {
		return false
	}
	symbol := scope.Lookup(name.Name)
	return symbol != nil && symbol.Kind != SymVariable && symbol.Kind != SymParam
}

func (a *Analyzer) checkScopeLetBlock(block *ast.LambdaExpr, receiver *ResolvedType, scope *Scope) *ResolvedType {
	parameter := "it"
	if len(block.Params) != 0 {
		parameter = block.Params[0]
	}
	child := scope.Child()
	child.Define(&Symbol{Name: parameter, Kind: SymVariable, Type: receiver})

	previousLambda, previousReturn, previousLoop := a.inLambda, a.expectedReturn, a.loopDepth
	proofBoundary, writes := a.sealedProofBoundary, a.sealedWriteVersion
	returnStart := len(a.letReturns)
	a.inLambda, a.expectedReturn, a.loopDepth = true, scopeLetReturn, 0
	a.sealedProofBoundary = child
	a.checkResultBlock(block.Body, child, true)
	a.inLambda, a.expectedReturn, a.loopDepth = previousLambda, previousReturn, previousLoop
	returns := a.letReturns[returnStart:]
	a.letReturns = a.letReturns[:returnStart]
	a.sealedProofBoundary = proofBoundary
	if a.sealedWriteVersion != writes {
		a.mergeSealedProofWrites(scope, func(name string) bool {
			return name != parameter && sealedProofBlock(block.Body, name, sealedPlainBlock).writes&(sealedNext|sealedReturn) != 0
		})
	}

	result := a.resolvedExprType(collectionResultExpr(block.Body))
	if a.rejectQueryBuilderResult(block.Pos, result) {
		return nil
	}
	if result == nil || result.Kind == TypeUnknown || isVoidResult(result) || result.Kind == TypeTuple {
		a.addError(block.Pos, "let block must produce a typed value / let 块必须产生有具体类型的值")
		return nil
	}
	for _, statement := range returns {
		actual := a.resolvedExprType(statement.Value)
		if a.rejectQueryBuilderResult(statement.Pos, actual) {
			continue
		}
		if statement.Value == nil {
			actual = a.voidResultType()
		}
		a.validateReturnValue(statement.Pos, result, actual)
	}
	a.setExprResolvedType(block, result)
	return result
}
