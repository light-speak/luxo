package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const inferredScopes = `
model Parcel @noTime {
  id: Int @id
  live: Boolean
  scope visible = where(live: true)
  scope limited = where(live: true).limit(2)
  scope later = offset(1)
  scope ordered = orderBy(id.asc)
  scope empty = where()
  scope single = limit(1)
}
model Other @noTime { id: Int @id scope visible = where(id > 0) }
`

func TestInferredDeleteRequiresUsableScopeBounds(t *testing.T) {
	const models = `
model Item @noTime {
  id: Int @id
  scope always = where(true)
  scope negated = where { row -> !false }
  scope unfiltered = where(true || it.id > 2)
  scope trueOnRight = where(it.id > 2 || true)
  scope conjunction = where(true && !false)
  scope empty = limit(0)
  scope emptyExpression = limit(1-1)
  scope alternate = where(true, id > 2)
  scope never = where(false)
  scope runtimePredicate = where(true && it.id > 2)
  scope neverAtRight = where(it.id > 2 && false)
  scope only = limit(1)
}
model Keyless @noTime {
  value: Int
  scope first = limit(1)
  scope zero = offset(0)
  scope later = offset(1)
  scope before = offset(-1)
}
`
	for _, sample := range []struct{ declaration, diagnostic string }{
		{"deleteItem @scope(always)", "unbounded inferred delete"},
		{"deleteItem @scope(negated)", "unbounded inferred delete"},
		{"deleteItem @scope(unfiltered)", "unbounded inferred delete"},
		{"deleteItem @scope(trueOnRight)", "unbounded inferred delete"},
		{"deleteItem @scope(conjunction)", "unbounded inferred delete"},
		{"deleteItem @scope(empty)", "positive limit"},
		{"deleteItem @scope(emptyExpression)", "positive limit"},
		{"deleteKeyless @scope(first)", "requires a primary key"},
		{"deleteKeylessByValue @scope(later)", "requires a primary key"},
		{"deleteKeylessByValue @scope(before)", "requires a non-negative offset"},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			expectError(t, analyze(t, models+"api "+sample.declaration), sample.diagnostic)
		})
	}
	for _, declaration := range []string{
		"deleteItemById @scope(always)",
		"deleteItem @scope(alternate)",
		"deleteItem @scope(never)",
		"deleteItem @scope(runtimePredicate)",
		"deleteItem @scope(neverAtRight)",
		"deleteItem @scope(always, only)",
		"deleteItems(): Int @scope(always) { return Item.deleteMany() }",
		"deleteKeylessByValue @scope(zero)",
		"deleteKeylessByValue",
	} {
		t.Run(declaration, func(t *testing.T) {
			expectNoErrors(t, analyze(t, models+"api "+declaration))
		})
	}
	expectError(t, analyze(t, `
model Item @noTime { id: Int @id scope invalid = limit() }
api deleteItemById @scope(invalid)
`), "limit expects exactly one positional argument")
}

func TestInferredDeleteChecksAnalyzedTypeTests(t *testing.T) {
	apis := parseFileWithName(t, `
api deleteRecords @scope(always)
api deleteSome(): Int @scope(never) { return Record.deleteMany() }
`, "origin/shop/apis.luxo")
	model := parseFileWithName(t, `
model Record @noTime {
  id: Int @id
  scope always = where(1 is Int)
  scope never = where { it -> "tag" is Boolean }
}
`, "origin/shop/models.luxo")
	result := AnalyzeModules([]*ast.File{apis, model})
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "unbounded inferred delete 'deleteRecords'") {
		t.Fatalf("expected one error for the tautological type test, got %v", result.Errors)
	}
	for _, sample := range []struct{ predicate, declaration string }{
		{`where(1 is String)`, "api deleteRecords @scope(chosen)"},
		{`where(allowed())`, "api deleteRecords @scope(chosen)"},
		{`where { it -> it.id > 0 }`, "api deleteRecords @scope(chosen)"},
		{`where { it -> "tag" is String }`, "api deleteRecordById @scope(chosen)"},
		{`where(1 is Int)`, "api deleteRecords(): Int @scope(chosen) { return Record.deleteMany() }"},
	} {
		t.Run(sample.predicate, func(t *testing.T) {
			const prefix = "fn allowed(): Boolean { return true }\nmodel Record @noTime { id: Int @id scope chosen = "
			expectNoErrors(t, analyze(t, prefix+sample.predicate+" }\n"+sample.declaration))
		})
	}
}

