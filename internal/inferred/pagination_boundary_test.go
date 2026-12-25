package inferred

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
)

func TestPaginationPartialASTFailsClosed(t *testing.T) {
	query := func() ast.Expr {
		return &ast.CallExpr{TypeTagged: ast.TypeTagged{TypeTag: "Node", ListTypeTag: true}, Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Node"}, Field: "all"}}
	}
	for _, sample := range []struct {
		name       string
		expression ast.Expr
	}{
		{"missing_mapping_body", &ast.ForStmt{Collection: query()}},
		{"transaction_value", &ast.TransactionExpr{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: query()}}}}},
		{"await_value", &ast.AwaitExpr{Body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: query()}}}}},
		{"early_return_mapping", &ast.ForStmt{Collection: query(), Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: &ast.Ident{Name: "row"}}}}}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			api := &ast.ApiDecl{Directives: []*ast.Directive{{Name: "paginate"}}, Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: sample.expression}}}}
			if plan, err := PlanPagination(api, map[string]*ast.ModelDecl{"Node": {Name: "Node"}}, nil); err == nil || plan != nil {
				t.Fatalf("unsafe partial AST accepted: %v %v", plan, err)
			}
		})
	}
}

func TestPaginationDestructuringWithoutAwaitBody(t *testing.T) {
	root := &ast.CallExpr{}
	p := paginationAnalysis{scopes: []map[string]pageValue{{"outer": {builder: true, origins: builderOrigins{first: root}}}}}
	p.declaration(&ast.ValStmt{Names: []string{"_", "result"}, Value: &ast.AwaitExpr{}})
	if len(p.scopes) != 1 || len(p.scopes[0]) != 1 || !p.lookup("outer").builder || p.lookup("outer").origins.first != root {
		t.Fatalf("partial await introduced a binding: %v", p.scopes)
	}
}

func TestPaginationTransactionWithoutBodyKeepsOuterScope(t *testing.T) {
	root := &ast.CallExpr{}
	p := paginationAnalysis{scopes: []map[string]pageValue{{"outer": {builder: true, origins: builderOrigins{first: root}}}}, returnTarget: pageFunction}
	value := p.expression(&ast.TransactionExpr{})
	if value.owner != nil || len(value.queries) != 0 {
		t.Fatalf("partial transaction acquired pagination lineage: %+v", value)
	}
	if len(p.scopes) != 1 || !p.lookup("outer").builder || p.lookup("outer").origins.first != root || p.returnTarget != pageFunction {
		t.Fatalf("partial transaction changed its outer scope: %+v", p.scopes)
	}
}

func TestPaginationBuilderMetadataAndMutation(t *testing.T) {
	// Prepared type metadata must not disguise a database list as a manual list.
	root := &ast.Ident{Name: "provided"}
	root.SetTypeMetadata("NodeQueryBuilder", false, false, true, false)
	p := paginationAnalysis{models: map[string]*ast.ModelDecl{"Node": {Name: "Node"}}}
	if p.builder(root).builder {
		t.Fatal("a model with a builder-like name became a pagination source")
	}
	root.SetQueryBuilderTypeMetadata("NodeQueryBuilder", false, false)
	query := &ast.CallExpr{TypeTagged: ast.TypeTagged{TypeTag: "Node", ListTypeTag: true}, Func: &ast.MemberExpr{Object: root, Field: "all"}}
	api := &ast.ApiDecl{Directives: []*ast.Directive{{Name: "paginate"}}, Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ForStmt{Body: &ast.Block{}},
		&ast.AssignStmt{Target: &ast.MemberExpr{Object: &ast.Ident{Name: "row"}, Field: "id"}, Value: &ast.Literal{}},
		&ast.ReturnStmt{Value: query},
	}}}
	plan, err := PlanPagination(api, map[string]*ast.ModelDecl{"Node": {Name: "Node"}}, nil)
	if err != nil || len(plan.Queries) != 1 || plan.Queries[0] != query {
		t.Fatalf("typed builder lost pagination: %v %v", plan, err)
	}
	api.Body.Stmts[2] = &ast.ReturnStmt{Value: &ast.YieldExpr{Value: query}}
	if plan, err := PlanPagination(api, map[string]*ast.ModelDecl{"Node": {Name: "Node"}}, nil); err != nil || len(plan.Queries) != 1 {
		t.Fatalf("yield lineage lost: %v %v", plan, err)
	}
}

