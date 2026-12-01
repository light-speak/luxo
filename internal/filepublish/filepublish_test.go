package filepublish

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"testing"
)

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
			_, same, err := compareOpenedContents(root, sample.destination, file, before, data)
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

func TestCompareOpenedContentsRejectsAGrownPrefix(t *testing.T) {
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
			file, err := root.Open("lock")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if _, same, err := compareOpenedContents(root, "lock", file, before, []byte(sample.original)); same || err != nil {
				t.Fatalf("grew the same file but comparison = %v, %v", same, err)
			}
		})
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
