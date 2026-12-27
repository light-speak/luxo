package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const queryBuilderBoundaryModels = `
model Entry @noTime { id: Int @id }
model EntryQueryBuilder @noTime { id: Int @id }
`

func TestQueryBuilderCannotCrossAsyncCaptureBoundary(t *testing.T) {
	for _, sample := range []struct{ name, body string }{
		{"outer", "val query = Entry.where(id: 1) async { query.all() }"},
		{"alias", "val query = Entry.where(id: 1) val alias = query async { alias.all() }"},
		{"nested", "async { val query = Entry.where(id: 1) async { query.all() } }"},
		{"initializer", "val query = Entry.where(id: 1) async { val query = query query.all() }"},
		{"nested scope", "val query = Entry.where(id: 1) async { if flag { query.all() } }"},
		{"inside transaction", "transaction { val query = Entry.where(id: 1) async { query.all() } }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := queryBuilderBoundaryModels + "fn run(flag: Boolean) { " + sample.body + " }"
			expectError(t, analyze(t, source), "async cannot capture a query builder")
		})
	}
}

func TestQueryBuilderCannotCrossTransactionCaptureBoundary(t *testing.T) {
	expectError(t, analyze(t, `
model Item @noTime { id: Int @id label: String }
api rollback(id: Int): Int {
  val q = Item.where(id: id)
  transaction {
    q.update(label: "changed")
    throw error.NotFound
  }
  return 1
}`), "transaction cannot capture a query builder")
	for _, sample := range []struct{ name, body string }{
		{"alias", "val query = Entry.where(id: 1) val alias = query transaction { alias.all() }"},
		{"nested", "transaction { val query = Entry.where(id: 1) transaction { query.all() } }"},
		{"nested expression", "transaction { val query = Entry.where(id: 1) val count = transaction { query.count() } }"},
		{"expression", "val query = Entry.where(id: 1) val count = transaction { query.count() }"},
		{"initializer", "val query = Entry.where(id: 1) transaction { val query = query query.all() }"},
		{"nested lexical scope", "val query = Entry.where(id: 1) transaction { if flag { query.all() } }"},
		{"derived", "val query = Entry.where(id: 1) transaction { query.limit(1).all() }"},
		{"assign outer", "var query = Entry.where(id: 1) transaction { query = Entry.where(id: 2) } query.all()"},
		{"assign outer alias", "var query = Entry.where(id: 1) transaction { val local = Entry.where(id: 2) query = local.limit(1) }"},
		{"inside async", "async { val query = Entry.where(id: 1) transaction { query.all() } }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := queryBuilderBoundaryModels + "fn run(flag: Boolean) { " + sample.body + " }"
			expectError(t, analyze(t, source), "transaction cannot capture a query builder")
		})
	}
}

func TestNarrowedQueryBuilderCannotCrossCaptureBoundary(t *testing.T) {
	for _, boundary := range []string{"async", "transaction"} {
		t.Run(boundary, func(t *testing.T) {
			analyzer := New()
			model := &ResolvedType{Kind: TypeModel, Name: "Entry"}
			query := queryBuilderType("EntryQueryBuilder", model).AsNullable()
			analyzer.scope.Define(&Symbol{Name: "query", Kind: SymVariable, Type: query})
			file := parseFileWithName(t, "fn run() { if query != null { "+boundary+" { query.count() } } }", "capture.luxo")
			analyzer.checkBlock(file.Functions[0].Body, analyzer.scope)
			result := &Result{Errors: analyzer.errors}
			expectError(t, result, boundary+" cannot capture a query builder")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one capture error, got %v", result.Errors)
			}
		})
	}
}

