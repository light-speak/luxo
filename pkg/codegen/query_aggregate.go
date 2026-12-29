package codegen

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// Only models with complete literal snapshots need to distinguish them from
// database rows after control flow or collection operations mix both sources.
func (g *GeneratorContext) planAggregateLiteral(expr ast.Expr) {
	var name string
	var fields []*ast.NamedArg
	switch e := expr.(type) {
	case *ast.ObjectExpr:
		name, fields = e.TypeName, e.Fields
	case *ast.CallExpr:
		if e.ConstructorType == nil {
			return
		}
		name, fields = e.ConstructorType.Name, e.Args
	default:
		return
	}
	model := g.modelDeclarations[name]
	if !g.aggregateSnapshots[name] && modelHasComputedAggregates(model) && allAggregatesSupplied(fields, model) {
		if g.aggregateSnapshots == nil {
			g.aggregateSnapshots = make(map[string]bool)
		}
		g.aggregateSnapshots[name] = true
	}
}

// A returned read and its pure guards observe the same snapshot. Any write,
// transaction boundary, unknown call or replaceable binding keeps the normal
// response resolver.
func (c *compiler) aggregateResponseReady(ret *ast.ReturnStmt, model string) bool {
	source := unchangedReturnValue(c.api.Body, ret)
	if explicitAggregates(source, c.models[model]) {
		return true
	}
	if c.deferAggregates {
		return false
	}
	call := returnedRead(source)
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

// AggregateSnapshotPaths returns the response paths where every returned
// model value supplies all aggregates. Lists share the path of their elements.
// The empty path denotes a root model. A trailing * denotes an absent subtree.
func AggregateSnapshotPaths(body *ast.Block, models map[string]*ast.ModelDecl) []string {
	var values []ast.Expr
	if body == nil || len(body.Stmts) == 0 {
		return nil
	}
	switch last := body.Stmts[len(body.Stmts)-1].(type) {
	case *ast.ReturnStmt:
		// The walk below includes the trailing explicit return.
	case *ast.ExprStmt:
		values = append(values, unchangedReturnValue(body, &ast.ReturnStmt{Value: last.Expr}))
	default:
		return nil
	}
	implicit := len(values)
	ast.Walk(body, ast.Visitor{Stmt: func(stmt ast.Stmt) {
		if ret, ok := stmt.(*ast.ReturnStmt); ok {
			values = append(values, unchangedReturnValue(body, ret))
		}
	}})
	if len(values)-implicit != countStatementReturns(body) {
		// A return in an expression can belong to a local callback, or
		// leave the handler through await. Use the query planner's ownership.
		values = values[:implicit]
		analysis := loadDemandAnalysis{models: models, responseReturns: make(map[*ast.ReturnStmt]struct{})}
		analysis.block(body, nil, true, true)
		for ret := range analysis.responseReturns {
			values = append(values, unchangedReturnValue(body, ret))
		}
	}
	var paths []string
	for _, value := range values {
		// An opaque result cannot guarantee any snapshot path. Null and
		// empty subtrees contribute their own wildcard in the collector.
		start := len(paths)
		paths = collectAggregateSnapshots(value, "", models, paths)
		if len(paths) == start {
			return nil
		}
	}
	slices.Sort(paths)
	return slices.DeleteFunc(slices.Compact(paths), func(path string) bool {
		return slices.ContainsFunc(values, func(value ast.Expr) bool {
			return !hasAggregateSnapshotAt(value, path, models)
		})
	})
}

// countStatementReturns counts returns reached without entering an expression.
func countStatementReturns(body *ast.Block) int {
	if body == nil {
		return 0
	}
	count := 0
	for _, statement := range body.Stmts {
		if _, ok := statement.(*ast.ReturnStmt); ok {
			count++
		} else if nested := statementReturnBody(statement); nested != nil {
			count += countStatementReturns(nested)
		}
	}
	return count
}

func collectAggregateSnapshots(value ast.Expr, path string, models map[string]*ast.ModelDecl, paths []string) []string {
	switch value := value.(type) {
	case *ast.Literal:
		if value.Kind == token.Null {
			return append(paths, path+"*")
		}
	case *ast.ListExpr:
		if len(value.Items) == 0 {
			return append(paths, path+"*")
		}
		for _, item := range value.Items {
			paths = collectAggregateSnapshots(item, path, models, paths)
		}
	case *ast.ObjectExpr:
		if model := models[value.TypeName]; model != nil {
			if modelHasComputedAggregates(model) && explicitAggregates(value, model) {
				return append(paths, strings.TrimSuffix(path, "."))
			}
			return paths
		}
		for _, arg := range value.Fields {
			paths = collectAggregateSnapshots(arg.Value, path+arg.Name+".", models, paths)
		}
	}
	return paths
}

func hasAggregateSnapshotAt(value ast.Expr, path string, models map[string]*ast.ModelDecl) bool {
	switch value := value.(type) {
	case *ast.Literal:
		return value.Kind == token.Null
	case *ast.ListExpr:
		return !slices.ContainsFunc(value.Items, func(item ast.Expr) bool {
			return !hasAggregateSnapshotAt(item, path, models)
		})
	case *ast.ObjectExpr:
		if path == "" {
			model := models[value.TypeName]
			return modelHasComputedAggregates(model) && explicitAggregates(value, model)
		}
		if models[value.TypeName] != nil {
			return false
		}
		field, child, _ := strings.Cut(path, ".")
		for _, arg := range value.Fields {
			if arg.Name == field {
				return hasAggregateSnapshotAt(arg.Value, child, models)
			}
		}
	}
	return false
}

// A literal with an explicit value for every aggregate is already a snapshot.
// Ordinary reads, and literals with missing fields, still require a resolver.
func explicitAggregates(value ast.Expr, model *ast.ModelDecl) bool {
	if list, ok := value.(*ast.ListExpr); ok {
		for _, item := range list.Items {
			if !explicitAggregates(item, model) {
				return false
			}
		}
		return true
	}
	obj, ok := value.(*ast.ObjectExpr)
	return ok && allAggregatesSupplied(obj.Fields, model)
}

func allAggregatesSupplied(fields []*ast.NamedArg, model *ast.ModelDecl) bool {
	for _, field := range model.Fields {
		if field.Computed != nil && !slices.ContainsFunc(fields, func(arg *ast.NamedArg) bool { return arg.Name == field.Name }) {
			return false
		}
	}
	return true
}

func unchangedRead(body *ast.Block, ret *ast.ReturnStmt) *ast.CallExpr {
	return returnedRead(unchangedReturnValue(body, ret))
}

func unchangedReturnValue(body *ast.Block, ret *ast.ReturnStmt) ast.Expr {
	name, ok := ret.Value.(*ast.Ident)
	if !ok || body == nil {
		return ret.Value
	}
	index := aggregateReturnIndex(body.Stmts, ret)
	for i := index - 1; i >= 0; i-- {
		switch stmt := body.Stmts[i].(type) {
		case *ast.ValStmt:
			if !stmt.Mutable && stmt.Name == name.Name {
				return stmt.Value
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
