package codegen

import (
	"slices"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

const aggregateHelperRecursionModels = `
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
`

const aggregateHelperRecursionSource = aggregateHelperRecursionModels + `
type PurchaseBox { value: Purchase }
type Sides { left: PurchaseBox right: PurchaseBox }
fn firstBox(depth: Int): PurchaseBox {
  if depth == 0 { return PurchaseBox { value: Purchase.find(1) } }
  return secondBox(depth - 1)
}
fn secondBox(depth: Int): PurchaseBox { return firstBox(depth) }
api refreshedSides(): Sides {
  val left = firstBox(1)
  val right = secondBox(0)
  PurchaseLine.deleteMany(where: it.purchaseRef == "A")
  return Sides { left: left, right: right }
}
`

func TestAggregateHelperRecursionPaths(t *testing.T) {
	input := analyzePermissionFixture(t, aggregateHelperRecursionSource)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	api := input.Files[0].APIs[0]
	models := inferred.Models(input.Files)
	functions := collectFunctionDeclarations(input)
	c := compiler{generator: defaultGenerator().withModelReferences(input), api: api, models: models, functions: functions}
	queries := aggregateSites(nil).analyzeQueries(api.Body, api.ReturnType, querySources{models: models, functions: functions})
	var first, second *ast.CallExpr
	for expr := range queries {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			continue
		}
		id, ok := call.Func.(*ast.Ident)
		if !ok {
			continue
		}
		switch id.Name {
		case "firstBox":
			first = call
		case "secondBox":
			second = call
		}
	}
	if first == nil || second == nil {
		t.Fatal("missing helper calls in query demand")
	}
	for _, order := range [][]*ast.CallExpr{{first, second}, {second, first}} {
		t.Run(order[0].Func.(*ast.Ident).Name, func(t *testing.T) {
			plan := aggregatePlanner{generationTypes: c.generationTypes(), functions: functions, root: api.ReturnType}
			for _, call := range order {
				plan.collectOne(call, queries[call], true)
			}
			for _, side := range []string{"left", "right"} {
				path := []string{side, "value"}
				if !slices.ContainsFunc(plan.paths, func(item responseAggregate) bool { return slices.Equal(path, item.path) }) {
					t.Errorf("missing response path %v", path)
				}
			}
		})
	}
}

func TestAggregateRecursiveContainerLimit(t *testing.T) {
	fields := []responseAggregateField{
		{typ: &ast.TypeRef{Name: "Shelf"}},
		{typ: &ast.TypeRef{Name: "Item"}},
		{typ: &ast.TypeRef{Name: "Shelf"}},
	}
	if repeatsAggregateContainer("Cart", fields[:2]) || !repeatsAggregateContainer("Cart", fields) {
		t.Fatal("recursive response planning must stop on the repeated nested type")
	}
}

