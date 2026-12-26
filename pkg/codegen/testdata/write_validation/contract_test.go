package generated

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http/httptest"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

func TestWriteValidation(t *testing.T) {
	t.Setenv("LUXO_FIELD_ENCRYPTION_KEY_FILE", "")
	t.Setenv("LUXO_FIELD_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{13}, 32)))
	ctx := t.Context()
	db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(ctx, db, `CREATE TABLE guards(id serial primary key, name text not null, score bigint not null, note text, rate double precision);
CREATE TABLE goals(id bigint primary key, points bigint not null default 100);
CREATE TABLE permits(id bigint primary key, code text, pin text not null);
CREATE TABLE badges(id bigint primary key, label text not null default ' ');`); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	type rawSetter interface{ Set(string, any) }
	if _, exposed := any(app.Guard.Create()).(rawSetter); exposed {
		t.Error("raw setter bypasses model constraints")
	}
	if _, exposed := any(newGuardUpdateBuilder(db, "guards", 1)).(rawSetter); exposed {
		t.Error("raw update bypasses model constraints")
	}
	row, err := app.newGuard(ctx, "valid", 9)
	if err != nil || row.Score != 10 {
		t.Fatal(row, err)
	}
	checkAutomaticWrites(t, app, row.Id)
	checkCustomWrites(t, app, row.Id)
	checkValidationBatch(t, app)
	checkStorageOrder(t, app)
	if _, err := app.Goal.Create().SetId(1).Exec(ctx); err == nil {
		t.Error("invalid omitted default reached insert")
	}
	if _, err := app.Goal.Create().SetId(2).SetPoints(4).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	count, err := app.Guard.Count(ctx)
	if err != nil || count != 1 {
		t.Fatalf("invalid write reached database: got %d, %v", count, err)
	}
	got, err := app.Guard.Find(ctx, row.Id)
	if err != nil || got.Name != "valid" || got.Score != 10 || got.Note != nil {
		t.Fatal(got, err)
	}
	last, err := pg.QueryScalar[int64](ctx, db, "select last_value from guards_id_seq")
	if err != nil || last != 1 {
		t.Fatalf("invalid rows advanced sequence: %d, %v", last, err)
	}
}

func checkAutomaticWrites(t *testing.T, app *App, id int64) {
	t.Helper()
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
	for _, binary := range []bool{false, true} {
		for _, name := range []string{"createGuard", "updateGuard"} {
			params := map[string]any{"score": int64(10)}
			if name == "createGuard" {
				params["name"] = "another"
			} else {
				params["id"] = id
			}
			var body []byte
			var err error
			if binary {
				mask, e := codec.AppendSelectionMask(nil, []byte{1}, nil)
				if e != nil {
					t.Fatal(e)
				}
				body, err = api.EncodeBinaryRequest(router.Schema.APIs[name].ID, mask, params, router.Registry.ParamOrder(name))
			} else {
				params["$api"] = name
				params["$select"] = "id"
				body, err = json.Marshal(params)
			}
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if binary {
				req.Header.Set("Content-Type", "application/x-luxo")
				req.Header.Set("X-Luxo-Mode", "binary")
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != 400 {
				t.Errorf("%s binary=%v accepted transformed 11: status %d", name, binary, rec.Code)
			}
		}
	}
}

func checkCustomWrites(t *testing.T, app *App, id int64) {
	ctx := t.Context()
	if _, err := app.newGuard(ctx, " ", 1); err == nil {
		t.Error("blank custom create")
	}
	if _, err := app.newGuard(ctx, "ok", 10); err == nil {
		t.Error("invalid transformed create")
	}
	if _, err := app.setGuardName(ctx, id, "\t"); err == nil {
		t.Error("blank query update")
	}
	var patch Guard
	if err := patch.ReadJSONPatch([]byte(`{"id":1,"name":"  "}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.saveGuard(ctx, &patch); err == nil {
		t.Error("blank save")
	}
	q := app.Guard.Where(GuardWhere.Id.Eq(id))
	if _, err := q.Update().SetScore(10).Exec(ctx); err == nil {
		t.Error("invalid typed update")
	}
	invalid := "123"
	if _, err := app.writeNote(ctx, id, &invalid); err == nil {
		t.Error("invalid nullable query update")
	}
	if _, err := app.writeScore(ctx, id, 10); err == nil {
		t.Error("invalid transformed query update")
	}
	if _, err := q.Update().SetNote(&invalid).Exec(ctx); err == nil {
		t.Error("invalid pattern")
	}
	nan := math.NaN()
	if _, err := q.Update().SetRate(&nan).Exec(ctx); err == nil {
		t.Error("NaN passed range")
	}
	good := "old"
	write := q.Update().SetNote(&good)
	good = invalid
	if _, err := write.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := app.Guard.Find(ctx, id); err != nil || got.Note == nil || *got.Note != "old" {
		t.Error("validated pointer escaped", got, err)
	}
	if _, err := q.Update().SetNote(nil).Exec(ctx); err != nil {
		t.Fatal(err)
	}
}

func checkValidationBatch(t *testing.T, app *App) {
	ctx := t.Context()
	if _, err := app.Badge.Create().SetId(3).Exec(ctx); err == nil {
		t.Error("invalid internal default reached create")
	}
	if _, err := app.Badge.CreateMany().Add(BadgeCreateInput{Id: 4}).Exec(ctx); err == nil {
		t.Error("invalid internal default reached batch")
	}
	if n, err := app.Badge.Count(ctx); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	batch := app.Guard.CreateMany().Add(GuardCreateInput{Name: "first", Score: 1}).Add(GuardCreateInput{Name: "second", Score: 10})
	if _, err := batch.Exec(ctx); err == nil {
		t.Error("invalid final row")
	}
	if _, err := app.addGuards(ctx, []*Guard{{Name: "first", Score: 1}, {Name: "   ", Score: 2}}); err == nil {
		t.Error("invalid model in batch")
	}
}

func checkStorageOrder(t *testing.T, app *App) {
	ctx := t.Context()
	for i, s := range []string{"error", "drop", "abc"} {
		if _, err := app.permit(ctx, int64(i+1), &s, "test"); err == nil {
			t.Errorf("accepted code %q", s)
		}
	}
	if _, err := app.permit(ctx, 7, nil, "      "); err == nil {
		t.Error("accepted blank hash input")
	}
	if _, err := app.Permit.CreateMany().Add(PermitCreateInput{Id: 12, Pin: "123456"}).Exec(ctx); err == nil {
		t.Error("hashed unchecked batch input")
	}
	input := "a"
	got, err := app.permit(ctx, 10, &input, "abc")
	if err != nil || input != "a" || got.Code == nil || *got.Code != "ax" || got.Pin == "abc" {
		t.Fatal("wrong storage order", err)
	}
	got, err = app.Permit.Create().SetId(11).SetCode(nil).SetPin("abc").Exec(ctx)
	if err != nil || got.Code != nil {
		t.Fatal("explicit null", err)
	}
	if n, err := app.Permit.Count(ctx); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}

// Measure the generated setters independently of the driver and network.
// Each loop reuses a bound slot, as a repeated assignment in one builder does.
func BenchmarkValidatedSetter(b *testing.B) {
	b.Run("plain", func(b *testing.B) {
		var update GuardUpdateBuilder
		update.SetName("valid")
		b.ReportAllocs()
		for b.Loop() {
			update.SetName("valid")
		}
	})
	b.Run("runtimeString", func(b *testing.B) {
		var update GuardUpdateBuilder
		value := b.Name()
		update.SetName(value)
		b.ReportAllocs()
		for b.Loop() {
			update.SetName(value)
		}
	})
	b.Run("transformed", func(b *testing.B) {
		var update GuardUpdateBuilder
		update.SetScore(5)
		b.ReportAllocs()
		for b.Loop() {
			update.SetScore(5)
		}
	})
	b.Run("nullablePattern", func(b *testing.B) {
		var update GuardUpdateBuilder
		value := "valid"
		update.SetNote(&value)
		b.ReportAllocs()
		for b.Loop() {
			update.SetNote(&value)
		}
	})
}