func TestQueryBuilderRejectsSafeAccess(t *testing.T) {
	const prefix = `val query = Entry.where(id: 1) `
	const project = `.select { Summary { id: it.key } }`
	for _, sample := range []struct{ name, body string }{
		{"derive", "val query = Entry.where(id: 1)?.limit(1) if query != null { query.count() }"},
		{"derive in transaction", "transaction { val query = Entry.where(id: 1)?.limit(1) if query != null { query.count() } }"},
		{"construct", "Entry?.where(id: 1)"},
		{"order", "Entry?.orderBy(id.asc)"},
		{"terminal", prefix + "query?.all()"},
		{"aggregate", prefix + "query?.sum(id)"},
		{"nested aggregate", "Entry?.where(id: 1).sum(id)"},
		{"field", prefix + "query?.id"},
		{"group model", "Entry?.groupBy { it.id }" + project},
		{"group builder", prefix + "query?.groupBy { it.id }" + project},
		{"group projection", prefix + "query.groupBy { it.id }?" + project},
		{"group having", prefix + "query.groupBy { it.id }" + project + "?.having { it.count() > 0 }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, queryBuilderBoundaryModels+"type Summary { id: Int } fn run() { "+sample.body+" }")
			expectError(t, result, "query builder operations require '.'")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one safe access error, got %v", result.Errors)
			}
			ast.WalkExprs(result.Files[0].Functions[0].Body, func(expression ast.Expr) {
				if expression.IsQueryBuilderType() && expression.IsNullable() {
					t.Errorf("safe access produced nullable builder metadata at %v", expression.GetPos())
				}
			})
		})
	}
}

func TestScalarAggregateReportsQueryBuilderCaptureOnce(t *testing.T) {
	for _, boundary := range []string{"transaction", "async"} {
		t.Run(boundary, func(t *testing.T) {
			result := analyze(t, queryBuilderBoundaryModels+`
fn run() {
  val query = Entry.where(id: 1)
  `+boundary+` { query.sum(id) }
}`)
			expectError(t, result, boundary+" cannot capture a query builder")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one capture error, got %v", result.Errors)
			}
		})
	}
}

func TestGroupedQueryReportsTransactionCaptureOnce(t *testing.T) {
	result := analyze(t, queryBuilderBoundaryModels+`
type Summary { id: Int }
fn run() {
 val query = Entry.where(id: 1)
 transaction {
   query.groupBy { it.id }.select { Summary { id: it.key } }
 }
}`)
	expectError(t, result, "transaction cannot capture a query builder")
	if len(result.Errors) != 1 {
		t.Fatalf("expected one capture error, got %v", result.Errors)
	}
}

func TestQueryBuilderCannotProduceTransactionValues(t *testing.T) {
	for _, body := range []string{
		"val result = transaction { Entry.where(id: 1) }",
		"val result = transaction { val query = Entry.where(id: 1) return query.limit(1) }",
		"val result = transaction { val query = Entry.where(id: 1) val alias = query alias }",
	} {
		t.Run(body, func(t *testing.T) {
			result := analyze(t, queryBuilderBoundaryModels+"fn run() { "+body+" }")
			expectError(t, result, "transaction expression must produce one concrete value")
		})
	}
}

func TestQueryBuilderCannotProduceForValues(t *testing.T) {
	for _, sample := range []struct{ name, body string }{
		{"yield", "val query = for id in [1] { yield Entry.where(id: id) } if query != null { query.count() }"},
		{"transaction yield", "transaction { val query = for id in [1] { yield Entry.where(id: id) } if query != null { query.count() } }"},
		{"yield alias", "val query = Entry.where(id: 1) val result = for id in [1] { yield query }"},
		{"nested loop yield", "val result = for id in [1] { for nested in [id] { yield Entry.where(id: nested) } }"},
		{"conditional yield", "val result = for id in [1] { if flag { yield Entry.where(id: id) } yield id }"},
		{"statement loop yield", "for id in [1] { if flag { yield Entry.where(id: id) } }"},
		{"implicit list", "val result = for id in [1] { val query = Entry.where(id: id) query }"},
		{"implicit conditional result", "val result = for id in [1] { when { flag -> Entry.where(id: id) else -> id } }"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, queryBuilderBoundaryModels+"fn run(flag: Boolean) { "+sample.body+" }")
			expectError(t, result, "cannot return a query builder")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one query builder error, got %v", result.Errors)
			}
		})
	}
}

