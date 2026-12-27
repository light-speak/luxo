package semantic

import "testing"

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
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := queryBuilderBoundaryModels + "fn run(flag: Boolean) { " + sample.body + " }"
			expectError(t, analyze(t, source), "async cannot capture a query builder")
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
`))
}
