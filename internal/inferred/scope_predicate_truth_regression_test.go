package inferred

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestScopedPredicateTruthKeepsGlobalsLazy(t *testing.T) {
	for _, expression := range []string{"false && enabled", "true || enabled", "enabled"} {
		t.Run(expression, func(t *testing.T) {
			file := parseInferredDeleteScope(t, "val enabled = true\n", "where("+expression+")")
			model := file.Models[0]
			if expression == "enabled" {
				model.Fields = append(model.Fields, &ast.FieldDecl{Name: "enabled", Type: &ast.TypeRef{Name: "Boolean"}})
			}
			facts := QueryFacts{Files: []*ast.File{file}}
			predicate := model.Scopes[0].Expr.(*ast.CallExpr).Args[0].Value
			truth := predicateConstantTruth(predicate, model, &facts)
			if truth.alwaysTruePossible != (expression == "true || enabled") || facts.indexedGlobals {
				t.Fatalf("unexpected proof or eager global lookup: %+v, indexed=%v", truth, facts.indexedGlobals)
			}
		})
	}
}

func TestScopedPredicateTruthInvalidAndMissingFacts(t *testing.T) {
	file := parseInferredDeleteScope(t, "var changing = true\n", "where(changing)")
	facts := QueryFacts{Files: []*ast.File{file}}
	changing := &ast.Ident{Name: "changing"}
	if predicateConstantTruth(changing, file.Models[0], nil) != (predicateTruth{}) ||
		predicateConstantTruth(changing, file.Models[0], &facts) != (predicateTruth{}) {
		t.Fatal("a missing or mutable global should remain a runtime value")
	}
	notInteger := &ast.UnaryExpr{Op: "-", Value: &ast.Literal{Kind: token.String, Value: "text"}}
	if kind, _ := facts.globalScalarLiteral(notInteger); kind != token.Illegal {
		t.Fatal("an unsupported signed string was folded")
	}
	tooBig := &ast.Literal{Kind: token.Int, Value: "9223372036854775808"}
	if _, known := facts.compareScalarLiterals(tooBig, tooBig); known {
		t.Fatal("an out-of-range number was folded")
	}
	float := &ast.Literal{Kind: token.Float, Value: "9007199254740992.0"}
	if _, known := facts.compareScalarLiterals(float, float); known {
		t.Fatal("a Float initializer was folded as an exact scalar")
	}
}

func TestScopedPredicateTruthCachesResolvedBooleanComparison(t *testing.T) {
	file := parseInferredDeleteScope(t, "val enabled = true != false\n", "where(enabled && enabled)")
	model := file.Models[0]
	facts := QueryFacts{Files: []*ast.File{file}}
	predicate := model.Scopes[0].Expr.(*ast.CallExpr).Args[0].Value
	if truth := predicateConstantTruth(predicate, model, &facts); truth != definiteTruth(true) {
		t.Fatalf("Boolean comparison was not resolved: %+v", truth)
	}
}

func TestScopedDeleteUsesGlobalScalarComparisonProofs(t *testing.T) {
	const globals = "val minimum = -9223372036854775808\nval lower = minimum\nval label = \"é\"\n"
	for _, test := range []struct {
		predicate        string
		canBeAlwaysTrue  bool
		canBeAlwaysFalse bool
	}{
		{"true == false", false, true},
		{"lower == -9223372036854775808", true, false},
		{"lower != -9223372036854775808", false, true},
		{"lower < 1", true, false},
		{"7 <= 7", true, false},
		{`label > "z"`, true, false},
		{`"z" >= label`, false, true},
		{"(1 + 2) > 3", true, true},
	} {
		t.Run(test.predicate, func(t *testing.T) {
			file := parseInferredDeleteScope(t, globals+"val allowed = "+test.predicate+"\n", "where(allowed)")
			// Use the initializer types present after semantic analysis.
			for i, kind := range []string{"Int", "Int", "String", "Boolean"} {
				file.Globals[i].Value.SetTypeTag(kind)
			}
			model := file.Models[0]
			facts := QueryFacts{Files: []*ast.File{file}}
			predicate := model.Scopes[0].Expr.(*ast.CallExpr).Args[0].Value
			want := predicateTruth{test.canBeAlwaysTrue, test.canBeAlwaysFalse}
			if got := predicateConstantTruth(predicate, model, &facts); got != want {
				t.Fatalf("predicate truth = %+v, want %+v", got, want)
			}
			query := InferredAPI{Action: "delete", ModelName: model.Name}
			problem := query.QueryProblem(file.APIs[0], model, &facts)
			if test.canBeAlwaysTrue && !strings.Contains(problem, "unbounded inferred delete") ||
				!test.canBeAlwaysTrue && problem != "" {
				t.Fatalf("unexpected delete scope diagnostic %q", problem)
			}
		})
	}
}

func TestScopedPredicateTruthCachesLongTypedAliasChain(t *testing.T) {
	file, last := scalarAliasFile(200)
	facts := QueryFacts{Files: []*ast.File{file}}
	facts.indexGlobals()
	kind, value := facts.globalScalarLiteral(last)
	if kind != token.Int || value != "7" {
		t.Fatalf("long alias resolved to %v %q", kind, value)
	}
	base := file.Globals[0].Value
	for _, declaration := range file.Globals[1:] {
		if facts.globals[declaration.Name].initializer != base {
			t.Fatalf("alias %s was not cached", declaration.Name)
		}
	}
	if _, ok := file.Globals[len(file.Globals)-1].Value.(*ast.Ident); !ok {
		t.Fatal("alias cache changed the source declaration")
	}

	file.Globals[1].Value.SetTypeTag("")
	fresh := QueryFacts{Files: []*ast.File{file}}
	fresh.indexGlobals()
	first := &ast.Ident{Name: file.Globals[1].Name}
	if kind, value := fresh.globalScalarLiteral(first); kind != token.Int || value != "7" {
		t.Fatalf("untyped alias resolved to %v %q", kind, value)
	}
	if fresh.globals[first.Name].initializer != file.Globals[1].Value {
		t.Fatal("untyped alias was rewritten in the fact table")
	}
}

func BenchmarkScopedPredicateTruthRepeatedScalarAliases(b *testing.B) {
	file, last := scalarAliasFile(256)
	literal := &ast.Literal{Kind: token.Int, Value: "7"}
	b.ReportAllocs()
	for b.Loop() {
		facts := QueryFacts{Files: []*ast.File{file}}
		facts.indexGlobals()
		for range 128 {
			if order, ok := facts.compareScalarLiterals(last, literal); !ok || order != 0 {
				b.Fatal("alias value changed")
			}
		}
	}
}

func scalarAliasFile(length int) (*ast.File, *ast.Ident) {
	file := &ast.File{Globals: []*ast.ValStmt{{Name: "alias0", Value: &ast.Literal{Kind: token.Int, Value: "7"}}}}
	for i := 1; i <= length; i++ {
		name := "alias" + strconv.Itoa(i)
		initializer := &ast.Ident{Name: file.Globals[i-1].Name}
		initializer.SetTypeTag("Int")
		file.Globals = append(file.Globals, &ast.ValStmt{Name: name, Value: initializer})
	}
	return file, &ast.Ident{Name: file.Globals[length].Name}
}
