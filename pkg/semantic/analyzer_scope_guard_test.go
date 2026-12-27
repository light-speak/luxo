package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestScopeQueryRequiresConsumedModifiers(t *testing.T) {
	for _, sample := range []struct {
		expression string
		diagnostic string
	}{
		{`whree(id > 0).limit(1)`, "scope does not support query modifier"},
		{`where(id > 0).offest(1)`, "scope does not support query modifier"},
		{`where(id > 0).select()`, "scope does not support query modifier"},
		{`where(id > 0)?.offset(1)`, "scope query modifiers cannot use safe access"},
		{`where(id > 0).limit`, "scope requires a chain of query modifier calls"},
		{`Item.where(id > 0)`, "scope requires a chain of query modifier calls"},
		{`where(id > 0).limit()`, "limit expects exactly one positional argument"},
		{`limit(1, 2)`, "limit expects exactly one positional argument"},
		{`offset(count: 1)`, "offset expects exactly one positional argument"},
		{`limit("1")`, "limit requires a non-null Int"},
		{`offset([1])`, "offset requires a non-null Int"},
		{`offset(null)`, "offset requires a non-null Int"},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			expectError(t, analyze(t, `model Item @noTime { id: Int @id scope visible = `+sample.expression+` }`), sample.diagnostic)
		})
	}
}

func TestScopeQueryPreservesValidForms(t *testing.T) {
	for _, expression := range []string{
		`where`,
		`where()`,
		`where(active && !it.active)`,
		`orderBy().limit(2)`,
		`limit(2).where(id > 0)`,
		`offset(START).where(id > 0).limit(1)`,
		`where(id > 0).offset(1).limit(1)`,
	} {
		t.Run(expression, func(t *testing.T) {
			expectNoErrors(t, analyze(t, `val START = 1
model Item @noTime { id: Int @id active: Boolean scope visible = `+expression+` }
api scoped(): [Item] @scope(visible) { return Item.all() }`))
		})
	}
}

func TestScopeWhereResolvesBoundSQLValues(t *testing.T) {
	for _, sample := range []struct {
		name, declaration, tag string
	}{
		{"named load", `= where(id: Flag.load(42)?.value ?: 1)`, "Int"},
		{"comparison load", `= where(id <= (Flag.load(42)?.value ?: 1))`, "Int"},
		{"lambda string", `= where { row -> row.title.startsWith(Flag.load(42)?.label ?: "") }`, "String"},
		{"enum value", `= where(status: Status.OPEN)`, "Status"},
		{"named value membership", `= where(active: Flag.find(id: 42).value in [1])`, "Boolean"},
		{"parameter and timestamp", `(days: Int) = where(createdAt > now() - days.days)`, "DateTime"},
		{"identity", `= where(id == my.id)`, "Int"},
		{"boolean value", `= where(allows())`, "Boolean"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, `enum Status { OPEN CLOSED }
model Flag @noTime { id: Int @id value: Int label: String }
model Article { id: Int @id title: String status: Status active: Boolean scope allowed `+sample.declaration+` }
fn allows(): Boolean { return true }`)
			expectNoErrors(t, result)
			where := result.Files[0].Models[1].Scopes[0].Expr.(*ast.CallExpr)
			argument := where.Args[0]
			value := argument.Value
			if argument.Name == "" {
				if lambda, ok := value.(*ast.LambdaExpr); ok {
					body, _ := lambda.SingleExpression()
					value = body.(*ast.CallExpr).Args[0].Value
				} else if binary, ok := value.(*ast.BinaryExpr); ok {
					value = binary.Right
				}
			}
			if value.GetTypeTag() != sample.tag || value.IsNullable() || value.IsListType() {
				t.Fatalf("scope value must resolve to %s, got %s (nullable %v, list %v)", sample.tag, value.GetTypeTag(), value.IsNullable(), value.IsListType())
			}
			if choice, ok := value.(*ast.ElvisExpr); ok {
				member := choice.Left.(*ast.MemberExpr)
				load := member.Object.(*ast.CallExpr)
				if member.GetTypeTag() != sample.tag || !member.IsNullable() || load.GetTypeTag() != "Flag" || !load.IsNullable() || !load.IsModelType() {
					t.Fatalf("safe member and load must retain their nullable types, got %#v and %#v", member, load)
				}
			}
		})
	}
}

