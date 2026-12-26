package sourcecontext

import (
	"maps"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/semantic"
)

const relationSource = `model Parent @noTime { id: Int @id external: String @hidden }
model User : Parent @noTime {
  memberships: [Membership] @by(external -> account)
  teams: [Team] @via(memberships.团队)
}
model Other : Parent @noTime {}
model Membership @noTime {
  id: Int @id
  account: String @internal
  teamID: Int?
  团队: Team? @by(teamID -> id)
}
model Team @noTime { id: Int @id external: String }
model Unrelated @noTime { id: Int @id external: String account: String }
api onlyRoot(): User? { return User.find(1) }
`

func TestLookupRelationEndpointsUseTheirDeclaringIdentity(t *testing.T) {
	const file = "origin/accounts/relations.luxo"
	result := analyze(t, source{file, relationSource})
	for _, tc := range []struct {
		owner, field, subject, anchor string
		position                      int
	}{
		{"Parent", "external", "accounts.User.memberships", "external -> account", 0},
		{"User", "external", "accounts.User.memberships", "external -> account", 0},
		{"Membership", "account", "accounts.User.memberships", "-> account", len("-> ")},
		{"User", "memberships", "accounts.User.teams", "memberships.团队", 0},
		{"Membership", "团队", "accounts.User.teams", ".团队", 0},
		{"Membership", "teamID", "accounts.Membership.团队", "teamID -> id", 0},
		{"Team", "id", "accounts.Membership.团队", "-> id", len("-> ")},
	} {
		t.Run(tc.owner+"."+tc.field, func(t *testing.T) {
			usage := Lookup(result, "accounts", tc.owner, tc.field)
			offset := strings.Index(relationSource, tc.anchor) + tc.position
			if len(usage.Sites) != 1 || usage.Sites[0].Subject != tc.subject || usage.Sites[0].Kind != "relation" ||
				usage.Sites[0].File != file || usage.Sites[0].Position.Offset != offset || usage.Sites[0].Named {
				t.Fatalf("wrong resolved relation token or subject at byte %d: %+v", offset, usage)
			}
			assertEntries(t, usage)
		})
	}
	for _, tc := range []struct{ owner, field string }{
		{"Other", "external"}, {"Team", "external"}, {"Unrelated", "external"}, {"Unrelated", "account"}, {"User", "teams"},
	} {
		usage := Lookup(result, "accounts", tc.owner, tc.field)
		if len(usage.Sites)+len(usage.Entries) != 0 {
			t.Fatalf("invented a use for %s.%s: %+v", tc.owner, tc.field, usage)
		}
	}
}

func TestLookupModelKeyReferences(t *testing.T) {
	const file = "origin/shop/keys.luxo"
	const text = `model Base @noTime { accountId: String }
model Member : Base @noTime @unique(fields: ["accountId", teamId]) @index(fields: [teamId, accountId]) { id: Int @id teamId: Int }
model Elsewhere @noTime @unique(fields: [accountId, tag]) { id: Int @id accountId: String tag: Int }`
	result := analyze(t, source{file, text})
	for _, owner := range []string{"Base", "Member"} {
		usage := Lookup(result, "shop", owner, "accountId")
		if len(usage.Sites) != 2 || usage.Incomplete || len(usage.Entries) != 0 {
			t.Fatalf("unexpected uses of %s.accountId: %+v", owner, usage)
		}
		for i, expected := range []struct{ kind, columns, fragment string }{
			{"unique", "accountId, teamId", `accountId", teamId`},
			{"index", "teamId, accountId", "accountId])"},
		} {
			site := usage.Sites[i]
			if site.Kind != expected.kind || site.Subject != "shop.Member("+expected.columns+")" || site.File != file {
				t.Fatalf("wrong key: %+v", site)
			}
			got, ok := FieldToken(siteTokenStream(t, text), site, "accountId")
			if !ok || got.Pos.Offset != strings.Index(text, expected.fragment) {
				t.Fatalf("imprecise field reference: %+v, %v", got, ok)
			}
		}
	}
	if usage := Lookup(result, "shop", "Member", "id"); len(usage.Sites) != 0 {
		t.Fatalf("invented key reference: %+v", usage)
	}
}

