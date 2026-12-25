package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestGeneratedShadowedExistsGuard(t *testing.T) {
	runGeneratedFixture(t, `
fn exists(value: Boolean): Boolean { return value }
fn requireFlag(value: Boolean): Boolean {
 if !exists(value) { throw error.NotFound }
 return true
}
`, `package generated
import (
 "errors"
 "testing"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)
func TestShadowedExists(t *testing.T) {
 app := &App{}
 if ok, err := app.requireFlag(t.Context(), true); err != nil || !ok { t.Fatal(ok, err) }
 if _, err := app.requireFlag(t.Context(), false); !errors.Is(err, luxerrors.NotFound) { t.Fatal(err) }
}
`, StableIDs{})
}

func TestCompileElvisGuard_ModelQueryFirst(t *testing.T) {
	tests := []struct {
		name         string
		expr         string
		wantNullable bool
	}{
		{name: "first", expr: `Notebook.where(it.id == notebookId).first()`, wantNullable: true},
		{name: "findFirst", expr: `Notebook.findFirst(where: it.id == notebookId)`, wantNullable: true},
		{name: "loadByPK", expr: `Notebook.load(notebookId)`, wantNullable: true},
		{name: "count", expr: `Notebook.where(it.id == notebookId).count()`, wantNullable: false},
		{name: "countFunction", expr: `count(Notebook, where: it.id == notebookId)`, wantNullable: false},
		{name: "all", expr: `Notebook.where(it.id == notebookId).all()`, wantNullable: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := fmt.Sprintf(`model Notebook @noTime {
	id: Int @id
}

error NotFoundError { code: 404 message: "not found" }

api check(notebookId: Int): Boolean {
	%s ?: throw NotFoundError
	return true
}`, tt.expr)
			input := analyzePermissionFixture(t, source)
			if len(input.Errors) != 0 {
				t.Fatalf("unexpected semantic errors: %v", input.Errors)
			}
			stmt, ok := input.Files[0].APIs[0].Body.Stmts[0].(*ast.ExprStmt)
			if !ok {
				t.Fatalf("expected ExprStmt, got %T", input.Files[0].APIs[0].Body.Stmts[0])
			}
			elvis, ok := stmt.Expr.(*ast.ElvisExpr)
			if !ok {
				t.Fatalf("expected ElvisExpr, got %T", stmt.Expr)
			}
			if got := elvis.Left.IsNullable(); got != tt.wantNullable {
				t.Fatalf("%s IsNullable() = %v, want %v", tt.name, got, tt.wantNullable)
			}
			ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{"Notebook": {"id": 1}}})
			output, err := Generate(input, "generated", GeneratorConfig{IDs: ids})
			if err != nil || output == nil {
				t.Fatalf("Generate failed: %v", err)
			}
			out := string(output.Files["handler.gen.go"])
			if !strings.Contains(out, "_defaultQuery1, err :=") {
				t.Fatalf("model query ?: throw should bind result and err:\n%s", out)
			}
			if !strings.Contains(out, "if err != nil {") {
				t.Fatalf("model query ?: throw should propagate query error:\n%s", out)
			}
			if tt.wantNullable {
				if !strings.Contains(out, "if _defaultQuery1 == nil {") {
					t.Fatalf("nullable model query ?: throw should nil-check bound result:\n%s", out)
				}
				if !strings.Contains(out, "return NewNotFoundError()") {
					t.Fatalf("nullable model query ?: throw should return thrown error on nil:\n%s", out)
				}
			} else {
				if strings.Contains(out, "_defaultQuery1 == nil") {
					t.Fatalf("non-nullable model query ?: throw must not nil-check bound result:\n%s", out)
				}
				if !strings.Contains(out, "_ = _defaultQuery1") {
					t.Fatalf("non-nullable model query ?: throw should mark bound result used:\n%s", out)
				}
			}
		})
	}
}
