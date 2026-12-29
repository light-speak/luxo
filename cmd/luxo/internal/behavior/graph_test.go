package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func fixture(t testing.TB, files ...string) *Graph {
	t.Helper()
	return Build(checkedFixture(t, files...))
}

func TestRelationAnalysisSharesOnlyTheCurrentModulesFunctions(t *testing.T) {
	quote := &ast.FnDecl{Name: "quote"}
	local := &ast.FnDecl{Name: "round"}
	common := &ast.FnDecl{Name: "round"}
	other := &ast.FnDecl{Name: "quote"}
	shared := &ast.FnDecl{Name: "format"}
	b := &builder{files: []*ast.File{
		{Name: "origin/ship/fees.luxo", Functions: []*ast.FnDecl{local}},
		{Name: "origin/common/prices.luxo", Functions: []*ast.FnDecl{common, shared}},
		{Name: "origin/ship/quote.luxo", Functions: []*ast.FnDecl{quote}},
		{Name: "origin/other/quote.luxo", Functions: []*ast.FnDecl{other}},
		{Name: "origin/cart/read.luxo"},
	}}
	ship := &walker{builder: b, module: "ship"}
	got := ship.localFunctions()
	if len(got) != 3 || got["quote"] != quote || got["round"] != local || got["format"] != shared {
		t.Fatalf("wrong local precedence: %v", got)
	}
	for _, mod := range []string{"common", "cart", "other"} {
		view := (&walker{builder: b, module: mod}).localFunctions()
		if view["format"] != shared || view["round"] != common || (mod == "other" && view["quote"] != other) ||
			(mod != "other" && view["quote"] != nil) {
			t.Fatalf("module %q leaked declarations: %v", mod, view)
		}
	}
	if allocs := testing.AllocsPerRun(25, func() { _ = ship.localFunctions() }); allocs != 0 {
		t.Fatalf("repeated lookup allocated %.0f times", allocs)
	}
}

func checkedFixture(t testing.TB, files ...string) (*semantic.Result, wire.Catalog) {
	t.Helper()
	var source []*ast.File
	for i := 0; i < len(files); i += 2 {
		path := "origin/" + files[i] + ".luxo"
		toks, bad := lexer.New(files[i+1], path).Tokenize()
		file, errs := parser.New(toks).Parse(path)
		if len(bad) > 0 || len(errs) > 0 {
			t.Fatalf("%v %v", bad, errs)
		}
		source = append(source, file)
	}
	result := semantic.AnalyzeWithOptions(source, semantic.Options{ModuleIsolation: true})
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors)
	}
	view, err := semantic.CompilationView(result)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	return result, plan.Catalog
}

const orderSource = `model Parcel @noTime @crud {
 id: Int @id @auto
 status: String
}
event Sent(id: Int, by: Int)
fn dispatch(id: Int, actor: Int): Int {
 if actor < 1 { throw error.ValidationFailed }
 transaction { Parcel.where(id: id).update(status: "sent") }
 emit Sent(id: id, by: actor)
 return actor
}
api send(id: Int, userId: Int): Int @auth { return dispatch(id, userId) }
api bulk(state: String): Int { return Parcel.updateMany(where: it.id > 0, status: state) }
api countClosed(): Int { return Parcel.where(status: "secret-closed").count() }`

const listenerSource = `model History @noTime { id: Int @id @auto actorId: Int }
on Sent { e -> History.create(actorId: e.by) }`

