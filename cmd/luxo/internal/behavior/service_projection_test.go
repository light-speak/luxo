package behavior

import (
	"slices"
	"strings"
	"testing"
)

func TestServiceResponsesExposeTheirLocalModelFields(t *testing.T) {
	g := fixture(t, "catalog/item", `
model Item @noTime { id: Int @id title: String secret: String @hidden }
fn findItem(id: Int): Item? @service { return Item.load(id) }
fn nativeItem(id: Int): Result<Item?> @service @native
fn localItem(id: Int): Item? { return Item.load(id) }
`, "reviews/review", `
model Review @noTime { id: Int @id itemId: Int body: String }
extend Item { reviews: [Review] @by(id -> itemId) }
`)

	requireProjectionEntries(t, g, "Item.title", "service:catalog/findItem", "service:catalog/nativeItem")
	requireProjectionEntries(t, g, "Item.secret")
	requireProjectionEntries(t, g, "Item.reviews")
	requireUse(t, query(t, g, "Item.id"), "service:catalog/findItem", "filter")
}

func TestExtendedModelResponsesUseStubFieldsAndFederatedRelations(t *testing.T) {
	g := fixture(t, "catalog/item", `
model Item @noTime { id: Int @id title: String note: String }
api item(id: Int): Item? { return Item.load(id) }
`, "buyer/item", `
extend Item { title: String }
api boughtItem(id: Int): Item? { return Item.load(id) }
`, "reviews/review", `
model Review @noTime { id: Int @id itemId: Int body: String }
extend Item { reviews: [Review] @by(id -> itemId) }
`)

	const owner = "api:catalog/item"
	const reader = "api:buyer/boughtItem"
	requireProjectionEntries(t, g, "Item.note", owner)
	requireProjectionEntries(t, g, "Item.title", reader, owner)
	requireProjectionEntries(t, g, "Item.id", reader, owner)
	requireProjectionEntries(t, g, "Item.reviews", reader, owner)
	requireProjectionEntries(t, g, "Review.body", reader, owner)
}

func TestRelationLoadSkipsAnUnprojectedRemoteField(t *testing.T) {
	g := fixture(t, "catalog/item", `model Detail @noTime @soft { id: Int @id }
model Item @noTime { id: Int @id title: String detailId: Int detail: Detail @by(detailId -> id) }
api item(id: Int): Item { return Item.find(id) }`, "buyer/item", `extend Item { title: String }
api boughtItem(id: Int): Item? { return Item.load(id) }`)
	const reader = "api:buyer/boughtItem"
	if report := query(t, g, reader); report.Incomplete {
		t.Fatalf("an unprojected relation was treated as missing evidence: %+v", report)
	}
	report := query(t, g, "Detail.deletedAt")
	requireUse(t, report, "api:catalog/item", "filter")
	for _, entry := range report.Entries {
		if entry.ID == reader {
			t.Fatalf("another service's relation loader was attributed to the reader: %+v", entry)
		}
	}
}

func TestNestedListResponsesUseTheEncodingServicesProjection(t *testing.T) {
	g := fixture(t, "catalog/item", `
model Author @noTime { id: Int @id name: String biography: String hidden: String @hidden }
model Item @noTime {
 id: Int @id
 authorId: Int
 author: Author @by(authorId -> id)
}
api items(): [Item] { return Item.all() }
`, "buyer/item", `
extend Author { name: String }
extend Item { authorId: Int author: Author @by(authorId -> id) }
api byAuthor(id: Int): [Item] { return Item.load(authorId: id) }
fn nativeItems(): Result<[Item]> @service @native
`)

	const owner = "api:catalog/items"
	const reader = "api:buyer/byAuthor"
	const service = "service:buyer/nativeItems"
	requireProjectionEntries(t, g, "Item.author", reader, owner, service)
	requireProjectionEntries(t, g, "Author.name", reader, owner, service)
	requireProjectionEntries(t, g, "Author.biography", owner)
	requireProjectionEntries(t, g, "Author.hidden")
}

