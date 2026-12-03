//go:build darwin || linux

package main

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestGenerationPublicationRetriesUnreadableActiveMarker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("marker permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := publicationTestOperations(t)
	before := addProjectSnapshot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, operations)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationEntry(root, journal.transaction, journal.Entries[0]); err != nil {
		t.Fatal(err)
	}
	original, err := root.Lstat(generationTransactionPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Chmod(generationTransactionPath, 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	if err := root.Chmod(generationTransactionPath, 0000); err != nil {
		t.Fatal(err)
	}
	err = withGenerationPublication(t.Context(), func() error {
		t.Error("generation proceeded before the active marker could be read")
		return nil
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("recovery with unreadable active marker = %v, want permission denied", err)
	}
	current, err := root.Lstat(generationTransactionPath)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("failed recovery lost the active marker: %v", err)
	}
	assertPublicationContent(t, "service/user/luxo/model.gen.go", "new model")
	if err := root.Chmod(generationTransactionPath, 0600); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
		assertPublicationContent(t, "service/user/luxo/model.gen.go", "old model")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRetriesDirectoryCleanupAfterPermissionFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const parent = "lucis"
	if err := root.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	path := filepath.Join(parent, "probe", "main.gen.go")
	journal, _ := planPublicationTest(t, root, []generationFile{{path: path, data: []byte("entry"), action: replaceGeneratedFile}})
	if len(journal.Directories) != 1 {
		t.Fatalf("expected one planned directory, got %v", journal.Directories)
	}
	directory := journal.Directories[0]
	if err := createGenerationDirectory(root, journal.transaction, directory); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat(directory.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Chmod(parent, 0700); err != nil {
			t.Error(err)
		}
	})
	// Removing the child requires write permission on its parent. Its own
	// contents remain accessible while this permission is unavailable.
	if err := root.Chmod(parent, 0500); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation proceeded before directory cleanup finished")
		return nil
	}); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("recovery with read-only parent = %v, want permission denied", err)
	}
	current, err := root.Lstat(directory.Path)
	if err != nil || !os.SameFile(info, current) {
		t.Fatalf("failed recovery lost the original directory: %v", err)
	}
	if err := root.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		assertPublicationMissing(t, directory.Path, generationTransactionPath)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationConfirmsInstalledCommitAfterSyncFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, publicationTestOperations(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	if err := installGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	path := journal.transaction.path
	t.Cleanup(func() {
		if err := root.Chmod(path, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	if err := root.Chmod(path, 0300); err != nil {
		t.Fatal(err)
	}
	err = finishCommittedGeneration(root, journal)
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "generation commit confirmation pending") {
		t.Fatalf("commit confirmation error = %v, want pending confirmation with permission cause", err)
	}
	assertPublicationContent(t, "luxo.lock", "new lock")
	if err := root.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationCommitted(t)
	assertPublicationMissing(t, path)
}

func TestGenerationPublicationRetriesDirectorySyncAfterRestoringFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const destination = "luxo.schema.json"
	writeCoverageFile(t, destination, "old schema")
	writeCoverageFile(t, "notes.txt", "keep")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: destination, data: []byte("new schema"), action: replaceGeneratedFile,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(root.Name(), 0700); err != nil {
			t.Error(err)
		}
	})
	if err := root.Chmod(".", 0300); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := restoreGenerationPublication(root)
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("retry %d = %v, want pending directory sync", attempt, err)
		}
		assertPublicationContent(t, destination, "old schema")
		assertPublicationContent(t, "notes.txt", "keep")
		assertPublicationContent(t, generationTransactionPath, journal.transaction.marker())
		assertPublicationContent(t, journal.transaction.record(generationPreparedName), generationPhaseMarker)
		assertPublicationMissing(t, journal.transaction.record(generationRollbackName))
	}
	if err := root.Chmod(".", 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, destination, "old schema")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationRetriesDirectorySyncAfterRemovingWitness(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: "service/user/luxo/model.gen.go", data: []byte("new model"), action: replaceGeneratedFile,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	if err := installGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	if len(journal.Directories) == 0 {
		t.Fatal("generation did not plan any directories")
	}
	directory := journal.Directories[len(journal.Directories)-1]
	userFile := filepath.Join(directory.Path, "notes.txt")
	writeCoverageFile(t, userFile, "keep")
	injected := errors.New("directory sync failed")
	failSync := func(_ *os.Root, path string) error {
		if path != directory.Path {
			t.Errorf("synced %q, want %q", path, directory.Path)
		}
		return injected
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := finishGenerationDirectory(root, journal.transaction, directory, false, failSync)
		if !errors.Is(err, injected) {
			t.Fatalf("retry %d = %v, want pending directory sync", attempt, err)
		}
		assertPublicationMissing(t, filepath.Join(directory.Path, directory.Witness))
		assertPublicationContent(t, userFile, "keep")
	}
	if err := finishGenerationDirectory(root, journal.transaction, directory, false, syncGenerationDirectory); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(journal.transaction.record(directory.Witness)); err != nil {
		t.Fatal(err)
	}
	if err := finishGenerationDirectory(root, journal.transaction, directory, false, failSync); err != nil {
		t.Fatalf("retry after witness cleanup = %v", err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "service/user/luxo/model.gen.go", "new model")
	assertPublicationContent(t, userFile, "keep")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationKeepsRecoveryPointerOnDetachSyncFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const destination = "luxo.schema.json"
	writeCoverageFile(t, destination, "old schema")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: destination, data: []byte("new schema"), action: replaceGeneratedFile,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	if err := installGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(root.Name(), 0700); err != nil {
			t.Error(err)
		}
	})
	if err := root.Chmod(".", 0300); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("detach sync failure = %v, want permission denial", err)
	}
	assertPublicationContent(t, destination, "new schema")
	if _, err := root.Lstat(generationTransactionPath); err != nil {
		t.Errorf("detached recovery pointer while sync failed: %v", err)
	}
	if err := root.Chmod(".", 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, destination, "new schema")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationRetriesPrivateCleanupAfterPermissionFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	for _, phase := range []string{generationCommitName, generationRollbackName} {
		t.Run(phase, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			const target = "luxo.schema.json"
			writeCoverageFile(t, target, "old schema")
			journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
				path: target, data: []byte("new schema"), action: replaceGeneratedFile,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
				t.Fatal(err)
			}
			want := "new schema"
			if phase == generationRollbackName {
				if err := rollbackGenerationPublication(root, journal); err != nil {
					t.Fatal(err)
				}
				want = "old schema"
			}
			transaction := journal.transaction
			if err := saveGenerationRecord(root, transaction, phase, []byte(generationPhaseMarker)); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := root.Chmod(transaction.path, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Error(err)
				}
			}()
			if err := root.Chmod(transaction.path, 0500); err != nil {
				t.Fatal(err)
			}
			if err := restoreGenerationPublication(root); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("private cleanup error = %v, want permission denied", err)
			}
			assertPublicationContent(t, target, want)
			active, err := root.Lstat(generationTransactionPath)
			if err != nil || !sameGenerationPath(active, transaction.owner) {
				t.Errorf("private cleanup lost its recovery pointer: %v", err)
			}
			if err := root.Chmod(transaction.path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := restoreGenerationPublication(root); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, target, want)
			assertPublicationMissing(t, transaction.path, generationTransactionPath)
		})
	}
}

