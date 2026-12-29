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
