package semantic

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

const viaFixture = `
model User @noTime {
    id: Int @id
    teams: [Team] @via(memberships.team)
    memberships: [Membership]
}
model Membership @noTime {
    id: Int @id
    userId: Int
    teamId: UUID?
    role: String
    team: Team?
}
model Team @noTime {id: UUID @id name: String}
`

func TestViaUsesDeclaredRelations(t *testing.T) {
	expectNoErrors(t, analyze(t, viaFixture))
	expectNoErrors(t, analyze(t, strings.Replace(viaFixture, "teamId: UUID?", "teamId: UUID", 1)))
	expectNoErrors(t, analyze(t, viaFixture+`
        model Base @noTime {id: Int @id}
        model Event : Base { links: [Link] invited: [Team] @via(links.team) }
        model Link @noTime {id: Int @id eventId: Int teamId: UUID team: Team}
    `))
}

func TestViaCannotBeIntroducedByLocalExtension(t *testing.T) {
	const (
		viaField = "teams: [Team] @via(memberships.team)"
		root     = "memberships: [Membership]"
		leaf     = "team: Team?"
	)
	models := strings.NewReplacer(root, "", leaf, "").Replace(viaFixture)
	declared := parseFileWithName(t, models, "origin/teams/models.luxo")
	owners := parseFileWithName(t, strings.Replace(models, viaField, "", 1), declared.Name)
	relations := parseFileWithName(t, "extend User { "+root+" }\nextend Membership { "+leaf+" }", "origin/teams/links.luxo")
	projection := parseFileWithName(t, "extend User { "+viaField+" }", "origin/teams/projection.luxo")
	for _, entry := range []struct {
		name    string
		analyze func([]*ast.File) *Result
	}{
		{"standalone", Analyze},
		{"isolated", AnalyzeModules},
	} {
		t.Run(entry.name, func(t *testing.T) {
			expectNoErrors(t, entry.analyze([]*ast.File{declared, relations}))
			for _, files := range [][]*ast.File{{owners, projection, relations}, {owners, relations, projection}} {
				result := entry.analyze(files)
				if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "@via is allowed only on a model") {
					t.Fatalf("expected a single model-only @via diagnostic, got %v", result.Errors)
				}
				if result.Errors[0].Pos != projection.Extends[0].Fields[0].Directives[0].Pos {
					t.Fatalf("diagnostic must point to the extension directive: %+v", result.Errors[0])
				}
				user, membership := result.Types["User"], result.Types["Membership"]
				if user.LookupField("teams") != nil || user.LookupField("memberships") == nil || membership.LookupField("team") == nil {
					t.Fatal("model fields must include only the valid extension relations")
				}
			}
		})
	}
}