func TestWrappedResponsesTraceNestedModelFields(t *testing.T) {
	g := fixture(t, "catalog/parcel", `
model Parcel @noTime { id: Int @id title: String secret: String @hidden }
type Feed { rows: [Parcel] next: Feed? }
type Envelope { feed: Feed total: Int }
type Box<T> { value: T }
sealed Outcome {
 Available(
  value: Box<Feed>,
  parcel: Parcel?,
 )
 Empty
}
api feed(): Feed { return Feed { rows: Parcel.all(), next: null } }
api envelopes(): [Envelope] { return [Envelope { feed: Feed { rows: Parcel.all(), next: null }, total: 1 }] }
api variant(): Outcome { return Outcome.Available(Box<Feed>(value: Feed { rows: Parcel.all(), next: null }), null) }
fn internalFeed(): Result<Feed> @service @native
api onlyCount(): Int { return Parcel.count() }
`)
	requireProjectionEntries(t, g, "Parcel.title", "api:catalog/envelopes", "api:catalog/feed", "api:catalog/variant", "service:catalog/internalFeed")
	requireProjectionEntries(t, g, "Parcel.secret")
	for _, entry := range []string{"api:catalog/envelopes", "api:catalog/feed", "api:catalog/onlyCount", "api:catalog/variant"} {
		if report := query(t, g, entry); report.Incomplete {
			t.Fatalf("known response %s was reported as incomplete: %+v", entry, report)
		}
	}
	const sealed = "projection:catalog/Outcome.*:local"
	const available = "projection:catalog/Outcome.Available.*:local"
	const empty = "projection:catalog/Outcome.Empty.*:local"
	for _, located := range []struct {
		at   Site
		line int
	}{
		{g.Declaration(sealed), 6},
		{g.Declaration(available), 8},
		{g.Declaration(empty), 6},
		{guardStep(t, g, sealed, "projection", available, "").At, 8},
		{guardStep(t, g, sealed, "projection", empty, "").At, 6},
		{guardStep(t, g, available, "projection", "projection:catalog/Parcel.*:local", "").At, 9},
	} {
		if located.at.File != "origin/catalog/parcel.luxo" || located.at.Line != located.line || located.at.Column < 1 {
			t.Errorf("wanted source location on line %d, got %+v", located.line, located.at)
		}
	}
}

func TestUnresolvedResponseWrapperIsIncomplete(t *testing.T) {
	const source = `
model Parcel @noTime { id: Int @id title: String }
type Feed { rows: [Parcel] }
api feed(): Feed { return Feed { rows: Parcel.all() } }
`
	const entry = "api:catalog/feed"
	for _, missing := range []string{"catalog", "source"} {
		t.Run(missing, func(t *testing.T) {
			result, catalog := checkedGuardFixture(t, "catalog", source)
			if missing == "catalog" {
				delete(catalog.Types, "Feed")
			} else {
				result.Files[0].Types = nil
			}
			g := Build(result, catalog)
			if report := query(t, g, entry); !report.Incomplete {
				t.Fatalf("missing wrapper metadata presented as a complete response: %+v", report)
			}
			if missing == "source" {
				requireUse(t, query(t, g, "Parcel.title"), entry, "projection")
			}
		})
	}
}

func TestResponseWrapperUsesLocalEncodingWithoutTopLevelFederation(t *testing.T) {
	g := fixture(t, "catalog/item", `
model Item @noTime { id: Int @id title: String }
type Envelope { item: Item? }
api item(id: Int): Item? { return Item.load(id) }
api wrapped(id: Int): Envelope { return Envelope { item: Item.load(id) } }
`, "reviews/review", `
model Review @noTime { id: Int @id itemId: Int body: String }
extend Item { reviews: [Review] @by(id -> itemId) }
`)
	requireProjectionEntries(t, g, "Item.title", "api:catalog/item", "api:catalog/wrapped")
	requireProjectionEntries(t, g, "Item.reviews", "api:catalog/item")
	requireProjectionEntries(t, g, "Review.body", "api:catalog/item")
}

func TestIndirectWrappedRelationSelectionKeepsUncertainty(t *testing.T) {
	g := fixture(t, "catalog", `model Child @noTime @soft { id: Int @id parentId: Int }
model Parent @noTime { id: Int @id children: [Child] @by(id -> parentId) }
type Envelope { item: Parent }
fn fetched(id: Int): Envelope { return Envelope { item: Parent.find(id) } }
fn forwarded(id: Int): Envelope { return fetched(id) }
fn packed(item: Parent): Envelope { return Envelope { item: item } }
api wrapped(id: Int): Envelope { return forwarded(id) }
api childCount(id: Int): Int { return forwarded(id).item.children.size() }
api wrapInput(item: Parent): Envelope { return packed(item) }`)
	report := query(t, g, "Child.deletedAt")
	for _, name := range []string{"wrapped", "childCount"} {
		entry := "api:catalog/" + name
		if !query(t, g, entry).Incomplete || !slices.Contains(report.UnresolvedEntries, entry) {
			t.Errorf("indirect relation loading in %s was treated as complete", entry)
		}
	}
	for _, entry := range report.Entries {
		t.Errorf("unconfirmed indirect loading became a proven dependency: %+v", entry)
	}
	if report := query(t, g, "api:catalog/wrapInput"); report.Incomplete {
		t.Errorf("pure DTO construction was treated as unresolved loading: %+v", report)
	}
}

