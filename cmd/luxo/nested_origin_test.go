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
	base := changesRevision(t, dir, "base", "refs/heads/base")
	putChangesFile(t, dir, source, "fn nested(): Int { return 2 }")
	putChangesFile(t, dir, "origin/luxo.lock", "nested lock is not the outer contract")
	nested := changesRevision(t, dir, "nested", "refs/heads/nested")
	check := func(includesNestedSource bool, targetCommit string, flags ...string) {
		t.Helper()
		var result changes.Report
		args := append([]string{"--from", "base"}, flags...)
		if err := json.Unmarshal(executeChanges(t, args...), &result); err != nil {
			t.Fatal(err)
		}
		versions := result.Sources["application"]
		if versions.Baseline.Commit != base || versions.Target.Commit != targetCommit ||
			versions.Baseline.Digest == "" || versions.Target.Digest == "" ||
			(versions.Baseline.Digest != versions.Target.Digest) != includesNestedSource {
			t.Fatalf("changes %v: unexpected snapshot identity: %+v", args, versions)
		}
		for _, side := range []string{"baseline", "target"} {
			if lock := result.Evidence[side+":luxo.lock"]; lock.Kind != "wire_lock" || lock.Path != "luxo.lock" || lock.Side != side {
				t.Fatalf("changes %v: %s used the wrong lock: %+v", args, side, lock)
			}
		}
		if !includesNestedSource {
			if len(result.Changes) != 0 {
				t.Fatalf("changes %v: nested project leaked into the outer diff: %+v", args, result.Changes)
			}
			return
		}
		assertNestedSourceChanges(t, args, result.Changes, source)
	}
	check(false, "")
	if err := os.Remove("origin/luxo.lock"); err != nil {
		t.Fatal(err)
	}
	module := changesRevision(t, dir, "module", "refs/heads/module")
	check(true, "")
	check(false, nested, "--to", "nested")
	putChangesFile(t, dir, "origin/go.mod", "module example.org/nested")
	check(true, module, "--to", "module")
	check(false, "")
}

func assertNestedSourceChanges(t *testing.T, args []string, found []changes.Change, source string) {
	t.Helper()
	if len(found) != 2 {
		t.Fatalf("changes %v: want file and behavior changes, got %+v", args, found)
	}
	file, behavior := found[0], found[1]
	if file.ID != "implementation" || len(file.Details) != 1 || file.Details[0].Subject != source ||
		file.Details[0].Before != "缺少" || file.Details[0].After != "有文件" ||
		!slices.Equal(file.Evidence, []string{"target:" + source}) {
		t.Fatalf("changes %v: missing nested file evidence: %+v", args, file)
	}
	if behavior.ID != "behavior" || len(behavior.Details) != 1 ||
		!slices.Equal(behavior.Evidence, []string{"target:" + source + ":1"}) {
		t.Fatalf("changes %v: missing nested behavior evidence: %+v", args, behavior)
	}
	detail := behavior.Details[0]
	if detail.Subject != "fn:origin/nested" || detail.Code != "behavior.changed" ||
		detail.Before != "无" || detail.After != "return 2" || detail.Path != source || detail.Line != 1 {
		t.Fatalf("changes %v: wrong declaration or source location: %+v", args, detail)
	}
}
