//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestGenCheckReportsRemovedProject(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}
	if err := checkGeneratedFiles(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed project: %v", err)
	}
}

func TestGenerationGuardCannotStageInReadOnlyProject(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("project permission changes do not restrict root")
	}
	project := t.TempDir()
	t.Chdir(project)
	if err := os.Chmod(project, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(project, 0700); err != nil {
			t.Error(err)
		}
	})
	err := withGenerationPublication(t.Context(), func() error {
		t.Fatal("publication began without acquiring a project guard")
		return nil
	})
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "lock generation project") {
		t.Fatalf("read-only project returned %v", err)
	}
	if entries, err := os.ReadDir(project); err != nil || len(entries) != 0 {
		t.Fatalf("denied guard publication left files %v, error %v", entries, err)
	}
}

func TestGenerationGuardKeepsConcurrentWinner(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	if _, err := root.Lstat(generationGuardPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new project guard already exists: %v", err)
	}
	guard, retry, err := openGenerationGuard(root)
	if err != nil {
		t.Fatal(err)
	}
	if retry || guard == nil {
		t.Fatal("guard was not acquired after publishing it")
	}
	defer guard.Close()
	// A second publisher may still be acting on the earlier absent path.
	if err := publishGenerationGuard(root); err != nil {
		t.Fatal(err)
	}
	if same, err := generationGuardCurrent(root, guard); !same || err != nil {
		t.Fatalf("second publisher replaced the first guard: %v, %v", same, err)
	}
	if entries, err := fs.ReadDir(root.FS(), "."); err != nil || len(entries) != 1 || entries[0].Name() != generationGuardPath {
		t.Fatalf("guard staging did not clean up: %v, %v", entries, err)
	}
}

func TestGenerationGuardReturnsTheMissingProjectError(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checkpoint := &cliTestCheckpoint{Context: ctx, at: 2, reached: cancel}
	guard, err := acquireGenerationGuard(checkpoint, root)
	if guard != nil {
		guard.Close()
	}
	if !errors.Is(err, os.ErrNotExist) || checkpoint.checks != 1 {
		t.Fatalf("missing project returned %v after %d attempts", err, checkpoint.checks)
	}
}

func TestGenerationGuardRejectsDeniedLookup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("project permission changes do not restrict root")
	}
	project := t.TempDir()
	t.Chdir(project)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, generationGuardPath, generationGuardMarker)
	before := addProjectSnapshot(t)
	if err := os.Chmod(project, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(project, 0700) })
	guard, err := acquireGenerationGuard(t.Context(), root)
	if guard != nil {
		guard.Close()
	}
	if !errors.Is(err, os.ErrPermission) || guard != nil {
		t.Fatalf("guard lookup without project search permission returned %v, %v", guard, err)
	}
	if err := os.Chmod(project, 0700); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPreparationRejectsInvalidDestinationsBeforeStaging(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, "luxo.schema.json", "old schema")
	before := addProjectSnapshot(t)
	operation := generationFile{path: "luxo.schema.json", action: replaceGeneratedFile, data: []byte("new schema")}
	_, err := prepareGenerationPublication(t.Context(), root, []generationFile{operation, operation})
	if err == nil || !strings.Contains(err.Error(), "duplicate generation operation") {
		t.Fatalf("duplicate generation accepted: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPreparationHonorsCancellationAfterInspection(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	operation := generationFile{path: "luxo.schema.json", action: replaceGeneratedFile, data: []byte("schema")}
	operations := []generationFile{operation}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	plan, err := inspectGenerationOperations(ctx, root, operations, nil, "")
	if err != nil || len(plan) != 1 {
		t.Fatalf("generation inspection = %v, %v", plan, err)
	}
	cancel()
	if _, err := prepareGenerationPublication(ctx, root, operations); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled generation inspection returned %v", err)
	}
	if _, err, retry := prepareInspectedGenerationAttempt(ctx, root, operations, plan, "", nil, true); !errors.Is(err, context.Canceled) || retry {
		t.Fatalf("canceled generation returned %v, retry %v", err, retry)
	}
	assertPublicationMissing(t, generationTransactionPath, operation.path)
}

