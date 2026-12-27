package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/light-speak/luxo/cmd/luxo/internal/changes"
)

func TestNestedOriginCompilerOwnership(t *testing.T) {
	const source = "origin/origin/api.luxo"
	dir := t.TempDir()
	t.Chdir(dir)
	putChangesFile(t, dir, source, "api inner(): Int { return 1 }")
	putChangesFile(t, dir, "origin/main.luxo", "api outer(): Int { return 2 }")
	putChangesFile(t, dir, "origin/shop/item.luxo", "type Item { name: String }")
	assertFiles := func(t *testing.T, want ...string) {
		t.Helper()
		got, err := findSchemaFiles()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("sources: %v, %v; want %v", got, err, want)
		}
	}
	for _, marker := range []string{"go.mod", "luxo.lock", "luxo.cache.json"} {
		t.Run(marker, func(t *testing.T) {
			assertFiles(t, "origin/main.luxo", source, "origin/shop/item.luxo")
			putChangesFile(t, dir, "origin/"+marker, "")
			assertFiles(t, "origin/main.luxo", "origin/shop/item.luxo")
			t.Chdir(filepath.Join(dir, "origin"))
			assertFiles(t, "origin/api.luxo")
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		})
	}
	assertFiles(t, "origin/main.luxo", source, "origin/shop/item.luxo")
}

func TestNestedOriginRequiresARegularMarker(t *testing.T) {
	t.Chdir(t.TempDir())
	putChangesFile(t, ".", "origin/origin/api.luxo", "api nested(): Int { return 1 }")
	putChangesFile(t, ".", "go.mod", "module example.org/outer")
	if err := os.Symlink(filepath.Join("..", "go.mod"), filepath.Join("origin", "go.mod")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	files, err := findSchemaFiles()
	if err != nil || !slices.Equal(files, []string{"origin/origin/api.luxo"}) {
		t.Fatalf("a link is not a project marker in a Git tree: %v, %v", files, err)
	}
}

func TestChangesRespectsNestedOriginInEachSnapshot(t *testing.T) {
	const source = "origin/origin/api.luxo"
	repo := t.TempDir()
	dir := filepath.Join(repo, "app")
	fixture := changesFixture(t, true)
	if err := os.CopyFS(dir, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	runChangesGit(t, repo, "init", "-q")
	changesRevision(t, dir, "base", "refs/heads/base")
	putChangesFile(t, dir, source, "fn nested(): Int { return 2 }")
	putChangesFile(t, dir, "origin/luxo.lock", "nested lock is not the outer contract")
	changesRevision(t, dir, "nested", "refs/heads/nested")
	check := func(wantChanges int, flags ...string) {
		t.Helper()
		var result changes.Report
		args := append([]string{"--from", "base"}, flags...)
		if err := json.Unmarshal(executeChanges(t, args...), &result); err != nil {
			t.Fatal(err)
		}
		versions := result.Sources["application"]
		if len(result.Changes) != wantChanges || (versions.Baseline.Digest == versions.Target.Digest) != (wantChanges == 0) {
			t.Fatalf("changes %v: got %+v, want %d changes", args, result.Changes, wantChanges)
		}
	}
	check(0)
	if err := os.Remove("origin/luxo.lock"); err != nil {
		t.Fatal(err)
	}
	changesRevision(t, dir, "module", "refs/heads/module")
	check(1)
	check(0, "--to", "nested")
	putChangesFile(t, dir, "origin/go.mod", "module example.org/nested")
	check(1, "--to", "module")
	check(0)
}
