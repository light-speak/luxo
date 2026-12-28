package codegen

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
)

// Dependency metadata only exists during compilation. Generated requests retain
// typed variables and task groups, without runtime dependency maps or dispatch.
type awaitBatches struct {
	groups   [][]awaitTask
	levels   map[string]int
	refs     asyncCaptures
	aliases  map[int][]awaitBatchAlias
	effects  [][]awaitTaskEffects
	current  awaitTaskEffects
	accesses []awaitAccess
}

func (c *compiler) planAwaitBatches(statements []ast.Stmt, expressionsAreTasks bool) awaitBatches {
	writes, effects := c.awaitTaskWrites(statements, expressionsAreTasks)
	batches := awaitBatches{refs: asyncCaptures{trackWrites: writes != awaitNoWrites}}
	if writes != awaitNoWrites {
		if effects == nil && len(c.functions) != 0 {
			effects = c.awaitEffectSummaries()
		}
		batches.refs.objects = &awaitObjectCaptures{effects: effects}
	}
	return batches
}

type awaitBatchAlias struct {
	name   string
	source string
}

func (b *awaitBatches) add(c *compiler, declaration *ast.ValStmt) {
	level := b.level(declaration.Value, c)
	task := c.prepareAwaitDeclaration(declaration, b.capturePhase(), b.earlierEffects(level))
	b.enqueue(level, task)
	if len(declaration.Names) != 0 {
		b.addAliases(c, declaration.Names, level, task)
		return
	}
	b.bind(c, declaration.Name, task.varName, level, task.valueType)
}

func (b *awaitBatches) capturePhase() *awaitTaskEffects {
	if b.refs.trackWrites {
		return &b.current
	}
	return nil
}

func (b *awaitBatches) earlierEffects(level int) []awaitTaskEffects {
	if level < len(b.effects) {
		return b.effects[level]
	}
	return nil
}

func (b *awaitBatches) enqueue(level int, task awaitTask) {
	for len(b.groups) <= level {
		b.groups = append(b.groups, nil)
	}
	b.groups[level] = append(b.groups[level], task)
	if b.refs.trackWrites {
		for len(b.effects) <= level {
			b.effects = append(b.effects, nil)
		}
		b.effects[level] = append(b.effects[level], b.current)
	}
}

func (b *awaitBatches) addAliases(c *compiler, names []string, level int, task awaitTask) {
	if b.aliases == nil {
		b.aliases = make(map[int][]awaitBatchAlias)
	}
	for _, name := range names {
		if name == "_" {
			continue
		}
		alias := c.discardedBindingName()
		b.bind(c, name, alias, level, task.valueType)
		b.aliases[level] = append(b.aliases[level], awaitBatchAlias{name: alias, source: task.varName})
	}
}

func (b *awaitBatches) bind(c *compiler, name, destination string, level int, value valType) {
	if name == "_" {
		return
	}
	if b.levels == nil {
		b.levels = make(map[string]int)
	}
	b.levels[name] = level
	c.bindings[name] = destination
	c.vars[name] = value
}

func (b *awaitBatches) level(value ast.Expr, c *compiler) int {
	if b.refs.objects != nil {
		b.refs.objects.begin(c)
	}
	level := b.resultLevel(value, c.vars)
	if b.refs.trackWrites {
		b.current = b.captureEffects(c.bindings)
	}
	return level
}

func (b *awaitBatches) resultLevel(value ast.Expr, bindings map[string]valType) int {
	if len(b.levels) == 0 && !b.refs.trackWrites {
		return 0
	}
	if b.refs.shadow == nil {
		b.refs.shadow = make(map[string]int)
		b.refs.found = make(map[string]bool)
	}
	clear(b.refs.shadow)
	clear(b.refs.found)
	clear(b.refs.writes)
	b.refs.outer = bindings
	b.refs.expression(value)
	level := 0
	for name := range b.refs.found {
		if previous, ok := b.levels[name]; ok {
			level = max(level, previous+1)
		}
	}
	return level
}

type awaitScheduleGroup struct {
	hasTask, observable bool
}

// AwaitCanObserveScheduling reports whether a checked await can run a
// potentially effectful or fallible expression alongside another task.
// When resultExpressions is true, the block's expression statements provide
// results and run as tasks. Otherwise, they join the group before executing.
// Declarations are grouped by their dependencies in both forms.
func AwaitCanObserveScheduling(expr *ast.AwaitExpr, resultExpressions bool) bool {
	if expr == nil || expr.Body == nil || len(expr.Body.Stmts) < 2 {
		return false
	}
	var batches awaitBatches
	var bindings map[string]valType
	var groups []awaitScheduleGroup
	for _, statement := range expr.Body.Stmts {
		value, declaration := awaitScheduledExpression(statement, resultExpressions)
		if value == nil {
			groups = groups[:0]
			clear(batches.levels)
			clear(bindings)
			continue
		}
		level := batches.resultLevel(value, bindings)
		for len(groups) <= level {
			groups = append(groups, awaitScheduleGroup{})
		}
		group := &groups[level]
		observable := expressionNeedsOrderedEvaluation(value)
		if group.hasTask && (group.observable || observable) {
			return true
		}
		*group = awaitScheduleGroup{hasTask: true, observable: observable}
		if declaration == nil {
			continue
		}
		if bindings == nil {
			bindings = make(map[string]valType)
			batches.levels = make(map[string]int)
		}
		if len(declaration.Names) != 0 {
			for _, name := range declaration.Names {
				bindAwaitDependency(bindings, batches.levels, name, level)
			}
		} else {
			bindAwaitDependency(bindings, batches.levels, declaration.Name, level)
		}
	}
	return false
}

