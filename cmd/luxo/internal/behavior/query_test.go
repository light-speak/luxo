package behavior

import (
	"slices"
	"testing"
)

func TestAppliedScopesExposeDeclaredAndPhysicalColumns(t *testing.T) {
	g := fixture(t, "feed", `model FeedItem {
 id: Int @id
 enabled: Boolean
 scope visible = where(enabled: true)
 scope recent = where(createdAt > now() - 1h)
}
api scoped(): Int @scope(visible, recent) { return FeedItem.count() }
api countFeedItemsByEnabledTrue(): Int @scope(recent)
api unscoped(): Int { return FeedItem.count() }`)
	for _, field := range []string{"FeedItem.enabled", "FeedItem.createdAt"} {
		report := query(t, g, field)
		requireUse(t, report, "api:feed/scoped", "filter")
		requireUse(t, report, "api:feed/countFeedItemsByEnabledTrue", "filter")
		if len(report.Entries) != 2 {
			t.Fatalf("unexpected readers of %s: %v", field, report.Entries)
		}
	}
	forward := query(t, g, "scoped")
	if !slices.ContainsFunc(forward.Nodes, func(n *Node) bool { return n.ID == "scope:feed/FeedItem.recent" }) {
		t.Fatal("applied scope missing from forward query")
	}
	if !slices.ContainsFunc(g.nodes["scope:feed/FeedItem.recent"].Steps, func(step Step) bool { return step.Kind == "clock" }) {
		t.Fatal("relative scope has no recorded clock input")
	}
}

func TestRuntimePredicateDoesNotFilterSameNamedColumn(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id count: DateTime }
api runtime(count: DateTime): Int { return Parcel.where(count.after(time.now())).count() }
api filtered(cutoff: DateTime): Int { return Parcel.where(it.count > cutoff).count() }
api rowRead(row: Parcel): DateTime { return row.count }
api aggregate(): Int { return Parcel.count() }`)
	report := query(t, g, "Parcel.count")
	requireUse(t, report, "api:ship/filtered", "filter")
	requireUse(t, report, "api:ship/rowRead", "read")
	if len(report.Entries) != 2 {
		t.Fatalf("runtime predicate or aggregate attributed to the row field: %+v", report.Entries)
	}
	guardStep(t, g, "api:ship/runtime", "query", "model:ship/Parcel", "count")
}

func TestScopeClaimsDependOnTheApplyingIdentity(t *testing.T) {
	g := fixture(t, "ship", `model Buyer @noTime @withAuth(stores: [id, label], default: true) { id: Int @id label: String role: String }
model Seller @noTime @withAuth(stores: [id, label]) { id: String @id label: String }
model Parcel @noTime @auth(subject: Seller) {
 id: Int @id
 owner: String
 scope mine = where(owner: "id:${my.id}")
 scope byRole = where(owner: my.role)
 scope byLabel = where(owner: my.label)
 scope configured = where(owner: preferences().label)
}
api buyerParcels(): Int @auth @scope(mine) { return Parcel.count() }
api countParcelsById(id: Int): Int @scope(mine)
api roleParcels(): Int @auth @scope(byRole) { return Parcel.count() }
api buyerLabels(): Int @auth @scope(byLabel) { return Parcel.count() }
api sellerLabels(): Int @auth(subject: Seller) @scope(byLabel) { return Parcel.count() }
api configuredParcels(): Int @scope(configured) { return Parcel.count() }
type Preferences { label: String }
fn preferences(): Preferences { return Preferences { label: "default" } }`)
	for _, sample := range []struct {
		field, api, scope, claim string
		line                     int
	}{
		{"Buyer.id", "buyerParcels", "mine", "my.id", 6},
		{"Seller.id", "countParcelsById", "mine", "my.id", 6},
		{"Buyer.label", "buyerLabels", "byLabel", "my.label", 8},
		{"Seller.label", "sellerLabels", "byLabel", "my.label", 8},
	} {
		entry := "api:ship/" + sample.api
		report := query(t, g, sample.field)
		requireUse(t, report, entry, "scope-claim")
		if len(report.Entries) != 1 || report.Incomplete {
			t.Fatalf("%s leaked to a different identity or has unknown provenance: %+v", sample.field, report.Entries)
		}
		claim := guardStep(t, g, entry, "scope-claim", "field:ship/"+sample.field, sample.claim)
		if claim.Within == 0 {
			t.Fatalf("claim is missing its enclosing scope application: %+v", claim)
		}
		scope := g.nodes[entry].Steps[claim.Within-1]
		if claim.At.File != "origin/ship.luxo" || claim.At.Line != sample.line || claim.At.Column <= 0 ||
			scope.Kind != "scope" || scope.Target != "scope:ship/Parcel."+sample.scope {
			t.Fatalf("claim lost its declaration position or call: %+v under %+v", claim, scope)
		}
	}
	role := query(t, g, "roleParcels")
	if !role.Incomplete || len(query(t, g, "Buyer.role").Entries) != 0 {
		t.Fatalf("unmapped identity claim was treated as a known field: %+v", role)
	}
	guardStep(t, g, "api:ship/roleParcels", "unknown", "", "scope claim source is unresolved: my.role")
	configured := query(t, g, "configuredParcels")
	if configured.Incomplete {
		t.Fatalf("ordinary scope value was attributed to an identity: %+v", configured)
	}
	guardStep(t, g, "scope:ship/Parcel.configured", "call", "fn:ship/preferences", "")
}

func TestQueryPlanAndExecutedNamedFiltersAreDistinct(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id state: String previous: String }
api found(key: String): String { return Parcel.find(previous: key).state }
api changed(key: String, next: String): Int {
 val q = Parcel.where(previous: key)
 return q.updateMany(state: next)
}
api unused(key: String): Int {
 val q = Parcel.where(previous: key)
 return Parcel.count()
}
api countState(current: String): Int { return Parcel.where(it.state == current).count() }`)
	r := query(t, g, "Parcel.previous")
	requireUse(t, r, "api:ship/found", "filter")
	requireUse(t, r, "api:ship/changed", "filter")
	requireUse(t, r, "api:ship/unused", "query-reference")
	for _, entry := range r.Entries {
		if entry.ID == "api:ship/unused" && slices.Contains(entry.Uses, "filter") {
			t.Fatalf("unused builder reported as an executed filter: %v", entry)
		}
	}
	r = query(t, g, "Parcel.state")
	requireUse(t, r, "api:ship/changed", "write")
	requireUse(t, r, "api:ship/countState", "filter")
}

