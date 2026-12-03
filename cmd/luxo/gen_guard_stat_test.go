package main

import (
	"errors"
	"os"
	"testing"
)

func TestGenerationGuardCurrentPreservesHeldValidationOrder(t *testing.T) {
	root, guard := openHeldGenerationGuard(t)
	if current, err := generationGuardCurrent(root, guard); !current || err != nil {
		t.Fatalf("current guard: %v, %v", current, err)
	}
	if err := guard.Truncate(int64(len(generationGuardMarker) - 1)); err != nil {
		t.Fatal(err)
	}
	if current, err := generationGuardCurrent(root, guard); current || err == nil || err.Error() != invalidGenerationGuard().Error() {
		t.Fatalf("invalid held size: %v, %v", current, err)
	}
	if err := root.Rename(generationGuardPath, "retired-guard"); err != nil {
		t.Fatal(err)
	}
	if current, err := generationGuardCurrent(root, guard); current || err != nil {
		t.Fatalf("missing guard: %v, %v", current, err)
	}
	if err := root.WriteFile(generationGuardPath, []byte("not the held guard"), 0600); err != nil {
		t.Fatal(err)
	}
	if current, err := generationGuardCurrent(root, guard); current || err != nil {
		t.Fatalf("replaced guard: %v, %v", current, err)
	}
	if err := guard.Close(); err != nil {
		t.Fatal(err)
	}
	_, expected := guard.Stat()
	current, err := generationGuardCurrent(root, guard)
	if current || !errors.Is(err, os.ErrClosed) || err.Error() != expected.Error() {
		t.Fatalf("closed guard: %v, %v, want %v", current, err, expected)
	}
}

func TestGenerationGuardCurrentPreservesMarkerReadError(t *testing.T) {
	root, _ := openHeldGenerationGuard(t)
	writeOnly, err := root.OpenFile(generationGuardPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writeOnly.Close()
	var marker [len(generationGuardMarker) + 1]byte
	_, expected := writeOnly.ReadAt(marker[:], 0)
	current, err := generationGuardCurrent(root, writeOnly)
	if current || expected == nil || err == nil || err.Error() != expected.Error() {
		t.Fatalf("write-only guard: %v, %v, want %v", current, err, expected)
	}
}

func TestGenerationGuardCurrentRejectsHeldDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir(generationGuardPath, 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := root.Open(generationGuardPath)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	if current, err := generationGuardCurrent(root, directory); current || err == nil || err.Error() != invalidGenerationGuard().Error() {
		t.Fatalf("directory guard: %v, %v", current, err)
	}
}

func openHeldGenerationGuard(t *testing.T) (*os.Root, *os.File) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.WriteFile(generationGuardPath, []byte(generationGuardMarker), 0600); err != nil {
		t.Fatal(err)
	}
	guard, err := root.OpenFile(generationGuardPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = guard.Close() })
	return root, guard
}
