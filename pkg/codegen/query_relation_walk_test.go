package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

const walkTestModel = `
model Node @noTime {
  id: Int @id
  parentId: Int?
  parent: Node? @by(parentId -> id)
}
fn getSteps(): [Int] { return [1, 2] }
fn getStep(): Int { return 1 }
`

const walkTestSeed = "var row: Node? = Node.find(id: 1)\n"
const walkTestTail = "return row?.id ?: 0"

func relationWalkInput(tb testing.TB, body string) *semantic.Result {
	tb.Helper()
	tokens, lexErrors := lexer.New(walkTestModel+"api walk(steps: [Int]): Int {\n"+body+"\n}", "walk.luxo").Tokenize()
	if len(lexErrors) != 0 {
		tb.Fatal(lexErrors)
	}
	file, parseErrors := parser.New(tokens).Parse("walk.luxo")
	if len(parseErrors) != 0 {
		tb.Fatal(parseErrors)
	}
	input := semantic.Analyze([]*ast.File{file})
	if len(input.Errors) != 0 {
		tb.Fatal(input.Errors)
	}
	return input
}

func TestRelationWalkRequiresProvenIteration(t *testing.T) {
	for _, sample := range []struct {
		name, prefix, collection, body, tail, plan string
	}{
		{"parameter", "", "steps", "row = row?.parent", walkTestTail, "static"},
		{"literal", "", "[1, 2]", "row = row?.parent", walkTestTail, "static"},
		{"immutable list", "val count = [1, 2]\n", "count", "row = row?.parent", walkTestTail, "static"},
		{"unknown collection", "", "getSteps()", "row = row?.parent", walkTestTail, "runtime"},
		{"call inside literal", "", "[getStep()]", "row = row?.parent", walkTestTail, "runtime"},
		{"mutable list", "var count = [1, 2]\n", "count", "row = row?.parent", walkTestTail, "runtime"},
		{"early exit", "", "steps", "if step == 1 { break }\nrow = row?.parent", walkTestTail, "runtime"},
		{"two hops in body", "", "steps", "row = row?.parent?.parent", walkTestTail, "runtime"},
		{"extra cursor use", "", "steps", "row = row?.parent", "val previous = row?.id\n" + walkTestTail, "runtime"},
		{"effectful tail", "", "steps", "row = row?.parent", "return row?.id ?: getStep()", "runtime"},
		{"range", "", "1..2", "row = row?.parent", walkTestTail, "runtime"},
		{"cursor presence guard", "", "steps", "if row == null { break }\nrow = row?.parent", walkTestTail, "runtime"},
		{"guard that reads the cursor", "", "steps", "if row?.id == 1 { break }\nrow = row?.parent", walkTestTail, "runtime"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := sample.prefix + walkTestSeed + "for step in " + sample.collection +
				" {\n" + sample.body + "\n}\n" + sample.tail
			file := relationWalkInput(t, source).Files[0]
			api := file.APIs[0]
			models := map[string]*ast.ModelDecl{"Node": file.Models[0]}
			walk := matchRelationWalk(api.Body, api.Params, models, nil, "")
			var plan string
			if walk.query != nil {
				plan = "static"
				if walk.dynamic {
					plan = "runtime"
				}
			}
			if plan != sample.plan {
				t.Fatalf("planned walk = %q, want %q", plan, sample.plan)
			}
		})
	}
}

func TestRelationWalkIdentityCall(t *testing.T) {
	input := analyzePermissionFixture(t, walkTestModel+`
fn retain(row: Node?): Node? { return row }
fn replace(row: Node?): Node? { return null }
api walk(): Int {
  var row: Node? = Node.find(id: 1)
  for step in 1..2 { row = retain(row: retain(row?.parent)) }
  return row?.id ?: 0
}
api refuse(): Int {
  var row: Node? = Node.find(id: 1)
  for step in 1..2 { row = replace(row?.parent) }
  return row?.id ?: 0
}
`)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	functions := collectFunctionDeclarations(input)
	for _, api := range input.Files[0].APIs {
		walk := matchRelationWalk(api.Body, api.Params, models, functions, "")
		if walk.dynamic != (api.Name == "walk") {
			t.Fatalf("dynamic walk for %s = %v", api.Name, walk.dynamic)
		}
	}
}

