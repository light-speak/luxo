package codegen

import (
	_ "embed"
	"testing"
)

func TestGeneratedWriteValidation(t *testing.T) {
	runGeneratedFixture(t, `
model Guard @noTime @crud {
  id: Int @id @auto @serial
  name: String @notBlank
  score: Int @range(0, 10) @beforeSave { it + 1 }
  note: String? @pattern("^[a-z]+$")
  rate: Float? @range(-1, 1)
}
model Goal @noTime {
  id: Int @id
  points: Int = 100 @range(1, 5)
}
fn clean(value: String): String {
  if value == "error" { throw error.NotFound }
  if value == "drop" { return "" }
  return value + "x"
}
model Permit @noTime {
  id: Int @id
  code: String? @beforeSave { clean(it) } @minLength(2) @maxLength(3) @encrypt
  pin: String @maxLength(5) @notBlank @hash @hidden
}
model Badge @noTime {
  id: Int @id
  label: String = " " @notBlank @internal
}
fn permit(id: Int, code: String?, pin: String): Permit {
  return Permit.create(id: id, code: code, pin: pin)
}
fn writeNote(id: Int, note: String?): Int {
  return Guard.where(id: id).update(note: note)
}
fn writeScore(id: Int, score: Int): Int {
  return Guard.where(id: id).update(score: score)
}
fn newGuard(name: String, score: Int): Guard {
  return Guard.create(name: name, score: score)
}
fn setGuardName(id: Int, name: String): Int {
  return Guard.where(id: id).update(name: name)
}
fn saveGuard(record: Guard): Guard { return record.save() }
fn addGuards(records: [Guard]): [Guard] { return Guard.createMany(records) }
`, writeValidationChecks, StableIDs{ModelFields: map[string]map[string]int{
		"Guard":  {"id": 1, "name": 2, "score": 3, "note": 4, "rate": 5},
		"Goal":   {"id": 1, "points": 2},
		"Permit": {"id": 1, "code": 2, "pin": 3},
		"Badge":  {"id": 1, "label": 2},
	}})
}

//go:embed testdata/write_validation/contract_test.go
var writeValidationChecks string
