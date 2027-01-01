package parser

import (
	"strconv"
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

func TestWhenReceiveConditionAfterBareValue(t *testing.T) {
	const source = `fn choose(left: Channel<Int>, right: Channel<Int>): Int {
  return when {
    <-left -> 1
    <-(right) -> 2
  }
}`
	file := parse(t, source)
	expr := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
	if len(expr.Branches) != 2 {
		t.Fatalf("expected two receive arms, got %d", len(expr.Branches))
	}
	for i, expected := range []struct{ channel, value string }{{"left", "1"}, {"right", "2"}} {
		branch := expr.Branches[i]
		condition := branch.Condition.(*ast.UnaryExpr)
		if condition.Op != "<-" || condition.Value.(*ast.Ident).Name != expected.channel {
			t.Fatalf("wrong receive condition: %#v", condition)
		}
		if branch.Body.(*ast.Literal).Value != expected.value {
			t.Fatalf("wrong body for %s: %#v", expected.channel, branch.Body)
		}
	}
}

func TestWhenRejectsAdjacentSubscripts(t *testing.T) {
	for _, sample := range []struct{ name, arms string }{
		{"bare", "<-left -> items[0]\n (<-right) -> 2"},
		{"yield", "<-left -> yield items[0]\n (<-right) -> 2"},
		{"throw", "<-left -> throw items[0]\n (<-right) -> 2"},
		{"condition", "items[0] -> 1 else -> 2"},
		{"string", "flag -> \"样例\"[0] -> 2"},
		{"template", "flag -> \"sample ${name} end\"[0] -> 2"},
		{"empty template tail", "flag -> \"sample ${name}\"[0] -> 2"},
		{"escaped quote", "flag -> \"abc\\\"def\"[0] -> 2"},
		{"multiline", "flag -> \"first\nlast\"[0] -> 2"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "fn choose(): Int { return when { " + sample.arms + " } }\nfn after(): Int { return 7 }"
			file, issues := parseWithErrors(t, source)
			if len(issues) != 1 || issues[0].Pos.Offset != strings.Index(source, "[0]") || !strings.Contains(issues[0].Message, "list subscripts are unsupported") {
				t.Fatalf("expected the subscript diagnostic at the bracket, got %v", issues)
			}
			if len(file.Functions) == 0 || file.Functions[len(file.Functions)-1].Name != "after" {
				t.Fatalf("parser did not recover at the next declaration: %#v", file.Functions)
			}
		})
	}
}

func TestWhenKeepsSeparateListConditions(t *testing.T) {
	for _, separator := range []string{" ", "\n"} {
		source := "fn choose(values: [Int]): Int { return when (values) { [1] -> 1" + separator + "[2] -> 2 } }"
		file := parse(t, source)
		when := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
		if len(when.Branches) != 2 {
			t.Fatalf("expected two branches with separator %q, got %d", separator, len(when.Branches))
		}
		condition, ok := when.Branches[1].Condition.(*ast.ListExpr)
		if !ok || len(condition.Items) != 1 || condition.Items[0].(*ast.Literal).Value != "2" {
			t.Fatalf("expected a separate list condition with separator %q, got %#v", separator, when.Branches[1].Condition)
		}
	}
}

func TestWhenKeepsMultilineCallInReceiveCondition(t *testing.T) {
	const source = `fn selected(c: Channel<Int>): Channel<Int> { return c }
fn choose(left: Channel<Int>, right: Channel<Int>): Int {
  return when {
    <-left -> 1
    <-selected
      (right) -> 2
  }
}`
	file := parse(t, source)
	expr := file.Functions[1].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
	if len(expr.Branches) != 2 {
		t.Fatalf("expected two receive arms, got %d", len(expr.Branches))
	}
	if _, ok := expr.Branches[0].Body.(*ast.Literal); !ok {
		t.Fatalf("first result absorbed receive operator: %#v", expr.Branches[0].Body)
	}
	receive, ok := expr.Branches[1].Condition.(*ast.UnaryExpr)
	if !ok || receive.Op != "<-" {
		t.Fatalf("expected receive condition, got %#v", expr.Branches[1].Condition)
	}
	call := receive.Value.(*ast.CallExpr)
	if call.Func.(*ast.Ident).Name != "selected" || len(call.Args) != 1 || call.Args[0].Value.(*ast.Ident).Name != "right" {
		t.Fatalf("wrong multiline receive operand: %#v", call)
	}
}

