// Package testplan compares compiler facts with a runner's complete test
// inventory. Its plans are observations only. No test is skipped or run here.
package testplan

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/cmd/luxo/internal/behavior"
)

// Case associates a runner's stable test ID with the entries it exercises.
// Naming a test on a contract alone never establishes an entry assertion.
type Case struct {
	Entries []string `json:"entries"`
	Inputs  Inputs   `json:"inputs"`
}

type Snapshot struct {
	Revision        string
	Graph           *behavior.Graph
	Cases           map[string]Case
	ContractSources map[string]string
}

type Plan struct {
	Baseline    string     `json:"baseline"`
	Target      string     `json:"target"`
	Shadow      bool       `json:"shadow"`
	Decisions   []Decision `json:"decisions"`
	Uncovered   []string   `json:"uncovered"`
	Unmapped    []string   `json:"unmapped,omitempty"`
	FullReasons []Reason   `json:"fullReasons,omitempty"`
	Unchecked   []string   `json:"unchecked,omitempty"`

	baselineRuns       map[string]struct{}
	targetWithoutTests []string
}

type Decision struct {
	ID          string   `json:"id"`
	Action      string   `json:"action"`
	Reasons     []Reason `json:"reasons"`
	InputKey    string   `json:"inputKey,omitempty"`
	BaselineRun string   `json:"baselineRun,omitempty"`
}

type Reason struct {
	Code    string `json:"code"`
	Subject string `json:"subject,omitempty"`
	Entry   string `json:"entry,omitempty"`
}

type impact struct {
	entries          map[string][]Reason
	tests            map[string][]Reason
	unchecked        map[string]struct{}
	baseline, target map[string]bool
}

