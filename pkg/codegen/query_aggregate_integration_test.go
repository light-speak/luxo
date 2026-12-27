package codegen

import "testing"

func TestGeneratedComputedAggregateReads(t *testing.T) {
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

api readScalar(id: Int): Int {
  val row = Purchase.find(id)
  return row.total
}

fn purchaseById(id: Int): Purchase { return Purchase.find(id) }

api readForwarded(id: Int): Int {
  val row = purchaseById(id)
  return row.total
}

api readLoaded(id: Int): Int {
  val row = Purchase.load(id) ?: throw error.NotFound
  return row.total
}

api readNamed(id: Int): [Int] {
  val rows = Purchase.load(id: id)
  return for row in rows { row.total }
}

api readStored(id: Int): Int {
  val row = purchaseById(id)
  return row.id
}

api readTotals(): [Int] {
  val rows = Purchase.orderBy(id.asc).all()
  return for row in rows { row.total }
}

api readIds(): [Int] {
  val rows = Purchase.orderBy(id.asc).all()
  return for row in rows { row.id }
}

api readTransaction(id: Int, lineId: Int): Int {
  return transaction {
    val row = Purchase.find(id)
    PurchaseLine.create(id: lineId, purchaseRef: row.ref, qty: 13)
    val refreshed = Purchase.find(id)
    refreshed.total
  }
}
`, computedAggregateReadAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"Purchase":     {"id": 1, "ref": 2, "lines": 3, "total": 4},
		"PurchaseLine": {"id": 1, "purchaseRef": 2, "qty": 3},
	}})
}

const computedAggregateReadAssertions = `package generated

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

func TestComputedAggregateReads(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE purchases(id bigint PRIMARY KEY, ref text UNIQUE NOT NULL);" +
		"CREATE TABLE purchase_lines(id bigint PRIMARY KEY, purchase_ref text NOT NULL, qty bigint NOT NULL);" +
		"INSERT INTO purchases VALUES (1,'A'),(2,'B'),(3,'C');" +
		"INSERT INTO purchase_lines VALUES (1,'A',2),(2,'A',5),(3,'B',11),(4,'unrelated',100)",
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
		name      string
		params    map[string]any
		want      []int64
		aggregate bool
	}{
		{"readScalar", map[string]any{"id": int64(1)}, []int64{7}, true},
		{"readForwarded", map[string]any{"id": int64(2)}, []int64{11}, true},
		{"readLoaded", map[string]any{"id": int64(1)}, []int64{7}, true},
		{"readNamed", map[string]any{"id": int64(2)}, []int64{11}, true},
		{"readStored", map[string]any{"id": int64(2)}, []int64{2}, false},
		{"readTotals", nil, []int64{7, 11, 0}, true},
		{"readIds", nil, []int64{1, 2, 3}, false},
	} {
		for _, mode := range []string{"json", "binary"} {
			t.Run(sample.name+"/"+mode, func(t *testing.T) {
				queries := requestComputedAggregate(t, router, sample.name, sample.params, mode == "binary", sample.want)
				wantQueries := 1
				if sample.aggregate {
					wantQueries++
				}
				if len(queries) != wantQueries || queries[0].DatabaseOperation != "SELECT" ||
					queries[0].DatabaseResource != "purchases" {
					t.Fatalf("unexpected purchase reads: %+v", queries)
				}
				if sample.aggregate && !isPurchaseAggregate(queries[1]) {
					t.Fatalf("expected a grouped read using purchase_ref: %+v", queries)
				}
			})
		}
	}

	// Each mode inserts a line for a different purchase so its expected sum
	// depends on that request's write and the initial fixture only.
	for _, sample := range []struct {
		mode           string
		id, line, want int64
	}{
		{"json", 1, 90, 20},
		{"binary", 2, 91, 24},
	} {
		t.Run("readTransaction/"+sample.mode, func(t *testing.T) {
			params := map[string]any{"id": sample.id, "lineId": sample.line}
			queries := requestComputedAggregate(t, router, "readTransaction", params, sample.mode == "binary", []int64{sample.want})
			insert := slices.IndexFunc(queries, func(span api.DebugSpan) bool {
				return span.DatabaseOperation == "INSERT" && span.DatabaseResource == "purchase_lines"
			})
			aggregate := slices.IndexFunc(queries, isPurchaseAggregate)
			if insert < 1 || aggregate <= insert || aggregate >= len(queries)-1 ||
				queries[0].DatabaseOperation != "BEGIN" || queries[len(queries)-1].DatabaseOperation != "COMMIT" {
				t.Fatalf("expected the aggregate after the insert and before commit: %+v", queries)
			}
		})
	}
}

func isPurchaseAggregate(span api.DebugSpan) bool {
	return span.DatabaseOperation == "SELECT" && span.DatabaseResource == "purchase_lines" &&
		strings.Contains(span.Statement, "SUM(\"qty\")") && strings.Contains(span.Statement, "GROUP BY \"purchase_ref\"")
}

func requestComputedAggregate(t *testing.T, router *api.Router, name string, params map[string]any, binary bool, want []int64) []api.DebugSpan {
	t.Helper()
	body := groupedRequestBody(t, router, name, "", nil, binary, params)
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
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != contentType {
		t.Fatalf("response %d %s: %s", response.Code, response.Header().Get("Content-Type"), response.Body)
	}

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
	got := decodeComputedAggregate(t, response.Body.Bytes(), binary, router.Schema.APIs[name].ReturnList)
	if !slices.Equal(got, want) {
		t.Fatalf("result = %v, want %v, SQL: %+v", got, want, queries)
	}
	return queries
}

func decodeComputedAggregate(t *testing.T, body []byte, binary, list bool) []int64 {
	t.Helper()
	if binary {
		decoder := codec.NewDecoder(body)
		var values []int64
		if list {
			values = decoder.ReadIntArray()
		} else {
			values = []int64{decoder.ReadInt()}
		}
		if err := decoder.Finish(); err != nil {
			t.Fatal(err)
		}
		return values
	}
	var envelope struct{ Data json.RawMessage }
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	if list {
		var values []int64
		if err := json.Unmarshal(envelope.Data, &values); err != nil {
			t.Fatal(err)
		}
		return values
	}
	var value int64
	if err := json.Unmarshal(envelope.Data, &value); err != nil {
		t.Fatal(err)
	}
	return []int64{value}
}
`
