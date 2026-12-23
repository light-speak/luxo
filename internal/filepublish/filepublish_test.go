package filepublish

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReplaceCheckedRefusesAnUnreadableOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(path, []byte("old"), 0200); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
		t.Skip("process can read write-only files")
	}
	err := ReplaceChecked(path, []byte("replacement"), 0600, func(io.Reader) error {
		t.Fatal("validated an unreadable file")
		return nil
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission failure, got %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
		t.Fatalf("original changed: %q %v", data, err)
	}
}

func TestReplaceCheckedReadsTheFileBeingReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	check := func(r io.Reader) error {
		calls++
		data, err := io.ReadAll(r)
		if err != nil || string(data) != "first" {
			t.Fatalf("unexpected previous snapshot %q %v", data, err)
		}
		return nil
	}
	for i, content := range []string{"first", "next", "next"} {
		if err := ReplaceChecked(path, []byte(content), 0600, check); err != nil {
			t.Fatal(err)
		}
		if calls != min(1, i) {
			t.Fatal("checked an unchanged file", i, calls)
		}
	}
	reject := errors.New("incompatible")
	err := ReplaceChecked(path, []byte("wrong"), 0600, func(io.Reader) error { return reject })
	if !errors.Is(err, reject) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "next" {
		t.Fatal("replaced checked file", err)
	}
}

func TestSyncObservedFileChecksCurrentMetadata(t *testing.T) {
	changed := errors.New("expected file metadata changed")
	for _, check := range []struct {
		name   string
		mutate func(*os.Root) error
		want   error
	}{
		{name: "unchanged"},
		{name: "size", mutate: func(root *os.Root) error {
			return root.WriteFile("observed", []byte("longer"), 0600)
		}, want: changed},
		{name: "mtime", mutate: func(root *os.Root) error {
			stamp := time.Unix(1_000_000, 0)
			return root.Chtimes("observed", stamp, stamp)
		}, want: changed},
		{name: "mode", mutate: func(root *os.Root) error {
			return root.Chmod("observed", 0640)
		}, want: changed},
	} {
		if runtime.GOOS == "windows" && check.name == "mode" {
			continue // Windows maps Unix write bits differently and denies a read-only open for writing.
		}
		t.Run(check.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := root.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := root.WriteFile("observed", []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			expected, err := root.Lstat("observed")
			if err != nil {
				t.Fatal(err)
			}
			if check.mutate != nil {
				if err := check.mutate(root); err != nil {
					t.Fatal(err)
				}
			}
			if err := SyncObservedFile(root, "observed", expected, changed); !errors.Is(err, check.want) {
				t.Fatalf("sync returned %v, want %v", err, check.want)
			}
		})
	}
}

func TestSyncObservedFileRejectsDifferentIdentity(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"observed", "replacement"} {
		if err := root.WriteFile(name, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := root.Lstat("observed")
	if err != nil {
		t.Fatal(err)
	}
	changed := errors.New("expected file metadata changed")
	for _, check := range []struct {
		name, target string
		expected     os.FileInfo
	}{
		{name: "different inode", target: "replacement", expected: expected},
		{name: "wrapped file info", target: "observed", expected: struct{ os.FileInfo }{expected}},
	} {
		t.Run(check.name, func(t *testing.T) {
			got := SyncObservedFile(root, check.target, check.expected, changed)
			want := changedTarget(root, check.target)
			var pathErr *os.PathError
			if !errors.As(got, &pathErr) || pathErr.Op != "publish" || got.Error() != want.Error() || errors.Is(got, changed) {
				t.Fatalf("sync returned %v, want identity error %v", got, want)
			}
		})
	}
	if err := SyncObservedFile(root, "missing", expected, changed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sync missing file returned %v, want file not found", err)
	}
}

func TestReplaceLeavesMultiblockContentsInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	data := bytes.Repeat([]byte("lock"), 9000)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("identical content changed the file identity: %v", err)
	}
}

