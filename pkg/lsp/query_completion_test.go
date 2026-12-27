package lsp

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

const completionQueryModel = `
type RecordFields { inherited: String @immutable }
model Record : RecordFields @noTime {
  id: Int @id
  label: String
  fixed: String @immutable
  secret: String @encrypt
}
`

func TestEnumMemberCompletionRequiresDeclarationAndPlainDot(t *testing.T) {
	const stages = "enum Stage { READY review DONE }\n"
	for _, test := range []struct {
		name, source string
		want, absent []string
	}{
		{"declaration", "fn current(): Stage { return Stage.RE| }", []string{"READY"}, []string{"review"}},
		{"member case", "fn current(): Stage { return Stage.re| }", []string{"review"}, []string{"READY"}},
		{"receiver case", "fn current(): Stage { return stage.RE| }", nil, []string{"READY"}},
		{"parameter", "fn current(value: Stage): Stage { return value.RE| }", nil, []string{"READY"}},
		{"nullable parameter", "fn current(value: Stage?): Stage? { return value?.RE| }", nil, []string{"READY"}},
		{"alias", "fn current(value: Stage): Stage { val alias = value return alias.RE| }", nil, []string{"READY"}},
		{"safe declaration", "fn current(): Stage? { return Stage?.RE| }", nil, []string{"READY"}},
		{"parameter shadows declaration", "fn current(Stage: Stage): Stage { return Stage.RE| }", nil, []string{"READY"}},
		{"local shadows declaration", "fn current(value: Stage): Stage { val Stage = value return Stage.RE| }", nil, []string{"READY"}},
		{"unfinished shadow", "fn current(value: Stage): Stage { val Stage = value return Stage.|", nil, []string{"READY"}},
		{"initializer uses declaration", "fn current(): Stage { val Stage = Stage.RE| return Stage }", []string{"READY"}, nil},
		{"string shadows declaration", `fn current(): String { val Stage = "ready" return Stage.tr| }`, []string{"trim"}, []string{"READY"}},
		{"record shadows declaration", "type Notes { remarks: String } fn current(Stage: Notes): String { return Stage.re| }", []string{"remarks"}, []string{"review"}},
		{"other function parameter", "fn first(value: Stage): Stage { return value } fn current(value: String): String { return value.re| }", []string{"replace"}, []string{"review"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, stages+test.source)
			checkQueryCompletionLabels(t, server.getCompletions(doc, pos), test.want, test.absent)
		})
	}
}

