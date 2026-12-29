package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/changes"
	"github.com/light-speak/luxo/cmd/luxo/internal/testplan"
)

func TestChangesTestsHelpExplainsComparisonInputsAndOutcome(t *testing.T) {
	cmd := newChangesCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"tests", "--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"baseline.results", "baseline.suite", "target.results", "target.suite", "comparison.passed"} {
		if !strings.Contains(out.String(), field) {
			t.Errorf("missing %s in comparison instructions", field)
		}
	}
}

func TestChangesTestsAcceptsInventoryWithoutRunningApplication(t *testing.T) {
	dir := changesFixture(t, true)
	t.Chdir(dir)
	var report changes.Report
	if err := json.Unmarshal(executeChanges(t, "--base-dir", dir), &report); err != nil {
		t.Fatal(err)
	}
	digest := report.Sources["application"].Baseline.Digest
	data := fmt.Sprintf(`{"revision":"%s","cases":{"missing-inputs":{"entries":["api:shop/listOrders"]}}}`, digest)
	runner := `{"format":1,"baseline":` + data + `,"target":` + data + `}`
	plan, out := executeChangesTests(t, dir, []byte(runner))
	if !plan.Plan.Shadow || plan.Plan.Target != digest || len(plan.Plan.Decisions) != 1 || plan.Plan.Decisions[0].Action != "run" || plan.Comparison != nil || strings.Contains(out, "do-not-export") {
		t.Fatalf("incorrect test plan: %s", out)
	}
}

func TestChangesTestsPreservesFullRunAttribution(t *testing.T) {
	dir := changesFixture(t, true)
	t.Chdir(dir)
	var report changes.Report
	if err := json.Unmarshal(executeChanges(t, "--base-dir", dir), &report); err != nil {
		t.Fatal(err)
	}
	revision := report.Sources["application"].Baseline.Digest
	digest := "sha256:" + strings.Repeat("a", 64)
	input := testplan.Inputs{
		Test: digest, Fixtures: digest, Dependencies: digest, Generator: digest,
		Migrations: digest, Configuration: digest, Toolchain: digest, Environment: digest,
	}
	cases := map[string]testplan.Case{}
	for _, id := range []string{"failure", "other-shard", "wrong-key"} {
		cases[id] = testplan.Case{Entries: []string{"api:shop/listOrders"}, Inputs: input}
	}
	type inventory struct {
		Revision string                      `json:"revision"`
		Cases    map[string]testplan.Case    `json:"cases"`
		Results  map[string]testplan.Receipt `json:"results,omitempty"`
		Suite    *testplan.Suite             `json:"suite,omitempty"`
	}
	baseline := inventory{Revision: revision, Cases: cases}
	target := baseline
	plan := func() (changes.TestReport, string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"format": 1, "baseline": baseline, "target": target})
		if err != nil {
			t.Fatal(err)
		}
		return executeChangesTests(t, dir, data)
	}
	initial, _ := plan()
	baseline.Results = make(map[string]testplan.Receipt, len(cases))
	target.Results = make(map[string]testplan.Receipt, len(cases))
	target.Suite = &testplan.Suite{RunID: "full-run", Status: "failed"}
	for _, d := range initial.Plan.Decisions {
		r := testplan.Receipt{Revision: revision, TestID: d.ID, Key: d.InputKey, RunID: "base-" + d.ID, Passed: true}
		baseline.Results[d.ID] = r
		r.RunID = "full-run"
		r.Passed = d.ID == "other-shard"
		target.Results[d.ID] = r
	}
	// A collection of separate baseline successes cannot authorize reuse.
	mixed, _ := plan()
	if got := mixed.Comparison; got == nil || got.WouldReuse != 0 || got.WouldRun != len(cases) {
		t.Fatalf("mixed baseline runs: %+v", got)
	}
	baseline.Suite = &testplan.Suite{RunID: "base-run", Status: "passed"}
	for id, r := range baseline.Results {
		r.RunID = baseline.Suite.RunID
		baseline.Results[id] = r
	}
	wrong := target.Results["wrong-key"]
	target.Results["wrong-key"] = testplan.Receipt{
		Revision: revision, TestID: wrong.TestID, RunID: "unrelated-run", Key: digest,
	}
	comparison, raw := plan()
	assertIncompleteMiss(t, comparison.Comparison, "wrong-key")
	if comparison.Comparison.SuiteIssue != "" || strings.Contains(raw, `"mixedRuns"`) {
		t.Fatal(raw)
	}
	wrong.RunID = "another-full-run"
	wrong.Passed = true
	target.Results["wrong-key"] = wrong
	comparison, raw = plan()
	assertIncompleteMiss(t, comparison.Comparison)
	if !strings.Contains(raw, `"mixedRuns":true`) {
		t.Fatal(raw)
	}
	wrong.RunID = target.Suite.RunID
	target.Results["wrong-key"] = wrong
	target.Suite.Status = "incomplete"
	comparison, raw = plan()
	assertIncompleteMiss(t, comparison.Comparison)
	if comparison.Comparison.MixedRuns || !strings.Contains(raw, `"suiteIssue":"incomplete"`) {
		t.Fatal(raw)
	}
}

func assertIncompleteMiss(t *testing.T, got *testplan.Comparison, invalid ...string) {
	t.Helper()
	if got == nil || got.Complete || got.Passed || !got.BlockReuse || got.WouldReuse != 3 ||
		!slices.Equal(got.Invalid, invalid) || !slices.Equal(got.Failed, []string{"failure"}) ||
		!slices.Equal(got.Missed, []string{"failure"}) {
		t.Fatal(got)
	}
}

func executeChangesTests(t *testing.T, dir string, inventory []byte) (changes.TestReport, string) {
	t.Helper()
	var out bytes.Buffer
	cmd := newChangesCommand()
	cmd.SetIn(bytes.NewReader(inventory))
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"tests", "--base-dir", dir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("runner: %v %s", err, out.String())
	}
	var plan changes.TestReport
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("decode test report: %v %s", err, out.String())
	}
	return plan, out.String()
}

func TestChangesTestsRejectsInvalidInputsWithoutOutput(t *testing.T) {
	for _, args := range [][]string{
		{"tests"},
		{"tests", "--from", "HEAD", "--base-dir", "."},
		{"tests", "--base-dir", ".", "unexpected"},
		{"tests", "--base-dir", "."},
	} {
		cmd := newChangesCommand()
		var out bytes.Buffer
		cmd.SetIn(strings.NewReader(`{"format":2}`))
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || out.Len() > 0 {
			t.Fatalf("accepted %v: %v %q", args, err, out.String())
		}
	}
}
