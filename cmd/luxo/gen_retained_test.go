package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const retainedSchemaData = "schema bytes"

func prepareRetainedGenerationTest(t *testing.T, linked bool) ([]generationFile, string) {
	t.Helper()
	t.Chdir(t.TempDir())
	const source = "luxo.schema.json"
	target := source
	if linked {
		target = "first-schema.json"
		if err := os.Symlink(target, source); err != nil {
			t.Fatal(err)
		}
	}
	writeCoverageFile(t, target, retainedSchemaData)
	return []generationFile{{path: source, data: []byte(retainedSchemaData), action: replaceGeneratedFile}}, target
}

func TestGenRetainedPlanHonorsCancellation(t *testing.T) {
	for _, phase := range []struct {
		name  string
		check int
	}{
		{"before comparison", 2},
		{"before file sync", 3},
		{"before parent sync", 4},
		{"before final check", 5},
		{"before reporting success", 6},
	} {
		t.Run(phase.name, func(t *testing.T) {
			ops, _ := prepareRetainedGenerationTest(t, false)
			before := addProjectSnapshot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checkpoint := &cliTestCheckpoint{Context: ctx, at: phase.check, reached: cancel}
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				return publishGeneratedFilesAtRoot(checkpoint, root, ops)
			})
			if !errors.Is(err, context.Canceled) || checkpoint.checks != phase.check {
				t.Fatalf("cancellation at check %d: got %d checks, %v", phase.check, checkpoint.checks, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestGenRetainedPlanDoesNotTreatEmptyInspectionAsACommit(t *testing.T) {
	prepareRetainedGenerationTest(t, false)
	root := openPublicationTestRoot(t)
	if retained, err := retainCurrentGenerationOutputs(t.Context(), root, nil, nil); err != nil || retained {
		t.Fatalf("empty inspection reported a completed publication: %v, %v", retained, err)
	}
}

func TestGenRetainedPlanReportsComparisonOpenError(t *testing.T) {
	ops, _ := prepareRetainedGenerationTest(t, false)
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := inspectGenerationOperations(t.Context(), root, ops, nil, "")
	closeErr := root.Close()
	if err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}
	if retained, err := retainCurrentGenerationOutputs(t.Context(), root, ops, plan); retained || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("comparison masked closed rooted handle: %v, %v", retained, err)
	}
}

func TestGenRetainedPlanRechecksImmediatelyBeforeSuccess(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		check  int
		linked bool
		change func(t *testing.T, path string)
	}{
		{"writable metadata", 3, false, changeRetainedGenerationSize},
		{"final identity", 5, false, replaceRetainedGenerationInode},
		{"final contents", 5, false, alterRetainedGenerationBytes},
		{"final route", 5, true, changeRetainedGenerationLink},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ops, path := prepareRetainedGenerationTest(t, scenario.linked)
			checkpoint := &cliTestCheckpoint{
				Context: t.Context(), at: scenario.check, reached: func() { scenario.change(t, path) },
			}
			err := withGenerationProject(t.Context(), func(root *os.Root) error {
				return publishGeneratedFilesAtRoot(checkpoint, root, ops)
			})
			if scenario.linked {
				if err == nil || !strings.Contains(err.Error(), "destination changed since preparation") {
					t.Fatalf("changed path routing reported success: %v", err)
				}
				assertPublicationContent(t, path, retainedSchemaData)
				assertPublicationContent(t, "second-schema.json", retainedSchemaData)
			} else if !errors.Is(err, errGenerationRetainedOutputChanged) {
				t.Fatalf("changed output reported success: %v", err)
			}
			assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenRetainedPlanFallsBackWhenOnlyWritingIsAllowed(t *testing.T) {
	prepareDeployProject(t, "example.com/generation-repeat")
	runGenerationForRetentionTest(t)
	path := filepath.Join("service", "user", "luxo", "model.gen.go")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0200); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Error(err)
		}
	}()
	if fd, err := os.Open(path); err == nil {
		if err := fd.Close(); err != nil {
			t.Fatal(err)
		}
		t.Skip("filesystem permits reading a write-only file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	runGenerationForRetentionTest(t)
	current, err := os.Stat(path)
	if err != nil || os.SameFile(before, current) || current.Mode() != before.Mode() {
		t.Fatalf("write-only target was not published with its original mode: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, path, string(original))
}

func changeRetainedGenerationSize(t *testing.T, path string) {
	t.Helper()
	writeCoverageFile(t, path, "a different number of bytes")
}

func replaceRetainedGenerationInode(t *testing.T, path string) {
	t.Helper()
	writeCoverageFile(t, "another-inode", retainedSchemaData)
	if err := os.Rename("another-inode", path); err != nil {
		t.Fatal(err)
	}
}

func alterRetainedGenerationBytes(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, path, "SCHEMA BYTES")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func changeRetainedGenerationLink(t *testing.T, _ string) {
	t.Helper()
	writeCoverageFile(t, "second-schema.json", retainedSchemaData)
	if err := os.Remove("luxo.schema.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("second-schema.json", "luxo.schema.json"); err != nil {
		t.Fatal(err)
	}
}
