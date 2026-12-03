package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerationStageCleanupKeepsFreshTypeAndIdentity(t *testing.T) {
	for _, kind := range []string{"owned", "missing", "replacement", "directory", "link"} {
		t.Run(kind, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			const parent = "service/user/luxo"
			const stage = parent + "/.luxo-stage-observed"
			if err := root.MkdirAll(parent, 0700); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile("anchor", []byte("owned"), 0600); err != nil {
				t.Fatal(err)
			}
			owned, err := root.Lstat("anchor")
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "owned":
				err = root.Link("anchor", stage)
			case "replacement":
				err = root.WriteFile(stage, []byte("other"), 0600)
			case "directory":
				err = root.Mkdir(stage, 0700)
			case "link":
				err = root.Symlink("../../../anchor", stage)
			}
			if err != nil {
				t.Fatal(err)
			}
			removed, err := removeGenerationStage(root, stage, owned)
			if err != nil || removed != (kind == "owned") {
				t.Fatalf("removed = %v, %v", removed, err)
			}
			_, err = root.Lstat(stage)
			if gone := errors.Is(err, os.ErrNotExist); gone != (kind == "owned" || kind == "missing") {
				t.Fatalf("unexpected remaining stage: %v", err)
			}
			data, err := root.ReadFile("anchor")
			if err != nil || string(data) != "owned" {
				t.Fatalf("anchor changed: %q, %v", data, err)
			}
		})
	}
}

func TestGenerationStageCleanupKeepsClosedRootError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const path = "service/user/luxo/.luxo-stage-observed"
	if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(path, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	_, want := root.Lstat(path)
	removed, got := removeGenerationStage(root, path, owned)
	if removed || !errors.Is(got, os.ErrClosed) || got.Error() != want.Error() {
		t.Fatalf("closed root: %v, %v; want %v", removed, got, want)
	}
}

type wrappedGenerationStageCleanupInfo struct{ os.FileInfo }

func TestGenerationStageCleanupRejectsWrappedIdentity(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const path = "service/user/luxo/.luxo-stage-observed"
	if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(path, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, unknown := range []os.FileInfo{nil, wrappedGenerationStageCleanupInfo{owned}} {
		removed, err := removeGenerationStage(root, path, unknown)
		if removed || err != nil {
			t.Fatalf("unknown identity unexpectedly removed stage: %v, %v", removed, err)
		}
	}
	if _, err := root.Lstat(path); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationStageCleanupUsesRootedFallbackForPathSpellings(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const stage = "service/user/luxo/stage"
	if err := root.MkdirAll(filepath.Dir(stage), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(stage, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := root.Lstat(stage)
	if err != nil {
		t.Fatal(err)
	}
	const invalid = stage + "\x00"
	_, want := root.Lstat(invalid)
	removed, err := removeGenerationStage(root, invalid, owned)
	if removed || err == nil || want == nil || err.Error() != want.Error() {
		t.Fatalf("invalid path returned %v, %v; want %v", removed, err, want)
	}
	removed, err = removeGenerationStage(root, "./"+stage, owned)
	if !removed || err != nil {
		t.Fatalf("alternate spelling returned %v, %v", removed, err)
	}
}
