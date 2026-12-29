package codegen

import (
	"slices"
	"strconv"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestProjectionAwaitRepeatedAliases(t *testing.T) {
	a := loadDemandAnalysis{objectStorage: true, storageWrites: true, controlDepth: 1}
	target := newLoadObject(nil)
	base := []loadOrigin{loadObjectOrigin(target)}
	from, other := newLoadObject(nil), newLoadObject(nil)
	member := &ast.MemberExpr{Field: "article"}
	member.SetTypeTag("Article")
	member.SetNullable(true)
	stmt := &ast.AssignStmt{Target: member, Value: member, Op: "="}
	target.set("article", []loadOrigin{loadObjectOrigin(from), loadObjectOrigin(other)})
	for range 16 {
		values := a.objectField(target, member)
		if !a.assignObject(base, member, values, stmt) {
			t.Fatal("assignment was not tracked")
		}
		stored := target.fields["article"]
		if len(stored) != 2 || stored[0].demand.object != from || stored[1].demand.object != other {
			t.Fatalf("duplicated or lost aliases in shared slot: %d", len(stored))
		}
	}
}

func TestProjectionAwaitStorageOwners(t *testing.T) {
	var a loadDemandAnalysis
	if result := a.discardAwait(nil, true); result != nil || a.controlDepth != 0 || len(a.scopes) != 0 {
		t.Fatal("an empty task must not create a scope")
	}
	tasks := &loadAwaitTasks{active: 1, body: &ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{}}}}
	object := newLoadObject(nil)
	site := loadWriteSite{statement: &ast.AssignStmt{Target: &ast.Ident{Name: "local"}}}
	tasks.recordField(object, site, []loadOrigin{loadObjectOrigin(object)})
	if len(tasks.slots) != 0 {
		t.Fatal("a local binding is not a shared object field")
	}
	group := &loadRepetition{await: tasks, replaying: true}
	a.writebacks = &loadWritebacks{calls: &writebackCalls{}, loops: []loadWritebackLoop{{repeated: group}}}
	if !a.replayLoopInAwait() {
		t.Fatal("a task's callee must recover its own loop inputs")
	}
	a.writebacks.calls.replaying = true
	if a.replayLoopInAwait() {
		t.Fatal("a recursive replay must not restart the task's loop")
	}
	a.writebacks.calls.replaying = false
	group.replaying = false
	if a.replayLoopInAwait() {
		t.Fatal("a first pass must not be treated as a replay")
	}
}

func TestProjectionAwaitNestedPassBound(t *testing.T) {
	const depth = 24
	a := loadDemandAnalysis{objectStorage: true, storageWrites: true}
	a.scopes = []map[string][]loadOrigin{{}}
	var bodies [depth]ast.Block
	var writes [depth]ast.AssignStmt
	for i := range bodies {
		bodies[i].Stmts = []ast.Stmt{&ast.ExprStmt{}, &ast.ExprStmt{}}
	}
	var calls int
	source := []loadOrigin{{demand: &loadDemand{model: "Article"}}}
	var visit func(int)
	visit = func(i int) {
		a.awaitFlow(&bodies[i], nil, func(_ map[string][]loadOrigin) []loadOrigin {
			calls++
			if calls > depth*2 {
				t.Fatal("nested tasks multiplied analysis passes")
			}
			if i+1 < depth {
				visit(i + 1)
			}
			a.recordRepeatedWrite(nil, &writes[i], 0, source)
			return nil
		})
	}
	visit(0)
	if calls != depth*2 || a.repeated != nil {
		t.Fatalf("expected one initial pass and one replay, got %d visits", calls)
	}
}

func TestProjectionAwaitMergePaths(t *testing.T) {
	d := &loadDemand{model: "Article"}
	left := loadOrigin{demand: d, path: []string{"author"}}
	right := loadOrigin{demand: d, path: []string{"editor"}}
	original := []loadOrigin{left, {}}
	merged := mergeLoadOrigins(original[:1], []loadOrigin{left, right, right})
	if len(merged) != 2 || !slices.Equal(merged[1].path, right.path) || original[1].demand != nil {
		t.Fatalf("merging paths mutated input or changed their identity: %v", merged)
	}
}

