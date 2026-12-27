package codegen

import "testing"

func TestGeneratedComputedAggregateResponses(t *testing.T) {
	runGeneratedFixture(t, `
model PurchaseLine @noTime {
  id: Int @id
  purchaseRef: String
  qty: Int
}
model Purchase @noTime {
  id: Int @id
  ref: String @unique
  lines: [PurchaseLine] @by(ref -> purchaseRef) @hidden
  val total: Int get @sum(lines.qty)
}

fn purchaseById(id: Int): Purchase { return Purchase.find(id) }
fn forwardPurchase(id: Int): Purchase { return purchaseById(id) }
fn boundPurchase(id: Int): Purchase { val row = Purchase.find(id) return row }
fn boundLoad(id: Int): Purchase { val row = Purchase.load(id) ?: throw error.NotFound return row }
fn loadById(id: Int): Purchase { Purchase.load(id) ?: throw error.NotFound }

api returnFound(id: Int): Purchase { return Purchase.find(id) }
api returnForwarded(id: Int): Purchase { return purchaseById(id) }
api returnNested(id: Int): Purchase { return forwardPurchase(id) }
api returnBound(id: Int): Purchase { return boundPurchase(id) }
api returnBoundLoad(id: Int): Purchase { return boundLoad(id) }
api returnEarly(id: Int): Purchase {
  val row = Purchase.find(id)
  if row.total == 7 { return row }
  return row
}
api returnLoadedThroughFunction(id: Int): Purchase { return loadById(id) }
api returnLoaded(id: Int): Purchase { return Purchase.load(id) ?: throw error.NotFound }
api grouped(id: Int): [Purchase] { return Purchase.load(id: id) }
api guardLoaded(id: Int): Purchase {
  val row = Purchase.load(id) ?: throw error.NotFound
  if row.total != 7 { throw error.NotFound }
  return row
}
api useAndReturn(id: Int): Purchase {
  val row = Purchase.find(id)
  if row.total != 7 { throw error.NotFound }
  return row
}
api useImplicitReturn(id: Int): Purchase {
  val row = Purchase.find(id)
  if row.total != 7 { throw error.NotFound }
  row
}
api returnAfterDeletingLines(id: Int): Purchase {
  val row = Purchase.find(id)
  if row.total <= 0 { throw error.NotFound }
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == row.ref)
  if removed == 0 { throw error.NotFound }
  return row
}
`, computedAggregateResponseAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Purchase":     {"id": 1, "ref": 2, "lines": 3, "total": 4},
		"PurchaseLine": {"id": 1, "purchaseRef": 2, "qty": 3},
	}})
}

const computedAggregateResponseAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestComputedAggregateResponses(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE purchases(id bigint PRIMARY KEY, ref text UNIQUE NOT NULL);" +
		"CREATE TABLE purchase_lines(id bigint PRIMARY KEY, purchase_ref text NOT NULL, qty bigint NOT NULL);" +
		"INSERT INTO purchases VALUES (1,'A'),(2,'B');" +
		"INSERT INTO purchase_lines VALUES (1,'A',2),(2,'A',5),(3,'B',11)",
	); err != nil {
		t.Fatal(err)
	}
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
	if err := RegisterHandlers(router, app); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}

	for _, route := range []struct {
		name       string
		needsTotal bool
	}{
		{"returnFound", false},
		{"returnForwarded", false},
		{"returnNested", false},
		{"returnBound", false},
		{"returnBoundLoad", false},
		{"returnEarly", true},
		{"returnLoadedThroughFunction", false},
		{"returnLoaded", false},
		{"guardLoaded", true},
		{"useAndReturn", true},
		{"useImplicitReturn", true},
	} {
		for _, mode := range []string{"json", "binary"} {
			for _, fields := range []string{"id", "id,total"} {
				t.Run(route.name+"/"+mode+"/"+fields, func(t *testing.T) {
					want := map[string]int64{"id": 1}
					mask := byte(1)
					selectsTotal := fields == "id,total"
					if selectsTotal {
						want["total"] = 7
						mask |= 1 << 3
					}
					binary := mode == "binary"
					response, queries := requestPurchaseResponse(t, router, route.name, fields, mask, binary, 1)
					if got := decodePurchaseResponse(t, router.Schema, response, binary); !maps.Equal(got, want) {
						t.Fatalf("response fields = %v, want %v, SQL: %+v", got, want, queries)
					}
					requirePurchaseReads(t, queries, route.needsTotal || selectsTotal)
				})
			}
		}
	}

	t.Run("custom load returns stored columns only", func(t *testing.T) {
		cfg := dataloader.DefaultConfig()
		loaders := NewDefaultLoaders(app, cfg)
		loaders.ExtendPurchase = dataloader.New(func(ctx context.Context, keys []int64, fields []*selection.Field) (map[int64]*Purchase, error) {
			return map[int64]*Purchase{1: {Id: 1, Ref: "A"}}, nil
		}, cfg)
		app.SetLoaders(loaders)
		defer app.SetLoaders(NewDefaultLoaders(app, cfg))
		if err := app.Tx(t.Context(), func(*App) error {
			t.Fatal("accepted a custom loader without a matching transaction factory")
			return nil
		}); err == nil || !strings.Contains(err.Error(), "explicit transaction factory") {
			t.Fatalf("wrong custom loader diagnostic: %v", err)
		}
		for _, route := range []string{"returnLoaded", "returnLoadedThroughFunction", "guardLoaded"} {
			for _, binary := range []bool{false, true} {
				response, queries := requestPurchaseResponse(t, router, route, "id,total", 1|1<<3, binary, 1)
				want := map[string]int64{"id": 1, "total": 7}
				if got := decodePurchaseResponse(t, router.Schema, response, binary); !maps.Equal(got, want) ||
					len(queries) != 1 || !isPurchaseAggregateQuery(queries[0]) {
					t.Errorf("%s with custom batch = %v, want %v and one aggregate, SQL: %+v", route, got, want, queries)
				}
			}
		}
	})

	t.Run("custom batch uses transaction connection", func(t *testing.T) {
		ctx := t.Context()
		cfg := dataloader.Config{MaxBatch: 1}
		cached := &Purchase{Id: 1, Ref: "A"}
		custom := func(bound *App) Loaders {
			loaders := NewDefaultLoaders(bound, cfg)
			loaders.PurchaseById = dataloader.New(func(context.Context, []int64, []*selection.Field) (map[int64][]*Purchase, error) {
				return map[int64][]*Purchase{1: {cached}}, nil
			}, cfg)
			return loaders
		}
		app.SetLoaders(custom(app).WithTransactionFactory(func(tx *App) Loaders {
			return custom(tx).WithTransactionFactory(custom)
		}))
		defer app.SetLoaders(NewDefaultLoaders(app, cfg))
		abort := errors.New("rollback")
		err := app.Tx(ctx, func(tx *App) error {
			if _, err := pg.Exec(ctx, tx.DB, "INSERT INTO purchase_lines VALUES (4,'A',13)"); err != nil {
				return err
			}
			rows, err := tx.loaders.PurchaseById.Load(ctx, 1, nil)
			if err != nil || len(rows) != 1 || rows[0].Total != 20 || cached.Total != 0 {
				t.Fatalf("transaction or source isolation lost: rows %v, cached %+v, err %v", rows, cached, err)
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatal(err)
		}
		rows, err := app.loaders.PurchaseById.Load(ctx, 1, nil)
		if err != nil || len(rows) != 1 || rows[0].Total != 7 || cached.Total != 0 {
			t.Fatalf("rollback left a stale aggregate: rows %v, cached %+v, err %v", rows, cached, err)
		}
	})

	for _, sample := range []struct {
		mode string
		id   int64
	}{{"json", 1}, {"binary", 2}} {
		t.Run("returnAfterDeletingLines/"+sample.mode, func(t *testing.T) {
			binary := sample.mode == "binary"
			response, queries := requestPurchaseResponse(t, router, "returnAfterDeletingLines", "id,total", 1|1<<3, binary, sample.id)
			want := map[string]int64{"id": sample.id, "total": 0}
			if got := decodePurchaseResponse(t, router.Schema, response, binary); !maps.Equal(got, want) {
				t.Fatalf("response after deleting lines = %v, want %v, SQL: %+v", got, want, queries)
			}
			if len(queries) != 4 || queries[0].DatabaseOperation != "SELECT" || queries[0].DatabaseResource != "purchases" ||
				!isPurchaseAggregateQuery(queries[1]) || queries[2].DatabaseOperation != "DELETE" ||
				queries[2].DatabaseResource != "purchase_lines" || !isPurchaseAggregateQuery(queries[3]) {
				t.Fatalf("expected to recompute the purchase aggregate after deleting its lines: %+v", queries)
			}
		})
	}
}

func requestPurchaseResponse(t *testing.T, router *api.Router, name, fields string, mask byte, binary bool, id int64) ([]byte, []api.DebugSpan) {
	t.Helper()
	body := groupedRequestBody(t, router, name, fields, []byte{mask}, binary, map[string]any{"id": id})
	ctx, trace := api.WithDebugTrace(t.Context(), name)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/luvia", bytes.NewReader(body))
	contentType := "application/json"
	if binary {
		contentType = "application/x-luxo"
		request.Header.Set("X-Luxo-Mode", "binary")
	}
	request.Header.Set("Content-Type", contentType)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	snapshot := trace.Snapshot()
	if snapshot.Truncated || snapshot.EncodingFailed {
		t.Fatal("database trace is incomplete")
	}
	var queries []api.DebugSpan
	for _, span := range snapshot.Spans {
		if span.Name == "database.query" {
			queries = append(queries, span)
		}
	}
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != contentType {
		t.Fatalf("response %d %s: %s, SQL: %+v", response.Code, response.Header().Get("Content-Type"), response.Body, queries)
	}
	return response.Body.Bytes(), queries
}

func decodePurchaseResponse(t *testing.T, metadata *schema.Schema, body []byte, binary bool) map[string]int64 {
	t.Helper()
	if binary {
		var err error
		body, err = schema.BinaryToJSON(nil, body, metadata.LookupModel("Purchase"), metadata)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		var envelope struct{ Data json.RawMessage }
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatal(err)
		}
		body = envelope.Data
	}
	var fields map[string]int64
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func requirePurchaseReads(t *testing.T, queries []api.DebugSpan, aggregate bool) {
	t.Helper()
	want := 1
	if aggregate {
		want++
	}
	if len(queries) != want || queries[0].DatabaseOperation != "SELECT" || queries[0].DatabaseResource != "purchases" {
		t.Fatalf("expected %d reads starting with purchases, got %+v", want, queries)
	}
	if aggregate && !isPurchaseAggregateQuery(queries[1]) {
		t.Fatalf("expected one grouped read using purchase_ref: %+v", queries)
	}
}

func isPurchaseAggregateQuery(query api.DebugSpan) bool {
	return query.DatabaseOperation == "SELECT" && query.DatabaseResource == "purchase_lines" &&
		strings.Contains(query.Statement, "SUM(\"qty\")") && strings.Contains(query.Statement, "GROUP BY \"purchase_ref\"")
}
`
