//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestGenerationPendingRecoveryRetainsLastLegacyLink(t *testing.T) {
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	entry := journal.Entries[0]
	writeLegacyStageJournal(t, root, journal)
	anchor := journal.transaction.record(entry.Stage)
	writeCoverageFile(t, anchor, "only remaining copy")
	assertGenerationRecoveryRejectsRecord(t, "cannot verify another link to unconfirmed generation stage")
	if err := root.Link(anchor, entry.Stage); err != nil {
		t.Fatal(err)
	}
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, entry.Stage, "only remaining copy")
}

func TestGenerationPendingRecoveryRetainsDirectoryAtPendingName(t *testing.T) {
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	pending := journal.transaction.record(generationPendingLinkName)
	const parked = "parked-notes"
	writeCoverageFile(t, filepath.Join(pending, "notes.txt"), "user data")
	assertGenerationRecoveryRejectsRecord(t, "generation transaction record changed before removal")
	if err := root.Rename(pending, parked); err != nil {
		t.Fatal(err)
	}
	finishPendingRecovery(t, journal, journal.Entries[0])
	assertPublicationContent(t, filepath.Join(parked, "notes.txt"), "user data")
}

func TestGenerationPendingRecoveryRechecksActiveTransaction(t *testing.T) {
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	entry := journal.Entries[0]
	linkPendingVisibleStage(t, root, journal.transaction, entry)
	fix := displaceRecoveryPath(t, root, generationTransactionPath, true)
	before := addProjectSnapshot(t)
	err := discardUnverifiedGenerationLinks(root, journal)
	if err == nil || !strings.Contains(err.Error(), "generation transaction marker was replaced") {
		t.Fatalf("discard after active transaction changed = %v", err)
	}
	assertAddProjectSnapshot(t, before)
	fix()
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, entry.Stage, "external stage bytes")
}

func TestGenerationPendingRecoveryIgnoresReplacementAndRemovalEntries(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const schema = "luxo.schema.json"
	parent := filepath.Join("service", "probe", "luxo")
	old := filepath.Join(parent, "old.gen.go")
	output := filepath.Join(parent, "new.gen.go")
	writeCoverageFile(t, schema, "previous schema")
	const previous = publicationTestGeneratedHeader + "previous model"
	writeCoverageFile(t, old, previous)
	journal, _ := planPublicationTest(t, root, []generationFile{
		{path: schema, action: replaceGeneratedFile, data: []byte("updated schema")},
		{path: old, action: removeGeneratedFile},
		{path: output, action: replaceGeneratedFile, data: []byte("new model")},
	})
	entry := journal.Entries[2]
	if entry.Path != output || entry.Backup != "" || entry.Stage == "" {
		t.Fatalf("pending link fixture selected the wrong entry: %+v", entry)
	}
	visible := linkPendingVisibleStage(t, root, journal.transaction, entry)
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, schema, "previous schema")
	assertPublicationContent(t, old, previous)
	assertPublicationContent(t, visible, "external stage bytes")
}

func TestGenerationPendingRecoveryRetriesUnavailableVisibleParent(t *testing.T) {
	for _, occupied := range []bool{false, true} {
		name := "parent moved"
		if occupied {
			name = "parent replaced by a file"
		}
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join("service", "probe", "luxo")
			root, journal := preparePendingRecovery(t, filepath.Join(parent, "model.gen.go"))
			entry := journal.Entries[0]
			visible := linkPendingVisibleStage(t, root, journal.transaction, entry)
			const parkedParent, externalFile = "parked-output-dir", "user-output-note"
			if err := root.Rename(parent, parkedParent); err != nil {
				t.Fatal(err)
			}
			if occupied {
				writeCoverageFile(t, parent, "user file at prior parent")
			}
			assertGenerationRecoveryRejectsRecord(t, "cannot verify another link to unconfirmed generation stage")
			if occupied {
				if err := root.Rename(parent, externalFile); err != nil {
					t.Fatal(err)
				}
				assertPublicationContent(t, externalFile, "user file at prior parent")
			}
			if err := root.Rename(parkedParent, parent); err != nil {
				t.Fatal(err)
			}
			finishPendingRecovery(t, journal, entry)
			assertPublicationContent(t, visible, "external stage bytes")
		})
	}
}

