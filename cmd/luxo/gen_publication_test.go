package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestGenerationNoticesPreserveDisplayBytes(t *testing.T) {
	t.Chdir(t.TempDir())
	samples := []generationNotice{
		{mark: "\x1b[32m+\x1b[0m", path: "service/ticket/luxo/model.gen.go"},
		{mark: "+", path: strings.Repeat("p", 251)},
		{mark: "+", path: strings.Repeat("p", 252)},
		{mark: "更新", path: strings.Repeat("分类/", 80) + "service.go"},
		{mark: "-", path: "raw-\x00\xff\xfe.go"},
	}
	var expected strings.Builder
	for _, notice := range samples {
		fmt.Fprintf(&expected, "  %s %s\n", notice.mark, notice.path)
	}
	got, err := captureCLIResponse(t, func() error {
		return executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
			plan.notices = samples
			return nil
		})
	})
	if err != nil || got != expected.String() {
		t.Fatalf("generation notices = %q, %v; want %q", got, err, expected.String())
	}
	got, err = captureCLIResponse(t, func() error {
		if err := os.Stdout.Close(); err != nil {
			return err
		}
		return executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
			plan.notices = samples
			return nil
		})
	})
	if err != nil || got != "" {
		t.Fatalf("closed stdout changed the result of successful generation: %q, %v", got, err)
	}
}

func TestGenPlanningLeavesProjectUntouched(t *testing.T) {
	prepareCoverageGeneration(t)
	before := addProjectSnapshot(t)
	plan := generationPlan{project: openPublicationTestRoot(t)}
	if _, _, err := planGeneration(&plan); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	if len(plan.files) < 2 || plan.files[len(plan.files)-1].path != "luxo.lock" {
		t.Fatal("generation did not stage artifacts before the lock")
	}
	for _, artifact := range plan.files {
		if artifact.action != removeGeneratedFile && len(artifact.data) == 0 {
			t.Errorf("generated empty artifact %s", artifact.path)
		}
	}
}

func TestGenKeepsAnEntryReplacedAfterStaleDiscovery(t *testing.T) {
	enterCacheGenerationScratch(t)
	path := filepath.Join("lucis", "retired", "main.gen.go")
	writeCoverageFile(t, path, publicationTestGeneratedHeader+"package main\n")
	var manual os.FileInfo
	err := executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
		if err := planStaleEntries(plan, nil, false); err != nil {
			return err
		}
		if len(plan.files) != 1 || plan.files[0].path != path {
			t.Fatalf("expected one obsolete entry, got %v", plan.files)
		}
		const replacement = "handwritten.go"
		writeCoverageFile(t, replacement, "package main\n// Handwritten code\n")
		var err error
		manual, err = os.Lstat(replacement)
		if err != nil {
			return err
		}
		return os.Rename(replacement, path)
	})
	if err == nil || !strings.Contains(err.Error(), "clean stale entry") {
		t.Errorf("generation did not report the changed stale output: %v", err)
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(manual, current) {
		t.Fatalf("publication changed the handwritten file: %v", err)
	}
	assertPublicationContent(t, path, "package main\n// Handwritten code\n")
	assertPublicationMissing(t, generationTransactionPath)
}

func TestGenKeepsAStaleEntryEditedDuringPreparation(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	path := filepath.Join("lucis", "retired", "main.gen.go")
	writeCoverageFile(t, path, publicationTestGeneratedHeader+"package main\n")
	var plan generationPlan
	if err := planStaleEntries(&plan, nil, false); err != nil {
		t.Fatal(err)
	}
	journal, err := prepareGenerationPublication(t.Context(), root, plan.files)
	if err != nil || len(journal.Entries) != 1 {
		t.Fatalf("prepare removal: %+v, %v", journal.Entries, err)
	}
	const handwritten = "package main\n// Handwritten code\n"
	if err := root.WriteFile(path, []byte(handwritten), 0600); err != nil {
		t.Fatal(err)
	}
	if err := commitGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err == nil || !strings.Contains(err.Error(), "clean stale entry") {
		t.Errorf("generation did not report the edited stale output: %v", err)
	}
	assertPublicationContent(t, path, handwritten)
	assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
}

func TestGenDoesNotRemoveStaleEntryWithoutItsBackup(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	path := filepath.Join("lucis", "retired", "main.gen.go")
	const contents = publicationTestGeneratedHeader + "package main\n"
	writeCoverageFile(t, path, contents)
	var plan generationPlan
	if err := planStaleEntries(&plan, nil, false); err != nil {
		t.Fatal(err)
	}
	journal, err := prepareGenerationPublication(t.Context(), root, plan.files)
	if err != nil || len(journal.Entries) != 1 {
		t.Fatalf("prepare removal: %+v, %v", journal.Entries, err)
	}
	entry := journal.Entries[0]
	if err := root.Remove(journal.transaction.record(entry.Backup)); err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationEntry(root, journal.transaction, entry); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removal with missing backup returned %v", err)
	}
	assertPublicationContent(t, path, contents)
}

