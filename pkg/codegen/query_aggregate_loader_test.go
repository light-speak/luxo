package codegen

import "testing"

func TestGeneratedComputedAggregateCustomLoaderSelection(t *testing.T) {
	runGeneratedFixture(t, `
model PurchaseLine @noTime {
  id: Int @id
  purchaseRef: String
  qty: Int
}
model PurchaseArchiveLine @noTime {
  id: Int @id
  archiveRef: String
  qty: Int
}
model Purchase @noTime {
  id: Int @id
  ref: String @unique
  archiveRef: String @unique
  title: String
  lines: [PurchaseLine] @by(ref -> purchaseRef) @hidden
  archivedLines: [PurchaseArchiveLine] @by(archiveRef -> archiveRef) @hidden
  val total: Int get @sum(lines.qty)
  val archivedTotal: Int get @sum(archivedLines.qty)
}
api rowTotal(id: Int): Int {
  val row = Purchase.load(id) ?: throw error.NotFound
  return row.total
}
api groupTotals(id: Int): [Int] {
  val rows = Purchase.load(id: id)
  return for row in rows { row.total }
}
api selectedRow(id: Int): Purchase { return Purchase.load(id) ?: throw error.NotFound }
api selectedGroup(id: Int): [Purchase] { return Purchase.load(id: id) }
type PurchaseBox { value: Purchase }
type PurchaseGroupBox { values: [Purchase] }
fn sharedPurchase(id: Int): PurchaseBox {
  return PurchaseBox { value: Purchase.load(id) ?: throw error.NotFound }
}
api deferredRow(id: Int): Purchase {
  if id == 0 {
    return Purchase { id: 0, ref: "manual", archiveRef: "old-manual", title: "", total: 17, archivedTotal: 41 }
  }
  val row = Purchase.load(id) ?: throw error.NotFound
  PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return row
}
api deferredGroup(id: Int): [Purchase] {
  val rows = Purchase.load(id: id)
  PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return rows
}
api deferredBox(id: Int): PurchaseBox {
  val box = sharedPurchase(id)
  PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return box
}
api deferredGroupBox(id: Int): PurchaseGroupBox {
  val rows = Purchase.load(id: id)
  PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return PurchaseGroupBox { values: rows }
}
fn transactionPurchase(id: Int): Purchase {
  return transaction { Purchase.load(id) ?: throw error.NotFound }
}
api deferredTransaction(id: Int): Purchase {
  val row = transactionPurchase(id)
  PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return row
}
`, computedAggregateCustomLoaderAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Purchase":            {"id": 1, "ref": 2, "archiveRef": 3, "title": 4, "lines": 5, "archivedLines": 6, "total": 7, "archivedTotal": 8},
		"PurchaseLine":        {"id": 1, "purchaseRef": 2, "qty": 3},
		"PurchaseArchiveLine": {"id": 1, "archiveRef": 2, "qty": 3},
		"PurchaseBox":         {"value": 1},
		"PurchaseGroupBox":    {"values": 1},
	}})
}

const computedAggregateCustomLoaderAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestComputedAggregateCustomLoaderSelection(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE purchase_lines(id bigint PRIMARY KEY, purchase_ref text NOT NULL, qty bigint NOT NULL);"+
		"CREATE TABLE purchase_archive_lines(id bigint PRIMARY KEY, archive_ref text NOT NULL, qty bigint NOT NULL);"+
		"INSERT INTO purchase_lines VALUES (1,'A',2),(2,'A',5);"+
		"INSERT INTO purchase_archive_lines VALUES (1,'old-A',23)",
	); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	cfg := dataloader.Config{MaxBatch: 1}
	var seen [][]string
	cached := make(map[uint8]*Purchase)
	project := func(fields []*selection.Field) *Purchase {
		var names []string
		var key uint8
		for _, field := range fields {
			names = append(names, field.Name)
			switch field.Name {
			case "id": key |= 1
			case "ref": key |= 2
			case "archiveRef": key |= 4
			}
		}
		if fields == nil {
			key = 7
		} else if names == nil {
			names = []string{}
		}
		seen = append(seen, names)
		if row := cached[key]; row != nil {
			return row
		}
		row := &Purchase{}
		if key&1 != 0 { row.Id = 1 }
		if key&2 != 0 { row.Ref = "A" }
		if key&4 != 0 { row.ArchiveRef = "old-A" }
		cached[key] = row
		return row
	}
	custom := func(bound *App) Loaders {
		loaders := NewDefaultLoaders(bound, cfg)
		loaders.ExtendPurchase = dataloader.New(func(_ context.Context, _ []int64, fields []*selection.Field) (map[int64]*Purchase, error) {
			return map[int64]*Purchase{1: project(fields)}, nil
		}, cfg)
		loaders.PurchaseById = dataloader.New(func(_ context.Context, _ []int64, fields []*selection.Field) (map[int64][]*Purchase, error) {
			return map[int64][]*Purchase{1: {project(fields)}}, nil
		}, cfg)
		return loaders
	}
	app.SetLoaders(custom(app))
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
	if err := router.Prepare(); err != nil { t.Fatal(err) }
	for _, sample := range []struct{
		route, fields, want string
		callbackFields []string
	}{
		{"rowTotal", "", "7", []string{"total", "ref"}},
		{"groupTotals", "", "[7]", []string{"total", "ref"}},
		{"selectedRow", "id,total", "{\"id\":1,\"total\":7}", []string{"id", "total", "ref"}},
		{"selectedGroup", "id,total", "[{\"id\":1,\"total\":7}]", []string{"id", "total", "ref"}},
		{"selectedRow", "id,archivedTotal", "{\"id\":1,\"archivedTotal\":23}", []string{"id", "archivedTotal", "archiveRef"}},
		{"selectedGroup", "id,archivedTotal", "[{\"id\":1,\"archivedTotal\":23}]", []string{"id", "archivedTotal", "archiveRef"}},
		{"selectedRow", "id", "{\"id\":1}", []string{"id"}},
		{"selectedGroup", "id", "[{\"id\":1}]", []string{"id"}},
	} {
		t.Run(sample.route+"/"+sample.fields, func(t *testing.T) {
			seen = nil
			response := groupedResponse(t, router, sample.route, sample.fields, nil, false, map[string]any{"id": int64(1)})
			var envelope struct { Data json.RawMessage }
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || string(envelope.Data) != sample.want {
				t.Errorf("response = %d %s, want %s, callback fields %v", response.Code, response.Body, sample.want, seen)
			}
			if len(seen) != 1 || !slices.Equal(seen[0], sample.callbackFields) {
				t.Errorf("callback fields = %v, want %v", seen, sample.callbackFields)
			}
		})
	}

	ctx := t.Context()
	assertLoad := func(t *testing.T, app *App, fields []*selection.Field, wantFields []string, total, archived int64) {
		t.Helper()
		seen = nil
		single, singleErr := app.loaders.ExtendPurchase.Load(ctx, 1, fields)
		group, groupErr := app.loaders.PurchaseById.Load(ctx, 1, fields)
		if singleErr != nil || groupErr != nil || single == nil || len(group) != 1 {
			t.Fatalf("load results: %v %v, %v %v", single, singleErr, group, groupErr)
		}
		if single.Total != total || group[0].Total != total || single.ArchivedTotal != archived || group[0].ArchivedTotal != archived {
			t.Errorf("computed results = %+v %+v, want %d and %d", single, group[0], total, archived)
		}
		if len(seen) != 2 {
			t.Fatalf("callback fields = %v, want two calls", seen)
		}
		for _, names := range seen {
			if (names == nil) != (wantFields == nil) || !slices.Equal(names, wantFields) {
				t.Errorf("callback fields = %#v, want %#v", names, wantFields)
			}
		}
	}
	t.Run("all and empty", func(t *testing.T) {
		assertLoad(t, app, nil, nil, 7, 23)
		assertLoad(t, app, []*selection.Field{}, []string{}, 0, 0)
	})
	t.Run("transaction", func(t *testing.T) {
		if err := app.Tx(ctx, func(*App) error {
			t.Fatal("custom loader was accepted without a matching transaction factory")
			return nil
		}); err == nil || !strings.Contains(err.Error(), "explicit transaction factory") {
			t.Fatalf("wrong transaction diagnostic: %v", err)
		}
		app.SetLoaders(custom(app).WithTransactionFactory(func(tx *App) Loaders {
			return custom(tx).WithTransactionFactory(custom)
		}))
		abort := errors.New("rollback")
		selected := []*selection.Field{{Name: "total"}}
		if err := app.Tx(ctx, func(tx *App) error {
			if _, err := pg.Exec(ctx, tx.DB, "INSERT INTO purchase_lines VALUES (3,'A',13)"); err != nil {
				return err
			}
			assertLoad(t, tx, selected, []string{"total", "ref"}, 20, 0)
			return abort
		}); !errors.Is(err, abort) {
			t.Fatal(err)
		}
		assertLoad(t, app, selected, []string{"total", "ref"}, 7, 0)
		if selection.Format(selected) != "total" {
			t.Fatalf("caller selection changed: %s", selection.Format(selected))
		}
		for _, row := range cached {
			if row.Total != 0 || row.ArchivedTotal != 0 {
				t.Fatalf("cached row was modified: %+v", row)
			}
		}
	})
	t.Run("deferred response", func(t *testing.T) {
		for _, sample := range []struct {
			route, fields, want string
			callbackFields []string
			aggregate bool
		}{
			{"deferredRow", "id,total", "{\"id\":1,\"total\":0}", []string{"id", "ref"}, true},
			{"deferredGroup", "id,ref,total", "[{\"id\":1,\"ref\":\"A\",\"total\":0}]", []string{"id", "ref"}, true},
			{"deferredBox", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", []string{"id", "ref"}, true},
			{"deferredGroupBox", "values{id,total}", "{\"values\":[{\"id\":1,\"total\":0}]}", []string{"id", "ref"}, true},
			{"deferredGroupBox", "values{id}", "{\"values\":[{\"id\":1}]}", []string{"id"}, false},
			{"deferredBox", "value", "{\"value\":{\"id\":1,\"ref\":\"A\",\"archiveRef\":\"old-A\",\"title\":\"\",\"total\":0,\"archivedTotal\":23}}", []string{"id", "ref", "archiveRef", "title"}, true},
		} {
		  for _, mode := range []string{"json", "binary"} {
			t.Run(sample.route+"/"+mode+"/"+sample.fields, func(t *testing.T) {
				if _, err := pg.Exec(t.Context(), db, "TRUNCATE purchase_lines; INSERT INTO purchase_lines VALUES (1,'A',7)"); err != nil {
					t.Fatal(err)
				}
				shared := &Purchase{Id: 1, Ref: "A", ArchiveRef: "old-A", Total: 17, ArchivedTotal: 41}
				cached[1], cached[3], cached[7] = shared, shared, shared
				seen = nil
				body, operations := requestDeferredPurchase(t, router, sample.route, sample.fields, mode == "binary")
				if string(body) != sample.want {
					t.Errorf("response = %s, want %s", body, sample.want)
				}
				if shared.Total != 17 || shared.ArchivedTotal != 41 {
					t.Errorf("response modified retained row: %+v", shared)
				}
				if len(seen) != 1 || !slices.Equal(seen[0], sample.callbackFields) {
					t.Errorf("callback fields = %v, want %v", seen, sample.callbackFields)
				}
				want := []string{"DELETE:purchase_lines"}
				if sample.aggregate { want = append(want, "SELECT:purchase_lines") }
				if sample.fields == "value" { want = append(want, "SELECT:purchase_archive_lines") }
				if !slices.Equal(operations, want) {
					t.Errorf("database operations = %v, want %v", operations, want)
				}
			})
		  }
		}
	})
	t.Run("transaction-only custom loader", func(t *testing.T) {
		if _, err := pg.Exec(t.Context(), db, "TRUNCATE purchase_lines; INSERT INTO purchase_lines VALUES (1,'A',7)"); err != nil {
			t.Fatal(err)
		}
		app.SetLoaders(NewDefaultLoaders(app, cfg).WithTransactionFactory(func(tx *App) Loaders {
			return custom(tx).WithTransactionFactory(custom)
		}))
		shared := &Purchase{Id: 1, Ref: "A", ArchiveRef: "old-A", Total: 17}
		cached[3], cached[7] = shared, shared
		seen = nil
		body, _ := requestDeferredPurchase(t, router, "deferredTransaction", "id,total", false)
		if string(body) != "{\"id\":1,\"total\":0}" || shared.Total != 17 {
			t.Errorf("transaction response = %s, retained total = %d", body, shared.Total)
		}
		if len(seen) != 1 || !slices.Contains(seen[0], "total") {
			t.Errorf("transaction callback fields = %v", seen)
		}
	})
}