// BuildWithChanges returns the plan and the exact behavior diff used to derive it.
// Only mark a reuse candidate after both analyses, the complete baseline
// run and all independent runner inputs agree. Unknown code can hide an
// incoming edge even when it does not appear in the selected behavior slice.
func BuildWithChanges(base, next Snapshot, receipts map[string]Receipt, suite *Suite) (Plan, []behavior.Change) {
	base, next = base.bound(), next.bound()
	ids := make([]string, 0, len(next.Cases))
	for id := range next.Cases {
		ids = append(ids, id)
	}
	for id := range base.Cases {
		if _, exists := next.Cases[id]; !exists {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	plan := Plan{Baseline: base.Revision, Target: next.Revision, Shadow: true,
		Decisions: make([]Decision, 0, len(ids)), Uncovered: []string{}}
	plan.baselineRuns = receiptRuns(receipts)
	suiteIssue := baselineSuiteIssue(base, receipts, plan.baselineRuns, suite)
	if suiteIssue != "" {
		suiteIssue = "baseline-suite-" + suiteIssue
	}
	if suite != nil && strings.TrimSpace(suite.RunID) != "" {
		if plan.baselineRuns == nil {
			plan.baselineRuns = make(map[string]struct{}, 1)
		}
		plan.baselineRuns[strings.TrimSpace(suite.RunID)] = struct{}{}
	}
	idx, changes := index(base, next)
	bound := map[string]bool{}
	for _, id := range ids {
		test, exists := next.Cases[id]
		if !exists {
			plan.Decisions = append(plan.Decisions, Decision{ID: id, Action: "review", Reasons: []Reason{{Code: "test-removed"}}})
			continue
		}
		for _, entry := range test.Entries {
			bound[entry] = true
		}
		receipt := receipts[id]
		d := idx.decide(base, next.Revision, id, test, receipt, suiteIssue)
		d.BaselineRun = receipt.RunID
		plan.Decisions = append(plan.Decisions, d)
	}
	for id := range idx.target {
		if bound[id] {
			continue
		}
		plan.targetWithoutTests = append(plan.targetWithoutTests, id)
		if len(idx.entries[id]) != 0 {
			plan.Uncovered = append(plan.Uncovered, id)
		}
	}
	slices.Sort(plan.Uncovered)
	for id := range idx.tests {
		if _, exists := next.Cases[id]; !exists {
			plan.Unmapped = append(plan.Unmapped, id)
		}
	}
	slices.Sort(plan.Unmapped)
	plan.Unchecked = slices.Sorted(maps.Keys(idx.unchecked))
	plan.RequireAll(unavailableInputs(base, next))
	return plan, changes
}

// RequireAll expands the plan to the full target inventory for uncertain input
// changes. Removed tests retain their separate review decision.
func (p *Plan) RequireAll(reasons []Reason) {
	if len(reasons) == 0 {
		return
	}
	p.FullReasons = sortReasons(append(p.FullReasons, reasons...))
	for index := range p.Decisions {
		d := &p.Decisions[index]
		if d.Action == "reuse-candidate" {
			d.Action = "run"
			d.Reasons = []Reason{{Code: "full-scope"}}
		}
	}
	p.Uncovered = append(p.Uncovered, p.targetWithoutTests...)
	slices.Sort(p.Uncovered)
	p.Uncovered = slices.Compact(p.Uncovered)
}

func unavailableInputs(base, next Snapshot) []Reason {
	var reasons []Reason
	if base.Graph == nil || next.Graph == nil {
		reasons = append(reasons, Reason{Code: "analysis-unavailable"})
	}
	if len(base.Cases) == 0 || len(next.Cases) == 0 {
		reasons = append(reasons, Reason{Code: "inventory-missing"})
	}
	if strings.TrimSpace(base.Revision) == "" {
		reasons = append(reasons, Reason{Code: "base-revision-missing"})
	}
	if strings.TrimSpace(next.Revision) == "" {
		reasons = append(reasons, Reason{Code: "target-revision-missing"})
	}
	return reasons
}

func (i *impact) decide(base Snapshot, targetRevision, id string, test Case, receipt Receipt, suiteIssue string) Decision {
	var reasons []Reason
	old, exists := base.Cases[id]
	var key string
	if exists && suiteIssue == "" && old.Inputs == test.Inputs {
		// The full suite check already recomputed this exact bound key.
		key = receipt.Key
	} else {
		if !exists {
			reasons = append(reasons, Reason{Code: "test-added"})
		} else {
			if why := EvidenceReason(base.Revision, id, old.Inputs, test.Inputs, receipt); why != "" {
				reasons = append(reasons, Reason{Code: why})
			}
			if suiteIssue != "" {
				reasons = append(reasons, Reason{Code: suiteIssue})
			}
		}
		if current, err := test.Inputs.Key(id); err == nil {
			key = current
		}
	}
	if strings.TrimSpace(targetRevision) == "" {
		reasons = append(reasons, Reason{Code: "target-revision-missing"})
	}
	if i.baseline == nil || i.target == nil {
		reasons = append(reasons, Reason{Code: "analysis-unavailable"})
	} else {
		reasons = append(reasons, i.entryReasons(old.Entries, test.Entries, exists)...)
		reasons = append(reasons, i.tests[id]...)
	}
	if len(reasons) == 0 {
		return Decision{ID: id, InputKey: key, Action: "reuse-candidate", Reasons: []Reason{{Code: "inputs-match"}}}
	}
	return Decision{ID: id, InputKey: key, Action: "run", Reasons: sortReasons(reasons)}
}

func sortReasons(reasons []Reason) []Reason {
	slices.SortFunc(reasons, func(a, b Reason) int {
		return cmp.Or(cmp.Compare(a.Code, b.Code), cmp.Compare(a.Subject, b.Subject), cmp.Compare(a.Entry, b.Entry))
	})
	return slices.Compact(reasons)
}

func (i *impact) entryReasons(old, current []string, existed bool) []Reason {
	var reasons []Reason
	if len(current) == 0 || existed && len(old) == 0 {
		reasons = append(reasons, Reason{Code: "entry-missing"})
	}
	a, b := sortedCaseEntries(old), sortedCaseEntries(current)
	if existed && !slices.Equal(a, b) {
		reasons = append(reasons, Reason{Code: "entries-changed"})
	}
	for _, side := range []struct {
		entries []string
		known   map[string]bool
	}{{a, i.baseline}, {b, i.target}} {
		for n, entry := range side.entries {
			if !side.known[entry] {
				reasons = append(reasons, Reason{Code: "entry-unknown", Entry: entry})
			}
			if n > 0 && side.entries[n-1] == entry {
				reasons = append(reasons, Reason{Code: "entry-duplicate", Entry: entry})
			}
			reasons = append(reasons, i.entries[entry]...)
		}
	}
	return reasons
}

func index(before, after Snapshot) (impact, []behavior.Change) {
	old, next := before.Graph, after.Graph
	idx := impact{entries: map[string][]Reason{}, tests: map[string][]Reason{}}
	if old != nil {
		idx.baseline = idx.inventory(old)
	}
	if next != nil {
		idx.target = idx.inventory(next)
	}
	if old == nil || next == nil {
		return idx, nil
	}
	idx.changedEntries(idx.baseline, idx.target, "entry-removed")
	idx.changedEntries(idx.target, idx.baseline, "entry-added")
	idx.indexLinks(before, after)
	idx.indexLinks(after, before)
	changes := old.Diff(next)
	for _, change := range changes {
		for _, entry := range change.Entries {
			idx.entries[entry] = append(idx.entries[entry], Reason{"behavior-changed", change.ID, entry})
		}
		for _, contract := range change.Contracts {
			idx.bindTests(old, contract, change.ID)
			idx.bindTests(next, contract, change.ID)
		}
	}
	return idx, changes
}

func (i *impact) inventory(graph *behavior.Graph) map[string]bool {
	ids := graph.EntryIDs()
	entries := make(map[string]bool, len(ids))
	for _, id := range ids {
		entries[id] = true
	}
	i.requireEntries(graph.UnresolvedEntries(), "opaque-entry")
	clock, random, async := graph.RuntimeEntries()
	i.requireEntries(clock, "clock-entry")
	i.requireEntries(random, "random-entry")
	i.requireEntries(async, "async-entry")
	return entries
}

func (i *impact) requireEntries(entries []string, code string) {
	for _, entry := range entries {
		i.entries[entry] = append(i.entries[entry], Reason{Code: code, Entry: entry})
	}
}

func (i *impact) changedEntries(from, to map[string]bool, code string) {
	for entry := range from {
		if !to[entry] {
			i.entries[entry] = append(i.entries[entry], Reason{Code: code, Entry: entry})
		}
	}
}

func findContract(g *behavior.Graph, id string) *behavior.Contract {
	bindings := g.Contracts()
	n, found := slices.BinarySearchFunc(bindings, id, func(c behavior.Contract, key string) int { return cmp.Compare(c.ID, key) })
	if !found {
		return nil
	}
	return &bindings[n]
}

func (i *impact) indexLinks(from, to Snapshot) {
	for _, c := range from.Graph.Contracts() {
		other := findContract(to.Graph, c.ID)
		changed := other == nil || c.Source != other.Source || !slices.Equal(c.Subjects, other.Subjects) || !slices.Equal(c.Tests, other.Tests)
		var reasons []Reason
		if changed {
			reasons = append(reasons, Reason{Code: "contract-link-changed", Subject: "contract:" + c.ID})
		}
		source, target := from.ContractSources[c.ID], to.ContractSources[c.ID]
		if issue := evidenceDigestIssue(source); issue != "" {
			reasons = append(reasons, Reason{Code: "contract-source-" + issue, Subject: "contract:" + c.ID})
		} else if source != target && evidenceDigestIssue(target) == "" {
			reasons = append(reasons, Reason{Code: "contract-source-changed", Subject: "contract:" + c.ID})
		}
		if len(reasons) != 0 && len(c.Tests) == 0 {
			i.uncheckedContract(c.ID)
		}
		for _, id := range c.Tests {
			i.tests[id] = append(i.tests[id], reasons...)
		}
	}
}

func (i *impact) bindTests(g *behavior.Graph, id, subject string) {
	if c := findContract(g, id); c != nil {
		if len(c.Tests) == 0 {
			i.uncheckedContract(id)
		}
		for _, test := range c.Tests {
			i.tests[test] = append(i.tests[test], Reason{Code: "contract-affected", Subject: subject})
		}
	}
}

func (i *impact) uncheckedContract(id string) {
	if i.unchecked == nil {
		i.unchecked = make(map[string]struct{})
	}
	i.unchecked[id] = struct{}{}
}
