package codegen

import "testing"

func TestGeneratedComputedAggregateContainers(t *testing.T) {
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
type PurchaseBox { value: Purchase }
type PurchaseListBox { values: [Purchase] }

api boxPurchase(): PurchaseBox {
  return PurchaseBox { value: Purchase.find(1) }
}
api boxPurchaseList(): PurchaseListBox {
  return PurchaseListBox { values: Purchase.orderBy(id.asc).all() }
}
`, computedAggregateContainerAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Purchase":        {"id": 1, "ref": 2, "lines": 3, "total": 4},
		"PurchaseLine":    {"id": 1, "purchaseRef": 2, "qty": 3},
		"PurchaseBox":     {"value": 1},
		"PurchaseListBox": {"values": 1},
	}})
}

const computedAggregateContainerAssertions = `package generated

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestComputedAggregateContainers(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE purchases(id bigint PRIMARY KEY, ref text UNIQUE NOT NULL);"+
		"CREATE TABLE purchase_lines(id bigint PRIMARY KEY, purchase_ref text NOT NULL, qty bigint NOT NULL);"+
		"INSERT INTO purchases VALUES (1,'A'),(2,'B');"+
		"INSERT INTO purchase_lines VALUES (1,'A',2),(2,'A',5)",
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

	for _, sample := range []struct {
		name, fields, want string
		aggregate          bool
	}{
		{"boxPurchase", "value{id}", "{\"value\":{\"id\":1}}", false},
		{"boxPurchase", "value{id,total}", "{\"value\":{\"id\":1,\"total\":7}}", true},
		{"boxPurchaseList", "values{id}", "{\"values\":[{\"id\":1},{\"id\":2}]}", false},
		{"boxPurchaseList", "values{id,total}", "{\"values\":[{\"id\":1,\"total\":7},{\"id\":2,\"total\":0}]}", true},
	} {
		for _, mode := range []string{"json", "binary"} {
			t.Run(sample.name+"/"+mode+"/"+sample.fields, func(t *testing.T) {
				body, queries := requestPurchaseBox(t, router, sample.name, sample.fields, mode == "binary")
				if string(body) != sample.want {
					t.Fatalf("response fields = %s, want %s, SQL: %+v", body, sample.want, queries)
				}
				assertPurchaseBoxReads(t, queries, sample.aggregate)
			})
		}
	}
}

func requestPurchaseBox(t *testing.T, router *api.Router, name, fields string, binary bool) ([]byte, []api.DebugSpan) {
	t.Helper()
	declaration := router.Schema.APIs[name]
	model := router.Schema.LookupModel(declaration.ReturnType)
	body, err := json.Marshal(map[string]string{"$api": name, "$select": fields})
	if err != nil {
		t.Fatal(err)
	}
	contentType := "application/json"
	if binary {
		selected, err := selection.Parse(fields)
		if err != nil {
			t.Fatal(err)
		}
		mask, err := schema.SelectToFieldMask(selected, model, router.Schema)
		if err != nil {
			t.Fatal(err)
		}
		body, err = api.EncodeBinaryRequest(declaration.ID, mask, nil, router.Registry.ParamOrder(name))
		if err != nil {
			t.Fatal(err)
		}
		contentType = "application/x-luxo"
	}
	ctx, trace := api.WithDebugTrace(t.Context(), name)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/luvia", bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	if binary {
		request.Header.Set("X-Luxo-Mode", "binary")
	}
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
	if binary {
		data, err := schema.BinaryToJSON(nil, response.Body.Bytes(), model, router.Schema)
		if err != nil {
			t.Fatal(err)
		}
		return data, queries
	}
	var envelope struct{ Data json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Data, queries
}

func assertPurchaseBoxReads(t *testing.T, queries []api.DebugSpan, aggregate bool) {
	t.Helper()
	want := 1
	if aggregate {
		want++
	}
	if len(queries) != want || queries[0].DatabaseOperation != "SELECT" || queries[0].DatabaseResource != "purchases" {
		t.Fatalf("expected %d reads starting with purchases, got %+v", want, queries)
	}
	if aggregate {
		query := queries[1]
		if query.DatabaseOperation != "SELECT" || query.DatabaseResource != "purchase_lines" ||
			!strings.Contains(query.Statement, "SUM(\"qty\")") || !strings.Contains(query.Statement, "GROUP BY \"purchase_ref\"") {
			t.Fatalf("expected one grouped read using purchase_ref: %+v", queries)
		}
	}
}
`
