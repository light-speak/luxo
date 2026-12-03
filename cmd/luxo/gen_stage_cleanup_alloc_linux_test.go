package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGenerationStageCleanupAvoidsDeepFileInfoAllocation(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on amd64 and arm64")
	}
	const stage = "service/user/luxo/.luxo-stage-observed"
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(stage), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(stage, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("anchor", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := root.Lstat("anchor")
	if err != nil {
		t.Fatal(err)
	}
	matches := func(info os.FileInfo) bool { return sameGenerationPath(info, owned) }
	stock := testing.AllocsPerRun(20, func() {
		removed, err := removeGenerationStageMatching(root, stage, matches)
		if removed || err != nil {
			t.Fatalf("stock removed the replacement: %v, %v", removed, err)
		}
	})
	candidate := testing.AllocsPerRun(20, func() {
		removed, err := removeGenerationStage(root, stage, owned)
		if removed || err != nil {
			t.Fatalf("removed the replacement: %v, %v", removed, err)
		}
	})
	t.Logf("same-call deep cleanup observation allocations: stock=%g candidate=%g", stock, candidate)
	if candidate >= stock {
		t.Fatalf("expected fewer allocations for the fresh deep observation")
	}
}
