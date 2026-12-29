package changes

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
)

const hiddenOwnerSource = `model Customer @noTime { id: Int @id score: Int }
model Purchase @noTime {
 id: Int @id
 ownerId: Int
 billingId: Int
 owner: Customer? @by(ownerId -> id) @hidden
}
api score(id: Int): Int {
 val purchase = Purchase.find(id)
 return purchase?.owner?.score ?: 0
}`

func hiddenOwnerProjects(t *testing.T, source string) (string, string) {
	t.Helper()
	changed := strings.Replace(source, "@by(ownerId -> id)", "@by(billingId -> id)", 1)
	return compiledProject(t, source), compiledProject(t, changed)
}

func TestCompareHiddenRelationKeyChangeKeepsAffectedEntry(t *testing.T) {
	base, target := hiddenOwnerProjects(t, hiddenOwnerSource)
	for _, path := range []string{lockPath, schemaPath} {
		old, err := os.ReadFile(filepath.Join(base, path))
		if err != nil {
			t.Fatal(err)
		}
		current, err := os.ReadFile(filepath.Join(target, path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(old, current) {
			t.Fatalf("hidden relation edit unexpectedly changed %s", path)
		}
	}
	for _, sample := range []struct{ dir, used, unused string }{
		{base, "ownerId", "billingId"}, {target, "billingId", "ownerId"},
	} {
		assertHiddenRelationKey(t, sample.dir, sample.used, sample.unused)
	}
	for _, sample := range []struct{ from, to, former, current string }{
		{base, target, "ownerId", "billingId"}, {target, base, "billingId", "ownerId"},
	} {
		change := reportChange(t, compareFixtures(t, sample.from, sample.to), "behavior")
		if !slices.ContainsFunc(change.Details, func(detail Detail) bool {
			return detail.Subject == "field:shop/Purchase.owner" && slices.Contains(detail.Affected, "api:shop/score") &&
				strings.Contains(detail.Before, "."+sample.former) && strings.Contains(detail.After, "."+sample.current)
		}) {
			t.Fatalf("private relation edit lost its affected caller: %+v", change.Details)
		}
	}
	visible := compiledProject(t, strings.Replace(hiddenOwnerSource, " @hidden", "", 1))
	report := compareFixtures(t, base, visible)
	reportChange(t, report, "relation-mapping")
	if slices.ContainsFunc(report.Changes, func(change Change) bool { return change.ID == "behavior" }) {
		t.Fatalf("changing visibility alone reported modified join behavior: %+v", report.Changes)
	}
}

func assertHiddenRelationKey(t *testing.T, dir, used, unused string) {
	t.Helper()
	const entry = "api:shop/score"
	forward, err := InspectBehavior(t.Context(), Input{Directory: dir}, entry)
	if err != nil {
		t.Fatal(err)
	}
	if forward.Behavior.Incomplete || !slices.ContainsFunc(forward.Behavior.Nodes, func(node *behavior.Node) bool {
		return node.ID == "field:shop/Purchase."+used
	}) {
		t.Fatalf("missing known relation dependency %s: %+v", used, forward.Behavior)
	}
	for _, key := range []string{used, unused} {
		reverse, err := InspectBehavior(t.Context(), Input{Directory: dir}, "Purchase."+key)
		if err != nil {
			t.Fatal(err)
		}
		uses := slices.ContainsFunc(reverse.Behavior.Entries, func(got behavior.Entry) bool {
			return got.ID == entry && slices.Contains(got.Uses, "relation")
		})
		if uses != (key == used) {
			t.Fatalf("wrong reverse dependencies for %s: %+v", key, reverse.Behavior.Entries)
		}
	}
}

func TestCompareHiddenViaChangeReportsTheReadingAPI(t *testing.T) {
	source := strings.Replace(relationFixture, "@via(memberships.team)", "@via(memberships.team) @hidden", 1) +
		"\napi teamCount(id: Int): Int { return User.find(id).teams.size() }"
	source = strings.Replace(source, "fallback: Team? @by(teamId", "fallback: Team? @by(otherTeamId", 1)
	target := strings.Replace(source, "memberships.team", "memberships.fallback", 1)
	base, next := compiledProject(t, source), compiledProject(t, target)
	change := reportChange(t, compareFixtures(t, base, next), "behavior")
	if len(change.Details) != 1 {
		t.Fatal(change.Details)
	}
	d := change.Details[0]
	if d.Subject != "field:shop/User.teams" || !slices.Equal(d.Affected, []string{"api:shop/teamCount"}) ||
		!strings.Contains(d.Before, "Membership.team") || !strings.Contains(d.After, "Membership.fallback") {
		t.Fatalf("unexpected caller or missing intermediate member: %+v", d)
	}
}
