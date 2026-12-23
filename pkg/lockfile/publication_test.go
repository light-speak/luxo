package lockfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func TestSnapshotPreservesOriginalBytesAndRequiresProtectedBaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	if _, err := LoadExisting(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing baseline: %v", err)
	}
	lf, input, err := LoadSnapshot(path)
	if err != nil || input == nil || len(input) != 0 || lf.Version != currentVersion {
		t.Fatalf("missing working lock: %v %q", err, input)
	}
	if err := os.WriteFile(path, []byte(completeLockJSON), 0600); err != nil {
		t.Fatal(err)
	}
	lf, input, err = LoadSnapshot(path)
	if err != nil || string(input) != completeLockJSON {
		t.Fatalf("lost original lock bytes: %v", err)
	}
	lf.NextAPIID++
	clear(input)
	if lf.APIs["read"].Service != "shop" {
		t.Fatal("snapshot bytes alias parsed lock")
	}
	base, err := LoadExisting(path)
	if err != nil || base.NextAPIID != lf.NextAPIID-1 {
		t.Fatalf("altered baseline: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	if lf, input, err := LoadSnapshot(path); err == nil || lf != nil || input != nil {
		t.Fatal("unsupported lock exposed as publishable input")
	}
}

func TestSavePublishesNewAndReplacementLocks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	reference := filepath.Join(dir, "reference")
	if err := os.WriteFile(reference, nil, 0644); err != nil {
		t.Fatal(err)
	}
	newMode := lockFileMode(t, reference)
	if err := os.Remove(reference); err != nil {
		t.Fatal(err)
	}
	if err := New().Save(path); err != nil {
		t.Fatal(err)
	}
	if got := lockFileMode(t, path); got != newMode {
		t.Fatalf("new lock mode = %o, want %o", got, newMode)
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	replacementMode := lockFileMode(t, path)
	want := New()
	want.Models["Replacement"] = &ModelLock{NextID: 1, Fields: map[string]Field{}}
	if err := want.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.Models["Replacement"] == nil {
		t.Fatalf("load replacement = %+v, %v", got, err)
	}
	if mode := lockFileMode(t, path); mode != replacementMode {
		t.Fatalf("replacement lock mode = %o, want %o", mode, replacementMode)
	}
	assertOnlyLockDirectoryEntry(t, dir)
}

func TestSaveLeavesAnIdenticalLockInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	lock := New()
	if err := lock.Save(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Save(path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("saving identical contents replaced the lock")
	}
	assertOnlyLockDirectoryEntry(t, filepath.Dir(path))
}

func TestSavePreservesWritableLockWithoutReadAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	lock := New()
	if err := lock.Save(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Error(err)
		}
	})
	if file, err := os.Open(path); err == nil {
		file.Close()
		t.Skip("filesystem permits reading a write-only file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if err := lock.Save(path); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("cannot verify old format without read access: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0200 {
		t.Fatalf("publication changed the write-only permission: %v, %v", info, err)
	}
}

func TestSavePreservesSymbolicLinks(t *testing.T) {
	for _, kind := range []string{"existing", "dangling", "absolute"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			referent := filepath.Join(dir, "target", "luxo.lock")
			if err := os.Mkdir(filepath.Dir(referent), 0755); err != nil {
				t.Fatal(err)
			}
			if kind != "dangling" {
				if err := New().Save(referent); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(dir, "luxo.lock")
			wantLink := filepath.Join("target", "luxo.lock")
			if kind == "absolute" {
				wantLink = referent
			}
			if err := os.Symlink(wantLink, link); err != nil {
				if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
					t.Skipf("symbolic link creation is unavailable: %v", err)
				}
				t.Fatal(err)
			}
			want := New()
			want.Models["Linked"] = &ModelLock{NextID: 1, Fields: map[string]Field{}}
			if err := want.Save(link); err != nil {
				t.Fatal(err)
			}
			if got, err := os.Readlink(link); got != wantLink || err != nil {
				t.Fatalf("readlink = %q, %v, want %q", got, err, wantLink)
			}
			got, err := Load(referent)
			if err != nil || got.Models["Linked"] == nil {
				t.Fatalf("load referent = %+v, %v", got, err)
			}
			assertOnlyLockDirectoryEntry(t, filepath.Dir(referent))
		})
	}
}

func TestSavePreservesDirectoryTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := New().Save(path); !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("directory target save = %v, want EISDIR", err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("directory target changed: %v, %v", info, err)
	}
	assertOnlyLockDirectoryEntry(t, dir)
}

func TestSavePreservesReadOnlyLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	if err := New().Save(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Errorf("restore permissions for cleanup: %v", err)
		}
	})
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err == nil {
		file.Close()
		t.Skip("filesystem allows this process to write a read-only lock")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	want := New()
	want.Models["Replacement"] = &ModelLock{NextID: 1, Fields: map[string]Field{}}
	if err := want.Save(path); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read-only lock save = %v, want permission denied", err)
	}
	got, err := Load(path)
	if err != nil || got.Models["Replacement"] != nil {
		t.Fatalf("read-only lock changed: %+v, %v", got, err)
	}
	assertOnlyLockDirectoryEntry(t, dir)
}

func lockFileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func assertOnlyLockDirectoryEntry(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "luxo.lock" {
		t.Fatalf("unexpected files after publication: %v", entries)
	}
}