// Plan boundaries are checked with semantically analyzed programs. The
// rejected plans remain eligible for the ordinary query projection.
func TestRelationWalkPlanBoundaries(t *testing.T) {
	for _, sample := range []struct {
		name, declarations, prefix, body, tail, result, want string
	}{
		{"unrecognized seed", "fn emptyNode(): Node? { return null }", "var row = emptyNode()", "row = row?.parent", walkTestTail, "Int", ""},
		{"list query", "", "var rows = Node.all()", "rows = rows", "return 0", "Int", ""},
		{"compound scalar assignment", "", "var row = Node.count()", "row += 1", "return row", "Int", ""},
		{"constant return", "", walkTestSeed, "row = row?.parent", "return 7", "Int", "runtime"},
		{"relation return", "", walkTestSeed, "row = row?.parent", "return row?.parent", "Node?", ""},
		{"list fallback", "", "val fallback = [1]\n" + walkTestSeed, "row = row?.parent", "return row?.values ?: fallback", "[Int]", ""},
		{"multiple prefix bindings", "", "val first = 1\nval second = 2\n" + walkTestSeed, "row = row?.parent", walkTestTail, "Int", "runtime"},
		{"nested loop", "", walkTestSeed, "for inner in [step] { if inner > 0 { row = row?.parent } }", walkTestTail, "Int", "runtime"},
		{"nested loop shadows cursor", "", walkTestSeed, "for row in [step] { if row > 0 { break } }\nrow = row?.parent", walkTestTail, "Int", ""},
		{"mutable scalar inside loop", "", walkTestSeed, "var outer = step\nif outer > 0 { row = row?.parent }", walkTestTail, "Int", "runtime"},
		{"local helper with default", "fn passNode(row: Node?, unused: Int = 0): Node? { return row }", walkTestSeed, "row = passNode(row?.parent)", walkTestTail, "Int", ""},
		{"local helper requires a value", "fn passNode(row: Node): Node? { return row }", walkTestSeed, "row = passNode(row?.parent ?: throw error.NotFound)", walkTestTail, "Int", ""},
		{"value loop shadows cursor", "", walkTestSeed, "val values = for row in [step] { row }\nif 1 in values { row = row?.parent }", walkTestTail, "Int", ""},
		{"nested value writes cursor", "", walkTestSeed, "val value = when { step > 0 -> { row = row?.parent 1 } else -> 0 }\nif value > 0 { row = row?.parent }", walkTestTail, "Int", ""},
		{"nested value declares local", "", walkTestSeed, "val value = when { step > 0 -> { val count = step count } else -> 0 }\nif value > 0 { row = row?.parent }", walkTestTail, "Int", "runtime"},
		{"nested value contains a loop", "", walkTestSeed, "val value = when { step > 0 -> { for other in [step] { if other > 1 { break } } 1 } else -> 0 }\nif value > 0 { row = row?.parent }", walkTestTail, "Int", "runtime"},
		{"transaction captures cursor", "", walkTestSeed, "val value = transaction { row?.id ?: 0 }\nif value > 0 { row = row?.parent }", walkTestTail, "Int", ""},
		{"left null relates to right", "", walkTestSeed, "if null == row?.parent { break }\nrow = row?.parent", walkTestTail, "Int", "runtime"},
		{"list read cannot be proven", "", walkTestSeed, "val values = row?.values\nif values == null { break }\nrow = row?.parent", walkTestTail, "Int", ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := fmt.Sprintf("%s\napi walk(): %s {\n%s\nfor step in [1, 2] {\n%s\n}\n%s\n}", sample.declarations, sample.result, sample.prefix, sample.body, sample.tail)
			assertRelationWalkPlan(t, source, sample.want)
		})
	}
}

func TestRelationWalkPlanPrerequisites(t *testing.T) {
	t.Run("implicit response", func(t *testing.T) {
		assertRelationWalkPlan(t, `
api walk(): Int {
  var row: Node? = Node.find(id: 1)
  for step in [1, 2] { row = row?.parent }
  row?.id ?: 0
}
`, "")
	})
	t.Run("no cursor loop", func(t *testing.T) {
		assertRelationWalkPlan(t, `
api walk(): Int {
  val row = Node.find(id: 1)
  val id = row?.id ?: 0
  return id
}
`, "")
	})
}

