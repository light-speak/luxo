package semantic

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const guardedFindModel = `
model Parcel @noTime {
  key: String @id
  stage: Int
  notes: String?
  tags: [String]
  pageSize: String
}
`

func TestManagedTimestampFilterTypes(t *testing.T) {
	const decl = `model Item @soft { key: Int @id scope live = where(deletedAt: null) }
api liveRows(): [Item] @scope(live) { return Item.all() }
`
	expectNoErrors(t, analyze(t, decl+`fn active(): [Item] { return Item.where(deletedAt: null).all() }`))
	expectError(t, analyze(t, decl+`fn recent(): [Item] { return Item.where(createdAt: "today").all() }`), "expects 'DateTime'")
	expectError(t, analyze(t, decl+`fn wrong(): [Item] { return Item.where(deletedAt: "never").all() }`), "expects 'DateTime?'")
}

func TestQueryRejectsMisboundFilters(t *testing.T) {
	for _, tc := range []struct{ expression, message string }{
		{`Parcel.where(typo: 1).update(stage: 0)`, "no filter field 'typo'"},
		{`Parcel.where(stage: "3").deleteMany()`, "field 'stage' expects 'Int'"},
		{`Parcel.where(tags: ["a"]).deleteMany()`, "stored scalar"},
		{`Parcel.find(key: 1)`, "field 'key' expects 'String'"},
		{`find(Parcel, key: 1)`, "field 'key' expects 'String'"},
		{`Parcel.find(1)`, "field 'key' expects 'String'"},
		{`Parcel.find(1, 2)`, "positional key"},
		{`Parcel.findMany(order: key.asc, stage.desc)`, "order: stage.desc"},
		{`Parcel.findMany(order: key.asc, it.stage.asc)`, "order: stage.asc"},
		{`Parcel.find("p", key: "q")`, "duplicate argument 'key'"},
		{`Parcel.find(key: "p", key: "q")`, "duplicate argument 'key'"},
		{`findMany(Parcel, stage: 4, stage: 5)`, "duplicate argument 'stage'"},
		{`Parcel.findMany(typo: 1)`, "no filter field 'typo'"},
		{`Parcel.findMany(stage: key)`, "field 'stage' expects 'Int'"},
		{`Parcel.findFirst(where: true, limit: 1.5)`, "limit requires a non-null Int"},
		{`findMany(Parcel, offset: maybe)`, "offset requires a non-null Int"},
		{`Parcel.findMany(limit: pageSize, limit: 20)`, "duplicate argument 'limit'"},
		{`Parcel.findMany(limit: missing)`, "undefined: 'missing'"},
		{`Parcel.findMany(include: true)`, "no filter field 'include'"},
		{`find(123, stage: 1)`, "requires a positional model"},
		{`findMany(parcel, stage: 1)`, "requires a positional model"},
		{`findFirst()`, "requires a positional model"},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			result := analyze(t, guardedFindModel+`api probe(key: String, pageSize: Int, maybe: Int?, parcel: Parcel): Int { `+tc.expression+` return 0 }`)
			expectError(t, result, tc.message)
		})
	}
}

func TestQueryPreservesBoundFilters(t *testing.T) {
	for _, expression := range []string{
		`Parcel.where(notes: null, stage: pageSize).update(stage: 1)`,
		`Parcel.where(stage >= 0, stage < 8).deleteMany()`,
		`Parcel.find(stage)`,
		`Parcel.find(stage: pageSize, notes: optional)`,
		`Parcel.findMany(pageSize: stage, order: key.asc, limit: pageSize)`,
		`Parcel.findFirst(where: it.stage == pageSize, offset: pageSize)`,
		`find(Parcel, stage)`,
		`findMany(Parcel, where: it.stage >= 2, where: it.stage < 10)`,
		`findFirst(Parcel, order: key.desc, offset: 2)`,
		`val q = Parcel.where(stage: 1) q.findFirst(notes: optional)`,
		`Parcel.findFirst() Parcel.findMany()`,
	} {
		t.Run(expression, func(t *testing.T) {
			expectNoErrors(t, analyze(t, guardedFindModel+`api probe(stage: String, pageSize: Int, optional: String?): Int { `+expression+` return 0 }`))
		})
	}
	expectNoErrors(t, analyze(t, `fn find(id: Int): Int { return id } api read(): Int { return find(2) }`))
}