func requireUse(t *testing.T, report *Report, id, use string) {
	t.Helper()
	for _, e := range report.Entries {
		if e.ID == id && slices.Contains(e.Uses, use) {
			return
		}
	}
	t.Fatalf("expected %s %s: %+v", id, use, report.Entries)
}
func query(t testing.TB, g *Graph, subject string) *Report {
	t.Helper()
	r, err := g.Query(subject)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestWritesReadsTransactionAndDelivery(t *testing.T) {
	g := fixture(t, "orders", orderSource, "history", listenerSource)
	r := query(t, g, "orders/Parcel.status")
	requireUse(t, r, "api:orders/bulk", "write")
	requireUse(t, r, "api:orders/send", "write")
	requireUse(t, r, "api:orders/updateParcel", "write")
	requireUse(t, r, "api:orders/createParcel", "create")
	requireUse(t, r, "api:orders/countClosed", "filter")
	for _, e := range r.Entries {
		if slices.Contains(e.Uses, "write") && !slices.Contains([]string{"api:orders/send", "api:orders/bulk", "api:orders/updateParcel"}, e.ID) {
			t.Fatal(e)
		}
	}
	for _, field := range []string{"Sent", "History.actorId", "history/History.actorId"} {
		r = query(t, g, field)
		if len(r.Entries) != 1 || r.Entries[0].ID != "api:orders/send" {
			t.Fatal(field, r.Entries)
		}
	}
	r = query(t, g, "send")
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "secret-closed") || strings.Contains(string(b), "orders/bulk") || strings.Contains(string(b), `"sent"`) {
		t.Fatal(string(b))
	}
	for _, s := range []string{"orders/dispatch", "orders/Sent", "history/History.actorId", "e.by", "actor", "userId", "auth", "branch", "transaction", "listener", "emit", "error.ValidationFailed"} {
		if !strings.Contains(string(b), s) {
			t.Fatalf("missing %s: %s", s, b)
		}
	}
	n := g.nodes["fn:orders/dispatch"]
	var found bool
	for _, s := range n.Steps {
		if s.Kind == "write" {
			found = true
			if s.Within == 0 || n.Steps[s.Within-1].Kind != "transaction" {
				t.Fatal(s)
			}
		}
		if s.Kind == "emit" && s.Within != 0 {
			t.Fatal(s)
		}
		if s.At.File == "" || s.At.Line == 0 {
			t.Fatal(s)
		}
	}
	if !found {
		t.Fatal("no write")
	}
}

func TestForwardReverseCyclesAndOpaqueBoundaries(t *testing.T) {
	g := fixture(t, "order", `fn walk(n: Int): Int { if n < 1 { return 0 } return walk(n - 1) }
 api tree(n: Int): Int { return walk(n) }
 fn risk(): Boolean @service @native
 api status(): String @native`)
	for _, s := range []string{"tree", "order/walk", "status", "service:order/risk"} {
		r := query(t, g, s)
		if len(r.Entries) != 1 {
			t.Fatal(r)
		}
		if (s == "tree" || s == "order/walk") == r.Incomplete {
			t.Fatal(s, r)
		}
	}
	if _, err := g.Query("doesNotExist"); err == nil {
		t.Fatal("unknown selector")
	}
}

func TestRelationsAreDependenciesAndNotWrites(t *testing.T) {
	g := fixture(t, "club", `model Team @noTime { id: Int @id }
 model Link @noTime { id: Int @id accountId: Int teamId: Int team: Team @by(teamId -> id) }
 model Account @noTime { id: Int @id links: [Link] @by(id -> accountId) teams: [Team] @via(links.team) }
 api account(id: Int): Account { return Account.find(id) }`)
	r := query(t, g, "Link.teamId")
	requireUse(t, r, "api:club/account", "relation")
	r = query(t, g, "Account.teams")
	b, _ := json.Marshal(r)
	for _, s := range []string{"Account.links", "Link.team", "Link.accountId", "Link.teamId", "Team.id"} {
		if !strings.Contains(string(b), s) {
			t.Fatalf("missing %s: %s", s, b)
		}
	}
}