func TestGenerationPendingRecoveryRetriesParentPermissionFailures(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	parent := filepath.Join("service", "probe", "luxo")
	root, journal := preparePendingRecovery(t, filepath.Join(parent, "model.gen.go"))
	entry := journal.Entries[0]
	visible := linkPendingVisibleStage(t, root, journal.transaction, entry)
	before := addProjectSnapshot(t)
	for _, tc := range []struct {
		name, path, failedPath string
		mode                   os.FileMode
	}{
		{"ancestor denies search", "service", filepath.Join("service", "probe"), 0400},
		{"output parent denies opening", parent, parent, 0300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restrictCoveragePath(t, tc.path, tc.mode)
			err := withGenerationPublication(t.Context(), func() error {
				t.Error("publication proceeded without confirming the visible stage")
				return nil
			})
			var pathErr *os.PathError
			if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Path != tc.failedPath {
				t.Fatalf("pending stage recovery = %v, want permission denied at %q", err, tc.failedPath)
			}
			assertRetainedGenerationMarker(t, root, journal.transaction)
		})
		assertAddProjectSnapshot(t, before)
	}
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, visible, "external stage bytes")
}

func TestGenerationPendingRecoveryPropagatesInvalidAnchorLookup(t *testing.T) {
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	entry := journal.Entries[0]
	linkPendingVisibleStage(t, root, journal.transaction, entry)
	journalPath := journal.transaction.record(generationJournalName)
	original, err := root.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	journal.Entries[0].Stage = ".luxo-stage-" + strings.Repeat("x", 1024)
	badRecord, err := marshalGenerationJournal(journal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveGenerationRecord(root, journal.transaction, generationJournalName, badRecord); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	err = withGenerationPublication(t.Context(), func() error {
		t.Error("publication ran despite a failed anchor lookup")
		return nil
	})
	if !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Fatalf("pending stage recovery = %v, want ENAMETOOLONG", err)
	}
	assertAddProjectSnapshot(t, before)
	if err := saveGenerationRecord(root, journal.transaction, generationJournalName, original); err != nil {
		t.Fatal(err)
	}
	finishPendingRecovery(t, journal, entry)
	assertPublicationContent(t, entry.Stage, "external stage bytes")
}

func TestGenerationPendingStageDoesNotWriteWhenPrivateDirectoryMoves(t *testing.T) {
	root, journal := preparePendingRecovery(t, "luxo.schema.json")
	entry := journal.Entries[0]
	const parkedDirectory = "parked-transaction"
	if err := root.Rename(journal.transaction.path, parkedDirectory); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	err, retry := stageNewGenerationBatch(t.Context(), root, journal.transaction, []newGenerationStage{{entry: entry, data: []byte("new output")}})
	if retry || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging after private directory moved = %v, retry %t", err, retry)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationMissing(t, entry.Stage, entry.Destination)
	if err := root.Rename(parkedDirectory, journal.transaction.path); err != nil {
		t.Fatal(err)
	}
	finishPendingRecovery(t, journal, entry)
}

func preparePendingRecovery(t *testing.T, path string) (*os.Root, generationJournal) {
	t.Helper()
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	journal, _ := planPublicationTest(t, root, []generationFile{{path: path, action: replaceGeneratedFile, data: []byte("new output")}})
	return root, journal
}

func linkPendingVisibleStage(t *testing.T, root *os.Root, transaction *generationTransaction, entry generationEntry) string {
	t.Helper()
	visible := filepath.Join(filepath.Dir(entry.Destination), entry.Stage)
	writeCoverageFile(t, visible, "external stage bytes")
	if err := root.Link(visible, transaction.record(generationPendingLinkName)); err != nil {
		t.Fatal(err)
	}
	return visible
}

func finishPendingRecovery(t *testing.T, journal generationJournal, entry generationEntry) {
	t.Helper()
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, entry.Destination, journal.transaction.path, generationTransactionPath, generationGuardPath)
}