func TestProjectionAwaitReplayOnlyBindsInputsOfTheNestedGroup(t *testing.T) {
	untouched := newLoadObject(nil)
	scope := map[string][]loadOrigin{"unrelated": {loadObjectOrigin(untouched)}}
	a := loadDemandAnalysis{scopes: []map[string][]loadOrigin{scope}}
	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.Ident{Name: "used"}},
		&ast.ExprStmt{Expr: &ast.Ident{Name: "used"}},
	}}
	group := &loadAwaitGroup{root: &loadRepetition{}}
	// A sibling can force a third pass after the inner group stabilizes.
	for round := range 3 {
		scope["used"] = []loadOrigin{loadObjectOrigin(newLoadObject(nil))}
		a.nestedAwait(group, body, nil, func(map[string][]loadOrigin) []loadOrigin {
			a.repeated.changed = round == 0
			if values := scope["unrelated"]; len(values) != 1 || values[0].demand.object != untouched {
				t.Fatal("a nested task brought an unrelated binding into its caller")
			}
			if round != 0 && len(scope["used"]) < 2 {
				t.Fatalf("lost the shared input on pass %d", round)
			}
			for _, origin := range scope["used"] {
				if _, written := origin.demand.object.fields["later"]; written {
					t.Fatalf("a later statement contaminated the nested group on pass %d", round)
				}
			}
			return nil
		})
		for _, origin := range scope["used"] {
			origin.demand.object.set("later", []loadOrigin{loadObjectOrigin(untouched)})
		}
	}
}

func TestProjectionAwaitCaptureAliases(t *testing.T) {
	query := &loadDemand{model: "Article"}
	original := newLoadObject([]loadOrigin{{demand: query}})
	child := newLoadObject(nil)
	field := []loadOrigin{loadObjectOrigin(child)}
	original.initialFields().set("left", field)
	original.set("right", field)
	child.set("owner", []loadOrigin{loadObjectOrigin(original)})
	captures := newLoadCapture()
	snapshot := captures.origins([]loadOrigin{loadObjectOrigin(original), loadObjectOrigin(child)})
	original.set("right", nil)
	child.set("owner", nil)
	saved := snapshot[0].demand.object
	shared := snapshot[1].demand.object
	if saved == original || shared == child || saved.base[0].demand != query || saved.initial.fields["left"][0].demand.object != shared || saved.fields["right"][0].demand.object != shared || shared.fields["owner"][0].demand.object != saved {
		t.Fatal("capturing nested tasks must freeze slots but keep query and alias identity")
	}
}

func TestProjectionAwaitCaptureLazyAliases(t *testing.T) {
	a := loadDemandAnalysis{objectStorage: true}
	first := newLoadObject(nil)
	value := []loadOrigin{loadObjectOrigin(first)}
	copied := copyLoadObjectSlots(value, false)
	frozen := newLoadCapture()
	left := frozen.origins(value)[0].demand.object
	right := frozen.origins(copied)[0].demand.object
	member := &ast.MemberExpr{Field: "author"}
	member.SetTypeTag("Author")
	author := a.objectField(left, member)[0].demand.object
	if a.objectField(right, member)[0].demand.object != author {
		t.Fatal("a lazy member shared by two value copies split on replay")
	}
	if a.objectField(first, member)[0].demand.object == author {
		t.Fatal("replay must isolate lazy members from later writes")
	}
	right.set("author", nil)
	if a.objectField(left, member)[0].demand.object != author {
		t.Fatal("overriding a copied slot changed the original")
	}
}

func TestProjectionAwaitReadOnlyGroup(t *testing.T) {
	a := loadDemandAnalysis{objectStorage: true, storageWrites: true, writebacks: &loadWritebacks{effects: map[string]bool{"populate": true}, calls: &writebackCalls{}}}
	body := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "read"}}},
		&ast.ExprStmt{Expr: &ast.Ident{Name: "value"}},
	}}
	a.awaitFlow(body, nil, func(_ map[string][]loadOrigin) []loadOrigin {
		if a.repeated != nil {
			t.Fatal("read-only tasks should not allocate a replay frame")
		}
		return nil
	})
}

