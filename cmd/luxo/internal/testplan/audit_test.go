package testplan

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

func TestFullRunCanInvalidateAnOptimisticPlan(t *testing.T) {
	old := sample(t, "base", sampleSource)
	target := sample(t, "target", sampleSource)
	past, full := passes(t, old), passes(t, target)
	for id, r := range full {
		r.RunID = "independent"
		full[id] = r
	}
	plan := Build(old, target, past)
	good := CompareFull(plan, target, full, &Suite{RunID: "independent", Status: "passed"})
	if !good.Complete || good.BlockReuse || good.WouldReuse != 2 || good.WouldRun != 1 || len(good.Failed) != 0 {
		t.Fatal(good)
	}
	for _, id := range []string{"gateway", "public"} {
		r := full[id]
		r.Passed = false
		full[id] = r
	}
	result := CompareFull(plan, target, full, &Suite{RunID: "independent", Status: "failed"})
	if !result.Complete || !result.BlockReuse || !slices.Equal(result.Missed, []string{"public"}) || !slices.Equal(result.Failed, []string{"gateway", "public"}) {
		t.Fatal(result)
	}
}

func TestUncertainSuitePreservesAMissedFailure(t *testing.T) {
	base := sample(t, "base", sampleSource)
	next := sample(t, "next", sampleSource)
	plan := Build(base, next, passes(t, base))
	full := passes(t, next)
	for id, r := range full {
		r.RunID = "next"
		r.Passed = id != "public"
		full[id] = r
	}
	for _, tc := range []struct {
		suite *Suite
		want  string
	}{
		{nil, "missing"},
		{&Suite{RunID: " ", Status: "failed"}, "invalid"},
		{&Suite{RunID: "old", Status: "failed"}, "run-mismatch"},
		{&Suite{RunID: "next", Status: "unknown"}, "invalid"},
		{&Suite{RunID: "next", Status: "passed"}, "inconsistent"},
		{&Suite{RunID: "next", Status: "incomplete"}, "incomplete"},
	} {
		got := CompareFull(plan, next, full, tc.suite)
		if got.Complete || got.Passed || !got.BlockReuse || got.SuiteIssue != tc.want ||
			!slices.Equal(got.Missed, []string{"public"}) || !slices.Equal(got.Missed, got.Failed) {
			t.Fatalf("suite %+v: %+v", tc.suite, got)
		}
	}
}

func TestFullRunRejectsCombinedRunsAndPreservesFailures(t *testing.T) {
	base := sample(t, "base", sampleSource)
	target := sample(t, "target", sampleSource)
	plan := Build(base, target, passes(t, base))
	full := passes(t, target)
	for id, receipt := range full {
		receipt.RunID = "target-run"
		receipt.Passed = id == "one"
		full[id] = receipt
	}
	public := full["public"]
	public.RunID = "another-target-run"
	full["public"] = public

	got := CompareFull(plan, target, full, &Suite{RunID: "target-run", Status: "failed"})
	if got.Complete || got.Passed || !got.BlockReuse || len(got.Invalid) != 0 ||
		got.WouldRun != 1 || got.WouldReuse != 2 ||
		!slices.Equal(got.Failed, []string{"gateway", "public"}) || !slices.Equal(got.Missed, []string{"public"}) {
		t.Fatal(got)
	}
	data, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(data), `"mixedRuns":true`) {
		t.Fatalf("mixed runs in report: %s / %v", data, err)
	}
}

