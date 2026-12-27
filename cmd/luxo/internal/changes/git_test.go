package changes

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGitPipeSetupFailureDoesNotStartTheCommand(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "git", "--version")
	cmd.Stdout = io.Discard
	err := streamGitOutput(t.Context(), cmd, func(io.Reader) error {
		t.Fatal("unexpected output callback")
		return nil
	})
	if err == nil || cmd.Process != nil {
		t.Fatalf("invalid output setup started a process or lost the error: %v", err)
	}
}

func TestGitNestedProjectUsesObjectsAndIgnoresAmbientGitDir(t *testing.T) {
	repo := t.TempDir()
	outer := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(outer, ".git"))
	t.Setenv("GIT_WORK_TREE", outer)
	dir := filepath.Join(repo, "apps", "orders")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	fixture := changesProject(t, oldFixture())
	if err := os.CopyFS(dir, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "init", "-q")
	if _, err := os.Stat(filepath.Join(repo, ".git", "HEAD")); err != nil {
		t.Fatalf("fixture must initialize its own repository: %v", err)
	}
	first := gitSnapshot(t, repo)
	writeArtifact(t, repo, "origin/root.luxo", "unrelated parent")
	editArtifact(t, dir, "origin/shop.luxo", "return limit", "return limit + 1")
	second := gitSnapshot(t, repo)
	editArtifact(t, dir, "origin/shop.luxo", "return limit + 1", "return limit + 2")
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	report, err := Compare(t.Context(), Input{dir, first}, Input{dir, second})
	if err != nil {
		t.Fatal(err)
	}
	src := report.Sources["application"]
	impl := reportChange(t, report, "implementation")
	if src.Baseline.Commit != first || src.Target.Commit != second ||
		len(impl.Details) != 1 || impl.Details[0].Subject != "origin/shop.luxo" {
		t.Fatalf("Git path escaped the project root or read the worktree: %+v", report)
	}
	if _, err := Compare(t.Context(), Input{dir, "--help"}, Input{dir, ""}); err == nil ||
		!strings.Contains(err.Error(), "local Git revision") {
		t.Fatalf("option-like revision was not treated as a revision: %v", err)
	}
}

func TestGitSHA256KeepsStudioCommitFormat(t *testing.T) {
	dir := changesProject(t, oldFixture())
	cmd := LocalGitCommand(t.Context(), dir, "init", "--object-format=sha256", "-q")
	if err := cmd.Run(); err != nil {
		t.Skip("installed Git cannot create a SHA-256 test repository")
	}
	commit := gitSnapshot(t, dir)
	report, err := Compare(t.Context(), Input{dir, commit}, Input{dir, ""})
	if err != nil {
		t.Fatal(err)
	}
	source := report.Sources["application"]
	if source.Baseline.Commit != "" || source.Baseline.GitObject != commit ||
		source.Baseline.Digest != source.Target.Digest || len(report.Changes) != 0 {
		t.Fatalf("invalid SHA-256 repository identity: %+v", source)
	}
}

func TestParseGitEntryRejectsEscapesAndNonFiles(t *testing.T) {
	const object = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name, line  string
		take, fails bool
	}{
		{"bad format", "no marker", false, true},
		{"outside prefix", "100644 blob " + object + "\tother/luxo.lock", false, true},
		{"parent segment", "100644 blob " + object + "\tapp/../luxo.lock", false, false},
		{"private path", "100644 blob " + object + "\tapp/.env", false, false},
		{"symlink", "120000 blob " + object + "\tapp/luxo.lock", false, true},
		{"root symlink", "120000 blob " + object + "\tapp/origin", false, true},
		{"invalid object", "100644 blob 0\tapp/luxo.lock", false, true},
		{"regular", "100644 blob " + object + "\tapp/luxo.lock", true, false},
		{"executable", "100755 blob " + object + "\tapp/origin/shop.luxo", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, take, err := parseGitEntry("app/", tc.line)
			if take != tc.take || (err != nil) != tc.fails || take && got.oid != object {
				t.Fatalf("unexpected entry %+v %v %v", got, take, err)
			}
		})
	}
}

func TestReadGitBlobBoundedProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		fail, limited     bool
	}{
		{"exact", "id blob 4\nbody\n", "body", false, false},
		{"empty", "id blob 0\n\n", "", false, false},
		{"missing", "id missing\n", "", true, false},
		{"wrong ID", "wrong blob 0\n\n", "", true, false},
		{"wrong type", "id tree 0\n\n", "", true, false},
		{"broken header", "id blob", "", true, false},
		{"invalid size", "id blob -1\n", "", true, false},
		{"over limit", "id blob 5\n", "", true, true},
		{"truncated body", "id blob 4\nbo", "", true, false},
		{"missing terminator", "id blob 4\nbody", "", true, false},
		{"invalid terminator", "id blob 4\nbodyZ", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := readGitBlob(bufio.NewReader(strings.NewReader(tc.input)), "id", 4)
			if (err != nil) != tc.fail || errors.Is(err, errInputLimit) != tc.limited || string(data) != tc.want {
				t.Fatalf("unexpected blob %q / %v", data, err)
			}
		})
	}
}

