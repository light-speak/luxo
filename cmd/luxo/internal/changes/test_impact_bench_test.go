package changes

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
)

// Include both project snapshots, source checks, graph comparison, the
// runner's evidence and report encoding. Do not include service startup.
func BenchmarkChangesTestPlan(b *testing.B) {
	base := compiledProject(b, behaviorSource)
	next := compiledProject(b, strings.Replace(behaviorSource, ">=", ">", 1))
	for _, count := range []int{1, 128} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			left, right := testInventory(b, base), testInventory(b, next)
			for _, v := range []map[string]any{left, right} {
				tests := v["cases"].(map[string]any)
				for i := 1; i < count; i++ {
					n := strconv.Itoa(i)
					tests["primary"+n], tests["independent"+n] = tests["join"], tests["other"]
				}
			}
			left["results"] = testResults(makePlan(b, base, base, left, left), "old-run", "")
			request := selectionJSON(b, left, right)
			before, after := Input{Directory: base}, Input{Directory: next}
			b.ReportAllocs()
			for b.Loop() {
				report, err := PlanTests(b.Context(), before, after, bytes.NewReader(request))
				if err != nil || len(report.Plan.Decisions) != 2*count {
					b.Fatalf("plan has %d cases: %v", len(report.Plan.Decisions), err)
				}
				var out bytes.Buffer
				if err := WriteTestReport(&out, report); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
