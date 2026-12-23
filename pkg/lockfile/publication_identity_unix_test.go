//go:build darwin || linux

package lockfile

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSavePublishesReplacementWithoutTruncatingOpenLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	if err := New().Save(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	want := New()
	want.Models["Replacement"] = &ModelLock{NextID: 1, Fields: map[string]Field{}}
	if err := want.Save(path); err != nil {
		t.Fatal(err)
	}
	after, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("open reader observed changed lock contents")
	}
}

func TestSaveShortWriteCleansStaging(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	if err := New().Save(path); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestSaveShortWritePreservesPreviousLock$")
	child.Env = append(os.Environ(), "LUXO_LOCK_TEST_SHORT_WRITE_TARGET="+path)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("limited save failed to return its error: %v\n%s", err, output)
	}
	assertOnlyLockDirectoryEntry(t, dir)
}

func TestSaveResolvesLinkedParentBeforeDotDot(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "resolved", "child"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("resolved/child", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "luxo.lock")
	if err := os.Symlink("alias/../luxo.lock", link); err != nil {
		t.Fatal(err)
	}
	if err := New().Save(link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "resolved", "luxo.lock")); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(link); err != nil || target != "alias/../luxo.lock" {
		t.Fatalf("configured link changed: %q, %v", target, err)
	}
}

func TestSaveReportsSymbolicLinkCycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "luxo.lock")
	if err := os.Symlink("luxo.lock", path); err != nil {
		t.Fatal(err)
	}
	if err := New().Save(path); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("cyclic lock save = %v, want ELOOP", err)
	}
	assertOnlyLockDirectoryEntry(t, dir)
}
