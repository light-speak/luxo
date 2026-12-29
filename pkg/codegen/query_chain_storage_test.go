package codegen

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestQueryChainAnalysisUsesCallerStorage(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id }
fn short(): Int { return Entry.where(id: 1).count() }
fn long(): Int {
 return Entry.where(id: 1).where(id: 2).where(id: 3).where(id: 4).count()
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	c := newCompiler(makeModels("Entry"))
	functions := input.Files[0].Functions
	check := func(value ast.Expr) {
		if !c.isModelQuery(value) || c.resolveQueryType(value).name != "Int" {
			t.Fatalf("unexpected query result type for %T", value)
		}
	}
	short := functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value
	if allocations := testing.AllocsPerRun(100, func() { check(short) }); allocations != 0 {
		t.Fatalf("short query chain analysis allocated %.0f times", allocations)
	}
	check(functions[1].Body.Stmts[0].(*ast.ReturnStmt).Value)
}

func TestCompileModelCallUsesCallerStorage(t *testing.T) {
	c := newCompiler(makeModels("Entry"))
	appendCall := func(receiver ast.Expr, method string) *ast.CallExpr {
		return &ast.CallExpr{
			Func: &ast.MemberExpr{Object: receiver, Field: method},
			Args: []*ast.NamedArg{{Name: "id", Value: &ast.Ident{Name: "key"}}},
		}
	}
	root := &ast.Ident{Name: "Entry"}
	short := appendCall(root, "find")
	const condition = ".Where(EntryWhere.Id.Eq(key))"
	const end = ".FirstRequired(ctx)"
	if allocations := testing.AllocsPerRun(100, func() {
		if got := c.compileCall(short); got != "app.Entry"+condition+end {
			t.Fatalf("short read = %q", got)
		}
	}); allocations > 3 {
		t.Fatalf("short read allocated %.0f times; expected at most 3", allocations)
	}
	long := appendCall(appendCall(appendCall(appendCall(root, "where"), "where"), "where"), "find")
	if got := c.compileCall(long); got != "app.Entry"+condition+condition+condition+condition+end {
		t.Fatalf("long read = %q", got)
	}
}
