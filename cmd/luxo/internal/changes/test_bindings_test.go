package changes

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/testplan"
)

func TestImpactChecksContractContentWithoutOpeningFiles(t *testing.T) {
	dir := compiledProject(t, behaviorSource)
	const links = `{"version":1,"contracts":[
		{"id":"cutoff","source":"policies.md#join","subjects":["fn:shop/qualifies"],"tests":["join"]},
		{"id":"second","source":"limits.md","subjects":["api:shop/enroll"],"tests":["join"]}
	]}`
	if err := os.WriteFile(filepath.Join(dir, contractsPath), []byte(links), 0600); err != nil {
		t.Fatal(err)
	}
	first := "sha256:" + strings.Repeat("1", 64)
	second := "sha256:" + strings.Repeat("2", 64)
	inventory := func(digest string) map[string]any {
		v := testInventory(t, dir)
		sources := map[string]string{"second": second}
		if digest != "" {
			sources["cutoff"] = digest
		}
		v["contractSources"] = sources
		return v
	}
	a := inventory(first)
	warm := makePlan(t, dir, dir, a, a)
	a["results"] = testResults(warm, "old-run", "")
	same := makePlan(t, dir, dir, a, inventory(first))
	if same.Plan.Decisions[0].Action != "reuse-candidate" {
		t.Fatal(same.Plan)
	}
	for _, sample := range []struct{ digest, code string }{
		{second, "contract-source-changed"},
		{"", "contract-source-missing"},
		{"bad-digest", "contract-source-invalid"},
	} {
		b := inventory(sample.digest)
		report := makePlan(t, dir, dir, a, b)
		join, other := report.Plan.Decisions[0], report.Plan.Decisions[1]
		want := testplan.Reason{Code: sample.code, Subject: "contract:cutoff"}
		if join.Action != "run" || !slices.Contains(join.Reasons, want) || join.InputKey == warm.Plan.Decisions[0].InputKey ||
			other.Action != "reuse-candidate" || other.InputKey != warm.Plan.Decisions[1].InputKey {
			t.Fatalf("%s: %v", sample.code, report.Plan)
		}
	}
	// Rewriting both sides must not let a passing result follow new text.
	a["contractSources"] = inventory(second)["contractSources"]
	r := makePlan(t, dir, dir, a, inventory(second))
	if !slices.Contains(r.Plan.Decisions[0].Reasons, testplan.Reason{Code: "receipt-key-mismatch"}) {
		t.Fatal(r.Plan)
	}
	a["contractSources"] = map[string]string{"unknown": first}
	req := selectionJSON(t, a, a)
	if _, err := PlanTests(t.Context(), Input{Directory: dir}, Input{Directory: dir}, bytes.NewReader(req)); err == nil || !strings.Contains(err.Error(), "unknown contract ID") {
		t.Fatalf("expected unknown contract ID to be rejected, got %v", err)
	}
}
