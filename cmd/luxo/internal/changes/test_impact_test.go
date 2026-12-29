package changes

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/testplan"
)

func testInventory(t testing.TB, dir string) map[string]any {
	t.Helper()
	s, err := readSnapshot(t.Context(), Input{Directory: dir}, true)
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]string{}
	for _, id := range []string{"test", "fixtures", "dependencies", "generator", "migrations", "configuration", "toolchain", "environment"} {
		in[id] = "sha256:" + strings.Repeat("b", 64)
	}
	cases := map[string]any{}
	for id, name := range map[string]string{"join": "enroll", "other": "unrelated"} {
		cases[id] = map[string]any{"entries": []string{"api:shop/" + name}, "inputs": in}
	}
	return map[string]any{"revision": s.revision.Digest, "cases": cases}
}

func selectionJSON(t testing.TB, a, b map[string]any) []byte {
	t.Helper()
	doc, err := json.Marshal(map[string]any{"format": 1, "baseline": a, "target": b}, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func makePlan(t testing.TB, left, right string, a, b map[string]any) TestReport {
	t.Helper()
	req := selectionJSON(t, a, b)
	r, err := PlanTests(t.Context(), Input{Directory: left}, Input{Directory: right}, bytes.NewReader(req))
	if err != nil {
		t.Fatalf("plan failure: %v", err)
	}
	var buf bytes.Buffer
	if err := WriteTestReport(&buf, r); err != nil || !strings.HasSuffix(buf.String(), "\n") || bytes.Contains(buf.Bytes(), []byte("score >")) {
		t.Fatalf("%v: %s", err, &buf)
	}
	if r.Format != 1 || r.Plan.Baseline != a["revision"] || r.Plan.Target != b["revision"] || r.Target.Digest != r.Plan.Target || r.Baseline.Digest != r.Plan.Baseline || !r.Plan.Shadow {
		t.Fatal(r)
	}
	return r
}

func testResults(r TestReport, runID, failure string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, v := range r.Plan.Decisions {
		out[v.ID] = map[string]any{"testId": v.ID, "revision": r.Target.Digest, "runId": runID, "key": v.InputKey, "passed": v.ID != failure}
	}
	return out
}

func addPassingBaseline(inventory map[string]any, report TestReport, runID string) {
	inventory["results"] = testResults(report, runID, "")
	inventory["suite"] = testplan.Suite{RunID: runID, Status: "passed"}
}

func TestImpactRunsAffectedCasesBeforeSeeingFullEvidence(t *testing.T) {
	left := compiledProject(t, behaviorSource)
	right := compiledProject(t, strings.Replace(behaviorSource, ">=", ">", 1))
	a, b := testInventory(t, left), testInventory(t, right)
	warm := makePlan(t, left, left, a, a)
	addPassingBaseline(a, warm, "baseline")
	r := makePlan(t, left, right, a, b)
	if r.Comparison != nil || len(r.Plan.FullReasons) != 0 || len(r.Plan.Decisions) != 2 {
		t.Fatal(r)
	}
	run, reuse := r.Plan.Decisions[0], r.Plan.Decisions[1]
	if run.ID != "join" || run.Action != "run" || reuse.ID != "other" || reuse.Action != "reuse-candidate" {
		t.Fatal(r.Plan)
	}
	if !slices.Contains(run.Reasons, testplan.Reason{Code: "behavior-changed", Subject: "fn:shop/qualifies", Entry: "api:shop/enroll"}) {
		t.Fatal(run)
	}
	if len(r.Locations) != 1 || r.Locations[0].Subject != "fn:shop/qualifies" || r.Locations[0].Before == nil || r.Locations[0].Before.File != "origin/shop.luxo" || r.Locations[0].After == nil || r.Locations[0].After.Line != 1 {
		t.Fatal(r)
	}
	b["results"] = testResults(r, "full", "join")
	b["suite"] = map[string]string{"runId": "full", "status": "failed"}
	full := makePlan(t, left, right, a, b)
	if full.Comparison == nil || !full.Comparison.Complete || full.Comparison.WouldRun != 1 || full.Comparison.WouldReuse != 1 || !slices.Equal(full.Comparison.Failed, []string{"join"}) || len(full.Comparison.Missed) != 0 {
		t.Fatal(full)
	}
	before, _ := json.Marshal(r.Plan)
	after, _ := json.Marshal(full.Plan)
	if !bytes.Equal(before, after) {
		t.Fatalf("plan changed after seeing full run: %s\n%s", before, after)
	}
	b["results"] = testResults(r, "full", "other")
	missed := makePlan(t, left, right, a, b)
	if !slices.Equal(missed.Comparison.Missed, []string{"other"}) || !missed.Comparison.BlockReuse {
		t.Fatal(missed)
	}
}

func TestImpactNeedsTheOutcomeOfTheWholeRun(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	a, b := testInventory(t, dir), testInventory(t, dir)
	warm := makePlan(t, dir, dir, a, a)
	addPassingBaseline(a, warm, "baseline")
	plan := makePlan(t, dir, dir, a, b)
	b["results"] = testResults(plan, "target", "")
	missing := makePlan(t, dir, dir, a, b).Comparison
	if missing == nil || missing.Passed || missing.Complete || !missing.BlockReuse {
		t.Fatalf("all tests passed without an outcome for the test process: %+v", missing)
	}
	for _, tc := range []struct{ run, status, failure, issue string }{
		{"target", "passed", "", ""},
		{"target", "failed", "", "inconsistent"},
		{"target", "passed", "join", "inconsistent"},
		{"target", "incomplete", "", "incomplete"},
		{"target", "unknown", "", "invalid"},
		{"different", "passed", "", "run-mismatch"},
		{"", "passed", "", "invalid"},
	} {
		b["suite"] = map[string]string{"runId": tc.run, "status": tc.status}
		b["results"] = testResults(plan, "target", tc.failure)
		r := makePlan(t, dir, dir, a, b).Comparison
		if r == nil || r.Passed != (tc.issue == "") || r.Complete != r.Passed ||
			r.BlockReuse == r.Passed || r.SuiteIssue != tc.issue {
			t.Errorf("%+v: %+v", tc, r)
		}
	}
	delete(b, "results")
	if r := makePlan(t, dir, dir, a, b).Comparison; r == nil || r.Complete || len(r.Invalid) != 2 {
		t.Fatalf("suite without receipts: %+v", r)
	}
}

func TestImpactRequiresOneCompletePassingBaseline(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	a, b := testInventory(t, dir), testInventory(t, dir)
	warm := makePlan(t, dir, dir, a, b)
	b["results"] = testResults(warm, "target", "")
	b["suite"] = testplan.Suite{RunID: "target", Status: "passed"}

	for _, tc := range []struct {
		name, run, status, failure, issue string
		mixed, missing, staleKey          bool
		reuse                             bool
	}{
		{name: "single passing run", run: "baseline", status: "passed", reuse: true},
		{name: "missing suite", issue: "missing"},
		{name: "partial runs without suite", mixed: true, issue: "missing"},
		{name: "partial runs with suite", run: "baseline", status: "passed", mixed: true, issue: "mixed-runs"},
		{name: "missing baseline case", run: "baseline", status: "passed", missing: true, issue: "invalid-receipts"},
		{name: "stale baseline key", run: "baseline", status: "passed", staleKey: true, issue: "invalid-receipts"},
		{name: "suite for another run", run: "unrelated-run", status: "passed", issue: "run-mismatch"},
		{name: "setup or teardown incomplete", run: "baseline", status: "incomplete", issue: "incomplete"},
		{name: "failed suite", run: "baseline", status: "failed", failure: "join", issue: "failed"},
		{name: "suite claims success despite case failure", run: "baseline", status: "passed", failure: "join", issue: "inconsistent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipts := testResults(warm, "baseline", tc.failure)
			if tc.mixed {
				receipts["other"]["runId"] = "another-shard"
			}
			if tc.missing {
				delete(receipts, "join")
			}
			if tc.staleKey {
				receipts["join"]["key"] = receipts["other"]["key"]
			}
			a["results"] = receipts
			delete(a, "suite")
			if tc.status != "" {
				a["suite"] = testplan.Suite{RunID: tc.run, Status: tc.status}
			}
			report := makePlan(t, dir, dir, a, b)
			wantAction := "run"
			if tc.reuse {
				wantAction = "reuse-candidate"
			}
			if len(report.Plan.Decisions) != 2 {
				t.Fatal(report.Plan)
			}
			for _, d := range report.Plan.Decisions {
				if d.Action != wantAction {
					t.Errorf("decision for %q: got %+v, want %s", d.ID, d, wantAction)
				}
				if tc.issue != "" && !slices.Contains(d.Reasons, testplan.Reason{Code: "baseline-suite-" + tc.issue}) {
					t.Errorf("missing suite issue %q: %+v", tc.issue, d)
				}
				if d.ID == tc.failure && !slices.Contains(d.Reasons, testplan.Reason{Code: "receipt-not-passed"}) {
					t.Errorf("lost failing case reason: %+v", d)
				}
			}
			// A fresh complete target run is still auditable with an unusable baseline.
			if report.Comparison == nil || !report.Comparison.Complete || !report.Comparison.Passed {
				t.Fatalf("target run: %+v", report.Comparison)
			}
		})
	}
}

func TestImpactDoesNotReuseBaselineRunForTargetComparison(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	a, b := testInventory(t, dir), testInventory(t, dir)
	warm := makePlan(t, dir, dir, a, b)
	receipts := testResults(warm, "baseline", "")
	receipts["other"]["runId"] = "another-shard"
	a["results"] = receipts
	a["suite"] = testplan.Suite{RunID: "suite-only", Status: "incomplete"}

	for _, run := range []string{"baseline", "another-shard", "suite-only", "padded-suite"} {
		t.Run(run, func(t *testing.T) {
			if run == "suite-only" || run == "padded-suite" {
				delete(a, "results")
			}
			if run == "padded-suite" {
				a["suite"] = testplan.Suite{RunID: " padded-suite ", Status: "incomplete"}
			}
			b["results"] = testResults(warm, run, "")
			b["suite"] = testplan.Suite{RunID: run, Status: "passed"}
			report := makePlan(t, dir, dir, a, b).Comparison
			if report == nil || report.Complete || report.Passed || !report.BlockReuse ||
				!slices.Equal(report.Invalid, []string{"join", "other"}) {
				t.Fatalf("accepted baseline run for full target comparison: %+v", report)
			}
		})
	}
}

func TestImpactWholeSnapshotGuard(t *testing.T) {
	left := compiledProject(t, behaviorSource)
	a := testInventory(t, left)
	addPassingBaseline(a, makePlan(t, left, left, a, a), "first")
	for _, tc := range []struct{ name, path, reason string }{
		{"migration", "migrations/1.sql", "migrations-changed"},
		{"module", "go.mod", "dependencies-changed"},
		{"lockfile", "go.sum", "dependencies-changed"},
		{"manual", "service/shop/helper.go", "native-changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			right := compiledProject(t, behaviorSource)
			writeArtifact(t, right, tc.path, "private-content-omitted")
			b := testInventory(t, right)
			for _, pair := range []struct {
				from, to    string
				first, last map[string]any
			}{{left, right, a, b}, {right, left, b, a}} {
				r := makePlan(t, pair.from, pair.to, pair.first, pair.last)
				if !slices.Contains(r.Plan.FullReasons, testplan.Reason{Code: tc.reason, Subject: tc.path}) {
					t.Fatal(r)
				}
				for _, d := range r.Plan.Decisions {
					if d.Action != "run" {
						t.Fatal(d)
					}
				}
			}
		})
	}
}