func TestWhenReceiveCallKeepsAnArgumentThatAlsoReceives(t *testing.T) {
	for _, callee := range []string{"selected", "selector.choose"} {
		source := "fn choose(): Int { return when {\n <-left -> 1\n <-" + callee + "\n  (<-indexes) -> 2\n } }"
		file := parse(t, source)
		w := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
		if len(w.Branches) != 2 {
			t.Fatalf("expected two receive arms, got %d", len(w.Branches))
		}
		first, ok := w.Branches[0].Body.(*ast.Literal)
		if !ok || first.Value != "1" {
			t.Fatalf("body absorbed a multiline call: %#v", w.Branches[0].Body)
		}
		call := w.Branches[1].Condition.(*ast.UnaryExpr).Value.(*ast.CallExpr)
		arg := call.Args[0].Value.(*ast.UnaryExpr)
		if arg.Op != "<-" || arg.Value.(*ast.Ident).Name != "indexes" {
			t.Fatalf("lost receive argument: %#v", arg)
		}
	}
}

func TestWhenGroupedReceiveAfterNonChannelValue(t *testing.T) {
	for _, body := range []string{"-1", "-value", "!enabled", "Task { id: 1 }", "async { out <- 1 }", "throw error.NotFound", "yield value"} {
		t.Run(body, func(t *testing.T) {
			source := "fn choose() { when { <-a -> " + body + "\n <-selected\n (<-indexes) -> 2\n <-b -> 3 } }"
			f := parse(t, source)
			w := f.Functions[0].Body.Stmts[0].(*ast.ExprStmt).Expr.(*ast.WhenExpr)
			if len(w.Branches) != 3 {
				t.Fatalf("lost a receive arm after %q", body)
			}
			recv := w.Branches[1].Condition.(*ast.UnaryExpr)
			call, ok := recv.Value.(*ast.CallExpr)
			if !ok || call.Func.(*ast.Ident).Name != "selected" || len(call.Args) != 1 {
				t.Fatalf("lost a call after %q: %#v", body, recv)
			}
		})
	}
}

func TestWhenNestedCompoundReceiveKeepsPrecedence(t *testing.T) {
	const depth = 32
	source := "fn choose(): Int { return " + strings.Repeat("when { <-left -> 1\n <-pick(", depth) +
		"0" + strings.Repeat(") + 1 -> 2 }", depth) + " }"
	file := parse(t, source)
	value := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value
	for i := 0; i < depth; i++ {
		w := value.(*ast.WhenExpr)
		if len(w.Branches) != 2 {
			t.Fatalf("lost arm at depth %d", i)
		}
		add := w.Branches[1].Condition.(*ast.BinaryExpr)
		recv := add.Left.(*ast.UnaryExpr)
		if add.Op != "+" || recv.Op != "<-" {
			t.Fatalf("changed precedence at depth %d", i)
		}
		value = recv.Value.(*ast.CallExpr).Args[0].Value
	}
	if value.(*ast.Literal).Value != "0" {
		t.Fatalf("lost final argument: %#v", value)
	}
}

func TestWhenKeepsOrdinaryMultilineSendBeforeGroupedCondition(t *testing.T) {
	const source = `fn choose(ready: Boolean, score: Int, output: Channel<Int>) {
  when {
    ready -> output
      <- 1
    (score < 0) -> output <- 2
  }
}`
	file := parse(t, source)
	expr := file.Functions[0].Body.Stmts[0].(*ast.ExprStmt).Expr.(*ast.WhenExpr)
	if len(expr.Branches) != 2 {
		t.Fatalf("expected two conditions, got %d", len(expr.Branches))
	}
	send := expr.Branches[0].Body.(*ast.BinaryExpr)
	condition := expr.Branches[1].Condition.(*ast.BinaryExpr)
	if send.Op != "<-" || send.Right.(*ast.Literal).Value != "1" || condition.Op != "<" {
		t.Fatalf("wrong send or grouped condition: %#v, %#v", send, condition)
	}
}