func TestCompareOpenedContentsRejectsChangedNamesAndHandles(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	data := []byte("lock")
	for _, name := range []string{"original", "different"} {
		if err := root.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := root.Lstat("original")
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		name, opened, destination string
		failure                   error
	}{
		{"missing name", "original", "missing", os.ErrNotExist},
		{"replaced name", "original", "different", nil},
		{"different handle", "different", "original", nil},
		{"closed handle", "original", "original", os.ErrClosed},
	} {
		t.Run(sample.name, func(t *testing.T) {
			file, err := root.Open(sample.opened)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			wantErr := sample.failure
			if wantErr == os.ErrClosed {
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				_, statErr := file.Stat()
				var pathErr *os.PathError
				if !errors.As(statErr, &pathErr) {
					t.Fatalf("stat on the closed handle = %v, want a file error", statErr)
				}
				wantErr = pathErr.Err
			}
			_, same, err := compareOpenedContents(root, sample.destination, file, before, data, nil)
			if same || err == nil || (wantErr != nil && !errors.Is(err, wantErr)) {
				t.Fatalf("stale comparison = %v, %v", same, err)
			}
			if wantErr == nil {
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || pathErr.Op != "publish" {
					t.Fatalf("stale identity did not return a publication error: %v", err)
				}
			}
		})
	}
}

func TestObservedContentsEqualWithPathCheckPreservesResults(t *testing.T) {
	failedLookup := errors.New("terminal observation failed")
	for _, sample := range []struct {
		name  string
		state ObservedPathStatus
		err   error
		same  bool
	}{
		{"fallback", ComparisonPathUnobserved, nil, true},
		{"unchanged", ComparisonPathUnchanged, nil, true},
		{"changed metadata", ComparisonPathMetadataChanged, nil, false},
		{"changed identity", ComparisonPathIdentityChanged, nil, false},
		{"terminal error", ComparisonPathUnobserved, failedLookup, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			data := []byte("lock")
			if err := root.WriteFile("lock", data, 0600); err != nil {
				t.Fatal(err)
			}
			expected, err := root.Lstat("lock")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			check := func(gotRoot *os.Root, name string, opened os.FileInfo) (ObservedPathStatus, error) {
				calls++
				if gotRoot != root || name != "lock" || !os.SameFile(opened, expected) {
					t.Fatalf("post-read check: %v %q %v", gotRoot, name, opened)
				}
				return sample.state, sample.err
			}
			same, err := ObservedContentsEqualWithPathCheck(root, "lock", expected, []byte("miss"), check)
			if same || err != nil || calls != 0 {
				t.Fatalf("a content mismatch ran the post-read check: %v, %v, calls=%d", same, err, calls)
			}
			same, err = ObservedContentsEqualWithPathCheck(root, "lock", expected, data, check)
			if same != sample.same || calls != 1 {
				t.Fatalf("post-read check = %v, %v, calls=%d", same, err, calls)
			}
			if sample.state == ComparisonPathIdentityChanged {
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || pathErr.Op != "publish" || pathErr.Path != filepath.Join(root.Name(), "lock") {
					t.Fatalf("changed identity error = %v", err)
				}
			} else if !errors.Is(err, sample.err) {
				t.Fatalf("post-read error = %v, want %v", err, sample.err)
			}
		})
	}
}

func TestObservedContentsEqualRejectsModeChanges(t *testing.T) {
	for _, afterRead := range []bool{false, true} {
		phase := "before read"
		if afterRead {
			phase = "after read"
		}
		t.Run(phase, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			const path = "luxo.lock"
			data := []byte("same contents")
			if err := root.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			expected, err := root.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			var check func(*os.Root, string, os.FileInfo) (ObservedPathStatus, error)
			if afterRead {
				check = func(root *os.Root, name string, _ os.FileInfo) (ObservedPathStatus, error) {
					return ComparisonPathUnobserved, root.Chmod(name, 0400)
				}
			} else if err := root.Chmod(path, 0400); err != nil {
				t.Fatal(err)
			}
			same, err := ObservedContentsEqualWithPathCheck(root, path, expected, data, check)
			if same || err != nil {
				t.Fatalf("comparison accepted the changed lock mode: %v, %v", same, err)
			}
		})
	}
}

