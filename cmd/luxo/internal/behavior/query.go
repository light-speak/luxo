package behavior

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type modelOperation struct {
	model, method string
	receiver      ast.Expr
	args          []*ast.NamedArg
}

func (w *walker) modelOperation(call *ast.CallExpr) modelOperation {
	switch fn := call.Func.(type) {
	case *ast.Ident:
		if w.local(fn.Name) >= 0 || w.lookup(w.functions, fn.Name) != "" || len(call.Args) == 0 {
			return modelOperation{}
		}
		model, ok := call.Args[0].Value.(*ast.Ident)
		if ok && w.local(model.Name) < 0 && ast.QueryReceiverModelName(model) == model.Name && w.models[model.Name] != nil {
			return modelOperation{model: model.Name, method: fn.Name, args: call.Args[1:]}
		}
	case *ast.MemberExpr:
		if !fn.DeclaredField && fn.Field != "let" {
			name := ast.QueryReceiverModelName(fn.Object)
			if w.models[name] != nil {
				return modelOperation{model: name, method: fn.Field, receiver: fn.Object, args: call.Args}
			}
		}
	}
	return modelOperation{}
}

func findMethod(name string) bool {
	return name == "find" || name == "findFirst" || name == "findMany"
}

// A builder can accumulate predicates without issuing SQL. Keep the source
// references visible, and connect executable filters to the consuming call.
type queryPlan struct {
	clauses         []Step
	limits, offsets []Step
	unknown         bool
}

type localBinding struct {
	name string
	plan *queryPlan
}

func (w *walker) local(name string) int {
	for index, binding := range slices.Backward(w.locals) {
		if binding.name == name {
			return index
		}
	}
	return -1
}

func (w *walker) bind(names ...string) {
	for _, name := range names {
		w.locals = append(w.locals, localBinding{name: name})
	}
}

func (w *walker) bindParams(params []*ast.ParamDecl) {
	for _, param := range params {
		w.bind(param.Name)
	}
}

func (w *walker) queryFor(expression ast.Expr) *queryPlan {
	if name, ok := expression.(*ast.Ident); ok {
		if index := w.local(name.Name); index >= 0 {
			return w.locals[index].plan
		}
	}
	return w.queries[expression]
}

func (w *walker) rememberQuery(call *ast.CallExpr, operation modelOperation) {
	plan := w.queryFor(operation.receiver)
	if plan == nil {
		plan = &queryPlan{unknown: operation.receiver != nil && operation.receiver.IsQueryBuilderType()}
	}
	w.step("query-plan", w.modelID(operation.model), operation.method, call.Pos)
	start := len(w.node.Steps)
	for _, argument := range operation.args {
		w.argument(operation.model, operation.method, argument)
	}
	w.captureClauses(plan, start, true)
	if w.queries == nil {
		w.queries = make(map[ast.Expr]*queryPlan)
	}
	w.queries[call] = plan
}

func (w *walker) captureClauses(plan *queryPlan, start int, referenceOnly bool) {
	for i := start; i < len(w.node.Steps); i++ {
		step := &w.node.Steps[i]
		switch step.Kind {
		case "filter", "column", "order":
			plan.clauses = append(plan.clauses, *step)
			if referenceOnly {
				step.Kind = "query-reference"
			}
		case "limit", "offset":
			w.captureWindow(plan, *step)
			if referenceOnly {
				step.Value = step.Kind + "(" + step.Value + ")"
				step.Kind = "query-reference"
			}
		}
	}
}

func (w *walker) consumeQuery(operation modelOperation, plan *queryPlan, ordered bool, pos token.Position) {
	if operation.receiver == nil || !operation.receiver.IsQueryBuilderType() {
		return
	}
	if plan == nil || plan.unknown {
		w.step("unknown", w.modelID(operation.model), "query builder provenance", pos)
	}
	if plan != nil {
		conditional := false
		for _, clause := range plan.clauses {
			if clause.Kind == "order" && !ordered {
				continue
			}
			if w.inside(clause.Within) {
				clause.Within = w.within
			} else {
				conditional = true
			}
			w.node.Steps = append(w.node.Steps, clause)
		}
		if conditional {
			w.step("unknown", w.modelID(operation.model), "query builder conditions depend on another control path", pos)
		}
		if w.consumeWindow(plan, operation) {
			w.step("unknown", w.modelID(operation.model), "query builder window depends on another control path", pos)
		}
	}
}

func (w *walker) inside(parent int) bool {
	return w.withinPath(w.within, parent)
}

func (w *walker) withinPath(child, parent int) bool {
	for child != 0 && child != parent {
		child = w.node.Steps[child-1].Within
	}
	return child == parent
}

