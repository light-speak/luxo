package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func skipHandlerField(field *ast.FieldDecl, enums map[string]bool) bool {
	return inferred.SkipCRUDField(field, nil, field.Type != nil && enums[field.Type.Name])
}

func TestAutomaticCRUDContractIsValidatedBeforeWireAndGoGeneration(t *testing.T) {
	const fixture = `model TaskByRegion @noTime @crud(only: [create, delete]) { id: Int @id @auto title: String }
api createTaskByRegion(title: String): TaskByRegion
api deleteTaskByRegion(id: Int): Int
`
	for _, sample := range []struct {
		name, message string
		change        func([]*ast.ApiDecl)
	}{
		{"unconsumed input", "generated CRUD contract", func(apis []*ast.ApiDecl) {
			apis[0].Params[0].Name = "label"
		}},
		{"unapplied scope", "@scope has no inferred query", func(apis []*ast.ApiDecl) {
			apis[1].Directives = append(apis[1].Directives, &ast.Directive{Name: "scope", Pos: apis[1].Pos})
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			result := analyzePermissionFixture(t, fixture)
			if len(result.Errors) != 0 {
				t.Fatal(result.Errors)
			}
			sample.change(result.Files[0].APIs)
			if plan, err := CompileWire(result.Files); plan != nil || err == nil || !strings.Contains(err.Error(), sample.message) {
				t.Fatalf("wire generation accepted an unusable declaration: %v", err)
			}
			if generated, err := Generate(result, "generated", GeneratorConfig{IDs: StableIDs{
				APIs: map[string]int{"createTaskByRegion": 1, "deleteTaskByRegion": 2},
			}}); generated != nil || err == nil || !strings.Contains(err.Error(), sample.message) {
				t.Fatalf("Go generation accepted an unusable declaration: %v", err)
			}
		})
	}
}

func TestAutomaticCRUDContractKeepsAnIndependentInferredHandler(t *testing.T) {
	local := analyzePermissionFixture(t, `model Parcel @noTime @crud(only: [list]) { id: Int @id }
api listParcels(): [Parcel] @auth
`)
	if len(local.Errors) != 0 {
		t.Fatal(local.Errors)
	}
	if err := validateGeneratedCRUDContracts(local.Files, inferred.Models(local.Files), nil); err != nil {
		t.Fatal("a name-derived declaration has its own handler", err)
	}
	result := analyzePermissionFixture(t, `model Company @noTime @crud(only: [list]) { id: Int @id }
model Companie @noTime @crud(only: [list]) { id: Int @id }
api listCompanies(): [Company]
`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	plan, err := CompileWire(result.Files)
	if err != nil {
		t.Fatal(err)
	}
	method := plan.Catalog.APIs["listCompanies"]
	if method == nil || method.Mode != "page" || method.Result != "[Company]" {
		t.Fatal(method)
	}
}

func TestListQueryCapabilitiesMatchGeneratedHandler(t *testing.T) {
	for _, sample := range []struct {
		name, model, route, declaration, mode string
		usesCRUD                              bool
	}{
		{"generated list", "TaskByRegion", "listTaskByRegions", "", "page", true},
		{"redeclared CRUD list", "TaskByRegion", "listTaskByRegions", `api listTaskByRegions(): [TaskByRegion] @paginate(defaultPageSize: 7)`, "page", true},
		{"plain inferred list", "Parcel", "listParcels", `api listParcels(): [Parcel]`, "page", true},
		{"inferred signature", "Parcel", "listParcels", `api listParcels`, "page", true},
		{"page settings", "Parcel", "listParcels", `api listParcels(): [Parcel] @paginate(defaultPageSize: 7)`, "page", true},
		{"rate limit only", "Parcel", "listParcels", `api listParcels(): [Parcel] @rateLimit(max: 5, window: 1m)`, "page", true},
		{"decorated CRUD list", "Parcel", "listParcels", `api listParcels(): [Parcel] @rateLimit(max: 5, window: 1m) @paginate(defaultPageSize: 7)`, "page", true},
		{"independent inferred list", "Parcel", "listParcels", `api listParcels(): [Parcel] @auth`, "page", false},
		{"independent scoped list", "Parcel", "listParcels", `api listParcels(): [Parcel] @paginate @scope(available)`, "page", false},
		{"independent sorted list", "Parcel", "listParcelsOrderByRank", `api listParcelsOrderByRank(): [Parcel]`, "page", false},
		{"fixed size inferred list", "Parcel", "listTop2Parcels", `api listTop2Parcels`, "unary", false},
		{"custom paginated list", "TaskByRegion", "listTaskByRegions", `override api listTaskByRegions(): [TaskByRegion] @paginate { TaskByRegion.all() }`, "page", false},
		{"custom list without pagination", "TaskByRegion", "listTaskByRegions", `override api listTaskByRegions(): [TaskByRegion] { TaskByRegion.all() }`, "unary", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "enum State { OPEN CLOSED }\nmodel " + sample.model + ` @noTime @crud(only: [list]) {
  id: Int @id
  state: State @filterable
  rank: Int @sortable
  scope available = where(rank > 0)
}
` + sample.declaration
			assertListQueryCapabilities(t, source, sample.model, sample.route, sample.mode, sample.usesCRUD)
		})
	}
}

