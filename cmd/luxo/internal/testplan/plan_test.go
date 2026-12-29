package testplan

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

const (
	sampleSource = `fn allowed(remaining: Int, request: Int): Boolean { return remaining >= request }
api reserve(remaining: Int, request: Int): Boolean { return allowed(remaining, request) }
api bulk(remaining: Int, request: Int): Boolean { return allowed(remaining, request) }
api lookup(): Int { return 42 }
api bridge(): Int @native`
	reserve = "api:stock/reserve"
	bulk    = "api:stock/bulk"
	lookup  = "api:stock/lookup"
	bridge  = "api:stock/bridge"
	rule    = "fn:stock/allowed"
)

func graphFor(t testing.TB, source string) *behavior.Graph {
	t.Helper()
	const filename = "origin/stock.luxo"
	tokens, lex := lexer.New(source, filename).Tokenize()
	file, parse := parser.New(tokens).Parse(filename)
	if len(lex)+len(parse) != 0 {
		t.Fatal(lex, parse)
	}
	out := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true})
	if len(out.Errors) > 0 {
		t.Fatal(out.Errors)
	}
	view, err := semantic.CompilationView(out)
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	return behavior.Build(out, compiled.Catalog)
}

func sample(t testing.TB, version, source string) Snapshot {
	t.Helper()
	cases := make(map[string]Case)
	for id, entry := range map[string]string{"one": reserve, "public": lookup, "gateway": bridge} {
		in := evidenceInputs()
		in.Test = evidenceDigest(id)
		cases[id] = Case{Inputs: in, Entries: []string{entry}}
	}
	return Snapshot{Revision: version, Graph: graphFor(t, source), Cases: cases}
}

func passes(t testing.TB, snapshot Snapshot) map[string]Receipt {
	t.Helper()
	results := make(map[string]Receipt)
	for id, test := range snapshot.bound().Cases {
		key, err := test.Inputs.Key(id)
		if err != nil {
			t.Fatal(err)
		}
		results[id] = Receipt{Revision: snapshot.Revision, TestID: id, Key: key, Passed: true, RunID: "test-run"}
	}
	return results
}

func Build(base, next Snapshot, receipts map[string]Receipt) Plan {
	plan, _ := BuildWithChanges(base, next, receipts, &Suite{RunID: "test-run", Status: "passed"})
	return plan
}

func TestWholeBaselineAffectsIndependentCases(t *testing.T) {
	base := sample(t, "base", sampleSource)
	next := sample(t, "next", sampleSource)
	for _, tc := range []struct {
		name  string
		suite *Suite
		pass  bool
		issue string
	}{
		{"no setup or teardown result", nil, true, "missing"},
		{"unfinished cleanup", &Suite{RunID: "test-run", Status: "incomplete"}, true, "incomplete"},
		{"failed case", &Suite{RunID: "test-run", Status: "failed"}, false, "failed"},
		{"failed case hidden by suite", &Suite{RunID: "test-run", Status: "passed"}, false, "inconsistent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := passes(t, base)
			item := prior["one"]
			item.Passed = tc.pass
			prior["one"] = item
			plan, _ := BuildWithChanges(base, next, prior, tc.suite)
			d := decision(t, plan, "public", "run", "baseline-suite-"+tc.issue)
			if d.InputKey != prior["public"].Key {
				t.Fatal("baseline failure changed the target key")
			}
		})
	}
}

func decision(t testing.TB, plan Plan, id, action, cause string) Decision {
	t.Helper()
	i := slices.IndexFunc(plan.Decisions, func(d Decision) bool { return d.ID == id })
	if i < 0 {
		t.Fatalf("missing %q in %+v", id, plan)
	}
	d := plan.Decisions[i]
	if d.Action != action || !slices.ContainsFunc(d.Reasons, func(r Reason) bool { return r.Code == cause }) {
		t.Fatalf("%s: want %s / %s, got %+v", id, action, cause, d)
	}
	return d
}

func TestThresholdChangeSeparatesOpaqueAndUncoveredEntries(t *testing.T) {
	old := sample(t, "before", sampleSource)
	next := sample(t, "after", strings.Replace(sampleSource, ">=", ">", 1))
	plan := Build(old, next, passes(t, old))
	if !plan.Shadow || plan.Baseline != "before" || plan.Target != "after" || len(plan.Decisions) != 3 {
		t.Fatal(plan)
	}
	d := decision(t, plan, "one", "run", "behavior-changed")
	if !slices.Contains(d.Reasons, Reason{Code: "behavior-changed", Subject: rule, Entry: reserve}) {
		t.Fatal(d)
	}
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	decision(t, plan, "gateway", "run", "opaque-entry")
	if !slices.Equal(plan.Uncovered, []string{bulk}) {
		t.Fatal(plan.Uncovered)
	}
}

func TestPlanningUsesBothRevisionsAndActualTestInventory(t *testing.T) {
	old := sample(t, "old", sampleSource)
	next := sample(t, "new", strings.Replace(sampleSource, "return allowed(remaining, request)", "return true", 1))
	next.Cases["add"] = Case{Inputs: evidenceInputs(), Entries: []string{bulk}}
	delete(next.Cases, "public")
	records := passes(t, old)
	for _, pair := range [][2]Snapshot{{old, next}, {next, old}} {
		plan := Build(pair[0], pair[1], records)
		decision(t, plan, "one", "run", "behavior-changed")
	}
	plan := Build(old, next, records)
	decision(t, plan, "add", "run", "test-added")
	decision(t, plan, "public", "review", "test-removed")
}

func TestNoReuseWithPartialEvidence(t *testing.T) {
	old := sample(t, "old", sampleSource)
	next := sample(t, "next", sampleSource)
	records := passes(t, old)
	for _, tc := range []struct {
		name   string
		change func(*Snapshot)
	}{
		{"fixtures-changed", func(n *Snapshot) {
			item := n.Cases["public"]
			item.Inputs.Fixtures = evidenceDigest("fixture")
			n.Cases["public"] = item
		}},
		{"entries-changed", func(n *Snapshot) {
			item := n.Cases["public"]
			item.Entries = []string{reserve}
			n.Cases["public"] = item
		}},
		{"entry-missing", func(n *Snapshot) { item := n.Cases["public"]; item.Entries = nil; n.Cases["public"] = item }},
		{"entry-unknown", func(n *Snapshot) {
			item := n.Cases["public"]
			item.Entries = []string{"api:stock/disappeared"}
			n.Cases["public"] = item
		}},
		{"analysis-unavailable", func(n *Snapshot) { n.Graph = nil }},
		{"target-revision-missing", func(n *Snapshot) { n.Revision = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := sample(t, next.Revision, sampleSource)
			tc.change(&v)
			decision(t, Build(old, v, records), "public", "run", tc.name)
		})
	}
	decision(t, Build(old, next, nil), "public", "run", "receipt-revision-missing")
}