const relationWalkBoundaryModels = `
model Node @noTime {
  id: Int @id
  parentId: Int?
  parent: Node? @by(parentId -> id)
  strictParentId: Int
  strictParent: Node @by(strictParentId -> id)
  values: [Int]
}
fn getStep(): Int { return 1 }
fn makeQueue(): Channel<Node?> { val queue: Channel<Node?> = Channel(1) return queue }
fn seedQueue(queue: Channel<Node?>): Int { queue <- Node.find(id: 1) return 1 }
fn checkQueue(queue: Channel<Node?>): Boolean { return false }
`

func assertRelationWalkPlan(t *testing.T, source, want string) {
	t.Helper()
	input := analyzePermissionFixture(t, relationWalkBoundaryModels+source)
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	models, _ := collectInferredAPIs(input)
	api := input.Files[0].APIs[0]
	walk := matchRelationWalk(api.Body, api.Params, models, collectFunctionDeclarations(input), api.ReturnType.Name)
	var got string
	if walk.query != nil {
		got = "static"
		if walk.dynamic {
			got = "runtime"
		}
	}
	if got != want {
		t.Fatalf("planned walk = %q, want %q", got, want)
	}
}

func TestRelationWalkChannelPlanBoundaries(t *testing.T) {
	const queue = "val queue = Channel<Node?>(1)"
	const seed = "queue <- Node.find(id: 1)"
	const send = "queue <- row?.parent"
	const receive = "val row = <-queue"
	for _, sample := range []struct {
		name, constructor, seed, guard, send, want string
	}{
		{"plain", queue, seed, "", send, "runtime"},
		{"mutable queue", "var queue = Channel<Node?>(1)", seed, "", send, ""},
		{"local constructor", "val queue = makeQueue()", seed, "", send, ""},
		{"dynamic capacity", "val queue = Channel<Node?>(getStep())", seed, "", send, ""},
		{"indirect seeding", queue, "seedQueue(queue)", "", send, ""},
		{"seed is a value", queue, "queue <- null", "", send, ""},
		{"send not derived from receive", queue, seed, "", "queue <- Node.find(id: 1)", ""},
		{"ordinary statement before receive", queue, seed, "getStep()", send, ""},
		{"guard uses queue", queue, seed, "if checkQueue(queue) { break }", send, ""},
		{"guard returns", queue, seed, "if step == 1 { return 0 }", send, ""},
		{"stored relation is required", queue, seed, "", "queue <- row?.strictParent", ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := fmt.Sprintf("api walk(): Int {\n%s\n%s\nfor step in 1..2 {\n%s\n%s\n%s\n}\n%s\n%s\n}", sample.constructor, sample.seed, sample.guard, receive, sample.send, receive, walkTestTail)
			assertRelationWalkPlan(t, source, sample.want)
		})
	}
}

func TestRelationWalkDefensiveInputs(t *testing.T) {
	var analysis relationWalkReadAnalysis
	analysis.block(nil)
	if analysis.invalid || runtimeRelationWalkCollection(nil, "row") {
		t.Fatal("missing AST nodes must leave ordinary projection available")
	}

	model := &ast.ModelDecl{Name: "Node"}
	c := compiler{generator: defaultGenerator(), models: map[string]*ast.ModelDecl{model.Name: model}}
	demand := &loadDemand{model: model.Name, paths: [][]string{{"id"}}}
	walk := relationWalk{reads: relationWalkReads{reads: []relationWalkRead{{path: []string{"unbound"}}}}}
	if c.planRuntimeRelationWalk(walk, demand) || c.relationWalk != nil ||
		len(demand.paths) != 1 || strings.Join(demand.paths[0], ".") != "id" {
		t.Fatal("a missing relation key must preserve the original projection")
	}

	member := &ast.MemberExpr{Object: &ast.Ident{Name: "row"}, Field: "parent"}
	plan := runtimeRelationWalk{reads: map[*ast.MemberExpr]runtimeRelationRead{member: {}}}
	if !plan.hasRead(&ast.ListExpr{Items: []ast.Expr{member}}) ||
		plan.hasRead(&ast.MemberExpr{Object: member.Object, Field: member.Field}) {
		t.Fatal("only the planned expression may introduce a relation lookup")
	}
}