func TestGenerationPublicationResumesPrivateCleanupAfterSyncError(t *testing.T) {
	for _, failed := range []string{"journal removal", "private record removal"} {
		t.Run(failed, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			const destination = "luxo.schema.json"
			writeCoverageFile(t, destination, "old schema")
			journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
				path: destination, data: []byte("new schema"), action: replaceGeneratedFile,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
				t.Fatal(err)
			}
			transaction := journal.transaction
			if err := saveGenerationRecord(root, transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
				t.Fatal(err)
			}
			if err := finishCommittedGenerationNames(root, journal, syncGenerationDirectory); err != nil {
				t.Fatal(err)
			}
			injected := errors.New("private directory fsync failed")
			var barriers []string
			err = pruneGenerationTransaction(root, transaction, func(root *os.Root, path string) error {
				if path != "." {
					t.Fatalf("synced %q, want current directory", path)
				}
				assertPublicationMissing(t, transaction.record(generationJournalName))
				assertPublicationContent(t, generationTransactionPath, transaction.marker())
				barrier := "journal removal"
				if len(barriers) == 0 {
					assertPublicationContent(t, transaction.record(generationCommitName), generationPhaseMarker)
				} else {
					barrier = "private record removal"
					assertPublicationMissing(t, transaction.record(generationCommitName), transaction.record(journal.Entries[0].Backup))
				}
				barriers = append(barriers, barrier)
				if barrier == failed {
					return injected
				}
				return syncGenerationDirectory(root, path)
			})
			if !errors.Is(err, injected) || len(barriers) == 0 || barriers[len(barriers)-1] != failed {
				t.Fatalf("private cleanup barriers = %v, error = %v", barriers, err)
			}
			if err := restoreGenerationPublication(root); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, destination, "new schema")
			assertPublicationMissing(t, transaction.path, generationTransactionPath)
		})
	}
}

