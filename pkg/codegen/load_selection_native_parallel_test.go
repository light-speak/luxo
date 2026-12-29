package codegen

import (
	"slices"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestGeneratedNativeParallelQueryRuntime(t *testing.T) {
	runGeneratedFixture(t, writebackArticleModels+nativeParallelQueryRuntimeSource, nativeParallelQueryRuntimeAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"Publisher":                {"id": 1, "name": 2},
		"Author":                   {"id": 1, "publisherId": 2, "publisher": 3},
		"Article":                  {"id": 1, "authorId": 2, "author": 3},
		"NativeParallelNode":       {"id": 1, "leftId": 2, "left": 3, "rightId": 4, "right": 5, "authorId": 6, "author": 7},
		"NativeParallelRootHolder": {"id": 1, "node": 2},
	}})
}

func TestProjectionNativeCoveredSiblings(t *testing.T) {
	a, models := nativeTestGraph(1)
	model := models[0]
	model.Fields = append(model.Fields, &ast.FieldDecl{Name: "other", Type: model.Fields[0].Type})
	source := &loadDemand{model: model.Name}
	row := newLoadObject([]loadOrigin{{demand: source}})
	row.origin.nativeIndirect = true
	row.set("next", nil)

	t.Run("unopened slots group separately", func(t *testing.T) {
		right := &ast.MemberExpr{Field: "root"}
		right.SetTypeTag(model.Name)
		other := &ast.MemberExpr{Field: "other"}
		other.SetTypeTag(model.Name)
		first, second := a.nativeInputField(row, right), a.nativeInputField(row, other)
		if len(first) != 1 || len(second) != 1 || first[0].demand != second[0].demand {
			t.Fatal("remaining siblings lost their shared projection")
		}
		branches := source.branches()
		if branches == nil || len(branches.edges) != 1 || !slices.Equal(branches.edges[0].names, []string{"root", "other"}) {
			t.Fatalf("unexpected shared branches: %+v", branches)
		}
	})

	t.Run("earlier native reference opens its original slot", func(t *testing.T) {
		fresh := &loadDemand{model: model.Name}
		owner := newLoadObject([]loadOrigin{{demand: fresh}})
		owner.origin.nativeIndirect = true
		captured := &nativeReference{
			model:   nativeReferenceModel{decl: model, field: model.Fields[0]},
			origins: []loadOrigin{loadObjectOrigin(owner)},
		}
		owner.set("next", nil)
		aliases := a.nativeAliases(captured, model, nil)
		if len(aliases) != 1 {
			t.Fatalf("captured aliases = %d, want one", len(aliases))
		}
		original := aliases[0].demand.object
		if original == nil || len(original.base) != 1 || original.base[0].demand != fresh ||
			!slices.Equal(original.base[0].path, []string{"next"}) || fresh.branches() != nil {
			t.Fatalf("captured slot lost its original path: %+v, branches %+v", original, fresh.branches())
		}
	})
}

