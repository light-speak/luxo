package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestQueryLoadInferenceKeepsCardinality(t *testing.T) {
	item := &ResolvedType{Name: "Item", Kind: TypeModel}
	a := Analyzer{types: map[string]*ResolvedType{"Item": item}}
	call := &ast.CallExpr{
		Func: &ast.MemberExpr{Object: &ast.Ident{Name: "Item"}, Field: "load"},
		Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "key"}}},
	}
	if got := a.inferCallReturnType(call); got == nil || got.Name != "Item" || got.IsList || !got.Nullable {
		t.Fatalf("positional lookup must handle a missing row: %+v", got)
	}
	call.Args[0].Name = "ownerId"
	if got := a.inferCallReturnType(call); got == nil || got.Name != "Item" || !got.IsList || got.Nullable {
		t.Fatalf("foreign-key lookup must return a list: %+v", got)
	}
}

func TestFilterFieldsRespectManagedTimestampOptOut(t *testing.T) {
	const probe = `fn lookup(stamp: DateTime): [Item] { return Item.findMany(createdAt: stamp) }`
	expectNoErrors(t, analyze(t, `model Item { id: Int @id } `+probe))
	expectError(t, analyze(t, `model Item @noTime { id: Int @id } `+probe), "has no filter field 'createdAt'")
}

func TestQueryOwnershipFollowsResolvedModel(t *testing.T) {
	for _, tc := range []struct{ method, code string }{
		{"create", `api add(): Item { return create(Item, id: 1, title: "x") }`},
		{"count", `api total(): Int { return count(Item) }`},
		{"find", `api read(): Item { return find(Item, 1) }`},
		{"all", `api catalog(): [Item] { return Item.all() }`},
		{"first", `api one(): Item? { return Item.first() }`},
		{"update", `api edit(item: Item): Int { return item.update(title: "x") }`},
		{"delete", `type Box { row: Item } api erase(box: Box): Int { return box.row.delete() }`},
		{"save", `api saveRow(item: Item): Int { item.save() return 1 }`},
		{"sum", `api total(): Int { return Item.sum(id) }`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			owner := parseFileWithName(t, "model Item @noTime { id: Int @id title: String }", "origin/catalog/model.luxo")
			consumer := parseFileWithName(t, "extend Item { title: String } "+tc.code, "origin/report/api.luxo")
			result := analyzeModules(t, []*ast.File{owner, consumer})
			expectError(t, result, "cross-module model 'Item' can only use 'load', not '"+tc.method+"'")
		})
	}
}

func TestLoadAlwaysChecksTheCallersValues(t *testing.T) {
	for _, name := range []string{"limit", "order", "where", "select", "cursor"} {
		t.Run(name, func(t *testing.T) {
			source := "model Item @noTime { id: Int @id " + name + ": String } "
			call := "): [Item] { return Item.load(" + name + ": key) }"
			expectError(t, analyze(t, source+"api probe(key: Int"+call), "load field '"+name+"' expects 'String', got 'Int'")
			expectNoErrors(t, analyze(t, source+"api probe(key: String"+call))
		})
	}
	expectError(t, analyze(t, `model Item @noTime { id: Int @id }
		api probe(row: Item): Item? { return row.load(1) }`), "requires a model type")
}

func TestKeylessWriteWindows(t *testing.T) {
	const model = "model Report @noTime { name: String } "
	const fn = "api clean(n: Int): Int { "
	for _, source := range []string{
		`return Report.where(name: "x").limit(1).delete()`,
		`return Report.offset(1 + 1).where(name: "x").update(name: "done")`,
		`return Report.limit(n).offset(0).deleteMany()`,
		`return Report.offset(0).offset(1).updateMany(name: "done")`,
		`val rows = Report.limit(n) val copy = rows return copy.where(name: "x").delete()`,
		`val rows = Report.offset(2) return rows.update(name: "done")`,
		`val rows = Report.offset(2) return rows.where(name: "x").delete()`,
		`val rows = Report.offset(2) return rows.where(name: "x").orderBy(name.asc).updateMany(name: "done")`,
		`val rows = Report.offset(2) rows.count() return rows.where(name: "x").deleteMany()`,
	} {
		t.Run(source, func(t *testing.T) {
			expectError(t, analyze(t, model+fn+source+" }"), "bounded mutation requires a declared primary key")
			expectNoErrors(t, analyze(t, "model Report @noTime { key: Int @id name: String } "+fn+source+" }"))
		})
	}
	for _, source := range []string{
		`return Report.where(name: "x").delete()`,
		`return Report.limit(1).count()`,
		`return Report.offset(1).offset(0).delete()`,
		`val rows = Report.offset(1) return rows.offset(n).delete()`,
		`val rows = Report.offset(2) val alias = rows alias.offset(0).count() return rows.delete()`,
		`val rows = Report.offset(2) val alias = rows.where(name: "x") alias.offset(0).count() return rows.delete()`,
		`val rows = Report.offset(2) val alias = rows.where(name: "x") rows.offset(0).count() return alias.delete()`,
		`val rows = Report.offset(2) var alias = rows.where(name: "x") alias.offset(0).count() return rows.delete()`,
		`val rows = Report.offset(2) var alias = Report.where(name: "x") alias = rows.orderBy(name.asc) alias.offset(0).count() return rows.delete()`,
		`val rows = Report.offset(2) rows.where(name: "x").offset(0).count() return rows.delete()`,
		`val rows = Report.offset(2) return rows.where(name: "x").offset(0).delete()`,
		`val rows = Report.offset(2) return rows.where(name: "x").offset(2).offset(0).delete()`,
		`val rows = Report.where(name: "x") val copy = rows.offset(0) return copy.delete()`,
		`val rows = Report.where(name: "x") return rows.update(name: "done")`,
	} {
		t.Run(source, func(t *testing.T) {
			expectNoErrors(t, analyze(t, model+fn+source+" }"))
		})
	}
}