func TestFederatedResponseVisibilityIsUnresolved(t *testing.T) {
	g := fixture(t, "catalog/item", `
model Item @noTime { id: Int @id }
api item(id: Int): Item? { return Item.load(id) }
`, "reviews/review", `
model Review @noTime { id: Int @id itemId: Int }
extend Item { reviews: [Review]? @by(id -> itemId) @visible(false) }
`)
	const entry = "api:catalog/item"
	requireProjectionEntries(t, g, "Item.reviews", entry)
	if report := query(t, g, entry); !report.Incomplete {
		t.Fatalf("the resolver merge has no local encoder visibility proof: %+v", report)
	}
}

func TestMissingConditionalFieldDeclarationIsIncomplete(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "catalog", `
model Parcel @noTime @crud(only: [list]) { id: Int @id title: String? @visible(true) }
`)
	omitGuardFixtureField(t, result, "Parcel", "title")
	report := query(t, Build(result, catalog), "api:catalog/listParcels")
	if !report.Incomplete {
		t.Fatalf("missing conditional field declaration did not report unknown visibility: %+v", report)
	}
}

func TestResponseVisibilityControlsProjectionWithoutRemovingReads(t *testing.T) {
	g := fixture(t, "catalog", `
model Parcel @noTime { id: Int @id title: String }
type Concealed { rows: [Parcel]? @visible(false) unexposed: [Parcel] @hidden }
type Conditional { rows: [Parcel]? @visible { allowRows() } }
fn allowRows(): Boolean { return true }
api concealed(): Concealed { return Concealed { rows: Parcel.all(), unexposed: Parcel.all() } }
api conditional(): Conditional { return Conditional { rows: Parcel.all() } }
`)
	requireProjectionEntries(t, g, "Parcel.title", "api:catalog/conditional")
	model := query(t, g, "model:catalog/Parcel")
	requireUse(t, model, "api:catalog/concealed", "query")
	requireUse(t, query(t, g, "fn:catalog/allowRows"), "api:catalog/conditional", "call")
}

func TestResponseVisibilityTracksClaimSources(t *testing.T) {
	g := fixture(t, "catalog", `
enum Audience { PUBLIC PRIVATE }
model Viewer @noTime @withAuth(stores: [id, showLabels], default: true) { id: Int @id showLabels: Boolean }
model Parcel @noTime @crud(only: [list]) { id: Int @id label: String? @visible { my.showLabels && Audience.PUBLIC != Audience.PRIVATE } }
`)
	const list = "api:catalog/listParcels"
	requireUse(t, query(t, g, "Viewer.showLabels"), list, "visibility-claim")
	if report := query(t, g, list); report.Incomplete {
		t.Fatalf("resolved identity field was treated as unknown: %+v", report)
	}
	legacy := fixture(t, "catalog", `
model Parcel @noTime @crud(only: [list]) { id: Int @id label: String? @visible { my.role == "staff" } }
`)
	if report := query(t, legacy, list); !report.Incomplete {
		t.Fatalf("unresolved identity field was treated as verified: %+v", report)
	}
}

func TestPartialResponseEncodingFlagsUnresolvedDirectives(t *testing.T) {
	const source = `
model Parcel @noTime @crud(only: [list]) {
 id: Int @id
 label: String? @visible(true) @transform { it }
 contact: String @email @mask
}
`
	result, catalog := checkedGuardFixture(t, "catalog", source)
	g := Build(result, catalog)
	guardStep(t, g, "encoding:catalog/Parcel.contact:response", "mask", "", "email")
	label := result.Files[0].Models[0].Fields[1]
	for _, directive := range label.Directives {
		directive.Args, directive.Body = nil, nil
	}
	g = Build(result, catalog)
	const encoder = "encoding:catalog/Parcel.label:response"
	guardStep(t, g, encoder, "unknown", "", "response visibility expression")
	guardStep(t, g, encoder, "unknown", "", "response transform expression")
	if report := query(t, g, "api:catalog/listParcels"); !report.Incomplete {
		t.Fatalf("missing expressions did not mark the consuming entry incomplete: %+v", report)
	}
}