const nativeParallelQueryRuntimeSource = `
model NativeParallelNode @noTime {
  id: Int @id
  leftId: Int?
  left: NativeParallelNode? @by(leftId -> id)
  rightId: Int?
  right: NativeParallelNode? @by(rightId -> id)
  authorId: Int?
  author: Author? @by(authorId -> id)
}

fn pickNativeParallelNode(node: NativeParallelNode, right: Boolean): Result<NativeParallelNode?> @native

model NativeParallelRootHolder @noTime {
  id: Int @id
  node: NativeParallelNode? @by(id -> id)
}

fn pickNativeParallelRoot(root: NativeParallelRootHolder): Result<NativeParallelNode?> @native

api nativeIndirectClearLeft(secondRight: Boolean): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  node.left = null
  val child = pickNativeParallelNode(node, secondRight)?
  return child?.author?.publisher?.name ?: "missing"
}

api nativeIndirectClearRight(): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  node.right = null
  val child = pickNativeParallelNode(node, false)?
  return child?.author?.publisher?.name ?: "missing"
}

api nativeIndirectReplaceLeft(): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  node.left = NativeParallelNode.find(id: 6)
  val child = pickNativeParallelNode(node, false)?
  return child?.author?.publisher?.name ?: "missing"
}

api nativeIndirectCaptureLeft(): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  val child = pickNativeParallelNode(node, false)?
  node.left = null
  return child?.author?.publisher?.name ?: "missing"
}

api nativeIndirectOpenedLeft(): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  val before = node.left ?: throw error.NotFound
  if before.id != 4 { throw error.Conflict }
  node.left = null
  val child = pickNativeParallelNode(node, true)?
  return child?.author?.publisher?.name ?: "missing"
}

api nativeIndirectKeepBoth(): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  val child = pickNativeParallelNode(node, true)?
  return child?.author?.publisher?.name ?: "missing"
}

api nativeIndirectClearBoth(): String {
  val root = NativeParallelRootHolder.find(id: 2) ?: throw error.NotFound
  val _ = pickNativeParallelRoot(root)?
  val node = root.node ?: throw error.NotFound
  node.left = null
  node.right = null
  val child = pickNativeParallelNode(node, true)?
  return child?.author?.publisher?.name ?: "missing"
}

api nativeParallelChoiceRuntime(firstRight: Boolean, secondRight: Boolean): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val parent = pickNativeParallelNode(root, firstRight)? ?: throw error.NotFound
  val selected = pickNativeParallelNode(parent, secondRight)? ?: throw error.NotFound
  root.left = null
  root.right = null
  return selected.author?.publisher?.name ?: "missing"
}

api nativeParallelWeakUpdateRuntime(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val parent = pickNativeParallelNode(root, false)? ?: throw error.NotFound
  val selected = pickNativeParallelNode(parent, false)? ?: throw error.NotFound
  val concrete = root.left ?: throw error.NotFound
  val kept = concrete.left ?: throw error.NotFound
  val cleared = concrete.right ?: throw error.NotFound
  if selected.id != kept.id { throw error.Conflict }
  kept.author = Author.find(id: 15)
  cleared.author = null
  if cleared.author != null { throw error.Conflict }
  return kept.author?.publisher?.name ?: "missing"
}

api nativeParallelResponseRuntime(): NativeParallelNode {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val parent = pickNativeParallelNode(root, true)? ?: throw error.NotFound
  val selected = pickNativeParallelNode(parent, false)? ?: throw error.NotFound
  if selected.author?.publisher?.name != "right-left" { throw error.Conflict }
  return root
}

fn readNativeDescendant(node: NativeParallelNode): String {
  val parent = pickNativeParallelNode(node, false)? ?: throw error.NotFound
  val picked = pickNativeParallelNode(parent, true)? ?: throw error.NotFound
  return picked.author?.publisher?.name ?: "missing"
}

api nativeParallelReadOnly(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val parent = pickNativeParallelNode(root, false)? ?: throw error.NotFound
  val picked = pickNativeParallelNode(parent, true)? ?: throw error.NotFound
  return picked.author?.publisher?.name ?: "missing"
}

api nativeParallelReadThroughHelper(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  return readNativeDescendant(root)
}

api nativeParallelReaderNested(): String {
  val root = NativeParallelNode.find(id: 21) ?: throw error.NotFound
  val child = root.left ?: throw error.NotFound
  return readNativeDescendant(child)
}

api nativeParallelHelperWithWrite(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val result = readNativeDescendant(root)
  root.right = null
  return result
}

api nativeParallelReplacedInput(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  root.left = NativeParallelNode.find(id: 3)
  return readNativeDescendant(root)
}

api nativeParallelOpenedInput(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val left = root.left ?: throw error.NotFound
  if left.id != 2 { throw error.Conflict }
  val result = readNativeDescendant(root)
  root.left = null
  return result
}

api nativeParallelNestedInput(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val left = root.left ?: throw error.NotFound
  left.right = NativeParallelNode.find(id: 7)
  return readNativeDescendant(root)
}

fn nativeReaderName(row: NativeParallelNode): String {
  return row.left?.right?.author?.publisher?.name ?: "missing"
}

api nativeParallelCheckedRelation(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  if root.left == null { throw error.NotFound }
  root.right = null
  return "present"
}

api nativeParallelCheckedEmpty(): String {
  val root = NativeParallelNode.find(id: 6) ?: throw error.NotFound
  if root.left != null { throw error.Conflict }
  root.right = null
  return "empty"
}

fn removeNativeLeft(row: NativeParallelNode): NativeParallelNode {
  row.left = null
  return row
}

fn chooseNativeRow(row: NativeParallelNode): String {
  val other = row.right ?: removeNativeLeft(row)
  if other.id < 0 { throw error.NotFound }
  return row.left?.author?.publisher?.name ?: "missing"
}

fn clearNativeLeft(row: NativeParallelNode): Boolean {
  row.left = null
  return true
}

fn keepNativeRow(row: NativeParallelNode): String {
  if row.id < 0 && clearNativeLeft(row) { throw error.NotFound }
  if row.id == 1 || clearNativeLeft(row) {
    return row.left?.author?.publisher?.name ?: "missing"
  }
  return "absent"
}

api nativeParallelElvis(): String {
  val row = NativeParallelNode { id: 1, left: NativeParallelNode.find(id: 5), right: NativeParallelNode { id: 7 } }
  return chooseNativeRow(row)
}

api nativeParallelShortCircuit(): String {
  val row = NativeParallelNode { id: 1, left: NativeParallelNode.find(id: 5) }
  return keepNativeRow(row)
}

api nativeParallelOrdinaryReader(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val left = root.left ?: throw error.NotFound
  left.right = NativeParallelNode.find(id: 7)
  return nativeReaderName(root)
}

api nativeParallelSeparateRuntime(): String {
  val root = NativeParallelNode.find(id: 1) ?: throw error.NotFound
  val parent = pickNativeParallelNode(root, false)? ?: throw error.NotFound
  val selected = pickNativeParallelNode(parent, false)? ?: throw error.NotFound

  val separate = NativeParallelNode.find(id: 11) ?: throw error.NotFound
  val otherParent = pickNativeParallelNode(separate, true)? ?: throw error.NotFound
  val other = pickNativeParallelNode(otherParent, false)? ?: throw error.NotFound
  root.left = null
  separate.right = null
  val publisher = selected.author?.publisher?.name ?: "missing"
  return "${publisher}:${other.id}"
}
`