func TestRelationLoadsRespectSoftDeleteFilters(t *testing.T) {
	g := fixture(t, "club", `model Team @noTime @soft { id: Int @id }
model Membership @noTime @soft {
 id: Int @id
 accountId: Int
 teamId: Int
 team: Team @by(teamId -> id)
}
model Profile @noTime @soft { id: Int @id accountId: Int @unique }
model Audit @noTime { id: Int @id accountId: Int deletedAt: DateTime? }
model Account @noTime @crud(only: [get, create]) {
 id: Int @id
 memberships: [Membership] @by(id -> accountId)
 teams: [Team] @via(memberships.team)
 profile: Profile? @by(id -> accountId)
 audits: [Audit] @by(id -> accountId)
}
type Envelope { item: Account }
fn foundAccount(id: Int): Account { return Account.find(id) }
api indirectAccount(id: Int): Account { return foundAccount(id) }
api account(id: Int): Account { return Account.find(id) }
api wrapped(id: Int): Envelope { return Envelope { item: Account.find(id) } }
api profileKey(id: Int): Int? { return Account.find(id).profile?.id }
api teamCount(id: Int): Int { return Account.find(id).teams.size() }
api inputProfile(account: Account): Int? { return account.profile?.id }
api inputAccount(account: Account): Account { return account }`)
	for _, field := range []string{"Membership", "Team", "Profile"} {
		report := query(t, g, field+".deletedAt")
		for _, name := range []string{"account", "wrapped", "getAccount"} {
			requireUse(t, report, "api:club/"+name, "filter")
		}
		if report.Incomplete {
			t.Fatalf("proven loader effect reported as incomplete for %s: %+v", field, report)
		}
	}
	requireUse(t, query(t, g, "Profile.deletedAt"), "api:club/profileKey", "filter")
	for _, field := range []string{"Membership", "Team"} {
		requireUse(t, query(t, g, field+".deletedAt"), "api:club/teamCount", "filter")
	}
	if report := query(t, g, "api:club/indirectAccount"); !report.Incomplete {
		t.Fatalf("unresolved returned relation selection reported as complete: %+v", report)
	}
	for _, field := range []string{"Membership", "Team", "Profile", "Audit"} {
		report := query(t, g, field+".deletedAt")
		for _, entry := range report.Entries {
			if slices.Contains(entry.Uses, "filter") && (field == "Audit" ||
				entry.ID == "api:club/inputProfile" || entry.ID == "api:club/inputAccount" ||
				entry.ID == "api:club/createAccount" || entry.ID == "api:club/indirectAccount" ||
				field != "Profile" && entry.ID == "api:club/profileKey" ||
				field == "Profile" && entry.ID == "api:club/teamCount") {
				t.Errorf("no generated soft-delete loader for %s: %+v", field, entry)
			}
		}
	}
}

func TestFederatedRelationLoadsRespectSoftDeleteFilters(t *testing.T) {
	g := fixture(t, "catalog/item", `model Item @noTime { id: Int @id }
api item(id: Int): Item { return Item.find(id) }`,
		"reviews/review", `model Review @noTime @soft { id: Int @id itemId: Int }
extend Item { reviews: [Review] @by(id -> itemId) }`)
	requireUse(t, query(t, g, "Review.deletedAt"), "api:catalog/item", "filter")
	if report := query(t, g, "api:catalog/item"); report.Incomplete {
		t.Fatalf("known federation resolver reported as incomplete: %+v", report)
	}
}