func TestScopeWhereRejectsInvalidBoundSQLValues(t *testing.T) {
	for _, sample := range []struct{ expression, diagnostic string }{
		{`where(id: Flag.load("bad")?.value ?: 1)`, "load key expects 'Int'"},
		{`where(id > (Flag.load(it.id)?.value ?: 1))`, "query value must be row-independent"},
		{`where { row -> id == (Flag.load(row.id)?.value ?: 1) }`, "query value must be row-independent"},
		{`where(it.id > 0 && id <= missingValue())`, "undefined: 'missingValue'"},
		{`where { row -> return row.id > 0 }`, "where requires a single predicate expression"},
		{`where(1 + "value")`, "requires numeric types"},
	} {
		t.Run(sample.expression, func(t *testing.T) {
			result := analyze(t, `model Flag @noTime { id: Int @id value: Int }
model Article @noTime { id: Int @id scope allowed = `+sample.expression+` }`)
			expectError(t, result, sample.diagnostic)
		})
	}
}

func TestScopeWherePreservesExplicitAuthSubject(t *testing.T) {
	result := analyze(t, `model User @noTime @withAuth(stores: [id], default: true) { id: String @id }
model Admin @noTime @withAuth(stores: [id]) { id: Int @id }
model Article @noTime { id: Int @id scope mine = where(id == my.id) }
api listArticles(): [Article] @auth(subject: Admin) @scope(mine)`)
	expectNoErrors(t, result)
	where := result.Files[0].Models[2].Scopes[0].Expr.(*ast.CallExpr)
	member := where.Args[0].Value.(*ast.BinaryExpr).Right
	if member.GetTypeTag() != "" {
		t.Fatalf("scope without a fixed auth subject must retain legacy identity lowering, got %q", member.GetTypeTag())
	}
}

func TestScopeWhereChecksTheSameColumnsAsInlineQueries(t *testing.T) {
	for _, sample := range []struct{ clause, want string }{
		{`missing: 1`, "has no filter field 'missing'"},
		{`missing == 1`, "missing"},
		{`it.missing == 1`, "missing"},
		{`score: "bad"`, "filter field 'score' expects 'Int'"},
		{`it.score == "bad"`, "cannot compare incompatible types"},
		{`score > "bad"`, "cannot compare incompatible types"},
		{`score: []`, "filter field 'score' expects 'Int'"},
		{`score == []`, "does not support equality"},
		{`score in ["bad"]`, "membership requires a non-null [Int]"},
		{`it.bits == "bad"`, "cannot compare incompatible types"},
		{`it.tags != null`, "stored scalar"},
		{`title.startsWith("a", "b")`, "requires one unnamed String argument"},
		{`it.title.contains(needle: "a")`, "requires one unnamed String argument"},
		{`id > 0 && it.title.endsWith(4)`, "requires a non-null String value"},
		{`score.contains("1")`, "requires a stored String field"},
		{`it.score`, "where predicate must return non-null Boolean"},
		{`title`, "where predicate must return non-null Boolean"},
		{`it.active || 1`, "requires non-null Boolean operands"},
	} {
		t.Run(sample.clause, func(t *testing.T) {
			const model = `model Record @noTime { id: Int @id score: Int active: Boolean title: String bits: Bytes tags: [String] `
			expectError(t, analyze(t, model+"scope visible = where("+sample.clause+") }"), sample.want)
			expectError(t, analyze(t, model+"} fn visible(): Int { return Record.where("+sample.clause+").count() }"), sample.want)
		})
	}
}

func TestPredicateRequiresTheSelectedReceiverOnTheColumnSide(t *testing.T) {
	for _, predicate := range []string{
		`where { row -> it.score == 1 }`,
		`where { row -> other.score == 1 }`,
		`where(1 == it.score)`,
		`where((score + 1) == 2)`,
		`where(1 == 2)`,
	} {
		t.Run(predicate, func(t *testing.T) {
			const model = `model Record @noTime { id: Int @id score: Int `
			for _, source := range []string{model + "scope visible = " + predicate + " }", model + "} fn visible(): Int { return Record." + predicate + ".count() }"} {
				expectError(t, analyze(t, source), "stored column on the left")
			}
		})
	}
}