func TestAggregateHelperRecursionTransformedPaths(t *testing.T) {
	input := analyzePermissionFixture(t, aggregateHelperRecursionModels+`
type Pair { left: Purchase? right: Purchase? }
type Link { value: Purchase? next: Link? }
fn firstPair(depth: Int): Pair {
  if depth == 0 { return Pair { left: Purchase.find(1), right: null } }
  val pair = secondPair(depth - 1)
  return Pair { left: null, right: pair.left }
}
fn secondPair(depth: Int): Pair { return firstPair(depth) }
fn firstLink(depth: Int): Link {
  if depth == 0 { return Link { value: Purchase.find(1), next: null } }
  return Link { value: null, next: secondLink(depth - 1) }
}
fn secondLink(depth: Int): Link { return firstLink(depth) }
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	g := defaultGenerator().withModelReferences(input)
	c := compiler{generator: g, models: inferred.Models(input.Files)}
	functions := collectFunctionDeclarations(input)
	plan := aggregatePlanner{generationTypes: c.generationTypes(), functions: functions}
	for _, sample := range []struct {
		first, second string
		paths         []string
	}{
		{"firstPair", "secondPair", []string{"left", "right"}},
		{"firstLink", "secondLink", []string{"value"}},
	} {
		plan.helperPaths(functions[sample.first])
		for _, helper := range []string{sample.first, sample.second} {
			planned := plan.helperPaths(functions[helper])
			var paths []string
			for _, path := range planned {
				if len(path.path) != 1 {
					t.Fatalf("%s expanded path %v", helper, path.path)
				}
				paths = append(paths, path.path[0])
			}
			slices.Sort(paths)
			if !slices.Equal(paths, sample.paths) {
				t.Errorf("%s paths = %v, want %v", helper, paths, sample.paths)
			}
		}
	}
}

func TestGeneratedAggregateHelperRecursion(t *testing.T) {
	runGeneratedFixture(t, aggregateHelperRecursionSource, aggregateHelperRecursionAssertions, StableIDs{
		ModelFields: map[string]map[string]int{
			"Purchase":     {"id": 1, "ref": 2, "lines": 3, "total": 4},
			"PurchaseLine": {"id": 1, "purchaseRef": 2, "qty": 3},
			"PurchaseBox":  {"value": 1},
			"Sides":        {"left": 1, "right": 2},
		},
	})
}

const aggregateHelperRecursionAssertions = `package generated

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

func TestRecursiveHelperRefreshesBothSidesAfterDelete(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil { t.Fatal(err) }
	t.Cleanup(db.Close)
	if _, err := pg.Exec(t.Context(), db,
		"CREATE TABLE purchases(id bigint PRIMARY KEY, ref text UNIQUE NOT NULL);"+
		"CREATE TABLE purchase_lines(id bigint PRIMARY KEY, purchase_ref text NOT NULL, qty bigint NOT NULL);"+
		"INSERT INTO purchases VALUES (1,'A')",
	); err != nil { t.Fatal(err) }

	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
	if err := RegisterHandlers(router, NewFromDB(db)); err != nil { t.Fatal(err) }
	if err := router.Prepare(); err != nil { t.Fatal(err) }

	for _, sample := range []struct {
		fields string
		want string
		queries []string
	}{
		{"left{value{id,total}},right{value{id,total}}",
			"{\"left\":{\"value\":{\"id\":1,\"total\":0}},\"right\":{\"value\":{\"id\":1,\"total\":0}}}",
			[]string{"SELECT:purchases", "SELECT:purchases", "DELETE:purchase_lines", "SELECT:purchase_lines", "SELECT:purchase_lines"}},
		{"left{value{id}},right{value{id}}",
			"{\"left\":{\"value\":{\"id\":1}},\"right\":{\"value\":{\"id\":1}}}",
			[]string{"SELECT:purchases", "SELECT:purchases", "DELETE:purchase_lines"}},
	} {
		t.Run(sample.fields, func(t *testing.T) {
			if _, err := pg.Exec(t.Context(), db, "INSERT INTO purchase_lines VALUES (1,'A',7)"); err != nil { t.Fatal(err) }
			ctx, trace := api.WithDebugTrace(t.Context(), "refreshedSides")
			body := "{\"$api\":\"refreshedSides\",\"$select\":\"" + sample.fields + "\"}"
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/luvia", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), sample.want) {
				t.Fatalf("response %d: %s", response.Code, response.Body)
			}
			snapshot := trace.Snapshot()
			if snapshot.Truncated || snapshot.EncodingFailed { t.Fatal("database trace is incomplete") }
			var queries []string
			for _, span := range snapshot.Spans {
				if span.Name == "database.query" {
					queries = append(queries, span.DatabaseOperation + ":" + span.DatabaseResource)
				}
			}
			if !slices.Equal(queries, sample.queries) {
				t.Fatalf("database operations = %v, want %v", queries, sample.queries)
			}
		})
	}
}
`
