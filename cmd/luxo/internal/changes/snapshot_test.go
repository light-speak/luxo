package changes

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSnapshotSkipsOnlySourcesOwnedByNestedProject(t *testing.T) {
	dir := compiledProject(t, "api list(): Int { return 1 }")
	writeArtifact(t, dir, "origin/origin/draft.luxo", "not an outer source")
	writeArtifact(t, dir, "origin/luxo.cache.json", "{}")
	snap, err := readSnapshot(t.Context(), Input{Directory: dir}, true)
	if err != nil || len(snap.sources) != 1 {
		t.Fatalf("unexpected outer inputs: %v, %v", snap.sources, err)
	}
	if _, ok := snap.files["origin/origin/draft.luxo"]; ok {
		t.Fatal("a nested source affected the outer digest")
	}
}

func TestSnapshotRejectsStaleSchemaWithoutModels(t *testing.T) {
	const source = `enum State { ACTIVE CLOSED }
type ResultRow { state: State name: String }
api getRow(id: Int): ResultRow @native`
	for _, tc := range []struct{ name, before, after string }{
		{"type field", "name: String", "name: String price: Int?"},
		{"enum", "ACTIVE CLOSED", "ACTIVE CLOSED PAUSED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := compiledProject(t, strings.Replace(source, tc.before, tc.after, 1))
			stale := compiledProject(t, source)
			raw, err := os.ReadFile(filepath.Join(current, lockPath))
			if err != nil {
				t.Fatal(err)
			}
			writeArtifact(t, stale, lockPath, string(raw))
			report, err := Compare(t.Context(), Input{Directory: stale}, Input{Directory: current})
			if err == nil || !strings.Contains(err.Error(), "baseline") || report.FormatVersion != 0 {
				t.Fatalf("inconsistent baseline produced a report: %+v / %v", report, err)
			}
		})
	}
}

func TestSnapshotRejectsWrongParameterKind(t *testing.T) {
	dir := changesProject(t, oldFixture())
	editArtifact(t, dir, schemaPath, `"type":"Int"`, `"type":"String"`)
	if _, err := readSnapshot(t.Context(), Input{Directory: dir}, false); err == nil || !strings.Contains(err.Error(), "API") {
		t.Fatalf("accepted a string parameter tagged with an Int type name: %v", err)
	}
}

func TestSnapshotReadRejectsFileChangesAndDisappearance(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for _, tc := range []struct {
		name     string
		contents string
		limit    int64
		cause    string
	}{
		{"bounded read after growth", "long", 1, "input limit"},
		{"in-place edit", "new", 8, "file changed while reading"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeArtifact(t, dir, lockPath, "a")
			before, err := root.Lstat(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			writeArtifact(t, dir, lockPath, tc.contents)
			old := before.ModTime().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(dir, lockPath), old, old); err != nil {
				t.Fatal(err)
			}
			got, err := readRootFile(root, lockPath, before, tc.limit)
			if len(got) != 0 || err == nil || !strings.Contains(err.Error(), tc.cause) {
				t.Fatalf("read accepted changed file or replaced diagnosis: %q / %v", got, err)
			}
		})
	}
	before, err := root.Lstat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, lockPath)); err != nil {
		t.Fatal(err)
	}
	if err := verifySnapshotRead(root, lockPath, before, before.Size()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost file disappearance after reading: %v", err)
	}
}

func TestSnapshotWalkPropagatesMetadataFailureAndCancellation(t *testing.T) {
	content := collector{}
	walk := content.walk(t.Context(), nil)
	if err := walk("origin", nil, fs.ErrPermission); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("lost walk error: %v", err)
	}
	if err := walk(lockPath, infoFailureEntry{}, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lost variation between enumeration and metadata: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := content.walk(ctx, nil)("origin", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled traversal did not stop: %v", err)
	}
}

type infoFailureEntry struct{ fs.DirEntry }

func (infoFailureEntry) IsDir() bool                { return false }
func (infoFailureEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }

func TestSnapshotDirectoryRootAndSelectedBounds(t *testing.T) {
	base := changesProject(t, oldFixture())
	if _, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: filepath.Join(base, "missing")}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing target project lost its read error: %v", err)
	}
	target := t.TempDir()
	writeArtifact(t, target, "origin", "not a directory")
	if _, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target}); err == nil || !strings.Contains(err.Error(), "origin must be a directory") {
		t.Fatalf("invalid origin root was treated as absent: %v", err)
	}
	var content collector
	content.files = make(map[string][sha256.Size]byte)
	for index := range maxSnapshotFiles {
		content.files[fmt.Sprintf("service/shop/file-%d.go", index)] = [sha256.Size]byte{}
	}
	if err := content.add("service/shop/extra.go", nil); !errors.Is(err, errInputLimit) {
		t.Fatalf("snapshot file count unbounded: %v", err)
	}
	if selectedPath("README.md") || selectedPath("service/shop/\nprivate.go") || selectedPath("../luxo.lock") {
		t.Fatal("accepted evidence outside the snapshot scope")
	}
}

func TestSnapshotRelativeInputWithDeletedWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Skipf("cannot delete scratch working directory: %v", err)
	}
	if _, err := filepath.Abs("."); err == nil {
		t.Skip("host still resolves the deleted working directory")
	}
	if _, err := readSnapshot(t.Context(), Input{Directory: "."}, false); err == nil {
		t.Fatal("snapshot accepted a relative directory without a working path")
	}
}

type lastCheckContext struct {
	context.Context
	checks, cancelAt int
	cancel           context.CancelFunc
}

func (c *lastCheckContext) Err() error {
	c.checks++
	if c.checks == c.cancelAt {
		c.cancel()
	}
	return c.Context.Err()
}