func TestFileContentsEqualReportsShortAndFailedReads(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	if same, err := fileContentsEqual(file, []byte("longer")); same || err != nil {
		t.Errorf("short read = %v, %v", same, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if same, err := fileContentsEqual(file, []byte("longer")); same || !errors.Is(err, os.ErrClosed) {
		t.Errorf("closed read = %v, %v", same, err)
	}
}

func TestObservedContentsEqualRejectsAGrownPrefix(t *testing.T) {
	for _, sample := range []struct{ name, original string }{{"empty", ""}, {"prefix", "lock"}} {
		t.Run(sample.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := root.WriteFile("lock", []byte(sample.original), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := root.Lstat("lock")
			if err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile("lock", []byte(sample.original+"more"), 0600); err != nil {
				t.Fatal(err)
			}
			after, err := root.Lstat("lock")
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("fixture must grow the same file: %v", err)
			}
			if same, err := ObservedContentsEqual(root, "lock", before, []byte(sample.original)); same || err != nil {
				t.Fatalf("grew the same file but comparison = %v, %v", same, err)
			}
		})
	}
}

func TestReadObservedContentsEqualPreservesReadPermissionError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires unprivileged Unix file permissions")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	data := []byte("private")
	if err := root.WriteFile("ignore", data, 0200); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat("ignore")
	if err != nil {
		t.Fatal(err)
	}
	if same, err := ObservedContentsEqual(root, "ignore", info, data); same || err != nil {
		t.Errorf("optional comparison = %v, %v", same, err)
	}
	if same, err := ReadObservedContentsEqual(root, "ignore", info, data[:0]); same || err != nil {
		t.Errorf("a size mismatch should not open the file: %v, %v", same, err)
	}
	if same, err := ReadObservedContentsEqual(root, "ignore", info, data); same || !errors.Is(err, os.ErrPermission) {
		t.Errorf("required comparison = %v, %v", same, err)
	}
}

func TestLinkNewPreservesPublishedFileOnCollision(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	old, err := Stage(root, ".", []byte("old"), 0644, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := LinkNew(root, old, "published"); err != nil {
		t.Fatal(err)
	}
	staged, err := Stage(root, ".", []byte("new"), 0644, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := LinkNew(root, staged, "published"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish collision = %v, want an existing-file error", err)
	}
	prior, err := root.Stat(old)
	if err != nil {
		t.Fatal(err)
	}
	current, err := root.Stat("published")
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(prior, current) {
		t.Fatal("publish collision replaced the original file identity")
	}
	if data, err := root.ReadFile("published"); err != nil || string(data) != "old" {
		t.Fatalf("published file = %q, %v", data, err)
	}
	if data, err := root.ReadFile(staged); err != nil || string(data) != "new" {
		t.Fatalf("staged file = %q, %v", data, err)
	}
}

func TestStageCleansUpWhenMetadataCannotBeApplied(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	phaseError := errors.New("cannot preserve metadata")
	path, err := stageFile(root, ".", []byte("new"), 0600, func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != 0 {
			t.Error("stage wrote contents before verifying permissions")
		}
		return phaseError
	})
	if path != "" || !errors.Is(err, phaseError) {
		t.Fatalf("failed stage = %q, %v", path, err)
	}
	entries, err := os.ReadDir(root.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed stage left files: %v", entries)
	}
}

func TestReplaceReportsDestinationPathErrors(t *testing.T) {
	dir := t.TempDir()
	for _, scenario := range []struct {
		path string
		want error
	}{
		{"", os.ErrNotExist},
		{filepath.Join(dir, "missing", "lock"), os.ErrNotExist},
		{dir, syscall.EISDIR},
		{dir + string(os.PathSeparator), syscall.EISDIR},
		{filepath.Join(dir, "missing") + string(os.PathSeparator), syscall.EISDIR},
	} {
		if err := Replace(scenario.path, nil, 0644); !errors.Is(err, scenario.want) {
			t.Errorf("Replace(%q) = %v, want %v", scenario.path, err, scenario.want)
		}
	}
}

func TestStageReportsMissingDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if path, err := Stage(root, "missing", []byte("new"), 0644, false); path != "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage in missing directory = %q, %v", path, err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := openTarget(root, "lock", nil); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("target lookup on closed root = %v, want closed-file error", err)
	}
}

