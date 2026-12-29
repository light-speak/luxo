package codegen

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

type relationWalkRead struct {
	member   *ast.MemberExpr
	receiver ast.Expr
	path     []string
	depth    int
	carry    bool
}

type relationWalkDepth struct {
	binding int
	hops    int
}

type relationWalkMove struct {
	destination int
	source      relationWalkDepth
}

type relationWalkReads struct {
	columns      []string
	reads        []relationWalkRead
	moves        map[ast.Stmt]relationWalkMove
	aliases      int
	retainsAlias bool
}

type relationWalkAlias struct {
	name  string
	depth int
}

type relationWalkReadAnalysis struct {
	relationWalkReads
	models      map[string]*ast.ModelDecl
	functions   map[string]*ast.FnDecl
	model       string
	slot        relationWalkSlot
	locals      []relationWalkAlias
	covered     map[ast.Expr]bool
	invalid     bool
	movesCursor bool
}

func (walk *relationWalk) collectReads(model string, models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl, modelResult bool) bool {
	analysis := relationWalkReadAnalysis{
		models: models, functions: functions, model: model, slot: walk.slot, covered: make(map[ast.Expr]bool),
	}
	if walk.channel {
		if !analysis.cursorEdge(walk.advance) {
			return false
		}
		analysis.addCursorRead(walk.advance, walk.advance.Object, []string{walk.advance.Field}, 0)
		analysis.movesCursor = true
	} else {
		analysis.block(walk.loop.Body)
	}
	if analysis.invalid || !analysis.movesCursor || len(walk.tail) == 0 ||
		!slices.ContainsFunc(analysis.reads, func(read relationWalkRead) bool { return read.carry }) {
		return false
	}
	// A binding after the loop may preserve the cursor or read a scalar
	// from it. Both must use the depth reached by the last iteration.
	before := len(analysis.reads)
	for _, stmt := range walk.tail[:len(walk.tail)-1] {
		analysis.statement(stmt)
	}
	returned := walk.tail[len(walk.tail)-1].(*ast.ReturnStmt)
	if depth, cursor := analysis.depthOf(returned.Value); cursor && modelResult {
		walk.returned, walk.returnDepth = returned, depth
	} else {
		analysis.statement(returned)
	}
	walk.readsTail = len(analysis.reads) != before
	walk.reads = analysis.relationWalkReads
	return !analysis.invalid
}

func (a *relationWalkReadAnalysis) block(body *ast.Block) {
	if body == nil {
		return
	}
	scope := len(a.locals)
	for _, stmt := range body.Stmts {
		a.statement(stmt)
		if a.invalid {
			break
		}
	}
	a.locals = a.locals[:scope]
}

func (a *relationWalkReadAnalysis) statement(stmt ast.Stmt) {
	switch stmt := stmt.(type) {
	case *ast.IfStmt:
		a.inspect(stmt.Condition)
		a.block(stmt.Then)
	case *ast.ForStmt:
		a.inspect(stmt.Collection)
		if a.tracksName(stmt.VarName) {
			a.invalid = true
			return
		}
		a.block(stmt.Body)
	case *ast.AssignStmt:
		a.assignment(stmt)
	case *ast.ValStmt:
		if !a.alias(stmt) {
			a.inspect(stmt.Value)
		}
	default:
		ast.Walk(&ast.Block{Stmts: []ast.Stmt{stmt}}, a.visitor())
	}
}

func (a *relationWalkReadAnalysis) assignment(stmt *ast.AssignStmt) {
	if a.slot.matches(stmt.Target) {
		source, ok := a.cursorSource(stmt.Value)
		if !ok || stmt.Op != "=" || stmt.Atomic {
			a.invalid = true
			return
		}
		a.addMove(stmt, 0, source)
		a.movesCursor = true
		a.retainsAlias = a.retainsAlias || len(a.locals) != 0
		return
	}
	a.invalid = a.invalid || a.referencesCursor(stmt.Target)
	a.inspect(stmt.Value)
}

