package codegen

import "testing"

func TestGeneratedComputedAggregateSealedResponse(t *testing.T) {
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
sealed PurchaseState { Present(value: Purchase) Wrapped(box: PurchaseBox) Empty }
fn loadPurchaseState(): PurchaseState {
  val row = Purchase.find(1)
  if row.id == 2 { return PurchaseState.Present(value: row) }
  return PurchaseState.Wrapped(box: PurchaseBox { value: row })
}
api purchaseAfterDelete(present: Boolean, wrapped: Boolean): PurchaseState {
  if wrapped && present {
    val state = loadPurchaseState()
    val deleted = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
    if deleted == 0 { throw error.NotFound }
    return state
  }
  val row = Purchase.find(1)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == row.ref)
  if removed == 0 { throw error.NotFound }
  if wrapped { return PurchaseState.Wrapped(box: PurchaseBox { value: row }) }
  if present { return PurchaseState.Present(value: row) }
  return PurchaseState.Empty()
}
`, computedAggregateSealedAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Purchase":              {"id": 1, "ref": 2, "lines": 3, "total": 4},
		"PurchaseLine":          {"id": 1, "purchaseRef": 2, "qty": 3},
		"PurchaseBox":           {"value": 1},
		"PurchaseState":         {"Present": 2, "Wrapped": 3, "Empty": 4},
		"PurchaseState.Present": {"value": 3},
		"PurchaseState.Wrapped": {"box": 5},
	}})
}

const computedAggregateSealedAssertions = `package generated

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

func TestComputedAggregateSealedResponse(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE purchases(id bigint PRIMARY KEY, ref text UNIQUE NOT NULL);"+
		"CREATE TABLE purchase_lines(id bigint PRIMARY KEY, purchase_ref text NOT NULL, qty bigint NOT NULL);"+
		"INSERT INTO purchases VALUES (1,'A')",
	); err != nil {
		t.Fatal(err)
	}
	app := NewFromDB(db)
	app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	if err := RegisterHandlers(router, app); err != nil { t.Fatal(err) }
	if err := router.Prepare(); err != nil { t.Fatal(err) }

	for _, sample := range []struct{
		name, fields, want string
		present, wrapped, aggregate bool
	}{
		{"selected", "Present{value{id,total}}", "{\"Present\":{\"value\":{\"id\":1,\"total\":0}}}", true, false, true},
		{"allPayload", "Present{value}", "{\"Present\":{\"value\":{\"id\":1,\"ref\":\"A\",\"total\":0}}}", true, false, true},
		{"stored", "Present{value{id}}", "{\"Present\":{\"value\":{\"id\":1}}}", true, false, false},
		{"empty", "Present{value{id,total}},Empty", "{\"Empty\":{}}", false, false, false},
		{"wrapped", "Wrapped{box{value{id,total}}}", "{\"Wrapped\":{\"box\":{\"value\":{\"id\":1,\"total\":0}}}}", false, true, true},
		{"forwarded", "Wrapped{box{value{id,total}}}", "{\"Wrapped\":{\"box\":{\"value\":{\"id\":1,\"total\":0}}}}", true, true, true},
	} {
		for _, mode := range []string{"json", "binary"} {
			t.Run(sample.name+"/"+mode, func(t *testing.T) {
				if _, err := pg.Exec(t.Context(), db, "INSERT INTO purchase_lines VALUES (1,'A',7)"); err != nil {
					t.Fatal(err)
				}
				body, queries := requestPurchaseState(t, router, sample.fields, sample.present, sample.wrapped, mode == "binary")
				if string(body) != sample.want {
					t.Errorf("response = %s, want %s, SQL: %+v", body, sample.want, queries)
				}
				want := 2
				if sample.aggregate { want++ }
				if len(queries) != want || queries[0].DatabaseResource != "purchases" ||
					queries[0].DatabaseOperation != "SELECT" || queries[1].DatabaseOperation != "DELETE" {
					t.Fatalf("expected SELECT and DELETE, followed by a SUM when selected: %+v", queries)
				}
				if sample.aggregate && (queries[2].DatabaseResource != "purchase_lines" ||
					!strings.Contains(queries[2].Statement, "SUM(\"qty\")") ||
					!strings.Contains(queries[2].Statement, "GROUP BY \"purchase_ref\"")) {
					t.Errorf("expected one grouped aggregate after the DELETE: %+v", queries)
				}
			})
		}
	}
}

func requestPurchaseState(t *testing.T, router *api.Router, fields string, present, wrapped, binary bool) ([]byte, []api.DebugSpan) {
	t.Helper()
	const route = "purchaseAfterDelete"
	params := map[string]any{"present": present, "wrapped": wrapped}
	body, err := json.Marshal(map[string]any{"$api": route, "$select": fields, "present": present, "wrapped": wrapped})
	contentType := "application/json"
	if binary {
		selected, err := selection.Parse(fields)
		if err != nil { t.Fatal(err) }
		mask, err := schema.SelectToFieldMask(selected, router.Schema.SelectionModel("PurchaseState"), router.Schema)
		if err != nil { t.Fatal(err) }
		body, err = api.EncodeBinaryRequest(router.Schema.APIs[route].ID, mask, params, router.Registry.ParamOrder(route))
		if err != nil { t.Fatal(err) }
		contentType = "application/x-luxo"
	}
	if err != nil { t.Fatal(err) }
	ctx, trace := api.WithDebugTrace(t.Context(), route)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/luvia", bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	if binary { request.Header.Set("X-Luxo-Mode", "binary") }
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != contentType {
		t.Fatalf("response %d %s: %s", response.Code, response.Header().Get("Content-Type"), response.Body)
	}
	snapshot := trace.Snapshot()
	if snapshot.Truncated || snapshot.EncodingFailed { t.Fatal("database trace is incomplete") }
	var queries []api.DebugSpan
	for _, span := range snapshot.Spans {
		if span.Name == "database.query" { queries = append(queries, span) }
	}
	if binary {
		data, err := router.Schema.SealedToJSON(nil, response.Body.Bytes(), "PurchaseState")
		if err != nil { t.Fatal(err) }
		return data, queries
	}
	var envelope struct{ Data json.RawMessage }
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil { t.Fatal(err) }
	return envelope.Data, queries
}
`
