package codegen

import (
	"fmt"
	"strconv"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

const relationWalkFields = "_relationWalkFields"

type relationWalk struct {
	query         *ast.CallExpr
	edge, leaf    string
	steps, suffix int
	parameter     string
	input         string
	advance       *ast.MemberExpr
	reads         relationWalkReads
	returned      *ast.ReturnStmt
	returnDepth   int
	guarded       bool
	readsTail     bool
	dynamic       bool
	channel       bool
	loop          *ast.ForStmt
	slot          relationWalkSlot
	prefix, tail  []ast.Stmt
}

func (c *compiler) planQueryRelations(body *ast.Block, params []*ast.ParamDecl) {
	walk := relationWalk{}
	var responseSeed *ast.CallExpr
	if len(c.querySelections) != 0 {
		walk = matchRelationWalk(body, params, c.models, c.functions, c.relationWalkResultModel())
		demand := c.querySelections[walk.query]
		switch {
		case demand == nil || demand.whole || c.isRemoteModel(demand.model) || demand.client && walk.returned == nil:
			walk.query = nil
		case walk.dynamic:
			// A walk resolves edges at business read sites. Keep the original
			// query-boundary hydration when the loop or return can change rows.
			if !c.relationWalkChangesRows(&walk) && c.planRuntimeRelationWalk(walk, demand) && walk.returned != nil {
				responseSeed = walk.query
			}
			walk.query = nil
		default:
			demand.usage |= loadRelationWalk
		}
	}
	c.queryRelations = c.querySelections.relations(c.models)
	if responseSeed != nil {
		// The seed projects stored columns. Response relations belong to
		// whichever row the loop actually returns.
		delete(c.queryRelations, responseSeed)
	}
	if walk.query == nil {
		return
	}
	if c.queryRelations == nil {
		c.queryRelations = make(map[ast.Expr]loadProjection, 1)
	}
	c.queryRelations[walk.query] = loadProjection{relationWalk: true, logic: walk.selection(c.bindings)}
}

func (c *compiler) relationWalkChangesRows(walk *relationWalk) bool {
	// A scalar binding can perform a write before another binding reads
	// the final cursor. Preserve the original query snapshot in that case.
	return c.mayChangeQueryState(&ast.Block{Stmts: []ast.Stmt{walk.loop}}, nil) ||
		(walk.readsTail || walk.returned != nil) && c.mayChangeQueryState(&ast.Block{Stmts: walk.tail}, nil)
}

func (c *compiler) relationWalkResultModel() string {
	if c.api != nil && c.clientSelection == "req.Select" && c.api.ReturnType != nil && !c.api.ReturnType.IsList {
		return c.api.ReturnType.Name
	}
	return ""
}

// A closed cursor walk consumes its fields in the loop or at its final return.
func matchRelationWalk(body *ast.Block, params []*ast.ParamDecl, models map[string]*ast.ModelDecl,
	functions map[string]*ast.FnDecl, resultModel string,
) relationWalk {
	if body == nil || len(body.Stmts) < 3 {
		return relationWalk{}
	}
	if _, returned := body.Stmts[len(body.Stmts)-1].(*ast.ReturnStmt); !returned {
		return relationWalk{}
	}
	walk := matchRelationWalkTransfer(body.Stmts, functions)
	if walk.loop == nil || walk.loop.VarName == "" {
		return relationWalk{}
	}
	model := selectedQueryModel(walk.query, models)
	if model == "" || walk.query.IsListType() {
		return relationWalk{}
	}
	if walk.advance != nil && storedSelfEdge(models[model], walk.edge) && !walk.guarded && len(walk.tail) == 1 {
		if tail, ok := walk.tail[0].(*ast.ReturnStmt); ok &&
			walk.matchTail(tail.Value, walk.slot, models[model], models) &&
			walk.matchCount(walk.loop.Collection, walk.prefix, params) {
			return walk
		}
	}
	if !runtimeRelationWalkCollection(walk.loop.Collection, walk.input) ||
		!walk.collectReads(model, models, functions, resultModel == model) {
		return relationWalk{}
	}
	walk.dynamic = true
	return walk
}

type relationWalkSlot struct{ local, member string }

func (slot relationWalkSlot) matches(expr ast.Expr) bool {
	if slot.member != "" {
		field, ok := expr.(*ast.MemberExpr)
		return ok && !field.SafeCall && field.Field == slot.member && walkIdent(field.Object) == slot.local
	}
	return slot.local != "" && walkIdent(expr) == slot.local
}

func walkIdent(expr ast.Expr) string {
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

func walkBinding(stmt ast.Stmt) *ast.ValStmt {
	if value, ok := stmt.(*ast.ValStmt); ok && value.Name != "" && value.Name != "_" && len(value.Names) == 0 {
		return value
	}
	return nil
}

func matchRelationWalkTransfer(stmts []ast.Stmt, functions map[string]*ast.FnDecl) relationWalk {
	for index := len(stmts) - 2; index >= 1; index-- {
		switch stmt := stmts[index].(type) {
		case *ast.ValStmt:
			continue
		case *ast.ForStmt:
			return matchRelationWalkLoop(stmts, index, stmt, functions)
		default:
			return relationWalk{}
		}
	}
	return relationWalk{}
}

func matchRelationWalkLoop(stmts []ast.Stmt, index int, loop *ast.ForStmt, functions map[string]*ast.FnDecl) relationWalk {
	if walk, slot := matchAssignedRelationWalk(stmts[index-1], loop); walk.query != nil {
		walk.loop, walk.slot, walk.prefix, walk.tail = loop, slot, stmts[:index-1], stmts[index+1:]
		return walk
	}
	if index >= 2 && index+2 < len(stmts) {
		walk, slot := matchChannelRelationWalk(stmts[index-2], stmts[index-1], stmts[index+1], loop, functions)
		if walk.query != nil {
			walk.loop, walk.slot, walk.prefix, walk.tail = loop, slot, stmts[:index-2], stmts[index+2:]
			walk.channel = true
			return walk
		}
	}
	return relationWalk{}
}

func matchAssignedRelationWalk(seed ast.Stmt, loop *ast.ForStmt) (relationWalk, relationWalkSlot) {
	binding := walkBinding(seed)
	if binding == nil || binding.Name == loop.VarName || loop.Body == nil {
		return relationWalk{}, relationWalkSlot{}
	}
	slot := relationWalkSlot{local: binding.Name}
	var query *ast.CallExpr
	switch value := binding.Value.(type) {
	case *ast.CallExpr:
		if binding.Mutable {
			query = value
		}
	case *ast.ObjectExpr:
		if len(value.Fields) == 1 {
			slot.member = value.Fields[0].Name
			query, _ = value.Fields[0].Value.(*ast.CallExpr)
		}
	}
	if query == nil {
		return relationWalk{}, relationWalkSlot{}
	}
	body := loop.Body.Stmts
	if len(body) != 0 {
		if assign, ok := body[len(body)-1].(*ast.AssignStmt); ok && slot.matches(assign.Target) {
			if walk, ok := matchStaticRelationStep(query, body[:len(body)-1], assign, slot); ok {
				return walk, slot
			}
		}
	}
	return relationWalk{query: query, input: slot.local}, slot
}

func matchStaticRelationStep(query *ast.CallExpr, before []ast.Stmt, assign *ast.AssignStmt, slot relationWalkSlot) (relationWalk, bool) {
	if assign.Op != "=" || assign.Atomic {
		return relationWalk{}, false
	}
	input := slot
	if len(before) == 1 {
		alias := walkBinding(before[0])
		if alias != nil && !alias.Mutable && alias.Name != slot.local && slot.matches(alias.Value) {
			input = relationWalkSlot{local: alias.Name}
			before = nil
		}
	}
	field, ok := assign.Value.(*ast.MemberExpr)
	if len(before) != 0 || !ok || !input.matches(field.Object) {
		return relationWalk{}, false
	}
	return relationWalk{query: query, edge: field.Field, input: slot.local, advance: field}, true
}

func matchChannelRelationWalk(allocation, seed, final ast.Stmt, loop *ast.ForStmt, functions map[string]*ast.FnDecl) (relationWalk, relationWalkSlot) {
	channel := walkBinding(allocation)
	tail := walkBinding(final)
	if channel == nil || channel.Mutable || channel.Name == loop.VarName || tail == nil ||
		tail.Name == channel.Name || !walkChannelReceive(tail.Value, channel.Name) ||
		loop.Body == nil || len(loop.Body.Stmts) < 2 {
		return relationWalk{}, relationWalkSlot{}
	}
	constructor, ok := channel.Value.(*ast.CallExpr)
	if !ok || !constructsChannel(constructor, functions, nil) || constructor.GetTypeTag() != "Channel" ||
		len(constructor.Args) != 1 || !positiveWalkCapacity(constructor.Args[0].Value) {
		return relationWalk{}, relationWalkSlot{}
	}
	query, _ := walkChannelSend(seed, channel.Name).(*ast.CallExpr)
	if query == nil {
		return relationWalk{}, relationWalkSlot{}
	}
	body := loop.Body.Stmts
	local := walkBinding(body[len(body)-2])
	field, _ := walkChannelSend(body[len(body)-1], channel.Name).(*ast.MemberExpr)
	if local == nil || local.Mutable || local.Name == channel.Name || field == nil ||
		walkIdent(field.Object) != local.Name || !walkChannelReceive(local.Value, channel.Name) ||
		!relationWalkGuards(body[:len(body)-2], channel.Name) {
		return relationWalk{}, relationWalkSlot{}
	}
	return relationWalk{
		query: query, edge: field.Field, input: channel.Name, advance: field, guarded: len(body) > 2,
	}, relationWalkSlot{local: tail.Name}
}

func relationWalkGuards(statements []ast.Stmt, input string) bool {
	for _, statement := range statements {
		guard, ok := statement.(*ast.IfStmt)
		if !ok || guard.Then == nil || len(guard.Then.Stmts) != 1 {
			return false
		}
		if relationWalkUses(guard.Condition, input) {
			return false
		}
		switch guard.Then.Stmts[0].(type) {
		case *ast.BreakStmt, *ast.ContinueStmt:
		default:
			return false
		}
	}
	return true
}

func runtimeRelationWalkCollection(collection ast.Expr, input string) bool {
	if collection == nil {
		return false
	}
	_, bounds := collection.(*ast.RangeExpr)
	return (bounds || collection.IsListType()) && !relationWalkUses(collection, input)
}

func relationWalkUses(expression ast.Expr, name string) bool {
	found := false
	ast.Visitor{Expr: func(value ast.Expr) {
		found = found || walkIdent(value) == name
	}}.WalkExpr(expression)
	return found
}

func positiveWalkCapacity(expr ast.Expr) bool {
	literal, ok := expr.(*ast.Literal)
	if !ok || literal.Kind != token.Int {
		return false
	}
	count, err := strconv.ParseInt(literal.Value, 10, 64)
	return err == nil && count > 0
}

func walkChannelReceive(expr ast.Expr, channel string) bool {
	read, ok := expr.(*ast.UnaryExpr)
	return ok && read.Op == "<-" && walkIdent(read.Value) == channel
}

func walkChannelSend(stmt ast.Stmt, channel string) ast.Expr {
	if value, ok := stmt.(*ast.ExprStmt); ok {
		if send, ok := value.Expr.(*ast.BinaryExpr); ok && send.Op == "<-" && walkIdent(send.Left) == channel {
			return send.Right
		}
	}
	return nil
}

func storedSelfEdge(model *ast.ModelDecl, name string) bool {
	field := modelField(model, name)
	return field != nil && field.Type != nil && field.Computed == nil &&
		!field.Type.IsList && field.Type.Name == model.Name
}

func (walk *relationWalk) matchTail(expr ast.Expr, slot relationWalkSlot, model *ast.ModelDecl, models map[string]*ast.ModelDecl) bool {
	if fallback, ok := expr.(*ast.ElvisExpr); ok {
		switch fallback.Right.(type) {
		case *ast.Literal:
		case *ast.Ident:
			if fallback.Right.IsListType() || models[fallback.Right.GetTypeTag()] != nil || walkIdent(fallback.Right) == slot.local {
				return false
			}
		default:
			return false
		}
		expr = fallback.Left
	}
	last, ok := expr.(*ast.MemberExpr)
	if !ok {
		return false
	}
	field := modelField(model, last.Field)
	if field == nil || field.Type == nil || field.Computed != nil || field.Type.IsList || models[field.Type.Name] != nil {
		return false
	}
	for cursor := last.Object; !slot.matches(cursor); {
		step, ok := cursor.(*ast.MemberExpr)
		if !ok || step.Field != walk.edge {
			return false
		}
		walk.suffix++
		cursor = step.Object
	}
	walk.leaf = last.Field
	return true
}

func (walk *relationWalk) matchCount(expr ast.Expr, prefix []ast.Stmt, params []*ast.ParamDecl) bool {
	if len(prefix) == 1 {
		binding := walkBinding(prefix[0])
		if binding == nil || binding.Mutable || walkIdent(expr) != binding.Name {
			return false
		}
		expr = binding.Value
	} else if len(prefix) != 0 {
		return false
	}
	if list, ok := expr.(*ast.ListExpr); ok {
		for _, item := range list.Items {
			if _, literal := item.(*ast.Literal); !literal {
				return false
			}
		}
		walk.steps = len(list.Items)
		return true
	}
	if name := walkIdent(expr); name != "" && len(prefix) == 0 {
		for _, param := range params {
			if param.Name == name && param.Type != nil && param.Type.IsList && !param.Type.Nullable {
				walk.parameter = name
				return true
			}
		}
	}
	return false
}

func (walk relationWalk) selection(bindings localBindings) string {
	count := strconv.Itoa(walk.steps)
	if walk.parameter != "" {
		count = "len(" + bindings.name(walk.parameter) + ")"
	}
	// Include the first over-limit edge so the resolver still diagnoses a
	// depth error, unless a null key ends the chain first.
	return fmt.Sprintf(`func() []*selection.Field {
	hops := %s
	hops += min(%d, int(^uint(0)>>1)-hops)
	if limit := max(0, MaxRelationDepth); hops > limit { hops = limit + 1 }
	path := make([]struct { field selection.Field; link [1]*selection.Field }, hops)
	fields := []*selection.Field{{Name: %q}}
	for i := range path {
		step := &path[i]
		step.field = selection.Field{Name: %q, Children: fields}
		step.link[0] = &step.field
		fields = step.link[:]
	}
	return fields
}()`, count, walk.suffix, walk.leaf, walk.edge)
}
