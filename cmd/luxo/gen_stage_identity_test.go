package main

import (
	"errors"
	"os"
	"testing"
)

func TestNewGenerationStageIdentityRetainsOpenedFile(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	file, err := root.Create("stage")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	identity, err := captureGenerationFileIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Link("stage", "anchor"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove("stage"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("stage", []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	anchor, err := root.Lstat("anchor")
	if err != nil || !sameGenerationFileIdentity(identity, anchor) {
		t.Fatalf("opening identity did not match the original anchor: %v", err)
	}
	replaced, err := root.Lstat("stage")
	if err != nil || sameGenerationFileIdentity(identity, replaced) || sameGenerationFileIdentity(identity, nil) {
		t.Fatalf("opening identity matched a replacement or a missing name: %v", err)
	}
	_, standard := file.Stat()
	_, got := captureGenerationFileIdentity(file)
	if standard == nil || got == nil || errors.Is(got, os.ErrClosed) != errors.Is(standard, os.ErrClosed) || got.Error() != standard.Error() {
		t.Fatalf("closed file observation returned %v, want %v", got, standard)
	}
}

func TestNewGenerationStageIdentityRejectsNilFile(t *testing.T) {
	var file *os.File
	_, want := file.Stat()
	_, got := captureGenerationFileIdentity(file)
	if !errors.Is(want, os.ErrInvalid) || !errors.Is(got, os.ErrInvalid) || got.Error() != want.Error() {
		t.Fatalf("nil file observation error %v differs from File.Stat %v", got, want)
	}
}