func TestCRUDAndExplicitUpdatesExposeGeneratedEffects(t *testing.T) {
	g := fixture(t, "shop", `model Task @crud @soft {
 id: Int @id @auto
 state: String = "ready" @beforeSave { it = it.trim() }
 updatedAt: DateTime
}
api change(id: Int, next: String): Int { return Task.where(id: id).updateMany(state: next) }`)
	removed := query(t, g, "Task.deletedAt")
	for _, entry := range []string{"api:shop/deleteTask", "api:shop/deleteTasks"} {
		requireUse(t, removed, entry, "filter")
		requireUse(t, removed, entry, "write")
	}
	requireUse(t, removed, "api:shop/change", "filter")
	state := query(t, g, "Task.state")
	requireUse(t, state, "api:shop/createTask", "default")
	for _, entry := range []string{"api:shop/createTask", "api:shop/updateTask", "api:shop/change"} {
		requireUse(t, state, entry, "prepare")
	}
	updated := query(t, g, "Task.updatedAt")
	requireUse(t, updated, "api:shop/createTask", "create")
	requireUse(t, updated, "api:shop/updateTask", "write")
	requireUse(t, updated, "api:shop/change", "write")
}

func TestDatabaseGeneratedIntegerCreateEffects(t *testing.T) {
	g := fixture(t, "work", `model Job @crud @noTime {
 id: Int @auto
 jobKey: Int @serial
 name: String
}
model Sequence @crud(only: [create]) @noTime { id: Int @id @auto }
api submit(name: String): Job { return Job.create(name: name) }
api submitAlternate(name: String): Job { return create(Job, name: name) }
api submitLiteralBatch(name: String): [Job] { return Job.createMany([Job { name: name }]) }
api submitRuntimeBatch(rows: [Job]): [Job] { return createMany(Job, rows) }
api submitEmptyBatch(): [Job] { return Job.createMany([]) }`)
	jobEntries := []string{
		"api:work/createJob",
		"api:work/submit",
		"api:work/submitAlternate",
		"api:work/submitLiteralBatch",
		"api:work/submitRuntimeBatch",
	}
	for _, sample := range []struct {
		field   string
		entries []string
	}{
		{"Job.id", jobEntries},
		{"Job.jobKey", jobEntries},
		{"Sequence.id", []string{"api:work/createSequence"}},
	} {
		t.Run(sample.field, func(t *testing.T) {
			report := query(t, g, sample.field)
			for _, entry := range report.Entries {
				want := slices.Contains(sample.entries, entry.ID)
				if slices.Contains(entry.Uses, "default") != want || slices.Contains(entry.Uses, "create") {
					t.Errorf("unexpected create effects for %s: %+v", sample.field, entry)
				}
			}
			for _, entry := range sample.entries {
				requireUse(t, report, entry, "default")
				guardStep(t, g, entry, "default", "field:work/"+sample.field, "database default")
			}
		})
	}
}

func TestEmptyCreateBatchDoesNotInvokeStorageDefaults(t *testing.T) {
	g := fixture(t, "work", `model Receipt { id: UUID @id @auto label: String }
api empty(): [Receipt] { return Receipt.createMany([]) }
api named(): [Receipt] { return createMany(Receipt, []) }
api submit(rows: [Receipt]): [Receipt] { return Receipt.createMany(rows) }`)
	expected := []string{"api:work/submit"}
	requireRuntimeEntries(t, g, expected, expected)
	if got := g.UnresolvedEntries(); !slices.Equal(got, expected) {
		t.Errorf("only the runtime batch has unknown row fields: %v", got)
	}
	for _, name := range []string{"empty", "named"} {
		node := g.nodes["api:work/"+name]
		if slices.ContainsFunc(node.Steps, func(s Step) bool { return s.Kind == "query" }) {
			t.Errorf("literal empty batch never runs SQL: %+v", node.Steps)
		}
	}
}

func TestPlainPrimaryKeyCreateEffectUsesExplicitValue(t *testing.T) {
	g := fixture(t, "work", `model ManualJob @crud(only: [create]) @noTime { id: Int @id }
api submit(id: Int): ManualJob { return ManualJob.create(id: id) }`)
	report := query(t, g, "ManualJob.id")
	requireUse(t, report, "api:work/createManualJob", "create")
	requireUse(t, report, "api:work/submit", "create")
	for _, entry := range report.Entries {
		if slices.Contains(entry.Uses, "default") {
			t.Errorf("ordinary primary key was reported as generated: %+v", entry)
		}
	}
}