func TestImpactAccountsForEveryChangedDeclaration(t *testing.T) {
	cases := []struct{ name, base, next, want string }{
		{"private-signature", "fn tune(count: Int = 5): Int { return count }", "fn tune(count: Int = 6): Int { return count }", "declarations-changed"},
		{"wire-addition", "", "api edit(): Int { return 1 }", "wire-changed"},
		{"comment-only", "// 注释 1", "// 注释 2", ""},
		{"same-file-helper", "fn local(): Int { return 1 }", "fn local(): Int { return 2 }", "source-unattributed"},
		{"unbound-declaration", "", "fn local(): Int { return 1 }", "declarations-changed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			left := compiledProject(t, tc.base+"\n"+behaviorSource)
			right := compiledProject(t, tc.next+"\n"+strings.Replace(behaviorSource, ">=", ">", 1))
			a, b := testInventory(t, left), testInventory(t, right)
			addPassingBaseline(a, makePlan(t, left, left, a, a), "first")
			r := makePlan(t, left, right, a, b)
			if tc.want != "" {
				if !slices.ContainsFunc(r.Plan.FullReasons, func(x testplan.Reason) bool { return x.Code == tc.want }) {
					t.Fatal(r)
				}
				return
			}
			if len(r.Plan.FullReasons) != 0 || r.Plan.Decisions[1].Action != "reuse-candidate" {
				t.Fatal(r)
			}
		})
	}
}

