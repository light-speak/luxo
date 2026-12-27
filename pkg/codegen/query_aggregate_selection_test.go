package codegen

import "testing"

func TestGeneratedComputedAggregateSelection(t *testing.T) {
	runGeneratedFixture(t, `
model MetricLine @noTime {
  id: Int @id
  ledgerRef: String?
  amount: Int?
  net: Decimal?
}
model MetricLedger @noTime {
  id: Int @id
  ref: String @unique
  lines: [MetricLine] @by(ref -> ledgerRef) @hidden
  val count: Int get @count(lines)
  val total: Int get @sum(lines.amount)
  val minimum: Int get @min(lines.amount)
  val average: Float get @avg(lines.amount)
  val decimalTotal: Decimal get @sum(lines.net)
}
api logicCount(id: Int): Int {
  val ledger = MetricLedger.find(id)
  return ledger.count
}
api loaderCount(id: Int): Int {
  val ledger = MetricLedger.load(id) ?: throw error.NotFound
  return ledger.count
}
api responseLedger(id: Int): MetricLedger { return MetricLedger.find(id) }
type MetricBox { value: MetricLedger }
api repairedBox(id: Int): MetricBox {
  val ledger = MetricLedger.find(id)
  if ledger.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == ledger.ref && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return MetricBox { value: ledger }
}
api repairedLoadedBox(id: Int): MetricBox {
  val ledger = MetricLedger.load(id) ?: throw error.NotFound
  if ledger.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == "overflow" && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return MetricBox { value: ledger }
}
api repairedLoadedLedger(id: Int): MetricLedger {
  val ledger = MetricLedger.load(id) ?: throw error.NotFound
  if ledger.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == "overflow" && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return ledger
}
api repairedLedger(id: Int): MetricLedger {
  val ledger = MetricLedger.find(id)
  if ledger.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == ledger.ref && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return ledger
}
fn ledgerForRepair(id: Int): MetricLedger { return MetricLedger.find(id) }
fn boxForRepair(id: Int): MetricBox { return MetricBox { value: MetricLedger.find(id) } }

api repairedForwardedLedger(id: Int): MetricLedger {
  val ledger = ledgerForRepair(id)
  if ledger.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == "overflow" && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return ledger
}
api repairedWrappedLedger(id: Int): MetricBox {
  val ledger = ledgerForRepair(id)
  if ledger.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == "overflow" && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return MetricBox { value: ledger }
}
api repairedForwardedBox(id: Int): MetricBox {
  val box = boxForRepair(id)
  if box.value.count == 0 { throw error.NotFound }
  val removed = MetricLine.deleteMany(where: it.ledgerRef == "overflow" && it.amount == 6000000000000000000)
  if removed == 0 { throw error.NotFound }
  return box
}
`, computedAggregateSelectionAssertions+typedGroupRequestHelper, StableIDs{ModelFields: map[string]map[string]int{
		"MetricLedger": {"id": 1, "ref": 2, "lines": 3, "count": 4, "total": 5, "minimum": 9, "average": 10, "decimalTotal": 11},
		"MetricLine":   {"id": 1, "ledgerRef": 2, "amount": 3, "net": 4},
		"MetricBox":    {"value": 1},
	}})
}

