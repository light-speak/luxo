package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestAutomaticCRUDRejectsUnappliedAPIAuthBeforeGeneration(t *testing.T) {
	result := analyzePermissionFixture(t, `model Task @noTime @crud(only: [create, update]) {
  id: Int @id @auto
  title: String
}
api updateTask(id: Int, title: String): Task @rateLimit(max: 3, window: 1m)
override api createTask(title: String): Task @auth { return Task.create(title: title) }`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	if _, err := CompileWire(result.Files); err != nil {
		t.Fatal(err)
	}
	api := result.Files[0].APIs[0]
	api.Directives = append(api.Directives, &ast.Directive{Name: "auth", Pos: api.Pos})
	if plan, err := CompileWire(result.Files); plan != nil || err == nil || !strings.Contains(err.Error(), "generated CRUD handler") {
		t.Fatalf("wire compilation accepted an unapplied policy: %v", err)
	}
	output, err := Generate(result, "generated", GeneratorConfig{IDs: StableIDs{
		APIs: map[string]int{"createTask": 1, "updateTask": 2},
	}})
	if output != nil || err == nil || !strings.Contains(err.Error(), "generated CRUD handler") ||
		!strings.Contains(err.Error(), "在模型 Task 上声明 @auth，或提供显式 API 实现") {
		t.Fatalf("Go generation accepted an unapplied policy: %v", err)
	}
}

func TestSchemaBudgetCountsOnlyLiveModelRoutes(t *testing.T) {
	result := analyzePermissionFixture(t, `model Purchase @noTime @crud(only: [get, update]) {
  id: Int @id
  units: Int
}
model Invoice @noTime { id: Int @id }
model Parcel @noTime @crud(only: [list]) { id: Int @id }
api getPurchaseByUnits
api listInvoicesById
api listParcels(): [Parcel]
override api getPurchase(id: Int): Purchase { return Purchase.find(id) }`)
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	apis := new(GeneratorContext).collectSchemaAPIs(result, nil)
	if len(apis) != 7 || cap(apis) != len(apis) {
		t.Fatalf("wanted 4 declarations, 1 implicit update and 2 loaders, got len=%d cap=%d", len(apis), cap(apis))
	}
}

func BenchmarkSchemaListCapabilities(b *testing.B) {
	const fields = " @noTime @crud(only: [list]) { id: Int @id label: String @filterable rank: Int @sortable }\n"
	for _, sample := range []struct{ name, model, declaration string }{
		{"generated", "TaskByRegion", ""},
		{"registration", "TaskByRegion", "api listTaskByRegions(): [TaskByRegion] @paginate"},
		{"inferred", "Parcel", "api listParcels(): [Parcel]"},
		{"explicit", "TaskByRegion", "override api listTaskByRegions(): [TaskByRegion] @paginate { TaskByRegion.all() }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			result := analyzePermissionFixture(b, "model "+sample.model+fields+sample.declaration)
			if len(result.Errors) != 0 {
				b.Fatal(result.Errors)
			}
			g := new(GeneratorContext)
			route := "list" + sample.model + "s"
			b.ReportAllocs()
			for b.Loop() {
				count := 0
				for _, api := range g.collectSchemaAPIs(result, nil) {
					if api.name == route {
						count++
					}
				}
				if count != 1 {
					b.Fatalf("expected one %s handler, found %d", route, count)
				}
			}
		})
	}
}

func BenchmarkCompileWireCRUDAuthRoutes(b *testing.B) {
	const models = `model User @noTime @withAuth(stores: [id]) { id: Int @id }
model Task @noTime @crud(only: [list, update]) { id: Int @id title: String }
`
	for _, sample := range []struct{ name, declaration string }{
		{"registration", `api updateTask(id: Int, title: String): Task @rateLimit(max: 3, window: 1m)`},
		{"inferred", `api listTasks(): [Task] @auth(permission: { my.id > 0 })`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			result := analyzePermissionFixture(b, models+sample.declaration)
			if len(result.Errors) != 0 {
				b.Fatal(result.Errors)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := CompileWire(result.Files); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