func TestImpactRequiresExactSnapshots(t *testing.T) {
	left := compiledProject(t, behaviorSource)
	a := testInventory(t, left)
	verify := func(ctx context.Context, from, to string, doc []byte) {
		t.Helper()
		if _, err := PlanTests(ctx, Input{Directory: from}, Input{Directory: to}, bytes.NewReader(doc)); err == nil || strings.Contains(err.Error(), "private-content-omitted") {
			t.Fatalf("expected a sanitized error: %v", err)
		}
	}
	cx, cancel := context.WithCancel(t.Context())
	cancel()
	verify(cx, left, left, selectionJSON(t, a, a))
	verify(t.Context(), left, t.TempDir(), selectionJSON(t, a, a))
	for _, item := range []struct{ path, src string }{
		{"origin/shop.luxo", "!!private-content-omitted"},
		{"origin/shop.luxo", behaviorSource + "\napi undeclared(): Int { return 1 }"},
		{contractsPath, `{"version":1,"contracts":[{"id":"private-content-omitted","subjects":[]}]}`},
	} {
		bad := compiledProject(t, behaviorSource)
		writeArtifact(t, bad, item.path, item.src)
		b := testInventory(t, bad)
		verify(t.Context(), left, bad, selectionJSON(t, a, b))
		verify(t.Context(), bad, left, selectionJSON(t, b, a))
	}
	other := compiledProject(t, strings.Replace(behaviorSource, ">=", ">", 1))
	verify(t.Context(), left, other, selectionJSON(t, a, a))
	verify(t.Context(), other, left, selectionJSON(t, a, a))
}