func (a *relationWalkReadAnalysis) alias(stmt *ast.ValStmt) bool {
	a.invalid = a.invalid || a.tracksBinding(stmt)
	if a.invalid || stmt.Mutable || walkBinding(stmt) == nil {
		return false
	}
	source, ok := a.cursorSource(stmt.Value)
	if !ok {
		return false
	}
	a.aliases++
	a.locals = append(a.locals, relationWalkAlias{name: stmt.Name, depth: a.aliases})
	a.addMove(stmt, a.aliases, source)
	return true
}

func (a *relationWalkReadAnalysis) tracksBinding(stmt *ast.ValStmt) bool {
	return a.tracksName(stmt.Name) || slices.ContainsFunc(stmt.Names, a.tracksName)
}

func (a *relationWalkReadAnalysis) tracksName(name string) bool {
	return name == a.slot.local || slices.ContainsFunc(a.locals, func(alias relationWalkAlias) bool {
		return alias.name == name
	})
}

func (a *relationWalkReadAnalysis) depthOf(expr ast.Expr) (int, bool) {
	if a.slot.matches(expr) {
		return 0, true
	}
	if name := walkIdent(expr); name != "" {
		for _, alias := range a.locals {
			if alias.name == name {
				return alias.depth, true
			}
		}
	}
	return 0, false
}

func (a *relationWalkReadAnalysis) addMove(stmt ast.Stmt, destination int, source relationWalkDepth) {
	if a.moves == nil {
		a.moves = make(map[ast.Stmt]relationWalkMove)
	}
	a.moves[stmt] = relationWalkMove{destination: destination, source: source}
}

func (a *relationWalkReadAnalysis) cursorSource(expr ast.Expr) (relationWalkDepth, bool) {
	for {
		argument := a.forwardedCursor(expr)
		if argument == nil {
			break
		}
		expr = argument
	}
	if depth, ok := a.depthOf(expr); ok {
		return relationWalkDepth{binding: depth}, true
	}
	tip, _ := expr.(*ast.MemberExpr)
	var path []string
	for step := tip; a.cursorEdge(step); {
		path = append(path, step.Field)
		if depth, known := a.depthOf(step.Object); known {
			slices.Reverse(path)
			return a.addCursorRead(tip, step.Object, path, depth), true
		}
		step, _ = step.Object.(*ast.MemberExpr)
	}
	return relationWalkDepth{}, false
}

// Follow a local identity function for provenance. Its original call still
// executes, with its argument materialized by the ordinary emitter.
func (a *relationWalkReadAnalysis) forwardedCursor(expr ast.Expr) ast.Expr {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil
	}
	fn := awaitLocalFunction(call, a.functions)
	if fn == nil || !nullableWalkModel(fn.ReturnType, a.model) {
		return nil
	}
	return forwardedModelArgument(call, fn)
}

func nullableWalkModel(ref *ast.TypeRef, model string) bool {
	return ref != nil && ref.Name == model && ref.Nullable && !ref.IsList
}

func (a *relationWalkReadAnalysis) cursorEdge(member *ast.MemberExpr) bool {
	model := a.models[a.model]
	return member != nil && member.DeclaredField && storedSelfEdge(model, member.Field) &&
		modelField(model, member.Field).Type.Nullable
}

// One syntactic chain has a fixed path. Only its outer access receives a
// plan, so evaluating the expression does not resolve the inner edges twice.
func (a *relationWalkReadAnalysis) addCursorRead(tip *ast.MemberExpr, receiver ast.Expr, path []string, depth int) relationWalkDepth {
	a.reads = append(a.reads, relationWalkRead{
		member: tip, receiver: receiver, path: path, depth: depth, carry: true,
	})
	return relationWalkDepth{binding: depth, hops: len(path)}
}

func (a *relationWalkReadAnalysis) inspect(expr ast.Expr) {
	a.visitor().WalkExpr(expr)
}

func (a *relationWalkReadAnalysis) visitor() ast.Visitor {
	return ast.Visitor{Expr: a.expression, Stmt: a.observeNestedStatement}
}

func (a *relationWalkReadAnalysis) referencesCursor(expr ast.Expr) bool {
	if len(a.locals) == 0 {
		return relationWalkUses(expr, a.slot.local)
	}
	found := false
	ast.WalkExpr(expr, func(value ast.Expr) {
		found = found || a.tracksName(walkIdent(value))
	})
	return found
}

