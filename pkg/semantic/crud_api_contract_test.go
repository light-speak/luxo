package semantic

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const crudContractModel = `model TaskByRegion @noTime @crud {
  key: UUID @id
  title: String @minLength(3)
  note: String?
  published: Boolean = false
  rank: Int = 2 @immutable
  secret: String? @internal
}
`

func TestAutomaticCRUDRejectsUnusableDeclaredContract(t *testing.T) {
	for _, sample := range []struct{ declaration, problem string }{
		{`api createTaskByRegion(key: UUID, label: String): TaskByRegion`, "parameter 'label'"},
		{`api createTaskByRegion(key: UUID): TaskByRegion`, "required parameter 'title'"},
		{`api createTaskByRegion(key: UUID, title: String, secret: String): TaskByRegion`, "parameter 'secret'"},
		{`api createTaskByRegion(key: UUID, title: String, published: Boolean = true): TaskByRegion`, "default for 'published'"},
		{`api updateTaskByRegion(id: UUID, title: String): Boolean`, "return type"},
		{`api updateTaskByRegion(id: UUID, title: String = "override"): TaskByRegion`, "default for 'title'"},
		{`api updateTaskByRegion(id: UUID, rank: Int): TaskByRegion`, "parameter 'rank'"},
		{`api updateTaskByRegion(id: UUID, title: String?): TaskByRegion`, "type of 'title'"},
		{`api updateTaskByRegion(id: UUID, note: String): TaskByRegion`, "type of 'note'"},
		{`api deleteTaskByRegion(id: Int): Int`, "type of 'id'"},
		{`api deleteTaskByRegions(ids: [UUID], region: Int): Int`, "parameter 'region'"},
		{`api listTaskByRegions(): [TaskByRegion]`, "pagination"},
	} {
		t.Run(sample.declaration, func(t *testing.T) {
			result := analyze(t, crudContractModel+sample.declaration)
			expectError(t, result, "generated CRUD contract")
			expectError(t, result, sample.problem)
		})
	}
}

func TestAutomaticCRUDPreservesImplementableDeclaredContract(t *testing.T) {
	for _, declaration := range []string{
		`api createTaskByRegion(key: UUID, title: String): TaskByRegion @rateLimit(max: 3, window: 1m)`,
		`api createTaskByRegion(key: UUID, title: String, note: String?, published: Boolean = false, rank: Int = 2): TaskByRegion`,
		`api updateTaskByRegion(id: UUID): TaskByRegion`,
		`api updateTaskByRegion(id: UUID, title: String, note: String?): TaskByRegion @rateLimit(max: 3, window: 1m)`,
		`api listTaskByRegions(): [TaskByRegion] @paginate(defaultPageSize: 7)`,
		`api deleteTaskByRegion(id: UUID): Int`,
		`api deleteTaskByRegions(ids: [UUID]): Int`,
	} {
		t.Run(declaration, func(t *testing.T) {
			expectNoErrors(t, analyze(t, crudContractModel+declaration))
		})
	}
}

func TestAutomaticCRUDCannotSilentlyIgnoreCachePolicy(t *testing.T) {
	const policy = ` @cache(policy: "preview")`
	expectError(t, analyzeCached(t, crudContractModel+`api listTaskByRegions(): [TaskByRegion] @paginate`+policy), "generated CRUD handler")
	expectNoErrors(t, analyzeCached(t, `model Parcel @noTime @crud { id: Int @id }
api listParcels(): [Parcel] @paginate`+policy))
}

func TestAutomaticCRUDMatchesDefaultValues(t *testing.T) {
	const models = `model Config @noTime @crud(only: [create]) {
  id: Int @id @auto
  timeout: Duration = 1d
  offset: Float = -0.0
}
`
	expectNoErrors(t, analyze(t, models+`api createConfig(timeout: Duration = 24h, offset: Float = -0.0): Config`))
	expectError(t, analyze(t, models+`api createConfig(timeout: Duration = 24h, offset: Float = 0.0): Config`), "default for 'offset'")
}