func TestInvalidFindOperandsAreRejectedBeforeGeneration(t *testing.T) {
	for _, predicate := range []string{"!active == active", "lower(name) == name", "u.name == u.name"} {
		t.Run(predicate, func(t *testing.T) {
			result := analyze(t, `model User { name: String email: String active: Boolean }
fn lower(s: String): String { s }
api test(u: User, name: String, active: Boolean): [User] {
  val users = User.find(where: `+predicate+`)
  users
}`)
			expectError(t, result, "stored column on the left")
			for _, warning := range result.Warnings {
				if strings.Contains(warning.Message, "ambiguous:") {
					t.Fatal(warning)
				}
			}
		})
	}
}

func TestScopePredicateKeepsExplicitColumnAndValueBindings(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Order {
  id: Int @id
  title: String
  active: Boolean
  metadata: JSON?
  scope recent = where(createdAt > now() - 1h, active)
  scope named = where(title: "ok", metadata: null)
  scope open = where { order -> order.active && order.title.startsWith("ab") }
  scope exact(title: String) = where(it.title == title)
  scope selected = where(id in [1,2] && it.metadata == null)
}`))
}

func TestNullableSQLPredicateColumns(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Report @noTime {
  id: Int @id
  approved: Boolean?
  score: Int?
  publishedAt: DateTime?
  scope approvedOnly = where(approved)
  scope rejectedOnly = where(!it.approved)
  scope aboveLimit = where(score > 10)
  scope combined = where { row -> row.approved && row.score >= 10 }
}
api countApproved(): Int @scope(approvedOnly) { return Report.count() }
fn scopedNull(): Int { return Report.where(it.approved == null).count() }
fn lexical(score: Int): Int { return Report.where(score <= score).count() }
fn mixed(it: Int, enabled: Boolean): Int { return Report.where { row -> row.score > it || (enabled && !row.approved) }.count() }
fn before(cutoff: DateTime): Int { return Report.where(it.publishedAt < cutoff).count() }
`))
}

func TestNullableSQLPredicateKeepsValueChecks(t *testing.T) {
	const model = `model Report @noTime { id: Int @id approved: Boolean? score: Int? }`
	for _, op := range []string{">", ">=", "<", "<="} {
		t.Run(op, func(t *testing.T) {
			expectError(t, analyze(t, model+`fn filtered(bound: Int?): Int { return Report.where(score `+op+` bound).count() }`), "requires non-null operands")
			expectError(t, analyze(t, model+`fn ordinary(score: Int?): Boolean { return score `+op+` 10 }`), "requires non-null operands")
			expectError(t, analyze(t, model+`fn ordinary(score: Int?): Boolean { return 10 `+op+` score }`), "requires non-null operands")
		})
	}
	for _, sample := range []struct{ source, problem string }{
		{`fn filtered(flag: Boolean?): Int { return Report.where(flag).count() }`, "where predicate must return non-null Boolean"},
		{`fn filtered(flag: Boolean?): Int { return Report.where(it.approved && flag).count() }`, "requires non-null Boolean operands"},
		{`fn ordinary(flag: Boolean?): Boolean { return flag && true }`, "requires non-null Boolean operands"},
		{`fn ordinary(flag: Boolean?): Boolean { return !flag }`, "non-null Boolean"},
	} {
		t.Run(sample.source, func(t *testing.T) {
			expectError(t, analyze(t, model+sample.source), sample.problem)
		})
	}
	expectError(t, analyze(t, `model Report @noTime {
  id: Int @id
  score: Int?
  scope above(bound: Int?) = where(it.score > bound)
}`), "requires non-null operands")
}

func TestScopeWherePreservesUntypedIdentityField(t *testing.T) {
	result := analyze(t, `model Article @noTime { id: Int @id owner: String scope mine = where(owner: my.legacyClaim) }`)
	expectNoErrors(t, result)
	where := result.Files[0].Models[0].Scopes[0].Expr.(*ast.CallExpr)
	if got := where.Args[0].Value.GetTypeTag(); got != "" {
		t.Fatalf("scope must keep legacy lowering for a claim without a declared type, got %q", got)
	}
}