func TestOrderByCannotDiscardArgumentNames(t *testing.T) {
	for _, source := range []string{
		guardedFindModel + `fn change(): Int { return Parcel.orderBy(stage: key.asc).limit(1).update(stage: 3) }`,
		guardedFindModel + `fn purge(): Int { val q = Parcel.where(stage > 0) return q.orderBy(key.asc, key: stage.desc).limit(1).deleteMany() }`,
		`model Item @noTime { id: Int @id value: Int scope chosen = orderBy(value: id.asc).limit(1) }
api purge(): Int @scope(chosen) { return Item.deleteMany() }`,
	} {
		expectError(t, analyze(t, source), "orderBy expects positional fields")
	}
}

func TestSQLPredicateComparisonRejectsUnimplementedOperations(t *testing.T) {
	for _, sample := range []struct{ query, diagnostic string }{
		{`Report.where(years: input)`, "stored scalar"},
		{`Report.where(it.years == input)`, "stored scalar"},
		{`Report.where { row -> row.years != input }`, "stored scalar"},
		{`Report.where(it.years == null)`, "stored scalar"},
		{`Report.findMany(where: it.years == input)`, "stored scalar"},
		{`Report.where(it.bits < bytes)`, "requires orderable"},
		{`Report.where(it.data >= document)`, "requires orderable"},
		{`Report.where(it.bits == document)`, "cannot compare incompatible types"},
		{`Report.where(it.data == bytes)`, "cannot compare incompatible types"},
		{`Report.where(bits: [])`, "filter field 'bits' expects 'Bytes'"},
		{`Report.findMany(data: [])`, "filter field 'data' expects 'JSON'"},
		{`Report.where(id: [])`, "filter field 'id' expects 'Int'"},
		{`Report.where(it.bits == [])`, "cannot compare incompatible types"},
		{`Report.findMany(where: data != [])`, "cannot compare incompatible types"},
		{`Report.where { row -> row.id == [] }`, "does not support equality"},
	} {
		t.Run(sample.query, func(t *testing.T) {
			result := analyze(t, `model Report @noTime { id: Int @id bits: Bytes data: JSON years: [Int]? }
api probe(input: [Int], bytes: Bytes, document: JSON): Int { `+sample.query+` return 0 }`)
			expectError(t, result, sample.diagnostic)
		})
	}
}

func TestQueryFilterEnumBindings(t *testing.T) {
	const model = `enum Stage { READY DONE }
model Shipment @noTime { id: Int @id stage: Stage?`
	for _, sample := range []struct{ name, source string }{
		{"equality", model + ` }
fn selected(): Int { return Shipment.where(it.stage == Stage).count() }`},
		{"inequality", model + ` }
fn selected(): Int { return Shipment.where { row -> row.stage != Stage }.count() }`},
		{"return", model + ` }
fn invalid(): Stage { return Stage }`},
		{"type test", model + ` }
fn invalid(): Boolean { return Stage is Stage }`},
		{"alias", model + ` }
fn invalid(): Stage { val x = Stage
return x }`},
		{"membership", model + ` }
fn invalid(): Int { return Shipment.where(it.stage in [Stage]).count() }`},
		{"choice", model + ` }
fn invalid(flag: Boolean): Stage { return when (flag) { true -> Stage
else -> Stage.DONE } }`},
		{"named where", model + ` }
fn selected(): Int { return Shipment.where(stage: Stage).count() }`},
		{"named find", model + ` }
fn selected(): [Shipment] { return Shipment.findMany(stage: Stage) }`},
		{"function find", model + ` }
fn selected(): [Shipment] { return findMany(Shipment, where: it.stage == Stage) }`},
		{"scope", model + ` scope selected = where(stage: Stage) }
api listShipments @scope(selected)`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyze(t, sample.source)
			expectError(t, result, "enum 'Stage' requires a member; use Stage.VALUE")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one query binding diagnostic, got %v", result.Errors)
			}
		})
	}
	t.Run("values and lexical shadowing", func(t *testing.T) {
		expectNoErrors(t, analyze(t, model+` }
fn byMember(): Int { return Shipment.where(stage: Stage.READY).count() }
fn byNull(): Int { return Shipment.where(it.stage == null).count() }
fn byValue(input: Stage?): [Shipment] {
  val Stage = input
  return Shipment.where(it.stage == Stage).findMany(stage: Stage, order: stage.desc, order: id.asc)
}
`))
	})
}