func TestExtensionKeepsTheOwnedFieldAndItsExplicitRelation(t *testing.T) {
	const owner = `model Team @noTime { id: Int @id }
model Record @noTime {
 id: Int @id
 teamId: Int
 groupId: Int
 team: Team @by(groupId -> id)
 hiddenNote: String @hidden
 internalNote: String @internal
}
api getRecord(id: Int): Record { return Record.find(id) }`
	const consumer = `model Section @noTime { id: Int @id recordId: Int }
extend Record { groupId: Int team: Team sections: [Section] }
extend Team { id: Int }
api group(record: Record): Int { return record.groupId }`
	for _, files := range [][]string{{"records", owner, "consumer", consumer}, {"consumer", consumer, "records", owner}} {
		g := fixture(t, files...)
		const entry = "api:records/getRecord"
		report := query(t, g, "Record.groupId")
		requireUse(t, report, entry, "relation")
		requireUse(t, report, "api:consumer/group", "read")
		requireUse(t, query(t, g, "Section.recordId"), entry, "relation")
		if field := g.nodes["field:records/Record.sections"]; field == nil || field.At.File != "origin/consumer.luxo" {
			t.Fatalf("missing the source of the federated field: %+v", field)
		}
		for _, node := range report.Nodes {
			module, model, name, ok := node.Field()
			if node.ID == "field:records/Record.groupId" {
				if !ok || module != "records" || model != "Record" || name != "groupId" || node.At.File != "origin/records.luxo" {
					t.Fatalf("owner source location or identity was lost: %+v", node)
				}
			} else if node.ID == entry && (ok || module != "" || model != "" || name != "") {
				t.Fatalf("API mistaken for a field: %+v", node)
			}
		}
		for _, name := range []string{"teamId", "hiddenNote", "internalNote"} {
			for _, e := range query(t, g, "Record."+name).Entries {
				if e.ID == entry && (slices.Contains(e.Uses, "relation") || name != "teamId") {
					t.Fatalf("incorrect impact of %s on the public entry: %+v", name, e)
				}
			}
		}
	}
}

func TestImplicitRelationsLinkBothKeys(t *testing.T) {
	g := fixture(t, "shop", `model Buyer @noTime { id: Int @id }
model Cart @noTime { id: Int @id buyerId: Int buyer: Buyer }
api getCart(id: Int): Cart { return Cart.find(id) }`)
	const entry = "api:shop/getCart"
	for _, field := range []string{"Cart.buyerId", "Buyer.id"} {
		requireUse(t, query(t, g, field), entry, "relation")
	}
}

func TestRepeatedListenersKeepNativeAndBroadcastBoundaries(t *testing.T) {
	g := fixture(t, "orders", `event Notice(recordId: Int)
model Audit @noTime { id: Int @id @auto recordId: Int }
on Notice @broadcast { Audit.create(recordId: it.recordId) }
on Notice @native
fn inspect(): Result<Int> @native
api announce(id: Int): Int { emit Notice(recordId: id) return id }`)
	r := query(t, g, "announce")
	if !r.Incomplete {
		t.Fatal("a native handler made the event path appear fully resolved")
	}
	for id, want := range map[string]string{
		"listener:orders/on:Notice":   "broadcast",
		"listener:orders/on:Notice#2": "unknown",
	} {
		if !slices.ContainsFunc(r.Nodes, func(node *Node) bool {
			return node.ID == id && slices.ContainsFunc(node.Steps, func(step Step) bool { return step.Kind == want })
		}) {
			t.Fatalf("missing %s on %s: %+v", want, id, r.Nodes)
		}
	}
	requireUse(t, query(t, g, "Audit.recordId"), "api:orders/announce", "create")
	helper := query(t, g, "fn:orders/inspect")
	if !helper.Incomplete || len(helper.Nodes) != 1 || len(helper.Entries) != 0 || len(helper.Nodes[0].Steps) != 1 {
		t.Fatalf("native helper lost its opaque boundary or became a public entry: %+v", helper)
	}
}

func TestBehaviorDoesNotReportRemovedMiddleware(t *testing.T) {
	const name = "origin/orders.luxo"
	tokens, lexErrors := lexer.New("middleware inspect { val marked = 1 }", name).Tokenize()
	file, parseErrors := parser.New(tokens).Parse(name)
	if len(lexErrors) != 0 || len(parseErrors) != 0 {
		t.Fatalf("expected a parsed declaration: %v %v", lexErrors, parseErrors)
	}
	result := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true})
	if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "is not executable") {
		t.Fatalf("expected a removed middleware diagnostic: %v", result.Errors)
	}
	// A partial analysis may retain its rejected declaration for diagnostics.
	if report := query(t, Build(result, wire.Catalog{}), ""); len(report.Nodes) != 0 {
		t.Fatalf("rejected middleware was included in the behavior report: %+v", report.Nodes)
	}
}

