package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestLetScopeTypesTheReceiver(t *testing.T) {
	result := analyze(t, `
type Profile { name: String let: Int }
fn preview(value: Profile?): String { return value?.let { it.name } ?: "" }
fn field(value: Profile): Int { return value.let }
fn named(it: String): String { return "left".let { right -> right + it } }
fn measure(value: [Int]?): Int { return value?.let { it.size } ?: -1 }
`)
	expectNoErrors(t, result)
}

func TestLetScopeRejectsInvalidValues(t *testing.T) {
	for _, sample := range []struct{ body, diagnostic string }{
		{`return value?.let { it.missing } ?: ""`, "has no field 'missing'"},
		{`return value?.let { a, b -> "" } ?: ""`, "let requires one block with at most one parameter"},
		{`return value?.let { touch() } ?: ""`, "let block must produce a typed value"},
		{`return Profile.let { "x" }`, "let requires a typed runtime receiver"},
		{`val untyped = null return ""`, "null initializer requires a declared nullable type"},
	} {
		t.Run(sample.body, func(t *testing.T) {
			expectError(t, analyze(t, `type Profile { name: String } fn touch() {} fn preview(value: Profile?): String { `+sample.body+` }`), sample.diagnostic)
		})
	}
}

func TestLetScopeRejectsMissingReturnValue(t *testing.T) {
	// The parser requires a value, but an independently constructed AST can omit it.
	a := newAnalyzer()
	block := &ast.LambdaExpr{Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.IfStmt{Condition: &ast.Ident{Name: "it"}, Then: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{}}}},
		&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "1"}},
	}}}
	a.checkScopeLetBlock(block, a.types["Boolean"], a.scope)
	expectError(t, &Result{Errors: a.errors}, "return expects 'Int', got 'Void'")
}

func TestLetScopeChecksReturnsFromAwait(t *testing.T) {
	for _, sample := range []string{
		`await { return "wrong" } 7`,
		`val value = await { return "wrong" 1 } value`,
	} {
		t.Run(sample, func(t *testing.T) {
			result := analyze(t, `fn probe(value: String?): Int { return value?.let { `+sample+` } ?: 4 }`)
			expectError(t, result, "return expects 'Int', got 'String'")
		})
	}
}

func TestLetInvalidatesCapturedSealedProof(t *testing.T) {
	result := analyze(t, sealedConstructorDeclaration+`
fn probe(value: Outcome): Int {
 var current = value
 return when(current) {
  is Success -> {
   val ok = "change".let {
    current = Outcome.Pending()
    true
   }
   current.value
  }
  else -> 0
 }
}
`)
	expectError(t, result, "has no field")
}