func gitSnapshot(t testing.TB, dir string) string {
	t.Helper()
	gitTest(t, dir, "add", ".")
	tree := gitTest(t, dir, "write-tree")
	return gitTest(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit-tree", "--no-gpg-sign", tree, "-m", "snapshot")
}

func gitTest(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := LocalGitCommand(t.Context(), dir, append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func TestSnapshotRejectsSymlinkAndOversizedInput(t *testing.T) {
	base := changesProject(t, oldFixture())
	t.Run("ordinary file limit", func(t *testing.T) {
		target := changesProject(t, oldFixture())
		writeArtifact(t, target, "service/shop/main.go", "")
		if err := os.Truncate(filepath.Join(target, "service", "shop", "main.go"), maxInputFile+1); err != nil {
			t.Fatal(err)
		}
		if _, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target}); !errors.Is(err, errInputLimit) {
			t.Fatalf("oversized sparse source accepted: %v", err)
		}
	})
	t.Run("root symlink", func(t *testing.T) {
		target := changesProject(t, oldFixture())
		path := filepath.Join(target, lockPath)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(base, lockPath), path); err != nil {
			t.Skipf("host cannot create fixture symlink: %v", err)
		}
		if _, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target}); err == nil ||
			!strings.Contains(err.Error(), "must not be a symlink") {
			t.Fatalf("symlinked lock accepted: %v", err)
		}
	})
	t.Run("nested symlink", func(t *testing.T) {
		target := changesProject(t, oldFixture())
		if err := os.Symlink(filepath.Join(base, "origin", "shop.luxo"), filepath.Join(target, "origin", "other.luxo")); err != nil {
			t.Skipf("host cannot create fixture symlink: %v", err)
		}
		if _, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target}); err == nil {
			t.Fatal("symlinked source accepted")
		}
	})
}

func TestGitPrefixWithNewlineKeepsProjectBoundary(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "orders\nproject")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Skipf("host cannot create a directory with a newline: %v", err)
	}
	fixture := changesProject(t, oldFixture())
	if err := os.CopyFS(dir, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "init", "-q")
	rev := gitSnapshot(t, repo)
	report, err := Compare(t.Context(), Input{dir, rev}, Input{dir, ""})
	if err != nil {
		t.Fatal(err)
	}
	source := report.Sources["application"]
	if source.Baseline.Commit != rev || source.Baseline.Digest != source.Target.Digest || source.Target.Ref != "worktree" || len(report.Changes) != 0 {
		t.Fatalf("newline in directory confused snapshot identity: %+v", source)
	}
}

func TestGitNestedOriginUsesRegularMarkersFromItsOwnTree(t *testing.T) {
	oid := strings.Repeat("a", 40)
	line := func(mode, name string) string {
		return mode + " blob " + oid + "\tapp/origin/" + name + "\x00"
	}
	entry := line("100644", "origin/api.luxo")
	for _, tc := range []struct {
		marker string
		files  int
	}{
		{line("100755", "go.mod"), 0},
		{line("100644", "luxo.cache.json"), 0},
		{line("100644", "luxo.lock"), 0},
		{line("120000", "go.mod"), 1},
		{line("100644", "shop/go.mod"), 1},
		{line("100644", "other\tapp/origin/go.mod"), 1},
	} {
		got, err := parseGitEntries("app/", []byte(entry+tc.marker))
		if err != nil || len(got) != tc.files {
			t.Fatalf("marker %q: blobs = %v, err = %v", tc.marker, got, err)
		}
	}
}

func TestGitRevisionAndTreeFraming(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, packet := range []string{sha + "\n", "\nno-hash\n", "../\n" + sha + "\n", "/\n" + sha + "\n"} {
		if _, _, err := parseGitRevision([]byte(packet)); err == nil {
			t.Fatalf("accepted malformed Git revision reply %q", packet)
		}
	}
	if prefix, actual, err := parseGitRevision([]byte("app/\r\n" + sha + "\r\n")); err != nil || prefix != "app/" || actual != sha {
		t.Fatalf("expected a CRLF Git reply, got %q %q / %v", prefix, actual, err)
	}
	entry := "100644 blob " + sha + "\tapp/luxo.lock"
	if _, err := parseGitEntries("app/", []byte(entry)); err == nil {
		t.Fatal("accepted a truncated Git tree")
	}
	if _, err := parseGitEntries("app/", []byte("bad\x00")); err == nil {
		t.Fatal("accepted an invalid Git record in a list")
	}
	tooMany := []byte(strings.Repeat(entry+"\x00", maxSnapshotFiles+1))
	if _, err := parseGitEntries("app/", tooMany); !errors.Is(err, errInputLimit) {
		t.Fatalf("expected the file-count limit, got %v", err)
	}
}

