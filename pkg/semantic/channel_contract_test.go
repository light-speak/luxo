package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestChannelCloseIgnoresNonChannelReceiver(t *testing.T) {
	a := &Analyzer{}
	scope := NewScope()
	scope.Define(&Symbol{Name: "value", Kind: SymVariable, Type: &ResolvedType{Kind: TypeInt}})
	call := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "value"}, Field: "close"}}
	if result, handled := a.checkChannelCall(call, scope); result != nil || handled {
		t.Fatal("non-channel receiver treated as a channel")
	}
}

func TestTypedChannelContract(t *testing.T) {
	for _, body := range []string{
		`val ch = Channel<Int>(1) ch <- 42 return <-ch`,
		`val ch: Channel<Int> = Channel<Int>(1) ch <- 42 return <-ch`,
		`val ch = Channel<[Int]>(1) ch <- [42] val result = <-ch return result.size`,
		`val inbox = Channel<Channel<Int?>>(1) val values: Channel<Int?> = Channel(1) inbox <- values val received = <-inbox received <- null return 1`,
		`val ch: Channel<Int> = Channel(1) ch <- 42 return <-ch`,
		`val ch: Channel<String> = Channel(1) ch <- "ok" ch.close() for item in ch { return 1 } return 0`,
		`val ch: Channel<Int> = Channel(1) return when { <-ch -> 1 else -> 0 }`,
		`val left: Channel<Int> = Channel(1)
val right: Channel<Int> = Channel(1)
left <- 1
right <- 2
return when {
  <-left -> 1
  <-right -> 2
}`,
	} {
		result := analyze(t, `api probe(): Int { `+body+` }`)
		if len(result.Errors) != 0 {
			t.Fatal(result.Errors)
		}
	}
}

func TestChannelSelectWithMultilineReceiveOperand(t *testing.T) {
	const source = `fn selected(c: Channel<Int>): Channel<Int> { return c }
fn choose(left: Channel<Int>, right: Channel<Int>): Int {
  return when {
    <-left -> 1
    <-selected
      (right) -> 2
  }
}`
	if result := analyze(t, source); len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
}

func TestChannelSelectDistinguishesGroupedOperandFromMultilineCall(t *testing.T) {
	const source = `fn selected(index: Int): Channel<Int> {
  val result: Channel<Int> = Channel(1)
  result <- index
  return result
}
fn choose(left: Channel<Int>, indexes: Channel<Int>, nested: Channel<Channel<Int>>, output: Channel<Int>) {
  when {
    <-left -> output
      <- 1
    (<- <-nested) -> output <- 2
    <-selected
      ((<-indexes) + 1) -> output <- 3
  }
}
fn lookup(left: Channel<Int>, indexes: Channel<Int>): Int {
  return when {
    <-left -> 1
    <-selected
      (<-indexes) -> 2
  }
}
fn score(left: Channel<Int>, indexes: Channel<Int>, value: Int): Int {
  return when {
    <-left -> -value
    <-selected
      (<-indexes) -> 2
    <-indexes -> 3
  }
}
fn ready(left: Channel<Int>, indexes: Channel<Int>, enabled: Boolean): Boolean {
  return when {
    <-left -> !enabled
    <-selected
      (<-indexes) -> true
    else -> false
  }
}
fn missing(left: Channel<Int>, indexes: Channel<Int>): Int {
  return when {
    <-left -> throw error.NotFound
    <-selected
      (<-indexes) -> 2
  }
}
fn dispatch(left: Channel<Int>, indexes: Channel<Int>, output: Channel<Int>) {
  when {
    <-left -> async { output <- 1 }
    <-selected
      (<-indexes) -> output <- 2
  }
}`
	if result := analyze(t, source); len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
}