func TestScopeWhereRefreshesIdentityTypeAcrossAnalyses(t *testing.T) {
	article := parseFileWithName(t, `model Article @noTime { id: Int @id owner: String scope mine = where(owner: my.id + "suffix") }`, "article.luxo")
	user := parseFileWithName(t, `model User @noTime @withAuth(stores: [id], default: true) { id: String @id }`, "user.luxo")
	admin := parseFileWithName(t, `model Admin @noTime @withAuth(stores: [id]) { id: Int @id }`, "admin.luxo")
	where := article.Models[0].Scopes[0].Expr.(*ast.CallExpr)
	value := where.Args[0].Value.(*ast.BinaryExpr)
	member := value.Left.(*ast.MemberExpr)
	expectNoErrors(t, Analyze([]*ast.File{user, article}))
	if member.GetTypeTag() != "String" || value.GetTypeTag() != "String" {
		t.Fatalf("scope must resolve the agreed identity type, got %q and %q", member.GetTypeTag(), value.GetTypeTag())
	}
	expectNoErrors(t, Analyze([]*ast.File{user, admin, article}))
	if member.GetTypeTag() != "" || member.Object.GetTypeTag() != "" || value.GetTypeTag() != "" {
		t.Fatalf("scope must discard previous inferred types when subjects disagree, got %q, %q and %q", member.GetTypeTag(), member.Object.GetTypeTag(), value.GetTypeTag())
	}
}

func TestScopeDirectiveRequiresPositionalNames(t *testing.T) {
	const model = `model Item @noTime { id: Int @id scope visible = where(id > 1) }`
	for _, sample := range []struct {
		directive  string
		diagnostic string
	}{
		{`@scope`, "@scope requires at least one scope name"},
		{`@scope()`, "@scope requires at least one scope name"},
		{`@scope("visible")`, "@scope expects positional scope names"},
		{`@scope(visible: visible)`, "@scope expects positional scope names"},
		{`@scope(typo: visible)`, "@scope expects positional scope names"},
		{`@scope(visible())`, "@scope expects positional scope names"},
		{`@scope(Item.visible)`, "@scope expects positional scope names"},
		{`@scope(true)`, "@scope expects positional scope names"},
		{`@scope(visible, "visible")`, "@scope expects positional scope names"},
	} {
		t.Run(sample.directive, func(t *testing.T) {
			expectError(t, analyze(t, model+` api scoped(): [Item] `+sample.directive+` {
  Item.deleteMany(where: id > 0)
  return Item.all()
}`), sample.diagnostic)
		})
	}
	expectNoErrors(t, analyze(t, model+` api scoped(): [Item] @scope(visible) { return Item.all() }`))
}

func TestScopeLookupAcrossFilesKeepsSourceSlices(t *testing.T) {
	first := &ast.ScopeDecl{Name: "visible"}
	second := &ast.ScopeDecl{Name: "available"}
	original := []*ast.ScopeDecl{first, nil}
	analyzer := Analyzer{files: []*ast.File{
		{Models: []*ast.ModelDecl{{Name: "Item", Scopes: original[:1]}}},
		{Models: []*ast.ModelDecl{{Name: "Item", Scopes: []*ast.ScopeDecl{second}}}},
	}}
	scopes := analyzer.findModelScopes("Item")
	if len(scopes) != 2 || scopes[0] != first || scopes[1] != second || original[1] != nil {
		t.Fatalf("incomplete scope set or source mutation: %v, %v", scopes, original)
	}
}

func TestScopeDirectiveApplicationContext(t *testing.T) {
	expectError(t, analyze(t, `fn probe(): Int @scope(visible) { return 1 }`), "@scope cannot be used on fn")
	expectError(t, analyze(t, `model Item @scope(visible) { id: Int @id }`), "@scope cannot be used on model")
}

func TestScopeCannotMaskInstanceWrites(t *testing.T) {
	const models = `model Item @noTime {
  id: Int @id
  enabled: Boolean
  quantity: Int
  scope active = where(enabled: true)
  scope page = where(enabled: true).limit(1)
}
model Other @noTime { id: Int @id value: String }
`
	for _, statement := range []string{"row.update(quantity: 2)", "row.delete()", "row.save()"} {
		for _, name := range []string{"active", "page"} {
			t.Run(name+" "+statement, func(t *testing.T) {
				source := models + "api amend(row: Item): [Item] @scope(" + name + ") { " + statement + " return Item.all() }"
				expectError(t, analyze(t, source), "@scope cannot filter an instance write")
			})
		}
	}
	expectError(t, analyze(t, models+`
api amend(row: Item?): Int @scope(active) {
  val total = Item.count()
  row?.save()
  return total
}`), "@scope cannot filter an instance write")
	expectNoErrors(t, analyze(t, models+`
api amend(row: Item, other: Other): [Item] @scope(active) {
  other.update(value: "valid")
  Item.where(id: row.id).update(quantity: 2)
  return Item.all()
}
api plain(row: Item): Int { return row.delete() }
`))
}