func TestInferredPredicatesRetainGroupAndOrdering(t *testing.T) {
	g := fixture(t, "ship", `model Parcel { id: Int @id }
api listParcelsByCreatedAtBetweenOrIdOrderByUpdatedAtDesc(start: DateTime, end: DateTime, id: Int): [Parcel]`)
	name := "api:ship/listParcelsByCreatedAtBetweenOrIdOrderByUpdatedAtDesc"
	requireUse(t, query(t, g, "Parcel.createdAt"), name, "filter")
	n := g.nodes[name]
	var groups []int
	for _, step := range n.Steps {
		if step.Kind == "filter" {
			groups = append(groups, step.Within)
		}
	}
	if len(groups) != 2 || groups[0] == 0 || groups[1] == 0 || groups[0] == groups[1] {
		t.Fatalf("OR groups were flattened: %+v", n.Steps)
	}
	if !slices.ContainsFunc(n.Steps, func(step Step) bool {
		return step.Kind == "order" && step.Target == "field:ship/Parcel.updatedAt" && step.Value == "desc"
	}) {
		t.Fatal("missing typed descending order")
	}
}

func TestIdlePredicateDoesNotReadItsRow(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id state: String }
api idle(state: String): Int {
 val q = Parcel.where { row -> row.state == state }
 return Parcel.count()
}`)
	r := query(t, g, "Parcel.state")
	if len(r.Entries) != 1 || !slices.Equal(r.Entries[0].Uses, []string{"query-reference"}) {
		t.Fatalf("the unevaluated SQL row leaked a read or filter: %v", r.Entries)
	}
}

func TestDateParsingChecksInputWithoutInventingAClock(t *testing.T) {
	g := fixture(t, "clock", `model Entry { id: Int @id stamp: DateTime }
api parsed(text: String): Int { return Entry.where(it.createdAt >= time.parse(text, "2006")).count() }
api elapsed(stamp: DateTime): Duration { return time.since(stamp) }`)
	for id, expected := range map[string][]string{
		"api:clock/parsed":  {"check:time.parse"},
		"api:clock/elapsed": {"clock:time.since", "check:time.since"},
	} {
		var actual []string
		for _, step := range g.nodes[id].Steps {
			if step.Kind == "clock" || step.Kind == "check" {
				actual = append(actual, step.Kind+":"+step.Value)
			}
		}
		if !slices.Equal(actual, expected) {
			t.Fatalf("%s time dependencies = %v, want %v", id, actual, expected)
		}
	}
}

func TestDeclaredRawAndUpsertCallablesUseTheirBindings(t *testing.T) {
	g := fixture(t, "names", `
fn raw(value: Int): Result<Int> @native
fn upsert(value: Int): Int { return value }
api execute(value: Int): Int { return raw(upsert(value))? }
`)
	const entry = "api:names/execute"
	guardStep(t, g, entry, "call", "fn:names/raw", "")
	guardStep(t, g, entry, "call", "fn:names/upsert", "")
	for _, step := range g.nodes[entry].Steps {
		if step.Kind == "query" || step.Kind == "upsert" || step.Kind == "unknown" {
			t.Fatalf("declared callable was treated as a query: %+v", step)
		}
	}
}

func TestGeneratedQueriesUseOnlyServiceModels(t *testing.T) {
	g := fixture(t, "remote/items", `model Task @noTime { id: Int @id region: Int }`,
		"local/models", `model TaskByRegion @noTime @crud(only: [delete]) { id: Int @id }`,
		"local/api", `api deleteTaskByRegion(id: Int): Int`)
	requireUse(t, query(t, g, "TaskByRegion.id"), "api:local/deleteTaskByRegion", "filter")
	if r := query(t, g, "Task.region"); len(r.Entries) != 0 {
		t.Fatal(r.Entries)
	}

	g = fixture(t, "remote/model", `model Tasks @noTime { id: Int @id }`,
		"local/model", `model Task @noTime { id: Int @id }`, "local/api", `api listTasks(): [Task]`)
	requireUse(t, query(t, g, "Task"), "api:local/listTasks", "query")
	if r := query(t, g, "Tasks"); len(r.Entries) != 0 {
		t.Fatal(r.Entries)
	}
}

func TestGeneratedOwnershipUsesOnlyEffectiveHandlers(t *testing.T) {
	g := fixture(t, "shop", `model Owner @noTime @withAuth(stores: [id], default: true) { id: Int @id }
