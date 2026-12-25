package generated

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/crypto"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestBatchInsert(t *testing.T) {
	ctx := t.Context()
	db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	const countSQL = "CREATE TABLE observed_statements(n bigint);" +
		"CREATE FUNCTION record_insert() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN INSERT INTO observed_statements VALUES (1); RETURN NULL; END $$;" +
		"CREATE TRIGGER count_insert AFTER INSERT ON tags FOR EACH STATEMENT EXECUTE FUNCTION record_insert()"
	if _, err := pg.Exec(ctx, db, schemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(ctx, db, countSQL); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandlers(router, app); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	checkCounts := func(rows, statements int64) {
		t.Helper()
		for table, count := range map[string]int64{"tags": rows, "observed_statements": statements} {
			got, err := db.QueryScalar[int64](ctx, "SELECT count(*) FROM "+table)
			if err != nil || got != count {
				t.Fatalf("%s: got %d, want %d, err %v", table, got, count, err)
			}
		}
	}
	checkBatchWire(t, router, checkCounts)
	checkBulkValues(t, app, checkCounts)
	checkBatchRollback(t, app, checkCounts)
	checkBatchHash(t, app)
	checkBatchDefaults(t, app, router)
	checkBatchWithSave(t, app)
	checkBatchWide(t, app, router)
}

