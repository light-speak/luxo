package testplan

import (
	"slices"
	"strings"
	"testing"
)

func TestEntryInventoryExcludesHelpersAndTracksAdditionsAndRemovals(t *testing.T) {
	old := sample(t, "old", sampleSource)
	next := sample(t, "new", strings.Replace(sampleSource, "api lookup", "api stockCount", 1))
	if !slices.Equal(old.Graph.EntryIDs(), []string{bridge, bulk, lookup, reserve}) {
		t.Fatal(old.Graph.EntryIDs())
	}
	plan := Build(old, next, passes(t, old))
	decision(t, plan, "public", "run", "entry-removed")
	if !slices.Contains(plan.Uncovered, "api:stock/stockCount") {
		t.Fatal(plan.Uncovered)
	}
	item := next.Cases["public"]
	item.Entries = []string{"api:stock/stockCount", "api:stock/stockCount"}
	next.Cases["public"] = item
	plan = Build(old, next, passes(t, old))
	decision(t, plan, "public", "run", "entry-duplicate")
	decision(t, plan, "public", "run", "entry-added")
}

const assignment = `{"version":1,"contracts":[{"id":"stockCheck","source":"requirements.md#availability","subjects":["fn:stock/allowed"],"tests":["public","other"]}]}`

func TestResultIsBoundToItsEntrySet(t *testing.T) {
	base, next := sample(t, "before", sampleSource), sample(t, "after", sampleSource)
	fresh := passes(t, next)
	previous := passes(t, base)
	for id, r := range fresh {
		r.RunID = "new-run"
		fresh[id] = r
	}
	for _, s := range []Snapshot{base, next} {
		item := s.Cases["one"]
		item.Entries = []string{lookup}
		s.Cases["one"] = item
	}
	plan := Build(base, next, previous)
	decision(t, plan, "one", "run", "receipt-key-mismatch")
	if cmp := CompareFull(plan, next, fresh, &Suite{RunID: "new-run", Status: "passed"}); cmp.Complete || !slices.Equal(cmp.Invalid, []string{"one"}) {
		t.Fatal(cmp)
	}
	for _, s := range []Snapshot{base, next} {
		item := s.Cases["one"]
		item.Entries = []string{reserve, lookup}
		s.Cases["one"] = item
	}
	before := passes(t, base)
	slices.Reverse(next.Cases["one"].Entries)
	decision(t, Build(base, next, before), "one", "reuse-candidate", "inputs-match")
	if next.Cases["one"].Entries[0] != lookup {
		t.Fatal("planning mutated the runner's entry list")
	}
}

func TestLinkChangesAloneRequireVerificationOnBothSides(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", sampleSource)
	if err := base.Graph.Bind([]byte(assignment)); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]Snapshot{{base, next}, {next, base}} {
		plan := Build(pair[0], pair[1], passes(t, pair[0]))
		d := decision(t, plan, "public", "run", "contract-link-changed")
		if !slices.Contains(d.Reasons, Reason{Code: "contract-link-changed", Subject: "contract:stockCheck"}) {
			t.Fatal(d)
		}
		if !slices.Equal(plan.Unmapped, []string{"other"}) {
			t.Fatal(plan)
		}
	}
	if err := next.Graph.Bind([]byte(assignment)); err != nil {
		t.Fatal(err)
	}
	base.ContractSources = map[string]string{"stockCheck": evidenceDigest("available")}
	next.ContractSources = map[string]string{"stockCheck": evidenceDigest("available")}
	decision(t, Build(base, next, passes(t, base)), "public", "reuse-candidate", "inputs-match")
}

func TestReferencedTestFollowsChangedSubjectAcrossBothSnapshots(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", strings.Replace(sampleSource, ">=", ">", 1))
	if err := base.Graph.Bind([]byte(assignment)); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]Snapshot{{base, next}, {next, base}} {
		plan := Build(pair[0], pair[1], passes(t, pair[0]))
		decision(t, plan, "public", "run", "contract-affected")
		if !slices.Equal(plan.Uncovered, []string{bulk}) {
			t.Fatal(plan)
		}
	}
}
