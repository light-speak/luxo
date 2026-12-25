package semantic

import "testing"

const inferredScopes = `
model Parcel @noTime {
  id: Int @id
  live: Boolean
  scope visible = where(live: true)
  scope limited = where(live: true).limit(2)
  scope later = offset(1)
}
model Other @noTime { id: Int @id scope visible = where(id > 0) }
`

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
	} {
		expectNoErrors(t, analyze(t, inferredScopes+decl))
	}
	for _, tc := range []struct{ decl, err string }{
		{"api listParcels(): [Parcel] @scope(limited)", "cannot combine"},
		{"api listParcels(): [Parcel] @scope(later)", "cannot combine"},
		{"api listTop2Parcels(): [Parcel] @scope(limited)", "cannot combine"},
		{"api getParcel(): Parcel @scope(limited)", "cannot combine"},
		{"api countParcels(): Int @scope(later)", "cannot combine"},
		{"api existsParcel(): Boolean @scope(later)", "cannot combine"},
		{"api deleteParcels(): Int @scope(limited, limited)", "cannot combine"},
		{"api deleteParcels(): Int @scope(later, later)", "cannot combine"},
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
