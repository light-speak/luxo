package main

import (
	"os"
	"path/filepath"
	"testing"
)

const prelinkStagePath = "service/user/luxo/.luxo-stage-observed"

func prelinkStageFixture(t *testing.T) (*os.Root, generationFileIdentity) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.MkdirAll(filepath.Dir(prelinkStagePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(prelinkStagePath, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := root.Open(prelinkStagePath)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the inode held, so a replacement cannot reuse that number.
	t.Cleanup(func() { _ = file.Close() })
	owned, err := captureGenerationFileIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	return root, owned
}

func TestGenerationStagePrelinkMatchesOnlyTheCurrentInode(t *testing.T) {
	root, owned := prelinkStageFixture(t)
	check := func(path string, expected bool) {
		t.Helper()
		match, err := generationStagePathMatches(root, path, owned)
		if err != nil || match != expected {
			t.Fatalf("%s matched %v, %v; want %v", path, match, err, expected)
		}
	}
	check(prelinkStagePath, true)
	check("./"+prelinkStagePath, true)
	if err := root.Rename(prelinkStagePath, "original"); err != nil {
		t.Fatal(err)
	}
	check(prelinkStagePath, false)
	if err := root.WriteFile(prelinkStagePath, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	check(prelinkStagePath, false)
	if err := root.Remove(prelinkStagePath); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("../../../original", prelinkStagePath); err != nil {
		t.Fatal(err)
	}
	check(prelinkStagePath, false)
}

func TestGenerationStagePrelinkPreservesRootedParentTraversal(t *testing.T) {
	root, owned := prelinkStageFixture(t)
	if err := root.Rename("service/user/luxo", "service/user/previous"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("previous", "service/user/luxo"); err != nil {
		t.Fatal(err)
	}
	matched, err := generationStagePathMatches(root, prelinkStagePath, owned)
	if !matched || err != nil {
		t.Fatalf("stock rooted parent traversal returned %v, %v", matched, err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	_, want := root.Lstat(prelinkStagePath)
	matched, err = generationStagePathMatches(root, prelinkStagePath, owned)
	if matched || want == nil || err == nil || err.Error() != want.Error() {
		t.Fatalf("closed root returned %v, %v; want %v", matched, err, want)
	}
}