func TestViaRejectsAmbiguousPaths(t *testing.T) {
	for _, test := range []struct{ name, old, replacement, message string }{
		{"noArgument", "@via(memberships.team)", "@via", "@via expects"},
		{"nonPath", "memberships.team", "team", "@via expects"},
		{"named", "memberships.team", "path: memberships.team", "@via expects"},
		{"deep", "memberships.team", "memberships.team.name", "@via expects"},
		{"safeCall", "memberships.team", "memberships?.team", "@via expects"},
		{"absentRoot", "memberships.team", "missing.team", "list relation"},
		{"scalarRoot", "memberships.team", "id.team", "list relation"},
		{"listOfScalars", "memberships: [Membership]", "memberships: [String]", "list relation"},
		{"notList", "memberships: [Membership]", "memberships: Membership", "list relation"},
		{"absentLeaf", "memberships.team", "memberships.missing", "single relation"},
		{"notRelation", "memberships.team", "memberships.role", "single relation"},
		{"wrongTarget", "teams: [Team]", "teams: [User]", "single relation"},
		{"collectionLeaf", "team: Team?", "team: [Team]", "single relation"},
		{"single", "teams: [Team]", "teams: Team", "requires a non-null model list"},
		{"nullable", "teams: [Team]", "teams: [Team]?", "requires a non-null model list"},
		{"scalar", "teams: [Team]", "teams: [Int]", "requires a non-null model list"},
		{"repeat", "@via(memberships.team)", "@via(memberships.team) @via(memberships.team)", "duplicate @via"},
		{"self", "memberships.team", "teams.team", "directly accessible"},
		{"by", "@via(memberships.team)", "@via(memberships.team) @by(id -> id)", "@via cannot"},
		{"default", "teams: [Team]", "teams: [Team] = []", "compile-time constant"},
		{"index", "teams: [Team]", "teams: [Team] @index", "@index cannot"},
		{"unique", "teams: [Team]", "teams: [Team] @unique", "@unique cannot"},
		{"indexedRoot", "memberships: [Membership]", "memberships: [Membership] @index", "@index cannot"},
		{"indexedLeaf", "team: Team?", "team: Team? @by(teamId -> id) @index", "@index cannot"},
		{"composite", "User @noTime", "User @noTime @index(fields: [id, teams])", "requires a persisted column"},
		{"quoted", "User @noTime", "User @noTime @index(fields: [\"id\", \"teams\"])", "requires a persisted column"},
		{"sort", "teams: [Team]", "teams: [Team] @sortable", "@sortable cannot"},
		{"filter", "teams: [Team]", "teams: [Team] @filterable", "@filterable requires"},
		{"unknownType", "teams: [Team]", "teams: [Missing]", "unknown type"},
		{"hidden", "memberships: [Membership]", "memberships: [Membership] @hidden", "directly accessible"},
		{"hiddenLeaf", "team: Team?", "team: Team? @internal", "directly accessible"},
		{"visibleLeaf", "team: Team?", "team: Team? @visible(true)", "directly accessible"},
		{"computed", "memberships: [Membership]", "memberships: [Membership] val teamCount: Int get @count(teams)", "aggregate over @via"},
	} {
		t.Run(test.name, func(t *testing.T) {
			expectError(t, analyze(t, strings.Replace(viaFixture, test.old, test.replacement, 1)), test.message)
		})
	}
	expectError(t, analyze(t, viaFixture+"type Snapshot { teams: [Team] @via(memberships.team) }"), "only on a model")
}

func TestViaModuleBoundary(t *testing.T) {
	local := parseFileWithName(t, `
        extend Team { id: UUID }
        model User @noTime {id: Int @id memberships: [Membership] teams: [Team] @via(memberships.team)}
        model Membership @noTime {id: Int @id userId: Int teamId: UUID team: Team}
    `, "origin/user/api.luxo")
	remote := parseFileWithName(t, "model Team @noTime {id: UUID @id}", "origin/team/api.luxo")
	expectError(t, analyzeModules(t, []*ast.File{local, remote}), "same module")
}

func TestViaModuleBoundaryStartsAtCollection(t *testing.T) {
	user := parseFileWithName(t, `
extend Membership { id: Int }
model User @noTime { id: Int @id memberships: [Membership] teams: [Team] @via(memberships.team) }
model Team @noTime { id: Int @id }
`, "origin/user/api.luxo")
	remote := parseFileWithName(t, `
extend Team { id: Int }
model Membership @noTime { id: Int @id userId: Int teamId: Int team: Team }
`, "origin/membership/api.luxo")
	result := analyzeModules(t, []*ast.File{user, remote})
	for _, diagnostic := range result.Errors {
		if diagnostic.Code() == viaCollectionCode && strings.Contains(diagnostic.Message, "same module") {
			echoed := user.Models[0].Fields[2].Directives[0].Args[0].Value.(*ast.MemberExpr)
			if diagnostic.Pos != echoed.Object.GetPos() {
				t.Fatalf("cross-module collection used the wrong location: %+v", diagnostic)
			}
			return
		}
	}
	t.Fatalf("cross-module collection was not reported: %+v", result.Errors)
}

func TestViaRequiresAValidatedPathBeforeResolvingHops(t *testing.T) {
	a := New()
	a.types["Team"] = &ResolvedType{Kind: TypeModel}
	// Earlier directive validation rejects this malformed AST. A second
	// diagnostic on a missing path would point at the wrong relation.
	a.validateVia(&ast.ModelDecl{Name: "Account"}, &ast.FieldDecl{Type: &ast.TypeRef{Name: "Team", IsList: true}}, &ast.Directive{Name: "via"}, 1)
	if len(a.errors) != 0 {
		t.Fatalf("duplicate diagnostics for malformed path: %v", a.errors)
	}
}
