package changes

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const storageFixture = `model Record @noTime {
  id: Int @id
  note: String? = "fixture-private-value"
}
api lookup(id: Int): Record? { return Record.find(id) }
`

func TestCompareFieldEncryptionIsOnlyAStorageChange(t *testing.T) {
	plain := compiledProject(t, storageFixture)
	protected := compiledProject(t, strings.Replace(storageFixture, `"fixture-private-value"`, `"fixture-private-value" @encrypt`, 1))
	oldLock, err := os.ReadFile(filepath.Join(plain, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	nextLock, err := os.ReadFile(filepath.Join(protected, lockPath))
	if err != nil || !bytes.Equal(oldLock, nextLock) {
		t.Fatalf("storage flag altered the wire hash or IDs: %v", err)
	}
	for _, tc := range []struct{ base, target, old, next string }{
		{plain, protected, "未声明 @encrypt", "声明 @encrypt"},
		{protected, plain, "声明 @encrypt", "未声明 @encrypt"},
	} {
		report := compareFixtures(t, tc.base, tc.target)
		change := reportChange(t, report, "field-storage")
		if len(report.Changes) != 1 || len(change.Details) != 1 || len(change.Evidence) != 2 || !strings.Contains(change.Action, "离线转换") {
			t.Fatalf("duplicated or incomplete storage change: %+v", report)
		}
		detail := change.Details[0]
		if detail.Subject != "Record.note" || detail.Before != tc.old || detail.After != tc.next || detail.Path != "origin/shop.luxo" || detail.Line != 3 || detail.Range == nil {
			t.Fatalf("missing matched declaration and range: %+v", detail)
		}
		for i, side := range []string{"baseline", "target"} {
			source := report.Evidence[change.Evidence[i]]
			if source.Side != side || source.Line != 3 || source.Kind != "source_location" {
				t.Fatalf("missing %s declaration evidence: %+v", side, source)
			}
		}
		var output bytes.Buffer
		if err := Write(&output, report); err != nil || strings.Contains(output.String(), "fixture-private-value") {
			t.Fatalf("report must omit defaults and source text: %v %s", err, &output)
		}
	}
}

func TestCompareStorageLeavesOtherEditsAndUncertainEvidence(t *testing.T) {
	base := compiledProject(t, storageFixture)
	secure := strings.Replace(storageFixture, `"fixture-private-value"`, `"different-private-value" @encrypt`, 1)
	target := compiledProject(t, secure)
	report := compareFixtures(t, base, target)
	reportChange(t, report, "field-storage")
	reportChange(t, report, "implementation")
	writeArtifact(t, target, "origin/shop.luxo", strings.Replace(secure, "String?", "Int?", 1))
	report = compareFixtures(t, base, target)
	if slices.ContainsFunc(report.Changes, func(change Change) bool { return change.ID == "field-storage" }) ||
		!slices.ContainsFunc(report.Unknowns, func(item Unknown) bool { return item.ID == "storage-source-unverified" }) {
		t.Fatalf("unverified source yielded a storage claim: %+v", report)
	}
	report = compareFixtures(t, target, base)
	for _, unknown := range report.Unknowns {
		if unknown.ID == "storage-source-unverified" && slices.Equal(unknown.Evidence, []string{"baseline:" + lockPath}) {
			return
		}
	}
	t.Fatalf("missing baseline evidence for uncertain storage: %+v", report)
}

func TestCompareStorageDoesNotGuessFromLiteralsOrNewFields(t *testing.T) {
	base := compiledProject(t, storageFixture)
	for _, modified := range []string{
		strings.Replace(storageFixture, "fixture-private-value", "fixture @encrypt in a literal", 1),
		strings.Replace(storageFixture, "  id: Int @id", "  id: Int @id\n  extra: String? @hidden @encrypt", 1),
	} {
		report := compareFixtures(t, base, compiledProject(t, modified))
		if slices.ContainsFunc(report.Changes, func(change Change) bool { return change.ID == "field-storage" }) {
			t.Fatalf("invented a change to existing storage: %+v", report)
		}
	}
}

func TestCompareStorageUnderInheritanceHasDistinctColumns(t *testing.T) {
	const extra = "\nmodel Archive : Record @noTime {}\n"
	base := compiledProject(t, storageFixture+extra)
	target := compiledProject(t, strings.Replace(storageFixture, `"fixture-private-value"`, `"fixture-private-value" @encrypt`, 1)+extra)
	report := compareFixtures(t, base, target)
	change := reportChange(t, report, "field-storage")
	if len(report.Changes) != 1 || len(change.Details) != 2 || change.Details[0].Subject != "Archive.note" ||
		change.Details[1].Subject != "Record.note" || len(change.Evidence) != 2 {
		t.Fatalf("expected two effective columns and shared declaration evidence: %+v", report)
	}
}

func TestOmitEncryptionOnlyRemovesProvenDirectiveBytes(t *testing.T) {
	for _, tc := range []struct{ source, plain string }{
		{"note: String @encrypt()\r\n", "note: String\r\n"},
		{"note: String\r\n\t@ encrypt \r\n  @hidden\r\n", "note: String\r\n  @hidden\r\n"},
		{"note: String @encrypt // note\n", "note: String // note\n"},
	} {
		if got := omitEncryption(tc.source, map[int]struct{}{strings.Index(tc.source, "@"): {}}); got != tc.plain {
			t.Fatalf("surrounding bytes changed: got %q, want %q", got, tc.plain)
		}
	}
	const input = "v: String @encrypt @mask"
	for _, offset := range []int{-1, 1, strings.Index(input, "@mask"), len(input)} {
		if got := omitEncryption(input, map[int]struct{}{offset: {}}); got != input {
			t.Fatalf("unverified offset %d removed bytes: %q", offset, got)
		}
	}
}
