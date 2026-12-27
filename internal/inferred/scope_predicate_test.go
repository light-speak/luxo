package inferred

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
)

func TestInferredDeleteClassifiesTypePredicates(t *testing.T) {
	const types = `
type Parent { id: Int @id }
model Child : Parent @noTime { title: String }
fn child(): Child { return Child { id: 1, title: "A" } }
fn optionalChild(): Child? { return null }
`
	for _, sample := range []struct {
		expression string
		subject    string
		target     string
		nullable   bool
		list       bool
		want       TypeTestResult
	}{
		{`1 is Int`, "Int", "Int", false, false, TypeTestAlways},
		{`1 is String`, "Int", "String", false, false, TypeTestNever},
		{`[1] is Int`, "Int", "Int", false, true, TypeTestNever},
		{`[] is Int`, "", "Int", false, true, TypeTestLiteralFalse},
		{`null is Int`, "null", "Int", true, false, TypeTestLiteralFalse},
		{`child() is Parent`, "Child", "Parent", false, false, TypeTestAlways},
		{`optionalChild() is Parent`, "Child", "Parent", true, false, TypeTestIfPresent},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			file := parseInferredDeleteScope(t, types, "where("+sample.expression+")")
			model := file.Models[len(file.Models)-1]
			call := model.Scopes[0].Expr.(*ast.CallExpr)
			predicate := call.Args[0].Value.(*ast.BinaryExpr)
			if got := ClassifyTypeTest(predicate, nil); got != TypeTestInvalid {
				t.Fatalf("unresolved type test classified as %v", got)
			}
			// Supply the tags filled in by semantic analysis before query validation.
			predicate.Left.SetTypeMetadata(sample.subject, sample.nullable, sample.list, sample.subject == "Child", false)
			predicate.Right.SetTypeMetadata(sample.target, false, false, sample.target == "Parent", false)
			models := map[string]*ast.ModelDecl{file.Models[0].Name: file.Models[0]}
			inheritance := func(actual, target string) bool { return ModelInherits(models, actual, target) }
			if got := ClassifyTypeTest(predicate, inheritance); got != sample.want {
				t.Fatalf("classified as %v, want %v", got, sample.want)
			}
			checkInferredDeleteScope(t, file, inheritance, sample.want == TypeTestAlways)
		})
	}
}

func TestInferredDeleteDistinguishesTautologiesFromConstraints(t *testing.T) {
	for _, sample := range []struct {
		where     string
		unbounded bool
	}{
		{`where(true)`, true},
		{`where(false)`, false},
		{`where { row -> !false }`, true},
		{`where(true || id > 2)`, true},
		{`where(id > 2 || true)`, true},
		{`where(true && !false)`, true},
		{`where(true && id > 2)`, false},
		{`where(id > 2 && false)`, false},
		{`where(false && id > 2)`, false},
		{`where(false || false)`, false},
		{`where(false || id > 2)`, false},
		{`where(!(id in []))`, true},
		{`where(id in [])`, false},
		{`where(!(id in [1]))`, false},
	} {
		t.Run(sample.where, func(t *testing.T) {
			file := parseInferredDeleteScope(t, "", sample.where)
			checkInferredDeleteScope(t, file, nil, sample.unbounded)
		})
	}
}

func TestInferredDeleteHandlesIncompleteGlobalAliases(t *testing.T) {
	const declarations = `
val first = second
val second = first
val number = otherNumber
val otherNumber = number
val comparison = number == 1
val missing = false
`
	file := parseInferredDeleteScope(t, declarations, "where(comparison || !first)")
	for _, index := range []int{0, 1, 4} {
		file.Globals[index].Value.SetTypeTag("Boolean")
	}
	file.Globals[5].Value = nil
	model := file.Models[0]
	query := InferredAPI{Action: "delete", ModelName: model.Name}
	facts := QueryFacts{Files: []*ast.File{file}}
	if problem := query.QueryProblem(file.APIs[0], model, &facts); !strings.Contains(problem, "unbounded inferred delete") {
		t.Fatalf("unresolved global aliases supplied a delete bound: %q", problem)
	}
}

func parseInferredDeleteScope(t *testing.T, declarations, where string) *ast.File {
	t.Helper()
	const filename = "origin/records.luxo"
	source := declarations + "model Record @noTime { id: Int @id scope chosen = " + where + " }\napi deleteRecords @scope(chosen)"
	tokens, lexErrors := lexer.New(source, filename).Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := parser.New(tokens).Parse(filename)
	if len(parseErrors) != 0 {
		t.Fatal(parseErrors)
	}
	return file
}

func checkInferredDeleteScope(t *testing.T, file *ast.File, inherits func(string, string) bool, unbounded bool) {
	t.Helper()
	model := file.Models[len(file.Models)-1]
	api := file.APIs[0]
	query := Parse(api.Name, map[string]*ast.ModelDecl{model.Name: model})
	if query == nil {
		t.Fatalf("%s did not resolve as an inferred API", api.Name)
	}
	problem := query.QueryProblem(api, model, &QueryFacts{Inherits: inherits})
	if unbounded {
		if !strings.Contains(problem, "unbounded inferred delete") {
			t.Fatalf("missing unbounded delete diagnostic: %q", problem)
		}
	} else if problem != "" {
		t.Fatalf("scope did not constrain delete: %s", problem)
	}
}
