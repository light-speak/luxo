package testplan

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestUnverifiedAndWholeProjectChangesExpandThePlan(t *testing.T) {
	old := sample(t, "old", sampleSource)
	next := sample(t, "new", sampleSource)
	for _, item := range []struct {
		name, reason string
		edit         func(*Snapshot, *Snapshot)
	}{
		{"no basis", "analysis-unavailable", func(a, _ *Snapshot) { a.Graph = nil }},
		{"no target", "analysis-unavailable", func(_, b *Snapshot) { b.Graph = nil }},
		{"empty suite", "inventory-missing", func(_, b *Snapshot) { b.Cases = nil }},
		{"empty baseline suite", "inventory-missing", func(a, _ *Snapshot) { a.Cases = nil }},
		{"no revision", "target-revision-missing", func(_, b *Snapshot) { b.Revision = " " }},
		{"no baseline revision", "base-revision-missing", func(a, _ *Snapshot) { a.Revision = "" }},
	} {
		t.Run(item.name, func(t *testing.T) {
			a, b := old, next
			item.edit(&a, &b)
			p := Build(a, b, passes(t, a))
			if !slices.Contains(p.FullReasons, Reason{Code: item.reason}) {
				t.Fatal(p)
			}
			for _, d := range p.Decisions {
				if d.Action == "reuse-candidate" {
					t.Fatal(d)
				}
			}
			if !CompareFull(p, b, nil, nil).BlockReuse {
				t.Fatal("broad plan should stay blocked")
			}
		})
	}
	plan := Build(old, next, passes(t, old))
	plan.RequireAll([]Reason{{Code: "source-unattributed", Subject: "origin/stock.luxo"}, {Code: "schema-changed"}, {Code: "schema-changed"}})
	decision(t, plan, "public", "run", "full-scope")
	if len(plan.FullReasons) != 2 || plan.FullReasons[0].Code != "schema-changed" {
		t.Fatal(plan)
	}
	if !slices.Equal(plan.Uncovered, []string{bulk}) {
		t.Fatal(plan.Uncovered)
	}
}

func TestContractSubjectsWithoutChecksStayVisible(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", strings.Replace(sampleSource, ">=", ">", 1))
	empty := []byte(strings.Replace(assignment, `,"tests":["public","other"]`, "", 1))
	if err := base.Graph.Bind(empty); err != nil {
		t.Fatal(err)
	}
	base.ContractSources = map[string]string{"stockCheck": evidenceDigest("available")}
	same := Build(base, base, passes(t, base))
	if len(same.Unchecked) > 0 {
		t.Fatal(same)
	}
	for _, pair := range [][2]Snapshot{{base, next}, {next, base}, {base, sample(t, "other", sampleSource)}} {
		p := Build(pair[0], pair[1], passes(t, pair[0]))
		if !slices.Equal(p.Unchecked, []string{"stockCheck"}) {
			t.Fatal(p)
		}
	}
	if err := next.Graph.Bind(empty); err != nil {
		t.Fatal(err)
	}
	next.ContractSources = map[string]string{"stockCheck": evidenceDigest("available")}
	if got := Build(base, next, passes(t, base)).Unchecked; !slices.Equal(got, []string{"stockCheck"}) {
		t.Fatal(got)
	}
}

func TestUnboundSourceChangeKeepsUntestedContractsVisible(t *testing.T) {
	base, next := sample(t, "old", sampleSource), sample(t, "new", sampleSource)
	empty := []byte(strings.Replace(assignment, `,"tests":["public","other"]`, "", 1))
	for _, s := range []Snapshot{base, next} {
		if err := s.Graph.Bind(empty); err != nil {
			t.Fatal(err)
		}
	}
	base.ContractSources = map[string]string{"stockCheck": evidenceDigest("available")}
	for _, changed := range []string{"", "bad", evidenceDigest("updated")} {
		next.ContractSources = map[string]string{"stockCheck": changed}
		p := Build(base, next, passes(t, base))
		if !slices.Equal(p.Unchecked, []string{"stockCheck"}) {
			t.Fatalf("source %q was overlooked: %+v", changed, p)
		}
	}
}

func TestFullSuiteDoesNotRebindAnEarlierRunOrPromoteAFailure(t *testing.T) {
	old := sample(t, "base", sampleSource)
	next := sample(t, "now", sampleSource)
	previous := passes(t, old)
	p := Build(old, next, previous)
	fresh := passes(t, next)
	for id, r := range fresh {
		r.RunID = "next"
		fresh[id] = r
	}
	v := fresh["gateway"]
	v.RunID = previous["public"].RunID
	fresh["gateway"] = v
	if r := CompareFull(p, next, fresh, &Suite{RunID: "next", Status: "failed"}); r.Complete || !slices.Equal(r.Invalid, []string{"gateway"}) {
		t.Fatal(r)
	}
	v.RunID = "next"
	v.Passed = false
	fresh["gateway"] = v
	if r := CompareFull(p, next, fresh, &Suite{RunID: "next", Status: "failed"}); !r.Complete || r.Passed || r.BlockReuse || len(r.Missed) != 0 || !slices.Equal(r.Failed, []string{"gateway"}) {
		t.Fatal(r)
	}
}

func TestRequireAllPreservesRemovedReviewsAndBlocksPassingControl(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", sampleSource)
	delete(next.Cases, "one")
	plan := Build(base, next, passes(t, base))

	plan.RequireAll(nil)
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	plan.RequireAll([]Reason{{Code: "schema-changed"}})
	plan.RequireAll([]Reason{{Code: "schema-changed"}})
	decision(t, plan, "one", "review", "test-removed")
	decision(t, plan, "gateway", "run", "opaque-entry")
	decision(t, plan, "public", "run", "full-scope")
	if !slices.Equal(plan.FullReasons, []Reason{{Code: "schema-changed"}}) || !slices.Equal(plan.Uncovered, []string{bulk, reserve}) {
		t.Fatal(plan)
	}

	full := passes(t, next)
	for id, receipt := range full {
		receipt.RunID = "fresh"
		full[id] = receipt
	}
	if result := CompareFull(plan, next, full, &Suite{RunID: "fresh", Status: "passed"}); !result.Passed || !result.BlockReuse || result.WouldReuse != 0 {
		t.Fatal(result)
	}
}

