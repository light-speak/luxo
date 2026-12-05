package codegen

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestAwaitPlannerStorageRetainsIndependentScopes(t *testing.T) {
	for _, count := range []int{2, 3, 8, 9, 24} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			cuts := make([]awaitPhaseCut, count)
			effects := make([]awaitTaskEffects, count)
			shared := awaitRegion{name: "shared"}
			independent := awaitRegion{name: "unrelated"}
			cuts[0].kind = awaitResumableBoundary
			effects[0].accesses = []awaitAccess{{region: shared, write: true}}
			effects[1].accesses = []awaitAccess{{region: shared}}
			for index := 2; index < count; index++ {
				effects[index].accesses = []awaitAccess{{region: independent, write: true}}
			}

			stale := make([]int, 8)
			for index := range stale {
				stale[index] = 99
			}
			locks := awaitMemoryLocks(cuts, effects, stale)
			expected := make([]int, count)
			expected[0], expected[1] = 1, 1
			if !slices.Equal(locks, expected) {
				t.Fatalf("locks = %v, want %v", locks, expected)
			}
			if count < 3 {
				return
			}

			cuts[0].kind, cuts[2].kind = awaitWholeTask, awaitResumableBoundary
			if count == 3 {
				expected = nil
			} else {
				clear(expected)
				for index := 2; index < count; index++ {
					expected[index] = 3
				}
			}
			if locks = awaitMemoryLocks(cuts, effects, locks); !slices.Equal(locks, expected) {
				t.Fatalf("recomputed locks = %v, want %v", locks, expected)
			}
		})
	}
}

func TestGeneratedAwaitEffectSummariesRemainScoped(t *testing.T) {
	const schema = `model Entry @noTime { id: Int @id value: Int }
fn forward(row: Entry): Int { return calculate(row) }
fn paired(row: Entry): Int {
 val (before, after) = await { Entry.where(id: row.value).count() forward(row) }
 return before * 100 + after
}
fn again(row: Entry): Int {
 val (before, after) = await { Entry.where(id: row.value).count() forward(row) }
 return before * 100 + after
}
`
	ids := StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}}
	generator := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
	for _, sample := range []struct {
		calculate  string
		needsPhase bool
	}{
		{"fn calculate(row: Entry): Int { return row.value }", false},
		{"fn calculate(row: Entry): Int { row.value += 1 return row.value }", true},
		{"fn calculate(row: Entry): Int { return row.value }", false},
	} {
		input := analyzePermissionFixture(t, schema+sample.calculate)
		if len(input.Errors) != 0 {
			t.Fatal(input.Errors)
		}
		generated, err := generator.Generate(input, "generated", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Count(string(generated.Files["handler.gen.go"]), "g.GoPhase(")
		want := 0
		if sample.needsPhase {
			want = 2
		}
		if got != want {
			t.Fatalf("phase count = %d, want %d with %q", got, want, sample.calculate)
		}
	}
}