func TestQueryCompletionRespectsReceiver(t *testing.T) {
	for _, test := range []struct {
		name, source string
		want, absent []string
	}{
		{"model", "fn edit() { Record.| }", []string{"find", "findFirst", "findMany", "deleteMany", "updateMany"}, []string{"delete", "update", "save", "upsert", "paginate"}},
		{"safe access on a model", "fn edit() { Record?.| }", []string{"label"}, []string{"createMany", "where", "save"}},
		{"row", "fn edit(record: Record) { record.| }", []string{"label", "delete", "update", "save"}, []string{"find", "deleteMany", "updateMany", "upsert", "paginate"}},
		{"nullable row", "fn edit(record: Record?) { record?.| }", []string{"delete", "update", "save"}, []string{"deleteMany", "updateMany"}},
		{"model name shadowed", "fn edit(Record: Record) { Record.| }", []string{"label", "delete", "update", "save"}, []string{"deleteMany", "updateMany"}},
		{"row alias", "fn edit() { val row = Record.find(id: 1) row.| }", []string{"delete", "update", "save"}, []string{"deleteMany", "updateMany"}},
		{"typed row alias", "fn edit() { val row: Record = Record.find(id: 1) row.| }", []string{"delete", "update", "save"}, []string{"deleteMany"}},
		{"API row", "api edit(record: Record): Record { record.sa|ve() }", []string{"save"}, []string{"updateMany"}},
		{"resolved member", "type Box { row: Record } fn edit(box: Box) { box.row.sa|ve() }", []string{"save"}, []string{"updateMany"}},
		{"resolved model member can delete", "type Box { row: Record } fn edit(box: Box) { box.row.de|lete() }", []string{"delete"}, []string{"deleteMany"}},
		{"incomplete member named like model", "type Box { Record: Record } fn edit(box: Box) { box.Record.| }", nil, []string{"deleteMany", "updateMany"}},
		{"single query result can update", `fn edit() { Record.find(id: 1).up|date(label: "x") }`, []string{"update"}, []string{"updateMany"}},
		{"invalid row query", "fn edit(record: Record) { record.where(id: 1).up| }", nil, []string{"update", "updateMany"}},
		{"invalid list find", "fn edit(records: [Record]) { records.find(id: 1).de| }", nil, []string{"delete", "deleteMany"}},
		{"direct filtered list", "fn edit() { Record.find(where: id == 1).| }", nil, []string{"delete", "deleteMany"}},
		{"direct empty query", "fn edit() { Record.findMany().sa| }", nil, []string{"save"}},
		{"query alias", "fn edit() { val query = Record.where(id: 1) query.| }", []string{"all", "first", "update", "delete", "updateMany", "deleteMany"}, []string{"save", "upsert", "paginate"}},
		{"model shadowed by query", "fn edit() { val Record = Record.where(id: 1) Record.| }", []string{"update", "delete", "updateMany", "deleteMany"}, []string{"save"}},
		{"nested row shadow", "fn edit() { if true { val Record = Record.find(id: 1) Record.| } }", []string{"update", "delete", "save"}, []string{"deleteMany", "updateMany"}},
		{"loop iterator shadows model", "fn edit() { for Record in 1..2 { Record.| } }", nil, []string{"createMany", "updateMany", "label"}},
		{"lambda parameter shadows model", "fn edit() { [1].map { Record -> Record.| } }", nil, []string{"createMany", "updateMany", "label"}},
		{"loop iterator ends with block", "fn edit() { for Record in 1..2 {} Record.| }", []string{"createMany"}, nil},
		{"destructuring shadows model", "fn edit() { val (x, Record) = await { 1 2 } Record.| }", nil, []string{"createMany", "updateMany", "label"}},
		{"initializer uses outer name", "fn edit() { val Record = Record.| }", []string{"createMany", "label"}, nil},
		{"initializer uses outer name in lambda", "fn edit() { val Record = [1].map { Record.| } }", []string{"createMany", "label"}, nil},
		{"async shadow", "fn edit() { async { val Record = 1 Record.| } }", nil, []string{"createMany", "updateMany", "label"}},
		{"await shadow", "fn edit() { await { val Record = 1 Record.| } }", nil, []string{"createMany", "updateMany", "label"}},
		{"nested transaction query", "fn edit() { transaction { val q = Record.where() q.| } }", []string{"all", "where", "orderBy"}, []string{"createMany", "save"}},
		{"incomplete middleware shadow", "middleware edit { val Record = Record.find(id: 1) Record.| }", []string{"label", "save"}, []string{"createMany", "updateMany"}},
		{"incomplete listener shadow", "event Changed(record: Record) on Changed { Record -> Record.| }", nil, []string{"createMany", "updateMany", "label"}},
		{"string with dot", "fn edit() { val hint = \"Record. |\" }", nil, []string{"createMany", "updateMany", "label"}},
		{"loop block", "fn edit() { for id in 1..2 { val row = Record.find(id: id) row.| } }", []string{"update", "delete", "save"}, []string{"deleteMany", "updateMany"}},
		{"outer row inside loop", "fn edit() { val row = Record.find(id: 1) for id in 1..2 { row.| } }", []string{"update", "delete", "save"}, []string{"deleteMany", "updateMany"}},
		{"query chain", "fn edit() { Record.where(id: 1).| }", []string{"all", "first", "update", "delete", "updateMany", "deleteMany"}, []string{"save", "upsert", "paginate"}},
		{"incomplete statement", "fn edit(record: Record) { (record.|", []string{"delete", "update", "save"}, []string{"deleteMany", "updateMany"}},
		{"incomplete list declaration", "fn other() {} fn edit(records: [Record]) { val row: Record = Record.find(id: 1) val values = [row.|", []string{"delete", "save"}, []string{"deleteMany", "updateMany"}},
		{"found rows", "fn edit() { val rows = Record.findMany() rows.| }", []string{"map"}, []string{"delete", "save", "update", "deleteMany", "updateMany"}},
		{"list", "fn edit(records: [Record]) { records.| }", []string{"filter"}, []string{"delete", "save", "update", "deleteMany", "updateMany"}},
		{"variadic list", "fn edit(...records: Record) { records.| }", []string{"filter"}, []string{"delete", "save", "update", "deleteMany", "updateMany"}},
		{"non-model", "fn edit(text: String) { text.| }", []string{"trim"}, []string{"delete", "save", "update", "deleteMany", "updateMany", "paginate"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, completionQueryModel+test.source)
			checkQueryCompletionLabels(t, server.getCompletions(doc, pos), test.want, test.absent)
		})
	}
}