func TestFullSuiteRejectsRunIDsFromRemovedAndUnlistedBaselineResults(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", sampleSource)
	delete(next.Cases, "one")
	previous := passes(t, base)
	previous["unlisted"] = Receipt{RunID: "other-baseline-run"}
	plan := Build(base, next, previous)

	for _, runID := range []string{previous["one"].RunID, previous["unlisted"].RunID} {
		full := passes(t, next)
		for id, receipt := range full {
			receipt.RunID = "fresh"
			full[id] = receipt
		}
		receipt := full["public"]
		receipt.RunID = runID
		full["public"] = receipt
		result := CompareFull(plan, next, full, &Suite{RunID: "fresh", Status: "passed"})
		if result.Complete || result.Passed || !result.BlockReuse || !slices.Equal(result.Invalid, []string{"public"}) {
			t.Fatal(result)
		}
	}
}

func TestUncheckedContractBlocksReuseEvenWithCompletePassingResults(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", strings.Replace(sampleSource, ">=", ">", 1))
	for _, snapshot := range []Snapshot{base, next} {
		snapshot.Cases[bulk] = Case{Entries: []string{bulk}, Inputs: evidenceInputs()}
		if err := snapshot.Graph.Bind([]byte(strings.Replace(assignment, `,"tests":["public","other"]`, "", 1))); err != nil {
			t.Fatal(err)
		}
	}
	plan := Build(base, next, passes(t, base))
	if len(plan.Uncovered) != 0 || len(plan.Unmapped) != 0 || !slices.Equal(plan.Unchecked, []string{"stockCheck"}) {
		t.Fatal(plan)
	}
	full := passes(t, next)
	for id, receipt := range full {
		receipt.RunID = "fresh"
		full[id] = receipt
	}
	if result := CompareFull(plan, next, full, &Suite{RunID: "fresh", Status: "passed"}); !result.Passed || !result.BlockReuse {
		t.Fatal(result)
	}
}

func TestFullReasonAndUnboundCaseIndependentlyBlockReuse(t *testing.T) {
	for _, item := range []struct {
		name string
		edit func(Snapshot)
		gate []Reason
	}{
		{"full scope", func(Snapshot) {}, []Reason{{Code: "source-unattributed"}}},
		{"missing entry", func(n Snapshot) {
			n.Cases["unbound"] = Case{Inputs: evidenceInputs()}
		}, nil},
		{"unknown entry", func(n Snapshot) {
			n.Cases["unbound"] = Case{Inputs: evidenceInputs(), Entries: []string{"api:other/unknown"}}
		}, nil},
	} {
		t.Run(item.name, func(t *testing.T) {
			base := sample(t, "old", sampleSource)
			next := sample(t, "new", sampleSource)
			for _, snapshot := range []Snapshot{base, next} {
				snapshot.Cases[bulk] = Case{Entries: []string{bulk}, Inputs: evidenceInputs()}
				item.edit(snapshot)
			}
			plan := Build(base, next, passes(t, base))
			plan.RequireAll(item.gate)
			if len(plan.Uncovered)+len(plan.Unmapped)+len(plan.Unchecked) != 0 {
				t.Fatal(plan)
			}
			full := passes(t, next)
			for id, receipt := range full {
				receipt.RunID = "fresh"
				full[id] = receipt
			}
			result := CompareFull(plan, next, full, &Suite{RunID: "fresh", Status: "passed"})
			if !result.Passed || !result.BlockReuse || len(result.Invalid)+len(result.Review)+len(result.Missed) != 0 {
				t.Fatal(result)
			}
		})
	}
}

func TestBuildWithChangesReturnsTheDiffUsedForPlanning(t *testing.T) {
	base := sample(t, "old", sampleSource)
	next := sample(t, "new", strings.Replace(sampleSource, ">=", ">", 1))
	plan, changes := BuildWithChanges(base, next, passes(t, base), &Suite{RunID: "test-run", Status: "passed"})
	if len(changes) != 1 || changes[0].ID != rule || !slices.Equal(changes[0].Entries, []string{bulk, reserve}) {
		t.Fatal(changes)
	}
	d := decision(t, plan, "one", "run", "behavior-changed")
	if !slices.Contains(d.Reasons, Reason{Code: "behavior-changed", Subject: changes[0].ID, Entry: reserve}) {
		t.Fatal(d)
	}
}

func TestRunnerDataUsesLowerCamelCaseJSON(t *testing.T) {
	encoded, err := json.Marshal(Case{Entries: []string{lookup}, Inputs: Inputs{Toolchain: "go"}})
	if err != nil || !strings.Contains(string(encoded), `"entries":["api:stock/lookup"],"inputs":{`) ||
		!strings.Contains(string(encoded), `"toolchain":"go"`) {
		t.Fatalf("unexpected case encoding %s: %v", encoded, err)
	}
	encoded, err = json.Marshal(Receipt{Revision: "new", TestID: "unit", RunID: "fresh", Key: "k", Passed: false})
	const want = `{"revision":"new","testId":"unit","runId":"fresh","key":"k","passed":false}`
	if err != nil || string(encoded) != want {
		t.Fatalf("receipt encoding = %s, want %s: %v", encoded, want, err)
	}
}
