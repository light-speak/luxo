package semantic

import "github.com/light-speak/luxo/pkg/ast"

type fieldRuntimeCheck struct {
	analyzer  *Analyzer
	module    string
	functions map[callableKey]*ast.FnDecl
	first     *ast.FnDecl
	visited   map[*ast.FnDecl]bool
	operation string
}

// Field serializers and save preparations have no App or request context.
func (c *fieldRuntimeCheck) directive(directive *ast.Directive) {
	if directive.Name == "visible" {
		c.visitor().WalkExpr(directive.SingleExpression())
	} else {
		ast.Walk(directive.Body, c.visitor())
	}
	if c.operation != "" {
		c.analyzer.addError(directive.Pos, "@%s cannot use application runtime (%s) / @%s 不能依赖应用运行时（%s）",
			directive.Name, c.operation, directive.Name, c.operation)
		// A failed walk may have stopped part way through a recursive group.
		c.first = nil
		clear(c.visited)
		c.operation = ""
	}
}

func (c *fieldRuntimeCheck) visitor() ast.Visitor {
	return ast.Visitor{Stmt: c.statement, Expr: c.expression}
}

func (c *fieldRuntimeCheck) statement(statement ast.Stmt) {
	if _, emit := statement.(*ast.EmitStmt); emit && c.operation == "" {
		c.operation = "emit"
	}
}

func (c *fieldRuntimeCheck) expression(expression ast.Expr) {
	if c.operation != "" {
		return
	}
	switch value := expression.(type) {
	case *ast.TransactionExpr:
		c.operation = "transaction"
	case *ast.AwaitExpr:
		c.operation = "await"
	case *ast.CallExpr:
		c.call(value)
	}
}

func (c *fieldRuntimeCheck) call(call *ast.CallExpr) {
	if member, ok := call.Func.(*ast.MemberExpr); ok {
		if !member.DeclaredField && isQueryMethod(member.Field) && ast.QueryReceiverModelName(member.Object) != "" {
			c.operation = member.Field
		}
		return
	}
	target, named := call.Func.(*ast.Ident)
	if !named || call.ConstructorType != nil || call.ErrorConstructor != nil {
		return
	}
	if fn := c.analyzer.functions[target.Name]; fn != nil {
		c.function(fn)
		return
	}
	if target.Name == "transaction" || isCRUDOp(target.Name) {
		c.operation = target.Name
	}
}

func (c *fieldRuntimeCheck) function(declared *ast.FnDecl) {
	fn := c.moduleFunction(declared)
	if fn == nil || fn.Body == nil || hasNamedDirective(fn.Directives, "native") || hasNamedDirective(fn.Directives, "service") {
		c.operation = declared.Name
		return
	}
	if c.first == fn || c.visited[fn] {
		return
	}
	// Repeated uses of one pure helper need no per-analysis map. Mark it
	// before descending so a recursive call does not walk its body again.
	if c.first == nil {
		c.first = fn
	} else {
		if c.visited == nil {
			c.visited = make(map[*ast.FnDecl]bool)
		}
		c.visited[fn] = true
	}
	// Declared defaults have their own compile-time constant validation.
	// The caller's explicit arguments are visited by the AST walk.
	ast.Walk(fn.Body, c.visitor())
}

func (c *fieldRuntimeCheck) moduleFunction(declared *ast.FnDecl) *ast.FnDecl {
	if c.analyzer.moduleMap == nil || c.analyzer.fileModule(declared.Pos.File) == c.module {
		return declared
	}
	if c.functions == nil {
		c.functions = make(map[callableKey]*ast.FnDecl)
		for _, file := range c.analyzer.files {
			module := c.analyzer.fileModule(file.Name)
			for _, fn := range file.Functions {
				c.functions[callableKey{module: module, name: fn.Name}] = fn
			}
		}
	}
	// Generation copies only this module's function bodies into its field helpers.
	return c.functions[callableKey{module: c.module, name: declared.Name}]
}