func TestEventStreamLinksBothDirections(t *testing.T) {
	const producer = `event Changed(value: Int)
event Other(value: Int)
api publish(value: Int): Int { emit Changed(value: value) return value }`
	const consumer = `model Audit @noTime { id: Int @id @auto value: Int }
on Changed { Audit.create(value: it.value) }
api watch: Int @stream(Changed)
api watchNative: Int @stream(Changed) @native
api watchOther: Int @stream(Other)
api nativeFeed: Int @stream @native
on Changed @native`
	g := fixture(t, "source", producer, "consumer", consumer)

	const eventID, listenerID = "event:source/Changed", "listener:consumer/on:Changed"
	reverse := query(t, g, eventID)
	requireUse(t, reverse, "api:source/publish", "emit")
	requireUse(t, reverse, "api:consumer/watch", "subscribe")
	requireUse(t, reverse, "api:consumer/watchNative", "subscribe")
	if len(reverse.Entries) != 3 || !reverse.Incomplete || !slices.ContainsFunc(reverse.Nodes, func(node *Node) bool {
		return node.ID == listenerID
	}) {
		t.Fatalf("changed event lost its listener or included an unrelated route: %+v", reverse)
	}
	publisher := query(t, g, "api:source/publish")
	if !publisher.Incomplete || !slices.ContainsFunc(publisher.Nodes, func(node *Node) bool {
		return node.ID == listenerID
	}) {
		t.Errorf("publisher lost its listeners: %+v", publisher)
	}
	writes := query(t, g, "field:consumer/Audit.value")
	requireUse(t, writes, "api:source/publish", "create")
	if len(writes.Entries) != 1 {
		t.Errorf("listener write attributed to a subscription: %+v", writes.Entries)
	}
	checkSubscriptionSources(t, g, eventID)
	checkListenerChanges(t, g, producer, consumer, eventID, listenerID)
}

func checkSubscriptionSources(t *testing.T, g *Graph, eventID string) {
	t.Helper()
	for _, sample := range []struct {
		entry      string
		line       int
		incomplete bool
	}{
		{"watch", 3, false},
		{"watchNative", 4, true},
	} {
		t.Run(sample.entry, func(t *testing.T) {
			report := query(t, g, sample.entry)
			if report.Incomplete != sample.incomplete || len(report.Entries) != 1 || len(report.Nodes) != 2 ||
				!slices.ContainsFunc(report.Nodes, func(node *Node) bool { return node.ID == eventID && len(node.Steps) == 0 }) {
				t.Fatalf("wrong forward stream dependencies: %+v", report)
			}
			node := g.nodes["api:consumer/"+sample.entry]
			if !slices.ContainsFunc(node.Steps, func(step Step) bool {
				return step.Kind == "subscribe" && step.Target == eventID && step.At.File == "origin/consumer.luxo" &&
					step.At.Line == sample.line && step.At.Column > 0 && step.Within > 0 &&
					node.Steps[step.Within-1].Kind == "policy"
			}) {
				t.Fatalf("missing located subscription policy: %+v", node.Steps)
			}
		})
	}
	native := query(t, g, "nativeFeed")
	if !native.Incomplete || len(native.Nodes) != 1 {
		t.Fatalf("source-less native stream acquired an event: %+v", native)
	}
}

