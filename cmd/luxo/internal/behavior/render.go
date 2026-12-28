package behavior

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/token"
)

// Render the AST, not source lines. Parenthesize operator nodes to preserve
// grouping. Keep literal contents out of exported text, including templates.
type render struct {
	strings.Builder
	omitted strings.Builder
	w       *walker
	columns []*ast.Ident
}

func (t *render) expr(expr ast.Expr) {
	switch e := expr.(type) {
	case *ast.Literal:
		if e.Kind == token.String {
			t.WriteString("<string>")
			t.omitted.WriteString(strconv.Quote(e.Value))
		} else {
			t.WriteString(e.Value)
		}
	case *ast.Ident:
		t.WriteString(e.Name)
		if t.w != nil && e.Name != t.w.row && !slices.Contains(t.columns, e) {
			t.w.reference(e)
		}
	case *ast.MemberExpr:
		t.member(e)
		if t.w != nil && e.DeclaredField && !t.isPredicateRow(e.Object) {
			if t.w.models[e.Object.GetTypeTag()] != nil {
				t.w.step("read", t.w.fieldID(e.Object.GetTypeTag(), e.Field), "", e.Pos)
			} else if t.w.bodyAuth != nil {
				t.w.bodyClaim(e)
			}
		}
	case *ast.CallExpr:
		t.call(e)
	case *ast.BinaryExpr:
		t.pair(e.Left, e.Op, e.Right)
	case *ast.ElvisExpr:
		t.pair(e.Left, "?:", e.Right)
	case *ast.RangeExpr:
		t.pair(e.Start, "..", e.End)
	case *ast.UnaryExpr:
		t.WriteString(e.Op + "(")
		t.expr(e.Value)
		t.WriteByte(')')
	case *ast.ListExpr:
		t.list("[", e.Items, "]")
	case *ast.TemplateString:
		t.list("template(", e.Parts, ")")
	case *ast.ObjectExpr:
		t.WriteString(e.TypeName + "{}")
		t.arguments(e.Fields)
	case *ast.YieldExpr:
		t.WriteString("yield ")
		t.expr(e.Value)
	default:
		t.blockExpr(expr)
	}
}

func (t *render) pair(left ast.Expr, op string, right ast.Expr) {
	t.WriteByte('(')
	t.expr(left)
	t.WriteString(" " + op + " ")
	t.expr(right)
	t.WriteByte(')')
}

func (t *render) member(e *ast.MemberExpr) {
	t.expr(e.Object)
	if e.SafeCall {
		t.WriteByte('?')
	}
	t.WriteByte('.')
	t.WriteString(e.Field)
}

func (t *render) call(e *ast.CallExpr) {
	if e.Group != nil && t.w != nil {
		// The checked plan distinguishes SQL selectors from evaluated values.
		w := t.w
		t.w = nil
		defer func() {
			t.w = w
			w.groupedQuery(e.Group, e.Pos)
		}()
	}
	switch f := e.Func.(type) {
	case *ast.MemberExpr:
		t.member(f)
	case *ast.Ident:
		t.WriteString(f.Name)
		if f.Name == "transaction" && len(e.Args) == 1 {
			if block, ok := e.Args[0].Value.(*ast.LambdaExpr); ok {
				if t.w != nil {
					t.w.children(t.w.step("transaction", "", "", f.Pos), block.Body)
				}
				return
			}
		}
	}
	if len(e.TypeArgs) > 0 {
		t.WriteByte('<')
		for i, arg := range e.TypeArgs {
			if i > 0 {
				t.WriteString(", ")
			}
			t.WriteString(wire.TypeName(arg))
		}
		t.WriteByte('>')
	}
	// Constructors evaluate their arguments without dispatching a function,
	// database operation or builtin with the same spelling.
	member, _ := e.Func.(*ast.MemberExpr)
	if t.w == nil || e.ConstructorType != nil || member != nil && member.SealedConstructor {
		t.arguments(e.Args)
		return
	}
	operation := t.w.modelOperation(e)
	if operation.method == "" && t.w.scopeModel != "" {
		method, _, _, problem := inferred.ScopeQueryModifier(e)
		if problem == "" {
			operation.model, operation.method = t.w.scopeModel, method
		}
	}
	t.argumentList(e.Args, operation)
	t.w.call(e)
}

func (t *render) isPredicateRow(e ast.Expr) bool {
	name, ok := e.(*ast.Ident)
	return ok && t.w.row != "" && name.Name == t.w.row
}

func (t *render) arguments(args []*ast.NamedArg) {
	t.argumentList(args, modelOperation{})
}

func (t *render) argumentList(args []*ast.NamedArg, operation modelOperation) {
	t.WriteByte('(')
	for i, a := range args {
		if i > 0 {
			t.WriteString(", ")
		}
		if a.Name != "" {
			t.WriteString(a.Name + ": ")
		}
		t.argumentValue(operation, a)
	}
	t.WriteByte(')')
}

func (t *render) argumentValue(operation modelOperation, a *ast.NamedArg) {
	if scalarAggregate(operation.method) || queryOrderArgument(operation.method, a.Name) {
		// Checked aggregate and order selectors name columns.
		w := t.w
		t.w = nil
		t.expr(a.Value)
		t.w = w
		return
	}
	if t.w == nil || !queryPredicateArgument(operation.method, a.Name) {
		t.expr(a.Value)
		return
	}
	previous, mark := t.w.row, len(t.columns)
	value, row := predicateValue(a.Value)
	t.w.row = row
	t.w.predicateColumns(operation.model, row, value, func(column ast.Expr, _ string) {
		if name, ok := column.(*ast.Ident); ok {
			t.columns = append(t.columns, name)
		}
	})
	t.expr(a.Value)
	t.w.row = previous
	t.columns = t.columns[:mark]
}

func (t *render) list(left string, items []ast.Expr, right string) {
	t.WriteString(left)
	for i, e := range items {
		if i > 0 {
			t.WriteString(", ")
		}
		t.expr(e)
	}
	t.WriteString(right)
}

func (t *render) blockExpr(expr ast.Expr) {
	w := t.w
	switch e := expr.(type) {
	case *ast.LambdaExpr:
		t.lambda(e, true)
	case *ast.WhenExpr:
		t.WriteString("when")
		if w != nil {
			w.when(e)
		}
	case *ast.TransactionExpr:
		t.WriteString("transaction")
		if w != nil {
			w.children(w.step("transaction", "", "", e.Pos), e.Body)
		}
	case *ast.AsyncExpr:
		t.WriteString("async")
		if w != nil {
			w.children(w.step("async", "", "", e.Pos), e.Body)
		}
	case *ast.AwaitExpr:
		t.await(e, true)
	case *ast.ForStmt:
		t.WriteString("for")
		if w != nil {
			w.loop(e)
		}
	}
}

func (t *render) await(e *ast.AwaitExpr, results bool) {
	t.WriteString("await")
	if w := t.w; w != nil {
		w.node.schedulingSensitive = w.node.schedulingSensitive || codegen.AwaitCanObserveScheduling(e, results)
		w.children(w.step("await", "", "", e.Pos), e.Body)
	}
}

func (t *render) lambda(e *ast.LambdaExpr, implicit bool) {
	params := strings.Join(e.Params, ", ")
	t.WriteString("lambda(" + params + ")")
	if w := t.w; w != nil {
		mark := len(w.locals)
		w.bind(e.Params...)
		if implicit && len(e.Params) == 0 {
			w.bind("it")
		}
		w.children(w.step("lambda", "", params, e.Pos), e.Body)
		w.locals = w.locals[:mark]
	}
}
