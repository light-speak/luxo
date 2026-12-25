package inferred

import (
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// PaginationPlan describes compile-time list lineage, never runtime provenance.
type PaginationPlan struct {
	Queries  []ast.Expr
	Owners   map[ast.Expr]ast.Expr
	Branches map[ast.Expr]bool
}

type pageValue struct {
	owner        ast.Expr
	queries      []ast.Expr
	opaque       ast.Expr
	object       *pageObject
	origins      builderOrigins
	bad          bool
	limited      bool
	ref          bool
	builderModel bool
	builder      bool
}

// Only ownership and query dependencies survive expression analysis. Avoid
// retaining every intermediate object and builder in the result index.
type pageLineage struct {
	expression ast.Expr
	owner      ast.Expr
	queries    []ast.Expr
}

// A regular closure returns to its caller. A when arm also joins the other
// arms at the expression, while a function return contributes to the plan.
type pageReturnTarget uint8

const (
	pageClosure pageReturnTarget = iota
	pageWhen
	pageFunction
)

type paginationAnalysis struct {
	models       map[string]*ast.ModelDecl
	functions    map[string]*ast.FnDecl
	scopes       []map[string]pageValue
	values       []pageLineage
	branches     map[ast.Expr]bool
	queries      []ast.Expr
	returns      []pageValue
	invalid      map[ast.Expr]token.Position
	path         builderPath
	iteration    builderLoop
	localScope   int
	localReturns []whenReturn
	active       map[string]bool
	depth        int
	returnTarget pageReturnTarget
}

// PlanPagination rejects database transforms whose final window cannot be
// derived safely. Explicitly constructed lists keep their memory pagination.
func PlanPagination(api *ast.ApiDecl, models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl) (*PaginationPlan, error) {
	if api == nil || api.Body == nil || !paginationDirective(api) {
		return nil, nil
	}
	p := paginationAnalysis{models: models, functions: functions}
	p.block(api.Body, p.parameters(api.Params), true, pageFunction)
	used := make(map[ast.Expr]bool)
	for _, value := range p.returns {
		for _, query := range value.queries {
			if pos, invalid := p.invalid[query]; invalid || value.bad {
				if !invalid {
					pos = query.GetPos()
				}
				return nil, fmt.Errorf("%s: cannot safely push down pagination; move filtering and ordering into the query / 无法安全下推分页；请将过滤和排序写入数据库查询", pos)
			}
			used[query] = true
		}
	}
	return p.plan(used), nil
}

func paginationDirective(api *ast.ApiDecl) bool {
	for _, directive := range api.Directives {
		if directive.Name == "paginate" {
			return true
		}
	}
	return false
}

func (p *paginationAnalysis) plan(used map[ast.Expr]bool) *PaginationPlan {
	if len(used) == 0 {
		return &PaginationPlan{}
	}
	plan := &PaginationPlan{Queries: make([]ast.Expr, 0, len(used)), Owners: make(map[ast.Expr]ast.Expr), Branches: make(map[ast.Expr]bool)}
	for _, query := range p.queries {
		if used[query] {
			plan.Queries = append(plan.Queries, query)
		}
	}
	for _, value := range p.values {
		for _, query := range value.queries {
			if used[query] {
				plan.Owners[value.expression] = value.owner
				plan.Branches[value.owner] = p.branches[value.owner]
				break
			}
		}
	}
	return plan
}

func (p *paginationAnalysis) lookup(name string) pageValue {
	for index := len(p.scopes) - 1; index >= 0; index-- {
		if value, found := p.scopes[index][name]; found {
			return value
		}
	}
	return pageValue{}
}

func (p *paginationAnalysis) block(body *ast.Block, bindings map[string]pageValue, last bool, target pageReturnTarget) pageValue {
	if body == nil {
		return pageValue{}
	}
	parentReturn := p.returnTarget
	p.returnTarget = target
	p.scopes = append(p.scopes, bindings)
	defer func() {
		p.scopes = p.scopes[:len(p.scopes)-1]
		p.returnTarget = parentReturn
	}()
	var result pageValue
	for index, statement := range body.Stmts {
		if expr, ok := statement.(*ast.ExprStmt); ok && last && index == len(body.Stmts)-1 {
			result = p.expression(expr.Expr)
			if target == pageFunction {
				p.returns = append(p.returns, result)
			}
			break
		}
		value, returned := p.statement(statement)
		if returned || p.path.exits {
			if len(p.scopes) == p.path.outer+1 {
				p.path.exits = true
			}
			return value
		}
	}
	return result
}

func (p *paginationAnalysis) conditionalBlock(body *ast.Block, bindings map[string]pageValue, last bool, target pageReturnTarget) pageValue {
	p.depth++
	defer func() { p.depth-- }()
	return p.block(body, bindings, last, target)
}

func (p *paginationAnalysis) statement(statement ast.Stmt) (pageValue, bool) {
	switch value := statement.(type) {
	case *ast.ValStmt:
		p.declaration(value)
	case *ast.AssignStmt:
		p.assignment(value)
	case *ast.ReturnStmt:
		result := p.expression(value.Value)
		if p.returnTarget == pageFunction {
			p.returns = append(p.returns, result)
		} else if p.returnTarget == pageWhen {
			p.localReturns = append(p.localReturns, whenReturn{path: p.snapshot(p.localScope), value: result})
		}
		return result, true
	case *ast.BreakStmt:
		p.iteration.breaks = append(p.iteration.breaks, p.snapshot(p.iteration.outer))
		return pageValue{}, true
	case *ast.ContinueStmt:
		p.iteration.continues = append(p.iteration.continues, p.snapshot(p.iteration.outer))
		return pageValue{}, true
	case *ast.IfStmt:
		p.consumeInput(value.Condition)
		parent := p.startPath()
		p.conditionalBlock(value.Then, nil, false, p.returnTarget)
		p.joinPath(p.endPath(parent))
	case *ast.ForStmt:
		p.consumeInput(value.Collection)
		p.loop(value, false)
	case *ast.ExprStmt:
		if member, ok := value.Expr.(*ast.MemberExpr); ok && builtin.IsDebugProperty(member) {
			p.expression(member)
		} else {
			p.consumeInput(value.Expr)
		}
	case *ast.ThrowStmt:
		p.expression(value.Error)
		return pageValue{}, true
	case *ast.EmitStmt:
		for _, argument := range value.Args {
			p.consumeInput(argument.Value)
		}
	}
	return pageValue{}, false
}

func (p *paginationAnalysis) declaration(statement *ast.ValStmt) {
	bindings := p.scopes[len(p.scopes)-1]
	if bindings == nil {
		bindings = make(map[string]pageValue)
		p.scopes[len(p.scopes)-1] = bindings
	}
	if len(statement.Names) == 0 {
		bindings[statement.Name] = p.bindObject(p.expression(statement.Value), statement.Type)
		return
	}
	if await, ok := statement.Value.(*ast.AwaitExpr); ok {
		p.destructureAwait(bindings, statement, await)
		return
	}
	p.bindScalarNames(bindings, statement, p.expression(statement.Value))
}

func (p *paginationAnalysis) bindScalarNames(bindings map[string]pageValue, statement *ast.ValStmt, value pageValue) {
	expected := statement.Type
	for _, name := range statement.Names {
		if name == "_" {
			continue
		}
		// Apply the initializer's declared representation once. Subsequent
		// names copy that value's slots or share its existing reference.
		value = p.bindObject(value, expected)
		bindings[name] = value
		expected = nil
	}
}

func (p *paginationAnalysis) destructureAwait(bindings map[string]pageValue, statement *ast.ValStmt, await *ast.AwaitExpr) {
	// Initializers must not see any of the destination bindings.
	var inline [4]pageValue
	values := inline[:0]
	p.visitAwaitResults(await.Body, func(expr ast.Expr) {
		value := p.consumeInput(expr)
		if len(values) < len(statement.Names) {
			values = append(values, p.awaitResult(value))
		}
	})
	if len(values) == 1 {
		p.bindScalarNames(bindings, statement, values[0])
		return
	}
	for index, value := range values {
		if name := statement.Names[index]; name != "_" {
			bindings[name] = value
		}
	}
}

func (p *paginationAnalysis) assignment(statement *ast.AssignStmt) {
	member, field := statement.Target.(*ast.MemberExpr)
	var base pageValue
	if field {
		base = p.expression(member.Object)
	}
	value := p.expression(statement.Value)
	if field && p.assignField(base, member, value, statement) {
		return
	}
	name, variable := statement.Target.(*ast.Ident)
	if !variable {
		p.consume(value, statement.Value)
		p.consume(p.expression(statement.Target), statement.Target)
		return
	}
	for index := len(p.scopes) - 1; index >= 0; index-- {
		if previous, found := p.scopes[index][name.Name]; found {
			if previous.builder && value.builder {
				p.bindBuilder(builderSlot{index, name.Name}, value.origins)
				return
			}
			if p.depth != 0 {
				p.consume(previous, statement.Target)
				p.consume(value, statement.Value)
				value = mergePageValues(previous, value)
				value.bad = true
			}
			expected := &ast.TypeRef{Name: name.GetTypeTag(), IsList: name.IsListType(), Nullable: name.IsNullable()}
			p.scopes[index][name.Name] = p.bindObject(value, expected)
			return
		}
	}
}

func (p *paginationAnalysis) consume(value pageValue, expression ast.Expr) {
	for _, query := range pageQueries(value) {
		p.invalidateQuery(query, expression.GetPos())
	}
}

func mergePageValues(left, right pageValue) pageValue {
	left, right = flattenPageObject(left), flattenPageObject(right)
	value := pageValue{owner: left.owner, builder: left.builder, origins: left.origins, bad: left.bad || right.bad, limited: left.limited || right.limited, opaque: left.opaque}
	if value.opaque == nil {
		value.opaque = right.opaque
	}
	if value.owner == nil {
		value.owner = right.owner
	}
	value.builder = value.builder || right.builder
	value.origins, _ = left.origins.union(right.origins)
	if len(left.queries) == 0 {
		value.queries = right.queries
		return value
	}
	if len(right.queries) == 0 {
		value.queries = left.queries
		return value
	}
	value.queries = slices.Clone(left.queries)
	for _, query := range right.queries {
		if !slices.Contains(value.queries, query) {
			value.queries = append(value.queries, query)
		}
	}
	return value
}

func (p *paginationAnalysis) builder(expr ast.Expr) pageValue {
	switch value := expr.(type) {
	case *ast.Ident:
		binding := p.lookup(value.Name)
		if binding.builder || len(binding.queries) != 0 {
			return binding
		}
		if p.models[value.Name] != nil {
			return pageValue{builder: true, builderModel: true}
		}
		name := strings.TrimSuffix(value.GetTypeTag(), "QueryBuilder")
		if strings.HasSuffix(value.GetTypeTag(), "QueryBuilder") && p.models[name] != nil {
			return pageValue{builder: true}
		}
	case *ast.CallExpr:
		if member, ok := value.Func.(*ast.MemberExpr); ok {
			base := p.builder(member.Object)
			if base.builderModel {
				base.origins.first = value
				base.builderModel = false
			}
			base.limited = base.limited || member.Field == "limit" || member.Field == "offset"
			return base
		}
	}
	return pageValue{}
}
