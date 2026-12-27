package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const crudAPIAuthModels = `model User @noTime @withAuth(stores: [id, canWrite]) {
  id: Int @id
  canWrite: Boolean
}
model Task @noTime @crud(only: [create, update, list]) {
  id: Int @id @auto
  title: String
}
`

func TestAutomaticCRUDRejectsUnappliedAPIAuth(t *testing.T) {
	for _, declaration := range []string{
		`api createTask(title: String): Task @auth`,
		`api createTask(title: String): Task @auth(subject: User)`,
		`api createTask(title: String): Task @auth(role: "editor")`,
		`api updateTask(id: Int, title: String): Task @auth(own: id)`,
		`override api updateTask(id: Int, title: String): Task @auth(permission: { my.canWrite })`,
	} {
		t.Run(declaration, func(t *testing.T) {
			result := analyze(t, crudAPIAuthModels+declaration)
			expectError(t, result, "generated CRUD handler")
			expectError(t, result, "在模型 Task 上声明 @auth，或提供显式 API 实现")
			if len(result.Errors) != 1 || result.Errors[0].Pos.Line != 9 {
				t.Fatalf("expected one diagnostic at the API directive: %v", result.Errors)
			}
		})
	}
}

func TestAutomaticCRUDAuthPreservesSupportedRoutes(t *testing.T) {
	for _, declaration := range []string{
		`api createTask(title: String): Task @rateLimit(max: 3, window: 1m)`,
		`api updateTask(id: Int, title: String): Task @rateLimit(max: 3, window: 1m)`,
		`api listTasks(): [Task] @auth(permission: { my.canWrite })`,
		`api updateTask(id: Int, title: String): Task @auth(permission: { my.canWrite }) @native`,
		`api updateTask(): Int @stream @native @auth(permission: { my.canWrite })`,
		`override api createTask(title: String): Task @auth { return Task.create(title: title) }`,
	} {
		t.Run(declaration, func(t *testing.T) {
			expectNoErrors(t, analyze(t, crudAPIAuthModels+declaration))
		})
	}
	modelPolicy := strings.Replace(crudAPIAuthModels, "@crud(only: [create, update, list])",
		"@crud(only: [create, update, list]) @auth(permission: { my.canWrite })", 1)
	expectNoErrors(t, analyze(t, modelPolicy))
	expectError(t, analyze(t, modelPolicy+`api updateTask(id: Int, title: String): Task @auth`), "generated CRUD handler")
}

func TestAutomaticCRUDAuthChecksOnlyEnabledOperations(t *testing.T) {
	models := strings.Replace(crudAPIAuthModels, "[create, update, list]", "[create, list]", 1)
	expectNoErrors(t, analyze(t, models+`api updateTask(id: Int, title: String): Task @auth`))
}

func TestAutomaticCRUDAuthChecksOtherGeneratedRoutes(t *testing.T) {
	const model = `model TaskByRegion @noTime @crud { id: Int @id }`
	for _, declaration := range []string{
		`api getTaskByRegion(id: Int): TaskByRegion @auth`,
		`api listTaskByRegions(): [TaskByRegion] @auth`,
		`api deleteTaskByRegion(id: Int): Int @auth`,
		`api deleteTaskByRegions(): Int @auth`,
	} {
		t.Run(declaration, func(t *testing.T) {
			expectError(t, analyze(t, model+"\n"+declaration), "generated CRUD handler")
		})
	}
}

func TestAutomaticCRUDAuthRespectsOwningService(t *testing.T) {
	const models = `model Task @noTime @crud(only: [update]) { id: Int @id }`
	const api = `api updateTask(id: Int): Int @auth`
	model := parseFileWithName(t, models, "origin/tasks/model.luxo")
	local := parseFileWithName(t, api, "origin/tasks/api.luxo")
	expectError(t, analyzeModules(t, []*ast.File{model, local}), "generated CRUD handler")
	remote := parseFileWithName(t, api, "origin/other/api.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{model, remote}))
}

func TestAutomaticCRUDAuthChecksTheLocalInferredCatalog(t *testing.T) {
	foreign := parseFileWithName(t, `model Task @noTime { id: Int @id region: Int }`, "origin/remote/model.luxo")
	local := parseFileWithName(t, `model TaskByRegion @noTime @crud(only: [delete]) { id: Int @id }`, "origin/local/model.luxo")
	api := parseFileWithName(t, `api deleteTaskByRegion(id: Int): Int @auth`, "origin/local/api.luxo")
	expectError(t, analyzeModules(t, []*ast.File{foreign, local, api}), "generated CRUD handler")
}

func TestAutomaticCRUDAuthAcceptsTheLocalInferredHandler(t *testing.T) {
	foreign := parseFileWithName(t, `model Tasks @noTime { id: Int @id }`, "origin/remote/model.luxo")
	local := parseFileWithName(t, `model Task @noTime @crud(only: [list]) { id: Int @id }`, "origin/local/model.luxo")
	api := parseFileWithName(t, `api listTasks @auth`, "origin/local/api.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{foreign, local, api}))
	expectNoErrors(t, analyzeModules(t, []*ast.File{local, api}))
}

func BenchmarkAnalyzeCRUDAuthRoutes(b *testing.B) {
	for _, sample := range []struct{ name, declaration string }{
		{"registration", `api updateTask(id: Int, title: String): Task @rateLimit(max: 3, window: 1m)`},
		{"inferred", `api listTasks(): [Task] @auth(permission: { my.canWrite })`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			files := []*ast.File{parseFile(b, crudAPIAuthModels+sample.declaration)}
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze(files); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}
