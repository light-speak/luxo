package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestQueryBuilderMetadataRequiresKnownModel(t *testing.T) {
	a := newAnalyzer()
	row := &ResolvedType{Kind: TypeModel, Name: "Item"}
	a.types[row.Name] = row
	expr := &ast.Ident{Name: "query"}
	for _, tag := range []string{"Item", "MissingQueryBuilder", "IntQueryBuilder"} {
		expr.SetQueryBuilderTypeMetadata(tag, false, false)
		if got := a.resolvedExprType(expr); got != nil {
			t.Errorf("resolved malformed query tag %q as %s", tag, got.Name)
		}
	}
	expr.SetQueryBuilderTypeMetadata("ItemQueryBuilder", false, true)
	if got := a.resolvedExprType(expr); got != nil {
		t.Errorf("resolved list of query builders as %s", got.Name)
	}
	expr.SetQueryBuilderTypeMetadata("ItemQueryBuilder", true, false)
	if got := a.resolvedExprType(expr); got == nil || got.Kind != TypeQueryBuilder || got.ModelType != row || !got.Nullable {
		t.Errorf("lost query receiver metadata: %#v", got)
	}
}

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

func TestLetScopeRejectsQueryBuilderResults(t *testing.T) {
	const model = "model Item @noTime { id: Int @id }\n"
	for _, sample := range []struct {
		name string
		body string
	}{
		{"chained", "return (1).let { Item.where(id: it) }.all()"},
		{"explicit", "return (1).let { return Item.where(id: it) }.all()"},
		{"local", "return (1).let { val query = Item.where(id: it) query }.all()"},
		{"conditional", "return (1).let { if it > 0 { return Item.where(id: it) } Item.where(id: 0) }.all()"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expectError(t, analyze(t, model+"fn query(): [Item] { "+sample.body+" }"), "cannot return a query builder")
		})
	}
}

func TestLetScopeRejectsQueryBuildersNamedLikeModels(t *testing.T) {
	const model = `
model Item @noTime { id: Int @id }
model ItemQueryBuilder @noTime { id: Int @id }
`
	for _, sample := range []struct {
		name string
		body string
	}{
		{"implicit", "Item.where(id: it)"},
		{"explicit", "return Item.where(id: it)"},
		{"conditional", "if it > 0 { return Item.where(id: it) } row"},
		{"direct when branch", "when { it > 0 -> Item.where(id: it) else -> row }"},
		{"when branch", "when { it > 0 -> { Item.where(id: it) } else -> row }"},
		{"explicit when branch", "when { it > 0 -> { return Item.where(id: it) } else -> row }"},
		{"conditional when return", "when { it > 0 -> { if it > 1 { return Item.where(id: it) } row } else -> row }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := model + "fn query(row: ItemQueryBuilder): ItemQueryBuilder { return (1).let { " + sample.body + " } }"
			expectError(t, analyze(t, source), "cannot return a query builder")
		})
	}
}

func TestLetScopeRejectsQueryBuilderReceivers(t *testing.T) {
	const model = `
model Item @noTime { id: Int @id }
model ItemQueryBuilder @noTime { id: Int @id }
`
	for _, body := range []string{
		"return Item.where(id: 1).let { it.id }",
		"val query = Item.where(id: 1) return query.let { it.id }",
	} {
		t.Run(body, func(t *testing.T) {
			expectError(t, analyze(t, model+"fn query(): Int { "+body+" }"), "let requires a typed runtime receiver")
		})
	}
}

func TestLetScopeRejectsQueryBuilderCollections(t *testing.T) {
	const model = `
model Item @noTime { id: Int @id }
model ItemQueryBuilder @noTime { id: Int @id }
`
	for _, sample := range []struct{ body, diagnostic string }{
		{"[it].map { Item.where(id: it) }.size", "cannot return a query builder"},
		{"[Item.where(id: it)].map { 1 }.size", "query builder cannot be a list element"},
	} {
		t.Run(sample.body, func(t *testing.T) {
			expectError(t, analyze(t, model+"fn query(): Int { return (1).let { "+sample.body+" } }"), sample.diagnostic)
		})
	}
}

func TestLetScopeAllowsMaterializedQueryResults(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Item @noTime { id: Int @id }
model ItemQueryBuilder @noTime { id: Int @id }
fn first(): Item? { return (1).let { Item.where(id: it).first() } }
fn all(): [Item] { return (1).let { val query = Item.where(id: it) query.all() } }
fn count(): Int { return (1).let { return Item.where(id: it).count() } }
fn suffix(): ItemQueryBuilder? { return (1).let { ItemQueryBuilder.where(id: it).first() } }
fn useRow(row: ItemQueryBuilder): Int { return row.let { it.id } }
fn outside(): [Item] { val query = Item.where(id: 1) return query.all() }
fn byBranch(flag: Boolean, row: ItemQueryBuilder): ItemQueryBuilder {
 return flag.let { when { it -> { row } else -> row } }
}
fn discard(flag: Boolean): Int {
 when { flag -> Item.where(id: 1) else -> {} }
 return 0
}
`))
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