func TestImpactDoesNotTrustMalformedRunnerData(t *testing.T) {
	left := compiledProject(t, behaviorSource)
	a, b := testInventory(t, left), testInventory(t, left)
	receipts := testResults(makePlan(t, left, left, a, b), "first", "")
	a["results"] = receipts
	real := string(selectionJSON(t, a, b))
	for _, doc := range []string{
		"", "null", real + "{}", strings.Repeat(" ", MaxReportBytes+1),
		strings.Replace(real, `"format":1`, `"format":1,"format":1`, 1),
		strings.Replace(real, `"format":1`, `"format":2`, 1),
		strings.Replace(real, `"test":`, `"untrusted":`, 1),
		strings.Replace(real, `"passed":true`, `"passed":null`, 1),
		strings.Replace(real, `"other":`, `"   ":`, 1),
		strings.Replace(real, `"api:shop/enroll"`, `" "`, 1),
		strings.Replace(real, `"runId":"first"`, `"runId":"hidden\u0000id"`, 1),
		strings.Replace(real, `"testId":"join"`, `"testId":"other"`, 1),
		strings.Replace(real, `"cases":`, `"cases":{},"expected":`, 1),
	} {
		if _, err := PlanTests(t.Context(), Input{Directory: left}, Input{Directory: left}, strings.NewReader(doc)); err == nil {
			t.Fatal("accepted malformed runner data")
		}
	}
	b["cases"] = map[string]any{}
	if _, err := PlanTests(t.Context(), Input{Directory: left}, Input{Directory: left}, bytes.NewReader(selectionJSON(t, a, b))); err == nil {
		t.Fatal("empty candidate inventory")
	}
	if err := WriteTestReport(io.Discard, TestReport{Target: Revision{Ref: strings.Repeat("X", MaxReportBytes)}}); !errors.Is(err, ErrReportTooLarge) {
		t.Fatal(err)
	}
}

func TestImpactRejectsStaleRelationAndAPIMetadata(t *testing.T) {
	for _, app := range []struct{ before, after string }{
		{relationFixture, strings.Replace(relationFixture, "memberships.team", "memberships.fallback", 1)},
		{behaviorSource, strings.Replace(behaviorSource, "unrelated(): Int {", "unrelated(): Int @deprecated {", 1)},
	} {
		dir := compiledProject(t, app.before)
		writeArtifact(t, dir, "origin/shop.luxo", app.after)
		a := testInventory(t, dir)
		_, err := PlanTests(t.Context(), Input{Directory: dir}, Input{Directory: dir}, bytes.NewReader(selectionJSON(t, a, a)))
		if err == nil || !strings.Contains(err.Error(), "Schema") {
			t.Fatalf("expected inconsistent Schema, got %v", err)
		}
	}
}

func TestImpactAttributesOneSidedLocations(t *testing.T) {
	left := compiledProject(t, behaviorSource)
	right := compiledProject(t, behaviorSource+"\napi deleteDraft(): Boolean { return false }")
	before, after := testInventory(t, left), testInventory(t, right)
	for _, tc := range []struct {
		old, now string
		a, b     map[string]any
		added    bool
	}{
		{left, right, before, after, true}, {right, left, after, before, false},
	} {
		r := makePlan(t, tc.old, tc.now, tc.a, tc.b)
		if len(r.Locations) != 1 || r.Locations[0].Subject != "api:shop/deleteDraft" || (r.Locations[0].Before == nil) != tc.added || (r.Locations[0].After != nil) != tc.added {
			t.Fatal(r.Locations)
		}
	}
}

