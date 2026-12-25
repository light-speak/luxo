package semantic

import (
	"strings"
	"testing"
)

func TestProjectionRetiresOrdinarySelect(t *testing.T) {
	for _, query := range []string{
		"Item.select().first()", "Item.where(id > 0).select().first()",
		"Item.select(name).first()", "Item.where(id > 0).select(name).first()",
		"Item.orderBy(id.asc).select().first()", "query.select().first()",
	} {
		t.Run(query, func(t *testing.T) {
			result := analyze(t, queryWindowModel+" api probe(): Item? { val query = Item.where(id > 0) return "+query+" }")
			expectError(t, result, "automatically")
			if len(result.Errors) == 0 || !strings.Contains(result.Errors[0].Message, "remove") {
				t.Fatalf("expected the migration diagnostic first, got %v", result.Errors)
			}
		})
	}
	expectNoErrors(t, analyze(t, queryWindowModel+`
type Summary { total: Int }
fn select(value: Int): Int { return value }
api probe(): [Summary] {
  val query = Item.where(id > select(0))
  return query.groupBy { it.name }.select { Summary { total: it.count() } }
}`))
}

func TestProjectionPreservesSelectFields(t *testing.T) {
	const source = `model Item @noTime { id: Int @id select: String }
type Options { select: Int }
fn select(value: Int): Int { return value }
api label(row: Item): String { return row.select }
api option(input: Options): Int { return select(input.select) }`
	expectNoErrors(t, analyze(t, source))

	result := analyze(t, source+`
api mistaken(row: Item): String { return row.select() }
api unrelated(row: Item): Int { return row.missing() }`)
	expectError(t, result, "member 'select' is not callable")
	for _, issue := range result.Errors {
		if issue.Code() == RemovedSelectCode {
			t.Fatalf("non-query field produced a migration diagnostic: %+v", issue)
		}
	}
}

func TestProjectionNativeModelBoundary(t *testing.T) {
	for _, test := range []struct {
		body     string
		warnings int
	}{
		{"val item = Item.find(id: 1) return inspect(item)?", 1},
		{"return inspect(Item.find(id: 1))?", 1},
		{"return inspectRows(Item.all())?", 1},
		{`return inspectRows([Item { id: 1, name: "A", pageSize: "1" }])?`, 0},
		{`val item = Item { id: 1, name: "A", pageSize: "1" } val rows = [item] val copy = rows return inspectRows(copy)?`, 0},
		{`val rows: [Item] = [] return inspectRows(rows)?`, 0},
		{`return inspectRows([Item { id: 1, name: "A", pageSize: "1" }, Item.find(id: 2)])?`, 1},
		{`var rows: [Item] = [] rows = Item.all() val copy = rows return inspectRows(copy)?`, 1},
		{"return inspectName(Item.find(id: 1).name)?", 0},
		{"return local(Item.find(id: 1))", 0},
		{`val item = Item { id: 1, name: "A", pageSize: "1" } return inspect(item)?`, 0},
		{`val item = Item { id: 1, name: "A", pageSize: "1" } val copy = item return inspect(copy)?`, 0},
		{`var item = Item { id: 1, name: "A", pageSize: "1" } item = Item.find(id: 1) return inspect(item)?`, 1},
		{`val item = Item.find(id: 1) val alias = item return inspect(alias)?`, 1},
		{"return inspect(Item { id: 1, name: \"A\", pageSize: \"1\" })?", 0},
	} {
		t.Run(test.body, func(t *testing.T) {
			result := analyze(t, queryWindowModel+`
fn inspect(item: Item): Result<Int> @native
fn inspectRows(rows: [Item]): Result<Int> @native
fn inspectName(name: String): Result<Int> @native
fn local(item: Item): Int { return item.id }
api probe(): Int { `+test.body+` }`)
			expectNoErrors(t, result)
			count := 0
			for _, w := range result.Warnings {
				if strings.Contains(w.Message, "@native") && strings.Contains(w.Message, "Item") {
					count++
				}
			}
			if count != test.warnings {
				t.Fatalf("expected %d native warnings, got %v", test.warnings, result.Warnings)
			}
		})
	}
}

func TestWarningMetadataPreservesDiagnosticRange(t *testing.T) {
	result := analyze(t, `api check(): Int {val second = 1 return 0}`)
	expectNoErrors(t, result)
	if len(result.Warnings) != 1 || result.Warnings[0].Kind != WarningUnusedVariable || result.Warnings[0].NameLen != 6 {
		t.Fatalf("unused name lost its span: %+v", result.Warnings)
	}
	if got := warningNameLength(1<<32 + 7); got != 0 {
		t.Fatalf("oversized spans must defer to the source token: %d", got)
	}
}
