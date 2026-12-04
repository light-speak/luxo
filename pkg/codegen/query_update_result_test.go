package codegen

import "testing"

func TestGeneratedQueryBuilderUpdateReturnsAffectedRows(t *testing.T) {
	input := analyzePermissionFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn direct(id: Int, value: Int): Int {
 return Entry.where(id: id).update(value: value)
}
fn alias(id: Int, value: Int): Int {
 val query = Entry.where(id: id)
 val affected: Int = query.update(value: value)
 return affected + 3
}`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}}
	output, err := Generate(input, "generated", GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	runGeneratedProtocolPackage(t, string(output.Files["handler.gen.go"]), `package generated

import (
 "context"
 "testing"

 "github.com/light-speak/luxo/pkg/lux"
)

type App struct { Entry *entryClient }
type entryClient struct { id int64; setter any }
var EntryWhere = struct{ Id lux.IntField }{lux.NewIntField("id")}
func (c *entryClient) Where(conditions ...lux.Condition) *entryClient {
 _, arguments := conditions[0].ToSQL(1)
 c.id = arguments[0].(int64)
 return c
}
func (c *entryClient) updatePrepared(_ context.Context, setters ...lux.SetField) (int64, error) {
 c.setter = setters[0].Val
 return 2, nil
}
func TestAffectedRows(t *testing.T) {
 client := &entryClient{}
 app := &App{Entry: client}
 if rows, err := app.direct(t.Context(), 10, 42); err != nil || rows != 2 || client.id != 10 || client.setter != int64(42) {
  t.Fatal(rows, err, client)
 }
 if rows, err := app.alias(t.Context(), 11, 42); err != nil || rows != 5 || client.id != 11 || client.setter != int64(42) {
  t.Fatal(rows, err, client)
 }
}
`)
}
