package behavior

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/token"
)

const databasePagination = "PageWithCount(page, pageSize)"

// A window modifies the receiver in place. A later unconditional write
// replaces earlier values of the same bound, including branch-local writes.
func (w *walker) captureWindow(plan *queryPlan, step Step) {
	bounds := &plan.limits
	if step.Kind == "offset" {
		bounds = &plan.offsets
	}
	*bounds = slices.DeleteFunc(*bounds, func(previous Step) bool {
		return w.withinPath(previous.Within, step.Within)
	})
	*bounds = append(*bounds, step)
}

func queryWindowArgument(operation, name string) string {
	if name == "" && (operation == "limit" || operation == "offset") {
		return operation
	}
	if findMethod(operation) && (name == "limit" || name == "offset") {
		return name
	}
	return ""
}

func (w *walker) consumeWindow(plan *queryPlan, operation modelOperation) bool {
	limits, offsets := plan.limits, plan.offsets
	// Named find bounds mutate the builder before the terminal read. The
	// argument is emitted once at that call and remembered for later calls.
	for _, argument := range operation.args {
		switch queryWindowArgument(operation.method, argument.Name) {
		case "limit":
			limits = nil
		case "offset":
			offsets = nil
		}
	}
	conditionalLimit := w.replayBounds(limits)
	conditionalOffset := w.replayBounds(offsets)
	return conditionalLimit || conditionalOffset
}

func (w *walker) replayBounds(steps []Step) bool {
	conditional := false
	for _, step := range w.effectiveBounds(steps) {
		if w.inside(step.Within) {
			step.Within = w.within
		} else {
			conditional = true
		}
		w.node.Steps = append(w.node.Steps, step)
	}
	return conditional
}

func (w *walker) effectiveBounds(steps []Step) []Step {
	for index, step := range slices.Backward(steps) {
		if w.inside(step.Within) {
			return steps[index:]
		}
	}
	return steps
}

func (w *walker) recordMutationWindowKey(model string, plan *queryPlan, pos token.Position) bool {
	if !w.mutationMayUseWindow(model, plan) {
		return false
	}
	key := inferred.DeclaredPrimaryKeyField(w.models[model].Fields)
	if key == nil {
		return false
	}
	w.step("column", w.fieldID(model, key.Name), "primary key when applying a mutation window", pos)
	return true
}

func (w *walker) mutationMayUseWindow(model string, plan *queryPlan) bool {
	canSelect := func(bound Step) bool { return mutationBoundCanSelect(bound.Value) }
	if plan != nil && (plan.unknown ||
		slices.ContainsFunc(w.effectiveBounds(plan.limits), canSelect) ||
		slices.ContainsFunc(w.effectiveBounds(plan.offsets), canSelect)) {
		return true
	}
	hasWindow := false
	w.eachScope(model, func(scope *ast.ScopeDecl, _ string) {
		hasWindow = hasWindow || scopeMayUseMutationWindow(scope)
	})
	return hasWindow
}

func scopeMayUseMutationWindow(scope *ast.ScopeDecl) bool {
	for expression := scope.Expr; expression != nil; {
		method, args, receiver, problem := inferred.ScopeQueryModifier(expression)
		if problem != "" {
			return false
		}
		if method == "limit" || method == "offset" {
			text := render{}
			text.expr(args[0].Value)
			if mutationBoundCanSelect(text.String()) {
				return true
			}
		}
		expression = receiver
	}
	return false
}

func mutationBoundCanSelect(value string) bool {
	if operand, negative := strings.CutPrefix(value, "-("); negative {
		if literal, closed := strings.CutSuffix(operand, ")"); closed {
			value = "-" + literal
		}
	}
	// A runtime value can select rows even when it can also be zero or invalid.
	constant, err := strconv.ParseInt(value, 10, 64)
	return err != nil || constant > 0
}

func (w *walker) planPagination(api *ast.ApiDecl) {
	if api.Body == nil || directive(api.Directives, "paginate") == nil {
		return
	}
	plan, err := inferred.PlanPagination(api, w.models, w.localFunctions())
	if err != nil {
		w.step("unknown", "", "database pagination", api.Pos)
		return
	}
	w.pagedQueries = plan.Queries
}

// Function tables belong to a single graph build. In particular they must
// not cross the boundary between the two snapshots of a version comparison.
type moduleFunctions struct {
	named map[string]*ast.FnDecl
	loads *codegen.RelationLoadInputs
	ready bool
}

func (b *builder) indexFunctions() {
	b.functionViews = make(map[string]*moduleFunctions)
	for _, file := range b.files {
		if len(file.Functions) == 0 {
			continue
		}
		module := moduleName(file.Name)
		view := b.functionViews[module]
		if view == nil {
			view = &moduleFunctions{named: make(map[string]*ast.FnDecl, len(file.Functions))}
			b.functionViews[module] = view
		}
		for _, fn := range file.Functions {
			view.named[fn.Name] = fn
		}
	}
}

func (w *walker) functionView() *moduleFunctions {
	if w.functionViews == nil {
		w.indexFunctions()
	}
	view := w.functionViews[w.module]
	if view == nil {
		view = &moduleFunctions{}
		w.functionViews[w.module] = view
	}
	if view.ready {
		return view
	}
	view.ready = true
	if common := w.functionViews["common"]; common != nil && common != view {
		if view.named == nil {
			view.named = common.named
		} else {
			for name, fn := range common.named {
				if view.named[name] == nil {
					view.named[name] = fn
				}
			}
		}
	}
	return view
}

func (w *walker) localFunctions() map[string]*ast.FnDecl {
	return w.functionView().named
}

func (w *walker) relationLoadInputs() *codegen.RelationLoadInputs {
	view := w.functionView()
	if view.loads == nil {
		view.loads = codegen.NewRelationLoadInputs(w.models, view.named)
	}
	return view.loads
}