const nativeParallelQueryRuntimeAssertions = `package generated

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
)

type nativeParallelQueryRuntimeResolver struct{}

func (nativeParallelQueryRuntimeResolver) PickNativeParallelRoot(_ context.Context, root NativeParallelRootHolder) (*NativeParallelNode, error) {
	if root.Id != 2 || root.Node == nil || root.Node.Id != 2 ||
		root.Node.LeftId == nil || *root.Node.LeftId != 4 || root.Node.RightId == nil || *root.Node.RightId != 5 {
		return nil, fmt.Errorf("incomplete root input: %+v", root)
	}
	return root.Node, nil
}

func (nativeParallelQueryRuntimeResolver) PickNativeParallelNode(_ context.Context, node NativeParallelNode, right bool) (*NativeParallelNode, error) {
	if right {
		return node.Right, nil
	}
	return node.Left, nil
}

` + writebackTraceAssertions + `
func TestNativeParallelQueryRuntimeHTTP(t *testing.T) {
	db, err := pg.NewDB(t.Context(), fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	for _, statement := range []string{
		"CREATE TABLE native_parallel_nodes(id bigint PRIMARY KEY, left_id bigint, right_id bigint, author_id bigint)",
		"CREATE TABLE native_parallel_root_holders(id bigint PRIMARY KEY); INSERT INTO native_parallel_root_holders VALUES (2)",
		"INSERT INTO native_parallel_nodes VALUES (1,2,3,NULL),(2,4,5,NULL),(3,6,7,NULL),(4,NULL,NULL,4),(5,NULL,NULL,5),(6,NULL,NULL,6),(7,NULL,NULL,7),(11,12,13,NULL),(12,14,15,NULL),(13,16,17,NULL),(14,NULL,NULL,4),(15,NULL,NULL,5),(16,NULL,NULL,6),(17,NULL,NULL,7),(21,1,NULL,NULL)",
		"CREATE TABLE authors(id bigint PRIMARY KEY, publisher_id bigint); INSERT INTO authors VALUES (4,4),(5,5),(6,6),(7,7),(15,15)",
		"CREATE TABLE publishers(id bigint PRIMARY KEY, name text); INSERT INTO publishers VALUES (4,'left-left'),(5,'left-right'),(6,'right-left'),(7,'right-right'),(15,'replacement')",
	} {
		if _, err := pg.Exec(t.Context(), db, statement); err != nil {
			t.Fatal(err)
		}
	}
	app := NewFromDB(db)
	app.Resolver = nativeParallelQueryRuntimeResolver{}
	app.SetLoaders(NewDefaultLoaders(app, dataloader.DefaultConfig()))
	router := api.NewRouter()
	if err := RegisterSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandlers(router, app); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}

	for _, sample := range []struct {
		name, method, want      string
		firstRight, secondRight bool
	}{
		{"left-left", "nativeParallelChoiceRuntime", "left-left", false, false},
		{"left-right", "nativeParallelChoiceRuntime", "left-right", false, true},
		{"right-left", "nativeParallelChoiceRuntime", "right-left", true, false},
		{"right-right", "nativeParallelChoiceRuntime", "right-right", true, true},
		{"client", "nativeParallelResponseRuntime", "{\"id\":1}", false, false},
		{"client-child", "nativeParallelResponseRuntime", "{\"left\":{\"id\":2}}", false, true},
		{"read-only", "nativeParallelReadOnly", "left-right", false, false},
		{"reader", "nativeParallelReadThroughHelper", "left-right", false, false},
		{"reader-child", "nativeParallelReaderNested", "left-right", false, false},
		{"reader-before-write", "nativeParallelHelperWithWrite", "left-right", false, false},
		{"reader-replaced", "nativeParallelReplacedInput", "right-right", false, false},
		{"reader-opened", "nativeParallelOpenedInput", "left-right", false, false},
		{"reader-nested", "nativeParallelNestedInput", "right-right", false, false},
		{"indirect-clear-left", "nativeIndirectClearLeft", "left-right", false, true},
		{"indirect-read-cleared", "nativeIndirectClearLeft", "missing", false, false},
		{"indirect-clear-right", "nativeIndirectClearRight", "left-left", false, false},
		{"indirect-replace-left", "nativeIndirectReplaceLeft", "right-left", false, false},
		{"indirect-captured-left", "nativeIndirectCaptureLeft", "left-left", false, false},
		{"indirect-opened-left", "nativeIndirectOpenedLeft", "left-right", false, false},
		{"indirect-keep-both", "nativeIndirectKeepBoth", "left-right", false, false},
		{"indirect-clear-both", "nativeIndirectClearBoth", "missing", false, false},
		{"checked-relation", "nativeParallelCheckedRelation", "present", false, false},
		{"checked-empty", "nativeParallelCheckedEmpty", "empty", false, false},
		{"lazy-elvis", "nativeParallelElvis", "left-right", false, false},
		{"lazy-bool", "nativeParallelShortCircuit", "left-right", false, false},
		{"reader-ordinary", "nativeParallelOrdinaryReader", "right-right", false, false},
		{"weak-update", "nativeParallelWeakUpdateRuntime", "replacement", false, false},
		{"separate-queries", "nativeParallelSeparateRuntime", "left-left:16", false, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			document := map[string]any{"$api": sample.method}
			if sample.method == "nativeParallelChoiceRuntime" {
				document["firstRight"], document["secondRight"] = sample.firstRight, sample.secondRight
			} else if sample.method == "nativeIndirectClearLeft" {
				document["secondRight"] = sample.secondRight
			}
			if sample.method == "nativeParallelResponseRuntime" {
				document["$select"] = "id"
				if sample.secondRight {
					document["$select"] = "left{id}"
				}
			}
			body, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			trace := &writebackTrace{}
			request := httptest.NewRequest("POST", "/luvia", bytes.NewReader(body))
			request = request.WithContext(lux.WithDatabaseTraceSink(t.Context(), trace))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			trace.mu.Lock()
			sql := append([]string(nil), trace.statements...)
			trace.mu.Unlock()
			t.Logf("HTTP %d %s; SQL %q", response.Code, response.Body, sql)
			want := sample.want
			if sample.method != "nativeParallelResponseRuntime" {
				want = "\"" + want + "\""
			}
			var result struct{ Data json.RawMessage }
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 || string(result.Data) != want {
				t.Fatalf("wanted HTTP 200 data=%s, got HTTP %d %s (%v)", want, response.Code, response.Body, err)
			}
			switch sample.name {
			case "checked-relation", "reader-ordinary":
				count := 2
				if sample.name == "reader-ordinary" {
					count = 5
				}
				if len(sql) != count || !strings.HasPrefix(sql[1], "SELECT \"id\" FROM ") {
					t.Fatalf("expected only identity for the checked relation, got %q", sql)
				}
			case "indirect-clear-left", "indirect-read-cleared", "indirect-clear-right", "indirect-replace-left", "indirect-captured-left", "indirect-opened-left", "indirect-keep-both", "indirect-clear-both":
				wantPublishers := 1
				if sample.name == "indirect-clear-both" {
					wantPublishers = 0
				} else if sample.name == "indirect-keep-both" || sample.name == "indirect-captured-left" || sample.name == "indirect-replace-left" {
					wantPublishers = 2
				}
				reads := 0
				for _, statement := range sql {
					if strings.Contains(statement, "FROM \"publishers\"") {
						reads++
					}
				}
				if reads != wantPublishers {
					t.Fatalf("publisher queries = %d, want %d: %q", reads, wantPublishers, sql)
				}
			case "checked-empty":
				if len(sql) != 1 {
					t.Fatalf("unexpected queries for a missing relation: %q", sql)
				}
			}
			if sample.method == "nativeParallelSeparateRuntime" {
				assertNativeParallelQueryIsolation(t, sql)
			}
		})
	}
}

func assertNativeParallelQueryIsolation(t *testing.T, sql []string) {
	t.Helper()
	var rootReads int
	var firstPublisher bool
	for _, statement := range sql {
		if strings.Contains(statement, "FROM \"native_parallel_nodes\"") && strings.Contains(statement, "LIMIT") {
			rootReads++
		}
		if strings.Contains(statement, "FROM \"publishers\"") {
			if rootReads != 1 {
				t.Fatalf("publisher demand escaped the first query: %q", sql)
			}
			firstPublisher = true
		}
	}
	if rootReads != 2 || !firstPublisher {
		t.Fatalf("expected two root queries and a publisher read for the first: %q", sql)
	}
}
`