func TestProjectionAwaitSharedInputs(t *testing.T) {
	a := loadDemandAnalysis{objectStorage: true, storageWrites: true, writebacks: &loadWritebacks{effects: map[string]bool{"populate": true}}}
	first := newLoadObject(nil)
	second := newLoadObject(nil)
	first.set("self", []loadOrigin{loadObjectOrigin(first)})
	a.scopes = []map[string][]loadOrigin{{
		"first":  {loadObjectOrigin(first)},
		"second": {loadObjectOrigin(second)},
	}}
	group := &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "populate"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "first"}}, {Value: &ast.Ident{Name: "first"}}}}},
		&ast.ExprStmt{Expr: &ast.Ident{Name: "second"}},
	}}
	if _, replay := a.awaitOrder(group); replay {
		t.Fatal("repeated uses within a single task are independent of a sibling")
	}
	group.Stmts[1] = &ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.Ident{Name: "populate"}, Args: []*ast.NamedArg{{Value: &ast.Ident{Name: "second"}}}}}
	if _, replay := a.awaitOrder(group); replay {
		t.Fatal("independent writers must not share a replay")
	}
	second.set("shared", []loadOrigin{loadObjectOrigin(first)})
	if _, replay := a.awaitOrder(group); !replay {
		t.Fatal("indirect alias must participate in handoff")
	}
	second.set("shared", nil)
	first.initial = second.initialFields()
	if _, replay := a.awaitOrder(group); !replay {
		t.Fatal("lazy children of copied values can alias")
	}
	first.initial = nil
	unknown := &ast.Ident{Name: "param"}
	unknown.SetTypeTag("Holder")
	group.Stmts[1] = &ast.ValStmt{Name: "_", Value: unknown}
	if _, replay := a.awaitOrder(group); !replay {
		t.Fatal("unbound object parameter must be conservative")
	}
	group.Stmts[1] = &ast.AssignStmt{Target: unknown}
	if _, replay := a.awaitOrder(group); !replay {
		t.Fatal("a task may assign a binding directly")
	}
}

func TestProjectionAwaitSharedWriteGraph(t *testing.T) {
	allocations := func(depth int) float64 {
		t.Helper()
		input := analyzePermissionFixture(t, sharedWriteGraph(depth))
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		models, _ := collectInferredAPIs(input)
		functions := collectFunctionDeclarations(input)
		return testing.AllocsPerRun(2, func() { analyzeQueryWritebacks(input, models, functions) })
	}
	shallow, deep := allocations(4), allocations(11)
	t.Logf("allocations at depths 4 and 11: %.0f and %.0f", shallow, deep)
	if deep > shallow*4 {
		t.Fatalf("seven shared nodes multiplied allocations from %.0f to %.0f", shallow, deep)
	}
}

func TestProjectionRepeatedStorageKeepsFieldPaths(t *testing.T) {
	repeated := loadRepetition{}
	statement := &ast.AssignStmt{}
	site := loadWriteSite{statement: statement}
	firstOwner, secondOwner := newLoadObject(nil), newLoadObject(nil)
	query := &loadDemand{model: "Article"}
	left := []loadOrigin{{demand: query, path: []string{"author"}}}
	right := []loadOrigin{{demand: query, path: []string{"editor"}}}
	child := newLoadObject(left)
	root := newLoadObject(nil)
	value := []loadOrigin{loadObjectOrigin(root)}
	root.set("left", []loadOrigin{loadObjectOrigin(child)})
	if !repeated.recordSources(site, firstOwner, value) || repeated.recordSources(site, firstOwner, value) {
		t.Fatal("a source field must be recorded once")
	}
	root.set("right", []loadOrigin{loadObjectOrigin(child)})
	if !repeated.recordSources(site, firstOwner, value) {
		t.Fatal("a new field path must count even when the query source is shared")
	}
	root.set("left", nil)
	if repeated.recordSources(site, firstOwner, value) {
		t.Fatal("removing an alias adds no source")
	}
	child.base = right
	if !repeated.recordSources(site, firstOwner, value) || repeated.recordSources(site, firstOwner, value) {
		t.Fatal("a different path within the same query must be recorded once")
	}
	root.set("left", []loadOrigin{loadObjectOrigin(child)})
	if !repeated.recordSources(site, firstOwner, value) {
		t.Fatal("a returning alias can carry a new path")
	}
	if !repeated.recordSources(site, secondOwner, value) ||
		!repeated.recordSources(loadWriteSite{statement, &writebackInvocation{}}, firstOwner, value) {
		t.Fatal("separate receivers and invocations must record their own sources")
	}
}

