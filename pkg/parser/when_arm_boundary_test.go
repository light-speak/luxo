package parser

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
)

func TestWhenNegativeConditionAfterSubtraction(t *testing.T) {
	source := "fn choose(n: Int): Int { return when(n) { 0 -> 8\n - 2\n -1 -> 2\n else -> 3 } }"
	file := parse(t, source)
	expr := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
	if len(expr.Branches) != 2 || expr.Branches[0].Body.(*ast.BinaryExpr).Op != "-" || expr.Branches[1].Condition.(*ast.UnaryExpr).Op != "-" {
		t.Fatalf("subtraction or negative condition lost: %#v", expr)
	}
}

func TestWhenRejectsBranchesAfterElse(t *testing.T) {
	for _, arm := range []string{"else -> 2", "flag -> 3"} {
		tokens, lexErrors := lexer.New("fn pick(flag: Boolean): Int { return when { else -> 1\n"+arm+" } }", "when.luxo").Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		_, issues := New(tokens).Parse("when.luxo")
		if len(issues) != 1 || issues[0].Pos.Line != 2 || !strings.Contains(issues[0].Message, "after else") {
			t.Fatalf("expected diagnostic at %s, got %v", arm, issues)
		}
	}
}

func TestWhenParenthesizedConditionAfterBareValue(t *testing.T) {
	source := `fn release(): ReleaseDecision {
  val decision = when {
    totalTasks == 0 -> ReleaseDecision.BLOCKED
    criticalOpenTasks > maxCriticalOpenTasks -> ReleaseDecision.BLOCKED
    (completionPercent >= minCompletionPercent) &&
    (reviewTasks == 0) -> ReleaseDecision.READY
    else -> ReleaseDecision.CONDITIONAL
  }
  return decision
}`
	file := parse(t, source)
	branching := file.Functions[0].Body.Stmts[0].(*ast.ValStmt).Value.(*ast.WhenExpr)
	if len(branching.Branches) != 3 || branching.Else == nil {
		t.Fatalf("expected three branches and else, got %#v", branching)
	}
	if _, ok := branching.Branches[1].Body.(*ast.MemberExpr); !ok {
		t.Fatalf("previous branch became a call: %T", branching.Branches[1].Body)
	}
	binary, ok := branching.Branches[2].Condition.(*ast.BinaryExpr)
	if !ok || binary.Op != "&&" {
		t.Fatalf("wrong grouped condition: %#v", branching.Branches[2].Condition)
	}
}

func TestWhenPreservesMultilineCallsBeforeParenthesizedCondition(t *testing.T) {
	for _, body := range []string{
		"config.decision(\n      value\n    )",
		"config.decision\n      (value)",
		"base + config.decision\n      (value)",
	} {
		t.Run(body, func(t *testing.T) {
			source := "fn release(): Int { return when { ready -> " + body + "\n    (score >= limit) -> 2\n    else -> 3\n  } }"
			file := parse(t, source)
			branching := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
			if len(branching.Branches) != 2 {
				t.Fatalf("expected two branches, got %d", len(branching.Branches))
			}
			result := branching.Branches[0].Body
			if sum, ok := result.(*ast.BinaryExpr); ok && sum.Op == "+" {
				result = sum.Right
			}
			call, ok := result.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 || call.Args[0].Value.(*ast.Ident).Name != "value" {
				t.Fatalf("multiline call changed: %#v", result)
			}
		})
	}
}

func TestWhenKeepsTheOriginalArmDiagnostic(t *testing.T) {
	const body = `
  return when {
    ready -> value ?: fallback == 2
    (value > 0) -> 2
    else -> 3
  }
}`
	for _, count := range []int{0, 8, 9} {
		source := "fn choose(): Int {\n" + strings.Repeat("val value = a ?: b == c\n", count) + body
		tokens, lexErrors := lexer.New(source, "when.luxo").Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		file, issues := New(tokens).Parse("when.luxo")
		if len(issues) != count+1 || len(file.Functions) != 1 {
			t.Fatalf("each arm should be checked independently: %v", issues)
		}
		for _, issue := range issues {
			if !strings.Contains(issue.Message, "parentheses") {
				t.Fatalf("unexpected arm diagnostic: %v", issue)
			}
		}
	}
}

func TestWhenReportsAnArrowWithoutANewCondition(t *testing.T) {
	const source = "fn choose(): Int { return when { ready -> f(value) -> 2 else -> 3 } }"
	tokens, lexErrors := lexer.New(source, "when.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	_, issues := New(tokens).Parse("when.luxo")
	if len(issues) == 0 {
		t.Fatal("accepted an arrow without a new condition")
	}
}

func BenchmarkParseWhenArmBoundary(b *testing.B) {
	for _, sample := range []struct{ name, value string }{
		{"block", "{ State.BLOCKED }"},
		{"bare", "State.BLOCKED"},
		{"multiline-call", "checker.finalState\n       (priority)"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			source := "fn check(): State { return when { failed -> " + sample.value + "\n" +
				"     (done >= want) && (blocks == 0) -> State.READY\n" +
				"     else -> State.CONDITIONAL\n} }"
			tokens := tokenize(b, source)
			b.ReportAllocs()
			for b.Loop() {
				_, issues := New(tokens).Parse("when.luxo")
				if len(issues) != 0 {
					b.Fatal(issues)
				}
			}
		})
	}
}

func TestWhenReportsInvalidArmAfterMultilineForCondition(t *testing.T) {
	const source = `fn choose(): Int {
  return when {
    ready -> for accepts
        (value) { 1 } -> 2
    else -> 3
  }
}
fn after(): Int { return 7 }`
	tokens, lexErrors := lexer.New(source, "when.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, issues := New(tokens).Parse("when.luxo")
	if len(issues) == 0 {
		t.Fatal("missing next condition was silently accepted")
	}
	if len(file.Functions) != 1 || file.Functions[0].Name != "after" {
		t.Fatalf("parser did not recover at the following declaration: %#v", file.Functions)
	}
}

func TestWhenArmProbePropagatesUnexpectedPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("trial parse swallowed a programming error")
		}
	}()
	New(nil).probeWhenArm(-1, 0)
}
