package codegen

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

// Resolve names with the emitter's lexical dependency walk. A declaration
// introduces a task. Only tasks that use its result have to wait for it.
func loadAwaitLevels(statements []ast.Stmt) ([]int, int, map[string]int) {
	var plan awaitBatches
	var lexical compiler
	var levels []int
	var future map[string]int
	count := 1
	for i, stmt := range statements {
		decl, binding := stmt.(*ast.ValStmt)
		level := 0
		if len(plan.levels) != 0 {
			var value ast.Expr
			if binding {
				value = decl.Value
			} else {
				value = stmt.(*ast.ExprStmt).Expr
			}
			if level = plan.level(value, &lexical); level != 0 {
				if levels == nil {
					levels = make([]int, len(statements))
				}
				levels[i] = level
				count = max(count, level+1)
			}
		}
		if binding && (i+1 < len(statements) || level+1 < count) {
			for _, name := range loadDeclarationNames(decl) {
				if name == "_" {
					continue
				}
				if plan.levels == nil {
					plan.levels = make(map[string]int)
					lexical.vars = make(map[string]valType)
				}
				plan.levels[name] = level
				lexical.vars[name] = valType{}
				if level+1 < count {
					// Reuse the binding table to detect a later declaration
					// shadowing an earlier use. Ordered batches skip this walk.
					future = plan.levels
				}
			}
		}
	}
	return levels, count, future
}

func loadDeclarationNames(decl *ast.ValStmt) []string {
	if len(decl.Names) != 0 {
		return decl.Names
	}
	return []string{decl.Name}
}

// Levels join in dependency order. Tuple slots and the visibility of local
// names still follow source order, even when a later task can start sooner.
type loadAwaitLevel struct {
	body    ast.Block
	results []int
	shadows loadAwaitShadows
	locals  map[string][]loadOrigin
}

// While evaluating an earlier initializer and capturing it for replay,
// hide the same later declarations, even if they have already finished.
type loadAwaitShadows map[int][]loadAwaitShadow

type loadAwaitShadow struct {
	level *loadAwaitLevel
	name  string
	saved []loadOrigin
}

func (shadows loadAwaitShadows) hide(index int) {
	bindings := shadows[index]
	for i := range bindings {
		s := &bindings[i]
		s.saved = s.level.locals[s.name]
		delete(s.level.locals, s.name)
	}
}

func (shadows loadAwaitShadows) reveal(index int) {
	for _, s := range slices.Backward(shadows[index]) {
		s.level.locals[s.name] = s.saved
	}
}

// Only actual references need masks. Independent declarations after
// a long dependency chain do not form a task-by-name cross product.
func (group *loadAwaitLevel) captureShadows(groups []loadAwaitLevel, level int, future map[string]int, stmt ast.Stmt) {
	index := len(group.body.Stmts)
	ast.WalkExprs(&ast.Block{Stmts: []ast.Stmt{stmt}}, func(expr ast.Expr) {
		id, ok := expr.(*ast.Ident)
		if !ok {
			return
		}
		if earlier, pending := future[id.Name]; pending && earlier < level {
			if group.shadows == nil {
				group.shadows = make(loadAwaitShadows)
			}
			group.shadows[index] = append(group.shadows[index], loadAwaitShadow{level: &groups[earlier], name: id.Name})
		}
	})
}

func groupAwaitLevels(statements []ast.Stmt, levels []int, count, offset int, future map[string]int) ([]loadAwaitLevel, int) {
	groups := make([]loadAwaitLevel, count)
	for i, stmt := range statements {
		group := &groups[levels[i]]
		if len(future) != 0 && levels[i] > 0 {
			group.captureShadows(groups, levels[i], future, stmt)
		}
		group.body.Stmts = append(group.body.Stmts, stmt)
		if decl, ok := stmt.(*ast.ValStmt); ok {
			for _, name := range loadDeclarationNames(decl) {
				delete(future, name)
			}
		} else if stmt.(*ast.ExprStmt).Expr != nil {
			group.results = append(group.results, offset)
			offset++
		}
	}
	return groups, offset
}