func checkListenerChanges(t *testing.T, g *Graph, producer, consumer, eventID, listenerID string) {
	t.Helper()
	updated := fixture(t, "source", producer, "consumer", strings.Replace(consumer, "Audit.create(value: it.value)", "Audit.create(value: it.value + 1)", 1))
	changes := g.Diff(updated)
	index := slices.IndexFunc(changes, func(change Change) bool { return change.ID == listenerID })
	if index < 0 || !slices.Equal(changes[index].Entries, []string{"api:source/publish"}) {
		t.Fatalf("listener change attributed to the wrong entries: %+v", changes)
	}
	added := fixture(t, "source", producer, "consumer", consumer+"\non Changed { Audit.create(value: it.value + 2) }")
	for _, changes := range [][]Change{g.Diff(added), added.Diff(g)} {
		index := slices.IndexFunc(changes, func(change Change) bool { return change.ID == eventID })
		if index < 0 || !slices.Equal(changes[index].Entries, []string{"api:source/publish"}) {
			t.Fatalf("listener registration change attributed to the wrong entries: %+v", changes)
		}
	}
	const links = `{"version":1,"contracts":[
 {"id":"publish","source":"events.md","subjects":["api:source/publish"]},
 {"id":"watch","source":"events.md","subjects":["api:consumer/watch"]}
]}`
	for _, graph := range []*Graph{g, added} {
		if err := graph.Bind([]byte(links)); err != nil {
			t.Fatal(err)
		}
	}
	topology := g.Diff(added)
	index = slices.IndexFunc(topology, func(change Change) bool { return change.ID == eventID })
	if index < 0 || !slices.Equal(topology[index].Contracts, []string{"publish"}) {
		t.Fatalf("listener registration change attributed to a subscriber's contract: %+v", topology)
	}
}

func TestEventStreamKeepsUnresolvedSourcesVisible(t *testing.T) {
	directivePos := token.Position{File: "origin/consumer.luxo", Line: 3, Col: 16}
	eventPos := token.Position{File: "origin/consumer.luxo", Line: 3, Col: 24}
	for _, sample := range []struct {
		name   string
		source ast.Expr
		pos    token.Position
	}{
		{"missing declaration", &ast.Ident{Pos: eventPos, Name: "Missing"}, eventPos},
		{"missing identifier", &ast.Literal{Pos: eventPos, Kind: token.String, Value: "Missing"}, directivePos},
	} {
		t.Run(sample.name, func(t *testing.T) {
			node := &Node{ID: "api:consumer/watch"}
			w := (&builder{}).walk(node, "consumer")
			w.directives([]*ast.Directive{{
				Name: "stream", Pos: directivePos, Args: []*ast.NamedArg{{Value: sample.source}},
			}})
			if len(node.Steps) != 2 || node.Steps[0].Kind != "policy" {
				t.Fatalf("stream policy was lost: %+v", node.Steps)
			}
			unknown := node.Steps[1]
			if unknown.Kind != "unknown" || unknown.Value != "unresolved stream event" ||
				unknown.Target != "" || unknown.Within != 1 || unknown.At != site(sample.pos) {
				t.Fatalf("an unresolved event appeared connected: %+v", unknown)
			}
		})
	}
}

func TestAmbiguousSelectorListsQualifiedFunctions(t *testing.T) {
	g := fixture(t,
		"warehouse", `fn size(): Int { return 1 } api warehouseSize(): Int { return size() }`,
		"shop", `fn size(): Int { return 2 } api shopSize(): Int { return size() }`,
	)
	if _, err := g.Query("size"); err == nil || !strings.Contains(err.Error(), "fn:shop/size, fn:warehouse/size") {
		t.Fatalf("ambiguous selector did not report both qualified functions: %v", err)
	}
	for _, module := range []string{"shop", "warehouse"} {
		r := query(t, g, module+"/size")
		requireUse(t, r, "api:"+module+"/"+module+"Size", "call")
		if len(r.Entries) != 1 {
			t.Fatalf("qualified selector leaked across modules: %+v", r.Entries)
		}
	}
}