model Task @crud @soft @auth(own: "ownerId") { id: Int @id @auto ownerId: Int state: String }
api countTasksByState(state: String): Int
api countTasksById(id: Int): Int @auth
api change(id: Int, next: String): Int @auth { return Task.where(id: id).updateMany(state: next) }`)
	report := query(t, g, "Task.ownerId")
	for _, name := range []string{"getTask", "listTasks", "updateTask", "deleteTask", "deleteTasks", "countTasksByState"} {
		requireUse(t, report, "api:shop/"+name, "filter")
	}
	requireUse(t, report, "api:shop/createTask", "check")
	for _, entry := range report.Entries {
		if entry.ID == "api:shop/change" || entry.ID == "api:shop/countTasksById" {
			t.Fatalf("inherited an ownership predicate onto %v", entry)
		}
	}
}

func TestScopedOrderAndFindModifiersAreCarriedIntoExecution(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime {
 id: Int @id
 state: String @sortable
 scope sorted = where(state: "ready").orderBy(id.asc).limit(2)
}
api ready(): [Parcel] @scope(sorted) { return Parcel.all() }
api reused(key: Int): [Parcel] {
 val q = Parcel.where()
 val first = q.find(id: key, order: state.desc, limit: 1)
 return q.all()
}`)
	requireUse(t, query(t, g, "Parcel.id"), "api:ship/ready", "order")
	n := g.nodes["api:ship/reused"]
	var filters, orders int
	for _, step := range n.Steps {
		switch {
		case step.Kind == "filter" && step.Target == "field:ship/Parcel.id":
			filters++
		case step.Kind == "order" && step.Target == "field:ship/Parcel.state" && step.Value == "desc":
			orders++
		}
	}
	if filters != 2 || orders != 2 {
		t.Fatalf("the first find did not persist its filter and order: %+v", n.Steps)
	}
}

func TestConditionalBuilderReassignmentIsUnresolved(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id state: String }
api uncertain(flag: Boolean, key: Int): Int {
 var q = Parcel.where(id: key)
 if flag { q = Parcel.where(state: "ready") }
 return q.count()
}`)
	if !query(t, g, "uncertain").Incomplete {
		t.Fatal("a conditional builder reassignment must be marked unresolved")
	}
	requireUse(t, query(t, g, "Parcel.state"), "api:ship/uncertain", "query-reference")
}

func TestConditionalBuilderMutationKeepsItsBranch(t *testing.T) {
	g := fixture(t, "metric", `model Metric @noTime { id: Int @id value: Int }
api outside(flag: Boolean): Int {
 val query = Metric.where(id: 1)
 if flag { query.where(value: 3) }
 return query.count()
}
api inside(flag: Boolean, useQuery: Boolean): Int {
 val query = Metric.where(id: 1)
 if flag {
  query.where(value: 3)
  if useQuery { return query.count() }
 }
 return 0
}`)
	for name, expected := range map[string]struct {
		branch     string
		incomplete bool
	}{"outside": {"flag", true}, "inside": {"useQuery", false}} {
		entry := "api:metric/" + name
		requireUse(t, query(t, g, "Metric.value"), entry, "filter")
		if report := query(t, g, entry); report.Incomplete != expected.incomplete {
			t.Fatalf("wrong completeness for %s: %+v", entry, report)
		}
		node := g.nodes[entry]
		if !slices.ContainsFunc(node.Steps, func(step Step) bool {
			return step.Kind == "filter" && step.Target == "field:metric/Metric.value" &&
				step.Within > 0 && node.Steps[step.Within-1].Value == expected.branch
		}) {
			t.Fatalf("lost the conditional filter location for %s: %+v", entry, node.Steps)
		}
		if expected.incomplete && !slices.ContainsFunc(node.Steps, func(step Step) bool {
			return step.Kind == "unknown" && step.Value == "query builder conditions depend on another control path"
		}) {
			t.Fatalf("missing explanation of conditional query provenance: %+v", node.Steps)
		}
	}
}

func TestImplicitListenerAndLoopBindings(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime { id: Int @id state: String }
model Audit @noTime { id: Int @id @auto parcelId: Int }
event Shipped(parcelId: Int)
on Shipped { Audit.create(parcelId: it.parcelId) }
api ship(): Int {
 for parcel in Parcel.all() {
  if parcel.state == "ready" { emit Shipped(parcelId: parcel.id) }
 }
 return 1
}`)
	const entry = "api:ship/ship"
	requireUse(t, query(t, g, "Parcel.state"), entry, "read")
	requireUse(t, query(t, g, "Parcel.id"), entry, "read")
	requireUse(t, query(t, g, "Audit.parcelId"), entry, "create")
	node := g.nodes[entry]
	for _, step := range node.Steps {
		if step.Kind == "emit" {
			if step.Within == 0 {
				t.Fatal("delivery is missing its conditional context")
			}
			branch := node.Steps[step.Within-1]
			if branch.Kind != "branch" || branch.Within == 0 || node.Steps[branch.Within-1].Kind != "loop" {
				t.Fatalf("condition is missing its loop context: %+v", node.Steps)
			}
			return
		}
	}
	t.Fatal("missing delivery")
}