func TestGenerationPublicationRestoresPointerAfterFsyncError(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const destination = "luxo.schema.json"
	writeCoverageFile(t, destination, "old schema")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: destination, data: []byte("new schema"), action: replaceGeneratedFile,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	if err := installGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	if err := finishCommittedGenerationNames(root, journal, syncGenerationDirectory); err != nil {
		t.Fatal(err)
	}
	if err := pruneGenerationTransaction(root, journal.transaction, syncGenerationDirectory); err != nil {
		t.Fatal(err)
	}

	injected := errors.New("project directory fsync failed")
	calls := 0
	detached, err := detachGenerationTransaction(root, journal.transaction, func(directory *os.File) error {
		calls++
		if calls == 1 {
			assertPublicationMissing(t, generationTransactionPath)
			return injected
		}
		assertPublicationContent(t, generationTransactionPath, journal.transaction.marker())
		return directory.Sync()
	})
	if detached || !errors.Is(err, injected) || calls != 2 {
		t.Fatalf("detach after failed fsync = detached %t, %v, %d syncs", detached, err, calls)
	}
	assertPublicationContent(t, generationTransactionPath, journal.transaction.marker())
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, destination, "new schema")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationSyncsCommittedStageAndWitnessTogether(t *testing.T) {
	for _, name := range []string{"complete", "retry after sync error", "foreign stage"} {
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			path := filepath.FromSlash("service/user/luxo/model.gen.go")
			journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
				path: path, data: []byte("new model"), action: replaceGeneratedFile,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
				t.Fatal(err)
			}
			if err := saveGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
				t.Fatal(err)
			}
			parent := filepath.Dir(path)
			stage := journal.Entries[0].Stage
			stagePath := filepath.Join(parent, stage)
			if len(journal.Directories) == 0 {
				t.Fatal("generation did not plan any directories")
			}
			directory := journal.Directories[len(journal.Directories)-1]
			if directory.Path != parent {
				t.Fatalf("last planned directory = %q, want %q", directory.Path, parent)
			}
			if name == "foreign stage" {
				if err := root.Remove(stagePath); err != nil {
					t.Fatal(err)
				}
				writeCoverageFile(t, stagePath, "user file")
			}
			injected := errors.New("parent directory sync failed")
			syncs := 0
			err = finishCommittedGenerationNames(root, journal, func(root *os.Root, dir string) error {
				if dir == parent {
					syncs++
					assertPublicationMissing(t, filepath.Join(parent, directory.Witness))
					if name == "foreign stage" {
						assertPublicationContent(t, stagePath, "user file")
					} else {
						assertPublicationMissing(t, stagePath)
					}
					assertPublicationContent(t, journal.transaction.record(stage), "new model")
					if name == "retry after sync error" {
						return injected
					}
				}
				return syncGenerationDirectory(root, dir)
			})
			if syncs != 1 {
				t.Errorf("synced the shared parent %d times, want 1", syncs)
			}
			if name == "retry after sync error" {
				if !errors.Is(err, injected) {
					t.Fatalf("failed parent sync = %v, want original error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if err := restoreGenerationPublication(root); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, path, "new model")
			if name == "foreign stage" {
				assertPublicationContent(t, stagePath, "user file")
			}
			assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
		})
	}
}

