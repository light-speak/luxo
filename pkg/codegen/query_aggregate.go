package codegen

import "github.com/light-speak/luxo/pkg/ast"

// A returned read and its pure guards observe the same snapshot. Any write,
// transaction boundary, unknown call or replaceable binding keeps the normal
// response resolver. This proof does not add state to generated model values.
func (c *compiler) aggregateResponseReady(ret *ast.ReturnStmt, model string) bool {
	call := unchangedRead(c.api.Body, ret)
	projection, selected := c.queryRelations[call]
	if !selected || !projection.client || projection.clientSelection != nil || c.isRemoteModel(model) {
		return false
	}
	if name, local := directLoadModel(call); local {
		return name == model
	}
	if fn, ok := call.Func.(*ast.Ident); ok && c.selectionFunctions[fn.Name] {
		return c.returnsSelectedRead(c.functions[fn.Name], model)
	}
	computed, _ := c.queryHydration(call, model, projection)
	return computed
}

func unchangedRead(body *ast.Block, ret *ast.ReturnStmt) *ast.CallExpr {
	if call := returnedRead(ret.Value); call != nil {
		return call
	}
	name, ok := ret.Value.(*ast.Ident)
	if !ok || body == nil {
		return nil
	}
	index := aggregateReturnIndex(body.Stmts, ret)
	for i := index - 1; i >= 0; i-- {
		switch stmt := body.Stmts[i].(type) {
		case *ast.ValStmt:
			if !stmt.Mutable && stmt.Name == name.Name {
				return returnedRead(stmt.Value)
			}
			if expressionMayHaveEffects(stmt.Value) {
				return nil
			}
		case *ast.IfStmt:
			if expressionMayHaveEffects(stmt.Condition) || len(stmt.Then.Stmts) != 1 || !isHandlerTerminating(stmt.Then.Stmts[0]) {
				return nil
			}
		default:
			return nil
		}
	}
	return nil
}

// A sole return in a pure guard also sees the values at the guard's entry.
// Writes on a different branch must not invalidate this branch's result.
func aggregateReturnIndex(stmts []ast.Stmt, ret *ast.ReturnStmt) int {
	last := len(stmts) - 1
	if last < 0 || stmts[last] == ret {
		return last
	}
	// Implicit returns retain the original final expression's identity.
	if expr, ok := stmts[last].(*ast.ExprStmt); ok && expr.Expr == ret.Value {
		return last
	}
	for i, stmt := range stmts {
		if branch, ok := stmt.(*ast.IfStmt); ok && len(branch.Then.Stmts) == 1 &&
			branch.Then.Stmts[0] == ret && !expressionMayHaveEffects(branch.Condition) {
			return i
		}
	}
	return -1
}

func returnedRead(value ast.Expr) *ast.CallExpr {
	if fallback, ok := value.(*ast.ElvisExpr); ok {
		if failure, ok := fallback.Right.(*ast.UnaryExpr); ok && failure.Op == "throw" {
			value = fallback.Left
		}
	}
	call, _ := value.(*ast.CallExpr)
	return call
}

// Follow pure forwarders without recursion or allocating a visited map. A longer
// chain than the function table must repeat a function, so keep the resolver.
func (c *compiler) returnsSelectedRead(fn *ast.FnDecl, model string) bool {
	for left := len(c.functions); left >= 0; left-- {
		call := forwardedRead(fn)
		if call == nil {
			return false
		}
		if ident, ok := call.Func.(*ast.Ident); ok && c.selectionFunctions[ident.Name] {
			fn = c.functions[ident.Name]
			continue
		}
		name, query := relationQueryModel(call, c.models)
		return query && name == model
	}
	return false
}

func forwardedRead(fn *ast.FnDecl) *ast.CallExpr {
	if fn == nil || fn.Body == nil || len(fn.Body.Stmts) == 0 {
		return nil
	}
	stmts := fn.Body.Stmts
	for _, stmt := range stmts[:len(stmts)-1] {
		// Another return path or unknown effect requires a fresh response.
		if _, ok := stmt.(*ast.ValStmt); !ok {
			return nil
		}
	}
	switch last := stmts[len(stmts)-1].(type) {
	case *ast.ReturnStmt:
		return unchangedRead(fn.Body, last)
	case *ast.ExprStmt:
		return unchangedRead(fn.Body, &ast.ReturnStmt{Value: last.Expr})
	}
	return nil
}