func TestFunctionStyleQueriesAndExplicitDefaults(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime {
 id: Int @id @auto
 state: String = "ready"
 trackers: [Tracker] @by(id -> parcelId)
 val trackerCount: Int get @count(trackers)
}
model Tracker @noTime { id: Int @id parcelId: Int }
fn value(key: String): String { return key }
api found(key: String): String { return find(Parcel, state: value(key)).state }
api manual(key: String): Parcel { return Parcel.create(state: value(key)) }
api defaulted(): Parcel { return Parcel.create() }
api batch(rows: [Parcel]): [Parcel] { return createMany(Parcel, rows) }`)
	r := query(t, g, "Parcel.state")
	requireUse(t, r, "api:ship/found", "filter")
	requireUse(t, r, "api:ship/manual", "create")
	requireUse(t, r, "api:ship/defaulted", "default")
	for _, entry := range r.Entries {
		if entry.ID == "api:ship/manual" && slices.Contains(entry.Uses, "default") {
			t.Fatalf("an explicitly supplied field was reported as defaulted: %+v", entry)
		}
	}
	if r := query(t, g, "Parcel.trackerCount"); slices.ContainsFunc(r.Entries, func(entry Entry) bool {
		return slices.Contains(entry.Uses, "default") || slices.Contains(entry.Uses, "create")
	}) {
		t.Fatalf("a computed field was reported as stored: %+v", r.Entries)
	}
	found := g.nodes["api:ship/found"]
	if !slices.ContainsFunc(found.Steps, func(step Step) bool {
		return step.Kind == "filter" && step.Value == "value(key)"
	}) || !slices.ContainsFunc(found.Steps, func(step Step) bool {
		return step.Kind == "call" && step.Target == "fn:ship/value"
	}) {
		t.Fatalf("missing named value or the call that evaluates it: %+v", found.Steps)
	}
	batch := query(t, g, "batch")
	if !batch.Incomplete || !slices.ContainsFunc(g.nodes["api:ship/batch"].Steps, func(step Step) bool {
		return step.Kind == "unknown" && step.Value == "createMany row values and presence"
	}) {
		t.Fatalf("missing unresolved batch field set: %+v", batch)
	}
}

func TestModelOwnershipAcceptsAnIdentifier(t *testing.T) {
	g := fixture(t, "shop", `model Owner @noTime @withAuth(stores: [id], default: true) { id: Int @id }
model Note @noTime @crud @auth(subject: Owner, own: ownerId) {
 id: Int @id @auto
 ownerId: Int
}`)
	r := query(t, g, "Note.ownerId")
	requireUse(t, r, "api:shop/getNote", "filter")
	requireUse(t, r, "api:shop/createNote", "check")
}

func TestScopeIsOnlyAppliedToItsDeclaredModel(t *testing.T) {
	g := fixture(t, "feed", `model Entry @noTime {
 id: Int @id
 visible: Boolean
 scope allowed = where(visible: true)
}
model Flag @noTime {
 id: Int @id
 enabled: Boolean
 scope allowed = where(enabled: true)
 scope count = where(enabled: true)
}
api visible(): [Entry] @scope(allowed) {
 val total = Flag.count()
 return Entry.all()
}`)
	requireUse(t, query(t, g, "Entry.visible"), "api:feed/visible", "filter")
	if r := query(t, g, "Flag.enabled"); len(r.Entries) != 0 {
		t.Fatalf("a scope was selected by another model's annotation or by the builtin method name: %+v", r.Entries)
	}
}

func TestScalarAggregateReadsTheSelectedColumn(t *testing.T) {
	g := fixture(t, "metric", `model Metric @noTime { id: Int @id value: Int }
val value = 1
api total(): Int { return Metric.where(id > 0).sum { row -> row.value } }
api minimum(): Int { return Metric.min(it.value) }
api average(): Float { return Metric.avg(value) }`)
	result := query(t, g, "Metric.value")
	if len(result.Entries) != 3 {
		t.Fatalf("unexpected aggregate reads: %+v", result.Entries)
	}
	for _, entry := range result.Entries {
		if !slices.Equal(entry.Uses, []string{"column"}) {
			t.Fatalf("unexpected column use for %s: %v", entry.ID, entry.Uses)
		}
		if r := query(t, g, entry.ID); r.Incomplete {
			t.Fatalf("typed aggregate %s remains unresolved: %+v", entry.ID, r)
		}
		if slices.ContainsFunc(g.nodes[entry.ID].Steps, func(step Step) bool {
			return step.Kind == "read"
		}) {
			t.Fatalf("column selector was evaluated as a runtime expression: %+v", g.nodes[entry.ID].Steps)
		}
	}
	requireUse(t, query(t, g, "Metric.id"), "api:metric/total", "filter")
}

func TestGroupedQueryUsesCheckedKeysAggregateInputsAndScopes(t *testing.T) {
	g := fixture(t, "metric", `model Metric @noTime @soft {
 id: Int @id
 bucket: Int
 value: Int
 score: Int
 enabled: Boolean
 scope enabledOnly = where(enabled: true)
}
type Summary { bucket: Int total: Int count: Int }
fn threshold(minimum: Int): Int { return minimum }
api grouped(minimum: Int): [Summary] @scope(enabledOnly) {
 val input = Metric.where(id > 0)
 return input.groupBy { it.bucket }.select {
  Summary { bucket: it.key, total: it.sum { it.value }, count: it.count() }
 }.having { it.max { it.score } > threshold(minimum) && it.count() > 0 }
}`)
	const entry = "api:metric/grouped"
	for field, use := range map[string]string{
		"id": "filter", "bucket": "column", "value": "column",
		"score": "filter", "enabled": "filter", "deletedAt": "filter",
	} {
		requireUse(t, query(t, g, "Metric."+field), entry, use)
	}
	if r := query(t, g, entry); r.Incomplete {
		t.Fatalf("checked group query remains unresolved: %+v", r)
	}
	node := g.nodes[entry]
	if !slices.ContainsFunc(node.Steps, func(step Step) bool {
		return step.Kind == "call" && step.Target == "fn:metric/threshold" &&
			step.Within > 0 && node.Steps[step.Within-1].Kind == "predicate-group"
	}) {
		t.Fatalf("missing independently evaluated HAVING input: %+v", node.Steps)
	}
}

func TestNamedAndPrimaryLoadsRecordEffectiveFilters(t *testing.T) {
	g := fixture(t, "notes", `model Note @noTime @soft {
 id: Int @id
 accountId: Int
 where: String
}
api byNamed(id: Int, classification: String): [Note] { return Note.load(accountId: id, where: classification) }
api byPrimary(id: Int): Note? { return Note.load(id) }
api byWhere(classification: String): Int { return Note.where(where: classification).count() }`)
	for _, field := range []string{"accountId", "where", "deletedAt"} {
		requireUse(t, query(t, g, "Note."+field), "api:notes/byNamed", "filter")
	}
	for _, field := range []string{"id", "deletedAt"} {
		requireUse(t, query(t, g, "Note."+field), "api:notes/byPrimary", "filter")
	}
	requireUse(t, query(t, g, "Note.where"), "api:notes/byWhere", "filter")
}

func TestDeleteRetainsCompoundPredicatesAndSoftDeleteEffects(t *testing.T) {
	g := fixture(t, "notes", `model Note @noTime @soft { id: Int @id active: Boolean title: String }
api remove(prefix: String): Int { return Note.deleteMany(where: !it.active || it.title.startsWith(prefix)) }`)
	const entry = "api:notes/remove"
	for _, field := range []string{"active", "title", "deletedAt"} {
		requireUse(t, query(t, g, "Note."+field), entry, "filter")
	}
	requireUse(t, query(t, g, "Note.deletedAt"), entry, "write")
	if !slices.ContainsFunc(g.nodes[entry].Steps, func(step Step) bool {
		return step.Kind == "delete" && step.Target == "model:notes/Note"
	}) {
		t.Fatalf("missing the delete terminal: %+v", g.nodes[entry].Steps)
	}
}

func TestExplicitCRUDOverrideOwnsTheEntry(t *testing.T) {
	g := fixture(t, "notes", `model Note @noTime @crud { id: Int @id }
api getNote(): Int @stream @native`)
	r := query(t, g, "getNote")
	if !r.Incomplete || len(r.Nodes) != 1 {
		t.Fatalf("native override inherited automatic CRUD dependencies: %+v", r)
	}
	if slices.ContainsFunc(r.Nodes[0].Steps, func(step Step) bool { return step.Kind == "query" }) {
		t.Fatal("an automatic handler replaced the native override in the graph")
	}
	if n := g.nodes["api:notes/listNotes"]; n == nil || n.Origin != "Note @crud" {
		t.Fatalf("the unrelated automatic list entry is missing: %+v", n)
	}
}

func TestOrderingDistinguishesDirectionFromQualifiedColumnName(t *testing.T) {
	g := fixture(t, "scores", `model Score @noTime { id: Int @id desc: Int }
model Ranked @noTime { id: Int @id desc: Int it: Int }
model RankHistory @noTime { id: Int @id resultId: Int }
model Related @noTime { id: Int @id desc: Int historyId: Int it: RankHistory @by(historyId -> id) }
model ResultRow @noTime {
 id: Int @id
 desc: Int
 history: [RankHistory] @by(id -> resultId)
 val it: Int get @count(history)
 scope sorted = orderBy(it.desc)
}
api scores(): [Score] { return Score.orderBy(it.desc).all() }
api ranked(): [Ranked] { return Ranked.orderBy(it.desc).all() }
api related(): [Related] { return Related.orderBy(it.desc).all() }
api results(): [ResultRow] @scope(sorted) { return ResultRow.all() }`)
	for _, test := range []struct{ entry, field, direction string }{
		{"scores", "Score.desc", "asc"},
		{"ranked", "Ranked.it", "desc"},
		{"related", "Related.desc", "asc"},
		{"results", "ResultRow.desc", "asc"},
	} {
		id := "api:scores/" + test.entry
		requireUse(t, query(t, g, test.field), id, "order")
		r := query(t, g, id)
		if r.Incomplete || !slices.ContainsFunc(r.Nodes, func(node *Node) bool {
			return slices.ContainsFunc(node.Steps, func(step Step) bool {
				return step.Kind == "order" && step.Target == "field:scores/"+test.field && step.Value == test.direction
			})
		}) {
			t.Fatalf("wrong order direction or column in %s: %+v", id, r)
		}
	}
}

func TestModelLetDoesNotInventAQuery(t *testing.T) {
	g := fixture(t, "notes", `model Note @noTime { id: Int @id score: Int }
api format(note: Note): Int { return note.let { it.score } }
api loadAndFormat(id: Int): Int? { return Note.load(id)?.let { it.score } }`)
	requireUse(t, query(t, g, "Note.score"), "api:notes/format", "read")
	requireUse(t, query(t, g, "Note.score"), "api:notes/loadAndFormat", "read")
	requireUse(t, query(t, g, "Note.id"), "api:notes/loadAndFormat", "filter")
	for _, name := range []string{"format", "loadAndFormat"} {
		node := g.nodes["api:notes/"+name]
		if slices.ContainsFunc(node.Steps, func(step Step) bool {
			return step.Kind == "query" && step.Value == "let"
		}) {
			t.Fatalf("runtime let was reported as a database query: %+v", node.Steps)
		}
	}
}

func TestPredicateColumnCannotReferenceASameNamedFunction(t *testing.T) {
	g := fixture(t, "notes", `model Note @noTime { id: Int @id score: Int }
fn score(): Int { return 1 }
api measured(minimum: Int): Int { return Note.where(score >= minimum).count() }
api estimated(): Int { return score() }`)
	requireUse(t, query(t, g, "Note.score"), "api:notes/measured", "filter")
	function := query(t, g, "fn:notes/score")
	requireUse(t, function, "api:notes/estimated", "call")
	if len(function.Entries) != 1 {
		t.Fatalf("SQL column created a function dependency: %+v", function.Entries)
	}
}

func TestColumnSelectorsDoNotReadASameNamedGlobal(t *testing.T) {
	g := fixture(t, "notes", `val score = 10
model Note @noTime { id: Int @id score: Int }
api threshold(minimum: Int): Int { return Note.where(score >= minimum).count() }
api globalThreshold(): Int { return Note.where(score >= score).count() }
api byScore(): [Note] { return Note.orderBy(score.desc).all() }`)
	const globalReader = "api:notes/globalThreshold"
	r := query(t, g, "global:notes/score")
	requireUse(t, r, globalReader, "read")
	if len(r.Entries) != 1 {
		t.Fatalf("a SQL column selector was treated as a Go value: %+v", r.Entries)
	}
	node := g.nodes[globalReader]
	reads := 0
	for _, step := range node.Steps {
		if step.Kind == "read" && step.Target == "global:notes/score" {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("expected exactly one runtime read of the comparison value: %+v", node.Steps)
	}
	field := query(t, g, "Note.score")
	requireUse(t, field, "api:notes/threshold", "filter")
	requireUse(t, field, globalReader, "filter")
	requireUse(t, field, "api:notes/byScore", "order")
}

func TestListRequestFieldsFollowWire(t *testing.T) {
	for _, sample := range []struct {
		name, model, route, declaration string
		usesCRUD                        bool
	}{
		{"automatic", "Parcel", "listParcels", "", true},
		{"derived signature", "Parcel", "listParcels", `api listParcels`, true},
		{"route policy", "Parcel", "listParcels", `api listParcels(): [Parcel] @paginate @rateLimit(max: 3, window: 1m)`, true},
		{"decorated CRUD", "TaskByRegion", "listTaskByRegions", `api listTaskByRegions(): [TaskByRegion] @paginate(defaultPageSize: 7) @rateLimit(max: 3, window: 1m)`, true},
		{"inferred replacement", "Parcel", "listParcels", `api listParcels(): [Parcel] @scope(visible)`, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			source := "model " + sample.model + ` @noTime @crud(only: [list]) {
 id: Int @id
 state: String @filterable
 rank: Int @sortable
 enabled: Boolean
 scope visible = where(enabled: true)
}
` + sample.declaration
			result, catalog := checkedGuardFixture(t, "ship", source)
			method := catalog.APIs[sample.route]
			if method == nil || method.Mode != "page" || method.Result != "["+sample.model+"]" {
				t.Fatalf("unexpected wire contract for %s: %+v", sample.route, method)
			}
			if sample.name == "decorated CRUD" && method.Params["pageSize"].Missing().Default != "7" {
				t.Fatalf("CRUD decoration lost its page size: %+v", method.Params["pageSize"])
			}
			filterable := len(method.Filters["state"]) != 0
			sortable := slices.Contains(method.Sorters, "rank")
			if filterable != sample.usesCRUD || sortable != sample.usesCRUD {
				t.Fatalf("fixture selected the wrong route capabilities: %+v", method)
			}

			g := Build(result, catalog)
			entry := "api:ship/" + sample.route
			for _, field := range []struct {
				name, use string
				want      bool
			}{
				{"state", "filter", filterable},
				{"rank", "order", sortable},
			} {
				target := "field:ship/" + sample.model + "." + field.name
				report := query(t, g, target)
				if got := hasEntryUse(report, entry, field.use); got != field.want {
					t.Errorf("%s %s of %s = %t, wire capability = %t: %+v", entry, field.use, field.name, got, field.want, report.Entries)
				} else if field.want {
					guardStep(t, g, entry, field.use, target, "if requested")
				}
			}
			if !sample.usesCRUD {
				requireUse(t, query(t, g, "field:ship/Parcel.enabled"), entry, "filter")
			}
		})
	}
}

func TestScopePrecedesInferredListOrder(t *testing.T) {
	g := fixture(t, "ship", `model Parcel @noTime {
 id: Int @id
 rank: Int
 scope prioritized = orderBy(rank.desc)
}
model Shipment @noTime {
 id: Int @id
 rank: Int
 scope prioritized = orderBy(rank.asc)
}
api listParcelsOrderByIdAsc @scope(prioritized)
api listShipmentsOrderByIdAsc @scope(prioritized)
api browseMixed(): [Parcel] @scope(prioritized) {
 val _ = Shipment.count()
 return Parcel.all()
}`)
	const parcels = "api:ship/listParcelsOrderByIdAsc"
	const shipments = "api:ship/listShipmentsOrderByIdAsc"
	const mixed = "api:ship/browseMixed"
	node := g.nodes[parcels]
	if node == nil {
		t.Fatalf("missing behavior node %s", parcels)
	}
	steps := node.Steps
	scope := slices.IndexFunc(steps, func(step Step) bool {
		return step.Kind == "scope" && step.Target == "scope:ship/Parcel.prioritized"
	})
	order := slices.IndexFunc(steps, func(step Step) bool {
		return step.Kind == "order" && step.Target == "field:ship/Parcel.id"
	})
	page := slices.IndexFunc(steps, func(step Step) bool {
		return step.Kind == "pagination" && step.Target == "model:ship/Parcel"
	})
	if scope < 0 || order <= scope || page <= order {
		t.Errorf("expected scoped order, inferred order, then page, got %+v", steps)
	}
	guardStep(t, g, "scope:ship/Parcel.prioritized", "order", "field:ship/Parcel.rank", "desc")
	guardStep(t, g, "scope:ship/Shipment.prioritized", "order", "field:ship/Shipment.rank", "asc")

	parcelRank := query(t, g, "field:ship/Parcel.rank")
	shipmentRank := query(t, g, "field:ship/Shipment.rank")
	requireUse(t, parcelRank, parcels, "order")
	requireUse(t, parcelRank, mixed, "order")
	requireUse(t, shipmentRank, shipments, "order")
	requireUse(t, query(t, g, "model:ship/Shipment"), mixed, "query")
	if hasEntryUse(parcelRank, shipments, "order") ||
		hasEntryUse(shipmentRank, parcels, "order") ||
		hasEntryUse(shipmentRank, mixed, "order") {
		t.Fatalf("scope attached to an unrelated model query: parcels %+v, shipments %+v", parcelRank.Entries, shipmentRank.Entries)
	}
}

func hasEntryUse(report *Report, entry, use string) bool {
	return slices.ContainsFunc(report.Entries, func(candidate Entry) bool {
		return candidate.ID == entry && slices.Contains(candidate.Uses, use)
	})
}

func TestInstanceMutationsFilterByDeclaredPrimaryKey(t *testing.T) {
	g := fixture(t, "inventory", `model Entry @noTime { entryKey: Int @id total: Int }
model Record @noTime { id: Int total: Int }
fn write(row: Entry, value: Int): Int {
 val alias = row
 return transaction { alias.update(total: value) }
}
api writeFromRow(row: Entry, value: Int): Int { return write(row, value) }
api deleteFromRow(row: Entry): Int { return row.delete() }
api saveFromRow(row: Entry): Int { row.save() return 1 }
api updateBatch(value: Int): Int {
 val matches = Entry.where(total > 0)
 val alias = matches
 return alias.updateMany(total: value)
}
api updateKeyless(value: Int): Int { return Record.updateMany(where: it.total > 0, total: value) }`)
	const key = "field:inventory/Entry.entryKey"
	report := query(t, g, key)
	for _, entry := range []string{"writeFromRow", "deleteFromRow", "saveFromRow"} {
		requireUse(t, report, "api:inventory/"+entry, "filter")
	}
	if len(report.Entries) != 3 {
		t.Fatalf("unbounded builder update gained an implicit primary key filter: %+v", report.Entries)
	}
	if report := query(t, g, "Record.id"); len(report.Entries) != 0 {
		t.Fatalf("ordinary id was treated as a primary key: %+v", report.Entries)
	}
	const helper = "fn:inventory/write"
	filter := guardStep(t, g, helper, "filter", key, "instance primary key")
	if filter.Within == 0 || g.nodes[helper].Steps[filter.Within-1].Kind != "transaction" {
		t.Fatalf("instance key filter lost its transaction: %+v", filter)
	}
}

func TestPartialInstanceMutationDoesNotInventAPrimaryKey(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "inventory", `model Entry @noTime { id: Int @id total: Int }
api deleteFromRow(row: Entry): Int { return row.delete() }`)
	result.Files[0].Models[0].Fields[0].Directives = nil
	g := Build(result, catalog)
	const entry = "api:inventory/deleteFromRow"
	guardStep(t, g, entry, "unknown", "model:inventory/Entry", "instance primary key")
	if report := query(t, g, "Entry.id"); len(report.Entries) != 0 {
		t.Fatalf("incomplete model invented an instance key: %+v", report.Entries)
	}
}

func TestCompoundHavingPreservesSQLAndRuntimeReads(t *testing.T) {
	g := fixture(t, "analytics", `model Sales @noTime {
 id: Int @id
 region: Int
 revenue: Int
 review: Int?
}
model Rule @noTime { id: Int @id minimum: Int }
type Rollup { region: Int total: Int }
fn threshold(rule: Rule): Int { return rule.minimum }
api summarize(rule: Rule): [Rollup] {
 return Sales.groupBy { it.region }.select {
  Rollup { region: it.key, total: it.sum { it.revenue } }
 }.having { it.max { it.review } != null || it.sum { it.revenue } > threshold(rule) }
  .having { it.key > 0 }
}`)
	const entry = "api:analytics/summarize"
	forward := query(t, g, entry)
	if forward.Incomplete {
		t.Fatalf("known grouping gained unknown effects: %+v", forward)
	}
	for _, sample := range []struct{ field, use string }{
		{"Sales.region", "column"}, {"Sales.region", "filter"}, {"Sales.revenue", "column"},
		{"Sales.revenue", "filter"}, {"Sales.review", "filter"}, {"Rule.minimum", "read"},
	} {
		reverse := query(t, g, sample.field)
		if len(reverse.Entries) != 1 || slices.Contains(reverse.Entries[0].Uses, "write") {
			t.Fatalf("wrong field use for %s: %+v", sample.field, reverse.Entries)
		}
		requireUse(t, reverse, entry, sample.use)
		if !slices.ContainsFunc(forward.Nodes, func(node *Node) bool {
			return node.ID == "field:analytics/"+sample.field
		}) {
			t.Fatalf("missing forward dependency %s", sample.field)
		}
	}
}
