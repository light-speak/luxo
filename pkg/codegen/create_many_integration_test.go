package codegen

import (
	_ "embed"
	"strconv"
	"strings"
	"testing"
)

// Exercise the generated handlers against the schema produced by the same compiler.
// A statement trigger distinguishes one multi-row INSERT from a loop of inserts.
func TestGeneratedCreateManyPostgres(t *testing.T) {
	var columns strings.Builder
	ids := map[string]int{"id": 1, "stage": 2, "duration": 3, "attempts": 4}
	for i := range 65 {
		name := "value" + strconv.Itoa(i)
		ids[name] = 69 - i
		columns.WriteString(name + ": Int = 9\n")
	}
	source := strings.Replace(createManyIntegrationSource, "// wide defaults", columns.String(), 1)
	input := analyzePermissionFixture(t, source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	state, err := ComputeState(input, CollectEnumsFromResult(input), pgDialect())
	if err != nil {
		t.Fatal(err)
	}
	changes := mustMigrationDiff(t, &SchemaState{Models: map[string]*ModelState{}}, state, nil)
	sql, _, err := GenerateMigrationSQL(changes, state, pgDialect())
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedFixture(t, source, createManyIntegrationChecks+"\nconst schemaSQL = "+strconv.Quote(sql), StableIDs{
		ModelFields: map[string]map[string]int{
			"Tag":        {"id": 1, "name": 4, "weight": 3, "note": 2, "approved": 5},
			"Credential": {"id": 1, "secret": 2},
			"Ticket":     {"id": 1, "title": 2, "rank": 3},
			"Wide":       ids,
		},
	})
}

const createManyIntegrationSource = `
model Tag @noTime {
  id: Int @id @auto @serial
  name: String @unique
  weight: Int = 9 @beforeSave { it + 1 }
  note: String? = "ok"
  approved: Boolean = false @internal
}
model Credential @noTime {
  id: Int @id
  secret: String @hash @hidden
}
model Ticket @noTime {
  id: Int @id @auto @serial
  title: String
  rank: Int = 7
}
enum Stage { NEW READY }
model Wide @noTime {
  id: Int @id @auto @serial
  // wide defaults
  stage: Stage = READY
  duration: Duration? = 1h
  attempts: Int? = 12
}
fn insertWide(records: [Wide]): [Wide] { return Wide.createMany(records) }
fn insertTickets(records: [Ticket]): [Ticket] { return Ticket.createMany(records) }
fn saveTicket(record: Ticket): Ticket { return record.save() }
fn copyTickets(): [Ticket] {
  val records = Ticket.where(id > 0).select().all()
  return Ticket.createMany(records)
}
fn editTicket(): [Ticket] {
  val record = Ticket { title: "edited" }
  record.rank = 0
  return Ticket.createMany([record])
}
fn insertTags(records: [Tag]): [Tag] { return Tag.createMany(records) }
fn insertLiterals(): [Tag] {
  val edited = Tag { name: "assigned" }
  edited.weight = 0
  edited.note = null
  return Tag.createMany([Tag { name: "literal" }, edited, Tag { name: "explicit", weight: 0, note: null }])
}
fn insertSecrets(records: [Credential]): [Credential] { return createMany(Credential, records) }
api batchTags(records: [Tag]): [Tag] { return Tag.createMany(records) }
`

//go:embed testdata/create_many/contract_test.go
var createManyIntegrationChecks string