func TestGitBatchRejectsMissingDuplicateAndTrailingData(t *testing.T) {
	for _, tc := range []struct {
		name, packet, want string
		blobs              []gitBlob
	}{
		{"missing", "id missing\n", "expected Git blob", []gitBlob{{schemaPath, "id"}}},
		{"duplicate", "id blob 0\n\nid blob 0\n\n", "duplicate snapshot path", []gitBlob{{schemaPath, "id"}, {schemaPath, "id"}}},
		{"trailing", "id blob 0\n\nz", "unexpected trailing", []gitBlob{{schemaPath, "id"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := collector{files: make(map[string][sha256.Size]byte), artifacts: make(map[string][]byte)}
			err := collectGitBlobs(strings.NewReader(tc.packet), &content, tc.blobs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected framing error %q, got %v", tc.want, err)
			}
		})
	}
}

func TestGitWithoutArtifactsAndMissingTreeFailTruthfully(t *testing.T) {
	dir := t.TempDir()
	gitTest(t, dir, "init", "-q")
	writeArtifact(t, dir, "README.md", "fixture")
	rev := gitSnapshot(t, dir)
	if _, err := Compare(t.Context(), Input{dir, rev}, Input{dir, ""}); err == nil || !strings.Contains(err.Error(), "missing luxo.lock") {
		t.Fatalf("artifact-free Git snapshot gave unexpected diagnosis %v", err)
	}
	if _, err := readGit(t.Context(), dir, "\n", &collector{}); err == nil || !strings.Contains(err.Error(), "invalid Git revision") {
		t.Fatalf("invalid revision gave unexpected diagnosis %v", err)
	}
	cmd := LocalGitCommand(t.Context(), dir, "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Stdin = strings.NewReader("tree " + strings.Repeat("1", len(rev)) + "\nauthor Test <test@example.invalid> 0 +0000\ncommitter Test <test@example.invalid> 0 +0000\n\nmissing tree\n")
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readGit(t.Context(), dir, strings.TrimSpace(string(raw)), &collector{}); err == nil ||
		!strings.Contains(err.Error(), "cannot read a local Git revision or object") {
		t.Fatalf("missing tree was reported as an empty snapshot: %v", err)
	}
}

func TestLocalGitRetainsLimitsCancellationAndStartErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := localGit(t.Context(), dir, 0, "--version"); !errors.Is(err, errInputLimit) {
		t.Fatalf("Git output cap was not propagated: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err := streamLocalGit(ctx, dir, nil, func(output io.Reader) error {
		cancel()
		_, _ = io.Copy(io.Discard, output)
		return nil
	}, "--version")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight Git cancellation lost: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := localGit(t.Context(), dir, 1024, "--version"); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("failed Git startup returned the wrong error: %v", err)
	}
}

func TestGitSnapshotReadsStoredBytesWithoutFilters(t *testing.T) {
	dir := changesProject(t, oldFixture())
	gitTest(t, dir, "init", "-q")
	writeArtifact(t, dir, ".gitattributes", "origin/shop.luxo filter=unexpected\n")
	rev := gitSnapshot(t, dir)
	gitTest(t, dir, "config", "filter.unexpected.smudge", "false")
	gitTest(t, dir, "config", "filter.unexpected.required", "true")
	report, err := Compare(t.Context(), Input{dir, rev}, Input{dir, ""})
	if err != nil || len(report.Changes) != 0 {
		t.Fatalf("comparison did not read raw Git objects: %+v / %v", report, err)
	}
}

func TestGitSnapshotDisablesInheritedTraceWrites(t *testing.T) {
	dir := changesProject(t, oldFixture())
	gitTest(t, dir, "init", "-q")
	rev := gitSnapshot(t, dir)
	trace, trace2 := filepath.Join(dir, "git.trace"), filepath.Join(dir, "git.trace2")
	t.Setenv("GIT_TRACE", trace)
	t.Setenv("GIT_TRACE2_EVENT", trace2)
	if _, err := Compare(t.Context(), Input{dir, rev}, Input{dir, ""}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{trace, trace2} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read-only comparison let Git write %s: %v", filepath.Base(path), err)
		}
	}
}

func TestGitSnapshotRejectsSelectedSymlink(t *testing.T) {
	dir := changesProject(t, oldFixture())
	other := changesProject(t, oldFixture())
	path := filepath.Join(dir, lockPath)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, lockPath), path); err != nil {
		t.Skipf("host cannot create a fixture symlink: %v", err)
	}
	gitTest(t, dir, "init", "-q")
	rev := gitSnapshot(t, dir)
	if _, err := Compare(t.Context(), Input{dir, rev}, Input{other, ""}); err == nil ||
		!strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("Git symlink was treated as a selected file: %v", err)
	}
}

func TestReadGitRejectsMalformedSuccessfulRevisionOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX stub")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\nprintf 'malformed revision\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if _, err := readGit(t.Context(), dir, "HEAD", new(collector)); err == nil || !strings.Contains(err.Error(), "Git object ID") {
		t.Fatalf("expected revision error, got %v", err)
	}
}