func TestWhenKeepsMultilineSendBeforeReceiveArm(t *testing.T) {
	for _, condition := range []string{
		"<-right",
		"((<-right))",
		"(<-Channel<Int>(1))",
		"(<- <-channels)",
		"(<-Channel<Channel<Int>>(1))",
	} {
		t.Run(condition, func(t *testing.T) {
			assertMultilineSendBeforeReceiveArm(t, condition)
		})
	}
}

func assertMultilineSendBeforeReceiveArm(t *testing.T, condition string) {
	t.Helper()
	source := `fn choose(left: Channel<Int>, right: Channel<Int>, channels: Channel<Channel<Int>>, output: Channel<Int>) {
  when {
    <-left -> output
      <- 1
    ` + condition + ` -> output
      <- 2
  }
}`
	file := parse(t, source)
	expr := file.Functions[0].Body.Stmts[0].(*ast.ExprStmt).Expr.(*ast.WhenExpr)
	if len(expr.Branches) != 2 {
		t.Fatalf("expected two receive arms, got %d", len(expr.Branches))
	}
	for i, value := range []string{"1", "2"} {
		body, ok := expr.Branches[i].Body.(*ast.BinaryExpr)
		if !ok || body.Op != "<-" || body.Left.(*ast.Ident).Name != "output" || body.Right.(*ast.Literal).Value != value {
			t.Fatalf("multiline send changed: %#v", expr.Branches[i].Body)
		}
	}
	if receive, ok := expr.Branches[1].Condition.(*ast.UnaryExpr); !ok || receive.Op != "<-" {
		t.Fatalf("wrong receive condition: %#v", expr.Branches[1].Condition)
	}
}