func TestGenerationPublicationDefersCommittedStageCleanupOnPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	path := filepath.FromSlash("service/user/luxo/model.gen.go")
	parent := filepath.Dir(path)
	foreign := filepath.Join(parent, "notes.txt")
	writeCoverageFile(t, foreign, "user notes")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: path, data: []byte("new model"), action: replaceGeneratedFile,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Chmod(parent, 0700); err != nil {
			t.Error(err)
		}
	})
	err = commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, tx *generationTransaction, entry generationEntry) error {
		if err := applyGenerationEntry(root, tx, entry); err != nil {
			return err
		}
		return root.Chmod(parent, 0500)
	})
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "generation committed; cleanup pending") {
		t.Fatalf("publication with read-only cleanup parent = %v", err)
	}
	assertPublicationContent(t, path, "new model")
	assertPublicationContent(t, foreign, "user notes")
	assertPublicationContent(t, journal.transaction.record(generationCommitName), generationPhaseMarker)
	if err := root.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, path, "new model")
	assertPublicationContent(t, foreign, "user notes")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationRestoresEarlierDirectoriesWhenLaterCreationFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const blocked = "service/one"
	if err := root.MkdirAll(filepath.FromSlash(blocked), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod(filepath.FromSlash(blocked), 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Chmod(filepath.FromSlash(blocked), 0700); err != nil {
			t.Error(err)
		}
	})
	before := addProjectSnapshot(t)
	files := []generationFile{
		{path: filepath.FromSlash("lucis/good/main.gen.go"), data: []byte("entry"), action: replaceGeneratedFile},
		{path: filepath.FromSlash("service/one/luxo/model.gen.go"), data: []byte("model"), action: replaceGeneratedFile},
	}
	err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), files)
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("generation error = %v, want permission denied", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationCanRetryAfterPrivateDirectoryCreationIsDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	path := filepath.FromSlash("service/user/luxo/model.gen.go")
	writeCoverageFile(t, path, "original model")
	before := addProjectSnapshot(t)
	files := []generationFile{{path: path, data: []byte("new model"), action: replaceGeneratedFile}}
	publish := func() error { return publishGeneratedFiles(t.Context(), files) }
	err := withGenerationPublication(t.Context(), func() (err error) {
		if err := root.Chmod(".", 0500); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, root.Chmod(".", 0700)) }()
		return publish()
	})
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "create private generation transaction") {
		t.Fatalf("publication with a read-only project directory = %v, want private transaction creation to fail", err)
	}
	assertAddProjectSnapshot(t, before)
	if err := withGenerationPublication(t.Context(), publish); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, path, "new model")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func TestGenerationPublicationRetriesPrivateOwnerCreationFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	path := filepath.FromSlash("service/user/luxo/model.gen.go")
	writeCoverageFile(t, path, "original model")
	before := addProjectSnapshot(t)
	files := []generationFile{{path: path, data: []byte("new model"), action: replaceGeneratedFile}}
	publish := func() error { return publishGeneratedFiles(t.Context(), files) }
	err := withGenerationPublication(t.Context(), func() error {
		// Deny writes to the new private directory after the guard exists.
		oldMask := syscall.Umask(0200)
		defer syscall.Umask(oldMask)
		return publish()
	})
	var pathErr *os.PathError
	if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || filepath.Base(pathErr.Path) != generationOwnerName {
		t.Fatalf("private transaction bootstrap = %v, want permission denied creating its owner file", err)
	}
	assertAddProjectSnapshot(t, before)
	if err := withGenerationPublication(t.Context(), publish); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, path, "new model")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func TestGenerationPublicationDiscardsBootstrapAfterOwnerBecomesUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("marker permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, "project-notes.txt", "keep project data")
	before := addProjectSnapshot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod(transaction.record(generationOwnerName), 0200); err != nil {
		t.Fatal(err)
	}
	if err := activateGenerationTransaction(root, transaction); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("activation with an unreadable owner marker = %v", err)
	}
	assertPublicationMissing(t, generationTransactionPath)
	if err := discardGenerationBootstrap(root, transaction); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationPreservesNewActiveMarkerAfterDetachSyncFailure(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("project directory fsync failed")
	const replacement = "retained active marker"
	calls := 0
	detached, err := detachGenerationTransaction(root, transaction, func(*os.File) error {
		calls++
		assertPublicationMissing(t, generationTransactionPath)
		writeCoverageFile(t, generationTransactionPath, replacement)
		return injected
	})
	if detached || calls != 1 || !errors.Is(err, injected) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("detach with a new active marker = detached %t, %v, %d syncs", detached, err, calls)
	}
	assertPublicationContent(t, generationTransactionPath, replacement)
	assertPublicationContent(t, transaction.record(generationOwnerName), transaction.marker())

	if err := root.Remove(generationTransactionPath); err != nil {
		t.Fatal(err)
	}
	if err := activateGenerationTransaction(root, transaction); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, transaction.path, generationTransactionPath)
}

func TestGenerationDirectorySyncRequiresDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const parent = "generated"
	const data = "unrelated file"
	if err := root.WriteFile(parent, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	parents := map[string]struct{}{parent: {}}
	err = syncGenerationDirectories(root, parents, syncGenerationDirectory)
	if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "sync publication directory "+parent) {
		t.Fatalf("sync against a regular file returned %v, want ENOTDIR", err)
	}
	if got, err := root.ReadFile(parent); err != nil || string(got) != data {
		t.Fatalf("directory sync changed project contents: %q, %v", got, err)
	}
	if err := root.Rename(parent, "retained"); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := syncGenerationDirectories(root, parents, syncGenerationDirectory); err != nil {
		t.Fatalf("sync after restoring directory: %v", err)
	}
}

func TestGenRetriesWhenPrivateRecordsAreInaccessible(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	for _, test := range []struct {
		name, failedPath string
		mode             os.FileMode
	}{
		{name: "cannot reach the owner", failedPath: generationOwnerName, mode: 0100},
		{name: "cannot remove a record", failedPath: "old-0", mode: 0500},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := prepareGenRecoveryTest(t)
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			// A stopped prepare can leave private records before a journal exists.
			const name = "old-0"
			record := transaction.record(name)
			writeCoverageFile(t, record, "private backup")
			before := addProjectSnapshot(t)
			assertGenRecoveryDenied(t, root, transaction.path, test.mode, test.failedPath)
			assertPublicationContent(t, record, "private backup")
			assertRetainedGenerationMarker(t, root, transaction)
			assertAddProjectSnapshot(t, before)
			assertGenRecoveryCompletes(t, transaction.path)
		})
	}
}