func TestMemberFindPreservesCallerBindings(t *testing.T) {
	const model = `model Entry @noTime { id: Int @id find: String score: Int }
fn find(id: Int): Int { return id }
`
	result := analyze(t, model+`
fn maybe(id: Int?): String {
  if id != null { return Entry.find(id: id).find }
  return ""
}
fn remaining(score: Int = 1): [Entry] {
  return transaction {
    val query = Entry.where(id: find(1))
    query.findMany(where: score == score, limit: score)
  }
}
`)
	expectNoErrors(t, result)
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0].Message, "ambiguous: 'score' == 'score'") {
		t.Fatalf("unexpected filter warnings: %v", result.Warnings)
	}
}

func TestMemberFindPreservesScopedCacheDependencies(t *testing.T) {
	file := parseFileWithName(t, `
model Item @noTime { id: Int @id score: Int scope high = where(score > 0) }
api read(): Int @cache(policy: "preview") @scope(high) {
  val query = Item.where(id > 0)
  return query.findFirst()?.score ?: 0
}
api readOne(): Item? @cache(policy: "preview") { return Item.findFirst() }
`, "test.luxo")
	options := Options{CachePolicies: testCachePolicies(t, "1m")}
	files := []*ast.File{file}
	for range 2 {
		result := AnalyzeWithOptions(files, options)
		expectNoErrors(t, result)
		want := []CacheDependency{{Kind: CacheModelDependency, Name: "Item"}}
		for _, api := range result.Files[0].APIs {
			if got := result.ExecutionCacheDependencies[api]; !slices.Equal(got, want) {
				t.Fatalf("%s cache dependencies: got %v, want %v", api.Name, got, want)
			}
		}
		files = result.Files
	}
}

func TestMemberFindPreservesDiagnosticOrder(t *testing.T) {
	owner := parseFileWithName(t, `model Entry @noTime { id: Int @id secret: String @encrypt }`, "origin/owner/model.luxo")
	reader := parseFileWithName(t, `
extend Entry { id: Int }
api read(ids: [Int]): Int {
  ids.forEach { Entry.findMany(secret: it, secret: "x") }
  return 1
}
`, "origin/reader/api.luxo")
	files := []*ast.File{owner, reader}
	for range 2 {
		result := AnalyzeModules(files)
		want := []string{
			"database query inside collection lambda",
			"cross-module model 'Entry' can only use 'load', not 'findMany'",
			"duplicate argument 'secret'",
			"filter field 'secret' expects 'String', got 'Int'",
			"@encrypt field 'secret' cannot be used in find filter",
			"@encrypt field 'secret' cannot be used in find filter",
		}
		if len(result.Errors) != len(want) {
			t.Fatalf("unexpected diagnostics: %v", result.Errors)
		}
		for i, message := range want {
			if !strings.Contains(result.Errors[i].Message, message) {
				t.Errorf("diagnostic %d: got %q, want %q", i, result.Errors[i].Message, message)
			}
		}
		files = result.Files
	}
}
