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

func TestGenMixedPublicationKeepsUnchangedFile(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	before, err := os.Lstat(ops[0].path)
	if err != nil {
		t.Fatal(err)
	}
	if err := withGenerationProject(t.Context(), func(root *os.Root) error {
		return publishGeneratedFilesAtRoot(t.Context(), root, ops)
	}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(ops[0].path)
	if err != nil || !sameGenerationOutputObservation(before, after) {
		t.Errorf("mixed publication rewrote the unchanged output: %v", err)
	}
	assertPublicationContent(t, ops[0].path, retainedSchemaData)
	assertPublicationContent(t, changed, "new model")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenMixedPublicationRepublishesWhenSchemaContractChanges(t *testing.T) {
	for _, changed := range []string{"luxo.schema.json", "luxo.lock"} {
		t.Run(changed, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			model := filepath.FromSlash("service/user/luxo/model.gen.go")
			ops := []generationFile{
				{path: model, data: []byte("same model"), action: replaceGeneratedFile},
				{path: "luxo.schema.json", data: []byte("old schema"), action: replaceGeneratedFile},
				{path: "luxo.lock", data: []byte("old lock"), action: replaceGeneratedFile},
			}
			for i := range ops {
				writeCoverageFile(t, ops[i].path, string(ops[i].data))
				if ops[i].path == changed {
					copy(ops[i].data, "new")
				}
			}
			before, err := os.Lstat(model)
			if err != nil {
				t.Fatal(err)
			}
			if err := withGenerationProject(t.Context(), func(root *os.Root) error {
				return publishGeneratedFilesAtRoot(t.Context(), root, ops)
			}); err != nil {
				t.Fatal(err)
			}
			after, err := os.Lstat(model)
			if err != nil || os.SameFile(before, after) {
				t.Errorf("same-size schema contract change did not republish the model: %v", err)
			}
			for _, op := range ops {
				assertPublicationContent(t, op.path, string(op.data))
			}
			assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenMixedPublicationRollsBackWhenRetainedContentsChange(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	err := commitMixedGenerationAfterExternalChange(t, ops, changed, func() {
		alterRetainedGenerationBytes(t, ops[0].path)
	})
	if !errors.Is(err, errGenerationRetainedOutputChanged) {
		t.Errorf("mixed publication accepted changed retained contents: %v", err)
	}
	assertPublicationContent(t, changed, "old model")
	assertPublicationContent(t, ops[0].path, "SCHEMA BYTES")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenMixedPublicationRollsBackWhenRetainedLinkChanges(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	const target = "original-schema.json"
	if err := os.Rename(ops[0].path, target); err != nil {
		t.Fatal(err)
	}
	makePublicationSymlink(t, target, ops[0].path)
	err := commitMixedGenerationAfterExternalChange(t, ops, changed, func() {
		changeRetainedGenerationLink(t, ops[0].path)
	})
	if err == nil || !strings.Contains(err.Error(), "destination changed since preparation") {
		t.Errorf("mixed publication accepted a redirected retained target: %v", err)
	}
	if link, err := os.Readlink(ops[0].path); err != nil || link != "second-schema.json" {
		t.Errorf("rollback changed the external link: %q, %v", link, err)
	}
	assertPublicationContent(t, target, retainedSchemaData)
	assertPublicationContent(t, ops[0].path, retainedSchemaData)
	assertPublicationContent(t, changed, "old model")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenMixedPublicationRollsBackWhenLockChanges(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	err := commitMixedGenerationAfterExternalChange(t, ops, changed, func() {
		writeCoverageFile(t, "luxo.lock", "external lock")
	})
	if err == nil || !strings.Contains(err.Error(), "unchanged lock file changed during generation") {
		t.Errorf("mixed publication accepted a changed lock: %v", err)
	}
	assertPublicationContent(t, changed, "old model")
	assertPublicationContent(t, ops[0].path, retainedSchemaData)
	assertPublicationContent(t, "luxo.lock", "external lock")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenMixedPublicationReportsContractObservationErrors(t *testing.T) {
	for _, fault := range []struct {
		name string
		want error
	}{
		{name: "cancelled", want: context.Canceled},
		{name: "schema disappeared", want: os.ErrNotExist},
	} {
		t.Run(fault.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			ops, changed := prepareMixedRetainedGeneration(t)
			root := openPublicationTestRoot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checkpoint := &cliTestCheckpoint{Context: ctx, at: len(ops) + 2, reached: func() {
				if fault.want == context.Canceled {
					cancel()
				} else if err := root.Remove("luxo.schema.json"); err != nil {
					t.Fatal(err)
				}
			}}
			if _, err := prepareGenerationPublication(checkpoint, root, ops); !errors.Is(err, fault.want) {
				t.Errorf("schema check = %v, want %v", err, fault.want)
			}
			assertPublicationContent(t, changed, "old model")
			assertPublicationContent(t, "luxo.lock", "unchanged lock")
			assertPublicationMissing(t, generationTransactionPath)
		})
	}
}

func TestGenMixedPublicationPreservesRetainedWriteError(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	path := filepath.FromSlash("lucis/post/main.gen.go")
	writeCoverageFile(t, path, "unchanged entry")
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	if file, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		t.Skip("filesystem permits writing a read-only file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	ops = append(ops, generationFile{path: path, data: []byte("unchanged entry"), action: replaceGeneratedFile})
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		return publishGeneratedFilesAtRoot(t.Context(), root, ops)
	})
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), path) {
		t.Errorf("mixed publication hid retained write failure: %v", err)
	}
	assertPublicationContent(t, changed, "old model")
	assertPublicationContent(t, path, "unchanged entry")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenMixedPublicationCancelsBeforeRetainedRevalidation(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, ops)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checkpoint := &cliTestCheckpoint{Context: ctx, at: len(journal.Entries) + 2, reached: func() {
		assertPublicationContent(t, changed, "new model")
		cancel()
	}}
	if err := commitGenerationPublication(checkpoint, root, journal, applyGenerationEntry); !errors.Is(err, context.Canceled) {
		t.Errorf("mixed publication ignored cancellation: %v", err)
	}
	assertPublicationContent(t, changed, "old model")
	assertPublicationContent(t, ops[0].path, retainedSchemaData)
	assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
}

func TestGenMixedPublicationRecoveryLeavesRetainedInodeUntouched(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, ops)
	if err != nil {
		t.Fatal(err)
	}
	if len(journal.Entries) != 1 || journal.Entries[0].Path != changed {
		t.Fatalf("durable publication must contain just the changed output: %+v", journal.Entries)
	}
	if err := applyGenerationEntry(root, journal.transaction, journal.Entries[0]); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, changed, "new model")
	alterRetainedGenerationBytes(t, ops[0].path)
	edited, err := root.Lstat(ops[0].path)
	if err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	recovered, err := root.Lstat(ops[0].path)
	if err != nil || !os.SameFile(edited, recovered) {
		t.Fatalf("recovery replaced the retained schema: %v", err)
	}
	assertPublicationContent(t, changed, "old model")
	assertPublicationContent(t, ops[0].path, "SCHEMA BYTES")
	assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
}

func TestGenMixedPublicationReplacesSpecialModeTarget(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops, changed := prepareMixedRetainedGeneration(t)
	path := filepath.FromSlash("lucis/post/main.gen.go")
	writeCoverageFile(t, path, "unchanged entry")
	ops = append(ops, generationFile{path: path, data: []byte("unchanged entry"), action: replaceGeneratedFile})
	if err := os.Chmod(path, 0600|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.Mode()&os.ModeSticky == 0 {
		t.Skip("the filesystem does not preserve the sticky bit on regular files")
	}
	if err := withGenerationProject(t.Context(), func(root *os.Root) error {
		return publishGeneratedFilesAtRoot(t.Context(), root, ops)
	}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(path)
	if err != nil || os.SameFile(before, after) {
		t.Errorf("mixed publication kept the original special-mode file: %v", err)
	}
	assertPublicationContent(t, path, "unchanged entry")
	assertPublicationContent(t, changed, "new model")
}

func commitMixedGenerationAfterExternalChange(t *testing.T, ops []generationFile, changed string, mutate func()) error {
	t.Helper()
	return withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareGenerationPublication(t.Context(), root, ops)
		if err != nil {
			return err
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			if entry.Path == changed {
				mutate()
			}
			return nil
		})
	})
}

func prepareMixedRetainedGeneration(t *testing.T) ([]generationFile, string) {
	t.Helper()
	const retained = "luxo.schema.json"
	changed := filepath.FromSlash("service/user/luxo/model.gen.go")
	writeCoverageFile(t, retained, retainedSchemaData)
	writeCoverageFile(t, changed, "old model")
	writeCoverageFile(t, "luxo.lock", "unchanged lock")
	return []generationFile{
		{path: retained, data: []byte(retainedSchemaData), action: replaceGeneratedFile},
		{path: changed, data: []byte("new model"), action: replaceGeneratedFile},
		{path: "luxo.lock", data: []byte("unchanged lock"), action: replaceGeneratedFile},
	}, changed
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
