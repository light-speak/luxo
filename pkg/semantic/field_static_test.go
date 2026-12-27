package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestFieldRuntimeDependencies(t *testing.T) {
	const model = "model Item @noTime { id: Int @id "
	for _, tc := range []struct {
		name  string
		decls string
		field string
		want  string
	}{
		{"read", "", "secret: String? @visible(Item.exists())", "@visible cannot use application runtime"},
		{"native", "fn allowed(): Result<Boolean> @native\n", "secret: String? @visible(allowed()?)", "@visible cannot use application runtime"},
		{"transform", "fn replacement(): Int { return Item.count() }\n", "value: Int @transform { replacement() }", "@transform cannot use application runtime"},
		{"save", "fn replacement(): Int { return count(Item) }\nfn prepare(value: Int): Int { return value + replacement() }\n", "value: Int @beforeSave { prepare(it) }", "@beforeSave cannot use application runtime"},
		{"builder", "fn allowed(): Boolean { val query = Item.where(id > 0) return query.exists() }\n", "secret: String? @visible(allowed())", "@visible cannot use application runtime (where)"},
		{"transaction", "", "secret: String? @visible(transaction { true })", "@visible cannot use application runtime (transaction)"},
		{"await", "", "secret: String? @visible(await { true })", "@visible cannot use application runtime (await)"},
		{"emit", "event Changed(id: Int)\nfn prepare(value: Int): Int { emit Changed(id: value) return value }\n", "value: Int @beforeSave { prepare(it) }", "@beforeSave cannot use application runtime (emit)"},
		{"recursive", "fn a(value: Int): Boolean { if value == 0 { return Item.exists() } return b(value - 1) }\nfn b(value: Int): Boolean { return a(value) }\n", "secret: String? @visible(b(1))", "@visible cannot use application runtime (exists)"},
		{"default", "fn allowed(value: Boolean = Item.exists()): Boolean { return value }\n", "secret: String? @visible(allowed())", "must be a compile-time constant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectError(t, analyze(t, tc.decls+model+tc.field+" }"), tc.want)
		})
	}
}

func TestFieldStaticExpressions(t *testing.T) {
	expectNoErrors(t, analyze(t, `
fn count(value: Int = 2): Int { return value }
fn transaction(value: Int): Int { return count(value) }
fn parity(value: Int): Boolean {
  if value == 0 { return true }
  return !parity(value - 1)
}
model Item @noTime {
  id: Int @id
  secret: String? @visible(parity(transaction(count())) && my.id > 0)
  value: Int @transform { transaction(it) } @beforeSave { count(it) }
  other: Boolean @beforeSave { [1, 2].any { it > 0 } }
}
type Payload { secret: String? @visible(parity(2)) }
type Box<T> { value: T }
type Boxed { secret: String? @visible(Box<Int>(value: 1).value == 1) }
interface Projection { secret: String? @visible(true) }
extend Item { extra: String? @visible(true) }
`))
}

func TestFieldRuntimeDependenciesExplicitTransactionNode(t *testing.T) {
	file := parseFileWithName(t, `
type Payload { secret: String? @visible(transaction { true }) }
`, "test.luxo")
	directive := file.Types[0].Fields[0].Directives[0]
	call := directive.SingleExpression().(*ast.CallExpr)
	directive.Args[0].Value = &ast.TransactionExpr{Pos: call.Pos, Body: call.Args[0].Value.(*ast.LambdaExpr).Body}
	expectError(t, Analyze([]*ast.File{file}), "@visible cannot use application runtime (transaction)")
}

func TestFieldRuntimeDependenciesUseModuleFunction(t *testing.T) {
	runtime := parseFileWithName(t, `
model Item @noTime { id: Int @id secret: String? @visible(allowed()) }
fn allowed(): Boolean { return Item.exists() }
`, "origin/live/model.luxo")
	fixed := parseFileWithName(t, `
model Record @noTime { id: Int @id secret: String? @visible(allowed()) }
`, "origin/fixed/model.luxo")
	local := parseFileWithName(t, "fn allowed(): Boolean { return true }", "origin/fixed/local.luxo")
	remote := parseFileWithName(t, `
model Remote @noTime { id: Int @id secret: String? @visible(allowed()) }
`, "origin/remote/model.luxo")
	result := AnalyzeModules([]*ast.File{runtime, fixed, local, remote})
	if len(result.Errors) != 2 || result.Errors[0].Pos.File != runtime.Name || result.Errors[1].Pos.File != remote.Name {
		t.Fatalf("expected errors for runtime and unavailable helpers, got %v", result.Errors)
	}
	expectError(t, result, "@visible cannot use application runtime (exists)")
	expectError(t, result, "@visible cannot use application runtime (allowed)")
}

func TestFieldRuntimeDependenciesAcrossFiles(t *testing.T) {
	first := parseFileWithName(t, `
model Item @noTime {
  id: Int @id
  first: String? @visible(canSee())
  second: String? @visible(canSee())
}
`, "origin/view/model.luxo")
	last := parseFileWithName(t, `
fn canSee(): Boolean { return Item.exists() }
`, "origin/view/permission.luxo")
	result := AnalyzeModules([]*ast.File{first, last})
	if len(result.Errors) != 2 {
		t.Fatalf("expected both uses to be diagnosed, got %v", result.Errors)
	}
	for i, err := range result.Errors {
		if err.Pos.File != first.Name || err.Pos.Line != 4+i || !strings.Contains(err.Message, "@visible cannot use application runtime (exists)") {
			t.Errorf("wrong field context: %v", err)
		}
	}
}