func TestScopeDirectiveRequiresAnAppliedQuery(t *testing.T) {
	const models = `model Item @noTime {
  id: Int @id
  scope visible = where(id > 1)
  scope paged(size: Int) = limit(size)
}
model Other @noTime { id: Int @id }
fn findItems(): [Item] { return Item.all() }
`
	for _, sample := range []struct {
		api        string
		diagnostic string
	}{
		{`api scoped(): [Item] @scope(visible) { return [] }`, "@scope requires a directly scoped query"},
		{`api scoped(): Item @scope(visible) { return Item.create(id: 1) }`, "@scope requires a directly scoped query"},
		{`api scoped(): [Item] @scope(visible) { return Item.createMany([Item { id: 1 }]) }`, "@scope requires a directly scoped query"},
		{`api scoped(): [Item] @scope(visible) { return findItems() }`, "@scope requires a directly scoped query"},
		{`api scoped(): [Item] @scope(visible) { Other.deleteMany() return [] }`, "@scope requires a directly scoped query"},
		{`api scoped(): Int @scope(visible) { return Item.count() + Other.count() }`, "@scope requires a directly scoped query"},
		{`api scoped(): Int @scope(missing) { return Item.count() }`, "scope 'missing' not found on model 'Item'"},
		{`api scoped() @scope(visible) { Item.deleteMany() }`, "@scope requires an explicit return type"},
		{`api scoped(): [Item] @scope(visible) @native`, "@scope cannot be applied to a native API"},
		{`api scoped(): [Item] @scope(paged) { return Item.all() }`, `scope "paged" declares parameters`},
	} {
		t.Run(sample.api, func(t *testing.T) {
			expectError(t, analyze(t, models+sample.api), sample.diagnostic)
		})
	}
	expectNoErrors(t, analyze(t, models+`
api scopedRead(): Int @scope(visible) { return Item.count() }
api scopedAlias(): Int @scope(visible) { val query = Item.where() return query.count() }
api scopedChain(): Int @scope(visible) { return Item.where(id > 0).offset(1).count() }
api scopedDelete(): Int @scope(visible) { return deleteMany(Item, where: id > 0) }
type ScopeSummary { key: Int total: Int }
api scopedGroups(): [ScopeSummary] @scope(visible) {
  return Item.groupBy { it.id }.select { ScopeSummary { key: it.key, total: it.count() } }
}
`))
}

func TestScopeRejectsLoadsThatCannotApplyItsFilter(t *testing.T) {
	const models = `
model Item @noTime { id: Int @id scope visible = where(id > 1) }
model Other @noTime { id: Int @id scope visible = where(id > 2) }
`
	for _, source := range []string{
		`api scoped(id: Int): Item? @scope(visible) { return Item.load(id) }`,
		`api scoped(id: Int): Item? @scope(visible) { Item.count() return Item.load(id) }`,
	} {
		t.Run(source, func(t *testing.T) {
			expectError(t, analyze(t, models+source), "@scope cannot filter load for 'Item'. Use find or an explicit filtered query")
		})
	}
	expectNoErrors(t, analyze(t, models+`
api scoped(id: Int): Item @scope(visible) {
 Other.load(id)
 return Item.find(id)
}
`))
}