func TestGenerationRecoveryPreservesLegacyUnverifiedStage(t *testing.T) {
	for _, kind := range []string{"regular", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			root := openPublicationTestRoot(t)
			const output = "luxo.schema.json"
			journal, _ := planPublicationTest(t, root, []generationFile{{path: output, action: replaceGeneratedFile}})
			writeLegacyStageJournal(t, root, journal)
			stage := journal.Entries[0].Stage
			// An interrupted format-2 writer could link another inode after checking
			// its stage pathname and before verifying the new private link.
			if kind == "symlink" {
				writeCoverageFile(t, "user-source", "user data")
				if err := root.Symlink("user-source", stage); err != nil {
					t.Fatal(err)
				}
			} else {
				writeCoverageFile(t, stage, "user data")
			}
			before := addProjectSnapshot(t, journal.transaction.path, generationTransactionPath)
			for name := range before {
				if strings.HasPrefix(name, journal.transaction.path) {
					delete(before, name)
				}
			}
			if err := root.Link(stage, journal.transaction.record(stage)); err != nil {
				t.Fatal(err)
			}
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatalf("next generation failed to recover the private alias: %v", err)
			}
			assertAddProjectSnapshot(t, before)
			assertPublicationMissing(t, output, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenerationRecoveryRollsBackLegacyPreparedNewFile(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	const output = "luxo.schema.json"
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: output, action: replaceGeneratedFile, data: []byte("new schema"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyStageJournal(t, root, journal)
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, output, "new schema")
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, output, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func writeLegacyStageJournal(t *testing.T, root *os.Root, journal generationJournal) {
	t.Helper()
	journal.Format = legacyGenerationFormat
	data, err := marshalGenerationJournal(journal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveGenerationRecord(root, journal.transaction, generationJournalName, data); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationRecoversPendingStageWithoutRemovingExternalFile(t *testing.T) {
	for _, kind := range []string{"regular", "symlink", "promoted", "sole link"} {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			root := openPublicationTestRoot(t)
			const output = "luxo.schema.json"
			journal, _ := planPublicationTest(t, root, []generationFile{{path: output, action: replaceGeneratedFile}})
			entry := journal.Entries[0]
			pending := journal.transaction.record(generationPendingLinkName)
			preparePendingStageFixture(t, root, journal.transaction, entry, kind, pending)
			before := addProjectSnapshot(t)
			err := withGenerationPublication(t.Context(), func() error { return nil })
			if kind == "sole link" {
				if err == nil || !strings.Contains(err.Error(), "cannot verify another link") {
					t.Fatalf("pending stage could have been the user's last link: %v", err)
				}
				assertAddProjectSnapshot(t, before)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "regular":
				assertPublicationContent(t, entry.Stage, "external bytes")
			case "symlink":
				if target, err := root.Readlink(entry.Stage); err != nil || target != "user-file" {
					t.Fatalf("external symlink was lost: %q, %v", target, err)
				}
				assertPublicationContent(t, "user-file", "external bytes")
			case "promoted":
				assertPublicationMissing(t, entry.Stage)
			}
			assertPublicationMissing(t, output, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func preparePendingStageFixture(t *testing.T, root *os.Root, transaction *generationTransaction, entry generationEntry, kind, pending string) {
	t.Helper()
	if kind == "symlink" {
		writeCoverageFile(t, "user-file", "external bytes")
		if err := root.Symlink("user-file", entry.Stage); err != nil {
			t.Fatal(err)
		}
	} else {
		writeCoverageFile(t, entry.Stage, "external bytes")
	}
	if err := root.Link(entry.Stage, pending); err != nil {
		t.Fatal(err)
	}
	if kind == "promoted" {
		if err := root.Link(pending, transaction.record(entry.Stage)); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "sole link" || kind == "promoted" {
		if err := root.Remove(entry.Stage); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerationPreparationPreservesExternalDestination(t *testing.T) {
	for _, name := range []string{"other inode", "symlink"} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			root := openPublicationTestRoot(t)
			const output = "luxo.schema.json"
			writeCoverageFile(t, output, "validated schema")
			operation := generationFile{path: output, action: replaceGeneratedFile, data: []byte("proposed schema")}
			operations := []generationFile{operation}
			plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
			if err != nil || len(plan) != 1 {
				t.Fatalf("generation inspection = %v, %v", plan, err)
			}
			if err := root.Rename(output, "saved.json"); err != nil {
				t.Fatal(err)
			}
			want := "generation destination changed while backing up"
			if name == "symlink" {
				if err := root.Symlink("saved.json", output); err != nil {
					t.Fatal(err)
				}
				want = "generation recovery anchor"
			} else {
				writeCoverageFile(t, output, "external schema")
			}
			before := addProjectSnapshot(t)
			_, err, retry := prepareInspectedGenerationAttempt(t.Context(), root, operations, plan, "", nil, true)
			if err == nil || !strings.Contains(err.Error(), want) || retry {
				t.Fatalf("generation with external %s returned %v, retry %v", name, err, retry)
			}
			assertAddProjectSnapshot(t, before)
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatalf("later generation could not recover: %v", err)
			}
		})
	}
}

func TestGenerationRollsBackWhenRetainedLockRedirectsOutsideProject(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "other.lock")
	writeCoverageFile(t, outside, "external data")
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	operations := publicationTestOperations(t)
	operations[0].data = []byte("old lock")
	before := addProjectSnapshot(t)
	applied := false
	err := withGenerationPublication(t.Context(), func() error {
		journal, err := prepareGenerationPublication(t.Context(), root, operations)
		if err != nil {
			return err
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil || applied {
				return err
			}
			applied = true
			if err := root.Rename("luxo.lock", "previous.lock"); err != nil {
				return err
			}
			return os.Symlink(outside, "luxo.lock")
		})
	})
	if !applied || err == nil || !strings.Contains(err.Error(), "luxo.lock") {
		t.Fatalf("generation accepted a redirected lock: %v", err)
	}
	before["previous.lock"] = before["luxo.lock"]
	before["luxo.lock"] = "symlink:" + outside
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, outside, "external data")
}

func TestGenerationRecoversInterruptedBackupBeforeJournal(t *testing.T) {
	for _, name := range []string{"rejected backup", "unrecognized name", "noncanonical backup name", "non-numeric backup name",
		"has prepared marker", "backup is a directory", "contains unrelated record", "standalone link", "last remaining link"} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			root := openPublicationTestRoot(t)
			writeCoverageFile(t, "user-owned.txt", "user data")
			if err := root.Symlink("user-owned.txt", "luxo.schema.json"); err != nil {
				t.Fatal(err)
			}
			original := addProjectSnapshot(t)
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			stageInterruptedGenerationBackup(t, root, transaction, name)
			interrupted := addProjectSnapshot(t)
			err = withGenerationPublication(t.Context(), func() error { return nil })
			if name == "rejected backup" {
				if err != nil {
					t.Fatalf("generation could not recover an unpublished backup: %v", err)
				}
				assertAddProjectSnapshot(t, original)
				return
			}
			if err == nil || !strings.Contains(err.Error(), "recover generation publication") {
				t.Fatalf("generation accepted unexpected private state: %v", err)
			}
			assertAddProjectSnapshot(t, interrupted)
		})
	}
}

func stageInterruptedGenerationBackup(t *testing.T, root *os.Root, transaction *generationTransaction, name string) {
	t.Helper()
	backup := transaction.record("old-0")
	switch name {
	case "backup is a directory":
		if err := root.Mkdir(backup, 0700); err != nil {
			t.Fatal(err)
		}
		return
	case "unrecognized name":
		backup = transaction.record("user-link")
	case "noncanonical backup name":
		backup = transaction.record("old-00")
	case "non-numeric backup name":
		backup = transaction.record("old-notes")
	case "has prepared marker":
		if err := saveGenerationRecord(root, transaction, generationPreparedName, []byte(generationPhaseMarker)); err != nil {
			t.Fatal(err)
		}
	case "contains unrelated record":
		writeCoverageFile(t, transaction.record("notes"), "unexpected private contents")
	case "standalone link":
		if err := root.Symlink("user-owned.txt", backup); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := root.Link("luxo.schema.json", backup); err != nil {
		t.Fatal(err)
	}
	if name == "last remaining link" {
		if err := root.Remove("luxo.schema.json"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerationKeepsCloseErrorsOnInvalidRecoveryRecord(t *testing.T) {
	record := &unexpectedGenerationRecord{}
	if got := soleUnexpectedGenerationRecord(errors.Join(nil, errors.Join(record, nil))); got != record {
		t.Fatal("a lone record error should still support cleanup")
	}
	for _, err := range []error{os.ErrPermission, errors.Join(record, os.ErrPermission),
		errors.Join(errors.Join(record, os.ErrPermission))} {
		if got := soleUnexpectedGenerationRecord(err); got != nil {
			t.Fatal("cleanup would suppress the unrelated filesystem error")
		}
	}
}

func TestGenerationRecoversUnpublishedPipeBackup(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	const pipe = "luxo.schema.json"
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	original, err := root.Lstat(pipe)
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Link(pipe, transaction.record("old-0")); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	current, err := root.Lstat(pipe)
	if err != nil || !os.SameFile(original, current) || current.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("recovery changed the user pipe: %v, %v", current, err)
	}
	assertPublicationMissing(t, transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenPreservesUnreadableStaleEntry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-zero directory entry")
	}
	prepareCoverageGeneration(t)
	const stale = "lucis/stale/main.gen.go"
	writeCoverageFile(t, stale, "// Code generated by luxo. DO NOT EDIT.\npackage main\n")
	before := addProjectSnapshot(t)
	if err := os.Chmod(stale, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stale, 0600) })
	if _, err := captureCLIResponse(t, func() error { return runGen(nil, nil) }); !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), filepath.FromSlash(stale)) {
		t.Fatalf("generation accepted an unreadable stale entry: %v", err)
	}
	if err := os.Chmod(stale, 0600); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}