func TestInferredDeleteRecognizesEmptyMembership(t *testing.T) {
	const prefix = "model Record @noTime { id: Int @id nickname: String? scope chosen = "
	const suffix = " }\napi deleteRecords @scope(chosen)"
	for _, predicate := range []string{
		"where(!(id in []))", "where { row -> !(row.id in []) }",
		"where(id > 0 || !(id in []))", "where(!(nickname in []))",
	} {
		t.Run(predicate, func(t *testing.T) {
			expectError(t, analyze(t, prefix+predicate+suffix), "unbounded inferred delete")
		})
	}
	for _, predicate := range []string{"where(id in [])", "where(!(id in [1]))", "where(!(id in []) && id > 0)"} {
		t.Run(predicate, func(t *testing.T) {
			expectNoErrors(t, analyze(t, prefix+predicate+suffix))
		})
	}
}

func TestInferredDeleteRejectsGlobalBooleanTautologies(t *testing.T) {
	const globals = `
val directly = true
val disabled = false
val enabled = !disabled
val selected = enabled && directly
val equal = disabled == false
`
	const model = "model Record @noTime { id: Int @id scope chosen = where("
	for _, predicate := range []string{"directly", "selected", "equal", "!disabled", "it.id > 0 || selected"} {
		t.Run(predicate, func(t *testing.T) {
			source := model + predicate + ") }\napi deleteRecords @scope(chosen)"
			result := AnalyzeModules([]*ast.File{
				parseFileWithName(t, globals, "origin/common/flags.luxo"),
				parseFileWithName(t, source, "origin/shop/records.luxo"),
			})
			expectError(t, result, "unbounded inferred delete")
		})
	}
}

func TestInferredDeleteRejectsGlobalScalarTautologies(t *testing.T) {
	const source = `
val sampleId = 1
val sampleLabel = "beta"
val sameId = sampleId == 1
val sameLabel = sampleLabel == "beta"
val laterLabel = sampleLabel > "alpha"
val arithmetic = 1 + 1 == 2
val arithmeticFalse = 1 + 1 != 2
val differentId = sampleId < 0
val beforeMinimum = sampleId <= -1
val differentLabel = sampleLabel != "beta"
model Record @noTime { id: Int @id title: String scope chosen = where(`
	const suffix = ") }\napi deleteRecords @scope(chosen)"
	for _, predicate := range []string{"sameId", "sameLabel", "laterLabel", "arithmetic", "!arithmeticFalse", "arithmetic || id > 0"} {
		t.Run(predicate, func(t *testing.T) {
			expectError(t, analyze(t, source+predicate+suffix), "unbounded inferred delete")
		})
	}
	for _, predicate := range []string{"differentId", "beforeMinimum", "differentLabel", "false", "arithmetic && id > 0", `title < "ä"`} {
		t.Run(predicate, func(t *testing.T) {
			expectNoErrors(t, analyze(t, source+predicate+suffix))
		})
	}
	expectError(t, analyze(t, source+"1 == 1"+suffix), "stored column on the left")
}