func TestWhenReceiveBoundaryKeepsArmDiagnostic(t *testing.T) {
	const source = `fn choose(): Int {
  return when {
    <-left -> when {
      <-left -> value ?: fallback == 2
      <-right -> 1
    }
    (<-selected(value ?: fallback == 3)) -> 2
  }
}`
	tokens, lexErrors := lexer.New(source, "when.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, issues := New(tokens).Parse("when.luxo")
	if len(file.Functions) != 1 || len(issues) != 2 || issues[0].Pos.Line != 4 || issues[1].Pos.Line != 7 {
		t.Fatalf("expected the original arm diagnostic, got %v", issues)
	}
	for _, issue := range issues {
		if !strings.Contains(issue.Message, "parentheses") {
			t.Fatalf("unexpected arm diagnostic: %v", issue)
		}
	}
}

func TestWhenKeepsNestedAndGroupedReceives(t *testing.T) {
	const source = `fn choose(first: Channel<Int>, second: Channel<Int>, fallback: Channel<Int>): Int {
  return when {
    <-first -> when {
      <-first -> (1 + (<-fallback))
      <-second -> 2
    }
    <-selected
      (second) -> 3
  }
}`
	file := parse(t, source)
	outer := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
	inner, ok := outer.Branches[0].Body.(*ast.WhenExpr)
	if !ok {
		t.Fatalf("nested when absorbed the next receive condition: %#v", outer.Branches[0].Body)
	}
	if len(outer.Branches) != 2 || len(inner.Branches) != 2 {
		t.Fatalf("receive arms missing: outer = %d, inner = %d", len(outer.Branches), len(inner.Branches))
	}
	sum := inner.Branches[0].Body.(*ast.BinaryExpr)
	receive := sum.Right.(*ast.UnaryExpr)
	if sum.Op != "+" || receive.Op != "<-" || receive.Value.(*ast.Ident).Name != "fallback" {
		t.Fatalf("wrong grouped receive: %#v", sum)
	}
}

func TestWhenReceiveBoundaryAfterUnparenthesizedOperand(t *testing.T) {
	for _, body := range []string{
		"throw fault", "yield value", "output <- <-input",
		"output <-\n <-input", "output\n <- <-input + 1", "config.value",
	} {
		for _, condition := range []string{"<-right", "(<-right)"} {
			t.Run(body+"/"+condition, func(t *testing.T) {
				source := "fn choose() { when { <-left -> " + body + "\n " + condition + " -> 2 } }"
				file := parse(t, source)
				expr := file.Functions[0].Body.Stmts[0].(*ast.ExprStmt).Expr.(*ast.WhenExpr)
				if len(expr.Branches) != 2 {
					t.Fatalf("expected two receive arms, got %d", len(expr.Branches))
				}
				if receive, ok := expr.Branches[1].Condition.(*ast.UnaryExpr); !ok || receive.Op != "<-" || receive.Value.(*ast.Ident).Name != "right" {
					t.Fatalf("wrong receive condition: %#v", expr.Branches[1].Condition)
				}
			})
		}
	}
}

func TestWhenReceiveBoundaryKeepsCompoundConditionForSemanticCheck(t *testing.T) {
	for _, suffix := range []string{"+ 1", "?: fallback", "..5", "+ 1..5"} {
		t.Run(suffix, func(t *testing.T) {
			src := "fn choose(): Int { return when { <-left -> 1\n <-right " + suffix + " -> 2 } }"
			file := parse(t, src)
			expr := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
			if len(expr.Branches) != 2 {
				t.Fatalf("expected two arms, got %d", len(expr.Branches))
			}
			left := expr.Branches[1].Condition
			if strings.HasSuffix(suffix, "..5") {
				left = left.(*ast.RangeExpr).Start
			}
			if strings.HasPrefix(suffix, "+") {
				sum := left.(*ast.BinaryExpr)
				if sum.Op != "+" {
					t.Fatalf("lost sum: %#v", sum)
				}
				left = sum.Left
			} else if suffix == "?: fallback" {
				left = left.(*ast.ElvisExpr).Left
			}
			receive := left.(*ast.UnaryExpr)
			if receive.Op != "<-" || receive.Value.(*ast.Ident).Name != "right" {
				t.Fatalf("receive precedence changed: %#v", left)
			}
		})
	}
}

func TestWhenReceiveCannotRetagAnUnrelatedOperand(t *testing.T) {
	_, issues := parseWithErrors(t, "fn choose() { when { <-left -> 1\n <-right is Type -> 2 } }")
	if len(issues) == 0 {
		t.Fatal("an is pattern cannot be folded into a channel receive")
	}
	// A caller must supply the actual operand, not another occurrence of the same name.
	left := &ast.Ident{Name: "right"}
	expr := &ast.BinaryExpr{Op: "+", Left: left, Right: &ast.Literal{Value: "1"}}
	if whenReceiveCondition(expr, &ast.Ident{Name: left.Name}, left.Pos) != nil || expr.Left != left {
		t.Fatal("rewrote an unrelated operand")
	}
}

func TestWhenKeepsMultilineCallsContainingNestedReceiveArms(t *testing.T) {
	const depth = 8
	source := `fn choose(): Int { return ` +
		strings.Repeat("when {\n <-left -> selected\n (<-pick(", depth) + "1" +
		strings.Repeat("))\n <-right -> 2\n }", depth) + " }"
	file := parse(t, source)
	var value ast.Expr = file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value
	for range depth {
		expr := value.(*ast.WhenExpr)
		if len(expr.Branches) != 2 {
			t.Fatalf("expected two receive arms, got %d", len(expr.Branches))
		}
		call := expr.Branches[0].Body.(*ast.CallExpr)
		receive := call.Args[0].Value.(*ast.UnaryExpr)
		value = receive.Value.(*ast.CallExpr).Args[0].Value
	}
	if value.(*ast.Literal).Value != "1" {
		t.Fatalf("innermost value changed: %#v", value)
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
	for _, body := range []string{"f(value)", "target <- value", "f(target\n <- value)"} {
		source := "fn choose(): Int { return when { ready -> " + body + " -> 2 else -> 3 } }"
		tokens, lexErrors := lexer.New(source, "when.luxo").Tokenize()
		if len(lexErrors) != 0 {
			t.Fatal(lexErrors)
		}
		_, issues := New(tokens).Parse("when.luxo")
		if len(issues) == 0 {
			t.Fatalf("accepted an arrow after %q without a new condition", body)
		}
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

func BenchmarkParseNestedWhenReceiveArms(b *testing.B) {
	for _, depth := range []int{2, 8, 32, 128} {
		b.Run(strconv.Itoa(depth), func(b *testing.B) {
			source := `fn choose(left: Channel<Int>, right: Channel<Int>): Int { return ` +
				strings.Repeat("when {\n <-left -> ", depth) + "1" +
				strings.Repeat("\n <-right -> 2\n }", depth) + " }"
			tokens := tokenize(b, source)
			b.ReportAllocs()
			for b.Loop() {
				if _, issues := New(tokens).Parse("nested.luxo"); len(issues) != 0 {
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

func TestWhenArmUsesStringEnd(t *testing.T) {
	for _, literal := range []string{"\"first\nlast\"", "\"x ${name} first\nlast\"", "\"\\n\""} {
		condition := "fn f(): Int { return when { <-left -> " + literal
		for _, space := range []string{" ", "\n"} {
			file := parse(t, "fn f(): String { return when(items) { [1] -> "+literal+space+"[2] -> \"other\" } }")
			expr := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
			if len(expr.Branches) != 2 {
				t.Fatalf("lost separated list condition after %q", literal)
			}
		}
		_, issues := parseWithErrors(t, condition+" <-right -> 2 } }")
		if len(issues) == 0 {
			t.Errorf("treated end of %q as a line break", literal)
		}
		file := parse(t, condition+"\n <-right -> 2 } }")
		expr := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
		if len(expr.Branches) != 2 {
			t.Fatalf("lost receive after %q", literal)
		}
	}
}

func TestOrdinaryWhenReceiveKeepsCallOnlyArguments(t *testing.T) {
	for _, args := range []string{"()", "(input, 1)", "(input: input)", "(input,)", "(pick(input, 2), 3)"} {
		t.Run(args, func(t *testing.T) {
			source := "fn choose(): Int { return when { ready -> value\n <-pick\n " + args + " == 0 -> 2\n else -> 3 } }"
			file := parse(t, source)
			expr := file.Functions[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.WhenExpr)
			if len(expr.Branches) != 2 || expr.Branches[0].Body.(*ast.Ident).Name != "value" {
				t.Fatalf("first arm changed: %#v", expr.Branches)
			}
			cond := expr.Branches[1].Condition.(*ast.BinaryExpr)
			recv := cond.Left.(*ast.UnaryExpr)
			call := recv.Value.(*ast.CallExpr)
			if cond.Op != "==" || recv.Op != "<-" || call.Func.(*ast.Ident).Name != "pick" {
				t.Fatalf("lost receive call: %#v", cond)
			}
		})
	}
}

func BenchmarkParseNestedWhenReceiveComparisons(b *testing.B) {
	for _, depth := range []int{2, 8, 32, 128} {
		b.Run(strconv.Itoa(depth), func(b *testing.B) {
			source := "fn choose(): Int { return " + strings.Repeat("when { ready -> value\n <-pick(", depth) + "0" + strings.Repeat(") == 0 -> 2\n else -> 3 }", depth) + " }"
			tokens := tokenize(b, source)
			b.ReportAllocs()
			for b.Loop() {
				if _, issues := New(tokens).Parse("nested.luxo"); len(issues) != 0 {
					b.Fatal(issues)
				}
			}
		})
	}
}

// A candidate before the call in a for condition cannot end that arm.
// Keep both the full loop and the unexpected arrow so recovery reports it.
func TestWhenArmIgnoresAnIncompletePrefix(t *testing.T) {
	tokens, issues := lexer.New("for accepts\n(value) { 1 } -> 2", "guard.luxo").Tokenize()
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	p := New(tokens)
	body := p.parseWhenBody(&whenReceiveArm{boundary: 2})
	if _, ok := body.(*ast.ForStmt); !ok || p.current().Val != "->" || p.errors.len() != 0 {
		t.Fatalf("wrong recovery after invalid split: %T, %v, %v", body, p.current(), p.errors.values())
	}
}

func TestWhenMalformedOperandDoesNotEndTheArm(t *testing.T) {
	tokens, issues := lexer.New("for +\n(value)", "guard.luxo").Tokenize()
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	if newWhenLine(tokens[1], tokens[2].Pos.Line) {
		t.Fatal("operator mistaken for a complete arm")
	}
}