func TestIncompleteWriteWindowMetadata(t *testing.T) {
	a := New()
	scope := NewScope()
	for _, expr := range []ast.Expr{
		&ast.Ident{Name: "missing"},
		&ast.Literal{Value: "0"},
		&ast.CallExpr{Func: &ast.Ident{Name: "unfinished"}},
	} {
		expr.SetQueryBuilderTypeMetadata("Report"+ast.QueryBuilderTypeSuffix, false, false)
		forgetPreviousOffset(expr, scope)
		if a.queryWriteBounds(expr, scope, false) != 0 {
			t.Fatalf("inferred a bound for incomplete %T", expr)
		}
	}
}

func TestVariadicServiceBoundary(t *testing.T) {
	for _, fn := range []string{"fn total(...ids: Int): Int @service { return ids.size }", "fn total(...ids: Int): Int @service @native"} {
		expectError(t, analyze(t, fn), "@service parameter 'ids' cannot be variadic")
	}
	expectNoErrors(t, analyze(t, "fn total(ids: [Int]): Int @service { return ids.size }"))
}

func TestKeylessPositionalReads(t *testing.T) {
	for _, typ := range []string{"Int", "Int?", "UUID", "[Int]", "Bytes"} {
		model := "model Report @noTime { id: " + typ + " title: String } "
		expectError(t, analyze(t, model+"fn read(): Report { return Report.find(1) }"), "requires a primary key")
		expectError(t, analyze(t, model+"fn read(): Report? { return Report.load(1) }"), "requires a declared primary key")
	}
	owner := parseFileWithName(t, "model Report @noTime { id: Int title: String }", "origin/notes/model.luxo")
	client := parseFileWithName(t, "extend Report { title: String }", "origin/blog/api.luxo")
	expectError(t, analyzeModules(t, []*ast.File{owner, client}), "requires a primary key")
}

func TestCRUDOperationListIsExplicit(t *testing.T) {
	for _, test := range []struct{ directive, message string }{
		{"@crud @crud(only: [get])", "duplicate @crud"},
		{"@crud(only: [get], except: [list])", "@crud accepts only one"},
		{"@crud(except: [delete], except: [deleteMany])", "@crud accepts only one"},
		{"@crud(except: [delet])", "unknown @crud operation 'delet'"},
		{"@crud(only: [new])", "unknown @crud operation 'new'"},
		{`@crud(except: ["delete"])`, "@crud expects operation names"},
		{"@crud(except: delete)", "@crud expects an operation list"},
		{"@crud([get])", "@crud expects only: or except:"},
		{"@crud(exlude: [delete])", "@crud expects only: or except:"},
		{"@crud(only: [get,list,get])", "duplicate @crud operation 'get'"},
	} {
		t.Run(test.directive, func(t *testing.T) {
			expectError(t, analyze(t, "model Account "+test.directive+" { key: Int @id name: String }"), test.message)
		})
	}
	expectNoErrors(t, analyze(t, "model Account @crud(only: [list, get, create, update, delete, deleteMany]) { key: Int @id name: String }"))
}

func TestQueryCallsRequireImplementedOperations(t *testing.T) {
	for _, sample := range []struct{ call, message string }{
		{"Item.update(name: \"x\")", "update requires a model instance"},
		{"Item.where().upsert(name: \"x\")", "upsert is unsupported"},
		{"Item.upsert(id: 1)", "upsert is unsupported"},
		{"Item.aggregate(count: true)", "aggregate is unsupported"},
		{"Item.where().load(1)", "load requires a model type"},
		{"Item.where().delete(1)", "delete accepts no arguments"},
		{"Item.where().paginate(page: 1)", "paginate is unsupported"},
		{"Item.raw(\"SELECT 1\")", "raw is unsupported"},
		{"Item.where().create(name: \"x\")", "create requires a model type"},
		{"Item.where().first().create(name: \"x\")", "create requires a model type"},
		{"update(Item, name: \"x\")", "update requires a model instance"},
		{"delete(Item, id: 1)", "delete requires a model instance"},
		{"save(Item)", "save requires a model instance"},
		{"upsert(Item, name: \"x\")", "upsert is unsupported"},
		{"aggregate(Item, count: true)", "aggregate is unsupported"},
		{"raw(\"SELECT 1\")", "raw is unsupported"},
		{"paginate(Item, limit: 1)", "paginate is unsupported"},
		{"create(1, id: 1)", "create requires a model type"},
		{"create()", "create requires a model type"},
		{"create(target: Item, id: 1)", "create requires a model type"},
	} {
		t.Run(sample.call, func(t *testing.T) {
			expectError(t, analyze(t, queryWindowModel+"fn test() { "+sample.call+" }"), sample.message)
		})
	}
	expectNoErrors(t, analyze(t, `fn raw(x: Int): Int { x }
fn paginate(x: Int): Int { x }
fn aggregate(x: Int): Int { x }
fn update(x: Int): Int { x }
fn upsert(x: Int): Int { x }
fn ok(): Int { update(upsert(paginate(raw(aggregate(1))))) }`))
}

