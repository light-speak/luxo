package behavior

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestWriteRulesDoNotApplyScalarChecksToListsOrDerivedValues(t *testing.T) {
	for _, f := range []*ast.FieldDecl{
		{},
		{Type: &ast.TypeRef{Name: "String", IsList: true}},
		{Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
	} {
		f.Directives = []*ast.Directive{{Name: "notBlank"}}
		w := walker{node: &Node{}}
		w.writeRules("field:stories/Article.tags", f)
		if len(w.node.Steps) != 0 {
			t.Fatal(w.node.Steps)
		}
	}
}

func TestSelectedAuthenticationSubjectAffectsEveryEffectivePolicy(t *testing.T) {
	const source = `model User @noTime @withAuth(stores: [id], default: true) @crud(only: [get]) { id: Int @id }
model Admin @noTime @withAuth(stores: [id]) { id: Int @id }
model Directory @noTime @withAuth(stores:[id]) @auth(subject: Admin) @crud(only:[get]) { id: Int @id }
model Invoice @noTime @auth @crud(only: [get]) { id: Int @id }
api countUsers(): Int
api who(): Int @auth { return 1 }
api named(): Int @auth(subject: User) { return 2 }
api countInvoices(): Int
fn ping(): Int @auth @service { return 1 }`
	next := strings.Replace(strings.Replace(source, ", default: true", "", 1), "Admin @noTime @withAuth(stores: [id])", "Admin @noTime @withAuth(stores: [id], default: true)", 1)
	a, b := fixture(t, "accounts", source), fixture(t, "accounts", next)
	want := []string{"api:accounts/countInvoices", "api:accounts/getInvoice", "api:accounts/who", "service:accounts/ping"}
	var affected []string
	for _, item := range a.Diff(b) {
		affected = append(affected, item.Entries...)
	}
	slices.Sort(affected)
	if !slices.Equal(slices.Compact(affected), want) {
		t.Fatal(affected)
	}
	for _, id := range want {
		requireUse(t, query(t, a, "model:accounts/User"), id, "auth-subject")
		requireUse(t, query(t, b, "model:accounts/Admin"), id, "auth-subject")
	}
	requireUse(t, query(t, b, "model:accounts/User"), "api:accounts/named", "auth-subject")
	for _, g := range []*Graph{a, b} {
		for _, entry := range []string{"api:accounts/getUser", "api:accounts/countUsers"} {
			requireUse(t, query(t, g, "model:accounts/User"), entry, "auth-subject")
		}
		requireUse(t, query(t, g, "model:accounts/Admin"), "api:accounts/getDirectory", "auth-subject")
		for _, step := range g.nodes["api:accounts/getDirectory"].Steps {
			if step.Kind == "auth-subject" && step.Target != "model:accounts/Admin" {
				t.Fatal(step)
			}
		}
	}
}

func TestAutomaticUUIDPreparationFromCRUDAndBatch(t *testing.T) {
	const code = `fn prepare(v: UUID): UUID { throw error.NotFound }
model Hooked @noTime @crud(only: [create]) { id: UUID @id @auto @beforeSave { prepare(it) } value: Int }
api insert(value: Int): Hooked { return create(Hooked, value: value) }
api bulk(rows: [Hooked]): [Hooked] { return createMany(Hooked, rows) }`
	g := fixture(t, "shop", code)
	report := query(t, g, "Hooked.id")
	for _, id := range []string{"api:shop/createHooked", "api:shop/insert", "api:shop/bulk"} {
		requireUse(t, report, id, "create")
		requireUse(t, report, id, "prepare")
		requireUse(t, query(t, g, "fn:shop/prepare"), id, "call")
	}
	if !slices.Contains(report.UnresolvedEntries, "api:shop/bulk") {
		t.Fatal(report)
	}
}

func TestWritePreparationDiffIncludesGeneratedAndManualWritersOnly(t *testing.T) {
	const source = `model Article @noTime @crud {
  id: Int @id @auto
  title: String @maxLength(20) @pattern("private-rule-a") @beforeSave { it.trim() }
  rank: Int
}
api rename(id: Int, next: String): Int { return Article.where(id: id).update(title: next) }
api adjust(id: Int, step: Int): Int { return Article.where(id: id).update(rank: step) }
api read(id: Int): Article? { return Article.where(id: id).first() }
api batch(rows: [Article]): [Article] { return createMany(Article, rows) }`
	base := fixture(t, "stories", source)
	for _, pair := range [][2]string{
		{"it.trim()", "it"},
		{"@maxLength(20)", "@maxLength(10)"},
		{"private-rule-a", "private-rule-b"},
		{" @beforeSave { it.trim() }", ""},
		{"@maxLength(20) @pattern(\"private-rule-a\") @beforeSave { it.trim() }", ""},
	} {
		target := fixture(t, "stories", strings.Replace(source, pair[0], pair[1], 1))
		for _, diff := range [][]Change{base.Diff(target), target.Diff(base)} {
			var callers []string
			for _, item := range diff {
				callers = append(callers, item.Entries...)
			}
			slices.Sort(callers)
			if !slices.Equal(slices.Compact(callers), []string{"api:stories/batch", "api:stories/createArticle", "api:stories/rename", "api:stories/updateArticle"}) {
				t.Fatalf("change %q: got callers %v", pair, callers)
			}
		}
	}
	report := query(t, base, "Article.title")
	for _, entry := range []string{"api:stories/batch", "api:stories/createArticle", "api:stories/rename", "api:stories/updateArticle"} {
		requireUse(t, report, entry, "validate")
		requireUse(t, report, entry, "prepare")
	}
	if !slices.Contains(report.UnresolvedEntries, "api:stories/batch") {
		t.Fatal(report.UnresolvedEntries)
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "private-rule-a") {
		t.Fatal(string(data), err)
	}
}

func TestBatchCreateReportsFixedColumnsAndPreparation(t *testing.T) {
	g := fixture(t, "catalog", `
model Group @noTime { id: Int @id }
model Entry @noTime @soft {
 id: Int @id @auto
 title: String @notBlank @beforeSave { it.trim() }
 note: String? @notBlank
 status: String = "draft" @internal @notBlank
 trace: String? @internal
 groupId: Int
 group: Group @by(groupId -> id)
}
api fromLiteral(): Int { Entry.createMany([Entry { title: "fresh" groupId: 9 note: null }]) return 1 }
api fromInput(rows: [Entry]): Int { createMany(Entry, rows) return 1 }
api empty(): Int { Entry.createMany([]) return 0 }
`)
	for _, kind := range []string{"create", "prepare", "validate"} {
		report := query(t, g, "Entry.title")
		requireUse(t, report, "api:catalog/fromLiteral", kind)
		requireUse(t, report, "api:catalog/fromInput", kind)
	}
	for _, entry := range []string{"api:catalog/fromLiteral", "api:catalog/fromInput"} {
		requireUse(t, query(t, g, "Entry.note"), entry, "create")
		requireUse(t, query(t, g, "Entry.status"), entry, "default")
		requireUse(t, query(t, g, "Entry.status"), entry, "validate")
		requireUse(t, query(t, g, "Entry.groupId"), entry, "create")
		requireUse(t, query(t, g, "Entry.deletedAt"), entry, "create")
	}
	requireUse(t, query(t, g, "Entry.note"), "api:catalog/fromInput", "validate")
	for _, step := range g.nodes["api:catalog/fromLiteral"].Steps {
		if step.Target == "write:catalog/Entry/note" {
			t.Fatalf("literal null entered nullable field preparation: %+v", step)
		}
	}
	requireNoFieldEntries(t, g, "Entry.group")
	requireNoFieldEntries(t, g, "Entry.trace")
	for _, step := range g.nodes["api:catalog/empty"].Steps {
		if step.Kind == "create" || step.Kind == "default" {
			t.Fatalf("empty batch reported a column: %+v", step)
		}
	}
}

func TestInstanceSaveReportsConditionalAutomaticTimestamp(t *testing.T) {
	g := fixture(t, "catalog", `
model Entry { id: Int @id title: String updatedAt: DateTime }
model Locked { id: Int @id title: String @immutable updatedAt: DateTime }
model SoftLocked @soft { id: Int @id title: String @immutable updatedAt: DateTime }
model Unmanaged @noTime { id: Int @id title: String updatedAt: DateTime }
api saveTitle(row: Entry, title: String): Int { row.title = title row.save() return 1 }
api saveInput(row: Entry): Int { row.save() return 1 }
api saveLocked(row: Locked): Int { row.save() return 1 }
fn stamp(row: SoftLocked): Result<SoftLocked> @native
api saveSoftLocked(row: SoftLocked): Int { val stamped = stamp(row)? stamped.save() return 1 }
api saveUnmanaged(row: Unmanaged): Int { row.save() return 1 }
api readTitle(id: Int): String { return Entry.find(id).title }
`)
	const timestamp = "field:catalog/Entry.updatedAt"
	for _, entry := range []string{"api:catalog/saveInput", "api:catalog/saveTitle"} {
		requireUse(t, query(t, g, timestamp), entry, "write")
		step := guardStep(t, g, entry, "write", timestamp, "application clock")
		if step.Within == 0 || g.nodes[entry].Steps[step.Within-1].Value != "when changed fields are persisted" || !query(t, g, entry).Incomplete {
			t.Fatalf("missing save condition or lost uncertain fields: %+v", g.nodes[entry])
		}
	}
	requireUse(t, query(t, g, "SoftLocked.updatedAt"), "api:catalog/saveSoftLocked", "write")
	requireClockEntries(t, g, []string{"api:catalog/saveInput", "api:catalog/saveSoftLocked", "api:catalog/saveTitle"})
	requireNoFieldEntries(t, g, "Locked.updatedAt")
	requireNoFieldEntries(t, g, "Unmanaged.updatedAt")
}

func TestInstanceSaveReportsExplicitFieldWrites(t *testing.T) {
	g := fixture(t, "catalog", `
model Entry @noTime {
 id: Int @id
 title: String @notBlank
}
api rename(id: Int, title: String): Int {
 val row = Entry.find(id)
 row.title = title
 row.save()
 row.save()
 return 1
}
fn renameAlias(row: Entry, title: String, enabled: Boolean) {
 if enabled {
  val alias = row
  alias.title = title
  row.save()
 }
}
api renameWithAlias(row: Entry, title: String, enabled: Boolean): Int {
 renameAlias(row, title, enabled)
 return 1
}
api renameAfterRebind(row: Entry, other: Entry, title: String): Int {
 var target = row
 target = other
 target.title = title
 other.save()
 return 1
}
`)
	const field = "field:catalog/Entry.title"
	for _, entry := range []string{"api:catalog/rename", "api:catalog/renameWithAlias", "api:catalog/renameAfterRebind"} {
		report := query(t, g, field)
		requireUse(t, report, entry, "write")
		requireUse(t, report, entry, "validate")
		if !query(t, g, entry).Incomplete {
			t.Fatalf("%s lost uncertainty about other fields", entry)
		}
	}
	for _, id := range []string{"api:catalog/rename", "fn:catalog/renameAlias"} {
		step := guardStep(t, g, id, "write", field, "explicit assignment")
		steps := g.nodes[id].Steps
		if step.Within == 0 || steps[step.Within-1].Value != "when changed fields are persisted" {
			t.Fatalf("%s lost the save condition: %+v", id, step)
		}
		count := 0
		for _, candidate := range steps {
			if candidate.Kind == "write" && candidate.Target == field {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s should report one explicit field write, got %d", id, count)
		}
	}
}

func TestInstanceSaveKeepsUnresolvedReceiversAndPathsConservative(t *testing.T) {
	g := fixture(t, "catalog", `
model Entry @noTime { id: Int @id title: String locked: String @immutable }
model Envelope @noTime { id: Int @id entryId: Int entry: Entry @by(entryId -> id) }
type Draft { title: String }
api preview(row: Entry, title: String): Int { row.title = title return 1 }
api previewDraft(row: Draft, title: String): Int { row.title = title return 1 }
api immutableField(row: Entry, title: String): Int { row.locked = title row.save() return 1 }
api nested(envelope: Envelope, title: String): Int {
 envelope.entry.title = title
 envelope.entry.save()
 return 1
}
api otherReceiver(row: Entry, other: Entry, title: String): Int {
 row.title = title
 other.save()
 return 1
}
api shadow(row: Entry, other: Entry, title: String, enabled: Boolean): Int {
 row.title = title
 if enabled {
  val row = other
  row.save()
 }
 return 1
}
api branch(row: Entry, title: String, enabled: Boolean): Int {
 if enabled { row.title = title }
 row.save()
 return 1
}
api rebound(row: Entry, other: Entry, title: String, enabled: Boolean): Int {
 var target = row
 target.title = title
 if enabled { target = other }
 target.save()
 return 1
}
fn saveInHelper(row: Entry) { row.save() }
api forwarded(row: Entry, title: String): Int {
 row.title = title
 saveInHelper(row)
 row.save()
 return 1
}
`)
	requireNoFieldEntries(t, g, "Entry.title")
	requireNoFieldEntries(t, g, "Entry.locked")
	for _, entry := range []string{"otherReceiver", "shadow", "branch", "rebound", "forwarded", "nested", "immutableField"} {
		guardStep(t, g, "api:catalog/"+entry, "unknown", "model:catalog/Entry", "save field set")
	}
	for _, entry := range []string{"preview", "previewDraft"} {
		if query(t, g, "api:catalog/"+entry).Incomplete {
			t.Fatalf("%s became incomplete after an in-memory assignment", entry)
		}
	}
}

func TestInstanceSaveUsesTheLatestReachableAssignment(t *testing.T) {
	g := fixture(t, "catalog", `
model Entry @noTime { id: Int @id note: String? @notBlank }
api clearNote(row: Entry, note: String): Int {
 row.note = note
 row.note = null
 row.save()
 return 1
}
api maybeNote(row: Entry, note: String, refresh: Boolean): Int {
 row.note = null
 if refresh { row.note = note }
 row.save()
 return 1
}
`)
	report := query(t, g, "Entry.note")
	requireUse(t, report, "api:catalog/clearNote", "write")
	requireUse(t, report, "api:catalog/maybeNote", "write")
	requireUse(t, report, "api:catalog/maybeNote", "validate")
	for _, entry := range report.Entries {
		if entry.ID == "api:catalog/clearNote" && slices.Contains(entry.Uses, "validate") {
			t.Fatalf("explicit null reached field validation: %+v", entry)
		}
	}
}

func TestInstanceSaveReceiverRequiresALocalBinding(t *testing.T) {
	w := walker{}
	receiver := &ast.Ident{Name: "unknown"}
	receiver.SetTypeMetadata("Entry", false, false, true, false)
	if instance := w.saveReceiver(receiver); instance != nil {
		t.Fatalf("unbound receiver gained an instance: %v", instance)
	}
}

func requireNoFieldEntries(t *testing.T, g *Graph, field string) {
	t.Helper()
	if report := query(t, g, field); len(report.Entries) != 0 {
		t.Fatalf("%s unexpectedly found entries: %+v", field, report.Entries)
	}
}

func TestNullableWritePreparationSkipsOnlyKnownNull(t *testing.T) {
	g := fixture(t, "catalog", `
fn normalize(title: String): String { return title.trim() }
model Entry @noTime @crud(only: [update]) {
 id: Int @id
 title: String? = null @notBlank @beforeSave { normalize(it) }
 category: String @notBlank
 metadata: JSON = null @beforeSave { it }
}
api clear(id: Int, category: String): Int { return Entry.where(id: id).update(title: null, category: category) }
api replace(id: Int, title: String?): Int { return Entry.where(id: id).update(title: title) }
api createDefault(id: Int): Int { Entry.create(id: id, category: "test") return 1 }
api createNull(id: Int): Int { Entry.create(id: id, title: null, category: "test") return 1 }
`)
	title := query(t, g, "Entry.title")
	requireUse(t, title, "api:catalog/clear", "write")
	requireUse(t, title, "api:catalog/createDefault", "default")
	requireUse(t, title, "api:catalog/createNull", "create")
	for _, entry := range title.Entries {
		dynamic := entry.ID == "api:catalog/replace" || entry.ID == "api:catalog/updateEntry"
		for _, use := range []string{"prepare", "validate"} {
			if slices.Contains(entry.Uses, use) != dynamic {
				t.Errorf("nullable field preparation %q for %s: %v", use, entry.ID, entry.Uses)
			}
		}
	}
	if got := query(t, g, "fn:catalog/normalize").Entries; len(got) != 2 {
		t.Fatalf("beforeSave helper should be reachable only for runtime replacement values: %v", got)
	}
	requireUse(t, query(t, g, "Entry.category"), "api:catalog/clear", "validate")
	requireUse(t, query(t, g, "Entry.metadata"), "api:catalog/createDefault", "prepare")
}

func TestBatchCreateFindsFieldsDeclaredInALaterFile(t *testing.T) {
	g := fixture(t, "catalog/api", `api batch(rows: [Entry]): Int { Entry.createMany(rows) return 1 }`,
		"catalog/model", `model Entry @noTime {
 id: Int @id @auto
 title: String @notBlank
 status: String = "draft" @internal
}`)
	requireUse(t, query(t, g, "Entry.title"), "api:catalog/batch", "create")
	requireUse(t, query(t, g, "Entry.status"), "api:catalog/batch", "default")
}

func TestLocalModelSlotsDoNotCarryWritesAcrossScopes(t *testing.T) {
	g := fixture(t, "catalog", `
model Entry @noTime { id: Int @id title: String @notBlank }
api separate(id: Int, enabled: Boolean): Int {
 if enabled {
  val local = Entry.find(id)
  local.title = "temporary"
 }
 if enabled {
  val local = Entry.find(id+1)
  local.save()
 }
 return 1
}
api shared(row: Entry, enabled: Boolean): Int {
 if enabled {
  val local = row
  local.title = "updated"
  row.save()
 }
 return 1
}`)
	report := query(t, g, "Entry.title")
	requireUse(t, report, "api:catalog/shared", "write")
	for _, entry := range report.Entries {
		if entry.ID == "api:catalog/separate" && slices.Contains(entry.Uses, "write") {
			t.Fatalf("a later local inherited an earlier receiver: %+v", entry)
		}
	}
}