// A value expression owns its own lexical bindings. Its reads of the outer
// cursor may be projected, but a write or shadow inside it needs a scope plan.
func (a *relationWalkReadAnalysis) observeNestedStatement(stmt ast.Stmt) {
	switch stmt := stmt.(type) {
	case *ast.AssignStmt:
		a.invalid = a.invalid || a.referencesCursor(stmt.Target)
	case *ast.ValStmt:
		a.invalid = a.invalid || a.tracksBinding(stmt)
	case *ast.ForStmt:
		a.invalid = a.invalid || a.tracksName(stmt.VarName)
	}
}

func (a *relationWalkReadAnalysis) expression(expr ast.Expr) {
	if a.invalid || a.covered[expr] {
		return
	}
	switch expr := expr.(type) {
	case *ast.BinaryExpr:
		a.presenceTest(expr)
	case *ast.MemberExpr:
		a.member(expr, false)
	case *ast.Ident:
		a.invalid = a.tracksName(expr.Name)
	case *ast.ForStmt:
		a.invalid = a.tracksName(expr.VarName)
	case *ast.LambdaExpr, *ast.AsyncExpr, *ast.AwaitExpr, *ast.TransactionExpr:
		a.invalid = a.referencesCursor(expr)
	}
}

func (a *relationWalkReadAnalysis) presenceTest(expr *ast.BinaryExpr) {
	if expr.Op != "==" && expr.Op != "!=" {
		return
	}
	var tested ast.Expr
	switch {
	case isNullLiteral(expr.Left):
		tested = expr.Right
	case isNullLiteral(expr.Right):
		tested = expr.Left
	default:
		return
	}
	if _, cursor := a.depthOf(tested); cursor {
		a.cover(tested)
	} else if member, ok := tested.(*ast.MemberExpr); ok {
		a.member(member, true)
	}
}

func (a *relationWalkReadAnalysis) cover(expr ast.Expr) {
	a.covered[expr] = true
	if member, ok := expr.(*ast.MemberExpr); ok {
		a.covered[member.Object] = true
	}
}

func (a *relationWalkReadAnalysis) member(access *ast.MemberExpr, presence bool) {
	var reversed []*ast.MemberExpr
	var receiver ast.Expr = access
	for {
		if depth, cursor := a.depthOf(receiver); cursor {
			if len(reversed) != 0 {
				a.addMemberRead(access, receiver, reversed, depth, presence)
			}
			return
		}
		member, ok := receiver.(*ast.MemberExpr)
		if !ok || !member.DeclaredField {
			return
		}
		reversed = append(reversed, member)
		receiver = member.Object
	}
}

func (a *relationWalkReadAnalysis) addMemberRead(access *ast.MemberExpr, receiver ast.Expr, reversed []*ast.MemberExpr, depth int, presence bool) {
	path, ok := a.selectionPath(reversed, presence)
	if !ok {
		a.invalid = true
		return
	}
	a.cover(receiver)
	for _, member := range reversed {
		a.covered[member] = true
	}
	if len(path) == 1 {
		a.addColumn(path[0])
		return
	}
	a.reads = append(a.reads, relationWalkRead{member: access, receiver: receiver, path: path, depth: depth})
}

func (a *relationWalkReadAnalysis) selectionPath(reversed []*ast.MemberExpr, presence bool) ([]string, bool) {
	path := make([]string, 0, len(reversed))
	model := a.models[a.model]
	for i := len(reversed) - 1; i >= 0; i-- {
		field := modelField(model, reversed[i].Field)
		if field == nil || field.Computed != nil || field.Type == nil || field.Type.IsList {
			return nil, false
		}
		path = append(path, field.Name)
		model = a.models[field.Type.Name]
	}
	if model != nil && presence {
		return append(path, primaryKeyFieldName(model)), true
	}
	return path, model == nil
}

func (r *relationWalkReads) addColumn(name string) {
	if !slices.Contains(r.columns, name) {
		r.columns = append(r.columns, name)
	}
}