func checkBatchWide(t *testing.T, app *App, router *api.Router) {
	t.Helper()
	const raw = `{"value0":0,"value7":0,"value8":0,"value64":0,"attempts":null}`
	message, err := router.Schema.JSONToBinary("Wide", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var first, second Wide
	if err := first.ReadJSONInput([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	dec := codec.NewDecoder(message)
	second.ReadLuxoInput(dec)
	if err := dec.Finish(); err != nil {
		t.Fatal(err)
	}
	rows, err := app.insertWide(t.Context(), []*Wide{&first, &second})
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if row.Value0 != 0 || row.Value7 != 0 || row.Value8 != 0 || row.Value64 != 0 ||
			row.Value1 != 9 || row.Value63 != 9 || row.Stage != StageREADY ||
			row.Duration == nil || *row.Duration != time.Hour || row.Attempts != nil {
			t.Fatalf("wide defaults: %+v", row)
		}
	}
}

func checkBatchDefaults(t *testing.T, app *App, router *api.Router) {
	t.Helper()
	check := func(source string, items []Tag, count int) {
		t.Helper()
		if len(items) != count {
			t.Fatalf("%s got %d items, want %d", source, len(items), count)
		}
		if items[0].Weight != 10 || items[0].Note == nil || *items[0].Note != "ok" {
			t.Errorf("%s lost defaults: %+v", source, items)
		}
		for _, item := range items[1:] {
			if item.Weight != 1 || item.Note != nil {
				t.Errorf("%s overwrote explicit zero or null: %+v", source, item)
			}
		}
	}
	for _, binary := range []bool{false, true} {
		prefix := fmt.Sprintf("defaults-%t", binary)
		check(prefix, batchRequest(t, router, binary,
			`{"name":"`+prefix+`-omitted"}`,
			`{"name":"`+prefix+`-explicit","weight":0,"note":null}`), 2)
	}
	rows, err := app.insertLiterals(t.Context())
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	check("literals", []Tag{*rows[0], *rows[1], *rows[2]}, 3)
	var credential Credential
	if err := credential.ReadJSONInput([]byte(`{"id":88}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.insertSecrets(t.Context(), []*Credential{&credential}); err == nil {
		t.Error("omitted required hidden field was hashed as an empty secret")
	}
}

func checkBatchWithSave(t *testing.T, app *App) {
	ctx := t.Context()
	var record Ticket
	if err := record.ReadJSONInput([]byte(`{"title":"first"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.insertTickets(ctx, []*Ticket{&record}); err != nil || record.Rank != 0 {
		t.Fatal("create must not edit the source model", record, err)
	}
	if rows, err := app.editTicket(ctx); err != nil || len(rows) != 1 || rows[0].Rank != 0 {
		t.Fatal("explicit zero assignment", rows, err)
	}
	var patch Ticket
	if err := patch.ReadJSONPatch([]byte(`{"id":1,"title":"changed"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.saveTicket(ctx, &patch); err != nil {
		t.Fatal(err)
	}
	rows, err := app.copyTickets(ctx, []*selection.Field{{Name: "id"}})
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if !(row.Title == "changed" && row.Rank == 7 || row.Title == "edited" && row.Rank == 0) {
			t.Errorf("partial save or selected row changed the wrong field: %+v", row)
		}
	}
}

func checkBatchWire(t *testing.T, router *api.Router, checkCounts func(int64, int64)) {
	for _, binary := range []bool{false, true} {
		if items := batchRequest(t, router, binary); len(items) != 0 {
			t.Fatal(items)
		}
	}
	checkCounts(0, 0)
	for index, binary := range []bool{false, true} {
		prefix := fmt.Sprintf("batch-%d-", index)
		items := batchRequest(t, router, binary,
			"{\"id\":9901,\"name\":\""+prefix+"a\",\"weight\":0,\"note\":null}",
			"{\"id\":9902,\"name\":\""+prefix+"b\",\"weight\":2,\"note\":\"kept\"}")
		if len(items) != 2 || items[0].Name != prefix+"a" || items[1].Name != prefix+"b" ||
			items[0].Weight != 1 || items[1].Weight != 3 || items[0].Note != nil || items[1].Note == nil || *items[1].Note != "kept" ||
			items[0].Id <= 0 || items[0].Id == 9901 || items[1].Id == 9902 || items[0].Id == items[1].Id {
			t.Fatalf("wrong stored values, binary=%t: %+v", binary, items)
		}
		checkCounts(int64(index+1)*2, int64(index+1))
	}
}

func checkBulkValues(t *testing.T, app *App, checkCounts func(int64, int64)) {
	ctx := t.Context()
	input := make([]*Tag, 100)
	for i := range input {
		input[i] = &Tag{Id: 9999, Name: fmt.Sprint(i), Weight: int64(i), Approved: true}
	}
	got, err := app.insertTags(ctx, input)
	if err != nil || len(got) != len(input) {
		t.Fatal(len(got), err)
	}
	for i, row := range got {
		if row.Approved || row.Id == 9999 || row.Weight != int64(i+1) || input[i].Weight != int64(i) || !input[i].Approved {
			t.Fatalf("internal, automatic or prepared value mismatch at %d: %+v / %+v", i, input[i], row)
		}
	}
	checkCounts(104, 3)
	for _, bad := range []*Tag{nil, {Name: "0"}, {Name: "overflow", Weight: math.MaxInt64}} {
		if _, err := app.insertTags(ctx, []*Tag{{Name: "must-rollback"}, bad}); err == nil {
			t.Fatalf("accepted invalid batch: %+v", bad)
		}
		checkCounts(104, 3)
	}
}

func checkBatchRollback(t *testing.T, app *App, checkCounts func(int64, int64)) {
	ctx := t.Context()
	rollback := errors.New("rollback")
	err := app.Tx(ctx, func(tx *App) error {
		if _, err := tx.insertTags(ctx, []*Tag{{Name: "rollback-a"}, {Name: "rollback-b"}}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	checkCounts(104, 3)
}

func checkBatchHash(t *testing.T, app *App) {
	ctx := t.Context()
	secrets := []*Credential{{Id: 1, Secret: "first"}, {Id: 2, Secret: "second"}}
	saved, err := app.insertSecrets(ctx, secrets)
	if err != nil || len(saved) != 2 {
		t.Fatal(len(saved), err)
	}
	for i, plain := range []string{"first", "second"} {
		if secrets[i].Secret != plain || !crypto.VerifyPassword(plain, saved[i].Secret) {
			t.Fatal("hash preparation or input isolation failed")
		}
	}
}

func batchRequest(t *testing.T, router *api.Router, binary bool, rows ...string) []Tag {
	t.Helper()
	var body []byte
	if binary {
		messages := make(api.BinaryMessages, len(rows))
		for i, row := range rows {
			message, err := router.Schema.JSONToBinary("Tag", []byte(row))
			if err != nil {
				t.Fatal(err)
			}
			messages[i] = message
		}
		mask, err := codec.AppendSelectionMask(nil, []byte{15}, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err = api.EncodeBinaryRequest(router.Schema.APIs["batchTags"].ID, mask, map[string]any{"records": messages}, router.Registry.ParamOrder("batchTags"))
		if err != nil {
			t.Fatal(err)
		}
	} else {
		records := make([]json.RawMessage, len(rows))
		for i, row := range rows {
			records[i] = json.RawMessage(row)
		}
		var err error
		body, err = json.Marshal(map[string]any{"$api": "batchTags", "$select": "id,name,weight,note", "records": records})
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if binary {
		req.Header.Set("Content-Type", "application/x-luxo")
		req.Header.Set("X-Luxo-Mode", "binary")
	}
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	if resp.Code != 200 {
		t.Fatal(resp.Code, resp.Body.String())
	}
	if binary {
		values, err := ReadColumnarTag(resp.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	var result struct{ Data []Tag }
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || result.Data == nil || bytes.Contains(resp.Body.Bytes(), []byte("approved")) {
		t.Fatal(err, resp.Body.String())
	}
	return result.Data
}