func TestResponsePoliciesBelongToEncodingPaths(t *testing.T) {
	const source = `
fn visibleLabel(): Boolean { return true }
fn normalizeLabel(value: String): String { return value.trim() }
model Parcel @noTime @crud(only: [list]) {
 id: Int @id
 label: String? @visible { visibleLabel() } @transform { normalizeLabel(it) } @mask("###****####")
 privateLabel: String? @visible(false)
 hiddenLabel: String @hidden
}
api count(label: String): Int { return Parcel.where(label: label).count() }
`
	const list = "api:catalog/listParcels"
	const count = "api:catalog/count"
	g := fixture(t, "catalog", source)
	requireProjectionEntries(t, g, "Parcel.label", list)
	requireProjectionEntries(t, g, "Parcel.privateLabel")
	requireProjectionEntries(t, g, "Parcel.hiddenLabel")
	requireUse(t, query(t, g, "Parcel.label"), count, "filter")
	for _, fn := range []string{"visibleLabel", "normalizeLabel"} {
		report := query(t, g, "fn:catalog/"+fn)
		requireUse(t, report, list, "call")
		if hasEntryUse(report, count, "call") {
			t.Fatalf("SQL predicate inherited an encoding dependency: %+v", report.Entries)
		}
	}
	report := query(t, g, list)
	if report.Incomplete {
		t.Fatalf("a known conditional projection is not an unknown plan: %+v", report)
	}
	for _, change := range []struct{ before, after string }{
		{"visibleLabel() }", "false }"},
		{"normalizeLabel(it)", "it"},
		{"###****####", "###******##"},
		{"@visible(false)", "@visible(true)"},
	} {
		changed := fixture(t, "catalog", strings.Replace(source, change.before, change.after, 1))
		differences := g.Diff(changed)
		if !slices.ContainsFunc(differences, func(d Change) bool { return slices.Equal(d.Entries, []string{list}) }) {
			t.Errorf("response change %q → %q did not reach its list: %+v", change.before, change.after, differences)
		}
		for _, diff := range differences {
			if slices.Contains(diff.Entries, count) {
				t.Errorf("response change %q → %q affected a filter-only entry: %+v", change.before, change.after, diff)
			}
		}
	}
}

func requireProjectionEntries(t *testing.T, g *Graph, field string, want ...string) {
	t.Helper()
	var got []string
	for _, entry := range query(t, g, field).Entries {
		if slices.Contains(entry.Uses, "projection") {
			got = append(got, entry.ID)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s projection entries = %v, want %v", field, got, want)
	}
}

func TestListenerRelationLoadTracksSoftDeleteFilter(t *testing.T) {
	g := fixture(t, "club", `model Team @noTime @soft { id: Int @id memberId: Int title: String }
model Member @noTime { id: Int @id teams: [Team] @by(id -> memberId) }
event Joined(memberId: Int)
event Scanned(memberId: Int)
fn fetched(id: Int): Member { return Member.find(id) }
on Joined { e ->
 val member = Member.find(e.memberId)
 print(member.teams.size())
}
on Scanned { e -> print(fetched(e.memberId).teams.size()) }
api join(memberId: Int): Int { emit Joined(memberId: memberId) return memberId }
api scan(memberId: Int): Int { emit Scanned(memberId: memberId) return memberId }
api watch: Int @stream(Joined)`)
	const field = "field:club/Team.deletedAt"
	report := query(t, g, field)
	requireUse(t, report, "api:club/join", "filter")
	guardStep(t, g, "listener:club/on:Joined", "filter", field, "is null when loading teams")
	if len(report.Entries) != 1 {
		t.Fatalf("unconfirmed indirect loader or subscription reported as a proven filter: %+v", report.Entries)
	}
	const indirect = "api:club/scan"
	guardStep(t, g, "listener:club/on:Scanned", "unknown", "", "relation loading through function result")
	if !slices.Equal(report.UnresolvedEntries, []string{indirect}) || !query(t, g, indirect).Incomplete {
		t.Fatalf("indirect listener relation load has no visible uncertainty: %+v", report)
	}
}