func TestTypedChannelRejectsInvalidOperations(t *testing.T) {
	for _, body := range []string{
		`val ch: Channel<Int> = Channel<String>(1) return 1`,
		`val ch: Channel<Int> = Channel<Phantom>(1) return 1`,
		`val ch: Channel<Int> = Channel<Int, String>(1) return 1`,
		`val ch: Channel<Int> = Channel<>(1) return 1`,
		`val ch: Channel<Int> = Channel<Int?>(1) return 1`,
		`val ch: Channel<Int> = Channel<[Int]>(1) return 1`,
		`val ch = Channel<Phantom>(1) return 1`,
		`val ch = Channel<Int>(1) ch <- "no" return 1`,
		`val ch = Channel(1) return 1`,
		`return Channel(1)`,
		`1.close() return 1`,
		`val ch: Channel<Int> = Channel(1) ch <- "bad" return 1`,
		`val ch: Channel<Int> = Channel("bad") return 1`,
		`val ch: Channel<Int> = Channel(-1) return 1`,
		`val ch: Channel<Int> = Channel(1, 2) return 1`,
		`val ch: Channel<Int> = Channel(1) ch.close(1) return 1`,
		`val ch: Channel<Int, String> = Channel(1) return 1`,
		`val ch: Channel = Channel(1) return 1`,
		`return <-1`,
		`1 <- 2 return 1`,
		`val ch: Channel<String> = Channel(1) return when { <-ch -> { value -> value } else -> 1 }`,
		`val ch: Channel<Int> = Channel(1) return when { <-ch -> 1 true -> 2 else -> 0 }`,
		`val ch: Channel<Int> = Channel(1) return when { <-ch -> { first, second -> 1 } else -> 0 }`,
	} {
		t.Run(body, func(t *testing.T) {
			if result := analyze(t, `api probe(): Int { `+body+` }`); len(result.Errors) == 0 {
				t.Fatal("invalid channel accepted")
			}
		})
	}
}

func TestChannelRejectsTupleElements(t *testing.T) {
	for _, test := range []struct{ name, source string }{
		{"inferred", `fn probe() { val ch = Channel<(Int, String)>(1) }`},
		{"declared", `fn probe() { val ch: Channel<(Int, String)> = Channel(1) }`},
		{"nullable nested channel", `fn probe() { val ch = Channel<Channel<(Int, String)>?>(1) }`},
		{"nested", `fn probe() { val ch = Channel<Channel<(Int, String)>>(1) }`},
		{"nested in list element", `fn probe() { val ch = Channel<[Channel<(Int, String)>]>(1) }`},
		{"local parameter", `fn probe(ch: Channel<(Int, String)>) {}`},
		{"native return", `fn probe(): Result<Channel<Channel<(Int, String)>>> @native`},
		{"api local", `api probe(): Int { val ch = Channel<(Int, String)>(1) return 1 }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := analyze(t, test.source)
			column := strings.Index(test.source, "(Int, String)") + 1
			for _, diagnostic := range result.Errors {
				if strings.Contains(diagnostic.Message, "tuple cannot be a Channel element") {
					if diagnostic.Pos.Line != 1 || diagnostic.Pos.Col != column {
						t.Fatalf("diagnostic position = %v, want 1:%d", diagnostic.Pos, column)
					}
					return
				}
			}
			t.Fatalf("missing tuple channel diagnostic: %v", result.Errors)
		})
	}
}

func TestChannelRejectsIncompleteElement(t *testing.T) {
	a := New()
	a.resolveTypeRef(&ast.TypeRef{Name: "Channel", TypeArgs: []*ast.TypeRef{nil}}, token.Position{})
	if len(a.errors) == 0 || !strings.Contains(a.errors[0].Message, "Channel requires") {
		t.Fatalf("missing element type: %v", a.errors)
	}
}

func TestWhenReceiveAsAnOrdinaryCondition(t *testing.T) {
	for _, sample := range []struct{ name, source string }{
		{"subject", "fn choose(n: Int, ch: Channel<Int>): Int { return when(n) { 0 -> 0\n <-ch -> 1\n else -> 2 } }"},
		{"boolean", "fn choose(flag: Boolean, ch: Channel<Int>): Int { return when { flag -> 0\n <-ch == 1 -> 1\n else -> 2 } }"},
		{"arithmetic", "fn choose(flag: Boolean, ch: Channel<Int>): Int { return when { flag -> 0\n <-ch + 1 == 2 -> 1\n else -> 2 } }"},
		{"named result", "fn choose(flag: Boolean, ch: Channel<Int>, result:Int): Int { return when { flag -> result\n <-ch + 1 == 2 -> 1\n else -> 2 } }"},
		{"multiline channel call", `fn pick(input: Channel<Int>, marker: Int): Channel<Int> { return input }
fn choose(ready: Boolean, input: Channel<Int>, value: Int): Int {
  return when {
    ready -> value
    <-pick
      (input, 1) == 0 -> 2
    else -> 3
  }
}`},
		{"named value and receive argument", `fn selected(i: Int): Channel<Int> { val ch: Channel<Int> = Channel(1) ch <- i return ch }
fn choose(a: Channel<Int>, indexes: Channel<Int>, value: Int): Int {
  return when {
    <-a -> value
    <-selected(<-indexes) -> 2
  }
}`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expectNoErrors(t, analyze(t, sample.source))
		})
	}
}