func TestQueryCompletionRequiresKeyForInstanceWrites(t *testing.T) {
	server, doc, pos := relationFixture(t, "model Record { id: Int name: String } fn edit(row: Record) { row.| }")
	checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{"name"}, []string{"save", "update", "delete"})
	server, doc, pos = relationFixture(t, "model Root { key: UUID @id } model Record : Root { name: String } fn edit(row: Record) { row.| }")
	checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{"name", "save", "update", "delete"}, nil)
}

func TestLoadCompletionDistinguishesModelFromRowsAndBuilders(t *testing.T) {
	server, doc, pos := relationFixture(t, "model Record @noTime { key: String @id } fn lookup() { Record.| }")
	items := server.getCompletions(doc, pos)
	checkQueryCompletionLabels(t, items, []string{"find", "load"}, nil)
	for _, item := range items {
		if item.Label == "find" && strings.Contains(item.Detail, "id:") {
			t.Fatal("find completion hardcodes a nonexistent id column")
		}
	}
	for _, receiver := range []string{"item", "Record.where(key: \"x\")"} {
		server, doc, pos = relationFixture(t, "model Record @noTime { key: String @id } fn lookup(item: Record) { "+receiver+".| }")
		checkQueryCompletionLabels(t, server.getCompletions(doc, pos), nil, []string{"load"})
	}
}

const completionScopedModels = `
model Record @noTime { id: Int @id scope visible = where(id > 0) }
model Other @noTime { id: Int @id scope visible = where(id > 0) }
`

func TestQueryCompletionHidesScopedLoad(t *testing.T) {
	for _, test := range []struct {
		name, source         string
		forbidden, diagnosed bool
	}{
		{"model result", `api list(): [Record] @scope(visible) { Record.|load(1) return Record.all() }`, true, true},
		{"scalar result", `api total(): Int @scope(visible) { Record.|load(1) return Record.count() }`, true, true},
		{"another model", `api list(): [Record] @scope(visible) { Other.|load(1) return Record.all() }`, false, false},
		{"another model in scalar API", `api total(): Int @scope(visible) { Other.|load(1) return Record.count() }`, false, false},
		{"missing member", `api list(): [Record] @scope(visible) { return Record.|`, true, false},
		{"unfinished load on a different model", `api list(): [Record] @scope(visible) { return Other.|`, false, false},
		{"scalar model awaiting analysis", `api total(): Int @scope(visible) { val count = Record.count() Record.|`, false, false},
		{"ambiguous scalar scope", `api total(): Int @scope(visible) { val count = Record.count() + Other.count() Record.|`, false, false},
		{"bound query alias shadows a model", `api total(): Int @scope(visible) { val Record = Other.where(id > 0) Other.|load(1) return Record.count() }`, true, true},
		{"missing scope argument", `api list(): [Record] @scope() { return Record.|`, false, false},
		{"named scope argument", `api list(): [Record] @scope(named: visible) { return Record.|`, false, false},
		{"missing return type", `api list() @scope(visible) { return Record.|`, false, false},
		{"native API", `api list(): [Record] @native @scope(visible) { return Record.|`, false, false},
		{"ordinary API", `api list(): [Record] { return Record.|`, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, completionScopedModels+test.source)
			var diagnostic bool
			for _, problem := range doc.Result.Errors {
				if strings.Contains(problem.Message, "@scope cannot filter load") {
					diagnostic = true
				}
			}
			if diagnostic != test.diagnosed {
				t.Fatalf("scope diagnostic = %v; diagnostics: %v", diagnostic, doc.Result.Errors)
			}
			items := server.getCompletions(doc, pos)
			if test.forbidden {
				checkQueryCompletionLabels(t, items, []string{"where"}, []string{"load"})
			} else {
				checkQueryCompletionLabels(t, items, []string{"where", "load"}, nil)
			}
		})
	}
}