func TestInferredDeleteRetainsRuntimeFiltersAndWindows(t *testing.T) {
	const source = `
val enabled = true
val inherited = true
val aliasOfColumnName = inherited
fn requested(): Boolean { return Record.exists() }
type Parent { inherited: Boolean }
model Record : Parent @noTime {
  id: Int @id
  scope enabled = where(it.id > 0)
  scope sameName = where(inherited)
  scope unbounded = where(aliasOfColumnName)
  scope dynamic = where(requested())
  scope excludesAll = where(!enabled)
  scope one = limit(1)
}
`
	for _, declaration := range []string{
		"api deleteRecords @scope(enabled)",
		"api deleteRecords @scope(sameName)",
		"api deleteRecords @scope(dynamic)",
		"api deleteRecords @scope(excludesAll)",
		"api deleteRecords @scope(unbounded, one)",
		"api deleteRecordById @scope(unbounded)",
		"api listRecords @scope(unbounded)",
		"api deleteRecords(): Int @scope(unbounded) { return Record.deleteMany() }",
	} {
		t.Run(declaration, func(t *testing.T) {
			expectNoErrors(t, analyze(t, source+declaration))
		})
	}
	expectError(t, analyze(t, source+"api deleteRecords @scope(unbounded)"), "unbounded inferred delete")
}

func TestInferredDeleteDistinguishesStaticAndNullableTypeTests(t *testing.T) {
	const prefix = `
type Root { id: Int @id }
model Parent : Root @noTime { live: Boolean }
model Child : Parent @noTime { title: String }
fn child(): Child { return Child { id: 1, live: true, title: "A" } }
fn optionalChild(): Child? { return null }
fn number(): Int? { return null }
model Record @noTime { id: Int @id scope chosen = `
	const suffix = " }\napi deleteRecords @scope(chosen)"
	for _, predicate := range []string{
		`where(!(1 is String))`,
		`where { it -> !("tag" is Boolean) }`,
		`where(it.id > 2 || !(1 is String))`,
		`where(!(null is Int))`,
		`where(!([1] is Int))`,
		`where(!([] is Int))`,
		`where(!(number() is String))`,
		`where(child() is Root)`,
		`where(!(child() is Record))`,
	} {
		t.Run(predicate, func(t *testing.T) {
			expectError(t, analyze(t, prefix+predicate+suffix), "unbounded inferred delete")
		})
	}
	for _, predicate := range []string{
		`where(!(child() is Parent))`,
		`where(optionalChild() is Parent)`,
		`where(!(optionalChild() is Root))`,
		`where(!(number() is Int))`,
		`where(!(1 is String) && it.id > 0)`,
		`where(!(1 is String)).limit(1)`,
	} {
		t.Run(predicate, func(t *testing.T) {
			expectNoErrors(t, analyze(t, prefix+predicate+suffix))
		})
	}
}

func TestInferredDeleteKeepsStoredColumnPredicateRequirement(t *testing.T) {
	for _, predicate := range []string{`where(1 == 1)`, `where("tag" == "tag")`, `where { it -> 1 == 1 }`} {
		t.Run(predicate, func(t *testing.T) {
			const prefix = "model Record @noTime { id: Int @id scope chosen = "
			expectError(t, analyze(t, prefix+predicate+" }\napi deleteRecords @scope(chosen)"), "stored column on the left")
		})
	}
}

func TestInferredScopesRejectAmbiguousNames(t *testing.T) {
	for _, declaration := range []string{
		"api countRecords @scope(chosen, chosen)",
		"api countRecords @scope(chosen) @scope(chosen)",
		"api countRecords @scope(other, chosen, chosen)",
	} {
		result := analyze(t, "model Record @noTime { id: Int @id scope chosen = where(id > 0) scope other = where(id < 3) }\n"+declaration)
		if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "already applies scope 'chosen'") {
			t.Fatalf("expected one duplicate application error, got %v", result.Errors)
		}
	}
	result := analyze(t, `
model Record @noTime { id: Int @id scope chosen = limit(1) scope chosen = limit(3) }
api deleteRecords @scope(chosen)
`)
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "duplicate scope 'chosen'") {
		t.Fatalf("expected one duplicate declaration error, got %v", result.Errors)
	}
	expectNoErrors(t, analyze(t, `
model Record @noTime { id: Int @id scope chosen = where(id > 0) scope second = where(id < 3) }
model Other @noTime { id: Int @id scope chosen = where(id < 2) }
api countRecords @scope(chosen) @scope(second)
api existsRecord @scope(chosen)
api countOthers @scope(chosen)
api explicitCount(): Int @scope(chosen, chosen) { return Record.count() }
`))
}