func TestGenStaleMarkerCheckReportsAnObservationThatDisappeared(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	path := filepath.Join("lucis", "retired", "main.gen.go")
	writeCoverageFile(t, path, publicationTestGeneratedHeader+"package main\n")
	observed, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := checkStaleOutputMarker(root, path, observed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker check for a disappeared output returned %v", err)
	}
}

func TestGenFailurePreservesPublishedProject(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		error string
		block func(*testing.T)
	}{
		{"generator configuration", "mysql", func(t *testing.T) {
			t.Setenv("DATABASE_DRIVER", "mysql")
		}},
		{"schema publication", "export schema", func(t *testing.T) {
			if err := os.Remove("luxo.schema.json"); err != nil {
				t.Fatal(err)
			}
			blockCoveragePath(t, "luxo.schema.json", true)
			writeCoverageFile(t, "service/user/luxo/stale.gen.go", "// Code generated by luxo. DO NOT EDIT.\npackage luxo\n")
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			prepareCoverageGeneration(t)
			if _, err := captureCLIResponse(t, func() error { return runGen(nil, nil) }); err != nil {
				t.Fatal(err)
			}
			writeCoverageFile(t, "origin/user/main.luxo", "model SoftItem @soft @noTime { id: Int @id name: String? } api userValue(): Int { return 1 }")
			scenario.block(t)
			before := addProjectSnapshot(t)
			_, err := captureCLIResponse(t, func() error { return runGen(nil, nil) })
			if err == nil || !strings.Contains(err.Error(), scenario.error) {
				t.Fatalf("generation failed with %v, want %q", err, scenario.error)
			}
			after := addProjectSnapshot(t)
			var changed []string
			for path, want := range before {
				if after[path] != want {
					changed = append(changed, path)
				}
			}
			for path := range after {
				if _, existed := before[path]; !existed {
					changed = append(changed, path)
				}
			}
			if len(changed) != 0 {
				slices.Sort(changed)
				t.Errorf("failed generation changed published paths: %v", changed)
			}
		})
	}
}

func TestGenFirstFailureLeavesNoArtifacts(t *testing.T) {
	prepareCoverageGeneration(t)
	blockCoveragePath(t, "luxo.schema.json", true)
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runGen(nil, nil) })
	if err == nil || !strings.Contains(err.Error(), "export schema") || output != "" {
		t.Fatalf("blocked first generation = %q, %v", output, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenUpdatesProjectLinkedArtifacts(t *testing.T) {
	prepareCoverageGeneration(t)
	if _, err := captureCLIResponse(t, func() error { return runGen(nil, nil) }); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("artifact-store", 0755); err != nil {
		t.Fatal(err)
	}
	paths := []string{"luxo.schema.json", filepath.Join("service", "user", "luxo", "model.gen.go")}
	links := make([]string, len(paths))
	for index, path := range paths {
		target := filepath.Join("artifact-store", filepath.Base(path))
		link, err := filepath.Rel(filepath.Dir(path), target)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(link, path); err != nil {
			t.Fatal(err)
		}
		links[index] = link
	}
	writeCoverageFile(t, "origin/user/main.luxo", "model SoftItem @soft @noTime { id: Int @id nickname: String? } api userValue(): Int { return 1 }")
	if _, err := captureCLIResponse(t, func() error { return runGen(nil, nil) }); err != nil {
		t.Fatal(err)
	}
	for index, path := range paths {
		if got, err := os.Readlink(path); err != nil || got != links[index] {
			t.Errorf("%s link = %q, %v; want %q", path, got, err, links[index])
		}
		target := filepath.Join("artifact-store", filepath.Base(path))
		data, err := os.ReadFile(target)
		if err != nil || !strings.Contains(strings.ToLower(string(data)), "nickname") {
			t.Errorf("%s did not receive regenerated output: %v", target, err)
		}
	}
}

func TestGenerationRootIdentityChecksCapturedDirectory(t *testing.T) {
	project, other := t.TempDir(), t.TempDir()
	opened, err := os.Open(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := opened.Close(); err != nil {
			t.Error(err)
		}
	})
	captured, err := captureGenerationFileIdentity(opened)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, path string
		match      bool
	}{
		{"captured project", project, true},
		{"different directory", other, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, err := os.OpenRoot(test.path)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			err = checkGenerationRootIdentity(root, captured)
			if test.match && err != nil {
				t.Fatal(err)
			}
			if !test.match && (err == nil || !strings.Contains(err.Error(), "no longer matches")) {
				t.Fatalf("different directory was not rejected: %v", err)
			}
		})
	}
}