func TestBuilderCannotBeAnImplicitResult(t *testing.T) {
	for _, body := range []string{
		"api implicit(): [Item] { Item.where(id > 1) }",
		"api implicit(): [Item] @paginate(defaultPageSize: 2) { Item.where().orderBy(id.desc) }",
		"fn implicit(): [Item] { val q = Item.where() q }",
		"fn implicit(): ItemQueryBuilder { Item.where() } type ItemQueryBuilder { id: Int }",
	} {
		expectError(t, analyze(t, queryWindowModel+body), "query builder")
	}
	expectNoErrors(t, analyze(t, queryWindowModel+`api complete(): [Item] { Item.where(id > 1).all() }`))
	expectError(t, analyze(t, queryWindowModel+`type ItemQueryBuilder { id: Int }
fn explicit(): ItemQueryBuilder { return Item.where() }`), "return expects")
}

func TestNestedRowMutationResultTypes(t *testing.T) {
	const model = queryWindowModel + "type Box { row: Item }"
	for _, op := range []string{"delete()", "update(name: \"x\")"} {
		expectNoErrors(t, analyze(t, model+"fn ok(box: Box): Int { return box.row."+op+" }"))
		expectError(t, analyze(t, model+"fn wrong(box: Box): Item { return box.row."+op+" }"), "got 'Int'")
	}
}

func TestOnlyRowsWithDeclaredKeysAllowIdentityWrites(t *testing.T) {
	for _, fields := range []string{"", "id: Int", "id: UUID @auto"} {
		model := "model Report @noTime { " + fields + " title: String } "
		expectNoErrors(t, analyze(t, model+`fn allReports(): [Report] { return Report.where(title: "new").all() }`))
		expectError(t, analyze(t, "model Report @crud @noTime { "+fields+" title: String }"), "@crud requires a declared primary key")
		for _, options := range []string{"only: [list, create]", "except: [get, update, delete, deleteMany]"} {
			expectNoErrors(t, analyze(t, "model Report @crud("+options+") @noTime { "+fields+" title: String }"))
		}
		for _, operation := range []string{"get", "update", "delete", "deleteMany"} {
			expectError(t, analyze(t, "model Report @crud(only: ["+operation+"]) @noTime { "+fields+" title: String }"), "@crud requires a declared primary key")
		}
		for _, call := range []string{`row.update(title: "new")`, "row.delete()", "row.save()"} {
			expectError(t, analyze(t, model+"fn act(row: Report) { "+call+" }"), "requires a declared primary key")
		}
	}
	const withKey = `model Root @noTime { code: UUID @id }
	model Report : Root @noTime @crud { title: String }
	fn act(row: Report) { row.update(title: "new") row.delete() row.save() }`
	expectNoErrors(t, analyze(t, withKey))
	const report = `model Report @noTime { title: String }`
	expectError(t, analyze(t, report+"fn byKey(): Report { return Report.find(1) }"), "requires a primary key")
	expectError(t, analyze(t, report+"fn bad(): Report { return Report.find(id: 1) }"), "no filter field 'id'")
}

func TestRejectQueriesOnOneRow(t *testing.T) {
	for _, call := range []string{"all()", "first()", "find(id: 1)", "findFirst()", "findMany()", "load(1)", "sum { it.id }", "avg { it.id }", "min { it.id }", "max { it.id }"} {
		t.Run(call, func(t *testing.T) {
			expectError(t, analyze(t, queryWindowModel+"fn inspect(item: Item) { item."+call+" }"), "requires a model type or query builder")
		})
	}
}

func TestComputedFieldsUseInheritedColumns(t *testing.T) {
	const src = `model Root @noTime { id: Int @id }
	model Report : Root @noTime {
	  responses: [Response] @by(id -> reportId)
	  val responseCount: Int get @count(responses)
	  val total: Int get @sum(responses.points)
	}
	model Common @noTime { reportId: Int points: Int }
	model Response : Common @noTime { id: Int @id }`
	expectNoErrors(t, analyze(t, src))
}