func TestGeneratedRecursiveRelationWalkCoverage(t *testing.T) {
	models := strings.Replace(loopChannelRelations, "  parent: CarrierNode? @by(parentId -> id)", `  parent: CarrierNode? @by(parentId -> id)
  authorId: Int?
  author: CarrierAuthor? @by(authorId -> id)`, 1)
	runChannelProjectionFixture(t, "Coverage", models+`
api walkResponseWithMultipleReads(): CarrierNode? {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1] {
    if row?.author?.publisher?.name == "unexpected" { break }
    if row?.parent?.name == "two" { break }
    row = row?.parent
  }
  return row
}
api walkOrderedPresence(): Int {
  var found = 0
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in [1] {
    if row != null {
      val parents = [false, row.parent != null]
      if true in parents { found = 1 }
    }
    row = row?.parent
  }
  return found
}
fn renameCoverageParent(): String? {
  CarrierNode.where(id: 2).update(name: "after")
  return null
}
api walkScalarTailFallback(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 1..2 { row = row?.parent?.parent }
  return row?.name ?: renameCoverageParent() ?: "missing"
}
fn renameCoverageSecondParent(): String? {
  CarrierNode.where(id: 3).update(name: "updated")
  return null
}
fn renameCoverageFourth(): Int {
  CarrierNode.where(id: 4).update(name: "renamed")
  return 1
}
api walkReturnAfterBindingWrite(): CarrierNode? {
  var row: CarrierNode? = CarrierNode.find(id: 3)
  for step in 2..1 { row = row?.parent }
  val _ = renameCoverageFourth()
  return row
}
api walkBindingUpdatedFourth(): String {
  return CarrierNode.find(id: 4)?.name ?: "missing"
}
api walkTailBindingBeforeRead(): String {
  var row: CarrierNode? = CarrierNode.find(id: 2)
  for step in 2..1 { row = row?.parent }
  val fallback = renameCoverageSecondParent()
  val observed = row?.parent?.name
  return observed ?: fallback ?: "missing"
}
api walkTailAfterWrite(): String {
  var row: CarrierNode? = CarrierNode.find(id: 1)
  for step in 2..1 { row = row?.parent }
  return renameCoverageParent() ?: row?.parent?.name ?: "missing"
}
api walkReadUpdatedParent(): String {
  return CarrierNode.find(id: 2)?.name ?: "missing"
}
`, `{
  {"walkResponseWithMultipleReads", "parent{name}", "{\"parent\":{\"name\":\"two\"}}", 0, 0, 2},
  {"walkOrderedPresence", "", "1", 0, 0, 2},
  {"walkScalarTailFallback", "", "\"five\"", 0, 0, 5},
  {"walkReturnAfterBindingWrite", "parent{name}", "{\"parent\":{\"name\":\"four\"}}", 0, 0, 5},
  {"walkBindingUpdatedFourth", "", "\"renamed\"", 0, 0, 1},
  {"walkTailBindingBeforeRead", "", "\"three\"", 0, 0, 5},
  {"walkTailAfterWrite", "", "\"two\"", 0, 0, 4},
  {"walkReadUpdatedParent", "", "\"after\"", 0, 0, 1},
}`)
}

func BenchmarkGenerateRecursiveRelationWalk(b *testing.B) {
	input := relationWalkInput(b, `
val queue = Channel<Node?>(1)
queue <- Node.find(id: 1)
for step in steps {
  val row = <-queue
  queue <- row?.parent
}
val row = <-queue
return row?.id ?: 0
`)
	ids := completeFixtureAPIIDs(input, StableIDs{ModelFields: map[string]map[string]int{
		"Node": {"id": 1, "parentId": 2, "parent": 3},
	}})
	generator := mustNewGenerator(b, GeneratorConfig{IDs: ids})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := generator.Generate(input, "generated", nil); err != nil {
			b.Fatal(err)
		}
	}
}
