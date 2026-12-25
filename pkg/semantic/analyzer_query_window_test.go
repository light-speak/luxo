package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const queryWindowModel = `model Item @noTime { id: Int @id name: String pageSize: String }`

func TestQueryWindowRequiresOnePositionalInt(t *testing.T) {
	for _, method := range []string{"limit", "offset"} {
		for _, sample := range []struct {
			args, params, message string
		}{
			{"()", "", "expects exactly one positional argument"},
			{"(1, 2)", "", "expects exactly one positional argument"},
			{"(value: 1)", "", "expects exactly one positional argument"},
			{"(\"two\")", "", "requires a non-null Int"},
			{"(3.5)", "", "requires a non-null Int"},
			{"(value)", "value: Float", "requires a non-null Int"},
			{"(value)", "value: Int?", "requires a non-null Int"},
			{"([1])", "", "requires a non-null Int"},
			{"(null)", "", "requires a non-null Int"},
			{" { 1 }", "", "requires a non-null Int"},
		} {
			for _, receiver := range []string{"Item", "Item.where(id > 0)", "query"} {
				t.Run(method+"/"+receiver+"/"+sample.args+"/"+sample.params, func(t *testing.T) {
					source := queryWindowModel + " api probe(" + sample.params + "): [Item] { val query = Item.where(id > 0) return " + receiver + "." + method + sample.args + ".all() }"
					expectError(t, analyze(t, source), method+" "+sample.message)
				})
			}
		}
	}
}

func TestQueryWindowUsesCallerBindings(t *testing.T) {
	expectNoErrors(t, analyze(t, queryWindowModel+`
api probe(pageSize: Int, maybe: Int?): [Item] {
  val query = Item.where(id > 0).limit(pageSize)
  return query.orderBy(id.asc).offset(maybe ?: 0).all()
}
api selected(pageSize: Int): [Item] {
  return Item.select().limit(pageSize * 2).offset(0).all()
}
`))
	expectError(t, analyze(t, queryWindowModel+` api probe(): [Item] { return Item.limit(id).all() }`), "undefined: 'id'")
	expectError(t, analyze(t, queryWindowModel+` api probe(): [Item] { return Item.where(id > 0).offset(it.id).all() }`), "undefined: 'it'")
}

func TestQueryCallsRejectUnconsumedArguments(t *testing.T) {
	for _, sample := range []struct {
		body, method, result string
	}{
		{"return Item.all(1)", "all", "[Item]"},
		{"return Item.where(id > 0).all(other: 1)", "all", "[Item]"},
		{"val query = Item.where(id > 0) return query.first(1)", "first", "Item?"},
		{"return Item.first { 1 }", "first", "Item?"},
		{"val row = Item.find(id: 1) return row.save(1)", "save", "Item"},
		{"return Item.where(id > 0).delete(id == 1)", "delete", "Int"},
		{"val row = Item.find(id: 1) return row.delete(19)", "delete", "Int"},
	} {
		t.Run(sample.body, func(t *testing.T) {
			source := queryWindowModel + " api probe(): " + sample.result + " { " + sample.body + " }"
			expectError(t, analyze(t, source), sample.method+" accepts no arguments")
		})
	}
}

func TestStaticModelDeleteRequiresExplicitBulkOperation(t *testing.T) {
	for _, model := range []string{queryWindowModel, `model Item @soft { id: Int @id }`} {
		for _, call := range []string{"Item.delete()", "Item.delete(id: 1)"} {
			source := model + " api probe(): Int { " + call + " return 1 }"
			expectError(t, analyze(t, source), "delete requires a model instance or an existing query")
		}
	}
}

func TestDeleteKeepsNonStaticReceivers(t *testing.T) {
	for _, source := range []string{
		queryWindowModel + `fn remove(Item: Item): Int { return Item.delete() }`,
		queryWindowModel + `fn remove(row: Item?): Int? { return row?.delete() }`,
		queryWindowModel + `fn remove(): Int { Item.where(id == 2).delete() return 1 }`,
		queryWindowModel + `fn remove(): Int { val Item = Item.where(id == 2) Item.delete() return 1 }`,
		queryWindowModel + `type Holder { row: Item } fn remove(box: Holder): Int { box.row.delete() return 1 }`,
		queryWindowModel + `fn remove(): Int { return Item.where(id == 2).deleteMany() }`,
		queryWindowModel + `fn remove(): Int { return Item.deleteMany() }`,
		`fn delete(value: Int): Int { return value } fn remove(): Int { return delete(1) }`,
	} {
		t.Run(source, func(t *testing.T) {
			expectNoErrors(t, analyze(t, source))
		})
	}
}