func assertListQueryCapabilities(t *testing.T, source, model, route, mode string, usesCRUD bool) {
	t.Helper()
	result := analyzePermissionFixture(t, source)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	plan, err := CompileWire(result.Files)
	if err != nil {
		t.Fatal(err)
	}
	method := plan.Catalog.APIs[route]
	if method == nil || method.Mode != mode || method.Result != "["+model+"]" {
		t.Fatalf("unexpected %s contract: %+v", route, method)
	}
	if usesCRUD {
		if strings.Join(method.Filters["state"], ",") != "eq,ne" || strings.Join(method.Sorters, ",") != "rank" {
			t.Errorf("CRUD wire contract lost query controls: %+v", method)
		}
	} else if len(method.Filters) != 0 || len(method.Sorters) != 0 {
		t.Errorf("non-CRUD method advertises query controls: %+v", method)
	}
	ids := completeFixtureAPIIDs(result, StableIDs{ModelFields: map[string]map[string]int{
		model: {"id": 1, "state": 2, "rank": 3},
	}})
	g := mustNewGenerator(t, GeneratorConfig{IDs: ids})
	schema, err := g.BuildSchema(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := schema.APIs[route]
	if api == nil || api.Paginated != (mode == "page") {
		t.Fatalf("unexpected Schema for %s: %+v", route, api)
	}
	if strings.Contains(source, "defaultPageSize: 7") && api.DefaultPageSize != 7 {
		t.Errorf("lost declared page size: %+v", api)
	}
	if (api.Query != nil) != usesCRUD {
		t.Errorf("unexpected query metadata: %+v", api.Query)
	} else if usesCRUD && (len(api.Query.Filters) != 1 || api.Query.Filters[0].Field != "state" ||
		api.Query.Filters[0].Type != "State" || strings.Join(api.Query.Sorters, ",") != "rank") {
		t.Errorf("CRUD Schema lost query controls: %+v", api.Query)
	}
	generated, err := g.Generate(result, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	assertListHandlerControls(t, string(generated.Files["handler.gen.go"]), source, route, usesCRUD)
}

func assertListHandlerControls(t *testing.T, handler, source, route string, usesCRUD bool) {
	t.Helper()
	if strings.Contains(source, "@rateLimit") && !strings.Contains(handler, `router.RequireRateLimit("`+route+`", 5, time.Minute)`) {
		t.Error("redeclared handler lost rate limiting")
	}
	_, handler, _ = strings.Cut(handler, "func handle"+strings.ToUpper(route[:1])+route[1:]+"(")
	handler, _, _ = strings.Cut(handler, "\nfunc ")
	if handler == "" || strings.Contains(handler, "req.Filters") != usesCRUD || strings.Contains(handler, "req.Sorters") != usesCRUD {
		t.Errorf("unexpected handler for %s: %s", route, handler)
	}
}

func TestGeneratedInferredHandlerRejectsProjection(t *testing.T) {
	for _, name := range []string{"listItemsById", "getItemById", "deleteItemById"} {
		t.Run(name, func(t *testing.T) {
			owner := parseStreamEnumSource(t, "origin/shop/items.luxo", `model Item @noTime { id: Int @id }`)
			projector := parseStreamEnumSource(t, "origin/billing/items.luxo", "extend Item { id: Int }\napi "+name)
			wire, err := CompileWire([]*ast.File{owner, projector})
			if err != nil || wire.Catalog.APIs[name] == nil {
				t.Fatalf("projected wire contract unavailable: %v", err)
			}
			sameUnit := buildResult(owner, projector)
			models, apis := collectInferredAPIs(sameUnit)
			if err := validateExecutableInferredQueries(sameUnit, apis, models); err != nil {
				t.Fatalf("storage in the compilation unit should support the query: %v", err)
			}
			ids := StableIDs{
				ModelFields: map[string]map[string]int{"Item": {"id": 1}},
				APIs:        map[string]int{name: 1},
				APIParams:   map[string]map[string]int{name: {"id": 1, "page": 2, "pageSize": 3}},
			}
			generated, err := Generate(buildResult(projector), "generated", GeneratorConfig{IDs: ids})
			if generated != nil || err == nil || !strings.Contains(err.Error(), "cannot query a projection") {
				t.Fatalf("Go generation accepted a projected query: %v", err)
			}
		})
	}
}

func TestGeneratedCRUDPreflightDoesNotAllocateWithoutAnOverride(t *testing.T) {
	for _, sample := range []struct{ name, directive, api string }{
		{"no CRUD", "", "api countParcels"},
		{"disabled operations", "@crud(except: [get, list, create, update, delete, deleteMany])", "api listParcels"},
		{"disjoint CRUD", "@crud", "api listParcelsByTitle"},
		{"unusual plural", "@crud", "api listCompaniesByTitle"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			model := "Parcel"
			if sample.name == "unusual plural" {
				model = "Company"
			}
			source := "model " + model + " @noTime " + sample.directive + " { id: Int @id title: String }\n" + sample.api
			result := analyzePermissionFixture(t, source)
			if len(result.Errors) != 0 {
				t.Fatal(result.Errors)
			}
			models := inferred.Models(result.Files)
			allocations := testing.AllocsPerRun(25, func() {
				if err := validateGeneratedCRUDContracts(result.Files, models, nil); err != nil {
					t.Fatal(err)
				}
			})
			if allocations != 0 {
				t.Fatalf("preflight added %g allocations", allocations)
			}
		})
	}
}
