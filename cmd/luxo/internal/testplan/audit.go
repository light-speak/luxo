package testplan

import (
	"slices"
	"strings"
)

// Suite records the runner's final outcome across all shards, including
// setup, compilation and teardown outside individual tests.
type Suite struct {
	RunID  string `json:"runId"`
	Status string `json:"status"`
}

func baselineSuiteIssue(base Snapshot, receipts map[string]Receipt, runs map[string]struct{}, suite *Suite) string {
	if suite == nil {
		return "missing"
	}
	if len(runs) > 1 {
		return "mixed-runs"
	}
	var runID string
	for id := range runs {
		runID = id
	}
	valid := strings.TrimSpace(base.Revision) != "" && len(base.Cases) != 0 && len(base.Cases) == len(receipts)
	failed := false
	for id, receipt := range receipts {
		failed = failed || !receipt.Passed
		test, exists := base.Cases[id]
		if !valid || !exists || receipt.Revision != base.Revision || receipt.TestID != id || receipt.RunID != suite.RunID {
			valid = false
			continue
		}
		key, err := test.Inputs.Key(id)
		valid = err == nil && receipt.Key == key
	}
	if issue := suite.issue(runID, failed); issue != "" {
		return issue
	}
	if failed {
		return "failed"
	}
	if !valid {
		return "invalid-receipts"
	}
	return ""
}

// Comparison keeps an inconclusive trial separate from a demonstrated miss.
// A green control run cannot prove that every recommended rerun was necessary.
type Comparison struct {
	Complete   bool     `json:"complete"`
	Passed     bool     `json:"passed"`
	BlockReuse bool     `json:"blockReuse"`
	MixedRuns  bool     `json:"mixedRuns,omitzero"`
	SuiteIssue string   `json:"suiteIssue,omitempty"`
	WouldRun   int      `json:"wouldRun"`
	WouldReuse int      `json:"wouldReuse"`
	Failed     []string `json:"failed,omitempty"`
	Missed     []string `json:"missed,omitempty"`
	Review     []string `json:"review,omitempty"`
	Invalid    []string `json:"invalid,omitempty"`
}

// CompareFull requires fresh results from one run for the entire target,
// including every proposed reuse. It never updates the baseline or enables skipping.
func CompareFull(plan Plan, target Snapshot, full map[string]Receipt, suite *Suite) Comparison {
	target = target.bound()
	var result Comparison
	if !plan.Shadow || target.Revision != plan.Target || strings.TrimSpace(plan.Target) == "" || len(target.Cases) == 0 {
		result.Invalid = append(result.Invalid, "plan")
	}
	seen := make(map[string]bool, len(plan.Decisions))
	var runID string
	unbound := false
	for _, d := range plan.Decisions {
		if seen[d.ID] {
			result.Invalid = append(result.Invalid, d.ID)
			continue
		}
		seen[d.ID] = true
		test, live := target.Cases[d.ID]
		if !live {
			if d.Action == "review" {
				result.Review = append(result.Review, d.ID)
			} else {
				result.Invalid = append(result.Invalid, d.ID)
			}
			continue
		}
		switch d.Action {
		case "run":
			result.WouldRun++
		case "reuse-candidate":
			result.WouldReuse++
		default:
			result.Invalid = append(result.Invalid, d.ID)
			continue
		}
		unbound = unbound || slices.ContainsFunc(d.Reasons, unboundEntry)
		outcome := full[d.ID]
		_, previousRun := plan.baselineRuns[strings.TrimSpace(outcome.RunID)]
		if previousRun || !result.compareOne(d, target.Revision, test, outcome) {
			result.Invalid = append(result.Invalid, d.ID)
			continue
		}
		if runID == "" {
			runID = outcome.RunID
		}
		result.MixedRuns = result.MixedRuns || outcome.RunID != runID
	}
	for id := range target.Cases {
		if !seen[id] {
			result.Invalid = append(result.Invalid, id)
		}
	}
	for id := range full {
		if _, known := target.Cases[id]; !known {
			result.Invalid = append(result.Invalid, id)
		}
	}
	slices.Sort(result.Invalid)
	result.Invalid = slices.Compact(result.Invalid)
	result.SuiteIssue = suite.issue(runID, len(result.Failed) != 0)
	result.Complete = len(result.Invalid) == 0 && !result.MixedRuns && result.SuiteIssue == ""
	result.Passed = result.Complete && len(result.Failed) == 0
	result.BlockReuse = !result.Complete || unbound || len(result.Missed)+len(result.Review)+
		len(plan.Uncovered)+len(plan.Unmapped)+len(plan.Unchecked)+len(plan.FullReasons) > 0
	return result
}

func (s *Suite) issue(runID string, failed bool) string {
	if s == nil {
		return "missing"
	}
	if strings.TrimSpace(s.RunID) == "" {
		return "invalid"
	}
	if runID != "" && s.RunID != runID {
		return "run-mismatch"
	}
	switch s.Status {
	case "passed", "failed":
		if (s.Status == "failed") != failed {
			return "inconsistent"
		}
		return ""
	case "incomplete":
		return "incomplete"
	default:
		return "invalid"
	}
}

func unboundEntry(reason Reason) bool {
	return reason.Code == "entry-missing" || reason.Code == "entry-unknown"
}

func (c *Comparison) compareOne(d Decision, revision string, test Case, actual Receipt) bool {
	if actual.Revision != revision || actual.TestID != d.ID || strings.TrimSpace(actual.RunID) == "" || actual.RunID == d.BaselineRun {
		return false
	}
	key, err := test.Inputs.Key(d.ID)
	if err != nil || key != actual.Key || d.InputKey != key {
		return false
	}
	if !actual.Passed {
		c.Failed = append(c.Failed, d.ID)
		if d.Action == "reuse-candidate" {
			c.Missed = append(c.Missed, d.ID)
		}
	}
	return true
}