func TestQueryArgumentsPreserveResolvedDeclaredMethods(t *testing.T) {
	analyzer := New()
	scope := NewScope()
	receiver := &ast.Ident{Name: "Item"}
	receiver.SetTypeMetadata("Item", false, false, true, false)
	scope.Define(&Symbol{Name: "Item", Kind: SymModel})
	for _, method := range []string{"delete", "select", "limit", "offset", "first", "all", "save"} {
		call := &ast.CallExpr{
			Func: &ast.MemberExpr{
				Object: receiver, Field: method, DeclaredField: true,
			},
			Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "custom"}}},
		}
		analyzer.checkQueryWindowArguments(call, scope, nil)
	}
	if len(analyzer.errors) != 0 {
		t.Fatalf("query validation consumed a declared call: %v", analyzer.errors)
	}
}

func TestOrdinaryQuerySelectRejectsExplicitFields(t *testing.T) {
	for _, call := range []string{
		"Item.select(name).all()",
		"Item.where(id > 0).select { it.name }.all()",
		"Item.select(fields: [\"name\"]).all()",
	} {
		t.Run(call, func(t *testing.T) {
			source := queryWindowModel + " api probe(): [Item] { return " + call + " }"
			expectError(t, analyze(t, source), "use select() to infer selected fields automatically")
		})
	}
}

func TestQueryArgumentChecksPreserveExistingReceivers(t *testing.T) {
	for _, source := range []string{
		queryWindowModel + `api probe(): [Item] { return Item.select().where(id > 0).all() }`,
		queryWindowModel + `api probe(): Item? { return Item.offset(0).limit(1).first() }`,
		queryWindowModel + `api probe(): Item { val row = Item.find(id: 1) return row.save() }`,
		queryWindowModel + `api probe(): Int { val row = Item.find(id: 1) return row.delete() }`,
		queryWindowModel + `type Summary { name: String total: Int }
api probe(): [Summary] {
  return Item.groupBy { it.name }.select { Summary { name: it.key, total: it.count() } }
}`,
		`fn all(value: Int): Int { return value }
fn first(value: Int): Int { return value }
fn limit(value: Int): Int { return value }
fn offset(value: Int): Int { return value }
fn save(value: Int): Int { return value }
fn delete(value: Int): Int { return value }
fn select(value: Int): Int { return value }
api probe(): Int { return all(first(limit(offset(save(delete(select(1))))))) }`,
		`api probe(names: [String], name: String): Int { return names.size + name.length() }`,
		`model Item @noTime { id: Int @id scope visible = where(id > 1).limit(20) }
api probe(skip: Int): [Item] @scope(visible) { return Item.offset(skip).all() }`,
	} {
		expectNoErrors(t, analyze(t, source))
	}
}

func TestQueryWindowDoesNotApplyToNonQueryMembers(t *testing.T) {
	for _, sample := range []struct {
		source, diagnostic string
	}{
		{`type Box { limit: Int } fn probe(box: Box): Int { return box.limit(1) }`, "member 'limit' is not callable"},
		{queryWindowModel + ` fn probe(items: [Item]): Int { items.offset(1) return items.size }`, "list has no field 'offset'"},
		{`fn probe(text: String): String { return text.limit(1) }`, "has no field 'limit'"},
	} {
		result := analyze(t, sample.source)
		expectError(t, result, sample.diagnostic)
		for _, diagnostic := range result.Errors {
			if strings.Contains(diagnostic.Message, "positional argument") || strings.Contains(diagnostic.Message, "requires a non-null Int") {
				t.Fatalf("non-query call got a query argument diagnostic: %s", diagnostic.Message)
			}
		}
	}
}
