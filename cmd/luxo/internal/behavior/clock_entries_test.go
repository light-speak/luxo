package behavior

import (
	"slices"
	"testing"
)

func TestClockEntriesFollowTransitiveCallsAndDeduplicate(t *testing.T) {
	g := fixture(t, "clock", `
fn timestamp(repeat: Boolean): DateTime {
 if repeat { return echo(false) }
 return time.now()
}
fn echo(repeat: Boolean): DateTime { return timestamp(repeat) }
api through(): DateTime { return echo(true) }
api both(): Boolean { return today().before(now()) }
api elapsed(start: DateTime): Duration { return time.since(start) }
api parseDate(text: String): DateTime { return time.parse(text, "2006-01-02") }
`)
	requireClockEntries(t, g, []string{"api:clock/both", "api:clock/elapsed", "api:clock/through"})
}

func TestClockEntriesIncludeGeneratedWritesWithoutContaminatingReads(t *testing.T) {
	g := fixture(t, "catalog", `
model Log @soft { id: Int @id name: String updatedAt: DateTime }
api createLog(id: Int): Log { return Log.create(id: id, name: "new") }
api updateLog(id: Int): Int { return Log.updateMany(where: it.id == id, name: "changed") }
api removeLog(id: Int): Int { return Log.deleteMany(where: it.id == id) }
api readLog(id: Int): Log { return Log.find(id) }
`)
	requireClockEntries(t, g, []string{"api:catalog/createLog", "api:catalog/removeLog", "api:catalog/updateLog"})
}

func TestClockEntriesFollowListenersFromPublishers(t *testing.T) {
	g := fixture(t, "source", `
event Changed(value: Int)
api publish(value: Int): Int { emit Changed(value: value) return value }
`, "consumer", `
on Changed { val _ = time.now() }
api watch: Int @stream(Changed)
`)
	requireClockEntries(t, g, []string{"api:source/publish"})
}

func TestClockEntriesExcludeUnreachableClockAndOpaqueEntry(t *testing.T) {
	g := fixture(t, "clock", `
fn unused(): DateTime { return now() }
api parseDate(text: String): DateTime { return time.parse(text, "2006-01-02") }
api opaque(): Int @native
`)
	requireClockEntries(t, g, nil)
	if got := g.UnresolvedEntries(); !slices.Equal(got, []string{"api:clock/opaque"}) {
		t.Fatalf("unresolved entries = %v, want the opaque entry", got)
	}
}

func TestClockEntriesWithoutClockSteps(t *testing.T) {
	g := fixture(t, "clock", `
api parseDate(text: String): DateTime { return time.parse(text, "2006-01-02") }
api value(): Int { return 1 }
`)
	requireClockEntries(t, g, nil)
}

func requireClockEntries(t *testing.T, graph *Graph, want []string) {
	t.Helper()
	clockGraph, ok := any(graph).(interface{ ClockEntries() []string })
	if !ok {
		t.Fatal("behavior graph does not report clock-dependent entries")
	}
	if got := clockGraph.ClockEntries(); !slices.Equal(got, want) {
		t.Fatalf("clock-dependent entries = %v, want %v", got, want)
	}
}
