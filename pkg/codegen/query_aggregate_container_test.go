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
type Receipt { order: PurchaseBox? previous: Int }
type Cart { items: [PurchaseBox] }
type Store { carts: [Cart] }
type Ticket { entries: [PurchaseListBox] }
type Sides { left: PurchaseBox right: PurchaseBox }
type Candidate { value: Purchase? }

api boxPurchase(): PurchaseBox {
  return PurchaseBox { value: Purchase.find(1) }
}
api boxPurchaseList(): PurchaseListBox {
  return PurchaseListBox { values: Purchase.orderBy(id.asc).all() }
}
api loadBox(): PurchaseBox {
  val row = Purchase.load(1) ?: throw error.NotFound
  return PurchaseBox { value: row }
}
api boxMap(): [PurchaseBox] {
  return Purchase.orderBy(id.asc).all().map { PurchaseBox { value: it } }
}
api sideBySide(): Sides {
  val result = wrapLookup()
  val check = Purchase.find(1)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == check.ref)
  if removed == 0 { throw error.NotFound }
  return Sides { left: result, right: result }
}
api boxAfterDelete(): PurchaseBox {
  val row = Purchase.find(1)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == row.ref)
  if removed == 0 { throw error.NotFound }
  return PurchaseBox { value: row }
}
fn wrapArgument(row: Purchase): PurchaseBox { return PurchaseBox { value: row } }
api pureWrapper(): PurchaseBox { return wrapArgument(Purchase.find(1)) }
api pureLoader(): PurchaseBox {
  val row = Purchase.load(1) ?: throw error.NotFound
  return wrapArgument(row)
}
api unusedLoader(): Candidate {
  val row = Purchase.load(1) ?: throw error.NotFound
  return emptyCandidate(row)
}
fn wrapAgain(row: Purchase): PurchaseBox { return wrapArgument(row: row) }
fn unwrapArgument(input: PurchaseBox): Purchase { return input.value }
fn boxedLoader(): PurchaseBox {
  val row = Purchase.load(1) ?: throw error.NotFound
  return wrapAgain(row)
}
fn wrapRecursive(row: Purchase, n: Int): PurchaseBox {
  if n == 0 { return wrapArgument(row) }
  return wrapRecursive(row, n - 1)
}
fn boxedRead(): PurchaseBox { return wrapArgument(Purchase.find(1)) }
fn receiptOf(row: Purchase): Receipt {
  return Receipt { order: wrapArgument(row), previous: row.total }
}
fn rotate(a: Candidate, b: Candidate, c: Candidate, n: Int): PurchaseBox {
  if n == 0 {
    val row = a.value ?: throw error.NotFound
    return wrapArgument(row)
  }
  return rotate(Candidate { value: b.value }, Candidate { value: c.value }, Candidate { value: a.value }, n - 1)
}
fn emptyCandidate(unused: Purchase): Candidate { return Candidate { value: null } }
api afterReplace(): Candidate {
  val box = emptyCandidate(Purchase.find(1))
  box.value = Purchase.find(2)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "B")
  if removed == 0 { throw error.NotFound }
  return box
}
fn rotateRows(a: Purchase?, b: Purchase?, c: Purchase?, n: Int): PurchaseBox {
  if n == 0 { return wrapArgument(a ?: throw error.NotFound) }
  return rotateRows(b, c, a, n - 1)
}
api afterRowRotation(): PurchaseBox {
  val result = rotateRows(null, null, Purchase.find(1), 2)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return result
}
api afterRotation(): PurchaseBox {
  val result = rotate(Candidate { value: null }, Candidate { value: null }, Candidate { value: Purchase.find(1) }, 2)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return result
}
api afterRecursive(): PurchaseBox {
  val boxed = wrapRecursive(Purchase.find(1), 2)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return boxed
}
api afterBoxedLoad(): PurchaseBox {
  val boxed = boxedLoader()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return boxed
}
api afterUnwrap(): Purchase {
  val box = wrapArgument(Purchase.find(1))
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return unwrapArgument(box)
}
api afterMixedArguments(): [PurchaseBox] {
  val a = wrapArgument(Purchase.find(1))
  val b = wrapArgument(explicitPurchase())
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return [a, b]
}
api localKeyChange(): PurchaseBox {
  val row = Purchase.find(1)
  row.ref = "B"
  return wrapArgument(row)
}
api localKeyReceipt(): Receipt {
  val result = receiptOf(Purchase.find(1))
  val order = result.order ?: throw error.NotFound
  order.value.ref = "B"
  return result
}
api afterArgument(): PurchaseBox {
  val row = Purchase.find(1)
  val boxed = wrapArgument(row)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return boxed
}
api afterArgumentLoad(): PurchaseBox {
  val row = Purchase.load(1) ?: throw error.NotFound
  val boxed = wrapAgain(row)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return boxed
}
api afterArgumentRead(): PurchaseBox {
  val boxed = boxedRead()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return boxed
}
api argumentReceipt(): Receipt {
  val result = receiptOf(Purchase.find(1))
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return result
}
fn wrapLookup(): PurchaseBox { return PurchaseBox { value: Purchase.find(1) } }
api rewrapped(): PurchaseBox {
  val current = wrapLookup()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return PurchaseBox { value: current.value }
}
api manual(): Purchase { return Purchase { id: 99, ref: "manual", total: 42 } }
api manualOrFetched(): PurchaseBox {
  val flag = Purchase.find(1)
  if flag.id == 1 {
    return PurchaseBox { value: Purchase { id: 99, ref: "manual", total: 42 } }
  }
  val row = Purchase.find(2)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == row.ref)
  if removed == 0 { throw error.NotFound }
  return PurchaseBox { value: row }
}
api literalAlias(): Purchase {
  val row = Purchase { id: 99, ref: "manual", total: 42 }
  return row
}
api literalList(): [Purchase] { return [Purchase { id: 99, ref: "manual", total: 42 }] }
fn explicitPurchase(): Purchase {
  return Purchase { id: 99, ref: "A", total: 42 }
}
api mixedRows(): [Purchase] {
  val row = Purchase.find(1)
  val supplied = explicitPurchase()
  return [row, supplied, Purchase { id: 100, ref: "A", total: 0 }]
}
api mixedBoxes(): [PurchaseBox] {
  val row = Purchase.find(1)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return [PurchaseBox { value: row }, PurchaseBox { value: explicitPurchase() }]
}
api manualWhen(): PurchaseBox {
  val row = Purchase.find(1)
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return when {
    removed > 0 -> PurchaseBox { value: explicitPurchase() }
    else -> PurchaseBox { value: row }
  }
}
api materializedList(): [Purchase] { return [Purchase { id: 1, ref: "A" }] }
api nestedBoxes(): Store {
  val rows = Purchase.orderBy(id.asc).all()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return Store { carts: [Cart { items: rows.map { PurchaseBox { value: it } } }] }
}
api listOfLists(): Ticket {
  val rows = Purchase.orderBy(id.asc).all()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return Ticket { entries: [PurchaseListBox { values: rows }] }
}
api afterForward(): PurchaseBox {
  val result = wrapLookup()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return result
}
api afterAlias(): PurchaseListBox {
  val rows = Purchase.orderBy(id.asc).all()
  val alias = rows
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  return PurchaseListBox { values: alias }
}
api listBoxes(): [PurchaseBox] {
  val rows = Purchase.orderBy(id.asc).all()
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  if removed == 0 { throw error.NotFound }
  val boxes = rows.map { PurchaseBox { value: it } }
  return boxes
}
api savedReceipt(): Receipt? {
  val row = Purchase.find(1)
  val previous = row.total
  val removed = PurchaseLine.deleteMany(where: it.purchaseRef == row.ref)
  if removed == 0 { return null }
  return Receipt { order: PurchaseBox { value: row }, previous: previous }
}
`, computedAggregateContainerAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Purchase":        {"id": 1, "ref": 2, "lines": 3, "total": 4},
		"PurchaseLine":    {"id": 1, "purchaseRef": 2, "qty": 3},
		"PurchaseBox":     {"value": 1},
		"PurchaseListBox": {"values": 1},
		"Receipt":         {"order": 1, "previous": 2},
		"Cart":            {"items": 1},
		"Store":           {"carts": 1},
		"Ticket":          {"entries": 1},
		"Sides":           {"left": 1, "right": 2},
		"Candidate":       {"value": 1},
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
	"github.com/light-speak/luxo/pkg/lux/codec"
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
		{"pureWrapper", "value{id}", "{\"value\":{\"id\":1}}", false},
		{"pureWrapper", "value{total}", "{\"value\":{\"total\":7}}", true},
		{"pureLoader", "value{id}", "{\"value\":{\"id\":1}}", false},
		{"pureLoader", "value{total}", "{\"value\":{\"total\":7}}", true},
		{"unusedLoader", "value{id}", "{\"value\":null}", false},
		{"boxPurchase", "value{id,total}", "{\"value\":{\"id\":1,\"total\":7}}", true},
		{"loadBox", "value{id,total}", "{\"value\":{\"id\":1,\"total\":7}}", true},
		{"boxMap", "value{id,total}", "[{\"value\":{\"id\":1,\"total\":7}},{\"value\":{\"id\":2,\"total\":0}}]", true},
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

	for _, after := range []struct {
		name, fields, want string
		sums int
	}{
		{"boxAfterDelete", "value{id}", "{\"value\":{\"id\":1}}", 0},
		{"afterArgument", "value{id}", "{\"value\":{\"id\":1}}", 0},
		{"afterRecursive", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterRotation", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterRowRotation", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterReplace", "value{id,total}", "{\"value\":{\"id\":2,\"total\":0}}", 1},
		{"afterUnwrap", "id,total", "{\"id\":1,\"total\":0}", 1},
		{"afterBoxedLoad", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterMixedArguments", "value{id,total}", "[{\"value\":{\"id\":1,\"total\":0}},{\"value\":{\"id\":99,\"total\":42}}]", 1},
		{"localKeyChange", "value{ref,total}", "{\"value\":{\"ref\":\"B\",\"total\":11}}", 1},
		{"localKeyReceipt", "order{value{ref,total}},previous", "{\"order\":{\"value\":{\"ref\":\"B\",\"total\":11}},\"previous\":7}", 2},
		{"afterArgument", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterArgumentLoad", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterArgumentRead", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"argumentReceipt", "order{value{id,total}},previous", "{\"order\":{\"value\":{\"id\":1,\"total\":0}},\"previous\":7}", 2},
		{"boxAfterDelete", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterForward", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"afterAlias", "values{id,total}", "{\"values\":[{\"id\":1,\"total\":0},{\"id\":2,\"total\":11}]}", 1},
		{"listBoxes", "value{id,total}", "[{\"value\":{\"id\":1,\"total\":0}},{\"value\":{\"id\":2,\"total\":11}}]", 1},
		{"savedReceipt", "order{value{id,total}},previous", "{\"order\":{\"value\":{\"id\":1,\"total\":0}},\"previous\":7}", 2},
		{"savedReceipt", "previous", "{\"previous\":7}", 1},
		{"rewrapped", "value{id,total}", "{\"value\":{\"id\":1,\"total\":0}}", 1},
		{"sideBySide", "left{value{id,total}},right{value{id}}", "{\"left\":{\"value\":{\"id\":1,\"total\":0}},\"right\":{\"value\":{\"id\":1}}}", 1},
		{"manual", "id,total", "{\"id\":99,\"total\":42}", 0},
		{"manualOrFetched", "value{id,total}", "{\"value\":{\"id\":99,\"total\":42}}", 0},
		{"literalAlias", "id,total", "{\"id\":99,\"total\":42}", 0},
		{"literalList", "id,total", "[{\"id\":99,\"total\":42}]", 0},
		{"mixedRows", "id,total", "[{\"id\":1,\"total\":7},{\"id\":99,\"total\":42},{\"id\":100,\"total\":0}]", 1},
		{"mixedBoxes", "value{id,total}", "[{\"value\":{\"id\":1,\"total\":0}},{\"value\":{\"id\":99,\"total\":42}}]", 1},
		{"manualWhen", "value{id,total}", "{\"value\":{\"id\":99,\"total\":42}}", 0},
		{"materializedList", "id,total", "[{\"id\":1,\"total\":7}]", 1},
		{"nestedBoxes", "carts{items{value{id,total}}}", "{\"carts\":[{\"items\":[{\"value\":{\"id\":1,\"total\":0}},{\"value\":{\"id\":2,\"total\":11}}]}]}", 1},
		{"listOfLists", "entries{values{id,total}}", "{\"entries\":[{\"values\":[{\"id\":1,\"total\":0},{\"id\":2,\"total\":11}]}]}", 1},
	} {
	  for _, mode := range []string{"json", "binary"} {
		t.Run(after.name+"/"+mode+"/"+after.fields, func(t *testing.T) {
			if _, err := pg.Exec(t.Context(), db,
				"DELETE FROM purchase_lines; INSERT INTO purchase_lines VALUES (1,'A',7),(2,'B',11)",
			); err != nil {
				t.Fatal(err)
			}
			body, queries := requestPurchaseBox(t, router, after.name, after.fields, mode == "binary")
			if string(body) != after.want {
				t.Fatalf("stale boxed aggregate: %s, SQL: %+v", body, queries)
			}
			sums := 0
			for _, query := range queries {
				if strings.Contains(query.Statement, "DELETE") {
					wantBefore := 0
					if after.name=="savedReceipt" || after.name=="argumentReceipt" { wantBefore=1 }
					if sums != wantBefore {
						t.Fatalf("got %d aggregate reads before the write, want %d: %+v",sums,wantBefore,queries)
					}
				}
				if strings.Contains(query.Statement, "SUM(") { sums++ }
			}
			if sums != after.sums { t.Fatalf("got %d aggregate reads, want %d: %+v", sums, after.sums, queries) }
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
		data := response.Body.Bytes()
		if declaration.ReturnNullable {
			value, null, err := codec.UnwrapNullableRoot(data)
			if err != nil || null { t.Fatalf("expected a present result, got null=%v, err=%v",null,err) }
			data = value
		}
		convert := schema.BinaryToJSON
		if declaration.ReturnList { convert = schema.BinaryListToJSON }
		data, err := convert(nil, data, model, router.Schema)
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
