package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func TestRenderedExpressionsPreserveDependenciesAndRedactLiterals(t *testing.T) {
	g := fixture(t, "inspect", `model Note @noTime { id: Int @id title: String }
type Pair<A, B> { first: A second: B }
type Summary { formatted: String values: [Int] choices: Pair<Int, String> }
val offset = 2
api describe(id: Int): Summary {
 val title = Note.load(id)?.title ?: "private-fallback"
 return Summary {
  formatted: "private-prefix ${title}",
  values: [-offset, 4],
  choices: Pair<Int, String>(first: id, second: "private-choice")
 }
}`)
	const entry = "api:inspect/describe"
	requireUse(t, query(t, g, "Note.id"), entry, "filter")
	requireUse(t, query(t, g, "Note.title"), entry, "read")
	requireUse(t, query(t, g, "global:inspect/offset"), entry, "read")
	r := query(t, g, entry)
	if r.Incomplete {
		t.Fatal("a checked load or expression was reported unresolved")
	}
	n := g.nodes[entry]
	if !slices.ContainsFunc(n.Steps, func(step Step) bool {
		return step.Kind == "load" && step.Target == "model:inspect/Note"
	}) {
		t.Fatalf("missing the DataLoader call: %+v", n.Steps)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-") {
		t.Fatalf("rendered private text: %s", raw)
	}
	for _, text := range []string{
		"Note.load(id)?.title ?: <string>",
		"template(<string>, title)",
		"[-(offset), 4]",
		"Pair<Int, String>(first: id, second: <string>)",
	} {
		if !slices.ContainsFunc(n.Steps, func(step Step) bool { return strings.Contains(step.Value, text) }) {
			t.Fatalf("missing %q in the report: %+v", text, n.Steps)
		}
	}
}

func TestRenderedControlStepsRetainExecutionContext(t *testing.T) {
	g := fixture(t, "control", `fn answer(value: Int): Int { return value }
api compute(flag: Boolean, value: Int): Int {
 async { answer(value) }
 val (left, right) = await { answer(value) answer(2) }
 return transaction {
  when {
   flag -> { answer(left) }
   else -> answer(right)
  }
 }
}`)
	r := query(t, g, "compute")
	if r.Incomplete {
		t.Fatal("a checked control statement was reported unresolved")
	}
	n := g.nodes["api:control/compute"]
	kinds := make(map[string]int)
	for _, step := range n.Steps {
		if step.Kind == "call" && step.Target == "fn:control/answer" {
			if step.Within == 0 {
				t.Fatalf("call lost its lexical context: %+v", step)
			}
			kinds[n.Steps[step.Within-1].Kind]++
		}
	}
	for kind, want := range map[string]int{"async": 1, "await": 2, "lambda": 1, "when": 1} {
		if got := kinds[kind]; got != want {
			t.Fatalf("%s has %d calls, want %d: %+v", kind, got, want, n.Steps)
		}
	}
	for _, step := range n.Steps {
		if step.Kind == "bind" && step.Value == "left, right = await" {
			return
		}
	}
	t.Fatalf("missing destructured await values: %+v", n.Steps)
}

func TestCheckedControlNodesPreserveTransactionWritesAndEarlyReturn(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "control", `model Entry @noTime { id: Int @id value: Int }
fn nextValue(): Int { return 7 }
fn finish(stop: Boolean) { if stop { nextValue() } }
api store(stop: Boolean): Entry {
 finish(stop)
 return Entry.create(id: 1, value: transaction { nextValue() })
}`)
	file := result.Files[0]
	branch := file.Functions[1].Body.Stmts[0].(*ast.IfStmt)
	branch.Then.Stmts[0] = &ast.ReturnStmt{Pos: branch.Then.Stmts[0].GetPos()}
	create := file.APIs[0].Body.Stmts[1].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	argument := create.Args[1]
	parsed := argument.Value.(*ast.CallExpr)
	argument.Value = &ast.TransactionExpr{Pos: parsed.Pos, Body: parsed.Args[0].Value.(*ast.LambdaExpr).Body}

	checked := semantic.AnalyzeWithOptions(result.Files, semantic.Options{ModuleIsolation: true})
	if len(checked.Errors) != 0 {
		t.Fatal(checked.Errors)
	}
	g := Build(checked, catalog)
	const entry = "api:control/store"
	guardStep(t, g, entry, "create", "field:control/Entry.value", "transaction")
	call := guardStep(t, g, entry, "call", "fn:control/nextValue", "")
	if call.Within == 0 || g.nodes[entry].Steps[call.Within-1].Kind != "transaction" {
		t.Fatalf("transaction call lost its scope: %+v", call)
	}
	const helper = "fn:control/finish"
	early := guardStep(t, g, helper, "return", "", "")
	if early.Value != "" || early.Within == 0 || g.nodes[helper].Steps[early.Within-1].Kind != "branch" {
		t.Fatalf("early return lost its scope: %+v", early)
	}
	if query(t, g, entry).Incomplete {
		t.Fatal("checked control nodes were reported unresolved")
	}
}