func TestInferredScopeBinding(t *testing.T) {
	expectError(t, analyze(t, inferredScopes+`api listParcels(): [Parcel] @scope("visible")`), "@scope expects positional scope names")
	for _, decl := range []string{
		"api listParcels(): [Parcel] @scope(visible)",
		"api getParcelById(id: Int): Parcel @scope(visible)",
		"api countParcels(): Int @scope(visible)",
		"api existsParcelById(id: Int): Boolean @scope(visible)",
		"api deleteParcelById(id: Int): Int @scope(visible)",
		"api listParcels @scope(visible)",
		"api getParcel(): Parcel @scope(later)",
		"api listTop2Parcels(): [Parcel] @scope(later)",
		"api deleteParcels(): Int @scope(limited, later)",
		"api deleteParcels @scope(visible)",
		"api deleteParcel @scope(single)",
		"api deleteParcelById",
		"api deleteParcelById(id: Int): Int",
		"api deleteParcelsByLiveTrue",
		"api deleteParcels(): Int { return Parcel.where().deleteMany() }",
	} {
		expectNoErrors(t, analyze(t, inferredScopes+decl))
	}
	for _, tc := range []struct{ decl, err string }{
		{"api deleteParcel", "unbounded inferred delete"},
		{"api deleteParcels(): Int", "unbounded inferred delete"},
		{"api deleteParcel @scope(empty)", "unbounded inferred delete"},
		{"api deleteParcels @scope(ordered, later)", "unbounded inferred delete"},
		{"api deleteParcelById(id: Int): Boolean", "incompatible return type"},
		{"api countParcels(): [Int]", "incompatible return type"},
		{"api getParcelById(id: Int): Parcel?", "incompatible return type"},
		{"api existsParcel(): Boolean?", "incompatible return type"},
		{"api listParcels(): Parcel", "incompatible return type"},
		{"api listParcels(): Page<Parcel>", "incompatible return type"},
		{"api listParcels(): Cursor<Parcel>", "incompatible return type"},
		{"api listTop5Parcels(): [Parcel] @paginate", "cannot combine @paginate"},
		{"api listParcels(): [Parcel] @scope(limited)", "cannot combine"},
		{"api listParcels(): [Parcel] @scope(later)", "cannot combine"},
		{"api listTop2Parcels(): [Parcel] @scope(limited)", "cannot combine"},
		{"api getParcel(): Parcel @scope(limited)", "cannot combine"},
		{"api countParcels(): Int @scope(later)", "cannot combine"},
		{"api existsParcel(): Boolean @scope(later)", "cannot combine"},
		{"api deleteParcels(): Int @scope(limited, limited)", "already applies scope 'limited'"},
		{"api deleteParcels(): Int @scope(later, later)", "already applies scope 'later'"},
		{"api listParcels(): [Other] @scope(visible)", "targets 'Parcel'"},
		{"api listParcels(): Parcel @scope(visible)", "targets 'Parcel'"},
		{"api countParcels(): [Int] @scope(visible)", "targets 'Parcel'"},
		{"api existsParcel(): Int @scope(visible)", "targets 'Parcel'"},
		{"api deleteParcels(): Boolean @scope(visible)", "targets 'Parcel'"},
		{"api getParcel(): Parcel? @scope(visible)", "targets 'Parcel'"},
		{"api countParcels(): Int @scope(missing)", "not found on model 'Parcel'"},
		{"api stray(): Parcel @scope(visible)", "no inferred query"},
	} {
		t.Run(tc.decl, func(t *testing.T) { expectError(t, analyze(t, inferredScopes+tc.decl), tc.err) })
	}
}
