package behavior

import (
	"slices"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func (w *walker) lookup(ids map[string]string, name string) string {
	if w.local(name) >= 0 {
		return ""
	}
	if id := ids[w.module+"/"+name]; id != "" {
		return id
	}
	return ids["common/"+name]
}

func (w *walker) reference(id *ast.Ident) {
	if target := w.lookup(w.globals, id.Name); target != "" {
		w.step("read", target, "", id.Pos)
	}
}

func (w *walker) call(e *ast.CallExpr) {
	if decl := e.ErrorConstructor; decl != nil {
		w.step("error", errorID(decl), "", e.Func.GetPos())
		w.callDefaults(decl.Fields, e.Args)
		return
	}
	if fn, ok := e.Func.(*ast.Ident); ok {
		if callee := w.lookup(w.functions, fn.Name); callee != "" {
			w.forgetPassedInstances(e.Args)
			w.step("call", callee, "", fn.Pos)
			w.callDefaults(w.functionDefaults[callee], e.Args)
			return
		}
	}
	w.tokenCallClock(e)
	operation := w.modelOperation(e)
	if operation.model != "" {
		if e.IsQueryBuilderType() {
			w.rememberQuery(e, operation)
		} else {
			w.operation(operation, e.Func.GetPos())
			if w.pagination != nil && slices.Contains(w.pagination.Queries, ast.Expr(e)) {
				w.step("pagination", w.modelID(operation.model), databasePagination, e.Func.GetPos())
			}
		}
		return
	}
	switch target := e.Func.(type) {
	case *ast.Ident:
		if target.Name == "raw" || target.Name == "sql" {
			w.step("unknown", "", "raw SQL", target.Pos)
		}
	case *ast.MemberExpr:
		if target.Field == "raw" && !target.DeclaredField && !target.Object.IsListType() {
			w.step("unknown", "", "raw SQL", target.Pos)
		}
	}
	w.runtimeCall(e)
}

func (w *walker) operation(operation modelOperation, pos token.Position) {
	model, op, args := operation.model, operation.method, operation.args
	m := w.models[model]
	var saved []instanceAssignment
	kind := "query"
	switch op {
	case "createMany":
		// The generated batch returns before preparing rows or issuing SQL.
		if rows, literal := args[0].Value.(*ast.ListExpr); literal && len(rows.Items) == 0 {
			w.step("query-reference", w.modelID(model), op, pos)
			return
		}
		w.step("unknown", w.modelID(model), "createMany row values and presence", pos)
	case "save":
		saved = w.prepareInstanceSave(m, operation.receiver)
		// The generated writer decides which fields changed at runtime.
		w.step("unknown", w.modelID(model), "save field set", pos)
	case "load":
		kind = "load"
	case "delete", "deleteMany":
		kind = "delete"
	}
	w.step(kind, w.modelID(model), op, pos)
	plan := w.queryFor(operation.receiver)
	ordered := w.recordQueryOrder(model, op, plan, pos)
	w.consumeQuery(operation, plan, ordered, pos)
	if op != "create" && op != "createMany" && op != "load" {
		w.applyScopes(model, ordered, pos)
	}
	w.generatedQueryEffects(m, op, args, pos)
	w.recordInstanceMutationKey(operation, m, pos)
	if op == "save" {
		w.instanceSaveEffects(m, saved, pos)
	}
	start := len(w.node.Steps)
	if (findMethod(op) || op == "load") && len(args) > 0 && args[0].Name == "" {
		w.step("filter", w.fieldID(model, inferred.PrimaryKeyName(m)), "key", pos)
	}
	for _, a := range args {
		w.argument(model, op, a)
	}
	if plan != nil && terminalAddsClauses(op) {
		w.captureClauses(plan, start, false)
	}
}

func (w *walker) recordInstanceMutationKey(operation modelOperation, model *ast.ModelDecl, pos token.Position) {
	if operation.receiver == nil || operation.receiver.IsQueryBuilderType() {
		return
	}
	switch operation.method {
	case "update", "delete", "save":
		// Checked calls with these receivers operate on an instance, so
		// codegen builds a predicate from the instance's declared key.
		if key := inferred.DeclaredPrimaryKeyField(model.Fields); key != nil {
			w.step("filter", w.fieldID(model.Name, key.Name), "instance primary key", pos)
		} else {
			w.step("unknown", w.modelID(model.Name), "instance primary key", pos)
		}
	}
}

func terminalAddsClauses(operation string) bool {
	switch operation {
	case "count", "exists", "updateMany", "deleteMany":
		return true
	default:
		return findMethod(operation)
	}
}

func queryPredicateArgument(operation, name string) bool {
	switch operation {
	case "where":
		return name == ""
	case "", "create", "load":
		return false
	}
	return name == "where"
}

func scalarAggregate(op string) bool {
	return op == "sum" || op == "min" || op == "avg" || op == "max"
}

func queryOrderArgument(operation, name string) bool {
	return operation == "orderBy" || findMethod(operation) && name == "order"
}

func predicateValue(value ast.Expr) (ast.Expr, string) {
	if lambda, ok := value.(*ast.LambdaExpr); ok {
		return lambda.SingleExpression()
	}
	return value, "it"
}

func (w *walker) argument(model, op string, a *ast.NamedArg) {
	switch {
	case queryPredicateArgument(op, a.Name):
		value, row := predicateValue(a.Value)
		w.predicateColumns(model, row, value, func(column ast.Expr, name string) {
			if name == "" {
				w.step("unknown", w.modelID(model), "where field", column.GetPos())
				return
			}
			w.step("filter", w.fieldID(model, name), "", column.GetPos())
		})
		return
	case queryOrderArgument(op, a.Name):
		w.queryOrder(model, a.Value)
		return
	}
	if bound := queryWindowArgument(op, a.Name); bound != "" {
		text := render{}
		text.expr(a.Value)
		i := w.step(bound, w.modelID(model), "", a.Value.GetPos())
		w.finish(i, &text)
		return
	}
	if op == "groupBy" || op == "select" || scalarAggregate(op) {
		w.queryField(model, op, a.Value)
		return
	}
	kind := fieldArgumentKind(op, a.Name)
	if kind == "" {
		return
	}
	if !w.hasField(model, a.Name) {
		w.step("unknown", w.modelID(model), op+" field", a.Value.GetPos())
		return
	}
	text := render{}
	text.expr(a.Value)
	i := w.step(kind, w.fieldID(model, a.Name), "", a.Value.GetPos())
	w.finish(i, &text)
	if kind == "create" || kind == "write" {
		w.fieldPreparation(model, declaredField(w.models[model], a.Name), a.Value, i)
	}
}

func fieldArgumentKind(operation, name string) string {
	switch operation {
	case "where":
		return "filter"
	case "find", "findFirst", "findMany":
		if name != "" && name != "limit" && name != "offset" {
			return "filter"
		}
	case "load":
		if name != "" {
			return "filter"
		}
	case "create":
		return "create"
	case "update", "updateMany":
		return "write"
	}
	return ""
}

func (w *walker) queryField(model, op string, e ast.Expr) {
	expression, row := e, "it"
	if lambda, ok := expression.(*ast.LambdaExpr); ok {
		expression, row = lambda.SingleExpression()
	}
	var name string
	switch v := expression.(type) {
	case *ast.Ident:
		name = v.Name
	case *ast.MemberExpr:
		if obj, ok := v.Object.(*ast.Ident); ok && obj.Name == row {
			name = v.Field
		}
	}
	if w.hasField(model, name) {
		w.step("column", w.fieldID(model, name), op, e.GetPos())
	} else {
		w.step("unknown", w.modelID(model), op+" column", e.GetPos())
	}
}

func (w *walker) queryOrder(model string, expression ast.Expr) {
	name, descending, alternate := inferred.ParseOrderExpression(expression)
	if alternate != "" {
		candidate, found := w.catalog.Models[model].Fields[name]
		if !found || candidate.Role() == wire.Relation || candidate.Role() == wire.Computed {
			name, descending = alternate, false
		}
	}
	if !w.hasField(model, name) {
		w.step("unknown", w.modelID(model), "order column", expression.GetPos())
		return
	}
	w.step("order", w.fieldID(model, name), orderDirection(descending), expression.GetPos())
}

func orderDirection(descending bool) string {
	if descending {
		return "desc"
	}
	return "asc"
}

// Predicate comparisons bind the left operand to a row. On the right a
// same-named parameter is a value, not a second reference to the column.
func (w *walker) predicateColumns(model, row string, e ast.Expr, visit func(ast.Expr, string)) {
	switch v := e.(type) {
	case *ast.BinaryExpr:
		switch v.Op {
		case "&&", "||":
			w.predicateColumns(model, row, v.Left, visit)
			w.predicateColumns(model, row, v.Right, visit)
		case "==", "!=", "<", "<=", ">", ">=", "in":
			w.predicateColumns(model, row, v.Left, visit)
		}
	case *ast.UnaryExpr:
		if v.Op == "!" {
			w.predicateColumns(model, row, v.Value, visit)
		}
	case *ast.CallExpr:
		if f, ok := v.Func.(*ast.MemberExpr); ok {
			switch f.Field {
			case "contains", "startsWith", "endsWith":
				w.predicateColumns(model, row, f.Object, visit)
			}
		}
	case *ast.MemberExpr, *ast.Ident:
		name := inferred.PredicateField(e, row)
		if name == "" {
			return
		}
		if w.hasField(model, name) {
			visit(e, name)
		} else if t := w.types[model]; t != nil && t.LookupField(name) != nil {
			// A partial view can lose a checked column. A boolean caller
			// variable, on the other hand, is not a model dependency.
			visit(e, "")
		}
	}
}