func TestFullRunIgnoresInvalidReceiptsWhenCheckingRunIdentity(t *testing.T) {
	base := sample(t, "base", sampleSource)
	target := sample(t, "target", sampleSource)
	baseline := passes(t, base)
	plan := Build(base, target, baseline)
	for _, tc := range []struct {
		name string
		edit func(map[string]Receipt)
	}{
		{"wrong input key", func(full map[string]Receipt) {
			r := full["gateway"]
			r.RunID = "unrelated-run"
			r.Key = full["one"].Key
			full["gateway"] = r
		}},
		{"missing receipt", func(full map[string]Receipt) { delete(full, "gateway") }},
		{"baseline run", func(full map[string]Receipt) {
			r := full["gateway"]
			r.RunID = baseline["one"].RunID
			full["gateway"] = r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full := passes(t, target)
			for id, receipt := range full {
				receipt.RunID = "target-run"
				receipt.Passed = id == "one"
				full[id] = receipt
			}
			tc.edit(full)
			got := CompareFull(plan, target, full, &Suite{RunID: "target-run", Status: "failed"})
			if got.Complete || got.Passed || !got.BlockReuse || !slices.Equal(got.Invalid, []string{"gateway"}) ||
				!slices.Equal(got.Failed, []string{"public"}) || !slices.Equal(got.Missed, []string{"public"}) {
				t.Fatal(got)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), `"mixedRuns"`) {
				t.Fatalf("unexpected mixed runs in report: %s / %v", data, err)
			}
		})
	}
}

func TestShadowRejectsUnrelatedAndPartialRuns(t *testing.T) {
	base := sample(t, "base", sampleSource)
	target := sample(t, "target", sampleSource)
	old := passes(t, base)
	for _, tc := range []struct {
		name string
		edit func(*Plan, Snapshot, map[string]Receipt)
	}{
		{"untrusted plan", func(p *Plan, _ Snapshot, _ map[string]Receipt) { p.Shadow = false }},
		{"stale snapshot", func(p *Plan, _ Snapshot, _ map[string]Receipt) { p.Target = "stale" }},
		{"missing inventory", func(_ *Plan, n Snapshot, _ map[string]Receipt) { delete(n.Cases, "public") }},
		{"unplanned test", func(p *Plan, _ Snapshot, _ map[string]Receipt) { p.Decisions = p.Decisions[:1] }},
		{"duplicate test", func(p *Plan, _ Snapshot, _ map[string]Receipt) { p.Decisions = append(p.Decisions, p.Decisions[0]) }},
		{"missing outcome", func(_ *Plan, _ Snapshot, r map[string]Receipt) { delete(r, "one") }},
		{"extra outcome", func(_ *Plan, _ Snapshot, r map[string]Receipt) { r["addition"] = r["one"] }},
		{"substituted outcome", func(_ *Plan, _ Snapshot, r map[string]Receipt) { r["one"] = r["public"] }},
		{"baseline result", func(_ *Plan, _ Snapshot, r map[string]Receipt) { r["one"] = old["one"] }},
		{"same run", func(_ *Plan, _ Snapshot, r map[string]Receipt) {
			v := r["public"]
			v.RunID = old["public"].RunID
			r["public"] = v
		}},
		{"changed fixture", func(_ *Plan, n Snapshot, _ map[string]Receipt) {
			v := n.Cases["one"]
			v.Inputs.Fixtures = evidenceDigest("modified")
			n.Cases["one"] = v
		}},
		{"invalid key", func(_ *Plan, n Snapshot, _ map[string]Receipt) {
			v := n.Cases["one"]
			v.Inputs.Test = ""
			n.Cases["one"] = v
		}},
		{"wrong action", func(p *Plan, _ Snapshot, _ map[string]Receipt) { p.Decisions[0].Action = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := sample(t, target.Revision, sampleSource)
			current := passes(t, n)
			for id, r := range current {
				r.RunID = "fresh"
				current[id] = r
			}
			p := Build(base, n, old)
			tc.edit(&p, n, current)
			result := CompareFull(p, n, current, &Suite{RunID: "fresh", Status: "passed"})
			if result.Complete || !result.BlockReuse || len(result.Invalid) == 0 {
				t.Fatal(result)
			}
		})
	}
}

func TestRemovalRequiresReviewEvenAfterACompleteRun(t *testing.T) {
	old := sample(t, "base", sampleSource)
	target := sample(t, "target", sampleSource)
	delete(target.Cases, "one")
	full := passes(t, target)
	for id, r := range full {
		r.RunID = "independent"
		full[id] = r
	}
	plan := Build(old, target, passes(t, old))
	result := CompareFull(plan, target, full, &Suite{RunID: "independent", Status: "passed"})
	if !result.Complete || !result.BlockReuse || !slices.Equal(result.Review, []string{"one"}) {
		t.Fatal(result)
	}
}