func TestProjectionRepeatedStorageReusesTraversal(t *testing.T) {
	source := &loadDemand{model: "Article"}
	leaf := newLoadObject([]loadOrigin{{demand: source}})
	node := leaf
	for range 12 {
		parent := newLoadObject(nil)
		children := []loadOrigin{loadObjectOrigin(node)}
		parent.set("left", children)
		parent.set("right", children)
		node = parent
	}
	owners := [2]*loadObject{newLoadObject(nil), newLoadObject(nil)}
	site := loadWriteSite{statement: &ast.AssignStmt{}}
	value := []loadOrigin{loadObjectOrigin(node)}
	repeated := loadRepetition{await: &loadAwaitTasks{group: &loadAwaitGroup{}}}
	repeated.await.group.root = &repeated
	for _, owner := range owners {
		if !repeated.recordSources(site, owner, value) {
			t.Fatal("a distinct receiver must record its own source")
		}
	}
	a := testing.AllocsPerRun(5, func() {
		for _, owner := range owners {
			if repeated.recordSources(site, owner, value) {
				t.Fatal("converged input should not schedule another pass")
			}
		}
	})
	if a != 0 {
		t.Fatalf("traversing an unchanged source twice allocated %.0f times", a)
	}
	leaf.base = []loadOrigin{{demand: source, path: []string{"author"}}}
	for _, owner := range owners {
		if !repeated.recordSources(site, owner, value) || repeated.recordSources(site, owner, value) {
			t.Fatal("each receiver should record the changed source once")
		}
	}
}

func TestProjectionRepeatedStorageCutsCyclesPerEntry(t *testing.T) {
	query := &loadDemand{model: "Article"}
	source := []loadOrigin{{demand: query}}
	left, right := newLoadObject(source), newLoadObject(source)
	left.set("next", []loadOrigin{loadObjectOrigin(right)})
	right.set("next", []loadOrigin{loadObjectOrigin(left)})
	root := newLoadObject(nil)
	root.set("left", []loadOrigin{loadObjectOrigin(left)})
	root.set("right", []loadOrigin{loadObjectOrigin(right)})
	value := []loadOrigin{loadObjectOrigin(root)}
	repeated := loadRepetition{}
	site := loadWriteSite{statement: &ast.AssignStmt{}}
	if !repeated.recordSources(site, nil, value) || repeated.recordSources(site, nil, value) {
		t.Fatal("cyclic source paths must converge")
	}
	tree := repeated.writes[site][0].tree
	for _, name := range []string{"left", "right"} {
		_, entry := tree.field(name)
		_, next := entry.field("next")
		_, revisited := next.field("next")
		if entry == nil || next == nil || revisited != nil {
			t.Fatalf("cycle through %s was cut at the wrong entry", name)
		}
	}
}

func TestProjectionRepeatedStorageReusesIndependentCycles(t *testing.T) {
	query := &loadDemand{model: "Article"}
	link := newLoadObject([]loadOrigin{{demand: query}})
	node := []loadOrigin{loadObjectOrigin(link)}
	link.set("self", node)
	holder := newLoadObject(nil)
	holder.set("left", node)
	holder.set("right", node)
	owner := []loadOrigin{loadObjectOrigin(holder)}
	walk := loadSourceWalk{}
	tree, _ := walk.record(nil, owner)
	_, left := tree.field("left")
	_, right := tree.field("right")
	if left == nil || left != right {
		t.Fatal("equivalent links to a self-cycle should share their source")
	}
	if direct, _ := walk.record(nil, node); direct != left {
		t.Fatal("a direct link to the cycle should reuse the same source")
	}
	a := loadDemandAnalysis{}
	a.consumeSourceTree(tree, make(map[*loadSourceTree]bool))
	if !query.whole {
		t.Fatal("the shared source lost its complete fallback projection")
	}
}

func TestProjectionScopeSkipsScalarPredicates(t *testing.T) {
	state := &queryScopeExpansion{}
	c := compiler{generator: &GeneratorContext{scopeExpansion: state}}
	for _, value := range []ast.Expr{&ast.Literal{}, &ast.Ident{Name: "subject"}, &ast.MemberExpr{Object: &ast.Ident{Name: "subject"}, Field: "id"}, &ast.CallExpr{Func: &ast.Ident{Name: "activeUser"}}} {
		scope := &ast.ScopeDecl{Name: "mine", Expr: &ast.CallExpr{Func: &ast.Ident{Name: "where"}, Args: []*ast.NamedArg{{Name: "ownerId", Value: value}}}}
		if reads := c.scopeReads(scope); reads.queries != nil || state.reads != nil {
			t.Fatalf("unexpected query plan for scalar %T", value)
		}
	}
}