func requestDeferredPurchase(t *testing.T, router *api.Router, name, fields string, binary bool) ([]byte, []string) {
	t.Helper()
	declaration := router.Schema.APIs[name]
	model := router.Schema.LookupModel(declaration.ReturnType)
	params := map[string]any{"id": int64(1)}
	contentType := "application/json"
	var body []byte
	if binary {
		selected, err := selection.Parse(fields)
		if err != nil { t.Fatal(err) }
		mask, err := schema.SelectToFieldMask(selected, model, router.Schema)
		if err != nil { t.Fatal(err) }
		body, err = api.EncodeBinaryRequest(declaration.ID, mask, params, router.Registry.ParamOrder(name))
		if err != nil { t.Fatal(err) }
		contentType = "application/x-luxo"
	} else {
		body = groupedRequestBody(t, router, name, fields, nil, false, params)
	}
	ctx, trace := api.WithDebugTrace(t.Context(), name)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	if binary { request.Header.Set("X-Luxo-Mode", "binary") }
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != contentType {
		t.Fatalf("response = %d %s, body %s", response.Code, response.Header().Get("Content-Type"), response.Body)
	}
	var operations []string
	snapshot := trace.Snapshot()
	if snapshot.Truncated || snapshot.EncodingFailed { t.Fatal("incomplete database trace") }
	for _, span := range snapshot.Spans {
		if span.Name == "database.query" {
			operations = append(operations, span.DatabaseOperation+":"+span.DatabaseResource)
		}
	}
	if binary {
		convert := schema.BinaryToJSON
		if declaration.ReturnList { convert = schema.BinaryListToJSON }
		data, err := convert(nil, response.Body.Bytes(), model, router.Schema)
		if err != nil { t.Fatal(err) }
		return data, operations
	}
	var envelope struct { Data json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
	return envelope.Data, operations
}

func TestComputedAggregateLoadersOptionalOnUntakenBranch(t *testing.T) {
	for _, app := range []*App{nil, NewFromDB(nil)} {
		router := api.NewRouter()
		if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
		if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
		if err := router.Prepare(); err != nil { t.Fatal(err) }
		response := groupedResponse(t, router, "deferredRow", "id,total", nil, false, map[string]any{"id": int64(0)})
		var envelope struct { Data json.RawMessage }
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
		if response.Code != http.StatusOK || string(envelope.Data) != "{\"id\":0,\"total\":17}" {
			t.Fatalf("early response = %d %s", response.Code, response.Body)
		}
	}
}
`
