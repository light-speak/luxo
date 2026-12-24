package changes

import (
	"bytes"
	"strings"
	"testing"
)

func BenchmarkChangesCompareDirectories(b *testing.B) {
	base := changesProject(b, oldFixture())
	target := changesProject(b, requiredFixture())
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(report.Changes) != 2 {
			b.Fatalf("unexpected offline comparison: %+v / %v", report, err)
		}
		var out bytes.Buffer
		if err := Write(&out, report); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkChangesCompareGit(b *testing.B) {
	dir := changesProject(b, oldFixture())
	gitTest(b, dir, "init", "-q")
	commit := gitSnapshot(b, dir)
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{dir, commit}, Input{dir, ""})
		if err != nil || len(report.Changes) != 0 {
			b.Fatalf("unexpected local Git comparison: %+v / %v", report, err)
		}
	}
}

func BenchmarkChangesCompareRelatedSnapshots(b *testing.B) {
	base := compiledProject(b, relationFixture)
	target := compiledProject(b, strings.Replace(relationFixture, "memberships.team", "memberships.fallback", 1))
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(report.Changes) != 2 || report.Changes[0].ID != "relation-mapping" {
			b.Fatalf("unexpected relation comparison: %+v / %v", report, err)
		}
		var out bytes.Buffer
		if err := Write(&out, report); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkChangesCompareEncryptedSnapshots(b *testing.B) {
	base := compiledProject(b, storageFixture)
	target := compiledProject(b, strings.Replace(storageFixture, `"fixture-private-value"`, `"fixture-private-value" @encrypt`, 1))
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(report.Changes) != 1 || report.Changes[0].ID != "field-storage" {
			b.Fatalf("unexpected storage comparison: %+v / %v", report, err)
		}
		var out bytes.Buffer
		if err := Write(&out, report); err != nil {
			b.Fatal(err)
		}
	}
}