func TestBodylessScopeBindsOnlyToAnActualLocalQuery(t *testing.T) {
	remote := parseFileWithName(t, `model Task @noTime {
  id: Int @id
  region: Int
  published: Boolean
  scope publishedOnly = where(it.published == true)
}`, "origin/remote/model.luxo")
	local := parseFileWithName(t, `model TaskByRegion @noTime @crud(only: [delete]) {
  id: Int @id
  published: Boolean
  scope publishedOnly = where(it.published == true)
}`, "origin/local/model.luxo")
	api := parseFileWithName(t, `api deleteTaskByRegion(id: Int): Int @scope(publishedOnly)`, "origin/local/api.luxo")
	expectError(t, analyzeModules(t, []*ast.File{remote, local, api}), "@scope has no inferred query")
}

func TestBodylessLocalQueryIgnoresUnrelatedModelWithItsPluralName(t *testing.T) {
	remote := parseFileWithName(t, `model Tasks @noTime { id: Int @id }`, "origin/remote/model.luxo")
	local := parseFileWithName(t, `model Task @noTime @crud(only: [list]) {
  id: Int @id
  published: Boolean
  scope publishedOnly = where(it.published == true)
}`, "origin/local/model.luxo")
	api := parseFileWithName(t, `api listTasks(): [Task] @scope(publishedOnly)`, "origin/local/api.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{remote, local, api}))
}

func TestBodylessLocalQueryRetainsFieldsInheritedFromCommon(t *testing.T) {
	common := parseFileWithName(t, `interface Ranked { rank: Int }`, "origin/common/rank.luxo")
	local := parseFileWithName(t, `model Item : Ranked @noTime { id: Int @id }
api listItemsOrderByRank(): [Item]`, "origin/local/model.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{common, local}))
}

func TestSingleServiceInferredCatalogDoesNotAllocate(t *testing.T) {
	for _, directive := range []string{"", " @crud"} {
		model := parseFileWithName(t, "model Parcel @noTime"+directive+" { id: Int @id }", "origin/tasks/models.luxo")
		api := parseFileWithName(t, "api countParcels", "origin/tasks/api.luxo")
		files := []*ast.File{model, api}
		analyzer := newAnalyzer()
		analyzer.moduleMap = BuildFileModuleMap(files)
		allocations := testing.AllocsPerRun(25, func() {
			analyzer.validateInferredParameters(files, false)
		})
		if len(analyzer.errors) != 0 || allocations != 0 {
			t.Fatalf("single-service inference with %q: %g allocations, errors %v", directive, allocations, analyzer.errors)
		}
	}
}

func TestInferredAPIRequiresStorageInItsService(t *testing.T) {
	const model = `model Item @noTime { id: Int @id title: String }`
	const projection = "extend Item { id: Int }\n"
	for _, sample := range []struct {
		name, owner, declaration, problem string
		standalone                        bool
	}{
		{"list", "shop", "api listItemsById(id: Int): [Item]", "cannot query a projection", false},
		{"get", "shop", "api getItemById", "cannot query a projection", false},
		{"unfiltered count", "shop", "api countItems", "cannot query a projection", false},
		{"exists", "shop", "api existsItemById", "cannot query a projection", false},
		{"delete", "shop", "api deleteItemById", "cannot query a projection", false},
		{"common model", "common", "api getItemById", "cannot query a projection", false},
		{"unowned projection", "", "api getItemById", "cannot query a projection", false},
		{"unprojected field", "shop", "api getItemByTitle", "unknown field 'title'", false},
		{"same service", "billing", "api getItemByTitle", "", false},
		{"single compilation unit", "shop", "api getItemByTitle", "", true},
		{"explicit load", "shop", "api getItemById(id: Int): Item? { return Item.load(id) }", "", false},
		{"service implementation", "shop", "fn getItemById(id: Int): Item? @service { return Item.load(id) }", "", false},
		{"native implementation", "shop", "api getItemById(id: Int): Item @native", "", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			files := []*ast.File{parseFileWithName(t, projection+sample.declaration, "origin/billing/api.luxo")}
			if sample.owner != "" {
				files = append(files, parseFileWithName(t, model, "origin/"+sample.owner+"/model.luxo"))
			}
			var result *Result
			if sample.standalone {
				result = Analyze(files)
			} else {
				result = AnalyzeModules(files)
			}
			if sample.problem == "" {
				expectNoErrors(t, result)
				return
			}
			expectError(t, result, sample.problem)
		})
	}
}