func TestGenRetriesWhenRecoveryCannotUnlinkMarker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	root := prepareGenRecoveryTest(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishGenerationGuard(root); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	assertGenRecoveryDenied(t, root, ".", 0500, generationTransactionPath)
	assertRetainedGenerationMarker(t, root, transaction)
	assertAddProjectSnapshot(t, before)
	assertGenRecoveryCompletes(t, transaction.path)
}

func prepareGenRecoveryTest(t *testing.T) *os.Root {
	t.Helper()
	prepareCoverageGeneration(t)
	runGenerationForRetentionTest(t)
	writeCoverageFile(t, filepath.Join("origin", "user", "more.luxo"), "model RetryProbe @noTime { id: Int @id }")
	return openPublicationTestRoot(t)
}

func assertGenRecoveryDenied(t *testing.T, root *os.Root, path string, mode os.FileMode, failedPath string) {
	t.Helper()
	info, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	restore := func() {
		if err := root.Chmod(path, info.Mode().Perm()); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	}
	defer restore()
	if err := root.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	output, err := captureCLIResponse(t, func() error { return runGen(nil, nil) })
	var pathErr *os.PathError
	if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || filepath.Base(pathErr.Path) != failedPath ||
		!strings.Contains(err.Error(), "recover generation publication") || output != "" {
		t.Fatalf("recovery blocked at %q = %q, %v", failedPath, output, err)
	}
}

func assertRetainedGenerationMarker(t *testing.T, root *os.Root, transaction *generationTransaction) {
	t.Helper()
	active, err := root.Lstat(generationTransactionPath)
	if err != nil || !os.SameFile(active, transaction.owner) {
		t.Fatalf("failed recovery replaced its marker: %v", err)
	}
	assertPublicationContent(t, generationTransactionPath, transaction.marker())
	assertPublicationContent(t, transaction.ownerPath, transaction.marker())
}

func assertGenRecoveryCompletes(t *testing.T, privatePaths ...string) {
	t.Helper()
	runGenerationForRetentionTest(t)
	model, err := os.ReadFile(filepath.Join("service", "user", "luxo", "model.gen.go"))
	if err != nil || !strings.Contains(string(model), "type RetryProbe struct") {
		t.Fatalf("generation did not publish the updated model: %v", err)
	}
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
	assertPublicationMissing(t, privatePaths...)
}

