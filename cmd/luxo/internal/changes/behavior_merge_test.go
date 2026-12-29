package changes

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

const behaviorMergeSource = `model Product @noTime @crud {
  id: Int @id
  price: Int @hidden @sortable
}
api priceWithFee(amount: Int): Int { return amount + 1 }
`

func TestCompareBehaviorWithSharedPublicContract(t *testing.T) {
	base := compiledProject(t, behaviorMergeSource)
	target := compiledProject(t, strings.Replace(behaviorMergeSource, "amount + 1", "amount + 2", 1))
	for _, path := range []string{lockPath, schemaPath} {
		old, err := os.ReadFile(filepath.Join(base, path))
		if err != nil {
			t.Fatal(err)
		}
		next, err := os.ReadFile(filepath.Join(target, path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(old, next) {
			t.Fatalf("body-only edit unexpectedly changed %s", path)
		}
	}
	verify := func(t *testing.T) {
		report := compareFixtures(t, base, target)
		change := reportChange(t, report, "behavior")
		if !slices.ContainsFunc(change.Details, func(detail Detail) bool {
			return detail.Subject == "api:shop/priceWithFee" && detail.Before != detail.After &&
				slices.Contains(detail.Affected, "api:shop/priceWithFee")
		}) {
			t.Fatalf("body-only change was not attributed to the entry: %+v", change.Details)
		}
		if slices.ContainsFunc(report.Changes, func(change Change) bool { return change.ID == "wire-contract" }) {
			t.Fatalf("reported a wire change for identical declarations: %+v", report.Changes)
		}
	}
	t.Run("matching artifacts", verify)
	t.Run("reformatted lock", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(target, lockPath))
		if err != nil {
			t.Fatal(err)
		}
		writeArtifact(t, target, lockPath, "\n"+string(raw))
		verify(t)
	})
}

func TestCompareBehaviorKeepsStrictPublicSorters(t *testing.T) {
	base := compiledProject(t, behaviorMergeSource)
	t.Run("old public Schema against new source and lock", func(t *testing.T) {
		targetSource := strings.NewReplacer(
			" @sortable", "", "amount + 1", "amount + 2",
		).Replace(behaviorMergeSource)
		target := compiledProject(t, targetSource)
		oldSchema, err := os.ReadFile(filepath.Join(base, schemaPath))
		if err != nil {
			t.Fatal(err)
		}
		writeArtifact(t, target, schemaPath, string(oldSchema))
		for _, comparison := range [][3]string{{base, target, "target"}, {target, base, "baseline"}} {
			assertRejectedBehaviorSnapshot(t, comparison[0], comparison[1], comparison[2])
		}
	})
	t.Run("same nonexistent sorter in both artifacts", func(t *testing.T) {
		lf := lockfile.New()
		source := strings.Replace(behaviorMergeSource, "amount + 1", "amount + 2", 1)
		target := compiledProjectWithLock(t, source, lf)
		editPublicModelSchema(t, target, func(doc *schema.Schema) {
			doc.APIs["listProducts"].Query.Sorters = []string{"prcie"}
		})
		lf.APIs["listProducts"].Sorters = []string{"prcie"}
		badLock, err := lf.Encode()
		if err != nil {
			t.Fatal(err)
		}
		writeArtifact(t, target, lockPath, string(badLock))
		assertRejectedBehaviorSnapshot(t, base, target, "target")
		assertRejectedBehaviorSnapshot(t, target, target, "baseline")
	})
}

func TestCompareBehaviorVerifiesAddedContractSource(t *testing.T) {
	const source = "api existing(): Int { return 1 }"
	const withExtra = source + "\napi extra(): Int { return 2 }"
	lf := lockfile.New()
	base := compiledProjectWithLock(t, source, lf)
	target := compiledProjectWithLock(t, withExtra, lf)

	t.Run("matching source and artifacts", func(t *testing.T) {
		report := compareFixtures(t, base, target)
		reportChange(t, report, "wire-contract")
		change := reportChange(t, report, "behavior")
		if !slices.ContainsFunc(change.Details, func(detail Detail) bool {
			return detail.Subject == "api:shop/extra" && slices.Contains(detail.Affected, "api:shop/extra")
		}) || slices.ContainsFunc(report.Unknowns, func(item Unknown) bool {
			return item.ID == "behavior-unverified" || item.ID == "source-unverified"
		}) {
			t.Fatalf("valid added API was not verified: %+v", report)
		}
	})

	writeArtifact(t, target, "origin/shop.luxo", source)
	for _, sample := range []struct {
		name, before, after, unmatched, matching string
	}{
		{"stale target", base, target, "候选", "基线"},
		{"stale baseline", target, base, "基线", "候选"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			report := compareFixtures(t, sample.before, sample.after)
			reportChange(t, report, "wire-contract")
			if slices.ContainsFunc(report.Changes, func(change Change) bool {
				return change.ID == "behavior"
			}) {
				t.Fatalf("unverified artifacts produced behavior: %+v", report.Changes)
			}
			if !slices.ContainsFunc(report.Unknowns, func(item Unknown) bool {
				return item.ID == "behavior-unverified" &&
					strings.Contains(item.Summary, sample.unmatched+"源码未能") &&
					!strings.Contains(item.Summary, sample.matching+"源码未能")
			}) {
				t.Fatalf("expected only the %s source mismatch: %+v", sample.name, report.Unknowns)
			}
		})
	}
}

func TestCompareBehaviorSkipsUnchangedContractSource(t *testing.T) {
	const source = "api existing(): Int { return 1 }"
	base, target := compiledProject(t, source), compiledProject(t, source)
	// A source diagnostic would reveal verification on either fast path.
	for _, dir := range []string{base, target} {
		writeArtifact(t, dir, "origin/shop.luxo", "api existing(")
	}
	verify := func(t *testing.T) {
		report := compareFixtures(t, base, target)
		if len(report.Changes) != 0 || slices.ContainsFunc(report.Unknowns, func(item Unknown) bool {
			return item.ID == "behavior-unverified" || item.ID == "source-unverified"
		}) {
			t.Fatalf("unchanged contract compared source: %+v", report)
		}
	}
	t.Run("identical artifacts", verify)
	for _, name := range []string{lockPath, schemaPath} {
		data, err := os.ReadFile(filepath.Join(target, name))
		if err != nil {
			t.Fatal(err)
		}
		writeArtifact(t, target, name, "\n"+string(data))
	}
	t.Run("reformatted artifacts", verify)
}

func assertRejectedBehaviorSnapshot(t *testing.T, base, target, side string) {
	t.Helper()
	report, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target})
	if err == nil || !strings.Contains(err.Error(), "read "+side) ||
		!strings.Contains(err.Error(), "public API schema") || report.FormatVersion != 0 {
		t.Fatalf("invalid %s produced a report: %+v / %v", side, report, err)
	}
}