// Destructuring binds aliases of a single result. A discarded alias adds
// no dependency, and a lambda parameter shadows the task of the same name.
func TestProjectionAwaitDependencyLevels(t *testing.T) {
	statements := []ast.Stmt{
		&ast.ValStmt{Names: []string{"left", "_", "right"}, Value: &ast.Ident{Name: "outside"}},
		&ast.ValStmt{Name: "next", Value: &ast.Ident{Name: "right"}},
		&ast.ExprStmt{Expr: &ast.LambdaExpr{Params: []string{"next"}, Body: &ast.Block{Stmts: []ast.Stmt{
			&ast.ExprStmt{Expr: &ast.Ident{Name: "next"}},
		}}}},
		&ast.ExprStmt{Expr: &ast.Ident{Name: "left"}},
		&ast.ExprStmt{Expr: &ast.Ident{Name: "next"}},
	}
	levels, count, future := loadAwaitLevels(statements)
	if count != 3 || !slices.Equal(levels, []int{0, 1, 0, 1, 2}) {
		t.Fatalf("invalid dependencies: %v", levels)
	}
	groups, end := groupAwaitLevels(statements, levels, count, 2, future)
	if end != 5 || !slices.Equal(groups[0].results, []int{2}) || !slices.Equal(groups[1].results, []int{3}) || !slices.Equal(groups[2].results, []int{4}) {
		t.Fatalf("result positions moved after an earlier batch: %v", groups)
	}
}

// A dependency chain followed by independent bindings must not allocate
// one shadow per (task, declaration) pair when no task uses those names.
func TestProjectionAwaitSparseShadows(t *testing.T) {
	var statements []ast.Stmt
	previous := "outside"
	for i := range 128 {
		name := "a" + strconv.Itoa(i)
		statements = append(statements, &ast.ValStmt{Name: name, Value: &ast.Ident{Name: previous}})
		previous = name
	}
	for i := range 128 {
		statements = append(statements, &ast.ValStmt{Name: "b" + strconv.Itoa(i), Value: &ast.Ident{Name: "outside"}})
	}
	levels, count, future := loadAwaitLevels(statements)
	groups, _ := groupAwaitLevels(statements, levels, count, 0, future)
	if count != 128 {
		t.Fatalf("unexpected number of levels: %d", count)
	}
	for i, group := range groups {
		if len(group.shadows) != 0 {
			t.Fatalf("unreferenced names introduced %d shadows at level %d", len(group.shadows), i)
		}
	}
}

func TestProjectionAwaitWideGroup(t *testing.T) {
	tasks := &loadAwaitTasks{body: &ast.Block{Stmts: make([]ast.Stmt, 12)}}
	left, right := loadObjectOrigin(newLoadObject(nil)), loadObjectOrigin(newLoadObject(nil))
	shared, fresh := newLoadObject(nil), newLoadObject(nil)
	for i := range 12 {
		name := strconv.Itoa(i)
		tasks.record(i, shared, name, nil, []loadOrigin{left})
		tasks.record(i, shared, name, nil, []loadOrigin{right})
		tasks.record((i+1)%12, shared, name, nil, []loadOrigin{right})
		tasks.record(i, fresh, name, nil, []loadOrigin{right})
	}
	snapshot := newLoadCapture()
	saved := snapshot.origins([]loadOrigin{loadObjectOrigin(shared)})[0].demand.object
	tasks.freeze(snapshot)
	if len(tasks.slots) != 12 {
		t.Fatalf("expected only captured fields, got %d", len(tasks.slots))
	}
	for i := range 12 {
		name := strconv.Itoa(i)
		tasks.restore(i, i)
		origins := saved.fields[name]
		if len(origins) != 1 || origins[0].demand.object != snapshot.objects[right.demand.object] {
			t.Fatalf("task %d did not see its sibling's isolated write", i)
		}
		tasks.restore(i, -1)
		if len(saved.fields[name]) != 2 {
			t.Fatalf("task %d did not join both writes", i)
		}
	}
	tasks.record(0, saved, "0", nil, []loadOrigin{left})
	if len(tasks.slots) != 12 {
		t.Fatal("a repeated write created another field after snapshotting")
	}
}

func TestProjectionAwaitSmallGroup(t *testing.T) {
	tasks := &loadAwaitTasks{body: &ast.Block{Stmts: make([]ast.Stmt, 2)}}
	owner := newLoadObject(nil)
	for i := range 12 {
		tasks.record(i%2, owner, strconv.Itoa(i), nil, []loadOrigin{loadObjectOrigin(owner)})
	}
	tasks.restore(0, 0)
	if len(owner.fields) != 6 {
		t.Fatalf("expected only the six fields written by task 0, got %v", owner.keys)
	}
}
