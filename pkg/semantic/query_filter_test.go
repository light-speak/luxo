package semantic

import "testing"

const guardedFindModel = `
model Parcel @noTime {
  key: String @id
  stage: Int
  notes: String?
  tags: [String]
  pageSize: String
}
`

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