const computedAggregateSelectionAssertions = `package generated

import (
	"bytes"
	"encoding/json"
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

func TestComputedAggregateSelection(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE metric_ledgers(id bigint PRIMARY KEY, ref text UNIQUE NOT NULL);" +
		"CREATE TABLE metric_lines(id bigint PRIMARY KEY, ledger_ref text, amount bigint, net numeric);" +
		"INSERT INTO metric_ledgers VALUES (1,'overflow'),(2,'valid'),(3,'empty');" +
		"INSERT INTO metric_lines VALUES (1,'overflow',6000000000000000000,NULL),(2,'overflow',6000000000000000000,NULL)," +
		"(3,'valid',-3,123456789012345678.123456789012345678),(4,'valid',NULL,NULL)," +
		"(5,NULL,100,100),(6,'valid',5,0.000000000000000001)",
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

	for _, sample := range []struct{
		api, fields, want string
		id int64
		count, sum, minimum bool
	}{
		{"logicCount", "", "2", 1, true, false, false},
		{"loaderCount", "", "2", 1, true, false, false},
		{"responseLedger", "count", "{\"count\":2}", 1, true, false, false},
		{"responseLedger", "count,minimum", "{\"count\":2,\"minimum\":6000000000000000000}", 1, true, false, true},
		{"responseLedger", "count,total,minimum", "{\"count\":3,\"total\":2,\"minimum\":-3}", 2, true, true, true},
		{"responseLedger", "count,minimum", "{\"count\":0,\"minimum\":0}", 3, true, false, true},
		{"responseLedger", "total", "", 1, false, true, false},
	} {
		for _, mode := range []string{"json", "binary"} {
			t.Run(sample.api+"/"+sample.fields+"/"+sample.want+"/"+mode, func(t *testing.T) {
				response, sql := requestMetricAggregate(t, router, sample.api, sample.fields, sample.id, mode == "binary")
				if sample.want == "" {
					if response.Code == http.StatusOK {
						t.Fatalf("selected overflowing SUM succeeded: %s", response.Body)
					}
				} else {
					if response.Code != http.StatusOK {
						t.Fatalf("unexpected HTTP %d: %s, SQL: %s", response.Code, response.Body, sql)
					}
					if got := metricAggregateData(t, router, sample.api, response.Body.Bytes(), mode == "binary"); got != sample.want {
						t.Fatalf("data = %s, want %s, SQL: %s", got, sample.want, sql)
					}
				}
				if strings.Count(sql, "GROUP BY") != 1 ||
					strings.Contains(sql, "COUNT(*)") != sample.count ||
					strings.Contains(sql, "SUM(\"amount\")") != sample.sum ||
					strings.Contains(sql, "MIN(") != sample.minimum {
					t.Fatalf("unexpected aggregate query: %s", sql)
				}
			})
		}
	}

	for _, repaired := range []struct{ api, fields, want string }{
		{"repairedBox", "value{total}", "{\"value\":{\"total\":5}}"},
		{"repairedLedger", "total", "{\"total\":5}"},
		{"repairedLoadedBox", "value{total}", "{\"value\":{\"total\":5}}"},
		{"repairedLoadedLedger", "total", "{\"total\":5}"},
		{"repairedForwardedLedger", "total", "{\"total\":5}"},
		{"repairedWrappedLedger", "value{total}", "{\"value\":{\"total\":5}}"},
		{"repairedForwardedBox", "value{total}", "{\"value\":{\"total\":5}}"},
		{"repairedBox", "value", ""},
		{"repairedLoadedBox", "value", ""},
	} {
		for _, mode := range []string{"json", "binary"} {
			t.Run(repaired.api+"/"+mode+"/"+repaired.fields, func(t *testing.T) {
				if _, err := pg.Exec(t.Context(), db, "DELETE FROM metric_lines WHERE ledger_ref='overflow';"+
					"INSERT INTO metric_lines VALUES (1,'overflow',6000000000000000000,NULL),(2,'overflow',6000000000000000000,NULL),(7,'overflow',5,NULL)"); err != nil {
					t.Fatal(err)
				}
				response, sql := requestMetricAggregate(t, router, repaired.api, repaired.fields, 1, mode == "binary")
				if response.Code != http.StatusOK {
					t.Fatalf("unexpected HTTP %d: %s, SQL: %s", response.Code, response.Body, sql)
				}
				got := metricAggregateData(t, router, repaired.api, response.Body.Bytes(), mode == "binary")
				if repaired.want == "" {
					var model struct {
						Total int64
						Value *struct{ Total int64 }
					}
					if err := json.Unmarshal([]byte(got), &model); err != nil {
						t.Fatal(err)
					}
					total := model.Total
					if model.Value != nil {
						total = model.Value.Total
					}
					if total != 5 {
						t.Fatalf("data = %s, want total 5, SQL: %s", got, sql)
					}
				} else if got != repaired.want {
					t.Fatalf("data = %s, want %s, SQL: %s", got, repaired.want, sql)
				}
				queries := strings.Split(sql, "\n")
				if len(queries) != 2 || !strings.Contains(queries[0], "COUNT(*)") || strings.Contains(queries[0], "SUM(") ||
					!strings.Contains(queries[1], "SUM(\"amount\")") || strings.Contains(queries[1], "COUNT(*)") != (repaired.want == "") {
					t.Fatalf("expected only the count before mutation and the response aggregates afterward: %s", sql)
				}
			})
		}
	}

	t.Run("partial projection preserves numeric types and unselected values", func(t *testing.T) {
		ledger := &MetricLedger{Ref: "valid", Total: 99, Average: 17}
		rows := []*MetricLedger{ledger}
		fields := []*selection.Field{{Name: "count"}, {Name: "decimalTotal"}}
		if err := resolveMetricLedgerComputedFields(t.Context(), app, rows, fields); err != nil {
			t.Fatal(err)
		}
		if ledger.Count != 3 || ledger.Total != 99 || ledger.Average != 17 ||
			ledger.DecimalTotal.String() != "123456789012345678.123456789012345679" {
			t.Fatalf("unexpected partial model: %+v", ledger)
		}
		if err := resolveMetricLedgerComputedFields(t.Context(), app, rows, nil); err != nil {
			t.Fatal(err)
		}
		if ledger.Count != 3 || ledger.Total != 2 || ledger.Average != 1 || ledger.Minimum != -3 ||
			ledger.DecimalTotal.String() != "123456789012345678.123456789012345679" {
			t.Fatalf("unexpected full model: %+v", ledger)
		}
	})
}

func requestMetricAggregate(t *testing.T, router *api.Router, name, fields string, id int64, binary bool) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var body []byte
	if binary {
		var mask []byte
		if fields != "" {
			selected, err := selection.Parse(fields)
			if err != nil {
				t.Fatal(err)
			}
			model := router.Schema.LookupModel(router.Schema.APIs[name].ReturnType)
			mask, err = schema.SelectToFieldMask(selected, model, router.Schema)
			if err != nil {
				t.Fatal(err)
			}
		}
		var err error
		body, err = api.EncodeBinaryRequest(router.Schema.APIs[name].ID, mask, map[string]any{"id": id}, router.Registry.ParamOrder(name))
		if err != nil {
			t.Fatal(err)
		}
	} else {
		body = groupedRequestBody(t, router, name, fields, nil, false, map[string]any{"id": id})
	}
	ctx, trace := api.WithDebugTrace(t.Context(), name)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/luvia", bytes.NewReader(body))
	if binary {
		request.Header.Set("Content-Type", "application/x-luxo")
		request.Header.Set("X-Luxo-Mode", "binary")
	} else {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var sql []string
	for _, span := range trace.Snapshot().Spans {
		if span.DatabaseResource == "metric_lines" && span.DatabaseOperation == "SELECT" {
			sql = append(sql, span.Statement)
		}
	}
	return response, strings.Join(sql, "\n")
}

func metricAggregateData(t *testing.T, router *api.Router, name string, body []byte, binary bool) string {
	t.Helper()
	if !binary {
		var envelope struct{ Data json.RawMessage }
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatal(err)
		}
		return string(envelope.Data)
	}
	if model := router.Schema.LookupModel(router.Schema.APIs[name].ReturnType); model != nil {
		data, err := schema.BinaryToJSON(nil, body, model, router.Schema)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	decoder := codec.NewDecoder(body)
	data, err := json.Marshal(decoder.ReadInt())
	if err != nil {
		t.Fatal(err)
	}
	if err := decoder.Finish(); err != nil {
		t.Fatal(err)
	}
	return string(data)
}
`