func TestLookupFederatedRelationUsesBothModules(t *testing.T) {
	const declaration = "extend User { id: Int memberships: [Membership] @by(id -> userId) }\n" +
		"model Membership @noTime {id: Int @id userId: Int}"
	result := analyze(t,
		source{"origin/users/model.luxo", "model User @noTime { id: Int @id userId: Int }"},
		source{"origin/members/model.luxo", declaration},
	)
	const subject = "members.User.memberships"
	for _, tc := range []struct {
		module, owner, field, anchor string
		position                     int
	}{
		{"users", "User", "id", "id -> userId", 0},
		{"members", "Membership", "userId", "-> userId", len("-> ")},
	} {
		got := Lookup(result, tc.module, tc.owner, tc.field)
		if len(got.Sites) != 1 || got.Sites[0].Subject != subject || got.Sites[0].Kind != "relation" ||
			got.Sites[0].Position.Offset != strings.Index(declaration, tc.anchor)+tc.position {
			t.Fatalf("wrong federated source site for %s.%s: %+v", tc.owner, tc.field, got)
		}
		assertEntries(t, got)
	}
	if got := Lookup(result, "users", "User", "userId"); len(got.Sites) != 0 {
		t.Fatalf("same name on the wrong model was indexed: %+v", got)
	}
}

func TestLookupRetainsBothOccurrencesOfSelfRelationKey(t *testing.T) {
	const input = "model User @noTime { id: Int @id related: [User] @by(id -> id) }"
	result := analyze(t, source{"origin/accounts/user.luxo", input})
	usage := Lookup(result, "accounts", "User", "id")
	if len(usage.Sites) != 2 || usage.Sites[0].Position.Offset != strings.Index(input, "id ->") ||
		usage.Sites[1].Position.Offset != strings.Index(input, "-> id")+len("-> ") {
		t.Fatalf("lost or mislocated an explicit endpoint: %+v", usage)
	}
	assertEntries(t, usage)
}

func TestLookupDoesNotTreatForeignProjectionsAsNewRelations(t *testing.T) {
	const models = "model User @noTime { id: Int @id teams: [Team] @by(id -> userId) }\n" +
		"model Team @noTime { id: Int @id userId: Int secondary: Int }"
	result := analyze(t,
		source{"origin/users/model.luxo", models},
		source{"origin/other/projections.luxo", "extend User { teams: [Team] @by(id -> secondary) }"},
	)
	if sites := Lookup(result, "users", "User", "id").Sites; len(sites) != 1 || sites[0].Subject != "users.User.teams" {
		t.Fatalf("invented mapping for a foreign projection: %+v", sites)
	}
	if sites := Lookup(result, "users", "Team", "secondary").Sites; len(sites) != 0 {
		t.Fatalf("projection changed the actual relation mapping: %+v", sites)
	}
}

func TestLookupSkipsUnresolvedRelationEndpoints(t *testing.T) {
	result := analyze(t, source{"origin/accounts/relations.luxo", relationSource})
	for _, tc := range []struct{ missing, owner, field string }{
		{"User", "Membership", "团队"},
		{"Team", "User", "memberships"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			partial := *result
			partial.Types = maps.Clone(result.Types)
			delete(partial.Types, tc.missing)
			if usage := Lookup(&partial, "accounts", tc.owner, tc.field); len(usage.Sites) != 0 || len(usage.Entries) != 0 {
				t.Fatalf("fabricated an unresolved relation: %+v", usage)
			}
		})
	}
	partial := *result
	partial.Types = maps.Clone(result.Types)
	owner := *partial.Types["User"]
	owner.Fields = maps.Clone(owner.Fields)
	owner.Fields["memberships"] = &semantic.FieldInfo{Name: "memberships"}
	partial.Types["User"] = &owner
	if usage := Lookup(&partial, "accounts", "Membership", "团队"); len(usage.Sites) != 0 {
		t.Fatalf("fabricated a second hop through incomplete field metadata: %+v", usage)
	}
}

func BenchmarkLookupRelation(b *testing.B) {
	result := analyze(b, source{"origin/accounts/relations.luxo", relationSource})
	b.ReportAllocs()
	for b.Loop() {
		found := Lookup(result, "accounts", "Membership", "团队")
		if len(found.Sites) != 1 || len(found.Entries) != 0 {
			b.Fatal(found)
		}
	}
}