func TestGenRecoveryPreservesRecordsWhenSearchPermissionChanges(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	root := prepareGenRecoveryTest(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	const name = "old-0"
	writeCoverageFile(t, transaction.record(name), "private backup")
	before := addProjectSnapshot(t)
	t.Cleanup(func() {
		if err := root.Chmod(transaction.path, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	err = pruneGenerationTransaction(root, transaction, func(records *os.Root, path string) error {
		if err := syncGenerationDirectory(records, path); err != nil {
			return err
		}
		return root.Chmod(transaction.path, 0600)
	})
	var pathErr *os.PathError
	if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || filepath.Base(pathErr.Path) != name {
		t.Fatalf("private record lookup after a permissions change = %v", err)
	}
	if err := root.Chmod(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	assertRetainedGenerationMarker(t, root, transaction)
	assertAddProjectSnapshot(t, before)
	assertGenRecoveryCompletes(t, transaction.path)
}

func TestGenRecoveryRechecksTransactionBeforeDetaching(t *testing.T) {
	for _, name := range []string{"moved directory", "new private record", "replaced marker"} {
		t.Run(name, func(t *testing.T) {
			root := prepareGenRecoveryTest(t)
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := pruneGenerationTransaction(root, transaction, syncGenerationDirectory); err != nil {
				t.Fatal(err)
			}
			restore, want := changePrunedGenTransaction(t, root, transaction, name)
			before := addProjectSnapshot(t)
			detached, err := detachGenerationTransaction(root, transaction, (*os.File).Sync)
			if detached || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("detach = %t, %v, want error containing %q", detached, err, want)
			}
			assertAddProjectSnapshot(t, before)
			restore()
			assertRetainedGenerationMarker(t, root, transaction)
			assertGenRecoveryCompletes(t, transaction.path)
		})
	}
}

func changePrunedGenTransaction(t *testing.T, root *os.Root, transaction *generationTransaction, name string) (func(), string) {
	t.Helper()
	rename := func(from, to string) {
		t.Helper()
		if err := root.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(path string) {
		t.Helper()
		if err := root.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	switch name {
	case "moved directory":
		saved := transaction.path + "-saved"
		rename(transaction.path, saved)
		return func() { rename(saved, transaction.path) }, transaction.path
	case "new private record":
		path := transaction.record("user-note")
		writeCoverageFile(t, path, "preserve late contents")
		return func() { remove(path) }, "unrecognized generation transaction object"
	default:
		const saved = "prior-active-marker"
		rename(generationTransactionPath, saved)
		writeCoverageFile(t, generationTransactionPath, transaction.marker())
		return func() {
			remove(generationTransactionPath)
			rename(saved, generationTransactionPath)
		}, "generation transaction marker was replaced"
	}
}

func TestGenRetriesWhenOnlyPrivateOwnerIsNotRemovable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	root := prepareGenRecoveryTest(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	assertGenRecoveryDenied(t, root, transaction.path, 0500, generationOwnerName)
	active, err := root.Lstat(generationTransactionPath)
	if err != nil || !os.SameFile(active, transaction.owner) {
		t.Errorf("owner cleanup failure lost its recovery marker: %v", err)
	}
	assertPublicationContent(t, transaction.ownerPath, transaction.marker())
	assertAddProjectSnapshot(t, before)
	assertGenRecoveryCompletes(t, transaction.path)
}

func TestGenRecoveryKeepsDirectoryMovedDuringBootstrapOrPruning(t *testing.T) {
	for _, active := range []bool{false, true} {
		phase := "bootstrap"
		if active {
			phase = "pruning"
		}
		t.Run(phase, func(t *testing.T) {
			root := prepareGenRecoveryTest(t)
			transaction, err := prepareGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			if active {
				if err := activateGenerationTransaction(root, transaction); err != nil {
					t.Fatal(err)
				}
			}
			saved := transaction.path + "-saved"
			if err := root.Rename(transaction.path, saved); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			if active {
				err = pruneGenerationTransaction(root, transaction, syncGenerationDirectory)
			} else {
				if err := activateGenerationTransaction(root, transaction); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("activate after private directory moved = %v", err)
				}
				err = discardGenerationBootstrap(root, transaction)
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s after private directory moved = %v", phase, err)
			}
			assertPublicationContent(t, filepath.Join(saved, generationOwnerName), transaction.marker())
			assertAddProjectSnapshot(t, before)
			if err := root.Rename(saved, transaction.path); err != nil {
				t.Fatal(err)
			}
			if !active {
				if err := activateGenerationTransaction(root, transaction); err != nil {
					t.Fatal(err)
				}
			}
			assertGenRecoveryCompletes(t, transaction.path)
		})
	}
}

func TestGenRecoveryKeepsOwnerWhenActivationHasAlreadyLinkedIt(t *testing.T) {
	root := prepareGenRecoveryTest(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	if err := activateGenerationTransaction(root, transaction); !errors.Is(err, os.ErrExist) {
		t.Fatalf("repeat activation = %v, want existing marker", err)
	}
	if err := discardGenerationBootstrap(root, transaction); err == nil || !strings.Contains(err.Error(), "became active during preparation") {
		t.Fatalf("discard after failed repeat activation = %v", err)
	}
	assertRetainedGenerationMarker(t, root, transaction)
	assertAddProjectSnapshot(t, before)
	assertGenRecoveryCompletes(t, transaction.path)
}

func TestGenRecoveryKeepsBootstrapWhenOwnerCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	root := prepareGenRecoveryTest(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	const competingMarker = "unrelated recovery marker"
	writeCoverageFile(t, generationTransactionPath, competingMarker)
	before := addProjectSnapshot(t)
	if err := activateGenerationTransaction(root, transaction); !errors.Is(err, os.ErrExist) {
		t.Fatalf("activation over a competing marker = %v", err)
	}
	t.Cleanup(func() {
		if err := root.Chmod(transaction.path, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	if err := root.Chmod(transaction.path, 0500); err != nil {
		t.Fatal(err)
	}
	var pathErr *os.PathError
	if err := discardGenerationBootstrap(root, transaction); !errors.Is(err, os.ErrPermission) ||
		!errors.As(err, &pathErr) || filepath.Base(pathErr.Path) != generationOwnerName {
		t.Fatalf("discard read-only bootstrap = %v", err)
	}
	if err := root.Chmod(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	if err := discardGenerationBootstrap(root, transaction); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, transaction.path)
	assertPublicationContent(t, generationTransactionPath, competingMarker)
}

func TestGenRecoveryKeepsPrivateDirectoryIfInventoryOpenIsDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	root := prepareGenRecoveryTest(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	records, err := transaction.openRecordsRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := records.Close(); err != nil {
			t.Error(err)
		}
		if err := root.Chmod(transaction.path, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	before := addProjectSnapshot(t)
	if err := root.Chmod(transaction.path, 0100); err != nil {
		t.Fatal(err)
	}
	if entries, err := listGenerationRecords(records, transaction); !errors.Is(err, os.ErrPermission) || entries != nil {
		t.Fatalf("inventory after read permission was removed = %v, %v", entries, err)
	}
	if err := root.Chmod(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	assertRetainedGenerationMarker(t, root, transaction)
	assertAddProjectSnapshot(t, before)
	assertGenRecoveryCompletes(t, transaction.path)
}

func TestGenRecoveryRejectsRecordDirectoryReplacedBeforeInventory(t *testing.T) {
	root := prepareGenRecoveryTest(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := transaction.checkDirectory(root); err != nil {
		t.Fatal(err)
	}
	// The pathname may change after checking its identity but before opening it.
	saved := transaction.path + "-saved"
	if err := root.Rename(transaction.path, saved); err != nil {
		t.Fatal(err)
	}
	replacement := transaction.record("old-0")
	writeCoverageFile(t, replacement, "preserve user data")
	records, err := root.OpenRoot(transaction.path)
	if err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	entries, listErr := listGenerationRecords(records, transaction)
	if err := records.Close(); err != nil {
		t.Fatal(err)
	}
	if listErr == nil || !strings.Contains(listErr.Error(), "directory changed while opening") || entries != nil {
		t.Fatalf("inventory for replaced private directory = %v, %v", entries, listErr)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, replacement, "preserve user data")
	assertPublicationContent(t, generationTransactionPath, transaction.marker())
}

func TestGenBootstrapDoesNotWriteOwnerToReplacedDirectory(t *testing.T) {
	root := prepareGenRecoveryTest(t)
	path := generationPrivatePrefix + strings.Repeat("Z", 26)
	transaction := generationOwnerFixture(t, root, path)
	saved := transaction.path + "-saved"
	if err := root.Rename(transaction.path, saved); err != nil {
		t.Fatal(err)
	}
	const note = "user-note"
	writeCoverageFile(t, transaction.record(note), "keep")
	before := addProjectSnapshot(t)
	if err := writeGenerationOwner(root, transaction); err == nil || !strings.Contains(err.Error(), "transaction directory changed") {
		t.Fatalf("write owner after directory replacement = %v", err)
	}
	assertPublicationMissing(t, transaction.ownerPath, generationTransactionPath)
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRetriesNewFilesWithFewDescriptors(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	outputDir := filepath.Join("service", "user", "luxo")
	existingPath := filepath.Join(outputDir, "existing.gen.go")
	writeCoverageFile(t, existingPath, "original")
	writeCoverageFile(t, "luxo.lock", "lock")
	oldLock, err := root.Stat("luxo.lock")
	if err != nil {
		t.Fatal(err)
	}
	operations := []generationFile{
		{path: existingPath, data: []byte("replacement")},
		{path: "luxo.lock", data: []byte("lock")},
	}
	const newFiles = 17
	for i := range newFiles {
		name := "output" + strconv.Itoa(i) + ".gen.go"
		operations = append(operations, generationFile{path: filepath.Join(outputDir, name), data: []byte(name)})
	}
	reserveGenerationTestDescriptorSlots(t, 4)
	if err := publishGeneratedFilesAtRoot(t.Context(), root, operations); err != nil {
		assertPublicationContent(t, existingPath, "original")
		assertPublicationMissing(t, operations[2].path, generationTransactionPath)
		t.Fatal(err)
	}
	for _, op := range operations {
		assertPublicationContent(t, op.path, string(op.data))
	}
	lock, err := root.Stat("luxo.lock")
	if err != nil || !os.SameFile(oldLock, lock) || !oldLock.ModTime().Equal(lock.ModTime()) {
		t.Fatalf("generation did not retain the unchanged lock: %v", err)
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil || len(entries) != newFiles+1 {
		t.Fatalf("generation left unexpected output names: %v, %v", entries, err)
	}
	assertPublicationMissing(t, generationTransactionPath)
}

func runGenerationDescriptorChild(t *testing.T) bool {
	t.Helper()
	const key = "LUXO_TEST_GENERATION_DESCRIPTOR_CHILD"
	if os.Getenv(key) == t.Name() {
		return true
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^"+t.Name()+"$", "-test.count=1")
	child.Env = append(os.Environ(), key+"="+t.Name())
	if directory := flag.Lookup("test.gocoverdir"); directory != nil && directory.Value.String() != "" {
		child.Args = append(child.Args, "-test.gocoverdir="+directory.Value.String())
	}
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("low descriptor subprocess: %v\n%s", err, out)
	}
	return false
}

func reserveGenerationTestDescriptorSlots(t *testing.T, slots int) {
	t.Helper()
	held := occupyGenerationTestDescriptors(t, 0)
	if len(held) < slots {
		t.Fatal("failed to control the number of available descriptors")
	}
	for _, fd := range held[len(held)-slots:] {
		if err := fd.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func occupyGenerationTestDescriptors(t *testing.T, free int) []*os.File {
	t.Helper()
	var original unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &original); err != nil {
		t.Fatal(err)
	}
	reduced := original
	reduced.Cur = min(original.Cur, 64)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &reduced); err != nil {
		t.Fatal(err)
	}
	var held []*os.File
	t.Cleanup(func() {
		for _, file := range held {
			_ = file.Close()
		}
		if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &original); err != nil {
			t.Error(err)
		}
	})
	for {
		file, err := os.Open(os.DevNull)
		if errors.Is(err, unix.EMFILE) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, file)
	}
	if len(held) == 0 {
		t.Fatal("descriptor test could not reserve a slot")
	}
	if free != 0 {
		if err := held[len(held)-1].Close(); err != nil {
			t.Fatal(err)
		}
		held = held[:len(held)-1]
	}
	return held
}

func TestGenerationRecoveryPreservesRetiredDirectoryUntilDurable(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	for _, step := range []string{"sync output parent", "remove retired witness"} {
		t.Run(step, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			journal, directory, retired := preparedRetiredDirectoryFixture(t, root)
			witness := filepath.Join(retired, directory.Witness)
			const previous = "luxo.lock"
			writeCoverageFile(t, previous, "previous lock")
			original, err := root.Lstat(witness)
			if err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			t.Run("permission denied", func(t *testing.T) {
				path, op := witness, "removeat"
				if step == "sync output parent" {
					path, op = filepath.Dir(directory.Path), "openat"
					restrictCoveragePath(t, path, 0300)
				} else {
					restrictCoveragePath(t, retired, 0500)
				}
				found, err := finishRetiredGenerationDirectory(root, journal.transaction, directory, syncGenerationDirectory)
				var pathErr *os.PathError
				if !found || !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Op != op || pathErr.Path != path {
					t.Fatalf("retired directory cleanup = %t, %v, want %s %s permission failure", found, err, op, path)
				}
				current, err := root.Lstat(witness)
				if err != nil || !os.SameFile(original, current) {
					t.Fatalf("failed cleanup changed the retired witness: %v", err)
				}
			})
			assertAddProjectSnapshot(t, before)
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, previous, "previous lock")
			assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenerationRecoveryRetriesRetiredTransactionSync(t *testing.T) {
	for _, alreadyRetired := range []bool{false, true} {
		name := "retire directory"
		if alreadyRetired {
			name = "resume retirement"
		}
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			journal, directory, retired := preparedRetiredDirectoryFixture(t, root)
			if !alreadyRetired {
				if err := root.Rename(retired, directory.Path); err != nil {
					t.Fatal(err)
				}
			}
			witness := filepath.Join(retired, directory.Witness)
			anchor, err := root.Lstat(journal.transaction.record(directory.Witness))
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("private directory sync failed")
			var synced []string
			err = finishGenerationDirectories(root, journal, true, func(root *os.Root, path string) error {
				synced = append(synced, path)
				if path == journal.transaction.path {
					return failure
				}
				return syncGenerationDirectory(root, path)
			})
			if !errors.Is(err, failure) || len(synced) != 2 || synced[0] != filepath.Dir(directory.Path) || synced[1] != journal.transaction.path {
				t.Fatalf("retirement = %v, synced %v", err, synced)
			}
			current, err := root.Lstat(witness)
			if err != nil || !os.SameFile(anchor, current) {
				t.Fatalf("retirement lost its witness after a sync failure: %v", err)
			}
			assertRetainedGenerationMarker(t, root, journal.transaction)
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenerationRecoveryRetriesUncommittedStageRemoval(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.Join("lucis", "probe")
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	const previous = "luxo.lock"
	writeCoverageFile(t, previous, "previous lock")
	path := filepath.Join(parent, "main.gen.go")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: path, action: replaceGeneratedFile, data: []byte("uncommitted entry"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(parent, journal.Entries[0].Stage)
	t.Run("parent denies cleanup", func(t *testing.T) {
		restrictCoveragePath(t, parent, 0500)
		assertGenerationRecoveryPermissionError(t, "clean stage for "+path)
		assertRetainedGenerationMarker(t, root, journal.transaction)
		assertPublicationContent(t, journal.transaction.record(generationRollbackName), generationPhaseMarker)
		assertPublicationContent(t, stage, "uncommitted entry")
		assertPublicationContent(t, previous, "previous lock")
		assertPublicationMissing(t, path, generationGuardPath)
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, previous, "previous lock")
	assertPublicationMissing(t, path, stage, journal.transaction.path, generationTransactionPath, generationGuardPath)
}
