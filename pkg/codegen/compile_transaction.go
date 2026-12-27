package codegen

import (
	"fmt"

	"github.com/light-speak/luxo/pkg/ast"
)

func transactionExpressionBody(expression ast.Expr) *ast.Block {
	switch expression := expression.(type) {
	case *ast.TransactionExpr:
		return expression.Body
	case *ast.CallExpr:
		return transactionCallBody(expression)
	default:
		return nil
	}
}

func transactionCallBody(call *ast.CallExpr) *ast.Block {
	name, ok := call.Func.(*ast.Ident)
	if !ok || name.Name != "transaction" || len(call.Args) != 1 {
		return nil
	}
	block, ok := call.Args[0].Value.(*ast.LambdaExpr)
	if !ok {
		return nil
	}
	return block.Body
}

func (c *compiler) compileTransactionValue(expression ast.Expr, body *ast.Block) string {
	// A literal null is untyped. Execute the transaction before yielding nil.
	if expression.GetTypeTag() == "null" {
		c.writeTransactionErrorGuard(c.compileTransactionBlock(body, "", nil))
		return "nil"
	}
	valueType := c.goTypeForExpr(expression)
	if valueType == "" {
		panic(&InternalCompilerError{Detail: "transaction expression has no resolved result type"})
	}
	expected := c.genericTypeRef(expression)
	if expected == nil {
		expected = &ast.TypeRef{Name: expression.GetTypeTag(), Nullable: expression.IsNullable(), IsList: expression.IsListType()}
	}
	c.resultTmp++
	result := fmt.Sprintf("_transactionValue%d", c.resultTmp)
	c.write("var %s %s", result, valueType)
	c.writeTransactionErrorGuard(c.compileTransactionBlock(body, result, expected))
	return result
}

func (c *compiler) writeTransactionErrorGuard(transaction string) {
	c.write("if err := %s; err != nil {", transaction)
	c.writeErrorReturn("\t", "err")
	c.write("}")
}

// The callback computes the result using the transaction-bound App. The caller
// can consume it only after Tx succeeds, including when a commit fails.
func (c *compiler) compileTransactionBlock(body *ast.Block, result string, expected *ast.TypeRef) string {
	sub := c.errorCompiler()
	sub.indent = c.indent + "\t"
	statements := body.Stmts
	if result != "" {
		statements = statements[:len(statements)-1]
	}
	for _, statement := range statements {
		sub.compileStmt(statement)
	}
	if result != "" {
		last := body.Stmts[len(statements)]
		var expression ast.Expr
		if returned, ok := last.(*ast.ReturnStmt); ok {
			expression = returned.Value
		} else {
			expression = last.(*ast.ExprStmt).Expr
		}
		value := sub.compileMaterializedValue(expression, expected)
		sub.write("%s = %s", result, value)
	}
	return fmt.Sprintf("app.Tx(ctx, func(app *App) error {\n%s%s\treturn nil\n%s})",
		sub.b.String(), c.indent, c.indent)
}