func awaitScheduledExpression(statement ast.Stmt, results bool) (ast.Expr, *ast.ValStmt) {
	switch s := statement.(type) {
	case *ast.ValStmt:
		return s.Value, s
	case *ast.ExprStmt:
		if results {
			return s.Expr, nil
		}
	}
	return nil, nil
}

func bindAwaitDependency(bindings map[string]valType, levels map[string]int, name string, level int) {
	if name != "_" {
		bindings[name] = valType{}
		levels[name] = level
	}
}

type awaitRegion struct {
	name   string
	object bool
}

type awaitAccess struct {
	region  awaitRegion
	root    string
	write   bool
	rebound bool
	inline  bool
}

type awaitTaskEffects struct {
	accesses       []awaitAccess
	cut            *awaitPhaseCut
	synchronizes   bool
	diagnostic     bool
	sendsOnChannel bool
	advancesPeer   bool
}

func (b *awaitBatches) captureEffects(bindings localBindings) awaitTaskEffects {
	objects := b.refs.objects
	start := len(b.accesses)
	accesses := slices.Grow(b.accesses, len(b.refs.found)+len(objects.access))
	for name := range b.refs.found {
		accesses = append(accesses, awaitAccess{
			region: awaitRegion{name: bindings.name(name)}, write: b.refs.writes[name],
			rebound: objects.rebound[name],
		})
	}
	for name, access := range objects.access {
		accesses = append(accesses, awaitAccess{
			region: awaitRegion{name: name, object: true}, root: bindings.name(access.root), write: access.write, inline: access.inline,
		})
	}
	b.accesses = accesses
	return awaitTaskEffects{
		accesses: accesses[start:], synchronizes: objects.synchronizes,
		diagnostic: objects.diagnostic, sendsOnChannel: objects.sendsOnChannel, advancesPeer: objects.advancesPeer,
	}
}

type awaitWriteMode uint8

const (
	awaitNoWrites awaitWriteMode = iota
	awaitBindingWrites
	awaitSharedWrites
)

// Without nested assignments ordinary awaits need only result dependencies.
// The lexical capture pass decides which of these assignments can reach a slot.
func (c *compiler) awaitTaskWrites(statements []ast.Stmt, expressionsAreTasks bool) (awaitWriteMode, *awaitFunctionEffects) {
	if len(statements) < 2 {
		return awaitNoWrites, nil
	}
	var effects *awaitFunctionEffects
	writes := awaitNoWrites
	visitor := ast.Visitor{Stmt: func(statement ast.Stmt) {
		if assignment, ok := statement.(*ast.AssignStmt); ok {
			switch target := assignment.Target.(type) {
			case *ast.MemberExpr:
				writes = awaitSharedWrites
			case *ast.Ident:
				if target.NarrowedTag {
					writes = awaitSharedWrites
				} else {
					writes = max(writes, awaitBindingWrites)
				}
			}
		}
	}, Expr: func(expr ast.Expr) {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return
		}
		if _, aliasWrite := c.awaitQueryAliasAccess(call); aliasWrite || awaitInstanceSaveReceiver(call, c.models) != nil {
			writes = awaitSharedWrites
		}
		function := awaitLocalFunction(call, c.functions)
		if function == nil || awaitReadOnlyReturn(function) {
			return
		}
		if effects == nil {
			effects = c.awaitEffectSummaries()
		}
		if effects.summary(function).writes {
			writes = awaitSharedWrites
		}
	}}
	for _, statement := range statements {
		switch statement.(type) {
		case *ast.ValStmt:
		case *ast.ExprStmt:
			if !expressionsAreTasks {
				continue
			}
		default:
			continue
		}
		ast.Walk(&ast.Block{Stmts: []ast.Stmt{statement}}, visitor)
		if writes == awaitSharedWrites && len(c.functions) == 0 {
			break
		}
	}
	return writes, effects
}

// Ordinary statements preserve source order and form barriers between groups.
func (b *awaitBatches) emit(c *compiler) {
	for level, group := range b.groups {
		var phases []awaitTaskPhase
		var pair awaitAliasPair
		if b.refs.trackWrites && len(group) > 1 {
			effects := b.effects[level]
			phases = c.planAwaitPhases(group, effects)
			if phases != nil {
				pair = awaitStableAliasPair(effects)
			}
		}
		c.emitAwaitGroupWithAliases(group, phases, pair)
		for _, alias := range b.aliases[level] {
			c.compileLocalAlias(alias.name, alias.source)
			c.write("_ = %s", c.bindings.name(alias.name))
		}
	}
	b.groups = b.groups[:0]
	clear(b.levels)
	clear(b.aliases)
	clear(b.effects)
	b.effects = b.effects[:0]
	clear(b.accesses)
	b.accesses = b.accesses[:0]
}
