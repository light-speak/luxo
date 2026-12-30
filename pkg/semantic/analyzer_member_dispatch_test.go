package semantic

import "testing"

func TestZeroArgumentListCallsKeepReceiverAndDiagnostics(t *testing.T) {
	const declarations = `type Box { size: [Int] isEmpty: String }`
	expectNoErrors(t, analyze(t, declarations+`
fn lists(box: Box, values: [Box]): Int {
    if values.isEmpty() { return 0 }
    return values.size() + box.size.size()
}
fn safe(box: [Box]?): Int? { return box?.size() }
fn empty(box: [Box]?): Boolean? { return box?.isEmpty() }
`))
	expectError(t, analyze(t, declarations+` fn invalid(box: Box): [Int] { return box.size() }`), "is not callable")
	for _, member := range []string{"size", "isEmpty"} {
		result := analyze(t, "fn invalid(rows: [Int]) { rows."+member+"(missing) }")
		expectError(t, result, "accepts no arguments")
		expectError(t, result, "undefined")
	}
}

func TestZeroArgumentCallsKeepCacheReads(t *testing.T) {
	checked := analyzeCached(t, `model Item @noTime { id: Int @id }
api lengths(rows: [Item]): Int @cache(policy: "preview") {
    val alias = rows
    return alias.size()
}
api empty(rows: [Item]): Boolean @cache(policy: "preview") { return rows.isEmpty() }
api whole(): [Item] @cache(policy: "preview") { return Item.all() }
api one(): Item? @cache(policy: "preview") { return Item.first() }
`)
	expectNoErrors(t, checked)
	for _, api := range checked.Files[0].APIs {
		got := checked.ExecutionCacheDependencies[api]
		if len(got) != 1 || got[0].Kind != CacheModelDependency || got[0].Name != "Item" {
			t.Fatalf("cache reads for %s = %v", api.Name, got)
		}
	}
}

func TestZeroArgumentCallsKeepScopeOwner(t *testing.T) {
	const model = `model Item @noTime {
        id: Int @id
        scope visible = where(id > 0).orderBy(id.desc)
        scope page = where(id > 0).limit(1)
    }
    model Other @noTime { id: Int @id scope visible = where(id > 1) }
`
	checked := analyze(t, model+`
api items(): [Item] @scope(visible) { return Item.all() }
api alias(): Item? @scope(visible) { val q = Item.where(id > 0) return q.first() }
api countViaList(): Int @scope(visible) { return Item.all().size() }
api others(): [Other] @scope(visible) { return Other.all() }
api newItems(): [Item] @scope(visible) { return Item.all() }
`)
	expectNoErrors(t, checked)
	for i, api := range checked.Files[0].APIs {
		owner := "Item"
		if i == 3 {
			owner = "Other"
		}
		if got := api.Directives[0].Args[0].Value.GetTypeTag(); got != owner {
			t.Fatalf("%s scope owner = %s, want %s", api.Name, got, owner)
		}
	}
	expectError(t, analyze(t, model+`api conflict(): Item? @scope(page) { return Item.first() }`), "@scope limit conflicts")
	expectError(t, analyze(t, model+`api invalid(): [Item] @scope(visible) { return Item.all(missing) }`), "all accepts no arguments")
}

func TestRepeatedScopesRecheckEveryBody(t *testing.T) {
	const models = `model Item @noTime {
  id: Int @id
  scope page = where(id > 0).limit(2)
  scope recent = where(id > 2).limit(3)
}
model Other @noTime { id: Int @id scope page = where(id > 0) }
api initial(): [Item] @scope(page) { return Item.all() }
`
	for _, check := range []struct{ decl, diagnostic string }{
		{`api filtered(): Item? @scope(page) { return Item.first() }`, "@scope limit conflicts"},
		{`api duplicate(): [Item] @scope(page, recent) { return Item.all() }`, "@scope cannot apply more than one limit"},
		{`api split(): [Item] @scope(page) @scope(recent) { return Item.all() }`, "@scope cannot apply more than one limit"},
		{`api missing(): [Item] @scope() { return Item.all() }`, "@scope requires at least one scope name"},
		{`api invalid(): [Item] @scope(page, missing) { return Item.all() }`, "scope 'missing' not found"},
		{`api unrelated(): [Item] @scope(page) { return [] }`, "@scope requires a directly scoped query"},
		{`api changed(row: Item): [Item] @scope(page) { row.delete() return Item.all() }`, "@scope cannot filter an instance write"},
	} {
		expectError(t, analyze(t, models+check.decl), check.diagnostic)
	}
	expectNoErrors(t, analyze(t, models+`
api repeated(): [Item] @scope(page) { return Item.all() }
api other(): Other? @scope(page) { return Other.first() }
`))
}
