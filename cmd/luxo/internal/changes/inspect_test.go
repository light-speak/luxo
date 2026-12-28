package changes

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBehaviorSnapshotArtifactsForDirectoryAndGit(t *testing.T) {
	dir := changesProject(t, oldFixture())
	const migration = "migrations/001.sql"
	const contract = `{"version":1}`
	const original = "CREATE TABLE shops (id BIGINT);"
	writeArtifact(t, dir, contractsPath, contract)
	writeArtifact(t, dir, migration, original)
	originalDir, err := readApplicationSnapshot(t.Context(), Input{Directory: dir}, collector{withSources: true, behavior: true})
	if err != nil {
		t.Fatal(err)
	}
	assertBehaviorInputs(t, originalDir, migration, contract, original)
	preview, err := readSnapshot(t.Context(), Input{Directory: dir}, true)
	if err != nil {
		t.Fatal(err)
	}
	if string(preview.contracts) != contract || preview.migrations != nil || preview.revision.Digest != originalDir.revision.Digest {
		t.Fatal("application preview should retain contracts and only hash migrations")
	}
	gitTest(t, dir, "init", "-q")
	gitRef := gitSnapshot(t, dir)
	writeArtifact(t, dir, contractsPath, "different contracts")
	writeArtifact(t, dir, migration, "different migration")
	gitState, err := readApplicationSnapshot(t.Context(), Input{Directory: dir, Revision: gitRef}, collector{withSources: true, behavior: true})
	if err != nil {
		t.Fatal(err)
	}
	assertBehaviorInputs(t, gitState, migration, contract, original)
	if gitState.revision.Digest != originalDir.revision.Digest {
		t.Fatal("behavior snapshot digest differs between unchanged Git and directory inputs")
	}
}

func TestInspectBehaviorIndexesDotPrefixedModuleSQLAsAReference(t *testing.T) {
	dir := t.TempDir()
	const selector = "field:items/Item.status"
	const refPath = "migrations/items/.002_alter.sql"
	const up = "-- ====== UP ======\n"
	writeArtifact(t, dir, "origin/items.luxo", "model Item @noTime { id: Int @id status: String }")
	writeArtifact(t, dir, "migrations/001_create.sql", up+"CREATE TABLE items (id bigint, status text);")
	writeArtifact(t, dir, refPath, up+"ALTER TABLE items ALTER COLUMN status TYPE varchar(120);")
	writeArtifact(t, dir, "migrations/.internal/001.sql", up+"DROP TABLE items;")
	gitTest(t, dir, "init", "-q")
	gitTest(t, dir, "add", "-f", "migrations")
	stored := gitSnapshot(t, dir)
	var original string
	for _, revision := range []string{"", stored} {
		report, err := InspectBehavior(t.Context(), Input{Directory: dir, Revision: revision}, selector)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(report.Storage, func(field StorageEvidence) bool { return field.Field == selector })
		if index < 0 {
			t.Fatalf("missing %q in %+v", selector, report.Storage)
		}
		field := report.Storage[index]
		if len(field.ModuleReferences) != 1 || field.ModuleReferences[0].File != refPath ||
			len(field.Migrations) != 1 || field.Migrations[0].File != "migrations/001_create.sql" || len(field.Unknown) != 0 {
			t.Fatalf("unexpected migration evidence for %q: %+v", revision, field)
		}
		if original != "" && report.Source.Digest != original {
			t.Fatal("worktree and commit disagree on visible SQL")
		}
		original = report.Source.Digest
	}
	editArtifact(t, dir, refPath, "varchar(120)", "text")
	changed, err := InspectBehavior(t.Context(), Input{Directory: dir}, selector)
	if err != nil || changed.Source.Digest == original {
		t.Fatalf("module SQL edit was missed: %v", err)
	}
}

