package sourcecontext

import (
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func (a *analysis) scan(node *callable) {
	var assigned, filtered map[ast.Expr]bool
	var invoked *ast.MemberExpr
	ast.Walk(node.body, ast.Visitor{
		Stmt: func(statement ast.Stmt) {
			if assignment, ok := statement.(*ast.AssignStmt); ok {
				if member, ok := assignment.Target.(*ast.MemberExpr); ok && a.memberField(member) {
					if assigned == nil {
						assigned = make(map[ast.Expr]bool)
					}
					assigned[member] = assignment.Op != "="
				}
			}
		},
		Expr: func(expression ast.Expr) {
			switch item := expression.(type) {
			case *ast.CallExpr:
				// The visitor walks the callee immediately after the call.
				invoked, _ = item.Func.(*ast.MemberExpr)
				a.scanCall(node, item, &filtered)
			case *ast.MemberExpr:
				if filtered[item] || (item == invoked && !item.DeclaredField) || !a.memberField(item) {
					return
				}
				compound, write := assigned[item]
				if write {
					a.site(node, item.Pos, "write", false)
				}
				if !write || compound {
					a.site(node, item.Pos, "read", false)
				}
			case *ast.ObjectExpr:
				if a.hasField(a.valueType(item)) {
					a.scanSetters(node, item.Fields, false)
				}
			}
		},
	})
}

func (a *analysis) valueType(expression ast.Expr) *semantic.ResolvedType {
	if typ := a.result.GenericExprTypes[expression]; typ != nil {
		return typ
	}
	return a.result.Types[expression.GetTypeTag()]
}

func (a *analysis) hasField(typ *semantic.ResolvedType) bool {
	if typ == nil {
		return false
	}
	// A query about an inherited field through one derived model must not
	// include siblings. A query about the declaring model can include its users.
	if typ.Name != a.owner.Name && a.owner.Fields[a.field.Name] != a.field {
		return false
	}
	field := typ.LookupField(a.field.Name)
	return field == a.field || field != nil && field.Pos.File != "" && field.Pos == a.field.Pos
}

func (a *analysis) memberField(member *ast.MemberExpr) bool {
	if member.Field != a.field.Name {
		return false
	}
	receiver := a.valueType(member.Object)
	if !a.hasField(receiver) {
		return false
	}
	if member.DeclaredField {
		return true
	}
	return a.modelFieldInValuePosition(member, receiver)
}

// A query method name such as count can also be a declared model field. For
// an uncalled member, codegen emits a field access even when the checker gave
// the member the query method's type. Require the remaining evidence to agree.
func (a *analysis) modelFieldInValuePosition(member *ast.MemberExpr, receiver *semantic.ResolvedType) bool {
	if receiver.Kind != semantic.TypeModel || a.queryModel(member.Object) != receiver {
		return false
	}
	if identifier, ok := member.Object.(*ast.Ident); ok && identifier.Name == receiver.Name {
		// The nominal tag cannot distinguish a model type from a same-named local.
		a.usage.Incomplete = true
		return false
	}
	typ := receiver.LookupField(member.Field).Type
	if typ == nil || member.GetTypeTag() != typ.Name || member.IsListType() != typ.IsList || member.ValueNullable != typ.Nullable {
		a.usage.Incomplete = true
		return false
	}
	return true
}

func (a *analysis) scanCall(node *callable, call *ast.CallExpr, filtered *map[ast.Expr]bool) {
	switch target := call.Func.(type) {
	case *ast.Ident:
		if a.functionCall(target, node) || len(call.Args) == 0 {
			return
		}
		first, ok := call.Args[0].Value.(*ast.Ident)
		if !ok || first.Name != first.GetTypeTag() {
			return
		}
		if symbol := a.result.Scope.LookupReadOnly(first.Name); symbol != nil && symbol.Kind == semantic.SymModel && a.hasField(symbol.Type) {
			a.scanQuery(node, target.Name, call.Args[1:], filtered)
		}
	case *ast.MemberExpr:
		if !target.DeclaredField && a.hasField(a.queryModel(target.Object)) {
			a.scanQuery(node, target.Field, call.Args, filtered)
		}
	}
}

func (a *analysis) queryModel(receiver ast.Expr) *semantic.ResolvedType {
	if !receiver.IsModelType() || receiver.IsListType() {
		return nil
	}
	name := receiver.GetTypeTag()
	direct := a.result.Types[name]
	// The compiler tags typed query builders with their model's nominal name
	// plus QueryBuilder. A colliding declared model cannot be distinguished
	// from a builder by that metadata alone.
	builder := a.result.Types[strings.TrimSuffix(name, "QueryBuilder")]
	if direct != nil && builder != nil && direct != builder && direct.Kind == semantic.TypeModel && builder.Kind == semantic.TypeModel {
		if a.hasField(direct) || a.hasField(builder) {
			a.usage.Incomplete = true
		}
		return nil
	}
	if direct != nil && direct.Kind == semantic.TypeModel {
		return direct
	}
	if builder != nil && builder.Kind == semantic.TypeModel {
		return builder
	}
	return nil
}

func (a *analysis) scanQuery(node *callable, operation string, args []*ast.NamedArg, filtered *map[ast.Expr]bool) {
	switch operation {
	case "create":
		a.scanSetters(node, args, false)
	case "update", "updateMany", "upsert":
		a.scanSetters(node, args, true)
		a.scanNamedPredicate(node, args, filtered)
	case "where":
		for _, arg := range args {
			if arg.Name == "" {
				a.scanPredicate(node, arg.Value, filtered)
			} else if arg.Name == a.field.Name {
				a.site(node, arg.Value.GetPos(), "filter", true)
			}
		}
	case "find", "findFirst", "findMany", "count", "exists", "delete", "deleteMany", "paginate":
		a.scanNamedPredicate(node, args, filtered)
	case "raw", "save", "createMany", "orderBy", "select", "groupBy", "aggregate", "sum", "avg", "min", "max":
		a.usage.Incomplete = true
	}
}

func (a *analysis) scanSetters(node *callable, args []*ast.NamedArg, hasPredicate bool) {
	for _, arg := range args {
		if arg.Name == a.field.Name && (!hasPredicate || arg.Name != "where") {
			a.site(node, arg.Value.GetPos(), "write", true)
		}
	}
}

func (a *analysis) scanNamedPredicate(node *callable, args []*ast.NamedArg, filtered *map[ast.Expr]bool) {
	for _, arg := range args {
		if arg.Name == "where" {
			a.scanPredicate(node, arg.Value, filtered)
		}
	}
}

func (a *analysis) scanPredicate(node *callable, expression ast.Expr, filtered *map[ast.Expr]bool) {
	row := "it"
	if lambda, ok := expression.(*ast.LambdaExpr); ok {
		expression, row = lambda.SingleExpression()
		if expression == nil {
			a.usage.Incomplete = true
			return
		}
	}
	a.scanPredicateExpression(node, expression, row, filtered)
}

func (a *analysis) scanPredicateExpression(node *callable, expression ast.Expr, row string, filtered *map[ast.Expr]bool) {
	switch item := expression.(type) {
	case *ast.BinaryExpr:
		if item.Op == "&&" || item.Op == "||" {
			a.scanPredicateExpression(node, item.Left, row, filtered)
			a.scanPredicateExpression(node, item.Right, row, filtered)
		} else {
			a.scanPredicateField(node, item.Left, row, filtered)
		}
	case *ast.UnaryExpr:
		if item.Op == "!" {
			a.scanPredicateExpression(node, item.Value, row, filtered)
		}
	case *ast.CallExpr:
		if member, ok := item.Func.(*ast.MemberExpr); ok {
			switch member.Field {
			case "contains", "startsWith", "endsWith":
				a.scanPredicateField(node, member.Object, row, filtered)
			}
		}
	default:
		a.scanPredicateField(node, expression, row, filtered)
	}
}

// Checked predicates bind the comparison's left side to the model scope;
// the bound value on its right side belongs to the caller's lexical scope.
func (a *analysis) scanPredicateField(node *callable, expression ast.Expr, row string, filtered *map[ast.Expr]bool) {
	switch field := expression.(type) {
	case *ast.Ident:
		if field.Name == row || field.Name != a.field.Name || field.GetTypeTag() == "" {
			return
		}
	case *ast.MemberExpr:
		receiver, ok := field.Object.(*ast.Ident)
		if !ok || receiver.Name != row || !a.memberField(field) {
			return
		}
		if *filtered == nil {
			*filtered = make(map[ast.Expr]bool)
		}
		(*filtered)[field] = true
	default:
		return
	}
	a.site(node, expression.GetPos(), "filter", false)
}