func TestExplicitScopeWindowHasOneOwner(t *testing.T) {
	const models = `model Item @noTime {
  id: Int @id
  value: Int
  scope limited = where(id > 0).limit(1)
  scope skipped = where(id > 0).offset(1)
}
model Other @noTime { id: Int @id value: Int }
model ItemQueryBuilder @noTime { id: Int @id value: Int }
`
	for _, sample := range []struct {
		name       string
		api        string
		diagnostic string
	}{
		{"update", `api change(): Int @scope(limited) { return Item.limit(10).updateMany(value: 7) }`, "@scope limit conflicts with the query"},
		{"alias delete", `api deleteScoped(): Int @scope(limited) { val query = Item.where() return query.limit(10).deleteMany() }`, "@scope limit conflicts with the query"},
		{"offset", `api selected(): [Item] @scope(skipped) { return Item.offset(10).all() }`, "@scope offset conflicts with the query"},
		{"named find", `api selected(): [Item] @scope(limited) { return Item.findMany(where: id > 0, limit: 10) }`, "@scope limit conflicts with the query"},
		{"function find", `api selected(): [Item] @scope(skipped) { return findMany(Item, where: id > 0, offset: 10) }`, "@scope offset conflicts with the query"},
		{"find first", `api selected(): Item? @scope(limited) { return Item.findFirst(where: id > 0) }`, "@scope limit conflicts with the query"},
		{"count", `api scopedCount(): Int @scope(limited) { return Item.count() }`, "@scope limit conflicts with the query"},
		{"exists", `api scopedExists(): Boolean @scope(skipped) { return exists(Item) }`, "@scope offset conflicts with the query"},
		{"pagination", `api selected(): [Item] @scope(limited) @paginate { return Item.all() }`, "@paginate cannot be combined with a scope query window"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expectError(t, analyze(t, models+sample.api), sample.diagnostic)
		})
	}
	expectNoErrors(t, analyze(t, models+`
api differentlyBounded(): Int @scope(limited) { return Item.offset(1).updateMany(value: 7) }
api unrelatedWindow(): [Item] @scope(limited) {
  Other.where().limit(10).updateMany(value: 7)
  ItemQueryBuilder.limit(10).updateMany(value: 7)
  return Item.all()
}
`))
}

func TestScopeGuardsDistinguishBuilderFromSameNamedModel(t *testing.T) {
	const models = `
model Item @noTime {
  id: Int @id
  value: Int
  scope visible = where(id > 0)
  scope limited = where(id > 0).limit(1)
}
model ItemQueryBuilder @noTime {
  id: Int @id
  value: Int
  scope active = where(id > 0)
}
`
	for _, source := range []string{
		`api selected(): [Item] @scope(limited) { ItemQueryBuilder.count() return Item.all() }`,
		`api selected(id: Int): [Item] @scope(visible) { ItemQueryBuilder.load(id) return Item.all() }`,
		`api selected(): [ItemQueryBuilder] @scope(active) {
  val query = Item.where(id > 0)
  query.update(value: 1)
  return ItemQueryBuilder.all()
}`,
	} {
		t.Run(source, func(t *testing.T) {
			expectNoErrors(t, analyze(t, models+source))
		})
	}
	expectError(t, analyze(t, models+`
api selected(): [Item] @scope(limited) {
  val query = Item.where(id > 0)
  query.count()
  return Item.all()
}
`), "@scope limit conflicts with the query")
}

func TestQueryBuilderMetadataIsRecomputed(t *testing.T) {
	initial := analyze(t, `
model Item @noTime { id: Int @id }
model ItemQueryBuilder @noTime { id: Int @id }
fn countRows(): Int {
  val query = Item.where()
  return query.count()
}
`)
	expectNoErrors(t, initial)
	files := initial.Files
	call := files[0].Functions[0].Body.Stmts[1].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	receiver := call.Func.(*ast.MemberExpr).Object.(*ast.Ident)
	if !receiver.IsQueryBuilderType() || ast.QueryReceiverModelName(receiver) != "Item" {
		t.Fatalf("wrong builder metadata: %+v", receiver.TypeTagged)
	}
	receiver.Name = "ItemQueryBuilder"
	expectNoErrors(t, Analyze(files))
	if receiver.IsQueryBuilderType() || ast.QueryReceiverModelName(receiver) != "ItemQueryBuilder" {
		t.Fatalf("wrong concrete model metadata: %+v", receiver.TypeTagged)
	}
	receiver.Name = "query"
	expectNoErrors(t, Analyze(files))
	receiver.Name = "missing"
	expectError(t, Analyze(files), "undefined: 'missing'")
	if receiver.IsQueryBuilderType() || ast.QueryReceiverModelName(receiver) != "" {
		t.Fatalf("unresolved expression kept its builder metadata: %+v", receiver.TypeTagged)
	}
}

