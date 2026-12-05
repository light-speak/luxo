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