func TestQueryCompletionUsesEditedScope(t *testing.T) {
	server, doc, _ := relationFixture(t, completionScopedModels+`api list(): [Record] @scope(visible) { return Record.|all() }`)
	edited := *doc
	edited.analysisRevision = 0

	source, pos := markedPosition(t, completionScopedModels+`api list(): [Record] { return Record.|`)
	edited.Content = source
	checkQueryCompletionLabels(t, server.getCompletions(&edited, pos), []string{"load"}, nil)

	source, pos = markedPosition(t, completionScopedModels+`api list(): [Record] @scope(visible) { return Record.|`)
	edited.Content = source
	checkQueryCompletionLabels(t, server.getCompletions(&edited, pos), []string{"where"}, []string{"load"})
}

func TestLoopRowCompletion(t *testing.T) {
	for _, test := range []struct {
		name, source string
		want, absent []string
	}{
		{"checked row", `fn edit(rows: [Record]) { for row in rows { row.up|date(label: "x") } }`, []string{"update"}, []string{"updateMany"}},
		{"unfinished member", `fn edit(rows: [Record]) { for row in rows { row.|`, []string{"label", "update", "delete", "save"}, []string{"find", "deleteMany", "updateMany"}},
		{"iterator name reused from list", `fn edit(rows: [Record]) { for rows in rows { rows.|`, []string{"update", "delete"}, []string{"updateMany"}},
		{"local list alias", `fn edit(rows: [Record]) { val records = rows for row in records { row.|`, []string{"update", "delete"}, []string{"updateMany"}},
		{"query result list", `fn edit() { val rows = Record.where(id: 1).all() for row in rows { row.|`, []string{"update", "delete"}, []string{"find", "updateMany"}},
		{"filtered list", `fn edit() { for row in Record.find(where: id == 1) { row.|`, []string{"update", "delete"}, []string{"updateMany"}},
		{"uncalled list function", `fn list(): [Record] { return [] } fn edit() { for row in list { row.|`, nil, []string{"label", "update", "delete"}},
		{"query builder", `fn edit() { val rows = Record.where(id: 1) for row in rows { row.|`, nil, []string{"label", "update", "delete", "updateMany"}},
		{"loop shadows model", `fn edit(rows: [Record]) { for Record in rows { Record.|`, []string{"label", "update", "delete"}, []string{"createMany", "updateMany"}},
		{"nested row", `fn edit(rows: [Record]) { for row in rows { for index in 0..1 { row.|`, []string{"update", "delete"}, []string{"updateMany"}},
		{"nested index shadows iterator", `fn edit(rows: [Record]) { for Record in rows { for Record in 0..1 { Record.|`, nil, []string{"label", "update", "delete", "updateMany"}},
		{"scalar local shadows iterator", `fn edit(rows: [Record]) { for Record in rows { val Record = 1 Record.|`, nil, []string{"label", "update", "delete", "updateMany"}},
		{"iterator ends with block", `fn edit(rows: [Record]) { for Record in rows {} Record.|`, []string{"label", "createMany", "updateMany"}, []string{"update", "delete"}},
		{"for expression", `fn edit(rows: [Record]) { val picked = for row in rows { row.|`, []string{"update", "delete"}, []string{"updateMany"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, completionQueryModel+test.source)
			checkQueryCompletionLabels(t, server.getCompletions(doc, pos), test.want, test.absent)
		})
	}
}

func TestLoopRowCompletionSetterArguments(t *testing.T) {
	const checked = `fn edit(rows: [Record]) { for row in rows { row.update(|label: "x") } }`
	want := []string{"label", "secret"}
	absent := []string{"where", "fixed", "inherited"}
	server, doc, pos := relationFixture(t, completionQueryModel+checked)
	checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), want, absent)

	for _, test := range []struct {
		name, source string
		want, absent []string
	}{
		{"unfinished setter", `fn edit(rows: [Record]) { for Record in rows { Record.update(|`, want, absent},
		{"scalar index", `fn edit(rows: [Record]) { for Record in rows { for Record in 0..1 { Record.update(|`, nil, want},
		{"different parameter type", `fn edit(rows: [Int]) { for Record in rows { Record.update(|`, nil, want},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, pos := markedPosition(t, completionQueryModel+test.source)
			edited := *doc
			edited.Content = source
			edited.analysisRevision = 0
			checkQueryCompletionLabels(t, server.getCRUDCompletions(&edited, pos), test.want, test.absent)
		})
	}
}