func TestRenderedLoopsDistinguishConditionsFromIteration(t *testing.T) {
	g := fixture(t, "control", `api search(skip: Boolean): Int? {
 var count = 0
 for {
  count += 1
  if count > 1 { break }
 }
 for count < 3 {
  count += 1
  if skip { continue }
 }
 return for item in 1..count {
  if item == 2 { yield item }
 }
}`)
	n := g.nodes["api:control/search"]
	var loops []string
	for _, step := range n.Steps {
		if step.Kind == "loop" {
			loops = append(loops, step.Value)
		}
	}
	if !slices.Equal(loops, []string{"", "(count < 3)", "item in (1 .. count)"}) {
		t.Fatalf("loop conditions and iterators lost their syntax: %q", loops)
	}
	for _, kind := range []string{"break", "continue", "evaluate"} {
		if !slices.ContainsFunc(n.Steps, func(step Step) bool {
			return step.Kind == kind && step.Within > 0 &&
				(kind != "evaluate" || step.Value == "yield item") &&
				n.Steps[step.Within-1].Kind == "branch"
		}) {
			t.Fatalf("missing nested %s: %+v", kind, n.Steps)
		}
	}
}

func TestImplicitLambdaBindingShadowsAProjectGlobal(t *testing.T) {
	g := fixture(t, "inspect", `val it = 9
api mapped(values: [Int]): [Int] { return values.map { it + 1 } }
api globalValue(): Int { return it }
api fromBranch(flag: Boolean): Int { return when { flag -> { it } else -> 0 } }`)
	r := query(t, g, "global:inspect/it")
	requireUse(t, r, "api:inspect/globalValue", "read")
	requireUse(t, r, "api:inspect/fromBranch", "read")
	if len(r.Entries) != 2 {
		t.Fatalf("a lambda parameter was reported as the project global: %+v", r.Entries)
	}
}

func TestTypedWhenCasesPreserveLocalAssignment(t *testing.T) {
	g := fixture(t, "control", `model Entry @noTime { id: Int @id value: Int }
sealed Command { Add(amount: Int) Read }
api apply(row: Entry, command: Command): Int {
 return when (command) {
  is Add -> { row.value += command.amount row.value }
  is Read -> row.value
 }
}`)
	const entry = "api:control/apply"
	r := query(t, g, "Entry.value")
	requireUse(t, r, entry, "read")
	if slices.ContainsFunc(r.Entries, func(candidate Entry) bool {
		return candidate.ID == entry && slices.Contains(candidate.Uses, "write")
	}) {
		t.Fatalf("a local assignment was reported as a database write: %+v", r.Entries)
	}
	node := g.nodes[entry]
	if !slices.ContainsFunc(node.Steps, func(step Step) bool {
		return step.Kind == "when" && step.Value == "command"
	}) {
		t.Fatalf("missing the matched subject: %+v", node.Steps)
	}
	for _, step := range node.Steps {
		if step.Kind != "assign" {
			continue
		}
		if step.Within == 0 {
			t.Fatalf("assignment lost its branch block: %+v", step)
		}
		block := node.Steps[step.Within-1]
		if block.Within == 0 {
			t.Fatalf("assignment block lost its typed branch: %+v", block)
		}
		arm := node.Steps[block.Within-1]
		if block.Kind != "lambda" || arm.Kind != "case" || arm.Value != "is Add" || step.Value != "row.value += command.amount" {
			t.Fatalf("assignment lost its typed branch or expression: %+v", node.Steps)
		}
		return
	}
	t.Fatal("missing the local assignment")
}

func TestTransactionReportsOnlyPersistedWrites(t *testing.T) {
	g := fixture(t, "control", `model Counter @noTime { id: Int @id value: Int }
api preview(id: Int): Int {
 return transaction {
  val row = Counter.find(id)
  row.value += 1
  row.value
 }
}
api store(id: Int, value: Int): Int {
 transaction { Counter.where(id: id).update(value: value) }
 return value
}`)
	const preview, store = "api:control/preview", "api:control/store"
	report := query(t, g, "field:control/Counter.value")
	requireUse(t, report, preview, "read")
	requireUse(t, report, store, "write")
	if slices.ContainsFunc(report.Entries, func(candidate Entry) bool {
		return candidate.ID == preview && slices.Contains(candidate.Uses, "write")
	}) {
		t.Fatalf("a transaction turned a local assignment into a database write: %+v", report.Entries)
	}
	node := g.nodes[preview]
	index := slices.IndexFunc(node.Steps, func(step Step) bool {
		return step.Kind == "assign" && step.Value == "row.value += 1"
	})
	if index < 0 || node.Steps[index].Within == 0 || node.Steps[node.Steps[index].Within-1].Kind != "transaction" {
		t.Fatalf("missing local assignment in the transaction: %+v", node.Steps)
	}
}

func TestAssignmentReadsOnlyCompoundTargetsAndReceivers(t *testing.T) {
	g := fixture(t, "control", `
model Entry @noTime { id: Int @id value: Int }
model Envelope @noTime { id: Int @id entryId: Int entry: Entry @by(entryId -> id) }
api reset(row: Entry, next: Int): Int { row.value = next return next }
api add(row: Entry, next: Int): Int { row.value += next return next }
api resetNested(envelope: Envelope, next: Int): Int { envelope.entry.value = next return next }
`)
	report := query(t, g, "Entry.value")
	requireUse(t, report, "api:control/add", "read")
	if len(report.Entries) != 1 {
		t.Fatalf("simple assignment was reported as a leaf read: %+v", report.Entries)
	}
	requireUse(t, query(t, g, "Envelope.entry"), "api:control/resetNested", "read")
}
