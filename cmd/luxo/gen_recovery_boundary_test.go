//go:build darwin || linux

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestGenerationRecoveryDoesNotStageBelowReplacedParent(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const parent = "lucis"
	if err := root.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(parent, "probe", "main.gen.go")
	journal, writes := planPublicationTest(t, root, []generationFile{{path: output, action: replaceGeneratedFile, data: []byte("entry")}})
	if err := root.Rename(parent, "prior-entry-directory"); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, parent, "external file")
	before := addProjectSnapshot(t)
	err, retry := stageNewGenerationFiles(t.Context(), root, journal, writes, generationNewFileBatchSize)
	if retry || !errors.Is(err, errGenerationParentChanged) {
		t.Fatalf("staging below a replaced parent = %v, retry %t", err, retry)
	}
	assertAddProjectSnapshot(t, before)
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, parent, "external file")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRetriesDeniedDirectoryWitnessLookup(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, retired := preparedActiveDirectoryFixture(t, root)
	t.Run("denied witness lookup", func(t *testing.T) {
		restrictCoveragePath(t, directory.Path, 0400)
		assertGenerationRecoveryPermissionError(t, "clean generation directory "+directory.Path)
		assertRetainedGenerationMarker(t, root, journal.transaction)
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRetriesDeniedSearchOfDirectoryParent(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const parent = "lucis"
	if err := root.MkdirAll(filepath.Join(parent, "modules"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "modules", "app", "main.gen.go")
	journal, _ := planPublicationTest(t, root, []generationFile{{path: path, action: replaceGeneratedFile, data: []byte("entry")}})
	if len(journal.Directories) != 1 {
		t.Fatalf("planned directories = %v, want one", journal.Directories)
	}
	directory := journal.Directories[0]
	if err := createGenerationDirectory(root, journal.transaction, directory); err != nil {
		t.Fatal(err)
	}
	if err := saveGenerationRecord(root, journal.transaction, generationRollbackName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	t.Run("denied parent search", func(t *testing.T) {
		restrictCoveragePath(t, parent, 0400)
		err := finishGenerationDirectories(root, journal, true, syncGenerationDirectory)
		if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), directory.Path) {
			t.Fatalf("directory cleanup = %v, want denied parent lookup", err)
		}
		assertRetainedGenerationMarker(t, root, journal.transaction)
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryPreservesDirectoryWithReplacedWitness(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, retired := preparedActiveDirectoryFixture(t, root)
	witness := filepath.Join(directory.Path, directory.Witness)
	displaceRecoveryPath(t, root, witness, true)
	before, err := root.Lstat(witness)
	if err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	current, err := root.Lstat(witness)
	if err != nil || !os.SameFile(before, current) {
		t.Fatalf("recovery touched an unrelated witness: %v", err)
	}
	assertPublicationContent(t, witness, "foreign replacement")
	assertPublicationMissing(t, retired, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRetriesMissingDirectoryAnchor(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, _ := preparedActiveDirectoryFixture(t, root)
	anchor := journal.transaction.record(directory.Witness)
	fix := displaceRecoveryPath(t, root, anchor, false)
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation proceeded before directory recovery finished")
		return nil
	})
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), directory.Path) {
		t.Fatalf("recovery = %v, want missing anchor for %q", err, directory.Path)
	}
	assertAddProjectSnapshot(t, before)
	fix()
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryPreservesOccupiedDirectoryRetirementSlot(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, retired := preparedActiveDirectoryFixture(t, root)
	original, witness := generationDirectoryObservation(t, root, directory)
	writeCoverageFile(t, retired, "unrelated file moved into cleanup slot")
	before := addProjectSnapshot(t)
	err := retireGenerationDirectory(root, journal.transaction, directory, original, witness, syncGenerationDirectory)
	if err == nil || !strings.Contains(err.Error(), "generation directory cleanup slot already exists") {
		t.Fatalf("directory retirement error = %v, want slot collision", err)
	}
	assertAddProjectSnapshot(t, before)
	if err := root.Remove(retired); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRechecksDirectoryAndWitnessIdentity(t *testing.T) {
	for _, tc := range []string{"directory replaced", "witness replaced", "private transaction moved"} {
		t.Run(tc, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			journal, directory, _ := preparedActiveDirectoryFixture(t, root)
			original, witness := generationDirectoryObservation(t, root, directory)
			fix := displaceDirectoryRetirementObservation(t, root, journal.transaction, directory, tc)
			before := addProjectSnapshot(t)
			err := retireGenerationDirectory(root, journal.transaction, directory, original, witness, syncGenerationDirectory)
			if tc == "private transaction moved" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("directory retirement = %v, want missing private path", err)
				}
			} else if err != nil {
				t.Fatalf("directory retirement with stale observation = %v", err)
			}
			if tc == "directory replaced" {
				_, err := readGenerationDirectory(root, directory.Path, original)
				if err == nil || !strings.Contains(err.Error(), "generation directory changed while opening") {
					t.Fatalf("directory enumeration with stale observation = %v", err)
				}
			}
			assertAddProjectSnapshot(t, before)
			fix()
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func preparedActiveDirectoryFixture(t *testing.T, root *os.Root) (generationJournal, generationDirectory, string) {
	t.Helper()
	journal, directory, retired := preparedRetiredDirectoryFixture(t, root)
	if err := root.Rename(retired, directory.Path); err != nil {
		t.Fatal(err)
	}
	return journal, directory, retired
}

func generationDirectoryObservation(t *testing.T, root *os.Root, directory generationDirectory) (os.FileInfo, os.FileInfo) {
	t.Helper()
	original, err := root.Lstat(directory.Path)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := root.Lstat(filepath.Join(directory.Path, directory.Witness))
	if err != nil {
		t.Fatal(err)
	}
	return original, witness
}

func displaceDirectoryRetirementObservation(t *testing.T, root *os.Root, transaction *generationTransaction, directory generationDirectory, operation string) func() {
	t.Helper()
	switch operation {
	case "directory replaced":
		fix := displaceRecoveryPath(t, root, directory.Path, false)
		if err := root.Mkdir(directory.Path, 0700); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := root.Remove(directory.Path); err != nil {
				t.Fatal(err)
			}
			fix()
		}
	case "witness replaced":
		return displaceRecoveryPath(t, root, filepath.Join(directory.Path, directory.Witness), true)
	default:
		return displaceRecoveryPath(t, root, transaction.path, false)
	}
}

func TestGenerationRecoveryRetriesUnreadableJournal(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal := publishRollbackFixture(t, root)
	t.Run("denied journal read", func(t *testing.T) {
		restrictCoveragePath(t, journal.transaction.record(generationJournalName), 0)
		assertGenerationRecoveryPermissionError(t, "open generation record "+generationJournalName)
		assertPublicationContent(t, "luxo.lock", "published lock")
		assertPublicationContent(t, "luxo.schema.json", "published schema")
		assertRetainedGenerationMarker(t, root, journal.transaction)
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "luxo.lock", "previous lock")
	assertPublicationContent(t, "luxo.schema.json", "previous schema")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRejectsRecordInstallOverDirectory(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	blocked := transaction.record(generationJournalName)
	witness := filepath.Join(blocked, "notes.txt")
	writeCoverageFile(t, witness, "existing notes")
	before := addProjectSnapshot(t)
	var linkErr *os.LinkError
	err = saveGenerationRecord(root, transaction, generationJournalName, []byte("new record"))
	if !errors.As(err, &linkErr) || linkErr.New != blocked {
		t.Fatalf("record installation error = %v, want failed rename to %q", err, blocked)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, witness, "existing notes")
	assertRetainedGenerationMarker(t, root, transaction)
}

func TestGenerationRecoveryPreservesReplacedBootstrapOwner(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	displaceRecoveryPath(t, root, transaction.ownerPath, true)
	before := addProjectSnapshot(t)
	err = discardGenerationBootstrap(root, transaction)
	if err == nil || !strings.Contains(err.Error(), "record changed before removal") || !strings.Contains(err.Error(), transaction.ownerPath) {
		t.Fatalf("cleanup error = %v, want the changed owner %q", err, transaction.ownerPath)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, transaction.ownerPath, "foreign replacement")
}

func TestGenerationRecoveryPublishesThroughDirectoryAlias(t *testing.T) {
	enterCacheGenerationScratch(t)
	alias := filepath.Join("service", "probe")
	target := filepath.Join("module-files", "luxo", "model.gen.go")
	writeCoverageFile(t, target, "original model")
	if err := os.MkdirAll(filepath.Dir(alias), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join("..", "module-files")
	makePublicationSymlink(t, link, alias)
	operation := generationFile{path: filepath.Join(alias, "luxo", "model.gen.go"), action: replaceGeneratedFile, data: []byte("generated model")}
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{operation})
	}); err != nil {
		t.Fatal(err)
	}
	if current, err := os.Readlink(alias); err != nil || current != link {
		t.Fatalf("module alias = %q, %v, want %q", current, err, link)
	}
	assertPublicationContent(t, target, "generated model")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func TestGenerationRecoveryRejectsProtectedDirectoryLink(t *testing.T) {
	enterCacheGenerationScratch(t)
	const output = "luxo.schema.json"
	protected := filepath.Join(".git", "schema.json")
	writeCoverageFile(t, protected, "protected data")
	writeCoverageFile(t, "luxo.lock", "original lock")
	makePublicationSymlink(t, protected, output)
	before := addProjectSnapshot(t)
	err := attemptGenerationThroughSchemaLink(t)
	if err == nil || !strings.Contains(err.Error(), "generation link must target a project file") {
		t.Fatalf("publication through a protected directory = %v", err)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, protected, "protected data")
	assertPublicationContent(t, "luxo.lock", "original lock")
}

func TestGenerationRecoveryPreservesInaccessibleGeneratedOutput(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	parent := filepath.Join("service", "probe", "luxo")
	output := filepath.Join(parent, "model.gen.go")
	writeCoverageFile(t, output, "existing model")
	writeCoverageFile(t, "luxo.lock", "original lock")
	operations := []generationFile{
		{path: "luxo.lock", action: replaceGeneratedFile, data: []byte("updated lock")},
		{path: output, action: replaceGeneratedFile, data: []byte("updated model")},
	}
	publish := func() error {
		return withGenerationPublication(t.Context(), func() error { return publishGeneratedFiles(t.Context(), operations) })
	}
	t.Run("search denied", func(t *testing.T) {
		restrictCoveragePath(t, parent, 0400)
		err := publish()
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || !strings.HasSuffix(pathErr.Path, output) {
			t.Fatalf("publication error = %v, want permission denied for %q", err, output)
		}
		assertPublicationContent(t, "luxo.lock", "original lock")
		assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
	})
	assertPublicationContent(t, output, "existing model")
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, output, "updated model")
	assertPublicationContent(t, "luxo.lock", "updated lock")
}

func TestGenerationRecoveryRejectsMalformedEntryShape(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		action     generationFileAction
	}{
		{"unsupported action", "luxo.lock", removeGeneratedFile + 1},
		{"missing service output leaf", filepath.Join("service", "probe", "luxo"), replaceGeneratedFile},
		{"too many service output components", filepath.Join("service", "probe", "luxo", "subdir", "model.gen.go"), replaceGeneratedFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			writeCoverageFile(t, "luxo.lock", "previous lock")
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			entry := generationEntry{Path: tc.path, Destination: tc.path, Action: tc.action, Stage: ".luxo-stage-fixture"}
			data, err := json.Marshal(generationJournal{Format: generationFormat, Entries: []generationEntry{entry}})
			if err != nil {
				t.Fatal(err)
			}
			if err := saveGenerationRecord(root, transaction, generationJournalName, data); err != nil {
				t.Fatal(err)
			}
			assertGenerationRecoveryRejectsRecord(t, "invalid generation journal entry")
		})
	}
}

func TestGenerationRecoveryRejectsProjectBehindUnsearchableAncestor(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	parent, err := filepath.Abs("restricted")
	if err != nil {
		t.Fatal(err)
	}
	working := filepath.Join(parent, "project")
	lock := filepath.Join(working, "luxo.lock")
	writeCoverageFile(t, lock, "previous lock")
	t.Run("ancestor denies search", func(t *testing.T) {
		t.Chdir(working)
		t.Setenv("PWD", "")
		restrictCoveragePath(t, parent, 0600)
		if err := checkRestrictedWorkingDirectory(); err != nil {
			t.Fatal(err)
		}
		if err := withGenerationPublication(t.Context(), func() error {
			t.Error("generation ran behind an unsearchable ancestor")
			return nil
		}); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("open project = %v, want permission denied", err)
		}
	})
	assertPublicationContent(t, lock, "previous lock")
	assertPublicationMissing(t, filepath.Join(working, generationGuardPath), filepath.Join(working, generationTransactionPath))
}

func checkRestrictedWorkingDirectory() error {
	current, err := os.Open(".")
	if err != nil {
		return err
	}
	_, statErr := current.Stat()
	return errors.Join(statErr, current.Close())
}

func TestGenerationRecoveryRetriesDeniedRetirementSlotLookup(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, retired := preparedActiveDirectoryFixture(t, root)
	original, witness := generationDirectoryObservation(t, root, directory)
	before := addProjectSnapshot(t)
	t.Run("private directory denies slot lookup", func(t *testing.T) {
		restrictCoveragePath(t, journal.transaction.path, 0400)
		err := retireGenerationDirectory(root, journal.transaction, directory, original, witness, syncGenerationDirectory)
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != retired {
			t.Fatalf("directory retirement = %v, want permission denied at %q", err, retired)
		}
	})
	assertAddProjectSnapshot(t, before)
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRetriesProjectOpenAfterDescriptorPressure(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	enterCacheGenerationScratch(t)
	const lock = "luxo.lock"
	writeCoverageFile(t, lock, "previous lock")
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("one descriptor left", func(t *testing.T) {
		reserveGenerationTestDescriptorSlots(t, 1)
		err := withGenerationPublication(t.Context(), func() error {
			t.Error("generation ran without opening its root")
			return nil
		})
		var pathErr *os.PathError
		if !errors.Is(err, syscall.EMFILE) || !errors.As(err, &pathErr) || pathErr.Op != "open" || pathErr.Path != resolved {
			t.Fatalf("open project at the descriptor limit = %v, want EMFILE opening %q", err, resolved)
		}
	})
	assertPublicationContent(t, lock, "previous lock")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationLinkResolutionReportsReplacedLink(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const link, parked, target = "luxo.schema.json", "original-schema-link", "stored-schema.json"
	writeCoverageFile(t, target, "existing schema")
	makePublicationSymlink(t, target, link)
	observed, err := root.Lstat(link)
	if err != nil || observed.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected to observe a symbolic link: %v", err)
	}
	if err := root.Rename(link, parked); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, link, "new regular file")
	before := addProjectSnapshot(t)
	_, _, err = readGenerationLink(root, ".", link)
	var pathErr *os.PathError
	if !errors.Is(err, syscall.EINVAL) || !errors.As(err, &pathErr) || pathErr.Path != link {
		t.Fatalf("reading the replaced generation link = %v, want EINVAL at %q", err, link)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationLinkResolutionReportsInvalidNestedTarget(t *testing.T) {
	enterCacheGenerationScratch(t)
	const lock, output, nested = "luxo.lock", "luxo.schema.json", "next-schema-link"
	writeCoverageFile(t, lock, "previous lock")
	writeCoverageFile(t, "nested/notes.txt", "existing note")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	makePublicationSymlink(t, cwd+filepath.FromSlash("/nested/../luxo.lock"), nested)
	makePublicationSymlink(t, nested, output)
	before := addProjectSnapshot(t)
	err = attemptGenerationThroughSchemaLink(t)
	if err == nil || !strings.Contains(err.Error(), "absolute generation link must use a clean project path") {
		t.Fatalf("generation through an invalid nested link = %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationRecoveryRechecksInterruptedBackupState(t *testing.T) {
	for _, scenario := range []string{"active marker replaced", "backup already removed"} {
		t.Run(scenario, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			transaction := interruptedBackupRecoveryFixture(t, root)
			backup := observeInterruptedGenerationBackup(t, root, transaction)
			fix := func() {}
			if scenario == "active marker replaced" {
				fix = displaceRecoveryPath(t, root, generationTransactionPath, true)
			} else if err := root.Remove(transaction.record(backup.Name())); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			err := discardRejectedGenerationBackup(root, transaction, backup)
			if scenario == "active marker replaced" {
				if err == nil || !strings.Contains(err.Error(), "generation transaction marker was replaced") {
					t.Fatalf("discarding the backup after marker replacement = %v", err)
				}
			} else if err != nil {
				t.Fatalf("discarding an already removed backup = %v", err)
			}
			assertAddProjectSnapshot(t, before)
			fix()
			assertInterruptedBackupCleanupCompletes(t, transaction)
		})
	}
}

func TestGenerationRecoveryRetriesReadOnlyBackupCleanup(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction := interruptedBackupRecoveryFixture(t, root)
	before := addProjectSnapshot(t)
	t.Run("private directory denies removal", func(t *testing.T) {
		restrictCoveragePath(t, transaction.path, 0500)
		err := withGenerationPublication(t.Context(), func() error {
			t.Error("generation ran before rejected backup cleanup")
			return nil
		})
		if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "unrecognized generation transaction object") {
			t.Fatalf("read-only rejected backup cleanup = %v, want record and permission errors", err)
		}
		assertRetainedGenerationMarker(t, root, transaction)
	})
	assertAddProjectSnapshot(t, before)
	assertInterruptedBackupCleanupCompletes(t, transaction)
}

func interruptedBackupRecoveryFixture(t *testing.T, root *os.Root) *generationTransaction {
	t.Helper()
	writeCoverageFile(t, "user-owned.txt", "user data")
	makePublicationSymlink(t, "user-owned.txt", "luxo.schema.json")
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	stageInterruptedGenerationBackup(t, root, transaction, "rejected backup")
	return transaction
}

func observeInterruptedGenerationBackup(t *testing.T, root *os.Root, transaction *generationTransaction) generationRecord {
	t.Helper()
	records, err := transaction.openRecordsRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	_, listErr := listGenerationRecords(records, transaction)
	if err := records.Close(); err != nil {
		t.Fatal(err)
	}
	rejected := soleUnexpectedGenerationRecord(listErr)
	if rejected == nil || rejected.record.Name() != "old-0" {
		t.Fatalf("backup inventory = %v, want rejected old-0", listErr)
	}
	return rejected.record
}

func assertInterruptedBackupCleanupCompletes(t *testing.T, transaction *generationTransaction) {
	t.Helper()
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink("luxo.schema.json"); err != nil || target != "user-owned.txt" {
		t.Fatalf("the user schema link changed: %q, %v", target, err)
	}
	assertPublicationContent(t, "user-owned.txt", "user data")
	assertPublicationMissing(t, transaction.path, generationTransactionPath, generationGuardPath)
}