func TestQueryCompletionOnlySuggestsAcceptedArguments(t *testing.T) {
	for _, test := range []struct {
		source       string
		want, absent []string
	}{
		{"Record.find(|)", []string{"where", "order", "limit", "offset", "label"}, []string{"orderBy", "first", "last"}},
		{"Record.findMany(|)", []string{"where", "order", "limit", "offset"}, []string{"orderBy", "first", "last"}},
		{"Record.findFirst(|)", []string{"where", "order", "limit", "offset"}, []string{"orderBy", "first", "last"}},
		{"findMany(Record, |)", []string{"where", "order"}, []string{"orderBy", "first", "last"}},
		{"record.update(|)", []string{"label", "secret"}, []string{"where", "fixed", "inherited"}},
		{"record?.update(|)", []string{"label", "secret"}, []string{"where", "fixed", "inherited"}},
		{"Record.where(id: 1).update(|)", []string{"label", "secret"}, []string{"where", "fixed", "inherited"}},
		{"Record.where(id: 1).updateMany(|)", []string{"where", "label", "secret"}, []string{"fixed", "inherited"}},
		{"Record.updateMany(|)", []string{"where", "label", "secret"}, []string{"fixed", "inherited"}},
		{"Record.deleteMany(|)", []string{"where"}, nil},
		{"Record.where(id: 1).deleteMany(|)", []string{"where"}, nil},
		{"record.delete(|)", nil, []string{"where", "label"}},
		{"Record.where(id: 1).delete(|)", nil, []string{"where", "label"}},
		{"Record.update(|)", nil, []string{"where", "label", "fixed"}},
		{"Record.create(|)", []string{"label", "fixed", "secret", "inherited"}, []string{"where"}},
	} {
		t.Run(test.source, func(t *testing.T) {
			server, doc, pos := relationFixture(t, completionQueryModel+"fn edit(record: Record) { "+test.source+" }")
			checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), test.want, test.absent)
		})
	}
}

const completionFilterFields = `
type Details { weight: Int }
model Product @noTime {
  id: Int @id
  label: String
  labels: [String]
  scores: [Int]
  details: Details
  settings: JSON?
  order: String
}
`

func TestQueryCompletionSuggestsScalarFilterFields(t *testing.T) {
	for _, call := range []string{
		`Product.where(|labels: ["one"])`,
		`Product.find(|labels: ["one"])`,
		`Product.findMany(|labels: ["one"])`,
		`Product.findFirst(|labels: ["one"])`,
		`findMany(Product, |labels: ["one"])`,
	} {
		t.Run(call, func(t *testing.T) {
			server, doc, pos := relationFixture(t, completionFilterFields+"fn query() { "+call+" }")
			diagnosed := slices.ContainsFunc(doc.Result.Errors, func(problem semantic.Error) bool {
				return strings.Contains(problem.Message, "filter field 'labels' must be a stored scalar")
			})
			if !diagnosed {
				t.Fatalf("missing scalar filter diagnostic: %v", doc.Result.Errors)
			}
			checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{"id", "label", "settings"}, []string{"labels", "scores", "details"})
		})
	}
	server, doc, pos := relationFixture(t, completionFilterFields+`fn query(value: Details) { Product.where(|details: value) }`)
	if !slices.ContainsFunc(doc.Result.Errors, func(problem semantic.Error) bool {
		return strings.Contains(problem.Message, "filter field 'details' must be a stored scalar")
	}) {
		t.Fatalf("missing scalar filter diagnostic for value type: %v", doc.Result.Errors)
	}
	checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), []string{"label", "settings"}, []string{"details"})
	for _, call := range []string{`Product.create(|)`, `Product.updateMany(|)`} {
		t.Run(call, func(t *testing.T) {
			server, doc, pos := relationFixture(t, completionFilterFields+"fn query() { "+call+" }")
			checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), []string{"labels", "scores"}, nil)
		})
	}
	server, doc, pos = relationFixture(t, completionFilterFields+`fn query() { Product.orderBy(|details.asc) }`)
	if !slices.ContainsFunc(doc.Result.Errors, func(problem semantic.Error) bool {
		return strings.Contains(problem.Message, "order requires a stored field")
	}) {
		t.Fatalf("missing order diagnostic for value type: %v", doc.Result.Errors)
	}
	checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), []string{"labels", "scores"}, []string{"details"})
	server, doc, pos = relationFixture(t, completionFilterFields+`fn query() { Product.find(|order: "ordinary field") }`)
	if !slices.ContainsFunc(doc.Result.Errors, func(problem semantic.Error) bool {
		return strings.Contains(problem.Message, "order requires a stored field")
	}) {
		t.Fatalf("missing sort argument diagnostic: %v", doc.Result.Errors)
	}
	var orders []CompletionItem
	for _, item := range server.getCRUDCompletions(doc, pos) {
		if item.Label == "order" {
			orders = append(orders, item)
		}
	}
	if len(orders) != 1 || !strings.Contains(orders[0].Detail, "sort order") {
		t.Fatalf("find order completions = %v", orders)
	}
	server, doc, pos = relationFixture(t, completionFilterFields+`fn query() { Product.where(|order: "ordinary field") }`)
	checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), []string{"order"}, nil)
}