func TestInspectBehaviorTracksDotPrefixedDefaultMigration(t *testing.T) {
	dir := t.TempDir()
	const selector = "field:items/Item.status"
	const migration = "migrations/.001_create.sql"
	const original = "-- ====== UP ======\nCREATE TABLE items (id bigint, status text);"
	writeArtifact(t, dir, "origin/items.luxo", "model Item @noTime { id: Int @id status: String }")
	writeArtifact(t, dir, migration, original)
	writeArtifact(t, dir, "migrations/002_change.sql", "-- ====== UP ======\nALTER TABLE items ALTER COLUMN status TYPE text;")

	gitTest(t, dir, "init", "-q")
	gitTest(t, dir, "add", "-f", migration)
	ref := gitSnapshot(t, dir)

	directory, err := InspectBehavior(t.Context(), Input{Directory: dir}, selector)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := InspectBehavior(t.Context(), Input{Directory: dir, Revision: ref}, selector)
	if err != nil {
		t.Fatal(err)
	}
	for _, report := range []BehaviorInspection{directory, stored} {
		index := slices.IndexFunc(report.Storage, func(evidence StorageEvidence) bool {
			return evidence.Field == selector
		})
		if index < 0 || len(report.Storage[index].Unknown) != 0 {
			t.Fatalf("unexpected storage evidence for %s: %+v", report.Source.Ref, report.Storage)
		}
		sites := report.Storage[index].Migrations
		if len(sites) != 2 || sites[0].File != migration || sites[0].Line != 2 || sites[0].Direction != "up" {
			t.Errorf("migration sites for %s = %+v, want dot-prefixed migration first", report.Source.Ref, sites)
		}
	}
	if stored.Source.Commit != ref || stored.Source.Digest != directory.Source.Digest {
		t.Errorf("directory and committed snapshot should identify the same inputs: %+v / %+v", directory.Source, stored.Source)
	}
	editArtifact(t, dir, migration, "status text", "status varchar(50)")
	changed, err := InspectBehavior(t.Context(), Input{Directory: dir}, selector)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Source.Digest == directory.Source.Digest {
		t.Error("changing an executable migration must change the snapshot digest")
	}
}

func assertBehaviorInputs(t *testing.T, value snapshot, migration, contract, expectedSQL string) {
	t.Helper()
	if string(value.contracts) != contract || value.migrations[migration] != expectedSQL ||
		value.lock != nil || value.schema != nil {
		t.Fatalf("missing behavior originals or analyzed generated artifacts: %+v", value.revision)
	}
}

func TestBehaviorSnapshotRejectsUnsafeOptionalInputs(t *testing.T) {
	dir := t.TempDir()
	writeArtifact(t, dir, "origin/items.luxo", "model Item { id: Int @id }")
	writeArtifact(t, dir, "unread.json", "only selected roots can be read")
	contract := filepath.Join(dir, contractsPath)
	if err := os.Symlink("unread.json", contract); err != nil {
		t.Skipf("host cannot create fixture symlink: %v", err)
	}
	gitTest(t, dir, "init", "-q")
	ref := gitSnapshot(t, dir)
	for _, revision := range []string{"", ref} {
		if _, err := InspectBehavior(t.Context(), Input{Directory: dir, Revision: revision}, ""); err == nil ||
			!strings.Contains(err.Error(), contractsPath) {
			t.Fatalf("symlinked contracts accepted for %q: %v", revision, err)
		}
	}
	if err := os.Remove(contract); err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, dir, contractsPath+"/file", "wrong manifest type")
	ref = gitSnapshot(t, dir)
	for _, revision := range []string{"", ref} {
		if _, err := InspectBehavior(t.Context(), Input{Directory: dir, Revision: revision}, ""); err == nil ||
			!strings.Contains(err.Error(), "must be a regular file") {
			t.Fatalf("contracts directory accepted for %q: %v", revision, err)
		}
	}
}