func TestAsyncPublisherKeepsKnownAndOpaqueListenerEffectsSeparate(t *testing.T) {
	g := fixture(t, "queue", `event Finished(value: Int)
fn dispatch(value: Int) { emit Finished(value: value) }
api enqueue(value: Int): Int { async { dispatch(value) } return value }
`, "audit", `model Audit @noTime { id: Int @id @auto value: Int }
fn inspect(value: Int): Result<Int> @native
fn record(value: Int) {
 Audit.create(value: value)
 val result = inspect(value)?
}
on Finished { e -> record(e.value) }
api watch: Int @stream(Finished)
`)
	const publisher = "api:queue/enqueue"
	forward := query(t, g, publisher)
	if !forward.Incomplete || !slices.Equal(forward.UnresolvedEntries, []string{publisher}) {
		t.Fatalf("async publisher omitted the opaque listener call: %+v", forward)
	}
	steps := g.nodes[publisher].Steps
	if !slices.ContainsFunc(steps, func(step Step) bool {
		return step.Kind == "call" && step.Target == "fn:queue/dispatch" &&
			step.Within > 0 && steps[step.Within-1].Kind == "async"
	}) {
		t.Fatalf("publisher lost its nested async dispatch: %+v", steps)
	}
	reverse := query(t, g, "Audit.value")
	if len(reverse.Entries) != 1 || !reverse.Incomplete || !slices.Equal(reverse.UnresolvedEntries, []string{publisher}) {
		t.Fatalf("reverse lookup conflates known writes and opaque callers: %+v", reverse)
	}
	requireUse(t, reverse, publisher, "create")
	if watch := query(t, g, "watch"); watch.Incomplete || len(watch.Nodes) != 2 {
		t.Fatalf("event subscription inherited listener effects: %+v", watch)
	}
}

func hiddenJoinGraphs(t testing.TB) (*Graph, *Graph) {
	t.Helper()
	source := strings.Replace(computedSumSource, "purchaseRef: String", "purchaseRef: String\n alternateRef: String", 1) +
		"\napi lineCount(id: Int): Int { return Purchase.find(id).lines.size() }"
	target := strings.Replace(source, "ref -> purchaseRef", "ref -> alternateRef", 1)
	return fixture(t, "orders", source), fixture(t, "orders", target)
}

func TestHiddenAggregateKeyChangeKeepsDirectReaders(t *testing.T) {
	before, after := hiddenJoinGraphs(t)
	for _, changes := range [][]Change{before.Diff(after), after.Diff(before)} {
		if len(changes) != 2 || changes[0].ID != "field:orders/Purchase.lines" ||
			!slices.Contains(changes[0].Entries, "api:orders/lineCount") ||
			changes[1].ID != "field:orders/Purchase.total" ||
			!slices.Equal(changes[1].Entries, []string{"api:orders/getPurchase"}) {
			t.Fatalf("expected the direct reader and the computed field's reader: %+v", changes)
		}
	}
}

func TestAncestorBranchesPreserveDistinctUsesThroughCycles(t *testing.T) {
	for _, order := range [][]string{{"read", "write"}, {"write", "read"}} {
		g := &Graph{nodes: map[string]*Node{
			"target":    {ID: "target"},
			"left":      {ID: "left", Steps: []Step{{Kind: order[0], Target: "target"}, {Kind: "call", Target: "shared"}}},
			"right":     {ID: "right", Steps: []Step{{Kind: order[1], Target: "target"}}},
			"shared":    {ID: "shared", Steps: []Step{{Kind: "call", Target: "left"}, {Kind: "call", Target: "right"}}},
			"entry":     {ID: "entry", Entry: true, Steps: []Step{{Kind: "call", Target: "shared"}}},
			"unrelated": {ID: "unrelated", Entry: true, Steps: []Step{{Kind: "subscribe", Target: "shared"}}},
		}}
		entries := g.entryPoints(g.upstream("target"))
		if len(entries) != 1 || entries[0].ID != "entry" || !slices.Equal(entries[0].Uses, []string{"read", "write"}) {
			t.Fatalf("branch order %v changed uses: %+v", order, entries)
		}
		// Runtime reachability merges uses but must still break the cycle
		// and exclude subscriptions that only depend on a declaration.
		if got := g.entriesReaching([]string{"target", "right"}); !slices.Equal(got, []string{"entry"}) {
			t.Fatalf("branch order %v changed reachable entries: %v", order, got)
		}
	}
}