func TestQueryCompletionFollowsMutationFieldRules(t *testing.T) {
	const models = `
model Related @noTime { id: Int @id managedId: Int }
model Base @noTime {
  id: Int @serial
  createdAt: DateTime
  inheritedInternal: String @internal
  inheritedFixed: String @immutable
  inherited: String
  overridden: String @internal
}
model Middle : Base @noTime {}
model Alternate : Base @noTime { inherited: String @internal }
model Managed : Middle, Alternate @soft {
  updatedAt: DateTime
  deletedAt: DateTime?
  secret: String @internal
  encrypted: String @encrypt
  digest: String @hash
  hidden: String @hidden
  fixed: String @immutable
  overridden: String
  where: Boolean
  label: String
  related: [Related]
  val computed: Int get @count(related)
}
model Manual : Middle @noTime {
  id: Int @id
  updatedAt: DateTime
}
model Automatic @noTime { id: UUID @id @auto label: String }
`
	for _, test := range []struct {
		call string
		want []string
	}{
		{"Managed.create(|)", []string{"deletedAt", "digest", "encrypted", "fixed", "hidden", "inherited", "inheritedFixed", "label", "overridden", "where"}},
		{"row.update(|)", []string{"deletedAt", "digest", "encrypted", "hidden", "inherited", "inheritedInternal", "label", "overridden", "secret"}},
		{"Managed.where(id: 1).update(|)", []string{"deletedAt", "digest", "encrypted", "hidden", "inherited", "inheritedInternal", "label", "overridden", "secret"}},
		{"Managed.updateMany(|)", []string{"deletedAt", "digest", "encrypted", "hidden", "inherited", "inheritedInternal", "label", "overridden", "secret", "where"}},
		{"updateMany(Managed, |)", []string{"deletedAt", "digest", "encrypted", "hidden", "inherited", "inheritedInternal", "label", "overridden", "secret", "where"}},
		{"create(Manual, |)", []string{"createdAt", "id", "inherited", "inheritedFixed", "updatedAt"}},
		{"manual.update(|)", []string{"createdAt", "id", "inherited", "inheritedInternal", "overridden", "updatedAt"}},
		{"Automatic.create(|)", []string{"label"}},
	} {
		t.Run(test.call, func(t *testing.T) {
			server, doc, pos := relationFixture(t, models+"fn write(row: Managed, manual: Manual) { "+test.call+" }")
			if got := labelsOf(server.getCRUDCompletions(doc, pos)); !slices.Equal(got, test.want) {
				t.Fatalf("setter suggestions = %v, want %v", got, test.want)
			}
		})
	}
}

func checkQueryCompletionLabels(t *testing.T, completions []CompletionItem, want, absent []string) {
	t.Helper()
	labels := labelsOf(completions)
	for _, label := range want {
		if !slices.Contains(labels, label) {
			t.Errorf("missing %q in %v", label, labels)
		}
	}
	for _, label := range absent {
		if slices.Contains(labels, label) {
			t.Errorf("unexpected %q in %v", label, labels)
		}
	}
}