func TestBehaviorEncodingLimitIsAtomic(t *testing.T) {
	var buffer bytes.Buffer
	report := BehaviorInspection{Limitations: []string{strings.Repeat("a", MaxReportBytes+1)}}
	if err := WriteBehavior(&buffer, report); !errors.Is(err, ErrReportTooLarge) || buffer.Len() != 0 {
		t.Fatalf("oversized output = %d bytes, err = %v", buffer.Len(), err)
	}
	if err := WriteBehavior(shortWriter{}, BehaviorInspection{}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write lost: %v", err)
	}
	badText := BehaviorInspection{Limitations: []string{"\xff"}}
	if err := WriteBehavior(&buffer, badText); err == nil || errors.Is(err, ErrReportTooLarge) || buffer.Len() != 0 {
		t.Fatalf("invalid text yielded output or the wrong error: %d bytes, %v", buffer.Len(), err)
	}
	var length bytes.Buffer
	report = BehaviorInspection{Scope: "x"}
	if err := WriteBehavior(&length, report); err != nil {
		t.Fatal(err)
	}
	report.Scope = strings.Repeat("x", 1+MaxReportBytes-length.Len())
	if err := WriteBehavior(io.Discard, report); err != nil {
		t.Fatalf("maximum report including trailing newline: %v", err)
	}
	report.Scope += "x"
	if err := WriteBehavior(&buffer, report); !errors.Is(err, ErrReportTooLarge) || buffer.Len() != 0 {
		t.Fatalf("trailing newline crossed the limit: %d bytes, %v", buffer.Len(), err)
	}
}

func TestInspectBehaviorExplainsSelectedRevisionFailures(t *testing.T) {
	dir := t.TempDir()
	const file = "origin/old.luxo"
	writeArtifact(t, dir, file, `model Item @noTime { id: Int @id }
api firstItem(): Item? { return Item.where(id > 0).select().first() }`)
	gitTest(t, dir, "init", "-q")
	commit := gitSnapshot(t, dir)
	gitTest(t, dir, "update-ref", "refs/heads/old-version", commit)
	writeArtifact(t, dir, file, "api working(): Int { return 1 }")
	report, err := InspectBehavior(t.Context(), Input{Directory: dir, Revision: "old-version"}, "")
	if err == nil || report.Behavior != nil {
		t.Fatal("unsupported snapshot was interpreted as current source")
	}
	for _, want := range []string{"current compiler", "old-version", commit, "semantic", file + ":2:", "luxo check --json", "separate checkout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	if _, err := InspectBehavior(t.Context(), Input{Directory: dir}, "working"); err != nil {
		t.Fatal(err)
	}
}

func TestInspectBehaviorDoesNotQuoteUnverifiedSource(t *testing.T) {
	for _, sample := range []struct{ stage, source, config string }{
		{"origin", "", ""},
		{"luxo.cache.json", "api ready(): Boolean { return true }", "secret-do-not-emit"},
		{"lexer", "api value(): String { return \"secret-do-not-emit", ""},
		{"parser", "api secretDoNotEmit( {", ""},
		{"semantic", "api value(): Int { return \"secret-do-not-emit\" }", ""},
	} {
		t.Run(sample.stage, func(t *testing.T) {
			dir := t.TempDir()
			if sample.source != "" {
				writeArtifact(t, dir, "origin/item.luxo", sample.source)
			}
			if sample.config != "" {
				writeArtifact(t, dir, "luxo.cache.json", sample.config)
			}
			report, err := InspectBehavior(t.Context(), Input{Directory: dir}, "")
			if err == nil || !strings.Contains(err.Error(), "luxo check --json in the selected directory") {
				t.Fatalf("missing selected directory guidance: %v", err)
			}
			if !strings.Contains(err.Error(), sample.stage) || report.Behavior != nil ||
				strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), dir) {
				t.Fatalf("unsafe or incomplete diagnostic: %v", err)
			}
		})
	}
}