func TestScopeRejectsRepeatedWindows(t *testing.T) {
	for _, method := range []string{"limit", "offset"} {
		t.Run(method, func(t *testing.T) {
			expectError(t, analyze(t, `model Item @noTime { id: Int @id scope repeated = `+method+`(1).`+method+`(2) }`),
				"scope query window repeats "+method)
			expectError(t, analyze(t, `model Item @noTime { id: Int @id scope first = `+method+`(1) scope second = `+method+`(2) }
api selected(): [Item] @scope(first, second) { return Item.all() }`), "@scope cannot apply more than one "+method)
		})
	}
	expectNoErrors(t, analyze(t, `model Item @noTime { id: Int @id scope bounded = limit(2) scope skipped = offset(1) }
api selected(): [Item] @scope(bounded, skipped) { return Item.all() }`))
}

func TestScopeQueryBindingUsesLexicalModel(t *testing.T) {
	analyzer := New()
	scope := analyzer.scope.Child()
	model := &ResolvedType{Kind: TypeModel, Name: "Item"}
	scope.Define(&Symbol{Name: "Item", Kind: SymModel, Type: model})
	scope.Define(&Symbol{Name: "value", Kind: SymVariable, Type: model})
	scope.Define(&Symbol{Name: "query", Kind: SymVariable, Type: &ResolvedType{Kind: TypeQueryBuilder, ModelType: model}})
	item := &ast.Ident{Name: "Item"}
	query := &ast.Ident{Name: "query"}
	chain := func(receiver ast.Expr, method string) *ast.CallExpr {
		return &ast.CallExpr{Func: &ast.MemberExpr{Object: receiver, Field: method}}
	}
	for _, sample := range []struct {
		name     string
		receiver ast.Expr
		want     *ResolvedType
	}{
		{"model", item, model},
		{"alias", query, model},
		{"chained alias", chain(query, "limit"), model},
		{"model value", &ast.Ident{Name: "value"}, nil},
		{"unknown", &ast.Ident{Name: "missing"}, nil},
		{"literal", &ast.ObjectExpr{TypeName: "Item"}, nil},
		{"foreign call", &ast.CallExpr{Func: &ast.Ident{Name: "helper"}}, nil},
		{"terminal receiver", chain(item, "find"), nil},
		{"safe receiver", &ast.CallExpr{Func: &ast.MemberExpr{Object: item, Field: "where", SafeCall: true}}, nil},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if got := boundScopeQueryModel(sample.receiver, scope); got != sample.want {
				t.Fatalf("model = %v, want %v", got, sample.want)
			}
		})
	}
	analyzer.scopeState = scopeFindingModel
	analyzer.recordScopeModel(nil)
	for _, call := range []*ast.CallExpr{
		{Func: &ast.Ident{Name: "notAQuery"}, Args: []*ast.NamedArg{{Value: item}}},
		{Func: &ast.Ident{Name: "count"}},
		{Func: &ast.Ident{Name: "count"}, Args: []*ast.NamedArg{{Name: "model", Value: item}}},
	} {
		analyzer.recordScopedQuery(call, scope, false)
	}
	if model := analyzer.boundScopedModel(); model != "" {
		t.Fatalf("an unresolved call created a binding: %s", model)
	}
}

func TestScopeWindowConflictIgnoresNonQueryTargets(t *testing.T) {
	window := inferredScopeWindow{limit: true, offset: true}
	model := &ast.Ident{Name: "Item", TypeTagged: ast.TypeTagged{TypeTag: "Item", ModelTypeTag: true}}
	for _, sample := range []struct {
		name   string
		target ast.Expr
		args   []*ast.NamedArg
	}{
		{"declared function", &ast.Ident{Name: "count", TypeTagged: ast.TypeTagged{TypeTag: "Int"}}, []*ast.NamedArg{{Value: model}}},
		{"missing model", &ast.Ident{Name: "count"}, nil},
		{"declared field", &ast.MemberExpr{Object: model, Field: "count", DeclaredField: true}, nil},
		{"indirect target", &ast.ObjectExpr{TypeName: "Item"}, nil},
		{"non-model receiver", &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "count"}, nil},
	} {
		t.Run(sample.name, func(t *testing.T) {
			call := &ast.CallExpr{Func: sample.target, Args: sample.args}
			if conflict := explicitScopeWindowConflict(call, model.Name, window); conflict != "" {
				t.Fatalf("non-query target reported a scope window conflict: %s", conflict)
			}
		})
	}
}