func TestQueryBuilderCannotProduceAwaitValues(t *testing.T) {
	for _, sample := range []struct{ name, body string }{
		{"single", "val query = await { Entry.where(id: 1) } return query.all().size"},
		{"alias", "val query = Entry.where(id: 1) val other = await { query } return other.all().size"},
		{"tuple", "val (query, n) = await { Entry.where(id: 1) 1 } return query.all().size + n"},
		{"direct", "return (await { Entry.where(id: 1) }).all().size"},
		{"blank result", "val _ = await { Entry.where(id: 1) } return 0"},
		{"blank tuple result", "val (_, n) = await { Entry.where(id: 1) 1 } return n"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := queryBuilderBoundaryModels + "fn run(): Int { " + sample.body + " }"
			expectError(t, analyze(t, source), "await cannot return a query builder")
		})
	}
}

func TestQueryBuilderCannotEnterAnAwaitTaskSlot(t *testing.T) {
	for _, body := range []string{
		"await { val query = Entry.where(id: 1) query.all() }",
		"await { val _ = Entry.where(id: 1) }",
	} {
		t.Run(body, func(t *testing.T) {
			source := queryBuilderBoundaryModels + "fn run() { " + body + " }"
			expectError(t, analyze(t, source), "await task cannot bind a query builder")
		})
	}
}

func TestQueryBuilderCannotBecomeListElements(t *testing.T) {
	for _, sample := range []struct{ name, body string }{
		{"literal", "return [Entry.where(id: 1)].size"},
		{"alias", "val query = Entry.where(id: 1) return [query].size"},
		{"mixed", "return [row, Entry.where(id: 1)].size"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := queryBuilderBoundaryModels + "fn run(row: EntryQueryBuilder): Int { " + sample.body + " }"
			expectError(t, analyze(t, source), "query builder cannot be a list element")
		})
	}
}

func TestQueryBuilderValueBoundaryAllowsOrdinaryQueries(t *testing.T) {
	expectNoErrors(t, analyze(t, queryBuilderBoundaryModels+`
fn localAlias(): [Entry] {
 val query = Entry.where(id: 1)
 val alias = query
 return alias.all()
}
fn asyncLocal() {
 val query = Entry.where(id: 1)
 async { val query = Entry.where(id: 2) async {} val alias = query alias.all() }
 query.all()
}
fn regularModel(row: EntryQueryBuilder, mark: Channel<Int>): Int {
 async { mark <- [row].size }
 val result = await { row }
 return [result].size
}
fn awaitRows(): [Entry] { return await { Entry.where(id: 1).all() } }
fn discardBuilder() {
 val query = Entry.where(id: 1)
 val _ = query
 val _ = Entry.where(id: 1)
 await { query Entry.where(id: 1) }
}
fn nestedAwaitLocal(flag: Boolean) {
 await { if flag { val query = Entry.where(id: 1) query.all() } }
}
fn forRows(ids: [Int]): [Entry] {
 return for id in ids { Entry.find(id: id) }
}
fn forFirst(ids: [Int]): Entry? {
 return transaction { return for id in ids { if id > 0 { yield Entry.where(id: id).first() } } }
}
fn transactionLocal(row: EntryQueryBuilder, flag: Boolean, id: Int): [Entry] {
 val query = Entry.where(id: id)
 var count = 0
 val rows = transaction {
   var query = Entry.where(id: row.id)
   val nested = transaction { Entry.where(id: id).count() }
   count = nested
   if flag {
     query = Entry.where(id: count)
     val alias = query.limit(1)
     alias.all()
   }
   query.all()
 }
 query.all()
 return rows
}
fn safeOnData(row: EntryQueryBuilder?): Int? { return row?.id }
fn safeOnQueryResult(id: Int): Int? { return Entry.where(id: id).first()?.id }
`))
}
