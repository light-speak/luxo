package codegen

import "testing"

func TestGeneratedJSONNamespaceExistingCalls(t *testing.T) {
	runGeneratedFixture(t, `
use json
model Input @noTime {
 id: Int @id
 value: JSON @beforeSave { json.rawMessage(it) } @transform { json.rawMessage(it) }
}
fn validBytes(raw: Bytes): Boolean { return json.valid(raw) }
fn validJSON(raw: JSON): Boolean { return json.valid(raw) }
fn validNull(): Boolean { return json.valid(null) }
fn storeRaw(raw: Bytes): JSON { return json.rawMessage(raw) }
`, `package generated
import (
 "encoding/json"
 "testing"
)
func TestJSONNamespace(t *testing.T) {
 ctx := t.Context()
 app := &App{}
 if got, err := app.validBytes(ctx, []byte("{}")); err != nil || !got { t.Fatal(got, err) }
 if got, err := app.validJSON(ctx, json.RawMessage("{")); err != nil || got { t.Fatal(got, err) }
 if got, err := app.validNull(ctx); err != nil || got { t.Fatal(got, err) }
 raw := []byte(" [1] ")
 if got := prepareSave5InputValue(raw); string(got) != string(raw) { t.Fatal(got) }
 if got, err := app.storeRaw(ctx, raw); err != nil || string(got) != string(raw) { t.Fatal(got, err) }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Input": {"id": 1, "value": 2}}})
}
