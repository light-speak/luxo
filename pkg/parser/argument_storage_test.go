package parser

import (
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/token"
)

func TestParseManyArgumentsOwnTheirStorage(t *testing.T) {
	const count = 24
	arguments := make([]string, count)
	for index := range arguments {
		number := strconv.Itoa(index)
		arguments[index] = "field" + number + ": " + number
	}
	tokens, lexErrors := lexer.New("("+strings.Join(arguments, ", ")+")", "arguments.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	callee := &ast.Ident{Name: "receive"}
	var call *ast.CallExpr
	allocations := testing.AllocsPerRun(20, func() {
		parser := New(tokens)
		call = parser.parseCallArgs(token.Position{}, callee)
		if parser.errors.len() != 0 {
			t.Fatal(parser.errors.values())
		}
	})
	if len(call.Args) != count {
		t.Fatalf("parsed %d arguments, want %d", len(call.Args), count)
	}
	// Coverage instrumentation changes escape decisions for this parser.
	if testing.CoverMode() == "" && allocations > count+12 {
		t.Fatalf("parsed %d arguments with %.0f allocations", len(call.Args), allocations)
	}
	for index, argument := range call.Args {
		expected := strconv.Itoa(index)
		if argument.Name != "field"+expected || argument.Value.(*ast.Literal).Value != expected {
			t.Fatalf("argument %d changed: %+v", index, argument)
		}
	}
	other := New(tokens).parseCallArgs(token.Position{}, callee)
	call.Args[0].Name = "changed"
	if other.Args[0].Name != "field0" || call.Args[8].Name != "field8" {
		t.Fatal("argument storage was shared across calls or groups")
	}
}

func TestParseSingleArgumentOwnsCompactStorage(t *testing.T) {
	for _, input := range []string{"(1)", "(value: 1)"} {
		t.Run(input, func(t *testing.T) {
			tokens, lexErrors := lexer.New(input, "arguments.luxo").Tokenize()
			if len(lexErrors) != 0 {
				t.Fatal(lexErrors)
			}
			callee := &ast.Ident{Name: "receive"}
			var call *ast.CallExpr
			allocations := testing.AllocsPerRun(20, func() {
				p := New(tokens)
				call = p.parseCallArgs(token.Position{}, callee)
				if p.errors.len() != 0 {
					t.Fatal(p.errors.values())
				}
			})
			if testing.CoverMode() == "" && allocations > 2 {
				t.Errorf("one argument and its literal used %.0f allocations, want at most 2", allocations)
			}
			other := New(tokens).parseCallArgs(token.Position{}, callee)
			call.Args[0].Name = "changed"
			if other.Args[0].Name == "changed" || other.Args[0].Value.(*ast.Literal).Value != "1" {
				t.Fatal("argument contents or ownership changed")
			}
		})
	}
}

func TestRelationKeysShareStorageWithoutAliasing(t *testing.T) {
	for _, input := range []string{"(ownerId -> id)", "(/*key*/ ownerId // note\n -> /*target*/id)"} {
		tokens, issues := lexer.New(input, "mapping.luxo").Tokenize()
		if len(issues) != 0 {
			t.Fatal(issues)
		}
		var args []*ast.NamedArg
		n := testing.AllocsPerRun(100, func() {
			p := New(tokens)
			args = p.parseByFields(true)
		})
		if n > 1 {
			t.Errorf("want a single mapping allocation, got %v", n)
		}
		next := New(tokens).parseByFields(true)
		args[0].Value.(*ast.Ident).Name = "other"
		if args[1].Value.(*ast.Ident).Name != "id" || next[0].Value.(*ast.Ident).Name != "ownerId" {
			t.Error("aliased argument values")
		}
	}
}