func TestPaginationBuilderLoopTransfers(t *testing.T) {
	for _, jump := range []string{"break", "continue"} {
		for _, branch := range []struct{ name, open, close string }{
			{"if", "if choose {", "}"},
			{"when", "when { choose -> {", "} else -> {} }"},
		} {
			t.Run(branch.name+"_"+jump+"_preserves_alias", func(t *testing.T) {
				checkPaginationFlow(t, `val target = Node.where()
var query = Node.where()
for i in [1, 2] { for j in [1, 2] {
  `+branch.open+` query = target `+jump+` `+branch.close+`
  query = Node.where()
} }
query.limit(1)
return target.all()`, true)
			})
			t.Run(branch.name+"_"+jump+"_cannot_reach_read", func(t *testing.T) {
				checkPaginationFlow(t, `for i in [1, 2] {
  val query = Node.where()
  `+branch.open+` query.limit(1) `+jump+` `+branch.close+`
  return query.all()
}
return [Node { id: 0 }]`, false)
			})
		}
		t.Run("value_loop_"+jump+"_skips_window", func(t *testing.T) {
			checkPaginationFlow(t, `val query = Node.where()
val ids = for i in [1, 2] {
  if choose { yield i }
  `+jump+`
  query.limit(1)
}
return query.all()`, false)
		})
	}
	t.Run("all_branches_jump", func(t *testing.T) {
		checkPaginationFlow(t, `val query = Node.where()
for i in [1, 2] {
  when { choose -> { break } else -> { continue } }
  query.limit(1)
}
return query.all()`, false)
	})
	t.Run("direct_continue_skips_rebind", func(t *testing.T) {
		checkPaginationFlow(t, `val target = Node.where()
var query = Node.where()
for i in [1, 2] {
  query = target
  continue
  query = Node.where()
}
query.limit(1)
return target.all()`, true)
	})
	t.Run("inner_break_continues_outer_iteration", func(t *testing.T) {
		checkPaginationFlow(t, `val query = Node.where()
for i in [1] {
  for j in [1] { query.limit(1) break }
  return query.all()
}
return [Node { id: 0 }]`, true)
	})
}

func TestPaginationBuilderLocalReturnAndThrow(t *testing.T) {
	for _, sample := range []struct {
		name, body string
		rejected   bool
	}{
		{"when_statement_return", `when { choose -> { query.limit(1) return 1 } else -> {} }`, true},
		{"when_value_return", `val ignored = when { choose -> { query.limit(1) return 1 } else -> 2 }`, true},
		{"when_nested_return", `when { choose -> { if choose { query.limit(1) return 1 } } else -> {} }`, true},
		{"when_throw", `when { choose -> { query.limit(1) throw error.NotFound } else -> {} }`, false},
		{"api_nested_return", `if choose { if choose { query.limit(1) return [Node { id: 0 }] } }`, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			checkPaginationFlow(t, "val query = Node.where()\n"+sample.body+"\nreturn query.all()", sample.rejected)
		})
	}
}

func TestPaginationBuilderLoopFixedPoint(t *testing.T) {
	for _, sample := range []struct {
		name, body string
		rejected   bool
	}{
		{"fresh_rebind_before_read", `var query = Node.where()
for i in [1, 2] {
  query = Node.where()
  if i > 1 { return query.all() }
  query.limit(1)
}
return [Node { id: 0 }]`, false},
		{"alias_keeps_previous_instance", `var query = Node.where()
for i in [1, 2] {
  val previous = query
  query = Node.where()
  if i > 1 { return previous.all() }
  query.limit(1)
}
return [Node { id: 0 }]`, true},
		{"value_loop_carries_window_to_next_iteration", `val target = Node.where()
var query = Node.where()
val ids = for i in [1, 2] { query.limit(1) query = target yield i }
return target.all()`, true},
		{"value_loop_preserves_alias_on_empty_path", `val target = Node.where()
var query = target
val source: [Int] = []
val ids = for i in source { query = Node.where() yield i }
query.limit(1)
return target.all()`, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			checkPaginationFlow(t, sample.body, sample.rejected)
		})
	}
}

func checkPaginationFlow(t *testing.T, body string, rejected bool) {
	t.Helper()
	const path = "pagination-flow.luxo"
	tokens, lexErrors := lexer.New(`model Node @noTime { id: Int @id }
api page(choose: Boolean): [Node] @paginate { `+body+` }`, path).Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := parser.New(tokens).Parse(path)
	if len(parseErrors) != 0 || len(file.APIs) != 1 || len(file.Models) != 1 {
		t.Fatalf("invalid pagination fixture: %v", parseErrors)
	}
	api := file.APIs[0]
	// Supply the list result metadata that semantic analysis assigns to all().
	ast.WalkExprs(api.Body, func(expr ast.Expr) {
		if call, ok := expr.(*ast.CallExpr); ok {
			if member, ok := call.Func.(*ast.MemberExpr); ok && member.Field == "all" {
				call.SetTypeMetadata("Node", false, true, true, false)
			}
		}
	})
	plan, err := PlanPagination(api, map[string]*ast.ModelDecl{"Node": file.Models[0]}, nil)
	if rejected {
		if err == nil || plan != nil || !strings.Contains(err.Error(), "cannot safely push down pagination") {
			t.Fatalf("bounded query accepted: plan=%+v err=%v", plan, err)
		}
		return
	}
	if err != nil || plan == nil || len(plan.Queries) != 1 || plan.Owners[plan.Queries[0]] != plan.Queries[0] {
		t.Fatalf("unbounded query lost pagination: plan=%+v err=%v", plan, err)
	}
}
