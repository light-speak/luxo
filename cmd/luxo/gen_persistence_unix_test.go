//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestGenerationPersistenceRetriesDeniedJournalWrite(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const output = "luxo.schema.json"
	writeCoverageFile(t, "luxo.lock", "previous lock")
	operations := []generationFile{{path: output, data: []byte("new schema"), action: replaceGeneratedFile}}
	plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	t.Run("private directory denies journal creation", func(t *testing.T) {
		restrictCoveragePath(t, transaction.path, 0500)
		_, _, err := stageGenerationPlan(t.Context(), root, transaction, operations, plan, nil, nil, nil)
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || filepath.Dir(pathErr.Path) != transaction.path {
			t.Fatalf("journal save = %v, want permission denied in %q", err, transaction.path)
		}
		assertRetainedGenerationMarker(t, root, transaction)
		assertPublicationMissing(t, transaction.record(generationJournalName), output)
	})
	assertAddProjectSnapshot(t, before)
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFilesAtRoot(t.Context(), root, operations)
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, output, "new schema")
	assertPublicationContent(t, "luxo.lock", "previous lock")
	assertPublicationMissing(t, transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationPersistenceReportsReopenFailureAfterGuard(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	parent, err := filepath.Abs("project-parent")
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(parent, "project")
	writeCoverageFile(t, filepath.Join(project, "luxo.lock"), "previous lock")
	t.Chdir(project)
	before := addProjectSnapshot(t)
	t.Run("ancestor loses search permission after guard acquisition", func(t *testing.T) {
		err := withGenerationPublication(t.Context(), func() error {
			restrictCoveragePath(t, parent, 0600)
			return publishGeneratedFiles(t.Context(), []generationFile{{
				path: "luxo.lock", data: []byte("changed lock"), action: replaceGeneratedFile,
			}})
		})
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("reopen after guard acquisition = %v, want permission denied", err)
		}
	})
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPersistenceRetriesPreparationUnderDescriptorPressure(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.Join("service", "probe", "luxo")
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	const outputCount = 17
	operations := make([]generationFile, 0, outputCount)
	for i := range outputCount {
		name := "output-" + strconv.Itoa(i) + ".gen.go"
		operations = append(operations, generationFile{path: filepath.Join(parent, name), data: []byte(name), action: replaceGeneratedFile})
	}
	if err := withGenerationPublication(t.Context(), func() error {
		reserveGenerationTestDescriptorSlots(t, 4)
		journal, err := prepareGenerationPublication(t.Context(), root, operations)
		if err != nil {
			return err
		}
		for _, operation := range operations {
			assertPublicationMissing(t, operation.path)
		}
		return commitGenerationPublication(t.Context(), root, journal, applyGenerationEntry)
	}); err != nil {
		t.Fatal(err)
	}
	for _, operation := range operations {
		assertPublicationContent(t, operation.path, string(operation.data))
	}
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenerationPersistenceKeepsOccupiedPendingStageName(t *testing.T) {
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	entry := journal.Entries[0]
	pending := journal.transaction.record(generationPendingLinkName)
	writeCoverageFile(t, pending, "other pending file")
	before := addProjectSnapshot(t)
	err, retry := stageNewGenerationBatch(t.Context(), root, journal.transaction, []newGenerationStage{{entry: entry, data: []byte("new schema")}})
	var linkErr *os.LinkError
	if retry || !errors.Is(err, os.ErrExist) || !errors.As(err, &linkErr) || linkErr.New != pending {
		t.Fatalf("pending link collision = %v, retry=%t, want existing %q", err, retry, pending)
	}
	assertAddProjectSnapshot(t, before)
	assertGenerationRecoveryRejectsRecord(t, "cannot verify another link to unconfirmed generation stage")
	const parked = "parked-pending-file"
	if err := root.Rename(pending, parked); err != nil {
		t.Fatal(err)
	}
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, parked, "other pending file")
}

func TestGenerationPersistenceRetriesPrivateRecordsOpenAfterDescriptorPressure(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	entry := journal.Entries[0]
	stage := linkPendingVisibleStage(t, root, journal.transaction, entry)
	before := addProjectSnapshot(t)
	t.Run("no descriptors left", func(t *testing.T) {
		reserveGenerationTestDescriptorSlots(t, 0)
		opened, err := journal.transaction.openVerifiedRecordsRoot(root)
		if opened != nil {
			err = errors.Join(err, opened.Close())
			t.Fatalf("opening the private records unexpectedly returned a handle: %v", err)
		}
		if !errors.Is(err, syscall.EMFILE) || !strings.Contains(err.Error(), journal.transaction.path) {
			t.Fatalf("opening the private records = %v, want EMFILE at %q", err, journal.transaction.path)
		}
	})
	assertAddProjectSnapshot(t, before)
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, stage, "external stage bytes")
}

func TestGenerationPersistenceRecoversWhenUnchangedLockReadRunsOutOfDescriptors(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const lock, schema = "luxo.lock", "luxo.schema.json"
	dataPath := filepath.Join("stored", "lock")
	writeCoverageFile(t, dataPath, "old lock")
	makePublicationSymlink(t, dataPath, lock)
	writeCoverageFile(t, schema, "old schema")
	operations := []generationFile{
		{path: lock, data: []byte("old lock"), action: replaceGeneratedFile},
		{path: schema, data: []byte("new schema"), action: replaceGeneratedFile},
	}
	before := addProjectSnapshot(t)
	t.Run("one descriptor left after output installation", func(t *testing.T) {
		err := withGenerationPublication(t.Context(), func() error {
			journal, err := prepareGenerationPublication(t.Context(), root, operations)
			if err != nil {
				return err
			}
			if journal.unchangedLock == nil || len(journal.Entries) != 1 {
				t.Fatalf("test did not prepare one output and retain the lock: %+v", journal)
			}
			return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
				if err := applyGenerationEntry(root, transaction, entry); err != nil {
					return err
				}
				// Path metadata and parent sync need one temporary descriptor.
				// Reading the nested lock also needs the file descriptor.
				reserveGenerationTestDescriptorSlots(t, 1)
				return nil
			})
		})
		var pathErr *os.PathError
		if !errors.Is(err, syscall.EMFILE) || !errors.As(err, &pathErr) || pathErr.Op != "openat" || pathErr.Path != dataPath {
			t.Fatalf("retained lock read = %v, want EMFILE opening %q", err, dataPath)
		}
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}