func TestQueryBindingsInTransactionNode(t *testing.T) {
	local := &ast.ValStmt{Name: "q", Pos: token.Position{Offset: 4}}
	body := &ast.Block{EndPos: token.Position{Offset: 20}, Stmts: []ast.Stmt{local}}
	block := &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: &ast.TransactionExpr{Body: body}}}}
	if got, ok := queryCompletionLocal(block, "q", 10); !ok || got != local {
		t.Fatal("transaction binding is missing inside its block")
	}
	if _, ok := queryCompletionLocal(block, "q", 21); ok {
		t.Fatal("transaction binding escaped its block")
	}
}

func TestQueryArgumentContextPreservesDeclaredFunction(t *testing.T) {
	source := completionQueryModel + "fn findMany(typeName: Record): Int { return 1 } fn edit(row: Record) { findMany(row, |) }"
	server, doc, pos := relationFixture(t, source)
	checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), nil, []string{"where", "order", "label"})
}

func TestQueryArgumentContextPreservesLocalShadowing(t *testing.T) {
	for _, source := range []string{
		"fn edit(findMany: Int) { findMany(Record, |) }",
		"fn edit() { val findMany = 1 findMany(Record, |) }",
		"fn edit() { for findMany in 1..2 { findMany(Record, |) } }",
	} {
		server, doc, pos := relationFixture(t, completionQueryModel+source)
		checkQueryCompletionLabels(t, server.getCRUDCompletions(doc, pos), nil, []string{"where", "order", "label"})
	}
}

func TestQueryArgumentBoundary(t *testing.T) {
	for _, input := range []struct {
		call, method string
	}{
		{"Record.create(label: wrap([1, 2]), fi|xed: 2)", "create"},
		{"Record.create(label: { fi|xed: 2 })", ""},
		{"Record.create(label: [fi|xed])", ""},
	} {
		_, doc, pos := relationFixture(t, completionQueryModel+"fn edit() { "+input.call+" }")
		if method, _ := getQueryArgumentContext(doc, pos); method != input.method {
			t.Errorf("%s: got method %q, want %q", input.call, method, input.method)
		}
	}
	_, doc, pos := relationFixture(t, completionQueryModel+"fn edit() { unknown().| }")
	cursor, _ := cursorAt(doc.Content, pos)
	dot, _ := tokenIndex(doc.Tokens, cursor.offset-1)
	if receiver, _ := (queryCompletionScope{doc: doc}).receiverAtDot(dot); receiver.model != nil {
		t.Fatal("an unresolved call must not supply a model")
	}
}

func TestQueryCompletionWithIncompleteAnalysis(t *testing.T) {
	server, doc, pos := relationFixture(t, completionQueryModel+"Record.|")
	truncated := *doc
	truncated.File = nil
	checkQueryCompletionLabels(t, server.getCompletions(&truncated, pos), []string{"deleteMany"}, []string{"delete"})
}

func TestQueryHoverDoesNotAdvertiseUnsupportedPagination(t *testing.T) {
	if desc := builtinFunctionDescription("paginate"); desc != "" {
		t.Errorf("hover advertised unsupported pagination call: %q", desc)
	}
	for _, method := range []string{"find", "findMany", "findFirst"} {
		if desc := builtinFunctionDescription(method); !strings.Contains(desc, "order:") {
			t.Errorf("%s hover lacks named sorting: %q", method, desc)
		}
	}
}

func TestEditorHintsMatchExecutableDeclarations(t *testing.T) {
	checkQueryCompletionLabels(t, getCollectionMethodCompletions(),
		[]string{"filter", "joinToString", "size", "any"},
		[]string{"count", "all", "firstOrNull", "groupBy", "first", "last", "distinct", "flatten", "take", "drop"})
	for _, name := range []string{"firstOrNull", "last", "distinct"} {
		if desc := memberMethodDescription(name); desc != "" {
			t.Errorf("unsupported list method %q advertised: %q", name, desc)
		}
	}
	for _, name := range []string{"first", "count"} {
		if desc := memberMethodDescription(name); !strings.Contains(desc, name+"()") {
			t.Errorf("expected query syntax for %q, got %q", name, desc)
		}
	}
	for _, name := range []string{"aggregate", "raw", "groupBy"} {
		if desc := builtinFunctionDescription(name); desc != "" {
			t.Errorf("unsupported top-level call %q advertised: %q", name, desc)
		}
	}
	if desc := memberMethodDescription("groupBy"); !strings.Contains(desc, ".select {") || !strings.Contains(desc, "group.key") {
		t.Errorf("missing grouped query projection: %q", desc)
	}
	for _, snippets := range []bool{false, true} {
		checkQueryCompletionLabels(t, getKeywordCompletions("us", snippets), nil, []string{"use"})
	}
	if desc := keywordDescription("use"); !strings.Contains(desc, "does not import") || !strings.Contains(desc, "不会导入") {
		t.Errorf("missing import limitation: %q", desc)
	}
}

