package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestTransactionResultTypes(t *testing.T) {
	result := analyze(t, `
model Item @noTime { id: Int @id label: String }

fn read(id: Int): String {
  val item = transaction {
    Item.find(id: id)
  }
  return item.label
}
fn nested(id: Int): Item { return transaction { transaction { Item.find(id: id) } } }
fn explicit(id: Int): Item { return transaction { return Item.find(id: id) } }
fn statement() { transaction {} }
fn doubles(values: [Int]): [Int] { return values.map { transaction { it * 2 } } }
fn none(): Int? { return transaction { null } }
fn close(done: Channel<Int>) { transaction { return done.close() } }
`)
	expectNoErrors(t, result)
	value := result.Files[0].Functions[0].Body.Stmts[0].(*ast.ValStmt).Value
	if got := value.GetTypeTag(); got != "Item" {
		t.Fatalf("transaction initializer type = %q, want Item", got)
	}
}

func TestTransactionNodePreservesValueAndScope(t *testing.T) {
	analyzer := newAnalyzer()
	block := &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.Literal{Kind: token.Int, Value: "1"}}}}
	expr := &ast.TransactionExpr{Body: block}
	if !isTransactionExpression(expr) {
		t.Fatal("explicit transaction node was missed")
	}
	if typ := analyzer.checkExpr(expr, analyzer.scope); typ == nil || typ.Kind != TypeInt || analyzer.queryCaptureScope != nil || analyzer.queryCaptureInTransaction {
		t.Fatalf("result = %v, capture scope = %v, transaction capture = %v", typ, analyzer.queryCaptureScope, analyzer.queryCaptureInTransaction)
	}
}

func TestTransactionResultErrors(t *testing.T) {
	expectError(t, analyze(t, `fn work(): Result<Int> @native
fn run(): Int { return transaction { work() }? }`), "Result<T> must be consumed directly")
	expectNoErrors(t, analyze(t, `fn work(): Result<Int> @native
fn more(n: Int): Result<Int> @native
fn run(): Int { return transaction { more(work()?)? } }`))
	for _, sample := range []struct{ name, body, want string }{
		{"wrong type", `return transaction { "wrong" }`, "return expects 'Int', got 'String'"},
		{"empty", `return transaction {}`, "transaction expression must end with a value"},
		{"void", `return transaction { touch() }`, "transaction expression must end with a value"},
		{"multiple values", `return transaction { await { 1 2 } }`, "transaction expression must produce one concrete value"},
		{"unknown list element", `return transaction { [] }`, "transaction expression must produce one concrete value"},
		{"escaping builder", `return transaction { Item.where(id: 1) }`, "transaction expression must produce one concrete value"},
		{"untyped null binding", `val result = transaction { null } return 0`, "null transaction result requires a declared nullable type"},
		{"requires block", `return transaction(1)`, "transaction requires one block"},
		{"return before value", `return transaction { if flag { return 2 } 1 }`, "return cannot exit a transaction expression"},
		{"explicit wrong type", `return transaction { return "bad" }`, "return expects 'Int', got 'String'"},
		{"early nested return", `val r = transaction { if flag { return 2 } return 1 } return r`, "return cannot exit a transaction expression"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, `model Item @noTime { id: Int @id } fn touch() {} fn run(flag: Boolean): Int { `+sample.body+` }`)
			expectError(t, result, sample.want)
		})
	}
}

func TestTransactionsInStatementBranches(t *testing.T) {
	expectNoErrors(t, analyze(t, `fn touch() @native
fn run() { return transaction { touch() } }`))
	expectNoErrors(t, analyze(t, `fn touch() @native
fn run(flag: Boolean): Int {
  when { flag -> (transaction { touch() }) else -> (transaction { touch() }) }
  return 1
}`))
	expectNoErrors(t, analyze(t, `fn transaction(n: Int): Int { return n + 1 }
fn run(): Int { transaction(1) return transaction(2) }`))
}