func TestCompareDiscardsResultAfterFinalCancellation(t *testing.T) {
	base, target := changesProject(t, oldFixture()), changesProject(t, requiredFixture())
	start, end := Input{Directory: base}, Input{Directory: target}
	probe := &lastCheckContext{Context: t.Context()}
	if _, err := Compare(probe, start, end); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	late := &lastCheckContext{Context: ctx, cancelAt: probe.checks, cancel: cancel}
	if report, err := Compare(late, start, end); !errors.Is(err, context.Canceled) || report.FormatVersion != 0 {
		t.Fatalf("late cancellation yielded a partial complete report: %+v / %v", report, err)
	}
}

func TestSnapshotReadReturnsPermissionFailures(t *testing.T) {
	dir := t.TempDir()
	writeArtifact(t, dir, lockPath, "{}")
	if err := os.Chmod(dir, 0400); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Lstat(filepath.Join(dir, lockPath)); !errors.Is(err, fs.ErrPermission) {
		t.Skip("host can search the unreadable directory")
	}
	if _, err := readSnapshot(t.Context(), Input{Directory: dir}, true); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("lost unreadable input error: %v", err)
	}
}

func TestSnapshotDigestMatchesVersionOne(t *testing.T) {
	paths := []string{"go.mod", "origin/a.luxo", "origin/b.luxo", "origin/目录:" + strings.Repeat("x", 360) + ".luxo"}
	files := make(map[string][sha256.Size]byte)
	want := sha256.New()
	fmt.Fprintln(want, "luxo-app-preview/v1")
	for _, path := range paths {
		files[path] = sha256.Sum256([]byte(path))
		fmt.Fprintf(want, "%d:%s:%x\n", len(path), path, files[path])
	}
	if got, expected := snapshotDigest(files), fmt.Sprintf("sha256:%x", want.Sum(nil)); got != expected {
		t.Fatalf("digest changed from %s to %s", expected, got)
	}
}

func TestSnapshotReusesOnlyAValidatedContractPair(t *testing.T) {
	input := Input{Directory: changesProject(t, oldFixture())}
	base, err := readSnapshot(t.Context(), input, true)
	if err != nil {
		t.Fatal(err)
	}
	const path = "origin/shop.luxo"
	writeArtifact(t, input.Directory, path, "api listOrders(limit: Int = 20): Int { return limit + 1 }")
	next, err := readSnapshotAgainst(t.Context(), input, collector{withSources: true}, &base)
	if err != nil {
		t.Fatal(err)
	}
	if next.lock != base.lock || next.schema != base.schema {
		t.Fatal("unchanged validated contract pair decoded twice")
	}
	if next.revision.Digest == base.revision.Digest || next.sources[path] == base.sources[path] {
		t.Fatal("source-only change was lost")
	}
	for _, changed := range []string{schemaPath, lockPath} {
		other := Input{Directory: changesProject(t, oldFixture())}
		writeArtifact(t, other.Directory, changed, "{}")
		if _, err := readSnapshotAgainst(t.Context(), other, collector{withSources: true}, &base); err == nil {
			t.Fatalf("ignored invalid %s", changed)
		}
	}
}

func TestCompareReusesOnlyMatchingArtifactBytes(t *testing.T) {
	base := changesProject(t, oldFixture())
	before, err := readSnapshot(t.Context(), Input{Directory: base}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		name, artifact, before, after, wantError string
		lockShared, schemaShared                 bool
	}{
		{name: "same artifacts", lockShared: true, schemaShared: true},
		{"lock formatting", lockPath, `{"version":3`, `{ "version":3`, "", false, true},
		{"schema formatting", schemaPath, `{"models":{}`, `{ "models":{}`, "", true, false},
		{"wrong lock", lockPath, `"listOrders":{"id":1`, `"listOrders":{"id":0`, "luxo.lock", false, false},
		{"wrong schema", schemaPath, `"type":"Int"`, `"type":"String"`, "does not match the lock", false, false},
		{"missing schema kind", schemaPath, `"type":"Int",`, "", "does not match the lock", false, false},
		{"schema absent", schemaPath, "", "", "missing luxo.schema.json", false, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			target := changesProject(t, oldFixture())
			const source = "api listOrders("
			writeArtifact(t, target, "origin/shop.luxo", source)
			switch {
			case sample.artifact == "":
			case sample.before != "":
				editArtifact(t, target, sample.artifact, sample.before, sample.after)
			default:
				if err := os.Remove(filepath.Join(target, sample.artifact)); err != nil {
					t.Fatal(err)
				}
			}
			input := Input{Directory: target}
			after, err := readSnapshotAgainst(t.Context(), input, collector{withSources: true}, &before)
			if sample.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), sample.wantError) {
					t.Fatalf("invalid target returned %v, want %s", err, sample.wantError)
				}
				return
			}
			if err != nil || (after.lock == before.lock) != sample.lockShared || (after.schema == before.schema) != sample.schemaShared {
				t.Fatalf("wrong artifacts shared: %t/%t, %v", after.lock == before.lock, after.schema == before.schema, err)
			}
			if after.revision.Digest == before.revision.Digest || after.sources["origin/shop.luxo"] != source {
				t.Fatal("reused the baseline source or revision")
			}
			report, err := Compare(t.Context(), Input{Directory: base}, input)
			if err != nil || !slices.ContainsFunc(report.Unknowns, func(u Unknown) bool { return u.ID == "behavior-unverified" }) {
				t.Fatalf("invalid source lost behavior uncertainty: %+v / %v", report, err)
			}
		})
	}
}