func TestQueryWindowHints(t *testing.T) {
	const source = "model Row @noTime { id: Int @id }\napi rows(): [Row] { return Row.offset(1).limit(2).all() }"
	const uri = "file:///query-window.luxo"
	server, output := newTestServer()
	openDoc(server, output, uri, source)
	line := strings.SplitN(source, "\n", 2)[1]
	for name, detail := range map[string]string{"limit": "limit(0)", "offset": "before limit"} {
		output.Reset()
		pos := Position{Line: 1, Character: strings.Index(line, name) + 2}
		if hover := requestHover(server, output, uri, pos); !strings.Contains(hover, detail) {
			t.Errorf("%s hover lacks %q: %s", name, detail, hover)
		}
	}
	for _, expr := range []string{"Record.where().|", "Record.findMany(|)"} {
		server, doc, pos := relationFixture(t, completionQueryModel+"fn test() { "+expr+" }")
		hints := map[string]string{}
		for _, item := range server.getCompletions(doc, pos) {
			hints[item.Label] = item.Detail
		}
		if !strings.Contains(hints["limit"], "0") || !strings.Contains(hints["offset"], "before limit") {
			t.Errorf("%s: missing zero and order hints: %s, %s", expr, hints["limit"], hints["offset"])
		}
	}
}

func TestQueryReceiverCompletionBeforeReanalysis(t *testing.T) {
	server, original, _ := relationFixture(t, completionQueryModel+"fn edit(Record: Record) { Record| }")
	source, pos := markedPosition(t, completionQueryModel+"fn edit(Record: Record) { Record.| }")
	edited := *original
	edited.Content = source
	edited.analysisRevision = 0
	checkQueryCompletionLabels(t, server.getCompletions(&edited, pos), []string{"save", "delete", "update"}, []string{"deleteMany", "updateMany"})
}

func TestQueryArgumentCompletionBeforeReanalysis(t *testing.T) {
	for _, test := range []struct {
		name, source string
		want, absent []string
	}{
		{"model", "fn edit() { Record.find(|", []string{"where", "order", "label"}, nil},
		{"row", "fn edit(row: Record) { row.update(|", []string{"label", "secret"}, []string{"where"}},
		{"chain", "fn edit() { Record.where(id: 1).update(|", []string{"label", "secret"}, []string{"where"}},
		{"local model shadow", "fn edit(Record: Int) { Record.find(|", nil, []string{"where", "order", "label"}},
		{"safe model access", "fn edit() { Record?.find(|", nil, []string{"where", "order", "label"}},
		{"builtin", "fn edit() { findMany(Record, |", []string{"where", "order", "label"}, nil},
		{"local builtin shadow", "fn edit(findMany: Int) { findMany(Record, |", nil, []string{"where", "order", "label"}},
		{"ordinary call", "fn edit() { print(|", nil, []string{"where", "order", "label"}},
		{"no call", "Record|", nil, []string{"where", "order", "label"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, original, _ := relationFixture(t, completionQueryModel+"fn edit() { Record| }")
			source, pos := markedPosition(t, completionQueryModel+test.source)
			server.docs.analyzeMu.Lock()
			defer server.docs.analyzeMu.Unlock()
			edited := server.docs.Update(original.URI, original.Version+1, source)
			defer server.docs.debounceTimer.Stop()
			if edited.analysisRevision != 0 || edited.File != original.File || edited.Result != original.Result {
				t.Fatal("expected an updated document awaiting analysis")
			}
			checkQueryCompletionLabels(t, server.getCRUDCompletions(edited, pos), test.want, test.absent)
			if test.name == "model" {
				checkQueryCompletionLabels(t, server.getCompletions(edited, pos), test.want, nil)
			}
		})
	}
}