func TestGenerationRootIdentityPropagatesRootErrors(t *testing.T) {
	for _, scenario := range []string{"closed root", "missing relative name"} {
		t.Run(scenario, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("opened", 0700); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot("opened")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := root.Close(); err != nil {
					t.Error(err)
				}
			})
			// Root errors take precedence over comparing the captured identity.
			var captured generationFileIdentity
			var want error
			if scenario == "closed root" {
				if err := root.Close(); err != nil {
					t.Fatal(err)
				}
				_, want = root.Lstat(".")
			} else {
				t.Chdir(t.TempDir())
				_, want = os.Lstat(root.Name())
			}
			got := checkGenerationRootIdentity(root, captured)
			var expected, actual *os.PathError
			if !errors.As(want, &expected) || !errors.As(got, &actual) ||
				expected.Op != actual.Op || expected.Path != actual.Path || !errors.Is(actual.Err, expected.Err) {
				t.Fatalf("root identity changed the %s error: got %v, want %v", scenario, got, want)
			}
		})
	}
}

func TestGenerationPlanRejectsChangedProjectDirectory(t *testing.T) {
	scenarios := []string{"different cwd", "renamed directory", "replaced path", "replaced path and cwd"}
	if runtime.GOOS == "windows" {
		// Windows locks the cwd and held Root against rename; test that boundary separately.
		scenarios = scenarios[:1]
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			base := t.TempDir()
			project, moved := filepath.Join(base, "project"), filepath.Join(base, "moved")
			if err := os.Mkdir(project, 0700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(project)
			writeCoverageFile(t, "luxo.schema.json", "original schema")
			original, err := os.Lstat("luxo.schema.json")
			if err != nil {
				t.Fatal(err)
			}
			err = executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
				plan.write("luxo.schema.json", []byte("new schema"), replaceGeneratedFile, "write schema", "")
				return changeGenerationProjectDirectory(project, moved, scenario)
			})
			if err == nil || !strings.Contains(err.Error(), "generation project changed") {
				t.Fatalf("generation admitted changed project: %v", err)
			}
			expected := map[string]string{moved: "original schema"}
			if scenario == "different cwd" {
				expected[project], expected[moved] = "original schema", "unrelated schema"
			} else if scenario != "renamed directory" {
				expected[project] = "unrelated schema"
			}
			for directory, want := range expected {
				checkGenerationProjectUnchanged(t, directory, want, original)
			}
		})
	}
}

func changeGenerationProjectDirectory(project, moved, scenario string) error {
	if scenario != "different cwd" {
		if err := os.Rename(project, moved); err != nil {
			return err
		}
	}
	if scenario == "renamed directory" {
		return nil
	}
	target := project
	if scenario == "different cwd" {
		target = moved
	}
	if err := os.Mkdir(target, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(target, "luxo.schema.json"), []byte("unrelated schema"), 0600); err != nil {
		return err
	}
	if scenario != "replaced path" {
		return os.Chdir(target)
	}
	return nil
}

func checkGenerationProjectUnchanged(t *testing.T, directory, want string, original os.FileInfo) {
	t.Helper()
	path := filepath.Join(directory, "luxo.schema.json")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("generation changed %s: %q, %v", directory, data, err)
	}
	info, err := os.Lstat(path)
	if err != nil || want == "original schema" && (!os.SameFile(info, original) || info.Mode() != original.Mode()) {
		t.Fatalf("generation changed source identity in %s: %v", directory, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 || entries[0].Name() != "luxo.schema.json" {
		t.Fatalf("generation left private objects in %s: %v, %v", directory, entries, err)
	}
}

func TestGenerationPlanKeepsPreparationErrorAfterDirectoryChange(t *testing.T) {
	base := t.TempDir()
	project, other := filepath.Join(base, "project"), filepath.Join(base, "other")
	for _, directory := range []string{project, other} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	injected := errors.New("preparation stopped after cwd change")
	err := executeGenerationPlan(t.Context(), func(*generationPlan) error {
		if err := os.Chdir(other); err != nil {
			t.Fatal(err)
		}
		return injected
	})
	if !errors.Is(err, injected) || strings.Contains(err.Error(), "generation project changed") {
		t.Fatalf("preparation error changed: %v", err)
	}
	for _, directory := range []string{project, other} {
		entries, err := os.ReadDir(directory)
		if err != nil || len(entries) != 0 {
			t.Fatalf("failed preparation changed %s: %v, %v", directory, entries, err)
		}
	}
}