func TestInspectBehaviorRejectsInvalidSnapshots(t *testing.T) {
	nested := strings.Repeat("Phantom<", 126) + "Int" + strings.Repeat(">", 126)
	for _, sample := range []struct {
		caseName string
		source   string
		extra    string
		want     string
	}{
		{"invalid", "api broken(): Int { return false }", "", "source analysis failed"},
		{"lowering", `type Phantom<T> { marker: Int }
type Wrapper<T> { marker: Int }
type Holder<T> { value: Wrapper<T> }
fn read(value: Holder<` + nested + `>): Int { return 1 }`, "", "prepare source compilation"},
		{"wire", `model Product @noTime @crud(only: [list]) { id: Int @id }`, `api listProducts(): Int { return 1 }`, "duplicate wire method listProducts"},
	} {
		t.Run(sample.caseName, func(t *testing.T) {
			dir := t.TempDir()
			writeArtifact(t, dir, "origin/item.luxo", sample.source)
			if sample.extra != "" {
				writeArtifact(t, dir, "origin/extra.luxo", sample.extra)
			}
			report, err := InspectBehavior(t.Context(), Input{Directory: dir}, "")
			if err == nil || !strings.Contains(err.Error(), sample.want) || report.Format != 0 || report.Behavior != nil {
				t.Fatalf("expected %q, got %v and %+v", sample.want, err, report)
			}
		})
	}
}

func TestInspectBehaviorKeepsColumnEvidenceAndDiscardsCancelledResults(t *testing.T) {
	dir := t.TempDir()
	writeArtifact(t, dir, "origin/devices.luxo", `model Device @noTime { id: Int @id lastStatus: String }
api report(id: Int, status: String): Int { return Device.where(id: id).update(lastStatus: status) }`)
	const path = "migrations/001.sql"
	writeArtifact(t, dir, path, "-- ====== UP ======\nCREATE TABLE devices (id BIGINT, last_status TEXT);")
	probe := &lastCheckContext{Context: t.Context()}
	input := Input{Directory: dir}
	report, err := InspectBehavior(probe, input, "Device.lastStatus")
	if err != nil || len(report.Storage) != 2 || report.LockPresent || report.Behavior.TestsRun {
		t.Fatalf("read-only inspection: %+v, %v", report, err)
	}
	seen := map[string]bool{}
	for _, evidence := range report.Storage {
		if evidence.Table != "devices" || len(evidence.Migrations) != 1 || evidence.Migrations[0].File != path || evidence.Migrations[0].Line != 2 || evidence.Migrations[0].Direction != "up" {
			t.Fatalf("unexpected storage evidence: %+v", evidence)
		}
		seen[evidence.Column.Column] = true
	}
	if !seen["last_status"] || !seen["id"] {
		t.Fatal(seen)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	late := &lastCheckContext{Context: ctx, cancelAt: probe.checks, cancel: cancel}
	if report, err := InspectBehavior(late, input, "Device.lastStatus"); !errors.Is(err, context.Canceled) || report.Format != 0 || report.Behavior != nil || report.Storage != nil {
		t.Fatalf("late cancellation yielded a partial report: %+v / %v", report, err)
	}
}

func BenchmarkInspectBehavior(b *testing.B) {
	dir := b.TempDir()
	writeArtifact(b, dir, "origin/items.luxo", `model Item @crud @noTime {
  id: Int @id
  status: String
}
api updateStatus(id: Int, status: String): Int { return Item.where(id: id).update(status: status) }`)
	writeArtifact(b, dir, "migrations/001.sql", "-- ====== UP ======\nCREATE TABLE items (id BIGINT, status TEXT);")
	b.ReportAllocs()
	for b.Loop() {
		report, err := InspectBehavior(b.Context(), Input{Directory: dir}, "Item.status")
		if err != nil || len(report.Storage) != 2 {
			b.Fatalf("inspect fixture: %v, storage = %+v", err, report.Storage)
		}
		if err := WriteBehavior(io.Discard, report); err != nil {
			b.Fatal(err)
		}
	}
}
