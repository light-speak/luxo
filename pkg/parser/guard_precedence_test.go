package parser

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/token"
)

func TestRemovedBangElvisGuard(t *testing.T) {
	const source = "api guard(blocked: Boolean) {\n  blocked !: throw Denied\n}\napi after(): Int { return 1 }"
	tokens, lexErrors := lexer.New(source, "guard.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, errors := New(tokens).Parse("guard.luxo")
	if len(errors) != 1 || errors[0].Pos.Line != 2 || errors[0].Pos.Col != 11 ||
		errors[0].DiagnosticCode() != "parser.removed_bang_elvis" || !strings.Contains(errors[0].Message, "if blocked { throw ... }") {
		t.Fatalf("expected explicit if suggestion at !:, got %v", errors)
	}
	if len(file.APIs) != 2 {
		t.Fatalf("expected parser to recover and keep the following API, got %d APIs", len(file.APIs))
	}
}

func TestElvisRequiresParenthesesWithLogicalAndComparisonOperators(t *testing.T) {
	for _, op := range []string{"&&", "||", "==", "!=", "<", "<=", ">", ">=", "in", "is"} {
		t.Run(op, func(t *testing.T) {
			for _, source := range []string{"a ?: b " + op + " c", "a " + op + " b ?: c"} {
				tokens, lexErrors := lexer.New(source, "guard.luxo").Tokenize()
				if len(lexErrors) != 0 {
					t.Fatal(lexErrors)
				}
				p := New(tokens)
				p.parseExpr(precNone)
				issues := p.errors.values()
				if len(issues) != 1 || issues[0].DiagnosticCode() != "parser.elvis_grouping" ||
					!strings.Contains(issues[0].Message, "parentheses") {
					t.Errorf("%q: expected one parentheses diagnostic, got %v", source, issues)
					continue
				}
				if issues[0].Pos.Col != strings.Index(source, "?:")+1 {
					t.Errorf("%q: parentheses diagnostic should point to ?:, got %v", source, issues[0].Pos)
				}
			}
			for _, source := range []string{"(a ?: b) " + op + " c", "a ?: (b " + op + " c)", "(a " + op + " b) ?: c", "a " + op + " (b ?: c)"} {
				parse(t, "api example(): Boolean { return "+source+" }")
			}
		})
	}
	for _, source := range []string{"a ?: b + c", "a + b ?: c", "a ?: b ?: c", "(a) ?: (b + c)", "f(a ?: b) && c"} {
		parse(t, "api example(): Boolean { return "+source+" }")
	}
}

func TestElvisGroupingInConditionsAndWhenArms(t *testing.T) {
	for _, body := range []string{
		"if a ?: false && b { return true } return false",
		"for a ?: false && b { break } return false",
		"return when { a ?: false && b -> true else -> false }",
		"return when { b -> a ?: false && b else -> false }",
	} {
		tokens, lexErrors := lexer.New("api example(): Boolean { "+body+" }", "guard.luxo").Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		_, errors := New(tokens).Parse("guard.luxo")
		if len(errors) != 1 || !strings.Contains(errors[0].Message, "parentheses") {
			t.Errorf("%q: expected one parentheses diagnostic, got %v", body, errors)
		}
		parse(t, "api example(): Boolean { "+strings.Replace(body, "a ?: false", "(a ?: false)", 1)+" }")
	}
}

func TestElvisGroupingReportsEachOperatorOnce(t *testing.T) {
	for _, sample := range []struct {
		expression string
		errors     int
	}{
		{"a ?: b == c && d", 1},
		{"a ?: b == c && d ?: e == f", 2},
		{"a ?: b == c && (d ?: e)", 1},
	} {
		tokens, lexErrors := lexer.New(sample.expression, "guard.luxo").Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		p := New(tokens)
		p.parseExpr(precNone)
		if p.errors.len() != sample.errors {
			t.Errorf("%q: expected %d diagnostics, got %v", sample.expression, sample.errors, p.errors.values())
		}
	}
}

func BenchmarkParseElvisGrouping(b *testing.B) {
	for _, sample := range []struct {
		name, expression string
		errors           int
	}{
		{"grouped", "(flag ?: false) && allowed", 0},
		{"arithmetic", "count ?: base + 1", 0},
		{"rejected", "flag ?: false && allowed", 1},
	} {
		b.Run(sample.name, func(b *testing.B) {
			tokens := tokenize(b, "fn guard(): Boolean { return "+sample.expression+" }")
			b.ReportAllocs()
			for b.Loop() {
				_, errors := New(tokens).Parse("guard.luxo")
				if len(errors) != sample.errors {
					b.Fatal(errors)
				}
			}
		})
	}
}

func TestGroupingDiagnosticsAvoidGrowthForSmallFiles(t *testing.T) {
	var issues []Error
	allocations := testing.AllocsPerRun(20, func() {
		p := New(nil)
		for i := range 5 {
			p.elvisGroupingError(token.Position{Offset: i})
		}
		_, issues = p.Parse("guard.luxo")
	})
	if testing.CoverMode() == "" && allocations > 2 {
		t.Errorf("five diagnostics and the file used %.0f allocations, want at most 2", allocations)
	}
	for i, issue := range issues {
		if issue.Pos.Offset != i {
			t.Fatalf("lost diagnostic order: %v", issues)
		}
	}
	if len(issues) != 5 {
		t.Fatalf("lost diagnostics: %v", issues)
	}
}
