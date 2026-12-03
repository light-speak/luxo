//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Observe real stage creation before changing permissions without racing an OS
// operation or adding a production hook.
type generationStagingCheckpoint struct {
	context.Context
	observe func()
}

func (checkpoint generationStagingCheckpoint) Err() error {
	checkpoint.observe()
	return checkpoint.Context.Err()
}

func TestGenerationPublicationRetriesDirectoryParentSync(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, filepath.FromSlash("lucis/keep.txt"), "previous project file")
	if err := root.MkdirAll(filepath.FromSlash("service/probe"), 0700); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	first, second := filepath.FromSlash("lucis/one"), filepath.FromSlash("service/probe/luxo")
	journal, writes := planPublicationTest(t, root, []generationFile{
		{path: filepath.Join(first, "main.gen.go"), data: []byte("entry")},
		{path: filepath.Join(second, "model.gen.go"), data: []byte("model")},
	})
	t.Run("first parent denies sync", func(t *testing.T) {
		ctx := restrictDirectoryAfterStage(t, root, first, "lucis")
		assertGenerationSyncDenied(t, ctx, root, journal, writes, "lucis")
	})
	for _, entry := range journal.Entries {
		assertPublicationMissing(t, entry.Destination, journal.transaction.record(entry.Stage))
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationMissing(t, first, second, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationRetriesOutputParentSyncAfterStaging(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.FromSlash("lucis/probe")
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	path := filepath.Join(parent, "main.gen.go")
	operations := []generationFile{{path: path, data: []byte("new entry")}}
	journal, writes := planPublicationTest(t, root, operations)
	entry := journal.Entries[0]
	anchor := journal.transaction.record(entry.Stage)
	stage := filepath.Join(parent, entry.Stage)
	t.Run("parent denies sync after anchor", func(t *testing.T) {
		ctx := restrictDirectoryAfterStage(t, root, anchor, parent)
		assertGenerationSyncDenied(t, ctx, root, journal, writes, parent)
		assertPublicationContent(t, anchor, "new entry")
	})
	assertPublicationContent(t, stage, "new entry")
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationMissing(t, stage, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenMixedPublicationRollsBackWhenRetainedParentCannotSync(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	changed := filepath.FromSlash("lucis/user/main.gen.go")
	parent := filepath.FromSlash("service/user/luxo")
	retained := filepath.Join(parent, "model.gen.go")
	writeCoverageFile(t, changed, "old entry")
	writeCoverageFile(t, retained, "unchanged model")
	writeCoverageFile(t, "luxo.schema.json", "unchanged schema")
	writeCoverageFile(t, "luxo.lock", "unchanged lock")
	ops := []generationFile{
		{path: retained, data: []byte("unchanged model"), action: replaceGeneratedFile},
		{path: changed, data: []byte("new entry"), action: replaceGeneratedFile},
		{path: "luxo.schema.json", data: []byte("unchanged schema"), action: replaceGeneratedFile},
		{path: "luxo.lock", data: []byte("unchanged lock"), action: replaceGeneratedFile},
	}
	err := commitMixedGenerationAfterExternalChange(t, ops, changed, func() {
		restrictCoveragePath(t, parent, 0300)
	})
	var pathErr *os.PathError
	if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Op != "openat" || pathErr.Path != parent {
		t.Fatalf("retained parent sync = %v, want open permission error for %q", err, parent)
	}
	assertPublicationContent(t, changed, "old entry")
	assertPublicationContent(t, retained, "unchanged model")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func restrictDirectoryAfterStage(t *testing.T, root *os.Root, trigger, blocked string) context.Context {
	t.Helper()
	observed := false
	return generationStagingCheckpoint{Context: t.Context(), observe: func() {
		if observed {
			return
		}
		_, err := root.Lstat(trigger)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		observed = true
		restrictCoveragePath(t, blocked, 0300)
	}}
}

func assertGenerationSyncDenied(t *testing.T, ctx context.Context, root *os.Root, journal generationJournal, writes []plannedGenerationWrite, blocked string) {
	t.Helper()
	err, retry := stageNewGenerationFiles(ctx, root, journal, writes, generationNewFileBatchSize)
	var pathErr *os.PathError
	if retry || !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Op != "openat" || pathErr.Path != blocked {
		t.Fatalf("stage sync = (%v, %v), want non-retryable open permission error for %q", err, retry, blocked)
	}
	assertPublicationMissing(t, journal.transaction.record(generationPreparedName))
}

func TestGenerationPublicationRefusesParentChangedBeforeOpeningStage(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.FromSlash("lucis/probe")
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "main.gen.go")
	journal, writes := planPublicationTest(t, root, []generationFile{{path: path, data: []byte("new entry")}})
	fix := displaceRecoveryPath(t, root, parent, true)
	err, retry := stageNewGenerationFiles(t.Context(), root, journal, writes, generationNewFileBatchSize)
	if retry || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("stage = (%v, %v), want non-retryable changed parent", err, retry)
	}
	assertPublicationContent(t, parent, "foreign replacement")
	assertPublicationMissing(t, journal.transaction.record(generationPreparedName))
	fix()
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, path, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationRefusesForeignStageBeforeAnchoring(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	const stage = ".luxo-stage-prelink-probe"
	file, err := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	identity, statErr := captureGenerationFileIdentity(file)
	if err := errors.Join(statErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	displaceRecoveryPath(t, root, stage, true)
	records, err := transaction.openStageDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer records.Close()
	if err := anchorNewGenerationFileAt(root, records, transaction.record(generationPendingLinkName), stage, stage, identity); err == nil || !strings.Contains(err.Error(), "stage changed while opening") {
		t.Fatalf("anchor = %v, want changed stage", err)
	}
	assertPublicationContent(t, stage, "foreign replacement")
	assertPublicationMissing(t, transaction.record(stage))
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, stage, "foreign replacement")
	assertPublicationMissing(t, transaction.path, generationTransactionPath)
}

func TestGenerationPublicationRequiresBothReplacementAnchorsBeforeCommit(t *testing.T) {
	for _, name := range []string{"backup", "stage"} {
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			const output = "luxo.schema.json"
			writeCoverageFile(t, output, "published schema")
			previous, err := root.Lstat(output)
			if err != nil {
				t.Fatal(err)
			}
			journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{path: output, data: []byte("new schema")}})
			if err != nil {
				t.Fatal(err)
			}
			entry := journal.Entries[0]
			anchor := entry.Stage
			if name == "backup" {
				anchor = entry.Backup
			}
			removeCommitAnchor(t, root, journal, anchor)
			assertPublicationContent(t, output, "published schema")
			retained, err := root.Lstat(output)
			if err != nil || !os.SameFile(previous, retained) {
				t.Fatalf("failed commit changed the previous output identity: %v", err)
			}
			assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func removeCommitAnchor(t *testing.T, root *os.Root, journal generationJournal, anchor string) {
	t.Helper()
	path := journal.transaction.record(anchor)
	fix := displaceRecoveryPath(t, root, path, false)
	err := commitGenerationPublication(t.Context(), root, journal, applyGenerationEntry)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), path) {
		t.Fatalf("commit = %v, want missing anchor %q", err, path)
	}
	if anchor == journal.Entries[0].Backup {
		assertRetainedGenerationMarker(t, root, journal.transaction)
		fix()
	} else if err := root.Remove("fixture-preserved-object"); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationRecoveryRetriesWhenOutputParentDeniesTraversal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.FromSlash("lucis/probe")
	path := filepath.Join(parent, "main.gen.go")
	writeCoverageFile(t, path, "published entry")
	journal := prepareRecoveryOutput(t, root, path, replaceGeneratedFile, "candidate entry")
	t.Run("denied", func(t *testing.T) {
		restrictCoveragePath(t, parent, 0600)
		assertGenerationRecoveryPermissionError(t, "restore "+path)
		assertRetainedGenerationMarker(t, root, journal.transaction)
		assertPublicationContent(t, journal.transaction.record(journal.Entries[0].Backup), "published entry")
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, path, "published entry")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryKeepsNewlyRemovedOutputParentAbsent(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.FromSlash("lucis/probe")
	path := filepath.Join(parent, "main.gen.go")
	journal := prepareRecoveryOutput(t, root, path, replaceGeneratedFile, "uncommitted entry")
	if err := root.Rename(parent, "moved-by-owner"); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, filepath.Join("moved-by-owner", "main.gen.go"), "uncommitted entry")
	assertPublicationMissing(t, parent, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryPreservesCommittedFileWhenAncestorDeniesStageCleanup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const ancestor = "lucis"
	parent := filepath.Join(ancestor, "probe")
	path := filepath.Join(parent, "main.gen.go")
	journal := prepareRecoveryOutput(t, root, path, replaceGeneratedFile, "committed entry")
	if err := saveGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(parent, journal.Entries[0].Stage)
	t.Run("denied", func(t *testing.T) {
		restrictCoveragePath(t, ancestor, 0600)
		assertGenerationRecoveryPermissionError(t, "clean stage for "+path)
		assertRetainedGenerationMarker(t, root, journal.transaction)
		assertPublicationContent(t, journal.transaction.record(generationCommitName), generationPhaseMarker)
	})
	assertPublicationContent(t, stage, "committed entry")
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, path, "committed entry")
	assertPublicationMissing(t, stage, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryDistinguishesUnreadablePhasePathFromMissingMarker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions require a non-root user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const output = "luxo.schema.json"
	journal := prepareRecoveryOutput(t, root, output, replaceGeneratedFile, "committed schema")
	if err := saveGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	t.Run("traversal denied", func(t *testing.T) {
		restrictCoveragePath(t, journal.transaction.path, 0600)
		present, err := generationPhaseReached(root, journal.transaction, generationCommitName)
		if present || !errors.Is(err, os.ErrPermission) {
			t.Fatalf("commit marker = (%v, %v), want traversal denial", present, err)
		}
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, output, "committed schema")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}