func TestChangesPlanUsesGitWithoutTouchingWorktree(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	gitTest(t, dir, "init", "-q")
	base := gitSnapshot(t, dir)
	a := testInventory(t, dir)
	addPassingBaseline(a, makePlan(t, dir, dir, a, a), "first")
	writeArtifact(t, dir, "origin/shop.luxo", strings.Replace(behaviorSource, ">=", ">", 1))
	next := gitSnapshot(t, dir)
	b := testInventory(t, dir)
	name := filepath.Join(dir, "origin/shop.luxo")
	if err := os.WriteFile(name, []byte("unrelated worktree"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := PlanTests(t.Context(), Input{Directory: dir, Revision: base}, Input{Directory: dir, Revision: next}, bytes.NewReader(selectionJSON(t, a, b)))
	if err != nil || r.Target.Commit != next || r.Baseline.Commit != base || r.Plan.Decisions[1].Action != "reuse-candidate" {
		t.Fatal(r, err)
	}
	if data, err := os.ReadFile(name); err != nil || string(data) != "unrelated worktree" {
		t.Fatal(string(data), err)
	}
}

func TestHiddenRelationKeyChangeSeparatesImpactFromDeclarationFallback(t *testing.T) {
	source := strings.Replace(hiddenOwnerSource, "api score(", "api enroll(", 1) + "\napi unrelated(): Int { return 7 }"
	base, target := hiddenOwnerProjects(t, source)
	a, b := testInventory(t, base), testInventory(t, target)
	addPassingBaseline(a, makePlan(t, base, base, a, a), "baseline")
	b["results"] = testResults(makePlan(t, base, target, a, b), "full", "join")
	b["suite"] = map[string]string{"runId": "full", "status": "failed"}

	t.Run("behavior selects the affected case", func(t *testing.T) {
		assertHiddenRelationBehaviorImpact(t, base, target, selectionJSON(t, a, b))
	})

	t.Run("declaration change still requires a full trial", func(t *testing.T) {
		report := makePlan(t, base, target, a, b)
		guard := testplan.Reason{Code: "declarations-changed", Subject: "origin/shop.luxo"}
		if !slices.Equal(report.Plan.FullReasons, []testplan.Reason{guard}) ||
			len(report.Plan.Decisions) != 2 || slices.ContainsFunc(report.Plan.Decisions, func(d testplan.Decision) bool {
			return d.Action != "run"
		}) {
			t.Fatal(report.Plan)
		}
		comparison := report.Comparison
		if comparison == nil || !comparison.Complete || comparison.Passed || !comparison.BlockReuse ||
			comparison.WouldRun != 2 || comparison.WouldReuse != 0 ||
			!slices.Equal(comparison.Failed, []string{"join"}) || len(comparison.Missed) != 0 {
			t.Fatal(comparison)
		}
	})
}

func assertHiddenRelationBehaviorImpact(t *testing.T, base, target string, request []byte) {
	t.Helper()
	req, err := decodeTestRequest(bytes.NewReader(request))
	if err != nil {
		t.Fatal(err)
	}
	before, err := req.Baseline.checked(t.Context(), Input{Directory: base})
	if err != nil {
		t.Fatal(err)
	}
	after, err := req.Target.checked(t.Context(), Input{Directory: target})
	if err != nil {
		t.Fatal(err)
	}
	plan, delta := testplan.BuildWithChanges(before.inventory, after.inventory, before.results, req.Baseline.Suite)
	comparison := testplan.CompareFull(plan, after.inventory, after.results, req.Target.Suite)
	if len(plan.FullReasons) != 0 || len(plan.Uncovered) != 0 || len(delta) != 1 ||
		len(plan.Decisions) != 2 || !comparison.Complete || comparison.Passed ||
		!slices.Equal(comparison.Failed, []string{"join"}) || len(comparison.Missed) != 0 {
		t.Fatalf("lost relation impact: %+v, %+v", delta, comparison)
	}
	affected, unrelated := plan.Decisions[0], plan.Decisions[1]
	reason := testplan.Reason{Code: "behavior-changed", Subject: "field:shop/Purchase.owner", Entry: "api:shop/enroll"}
	if affected.ID != "join" || affected.Action != "run" || !slices.Equal(affected.Reasons, []testplan.Reason{reason}) ||
		unrelated.ID != "other" || unrelated.Action != "reuse-candidate" ||
		!slices.Equal(unrelated.Reasons, []testplan.Reason{{Code: "inputs-match"}}) {
		t.Fatal(plan.Decisions)
	}
}