func TestWritePrivateStageReturnsOwnedFileForSync(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("nested", 0700); err != nil {
		t.Fatal(err)
	}
	path, file, err := WritePrivateStage(root, "nested", []byte("staged"), 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	listed, err := root.Lstat(path)
	if err != nil || !os.SameFile(info, listed) || filepath.Dir(path) != "nested" {
		t.Fatalf("stage %q does not identify the owned file: %v", path, err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	if got, err := root.ReadFile(path); err != nil || string(got) != "staged" {
		t.Fatalf("staged content = %q, %v", got, err)
	}
}

func TestStageUsesRequestedDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("nested", 0700); err != nil {
		t.Fatal(err)
	}
	namePattern := regexp.MustCompile(`^\.luxo-stage-[A-Z2-7]{26}$`)
	for _, dir := range []string{".", "nested"} {
		t.Run(dir, func(t *testing.T) {
			path, err := Stage(root, dir, []byte("staged"), 0644, false)
			if err != nil {
				t.Fatal(err)
			}
			if filepath.Dir(path) != dir {
				t.Fatalf("stage %q is outside %q", path, dir)
			}
			if !namePattern.MatchString(filepath.Base(path)) {
				t.Fatalf("unexpected staging name %q", path)
			}
			if got, err := root.ReadFile(path); err != nil || string(got) != "staged" {
				t.Fatalf("staged content = %q, %v", got, err)
			}
		})
	}
}

func TestStagePathMatchesJoinedName(t *testing.T) {
	stop := errors.New("test stage opener")
	namePattern := regexp.MustCompile(`^\.luxo-stage-[A-Z2-7]{26}$`)
	for _, dir := range []string{
		"", ".", "./", "..", "nested", "nested/child", "nested//child/",
		"nested/../other", "目录", "name\x00", "name\xff", "/", "/absolute",
		`nested\`, `nested\child`, `C:`, `C:\`, `C:\private`, `C:drive-relative`,
		`relative:`, `\`, `\\server\share`, `\\?\C:\private`, `\\.\pipe\private`,
	} {
		var opened string
		access := stageAccess{create: func(_ *os.Root, path string) (*os.File, error) {
			opened = path
			return nil, stop
		}}
		if staged, err := stageWithAccess(nil, dir, nil, access); staged != "" || err != stop {
			t.Fatalf("stage in %q = %q, %v", dir, staged, err)
		}
		const nameLength = len(".luxo-stage-") + 26
		if len(opened) < nameLength {
			t.Fatalf("stage in %q opened short path %q", dir, opened)
		}
		name := opened[len(opened)-nameLength:]
		if !namePattern.MatchString(name) || opened != filepath.Join(dir, name) {
			t.Errorf("stage in %q opened %q, want a joined staging name", dir, opened)
		}
	}
}

func TestStagePathAvoidsIntermediateNameAllocation(t *testing.T) {
	const dir = ".luxo-generation-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	stop := errors.New("test stage opener")
	var opened string
	access := stageAccess{create: func(_ *os.Root, path string) (*os.File, error) {
		opened = path
		return nil, stop
	}}
	legacy := testing.AllocsPerRun(100, func() {
		opened = filepath.Join(dir, StagingName())
	})
	current := testing.AllocsPerRun(100, func() {
		staged, err := stageWithAccess(nil, dir, nil, access)
		if staged != "" || err != stop {
			t.Fatalf("stage opened %q and returned %q, %v", opened, staged, err)
		}
	})
	if current >= legacy {
		t.Fatalf("stage path allocations = %g, want fewer than separate name and join (%g)", current, legacy)
	}
}

func TestStagePreservesExplicitMode(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	staged, err := Stage(root, ".", []byte("staged"), 0666, true)
	if err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(staged)
	if err != nil || info.Mode().Perm() != 0666 {
		t.Fatalf("preserved stage mode = %v, %v", info, err)
	}
	if data, err := root.ReadFile(staged); err != nil || string(data) != "staged" {
		t.Fatalf("preserved stage contents = %q, %v", data, err)
	}
	if err := root.Remove(staged); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 0 {
		t.Fatalf("caller cleanup left staged output: %v, %v", entries, err)
	}
}

func TestStageUsesSelectedCreateOperation(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var selectedPath string
	access := stageAccess{create: func(selected *os.Root, path string) (*os.File, error) {
		if selected != root || selectedPath != "" {
			t.Fatal("stage create did not preserve the selected root or ran twice")
		}
		selectedPath = path
		return selected.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	}}
	staged, err := stageWithAccess(root, ".", []byte("staged"), access)
	if err != nil || staged == "" || staged != selectedPath {
		t.Fatalf("selected stage create = %q, %v, want %q", staged, err, selectedPath)
	}
	if data, err := root.ReadFile(staged); err != nil || string(data) != "staged" {
		t.Fatalf("selected stage contents = %q, %v", data, err)
	}
	if err := root.Remove(staged); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceAcceptsRelativeDestination(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := Replace("lock", []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile("lock"); err != nil || string(data) != "new" {
		t.Fatalf("published file = %q, %v", data, err)
	}
}

func TestInspectOpenedTargetRejectsClosedHandle(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	file, err := root.OpenFile("lock", openExistingFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	opened, observed, err := inspectOpenedTarget(root, "lock", file, info)
	if opened != nil || observed != nil || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed target inspection = %v, %v, %v", opened, observed, err)
	}
	if data, err := root.ReadFile("lock"); err != nil || string(data) != "old" {
		t.Fatalf("existing target = %q, %v", data, err)
	}
}

func TestOpenExistingRejectsDifferentIdentityAndClosedRoot(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"original", "other"} {
		if err := root.WriteFile(name, []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	info, err := root.Lstat("original")
	if err != nil {
		t.Fatal(err)
	}
	file, opened, err := OpenExisting(root, "other", info)
	if file != nil {
		file.Close()
	}
	var pathError *os.PathError
	if file != nil || opened != nil || !errors.As(err, &pathError) || pathError.Op != "publish" {
		t.Fatalf("opening a different file = %v, %v, %v", file, opened, err)
	}
	for _, name := range []string{"original", "other"} {
		if data, err := root.ReadFile(name); err != nil || string(data) != name {
			t.Fatalf("checked file %s = %q, %v", name, data, err)
		}
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if file, opened, err := OpenExisting(root, "original", info); file != nil || opened != nil || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("open through closed root = %v, %v, %v", file, opened, err)
	}
}

func TestOpenExistingRejectsObservedDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("target", 0700); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat("target")
	if err != nil {
		t.Fatal(err)
	}
	file, opened, err := OpenExisting(root, "target", info)
	if file != nil {
		file.Close()
	}
	if file != nil || opened != nil || !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("opening an observed directory = %v, %v, %v, want EISDIR", file, opened, err)
	}
}

func TestReplaceExistingRejectsChangedDestination(t *testing.T) {
	for _, name := range []string{"removed", "replaced"} {
		t.Run(name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			// Keep the earlier file under a separate name to fix the state
			// observed after a target change without racing directory operations.
			if err := root.WriteFile("original", []byte("old"), 0644); err != nil {
				t.Fatal(err)
			}
			var wantPath *os.PathError
			wantEntries := 1
			if name == "removed" {
				_, err := root.Lstat("lock")
				if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &wantPath) {
					t.Fatalf("missing destination fixture = %v", err)
				}
			} else {
				if err := root.WriteFile("lock", []byte("replacement"), 0644); err != nil {
					t.Fatal(err)
				}
				wantPath = &os.PathError{Op: "publish", Path: filepath.Join(root.Name(), "lock")}
				wantEntries++
			}
			previous, info, _, err := openTarget(root, "original", nil)
			if err != nil || previous == nil {
				t.Fatalf("open earlier destination = %v, %v", previous, err)
			}
			defer previous.Close()
			err = replaceExisting(root, "lock", []byte("new"), previous, info)
			var pathError *os.PathError
			if !errors.As(err, &pathError) || pathError.Op != wantPath.Op || pathError.Path != wantPath.Path {
				t.Fatalf("replace changed destination = %v, want %s %s", err, wantPath.Op, wantPath.Path)
			}
			if err := previous.Close(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("earlier source handle remains open: %v", err)
			}
			if data, err := root.ReadFile("original"); err != nil || string(data) != "old" {
				t.Fatalf("earlier file = %q, %v", data, err)
			}
			data, readErr := root.ReadFile("lock")
			if name == "removed" {
				if !errors.Is(err, os.ErrNotExist) || !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("missing destination returned %v and left %q, %v", err, data, readErr)
				}
			} else if readErr != nil || string(data) != "replacement" {
				t.Fatalf("replacement file = %q, %v", data, readErr)
			}
			if files, err := os.ReadDir(root.Name()); err != nil || len(files) != wantEntries {
				t.Fatalf("destination entries = %v, %v, want %d original entries", files, err, wantEntries)
			}
		})
	}
}

func TestStagingPathWithTrailingSeparator(t *testing.T) {
	dir := filepath.Join("private", "nested")
	staged := StagingPath(dir + string(os.PathSeparator))
	if filepath.Dir(staged) != dir || !strings.HasPrefix(filepath.Base(staged), stagingNamePrefix) {
		t.Fatalf("staging path %q does not name a private file under %q", staged, dir)
	}
}

func TestStageObservedReplacementPreservesSourceAndDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("private", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("source", []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	expected, err := root.Lstat("source")
	if err != nil {
		t.Fatal(err)
	}
	staged, err := StageObservedReplacement(root, "private", "source", []byte("new"), expected)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		if staged != "" || !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("unsupported staging left %q", staged)
		}
	} else {
		if err != nil || filepath.Dir(staged) != "private" {
			t.Fatalf("private staging = %q, %v", staged, err)
		}
		info, err := root.Lstat(staged)
		if err != nil || !info.Mode().IsRegular() || os.SameFile(info, expected) || info.Mode().Perm() != expected.Mode().Perm() {
			t.Fatalf("staged metadata = %v, %v, want a distinct inode with mode %o", info, err, expected.Mode().Perm())
		}
		if data, err := root.ReadFile(staged); err != nil || string(data) != "new" {
			t.Fatalf("staged contents = %q, %v", data, err)
		}
	}
	actual, err := root.Lstat("source")
	if err != nil || !os.SameFile(actual, expected) || actual.Mode() != expected.Mode() {
		t.Fatalf("source identity or mode changed: %v, %v", actual, err)
	}
	if data, err := root.ReadFile("source"); err != nil || string(data) != "old" {
		t.Fatalf("source contents = %q, %v", data, err)
	}
}

func TestWriteObservedReplacementStageKeepsOriginalAndReturnsOwnedFile(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("access metadata is unsupported")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("private", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("source", []byte("original"), 0640); err != nil {
		t.Fatal(err)
	}
	prior, err := root.Lstat("source")
	if err != nil {
		t.Fatal(err)
	}
	path, pending, err := WriteObservedReplacementStage(root, "private", "source", []byte("replacement"), prior)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(pending.Sync(), pending.Close()); err != nil {
		t.Fatal(err)
	}
	actual, err := root.Lstat(path)
	if err != nil || filepath.Dir(path) != "private" || os.SameFile(actual, prior) || actual.Mode() != prior.Mode() {
		t.Fatalf("staged file = %v, %v; want separate inode with mode %v", actual, err, prior.Mode())
	}
	if data, err := root.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatalf("staged bytes = %q, %v", data, err)
	}
	if data, err := root.ReadFile("source"); err != nil || string(data) != "original" {
		t.Fatalf("existing bytes changed to %q, %v", data, err)
	}
}

func TestStageObservedReplacementRejectsChangedSourceBeforeStaging(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("source", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("blocked", []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	expected, err := root.Lstat("source")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("source", "earlier"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("source", []byte("foreign"), 0644); err != nil {
		t.Fatal(err)
	}
	staged, err := StageObservedReplacement(root, "blocked/child", "source", []byte("new"), expected)
	var pathError *os.PathError
	if staged != "" || !errors.As(err, &pathError) || pathError.Op != "publish" || pathError.Path != filepath.Join(root.Name(), "source") {
		t.Fatalf("changed source = %q, %v, want source identity error before blocked staging", staged, err)
	}
	for name, want := range map[string]string{"earlier": "old", "source": "foreign", "blocked": "sentinel"} {
		if data, err := root.ReadFile(name); err != nil || string(data) != want {
			t.Fatalf("file %s = %q, %v, want %q", name, data, err, want)
		}
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 3 {
		t.Fatalf("identity error left entries %v, %v", entries, err)
	}
}

func TestStageObservedReplacementKeepsOpenErrors(t *testing.T) {
	for _, state := range []string{"missing", "directory", "closed-root"} {
		t.Run(state, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := root.WriteFile("source", []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			if state == "directory" {
				if err := root.Remove("source"); err != nil {
					t.Fatal(err)
				}
				if err := root.Mkdir("source", 0700); err != nil {
					t.Fatal(err)
				}
			}
			expected, err := root.Lstat("source")
			if err != nil {
				t.Fatal(err)
			}
			if state == "missing" {
				err = root.Remove("source")
			} else if state == "closed-root" {
				err = root.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			file, _, want := OpenExisting(root, "source", expected)
			if file != nil {
				file.Close()
			}
			staged, got := StageObservedReplacement(root, "private", "source", nil, expected)
			var actual, baseline *os.PathError
			if staged != "" || !errors.As(got, &actual) || !errors.As(want, &baseline) || actual.Op != baseline.Op || actual.Path != baseline.Path || !errors.Is(got, baseline.Err) {
				t.Fatalf("opening %s = %q, %v, want %v", state, staged, got, want)
			}
		})
	}
}

func TestWriteObservedReplacementStageKeepsOpenErrors(t *testing.T) {
	for _, state := range []string{"missing", "directory", "closed-root"} {
		t.Run(state, func(t *testing.T) {
			root, expected := writeStageOpenErrorFixture(t, state)
			file, _, want := OpenExisting(root, "source", expected)
			if file != nil {
				file.Close()
				t.Fatal("original open unexpectedly returned an owned handle")
			}
			path, pending, got := WriteObservedReplacementStage(root, "private", "source", []byte("replacement"), expected)
			if pending != nil {
				pending.Close()
				t.Fatal("source open failure returned a staged handle")
			}
			var actual, baseline *os.PathError
			if path != "" || !errors.As(got, &actual) || !errors.As(want, &baseline) ||
				actual.Op != baseline.Op || actual.Path != baseline.Path || !errors.Is(got, baseline.Err) {
				t.Fatalf("opening %s = %q, %v; want original path error %v", state, path, got, want)
			}
			assertWriteStageOpenFailureRetainsFixture(t, root, expected, state)
		})
	}
}

func writeStageOpenErrorFixture(t *testing.T, state string) (*os.Root, os.FileInfo) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.Mkdir("private", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"source", "private/retained"} {
		if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if state == "directory" {
		if err := root.Remove("source"); err != nil {
			t.Fatal(err)
		}
		if err := root.Mkdir("source", 0700); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := root.Lstat("source")
	if err != nil {
		t.Fatal(err)
	}
	if state == "missing" {
		err = root.Remove("source")
	} else if state == "closed-root" {
		err = root.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return root, expected
}

func assertWriteStageOpenFailureRetainsFixture(t *testing.T, root *os.Root, expected os.FileInfo, state string) {
	t.Helper()
	private := filepath.Join(root.Name(), "private")
	entries, err := os.ReadDir(private)
	if err != nil || len(entries) != 1 || entries[0].Name() != "retained" {
		t.Fatalf("source open failure changed the staging directory: %v, %v", entries, err)
	}
	if data, err := os.ReadFile(filepath.Join(private, "retained")); err != nil || string(data) != "old" {
		t.Fatalf("source open failure changed the retained sibling: %q, %v", data, err)
	}
	path := filepath.Join(root.Name(), "source")
	actual, err := os.Lstat(path)
	if state == "missing" {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing source was recreated: %v, %v", actual, err)
		}
		return
	}
	if err != nil || !os.SameFile(actual, expected) {
		t.Fatalf("source identity changed after open failure: %v, %v", actual, err)
	}
	if state != "directory" {
		if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
			t.Fatalf("source contents changed after open failure: %q, %v", data, err)
		}
	}
}

func TestWriteObservedReplacementStageKeepsCreateErrors(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("access metadata is unsupported")
	}
	for _, dir := range []string{"missing", "private/retained/child"} {
		t.Run(dir, func(t *testing.T) {
			root, expected := writeStageOpenErrorFixture(t, "present")
			probePath := filepath.Join(dir, "probe")
			var probe *os.File
			var want error
			if runtime.GOOS == "windows" {
				// The Windows stage opens the parent before creating the file with its security descriptor.
				parent, _ := filepath.Split(probePath)
				probe, want = root.Open(parent)
			} else {
				probe, want = root.OpenFile(probePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			}
			if probe != nil {
				_ = probe.Close()
				t.Fatal("stage create fixture unexpectedly succeeded")
			}
			path, stage, got := WriteObservedReplacementStage(root, dir, "source", []byte("new"), expected)
			if stage != nil {
				_ = stage.Close()
			}
			var actual, baseline *os.PathError
			if path != "" || stage != nil || !errors.As(got, &actual) || !errors.As(want, &baseline) ||
				actual.Op != baseline.Op || !errors.Is(got, baseline.Err) {
				t.Fatalf("stage create failure = %q, %v, %v; want original error %v", path, stage, got, want)
			}
			samePath := actual.Path == baseline.Path
			if runtime.GOOS != "windows" {
				samePath = filepath.Dir(actual.Path) == filepath.Dir(baseline.Path)
			}
			if !samePath {
				t.Fatalf("stage create failure named %q; want path matching %q", actual.Path, baseline.Path)
			}
			assertWriteStageOpenFailureRetainsFixture(t, root, expected, "present")
		})
	}
}

func TestWriteStageWithAccessCleansVerificationAndWriteErrors(t *testing.T) {
	for _, fault := range []string{"verify", "write"} {
		t.Run(fault, func(t *testing.T) {
			root, expected := writeStageOpenErrorFixture(t, "present")
			want := errors.New("stage verifier rejected metadata")
			if fault == "write" {
				want = readOnlyStageWriteError(t, root)
			}
			var created *os.File
			access := stageAccess{create: func(selected *os.Root, path string) (*os.File, error) {
				var err error
				created, err = selected.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if err != nil || fault != "write" {
					return created, err
				}
				if err := created.Close(); err != nil {
					return nil, err
				}
				created, err = selected.Open(path)
				return created, err
			}}
			if fault == "verify" {
				access.verify = func(*os.File) error { return want }
			}
			path, stage, got := writeStageWithAccess(root, "private", []byte("new"), access)
			if stage != nil {
				_ = stage.Close()
			}
			if path != "" || stage != nil || !errors.Is(got, want) || created == nil {
				t.Fatalf("stage %s failure = %q, %v, %v; want %v", fault, path, stage, got, want)
			}
			if fault == "write" {
				var writeError *os.PathError
				if !errors.As(got, &writeError) || writeError.Op != "write" || writeError.Path != created.Name() {
					t.Fatalf("stage write failure lost its original operation: %v", got)
				}
			}
			if err := created.Close(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("failed stage handle remained open: %v", err)
			}
			assertWriteStageOpenFailureRetainsFixture(t, root, expected, "present")
		})
	}
}

func readOnlyStageWriteError(t *testing.T, root *os.Root) error {
	t.Helper()
	file, err := root.Open("source")
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write([]byte("new"))
	if closeErr := file.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	var pathError *os.PathError
	if !errors.As(err, &pathError) || pathError.Op != "write" {
		t.Fatalf("read-only write fixture returned %v", err)
	}
	return pathError.Err
}

func TestOpenExistingReadOnlyKeepsOpenErrors(t *testing.T) {
	for _, state := range []string{"missing", "closed-root"} {
		t.Run(state, func(t *testing.T) {
			root, expected := writeStageOpenErrorFixture(t, state)
			probe, want := root.OpenFile("source", openExistingReadOnlyFlags, 0)
			if probe != nil {
				_ = probe.Close()
				t.Fatal("read-only open fixture unexpectedly succeeded")
			}
			file, observed, got := OpenExistingReadOnly(root, "source", expected)
			if file != nil {
				_ = file.Close()
			}
			var actual, baseline *os.PathError
			if file != nil || observed != nil || !errors.As(got, &actual) || !errors.As(want, &baseline) ||
				actual.Op != baseline.Op || actual.Path != baseline.Path || !errors.Is(got, baseline.Err) {
				t.Fatalf("read-only %s open = %v, %v, %v; want original error %v", state, file, observed, got, want)
			}
			file, got = OpenVerifiedExistingReadOnly(root, "source", expected)
			if file != nil {
				_ = file.Close()
			}
			if file != nil || !errors.As(got, &actual) || actual.Op != baseline.Op ||
				actual.Path != baseline.Path || !errors.Is(got, baseline.Err) {
				t.Fatalf("verified read-only %s open = %v, %v; want original error %v", state, file, got, want)
			}
			assertWriteStageOpenFailureRetainsFixture(t, root, expected, state)
		})
	}
}

func TestOpenVerifiedExistingReadOnlyMatchesIdentity(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"source", "another"} {
		if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := root.Lstat("source")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("source", []byte("new contents on the same inode"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := OpenVerifiedExistingReadOnly(root, "source", expected)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(file)
	if err := errors.Join(readErr, file.Close()); err != nil || string(data) != "new contents on the same inode" {
		t.Fatalf("reading the same inode = %q, %v", data, err)
	}
	for _, test := range []struct {
		name     string
		expected os.FileInfo
	}{
		{"another", expected},
		{"source", struct{ os.FileInfo }{expected}},
	} {
		file, err := OpenVerifiedExistingReadOnly(root, test.name, test.expected)
		if file != nil {
			_ = file.Close()
		}
		var changed *os.PathError
		if file != nil || !errors.As(err, &changed) || changed.Op != "publish" ||
			changed.Path != filepath.Join(root.Name(), test.name) {
			t.Fatalf("read %q bypassed the stock identity check: %v, %v", test.name, file, err)
		}
	}
}