func (a *loadDemandAnalysis) awaitTasks(body *ast.Block, results []loadAwaitResult, public, collect bool) ([]loadAwaitResult, []loadOrigin) {
	if len(body.Stmts) < 2 || !a.objectStorage || !a.storageWrites {
		return a.awaitBatch(body, results, public, collect, nil)
	}
	levels, count, future := loadAwaitLevels(body.Stmts)
	if levels == nil {
		return a.awaitBatch(body, results, public, collect, nil)
	}
	groups, size := groupAwaitLevels(body.Stmts, levels, count, len(results), future)
	results = slices.Grow(results, size-len(results))[:size]
	var returned []loadOrigin
	for i := range groups {
		part := &groups[i]
		bindings, flow := a.awaitBatch(&part.body, nil, public, collect, part)
		for index, slot := range part.results {
			results[slot] = bindings[index]
		}
		returned = append(returned, flow...)
	}
	return results, returned
}

// A reader and writer sharing a model binding or its pointer map that
// model's accesses to equal or unknown pointers. Neither can bypass the
// emitter's prerequisite through the distinct-pointer branch.
func (a *loadDemandAnalysis) awaitReadersPrecedeWriter(statements []ast.Stmt) bool {
	writer, local := a.awaitModelCall(awaitProjectionTaskValue(statements[len(statements)-1]))
	if writer == nil {
		return false
	}
	var effects *awaitFunctionEffects
	model := local.GetTypeTag()
	for _, statement := range statements[:len(statements)-1] {
		value := awaitProjectionTaskValue(statement)
		if _, literal := value.(*ast.Literal); literal {
			continue
		}
		reader, binding := a.awaitModelCall(value)
		if reader == nil || !a.sameAwaitModelBinding(binding, local) {
			return false
		}
		if effects == nil {
			types := a.awaitTypes
			c := compiler{generator: types.generator, models: a.models, functions: a.functions, enums: types.enums}
			effects = c.awaitEffectSummaries()
		}
		read := effects.summary(reader)
		if read.writes || read.advancesPeer || !awaitPublishesPhase(awaitPhaseCut{}, read.synchronizes, read.diagnostic) {
			return false
		}
		if _, accesses := read.regions[model]; !accesses {
			return false
		}
	}
	return effects != nil && effects.summary(writer).regions[model].write
}

func (a *loadDemandAnalysis) sameAwaitModelBinding(left, right *ast.Ident) bool {
	if left.GetTypeTag() != right.GetTypeTag() {
		return false
	}
	if left.Name == right.Name {
		return true
	}
	// An analysis object can also represent two local model values whose
	// slots were copied. Model parameters are passed by pointer.
	if !a.awaitModelParameter(left.Name) && !a.awaitModelParameter(right.Name) {
		return false
	}
	first, _ := a.lookup(left.Name)
	if len(first) != 1 || first[0].demand.object == nil {
		return false
	}
	second, _ := a.lookup(right.Name)
	return len(second) == 1 && first[0].demand.object == second[0].demand.object
}

func (a *loadDemandAnalysis) awaitModelParameter(name string) bool {
	calls := a.writebacks.calls
	if calls == nil || calls.current == nil || calls.current.fn == nil {
		return false
	}
	for index := len(a.scopes) - 1; index > 0; index-- {
		if _, shadowed := a.scopes[index][name]; shadowed {
			return false
		}
	}
	for _, parameter := range calls.current.fn.Params {
		if parameter.Name == name {
			return true
		}
	}
	return false
}

func awaitProjectionTaskValue(statement ast.Stmt) ast.Expr {
	switch stmt := statement.(type) {
	case *ast.ExprStmt:
		return stmt.Expr
	case *ast.ValStmt:
		return stmt.Value
	}
	return nil
}

func (a *loadDemandAnalysis) awaitModelCall(value ast.Expr) (*ast.FnDecl, *ast.Ident) {
	call, ok := value.(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	fn := awaitLocalFunction(call, a.functions)
	if fn == nil || len(call.Args) != len(fn.Params) {
		return nil, nil
	}
	var target *ast.Ident
	position := 0
	for _, argument := range call.Args {
		param := awaitParameter(fn.Params, argument.Name, &position)
		if param == nil || param.Type == nil || param.Spread || param.Type.Name == "Channel" {
			return nil, nil
		}
		ident, identifier := argument.Value.(*ast.Ident)
		if _, literal := argument.Value.(*ast.Literal); !identifier && !literal {
			return nil, nil
		}
		if a.models[param.Type.Name] == nil {
			continue
		}
		if target != nil || !identifier || param.Type.IsList || ident.GetTypeTag() != param.Type.Name {
			return nil, nil
		}
		target = ident
	}
	if target == nil {
		return nil, nil
	}
	return fn, target
}