func (w *walker) groupedQuery(plan *ast.GroupProjection, pos token.Position) {
	w.expression("query-input", plan.Input)
	for _, condition := range plan.Having {
		w.groupHaving(plan.Model, condition, pos)
	}
	w.operation(modelOperation{model: plan.Model, method: "groupBy", receiver: plan.Input}, pos)
	for _, key := range plan.Keys {
		w.step("column", w.fieldID(plan.Model, key), "group key", pos)
	}
	for _, column := range plan.Columns {
		if column.Aggregate != "" && column.Source != "" {
			w.step("column", w.fieldID(plan.Model, column.Source), column.Aggregate, pos)
		}
	}
}

func (w *walker) groupHaving(model string, condition *ast.GroupCondition, pos token.Position) {
	if condition.Left != nil {
		parent := w.within
		w.within = w.step("predicate-group", "", condition.Operator, pos) + 1
		w.groupHaving(model, condition.Left, pos)
		w.groupHaving(model, condition.Right, pos)
		w.within = parent
		return
	}
	w.expression("having-value", condition.Value)
	comparison := strings.TrimSpace(condition.Column.Aggregate + " " + condition.Operator)
	var target string
	if name := condition.Column.Source; name != "" {
		target = w.fieldID(model, name)
	}
	w.step("filter", target, comparison, condition.Value.GetPos())
}

func (w *walker) scopeDefinition(model *ast.ModelDecl, scope *ast.ScopeDecl) {
	w.bindParams(scope.Params)
	w.scopeModel = model
	w.expression("scope", scope.Expr)
	w.scopeClauses(model.Name, scope.Expr)
}

func (w *walker) scopeClauses(model string, expression ast.Expr) {
	if expression == nil {
		return
	}
	method, args, receiver, problem := inferred.ScopeQueryModifier(expression)
	if problem != "" {
		w.step("unknown", w.modelID(model), problem, expression.GetPos())
		return
	}
	w.scopeClauses(model, receiver)
	for _, arg := range args {
		w.argument(model, method, arg)
	}
}

func (b *builder) scopeID(model, name string) string {
	return "scope:" + b.owners[model] + "/" + model + "." + name
}

func (w *walker) eachScope(model string, visit func(*ast.ScopeDecl, string)) {
	if w.api == nil {
		return
	}
	for _, d := range w.api.Directives {
		if d.Name != "scope" {
			continue
		}
		subject := d.AuthSubject
		if auth := directive(w.api.Directives, "auth"); auth != nil {
			subject = auth.AuthSubject
		}
		for _, arg := range d.Args {
			name := inferred.ScopeApplicationName(arg)
			if name == "" || arg.Value.GetTypeTag() != model {
				continue
			}
			scopes := w.models[model].Scopes
			if index := slices.IndexFunc(scopes, func(scope *ast.ScopeDecl) bool { return scope.Name == name }); index >= 0 {
				visit(scopes[index], subject)
			}
		}
	}
}

func scopeHasOrder(scope *ast.ScopeDecl) bool {
	for expr := scope.Expr; expr != nil; {
		method, _, receiver, problem := inferred.ScopeQueryModifier(expr)
		if problem != "" {
			return false
		}
		if method == "orderBy" {
			return true
		}
		expr = receiver
	}
	return false
}

// Counting and existence never depend on row order. A scalar aggregate
// consumes ordering only when a window can change its input rows. Mutations
// use the same condition and also depend on the candidate rows' primary key.
func (w *walker) recordQueryOrder(model, method string, plan *queryPlan, pos token.Position) bool {
	switch method {
	case "count", "exists":
		return false
	case "update", "updateMany", "delete", "deleteMany":
		return w.recordMutationWindowKey(model, plan, pos)
	}
	if !scalarAggregate(method) {
		return true
	}
	// Semantic analysis rejects a window supplied by a scope on an aggregate.
	return plan != nil && (plan.unknown || len(plan.limits) > 0 ||
		slices.ContainsFunc(plan.offsets, func(offset Step) bool { return offset.Value != "0" }))
}

func (w *walker) applyScopes(model string, ordered bool, pos token.Position) {
	w.eachScope(model, func(scope *ast.ScopeDecl, subject string) {
		kind := "scope"
		if !ordered && scopeHasOrder(scope) {
			kind = "unordered-scope"
		}
		parent := w.step(kind, w.scopeID(model, scope.Name), scope.Name, pos)
		w.scopeClaims(w.result.ScopeForAPI(scope, w.api), subject, parent)
	})
}
