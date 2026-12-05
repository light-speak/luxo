package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestGenEntryPlanDefersWriteErrorText(t *testing.T) {
	enterCacheGenerationScratch(t)
	directory := filepath.Join("lucis", "billing")
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	source := []byte("package main")
	plan := generationPlan{
		files:   make([]generationFile, 0, 1),
		notices: make([]generationNotice, 0, 1),
	}
	reset := func() {
		plan.files = plan.files[:0]
		plan.notices = plan.notices[:0]
	}
	stock := testing.AllocsPerRun(40, func() {
		reset()
		if _, err := inspectGenerationDirectory(directory); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, "main.gen.go")
		plan.write(path, source, replaceGeneratedFile, "write "+path, generatedFileAdded)
	})
	current := testing.AllocsPerRun(40, func() {
		reset()
		if err := planEntryFile(&plan, directory, source); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("eager %.0f allocations, current %.0f allocations", stock, current)
	if current != stock-1 {
		t.Errorf("entry planning allocated %.0f times, want exactly one fewer than eager %.0f", current, stock)
	}
	path := filepath.Join(directory, "main.gen.go")
	if len(plan.files) != 1 || plan.files[0].path != path ||
		string(plan.files[0].data) != string(source) || plan.files[0].action != replaceGeneratedFile ||
		len(plan.notices) != 1 || plan.notices[0] != (generationNotice{path, generatedFileAdded}) {
		t.Fatalf("entry plan or notice changed: %+v", plan)
	}
}

func TestGenWriteErrorContextKeepsLogicalPathAndRollback(t *testing.T) {
	for _, scope := range []string{"generated write", "", "write", "custom %s: error"} {
		t.Run(scope, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			directory := filepath.Join("lucis", "billing")
			logical := filepath.Join(directory, "main.gen.go")
			const physical = "existing.go"
			writeCoverageFile(t, physical, "old entry")
			if err := root.MkdirAll(directory, 0755); err != nil {
				t.Fatal(err)
			}
			makePublicationSymlink(t, filepath.Join("..", "..", physical), logical)
			before := addProjectSnapshot(t)
			var plan generationPlan
			const content = "new entry"
			var prefix string
			switch scope {
			case "generated write":
				if err := planEntryFile(&plan, directory, []byte(content)); err != nil {
					t.Fatal(err)
				}
				prefix = "write " + logical
			case "":
				plan.write(logical, []byte(content), replaceGeneratedFile, scope, generatedFileAdded)
				prefix = "publish " + logical
			default:
				plan.write(logical, []byte(content), replaceGeneratedFile, scope, generatedFileAdded)
				prefix = scope
			}
			journal, err := prepareGenerationPublication(t.Context(), root, plan.files)
			if err != nil {
				t.Fatal(err)
			}
			assertGenerationJournalBytesOnDisk(t, root, journal)
			injected := &os.PathError{Op: "rename", Path: physical, Err: syscall.EIO}
			err = commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, txn *generationTransaction, entry generationEntry) error {
				if entry.Path != logical || entry.Destination != physical {
					t.Fatalf("unexpected journal paths: %q -> %q", entry.Path, entry.Destination)
				}
				if err := applyGenerationEntry(root, txn, entry); err != nil {
					t.Fatal(err)
				}
				assertPublicationContent(t, physical, content)
				return injected
			})
			var cause *os.PathError
			if err == nil || err.Error() != prefix+": "+injected.Error() ||
				!errors.Is(err, syscall.EIO) || !errors.As(err, &cause) || cause != injected {
				t.Errorf("publication error changed: %v", err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestGenerationWriteContextKeepsRecordSizes(t *testing.T) {
	oldFile := struct {
		path         string
		data         []byte
		action       generationFileAction
		errorContext string
	}{}
	oldEntry := struct {
		path, destination                 string
		action                            generationFileAction
		stage, backup, errorContext       string
		stageRecordPath, backupRecordPath string
	}{}
	oldPending := struct {
		file               *os.File
		path, errorContext string
	}{}
	for _, check := range []struct {
		name       string
		prior, now uintptr
	}{
		{"file", unsafe.Sizeof(oldFile), unsafe.Sizeof(generationFile{})},
		{"entry", unsafe.Sizeof(oldEntry), unsafe.Sizeof(generationEntry{})},
		{"replacement stage", unsafe.Sizeof(oldPending), unsafe.Sizeof(pendingGenerationReplacement{})},
		{"directory witness", unsafe.Sizeof(oldPending), unsafe.Sizeof(pendingGenerationDirectoryWitness{})},
	} {
		t.Logf("%s: %d -> %d bytes", check.name, check.prior, check.now)
		if check.now > check.prior {
			t.Errorf("%s grew from %d to %d bytes", check.name, check.prior, check.now)
		}
	}
}

func TestGenerationWriteContextSurvivesPrivateSync(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	var plan generationPlan
	directory := filepath.Join("lucis", "billing")
	if err := planEntryFile(&plan, directory, []byte("new entry")); err != nil {
		t.Fatal(err)
	}
	operation := plan.files[0]
	for _, name := range []string{"replacement", "witness"} {
		t.Run(name, func(t *testing.T) {
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			var staged *os.File
			var confirm func() error
			switch name {
			case "replacement":
				const target = "existing.go"
				writeCoverageFile(t, target, "old entry")
				prior, err := root.Lstat(target)
				if err != nil {
					t.Fatal(err)
				}
				var batch generationReplacementBatch
				if _, err := stageGenerationEntry(root, transaction, operation, target, prior, 0, &batch); err != nil {
					t.Fatal(err)
				}
				staged, confirm = batch.files[0].file, batch.confirm
			case "witness":
				var batch generationDirectoryWitnessBatch
				if _, err := batch.stage(root, transaction.path, operation); err != nil {
					t.Fatal(err)
				}
				staged, confirm = batch.files[0].file, batch.confirm
			}
			if err := staged.Close(); err != nil {
				t.Fatal(err)
			}
			err = confirm()
			var cause *os.PathError
			if !errors.Is(err, os.ErrClosed) || !errors.As(err, &cause) || cause.Op != "sync" ||
				err.Error() != "write "+operation.path+": "+errors.Join(cause, staged.Close()).Error() {
				t.Errorf("%s sync failure changed: %v", name, err)
			}
			assertPublicationMissing(t, transaction.record(generationJournalName))
			if err := restoreGenerationPublication(root); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, generationTransactionPath, transaction.path)
		})
	}
}

func TestGenerationWriteContextPreservesMissingReplacement(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	directory := filepath.Join("lucis", "billing")
	path := filepath.Join(directory, "main.gen.go")
	writeCoverageFile(t, path, "old entry")
	var intent generationPlan
	if err := planEntryFile(&intent, directory, []byte("new entry")); err != nil {
		t.Fatal(err)
	}
	plan, err := inspectGenerationOperations(t.Context(), root, intent.files, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, _, err = stageGenerationPlan(t.Context(), root, transaction, intent.files, plan, nil, nil, nil)
	if !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "write "+path+": ") {
		t.Errorf("missing replacement changed its error context: %v", err)
	}
	assertPublicationMissing(t, transaction.record(generationJournalName))
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, path, generationTransactionPath, transaction.path)
}

func TestGenerationWriteContextPreservesNewStageWriteFailure(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	directory := filepath.Join("lucis", "billing")
	if err := root.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	var intent generationPlan
	if err := planEntryFile(&intent, directory, []byte("new entry")); err != nil {
		t.Fatal(err)
	}
	journal, writes := planPublicationTest(t, root, intent.files)
	first := writes[0]
	batch := []newGenerationStage{{entry: journal.Entries[first.entryIndex], data: first.data}}
	checkpoint := &cliTestCheckpoint{Context: t.Context(), at: 2, reached: func() {
		if batch[0].file == nil {
			t.Fatal("stage file was not opened")
		}
		if err := batch[0].file.Close(); err != nil {
			t.Fatal(err)
		}
	}}
	err, retry := stageNewGenerationBatch(checkpoint, root, journal.transaction, batch)
	var cause *os.PathError
	if retry || !errors.Is(err, os.ErrClosed) || !errors.As(err, &cause) || cause.Op != "write" ||
		!strings.HasPrefix(err.Error(), "write "+intent.files[0].path+": "+cause.Error()) {
		t.Errorf("new stage write failure changed: %v", err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationDirectoryWitnessStageKeepsCreationError(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operation := generationFile{path: "generated/file.gen.go", errorContext: "generate witness output"}
	var batch generationDirectoryWitnessBatch
	for _, check := range []struct {
		name  string
		batch *generationDirectoryWitnessBatch
	}{
		{name: "immediate"},
		{name: "batched", batch: &batch},
	} {
		t.Run(check.name, func(t *testing.T) {
			path, err := check.batch.stage(root, "missing", operation)
			if path != "" || !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), operation.errorContext+": ") {
				t.Fatalf("witness stage = %q, %v", path, err)
			}
		})
	}
	if batch.count != 0 {
		t.Fatalf("failed stage left %d handles pending", batch.count)
	}
}

func TestGenerationDirectoryWitnessPlanKeepsDirectoryErrors(t *testing.T) {
	enterCacheGenerationScratch(t)
	root, err := openGenerationRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const path = "generated"
	if err := root.WriteFile(path, []byte("user-owned file"), 0600); err != nil {
		t.Fatal(err)
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	journal := generationJournal{transaction: transaction}
	planned := make(map[string]bool)
	operation := generationFile{path: filepath.Join(path, "file.gen.go"), errorContext: "generate user output"}
	if err := planGenerationDirectories(root, &journal, path, planned, operation, nil); !errors.Is(err, syscall.ENOTDIR) ||
		!strings.HasPrefix(err.Error(), operation.errorContext+": ") {
		t.Fatalf("directory collision returned %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := planGenerationDirectories(root, &journal, path, planned, operation, nil); !errors.Is(err, os.ErrClosed) ||
		!strings.HasPrefix(err.Error(), operation.errorContext+": ") {
		t.Fatalf("closed directory root returned %v", err)
	}
}

func TestGenerationDirectoryWitnessBatchConfirmsBeforeJournal(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := []generationFile{
		{path: filepath.Join("service", "one", "luxo", "output.gen.go"), data: []byte("one")},
		{path: filepath.Join("service", "two", "luxo", "output.gen.go"), data: []byte("two")},
		{path: filepath.Join("service", "three", "luxo", "output.gen.go"), data: []byte("three")},
		{path: filepath.Join("service", "four", "luxo", "output.gen.go"), data: []byte("four")},
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	var batch generationDirectoryWitnessBatch
	journal, _, err := stageGenerationPlan(t.Context(), root, transaction, operations, plan, nil, nil, &batch)
	if err != nil {
		t.Fatal(err)
	}
	if batch.count != 0 || len(journal.Directories) != 9 {
		t.Fatalf("pending witnesses = %d, journal directories = %d", batch.count, len(journal.Directories))
	}
	assertPublicationMissing(t, "service")
	var anchors []os.FileInfo
	for _, directory := range journal.Directories {
		info, err := root.Lstat(transaction.record(directory.Witness))
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Size() != 0 || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatalf("invalid private witness for %s: %v", directory.Path, info)
		}
		for _, prior := range anchors {
			if os.SameFile(prior, info) {
				t.Fatalf("duplicate witness identity for %s", directory.Path)
			}
		}
		anchors = append(anchors, info)
	}
	if _, err := readGenerationRecord(root, transaction, generationJournalName); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, "service", transaction.path, generationTransactionPath)
}

func TestGenerationDirectoryWitnessBatchDrainsOnSyncError(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	var batch generationDirectoryWitnessBatch
	for _, name := range []string{"first", "second"} {
		if _, err := batch.stage(root, transaction.path, generationFile{path: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.files[0].file.Close(); err != nil {
		t.Fatal(err)
	}
	second := batch.files[1].file
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	operations := []generationFile{{path: "luxo.lock", data: []byte("lock")}}
	plan := []plannedGenerationFile{{destination: "luxo.lock"}}
	_, _, err = stageGenerationPlan(ctx, root, transaction, operations, plan, nil, nil, &batch)
	if !errors.Is(err, os.ErrClosed) || !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "publish first") {
		t.Fatalf("witness error lost its cause or context: %v", err)
	}
	if _, err := second.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("later witness was left open: %v", err)
	}
	if batch.count != 0 {
		t.Fatalf("%d witnesses remain pending", batch.count)
	}
	assertPublicationMissing(t, transaction.record(generationJournalName))
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, transaction.path, generationTransactionPath)
}

func TestGenerationDirectoryWitnessBatchRejectsSyncFailureBeforeJournal(t *testing.T) {
	scenarios := []struct {
		name        string
		full        bool
		replacement bool
	}{
		{name: "full", full: true},
		{name: "final partial"},
		{name: "replacement", replacement: true},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			testGenerationDirectoryWitnessFailure(t, scenario.full, scenario.replacement)
		})
	}
}

func testGenerationDirectoryWitnessFailure(t *testing.T, full, replacement bool) {
	t.Helper()
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const previousPath = "luxo.schema.json"
	if replacement {
		writeCoverageFile(t, previousPath, "existing schema")
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	var witnesses generationDirectoryWitnessBatch
	witnessCount, plannedDirectories := 2, 3
	if full {
		witnessCount, plannedDirectories = len(witnesses.files)-1, 0
	}
	witnessFiles := failedGenerationWitnesses(t, root, transaction, &witnesses, witnessCount)
	var replacements *generationReplacementBatch
	if replacement {
		replacements = failedGenerationReplacement(t, root, transaction, previousPath)
	}
	operations := []generationFile{
		{path: filepath.Join("service", "first", "luxo", "output.gen.go"), data: []byte("generated")},
	}
	plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	journal, _, err := stageGenerationPlan(t.Context(), root, transaction, operations, plan, nil, replacements, &witnesses)
	var failure *os.PathError
	if !errors.Is(err, os.ErrClosed) || !errors.As(err, &failure) || failure.Op != "sync" ||
		failure.Path != witnessFiles[0].Name() || !strings.HasPrefix(err.Error(), "witness fixture") {
		t.Fatalf("witness sync failure lost its path or error priority: %v", err)
	}
	if replacement && (!strings.Contains(err.Error(), "replacement fixture") || replacements.count != 0) {
		t.Fatalf("replacement failure or drain was lost: pending=%d, err=%v", replacements.count, err)
	}
	if witnesses.count != 0 || len(journal.Directories) != plannedDirectories {
		t.Fatalf("pending witnesses=%d, planned directories=%d, want %d directories",
			witnesses.count, len(journal.Directories), plannedDirectories)
	}
	for _, file := range witnessFiles {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("witness %q was left open: %v", file.Name(), err)
		}
	}
	assertPublicationMissing(t, "service", transaction.record(generationJournalName))
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, "service", transaction.path, generationTransactionPath)
	if replacement {
		assertPublicationContent(t, previousPath, "existing schema")
	}
}

func failedGenerationWitnesses(t *testing.T, root *os.Root, transaction *generationTransaction, witnesses *generationDirectoryWitnessBatch, count int) []*os.File {
	t.Helper()
	files := make([]*os.File, 0, count)
	for range count {
		if _, err := witnesses.stage(root, transaction.path, generationFile{errorContext: "witness fixture"}); err != nil {
			t.Fatal(err)
		}
		file := witnesses.files[witnesses.count-1].file
		files = append(files, file)
		t.Cleanup(func() { _ = file.Close() })
	}
	if err := files[0].Close(); err != nil {
		t.Fatal(err)
	}
	return files
}

func failedGenerationReplacement(t *testing.T, root *os.Root, transaction *generationTransaction, path string) *generationReplacementBatch {
	t.Helper()
	prior, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	operation := generationFile{path: path, data: []byte("replacement schema"), errorContext: "replacement fixture"}
	var replacements generationReplacementBatch
	if _, err := stageGenerationEntry(root, transaction, operation, path, prior, 0, &replacements); err != nil {
		t.Fatal(err)
	}
	if err := replacements.files[0].file.Close(); err != nil {
		t.Fatal(err)
	}
	return &replacements
}

func TestGenerationPublicationCommitAndRollback(t *testing.T) {
	for _, commit := range []bool{false, true} {
		name := "rollback"
		if commit {
			name = "commit"
		}
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			operations := publicationTestOperations(t)
			before := addProjectSnapshot(t)
			injected := errors.New("publication test stopped before the lock file")
			err := withGenerationPublication(t.Context(), func() error {
				root := openPublicationTestRoot(t)
				journal, err := prepareGenerationPublication(t.Context(), root, operations)
				if err != nil {
					return err
				}
				return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
					got, err := root.ReadFile("luxo.lock")
					if err != nil || string(got) != "old lock" {
						t.Fatalf("lock changed before the final operation: %q, %v", got, err)
					}
					if !commit && entry.Path == "luxo.lock" {
						return injected
					}
					return applyGenerationEntry(root, transaction, entry)
				})
			})
			if !commit {
				if !errors.Is(err, injected) || !maps.Equal(before, addProjectSnapshot(t)) {
					t.Fatalf("failed publication did not restore the exact prior project: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertPublicationCommitted(t)
		})
	}
}

func TestGenerationPublicationRejectsReadOnlyUnchangedLock(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := publicationTestOperations(t)
	operations[0].data = []byte("old lock")
	if err := root.Chmod("luxo.lock", 0444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Chmod("luxo.lock", 0600); err != nil {
			t.Error(err)
		}
	})
	if file, err := root.OpenFile("luxo.lock", os.O_WRONLY, 0); err == nil {
		file.Close()
		t.Skip("filesystem permits writing a read-only file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFilesAtRoot(t.Context(), root, operations)
	})
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "luxo.lock") {
		t.Fatalf("read-only lock publication = %v, want a lock permission error", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRollsBackWhenUnchangedLockChanges(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(strconv.FormatBool(replacement), func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			operations := publicationTestOperations(t)
			operations[0].data = []byte("old lock")
			before := addProjectSnapshot(t)
			changed := false
			err := withGenerationPublication(t.Context(), func() error {
				journal, err := prepareGenerationPublication(t.Context(), root, operations)
				if err != nil {
					return err
				}
				return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
					if err := applyGenerationEntry(root, transaction, entry); err != nil {
						return err
					}
					if changed {
						return nil
					}
					changed = true
					return changeUnchangedLockForTest(root, replacement)
				})
			})
			if !changed || err == nil || !strings.Contains(err.Error(), "luxo.lock") {
				t.Fatalf("publication with a changed lock returned %v", err)
			}
			before["luxo.lock"] = "file:external"
			assertAddProjectSnapshot(t, before)
		})
	}
}

func changeUnchangedLockForTest(root *os.Root, replacement bool) error {
	if !replacement {
		return root.WriteFile("luxo.lock", []byte("external"), 0644)
	}
	if err := root.WriteFile("different.lock", []byte("external"), 0644); err != nil {
		return err
	}
	return root.Rename("different.lock", "luxo.lock")
}

func TestGenerationPublicationCancelsAfterFirstApply(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := publicationTestOperations(t)
	before := addProjectSnapshot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var applied int
	err := withGenerationPublication(ctx, func() error {
		journal, err := prepareGenerationPublication(ctx, root, operations)
		if err != nil {
			return err
		}
		return commitGenerationPublication(ctx, root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			applied++
			if applied == 1 {
				assertPublicationContent(t, "service/user/luxo/model.gen.go", "new model")
				assertPublicationContent(t, "luxo.lock", "old lock")
				cancel()
			}
			return nil
		})
	})
	if applied != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled publication applied %d entries with error %v", applied, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRejectsBlockedSchemaBeforeOpeningTransaction(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := publicationTestOperations(t)
	if err := root.Mkdir("luxo.schema.json", 0700); err != nil {
		t.Fatal(err)
	}
	operations = append(operations, generationFile{
		path: "luxo.schema.json", action: replaceGeneratedFile, errorContext: "export schema",
	})
	// The existing marker would block opening a transaction. Inspecting the
	// requested outputs must identify the schema error before that point.
	writeCoverageFile(t, generationTransactionPath, "existing marker")
	before := addProjectSnapshot(t)
	_, err := prepareGenerationPublication(t.Context(), root, operations)
	if err == nil || !strings.Contains(err.Error(), "export schema") {
		t.Fatalf("blocked schema error = %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRecoversInterruptedStages(t *testing.T) {
	for _, stage := range []string{"staging", "local stage before prepared", "prepared", "partially published", "all outputs published", "committed", "rolled back"} {
		t.Run(stage, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			operations := publicationTestOperations(t)
			before := addProjectSnapshot(t)
			root := openPublicationTestRoot(t)
			switch stage {
			case "staging":
				transaction, err := beginGenerationTransaction(root)
				if err != nil {
					t.Fatal(err)
				}
				previous, err := root.Lstat(operations[0].path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = stageGenerationEntry(root, transaction, operations[0], operations[0].path, previous, 0, nil)
				if err != nil {
					t.Fatal(err)
				}
			case "local stage before prepared":
				stageFirstNewGenerationOutput(t, root, operations)
			default:
				journal, err := prepareGenerationPublication(t.Context(), root, operations)
				if err != nil {
					t.Fatal(err)
				}
				switch stage {
				case "partially published":
					if err := applyGenerationEntry(root, journal.transaction, journal.Entries[0]); err != nil {
						t.Fatal(err)
					}
				case "all outputs published", "committed", "rolled back":
					if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
						t.Fatal(err)
					}
					if stage == "committed" {
						if err := saveGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
							t.Fatal(err)
						}
					}
					if stage == "rolled back" {
						if err := rollbackGenerationPublication(root, journal); err != nil {
							t.Fatal(err)
						}
						if err := saveGenerationRecord(root, journal.transaction, generationRollbackName, []byte(generationPhaseMarker)); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			// Recovery must complete before the next generation callback runs.
			if err := withGenerationPublication(t.Context(), func() error {
				guardInfo, err := root.Lstat(generationGuardPath)
				if err != nil || !guardInfo.Mode().IsRegular() {
					t.Fatalf("active publication guard = %v, %v", guardInfo, err)
				}
				if stage == "committed" {
					assertPublicationCommittedOutputs(t)
				} else {
					// Windows denies reading the byte range locked by this callback.
					duringRecovery := addProjectSnapshot(t, generationGuardPath)
					if !maps.Equal(duringRecovery, before) {
						t.Errorf("interrupted stage %q did not restore the prior files", stage)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
		})
	}
}

func stageFirstNewGenerationOutput(t *testing.T, root *os.Root, operations []generationFile) {
	t.Helper()
	journal, writes := planPublicationTest(t, root, operations)
	for _, directory := range journal.Directories {
		if err := createGenerationDirectory(root, journal.transaction, directory); err != nil {
			t.Fatal(err)
		}
	}
	if len(writes) == 0 {
		t.Fatal("publication fixture has no new generation output to stage")
	}
	first := writes[0]
	batch := []newGenerationStage{{entry: journal.Entries[first.entryIndex], data: first.data}}
	if err, _ := stageNewGenerationBatch(t.Context(), root, journal.transaction, batch); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationPublicationDiscardsPartialStageBatch(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, writes := planPublicationTest(t, root, []generationFile{
		{path: "luxo.schema.json", data: []byte("new schema"), action: replaceGeneratedFile},
		{path: "luxo.lock", data: []byte("new lock"), action: replaceGeneratedFile},
	})
	first, second := journal.Entries[0], journal.Entries[1]
	if err := root.WriteFile(second.Stage, []byte("preserve pre-existing sibling"), 0600); err != nil {
		t.Fatal(err)
	}
	if err, retry := stageNewGenerationFiles(t.Context(), root, journal, writes, generationNewFileBatchSize); retry || !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected stage name conflict, got %v", err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{first.Stage, first.Path, second.Path, generationTransactionPath} {
		if _, err := root.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("aborted stage retained %s: %v", path, err)
		}
	}
	if data, err := root.ReadFile(second.Stage); err != nil || string(data) != "preserve pre-existing sibling" {
		t.Fatalf("pre-existing sibling changed: %q %v", data, err)
	}
}

func TestGenerationPublicationStagesOrderedNewContents(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const lock, schema = "luxo.lock", "luxo.schema.json"
	output := filepath.Join("service", "user", "luxo", "model.gen.go")
	writeCoverageFile(t, schema, "previous schema")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{
		{path: lock, data: []byte("new lock"), action: replaceGeneratedFile},
		{path: schema, data: []byte("new schema"), action: replaceGeneratedFile},
		{path: output, data: []byte("new model"), action: replaceGeneratedFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ path, contents string }{
		{schema, "new schema"}, {output, "new model"}, {lock, "new lock"},
	}
	if len(journal.Entries) != len(want) {
		t.Fatalf("prepared %d entries, want %d", len(journal.Entries), len(want))
	}
	for index, entry := range journal.Entries {
		if entry.Path != want[index].path {
			t.Fatalf("entry %d = %q, want %q", index, entry.Path, want[index].path)
		}
		assertPublicationContent(t, journal.transaction.record(entry.Stage), want[index].contents)
	}
	assertPublicationContent(t, schema, "previous schema")
	assertPublicationMissing(t, output, lock)
	if err := commitGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	for _, file := range want {
		assertPublicationContent(t, file.path, file.contents)
	}
}

func TestGenerationPublicationRollsBackMultipleReplacementStages(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := make([]generationFile, 9)
	for i := range operations {
		name := "model" + strconv.Itoa(i) + ".gen.go"
		path := filepath.Join("service", "user", "luxo", name)
		writeCoverageFile(t, path, "previous "+name)
		operations[i] = generationFile{path: path, data: []byte("new " + name), action: replaceGeneratedFile}
	}
	journal, err := prepareGenerationPublication(t.Context(), root, operations)
	if err != nil {
		t.Fatal(err)
	}
	if len(journal.Entries) != len(operations) {
		t.Fatalf("prepared %d replacement entries, want %d", len(journal.Entries), len(operations))
	}
	for i, entry := range journal.Entries {
		assertPublicationContent(t, journal.transaction.record(entry.Stage), string(operations[i].data))
		assertPublicationContent(t, entry.Path, "previous "+filepath.Base(entry.Path))
	}
	failed := errors.New("stop partway through publishing replacements")
	apply := func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
		if entry.Path == operations[5].path {
			return failed
		}
		return applyGenerationEntry(root, transaction, entry)
	}
	if err := commitGenerationPublication(t.Context(), root, journal, apply); !errors.Is(err, failed) {
		t.Fatalf("publication returned %v, want %v", err, failed)
	}
	for _, operation := range operations {
		assertPublicationContent(t, operation.path, "previous "+filepath.Base(operation.path))
	}
	assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
}

func TestGenerationReplacementRetriesOnlyFileDescriptorPressure(t *testing.T) {
	pressure := &os.PathError{Op: "openat", Path: "staged", Err: syscall.EMFILE}
	ioFailure := &os.PathError{Op: "sync", Path: "earlier stage", Err: syscall.EIO}
	for _, row := range []struct {
		err  error
		want bool
	}{
		{err: nil},
		{err: pressure, want: true},
		{err: errors.Join(pressure, syscall.EMFILE), want: true},
		{err: ioFailure},
		{err: errors.Join(pressure, ioFailure)},
		{err: &os.PathError{Op: "publish", Path: "replacement", Err: errors.Join(pressure, ioFailure)}},
	} {
		if got := generationDescriptorPressure(row.err); got != row.want {
			t.Errorf("retry with %v = %t, want %t", row.err, got, row.want)
		}
	}
}

func TestGenerationPublicationDoesNotClobberResolverCreatedAfterStaging(t *testing.T) {
	enterCacheGenerationScratch(t)
	destination := filepath.FromSlash("service/user/resolver/resolver.go")
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		t.Fatal(err)
	}
	err := withGenerationPublication(t.Context(), func() error {
		root := openPublicationTestRoot(t)
		operation := generationFile{path: destination, data: []byte("generated"), action: createGeneratedFile}
		journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{operation})
		if err != nil {
			return err
		}
		writeCoverageFile(t, destination, "written by hand")
		return commitGenerationPublication(t.Context(), root, journal, applyGenerationEntry)
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, destination, "written by hand")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationPreservesUnownedTransactionDirectory(t *testing.T) {
	enterCacheGenerationScratch(t)
	retained := filepath.Join(generationTransactionPath, "user", "notes")
	writeCoverageFile(t, retained, "external project notes")
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation proceeded with an unowned transaction directory")
		return nil
	})
	if err == nil || !maps.Equal(before, addProjectSnapshot(t)) {
		t.Fatalf("unowned transaction directory was changed: %v", err)
	}
}

func TestGenerationPublicationContinuesBeforeMarkerActivation(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	unmarked := generationPrivatePrefix + strings.Repeat("Z", 26)
	if err := root.Mkdir(unmarked, 0700); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, generationTransactionPath)
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{{
			path: "luxo.lock", action: replaceGeneratedFile, data: []byte("next output"),
		}})
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "luxo.lock", "next output")
	assertPublicationContent(t, transaction.record(generationOwnerName), transaction.marker())
	if _, err := root.Lstat(unmarked); err != nil {
		t.Fatalf("unmarked directory was removed: %v", err)
	}
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationContinuesAfterMarkerDetach(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: "luxo.lock", action: replaceGeneratedFile, data: []byte("committed output"),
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
	if err := finishGenerationStages(root, journal); err != nil {
		t.Fatal(err)
	}
	if detached, err := detachGenerationTransaction(root, transaction, (*os.File).Sync); err == nil || detached {
		t.Fatalf("detached a transaction with private records: %t, %v", detached, err)
	}
	// A prior writer could detach the public pointer before pruning records.
	if err := root.Remove(generationTransactionPath); err != nil {
		t.Fatal(err)
	}
	if err := syncGenerationDirectory(root, "."); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(transaction.record(generationOwnerName)); err != nil {
		t.Fatal(err)
	}
	note := transaction.record("user-note")
	writeCoverageFile(t, note, "leave detached contents alone")
	assertPublicationMissing(t, generationTransactionPath)
	if err := withGenerationPublication(t.Context(), func() error {
		assertPublicationContent(t, "luxo.lock", "committed output")
		return publishGeneratedFiles(t.Context(), []generationFile{{
			path: "luxo.lock", action: replaceGeneratedFile, data: []byte("next output"),
		}})
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "luxo.lock", "next output")
	assertPublicationContent(t, note, "leave detached contents alone")
	if _, err := root.Lstat(transaction.record(generationJournalName)); err != nil {
		t.Fatalf("detached journal was removed: %v", err)
	}
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationPreservesConflictingActiveName(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, generationTransactionPath, transaction.marker())
	before := addProjectSnapshot(t)
	if _, err := beginGenerationTransaction(root); !errors.Is(err, os.ErrExist) {
		t.Fatalf("activation collision = %v", err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation used a copied marker from a different inode")
		return nil
	}); err == nil || !strings.Contains(err.Error(), "transaction owner") {
		t.Fatalf("copied marker recovery = %v", err)
	}
	if !maps.Equal(before, addProjectSnapshot(t)) {
		t.Fatal("conflicting active name or unrelated private directory changed")
	}
}

func TestGenerationPublicationChecksOwnershipBeforeDetaching(t *testing.T) {
	for _, test := range []string{"unknown record", "known record is a directory", "copied active marker", "missing active marker", "changed active marker contents"} {
		t.Run(test, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			switch test {
			case "unknown record":
				writeCoverageFile(t, transaction.record("user-note"), "leave intact")
			case "known record is a directory":
				writeCoverageFile(t, transaction.record(filepath.Join("old-0", "user-note")), "leave intact")
			case "copied active marker":
				if err := root.Remove(generationTransactionPath); err != nil {
					t.Fatal(err)
				}
				writeCoverageFile(t, generationTransactionPath, transaction.marker())
			case "missing active marker":
				if err := root.Remove(generationTransactionPath); err != nil {
					t.Fatal(err)
				}
			case "changed active marker contents":
				if err := root.WriteFile(generationTransactionPath, []byte("changed marker"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := addProjectSnapshot(t)
			if err := cleanGenerationTransaction(root, transaction); err == nil {
				t.Fatal("detached a transaction with inconsistent ownership or contents")
			}
			if !maps.Equal(before, addProjectSnapshot(t)) {
				t.Fatal("failed retirement changed the marker or private files")
			}
		})
	}
}

func TestGenerationOwnerMarkerMatchesWrittenIdentity(t *testing.T) {
	for _, test := range []struct{ name, path string }{
		{"generated length", generationPrivatePrefix + strings.Repeat("A", 26)},
		{"maximum marker", generationPrivatePrefix + strings.Repeat("B", generationMaxTokenLength)},
		{"multibyte path", generationPrivatePrefix + "目录"},
		{"oversized marker", generationPrivatePrefix + strings.Repeat("C", generationMaxTokenLength+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			transaction := generationOwnerFixture(t, root, test.path)
			if err := writeGenerationOwner(root, transaction); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, transaction.ownerPath, generationMarkerPrefix+test.path+"\n")
			owner, err := transaction.checkOwner(root)
			if err != nil || !os.SameFile(owner, transaction.owner) {
				t.Fatalf("written owner did not match transaction inode: %v", err)
			}
			if runtime.GOOS != "windows" && owner.Mode().Perm() != 0600 {
				t.Fatalf("owner permissions = %v, want 0600", owner.Mode().Perm())
			}
			if err := writeGenerationOwner(root, transaction); !errors.Is(err, os.ErrExist) {
				t.Fatalf("owner already present: %v", err)
			}
			assertPublicationContent(t, transaction.ownerPath, generationMarkerPrefix+test.path+"\n")
		})
	}
}

func generationOwnerFixture(t *testing.T, root *os.Root, path string) *generationTransaction {
	t.Helper()
	if err := root.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return newGenerationTransaction(path, directory, nil)
}

func TestGenerationOwnerMarkerAvoidsDuplicateHeapCopies(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction := generationOwnerFixture(t, root, generationPrivatePrefix+strings.Repeat("A", 26))
	measure := func(write func(*os.Root, *generationTransaction) error) float64 {
		return testing.AllocsPerRun(20, func() {
			if err := write(root, transaction); err != nil {
				t.Fatal(err)
			}
			if err := root.Remove(transaction.ownerPath); err != nil {
				t.Fatal(err)
			}
		})
	}
	ordinary := measure(writeGenerationOwnerWithMarkerString)
	current := measure(writeGenerationOwner)
	t.Logf("string marker: %g allocations, current: %g", ordinary, current)
	// Race instrumentation can move the write buffer to the heap.
	if current >= ordinary {
		t.Fatalf("owner marker allocations = %g, want fewer than %g", current, ordinary)
	}
}

func (transaction *generationTransaction) marker() string {
	return generationMarkerPrefix + transaction.path + "\n"
}

func writeGenerationOwnerWithMarkerString(root *os.Root, transaction *generationTransaction) error {
	if err := transaction.checkDirectory(root); err != nil {
		return err
	}
	file, err := root.OpenFile(transaction.ownerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	transaction.owner, err = file.Stat()
	if err == nil {
		err = writeNewGenerationData(file, []byte(transaction.marker()))
	}
	return errors.Join(err, file.Close())
}

func TestGenerationPublicationRejectsOversizedMarker(t *testing.T) {
	enterCacheGenerationScratch(t)
	marker := strings.Repeat("A", generationMaxMarkerSize+1)
	writeCoverageFile(t, generationTransactionPath, marker)
	if err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation accepted an oversized marker")
		return nil
	}); err == nil || !strings.Contains(err.Error(), "invalid generation transaction marker file") {
		t.Fatalf("oversized marker recovery = %v", err)
	}
	assertPublicationContent(t, generationTransactionPath, marker)
}

func TestGenerationPublicationRejectsInvalidRecoveryRecords(t *testing.T) {
	journal, err := json.Marshal(generationJournal{Format: generationFormat})
	if err != nil {
		t.Fatal(err)
	}
	newerJournal, err := json.Marshal(generationJournal{Format: rawGenerationPathFormat + 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, record, want string
		contents           []byte
	}{
		{"incomplete journal", generationJournalName, "read generation journal", []byte("{")},
		{"newer journal", generationJournalName, "unsupported generation journal format", newerJournal},
		{"incomplete commit marker", generationCommitName, "invalid generation marker", []byte("1")},
		{"oversized prepared marker", generationPreparedName, "invalid generation transaction marker file", []byte(strings.Repeat("1", generationMaxMarkerSize+1))},
		{"commit without preparation", generationCommitName, "inconsistent generation transaction markers", []byte(generationPhaseMarker)},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			writeCoverageFile(t, "luxo.lock", "retain current lock")
			transaction, err := beginGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			if test.record != generationJournalName {
				if err := saveGenerationRecord(root, transaction, generationJournalName, journal); err != nil {
					t.Fatal(err)
				}
			}
			if err := saveGenerationRecord(root, transaction, test.record, test.contents); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			err = withGenerationPublication(t.Context(), func() error {
				t.Error("generation proceeded before recovery")
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("recovery error = %v, want %q", err, test.want)
			}
			if !maps.Equal(before, addProjectSnapshot(t)) {
				t.Fatal("failed recovery changed project files")
			}
		})
	}
}

func TestGenerationPublicationPreservesUnownedDestinationDirectories(t *testing.T) {
	for _, stage := range []string{"planned directory became a file", "published directory was replaced"} {
		t.Run(stage, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			destination := filepath.FromSlash("lucis/probe/main.gen.go")
			directory := filepath.Dir(destination)
			operation := generationFile{path: destination, data: []byte("entry"), action: replaceGeneratedFile}
			journal, _ := planPublicationTest(t, root, []generationFile{operation})
			if stage == "published directory was replaced" {
				for _, planned := range journal.Directories {
					if err := createGenerationDirectory(root, journal.transaction, planned); err != nil {
						t.Fatal(err)
					}
				}
				if err := root.Rename(directory, "relocated"); err != nil {
					t.Fatal(err)
				}
			}
			writeCoverageFile(t, directory, "external file")
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, directory, "external file")
			assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenerationPublicationResumesRetiredDirectoryCleanup(t *testing.T) {
	for _, stage := range []string{"witness retained", "witness removed"} {
		t.Run(stage, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			if err := root.Mkdir("lucis", 0700); err != nil {
				t.Fatal(err)
			}
			destination := filepath.FromSlash("lucis/probe/main.gen.go")
			journal, _ := planPublicationTest(t, root, []generationFile{
				{path: destination, data: []byte("entry"), action: replaceGeneratedFile},
			})
			directory := journal.Directories[0]
			if err := createGenerationDirectory(root, journal.transaction, directory); err != nil {
				t.Fatal(err)
			}
			if err := saveGenerationRecord(root, journal.transaction, generationRollbackName, []byte(generationPhaseMarker)); err != nil {
				t.Fatal(err)
			}
			retired := retiredGenerationDirectoryPath(journal.transaction, directory)
			if err := root.Rename(directory.Path, retired); err != nil {
				t.Fatal(err)
			}
			if stage == "witness removed" {
				if err := root.Remove(filepath.Join(retired, directory.Witness)); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(directory.Path, "notes.txt")
			writeCoverageFile(t, path, "external file")
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, path, "external file")
			assertPublicationMissing(t, retired, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func TestGenerationPublicationPreservesUnownedStages(t *testing.T) {
	for _, state := range []string{"planned but unanchored", "replaced after staging"} {
		t.Run(state, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			operation := generationFile{path: "luxo.schema.json", data: []byte("schema"), action: replaceGeneratedFile}
			var journal generationJournal
			if state == "planned but unanchored" {
				journal, _ = planPublicationTest(t, root, []generationFile{operation})
			} else {
				var err error
				journal, err = prepareGenerationPublication(t.Context(), root, []generationFile{operation})
				if err != nil {
					t.Fatal(err)
				}
				if err := root.Remove(journal.Entries[0].Stage); err != nil {
					t.Fatal(err)
				}
			}
			unowned := journal.Entries[0].Stage
			writeCoverageFile(t, unowned, "external file")
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, unowned, "external file")
			assertPublicationMissing(t, generationTransactionPath, generationGuardPath, operation.path)
		})
	}
}

func TestGenerationPublicationPreservesOutputSymlinks(t *testing.T) {
	enterCacheGenerationScratch(t)
	generated := filepath.FromSlash("service/user/luxo/model.gen.go")
	schema := "luxo.schema.json"
	writeCoverageFile(t, filepath.FromSlash("state/model.go"), "old model")
	writeCoverageFile(t, filepath.FromSlash("state/schema.json"), "old schema")
	if err := os.MkdirAll(filepath.Dir(generated), 0755); err != nil {
		t.Fatal(err)
	}
	target, err := filepath.Abs(filepath.FromSlash("state/model.go"))
	if err != nil {
		t.Fatal(err)
	}
	makePublicationSymlink(t, target, generated)
	makePublicationSymlink(t, filepath.FromSlash("state/schema.json"), schema)
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{
			{path: generated, action: replaceGeneratedFile, data: []byte("new model")},
			{path: schema, action: replaceGeneratedFile, data: []byte("new schema")},
		})
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{generated, schema} {
		if _, err := os.Readlink(path); err != nil {
			t.Errorf("replacement removed symlink %s: %v", path, err)
		}
	}
	assertPublicationContent(t, "state/model.go", "new model")
	assertPublicationContent(t, "state/schema.json", "new schema")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationRejectsAliasedDestinations(t *testing.T) {
	for _, kind := range []string{"symlink", "symlink first", "two symlinks", "hard link"} {
		t.Run(kind, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			left := filepath.FromSlash("service/user/luxo/model.gen.go")
			right := filepath.FromSlash("service/user/luxo/schema.gen.go")
			writeCoverageFile(t, left, "old model")
			message := "duplicate generation destination"
			if kind == "hard link" {
				message = "aliases an existing destination"
				if err := os.Link(left, right); err != nil {
					t.Fatal(err)
				}
			} else {
				makePublicationSymlink(t, filepath.Base(left), right)
			}
			switch kind {
			case "symlink first":
				left, right = right, left
			case "two symlinks":
				alias := filepath.Join(filepath.Dir(left), "alias.gen.go")
				makePublicationSymlink(t, filepath.Base(left), alias)
				left = alias
			}
			before := addProjectSnapshot(t)
			err := withGenerationPublication(t.Context(), func() error {
				return publishGeneratedFiles(t.Context(), []generationFile{
					{path: left, action: replaceGeneratedFile, data: []byte("first")},
					{path: right, action: replaceGeneratedFile, data: []byte("second")},
				})
			})
			if err == nil || !strings.Contains(err.Error(), message) || !maps.Equal(before, addProjectSnapshot(t)) {
				t.Fatalf("aliased plans changed the project: %v", err)
			}
		})
	}
}

func TestInspectGenerationOperationsSkipsWithoutClaimingAPath(t *testing.T) {
	for _, mode := range []string{"direct", "skipped target"} {
		t.Run(mode, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			resolver := filepath.FromSlash("service/user/resolver/resolver.go")
			missing := filepath.FromSlash("service/user/luxo/stale.gen.go")
			changed := filepath.FromSlash("service/user/luxo/current.gen.go")
			writeCoverageFile(t, resolver, "developer code")
			writeCoverageFile(t, changed, "prior generated data")
			target := changed
			if mode == "skipped target" {
				alias := filepath.Join(filepath.Dir(missing), "alias.gen.go")
				makePublicationSymlink(t, filepath.Base(missing), alias)
				changed, target = alias, missing
			}
			operations := []generationFile{
				{path: resolver, action: createGeneratedFile},
				{path: missing, action: removeGeneratedFile},
				{path: changed, action: replaceGeneratedFile},
				{path: "luxo.schema.json", action: replaceGeneratedFile},
			}
			before := addProjectSnapshot(t)
			plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
			if err != nil || len(plan) != 2 || plan[0].operationIndex != 2 || plan[0].destination != target ||
				plan[1].operationIndex != 3 || plan[1].destination != "luxo.schema.json" {
				t.Fatalf("skipped operations affected prepared paths: %+v, %v", plan, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestInspectGenerationOperationsReportsSkippedLogicalDuplicateBeforeRootError(t *testing.T) {
	enterCacheGenerationScratch(t)
	resolver := filepath.FromSlash("service/user/resolver/resolver.go")
	writeCoverageFile(t, resolver, "keep developer code")
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			root.Close()
		}
	}()
	checkpoint := &cliTestCheckpoint{Context: t.Context(), at: 2, reached: func() {
		if err := root.Close(); err != nil {
			t.Fatal(err)
		}
		closed = true
	}}
	op := generationFile{path: resolver, action: createGeneratedFile}
	before := addProjectSnapshot(t)
	plan, err := inspectGenerationOperations(checkpoint, root, []generationFile{op, op}, nil, "")
	if !closed || plan != nil || err == nil || !strings.Contains(err.Error(), "invalid or duplicate generation operation") {
		t.Fatalf("duplicate skipped path should outrank the second root observation: %v, %v", plan, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRejectsOutputLinkOutsideRoot(t *testing.T) {
	enterCacheGenerationScratch(t)
	outside := filepath.FromSlash("outside/schema.json")
	writeCoverageFile(t, outside, "leave alone")
	if err := os.Mkdir("project", 0755); err != nil {
		t.Fatal(err)
	}
	t.Chdir("project")
	path := "luxo.schema.json"
	makePublicationSymlink(t, filepath.Join("..", outside), path)
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{{
			path: path, action: replaceGeneratedFile, data: []byte("attempt"),
		}})
	})
	if err == nil || !strings.Contains(err.Error(), "must target a project file") ||
		!maps.Equal(before, addProjectSnapshot(t)) {
		t.Fatalf("out-of-root link changed the project: %v", err)
	}
	assertPublicationContent(t, filepath.Join("..", outside), "leave alone")
}

func TestGenerationPublicationRollbackPreservesReplacedDestination(t *testing.T) {
	enterCacheGenerationScratch(t)
	path := "luxo.schema.json"
	writeCoverageFile(t, path, "previous")
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: path, action: replaceGeneratedFile, data: []byte("attempt"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationEntry(root, journal.transaction, journal.Entries[0]); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "external.json", "external replacement")
	if err := root.Rename("external.json", path); err != nil {
		t.Fatal(err)
	}
	err = withGenerationPublication(t.Context(), func() error {
		t.Error("generation proceeded despite changed recovery destination")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "changed outside the transaction") {
		t.Fatalf("unexpected recovery result: %v", err)
	}
	assertPublicationContent(t, path, "external replacement")
	assertPublicationMissing(t, generationGuardPath)
	if _, err := root.Stat(journal.transaction.record(generationJournalName)); err != nil {
		t.Fatalf("recoverable evidence was lost: %v", err)
	}
}

func TestGenerationPublicationRollbackPreservesNewUserFile(t *testing.T) {
	enterCacheGenerationScratch(t)
	path := filepath.FromSlash("service/user/resolver/resolver.go")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: path, action: createGeneratedFile, data: []byte("interrupted output"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationEntry(root, journal.transaction, journal.Entries[0]); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "user.json", "user copy")
	if err := root.Rename("user.json", path); err != nil {
		t.Fatal(err)
	}

	resumed := false
	if err := withGenerationPublication(t.Context(), func() error {
		resumed = true
		assertPublicationContent(t, path, "user copy")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !resumed {
		t.Fatal("generation did not resume after rollback")
	}
	assertPublicationContent(t, path, "user copy")
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationNeverFollowsRetargetedLinkInRollback(t *testing.T) {
	enterCacheGenerationScratch(t)
	path := "luxo.schema.json"
	writeCoverageFile(t, "original.json", "previous")
	writeCoverageFile(t, "unrelated.json", "leave alone")
	makePublicationSymlink(t, "original.json", path)
	root := openPublicationTestRoot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: path, action: replaceGeneratedFile, data: []byte("attempt"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(path); err != nil {
		t.Fatal(err)
	}
	makePublicationSymlink(t, "unrelated.json", path)
	if err := applyGenerationEntry(root, journal.transaction, journal.Entries[0]); err == nil {
		t.Fatal("publication accepted retargeted symlink")
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "original.json", "previous")
	assertPublicationContent(t, path, "leave alone")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func makePublicationSymlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows could not create a symlink: %v", err)
		}
		t.Fatal(err)
	}
}

func TestGenerationPublicationKeepsLinkTraversalOrder(t *testing.T) {
	for _, directoryExists := range []bool{true, false} {
		name := "existing component"
		if !directoryExists {
			name = "missing component"
		}
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			target := filepath.FromSlash("links/stored.json")
			writeCoverageFile(t, target, "old")
			if directoryExists {
				if err := os.Mkdir(filepath.FromSlash("links/hop"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.FromSlash("links/hop/../stored.json")
			makePublicationSymlink(t, link, "luxo.schema.json")
			err := withGenerationPublication(t.Context(), func() error {
				return publishGeneratedFiles(t.Context(), []generationFile{{
					path: "luxo.schema.json", data: []byte("new"), action: replaceGeneratedFile,
				}})
			})
			if directoryExists {
				if err != nil {
					t.Fatal(err)
				}
				assertPublicationContent(t, target, "new")
			} else {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing traversed component = %v", err)
				}
				assertPublicationContent(t, target, "old")
			}
			if got, err := os.Readlink("luxo.schema.json"); err != nil || got != link {
				t.Fatalf("schema link = %q, %v", got, err)
			}
			assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
		})
	}
}

func TestGenerationPublicationReportsNonDirectoryParent(t *testing.T) {
	enterCacheGenerationScratch(t)
	parent := filepath.FromSlash("service/user/luxo")
	writeCoverageFile(t, parent, "existing file")
	err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{{
			path: filepath.Join(parent, "model.gen.go"), data: []byte("new"), action: replaceGeneratedFile,
		}})
	})
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || !errors.Is(err, syscall.ENOTDIR) || pathErr.Path != parent {
		t.Fatalf("non-directory parent = %v, want ENOTDIR at %q", err, parent)
	}
	assertPublicationContent(t, parent, "existing file")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func planPublicationTest(t *testing.T, root *os.Root, operations []generationFile) (generationJournal, []plannedGenerationWrite) {
	t.Helper()
	plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	journal, writes, err := stageGenerationPlan(t.Context(), root, transaction, operations, plan, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return journal, writes
}

func TestGenerationPublicationPreservesLockSymlink(t *testing.T) {
	enterCacheGenerationScratch(t)
	target := filepath.FromSlash("locks/version/prior.lock")
	writeCoverageFile(t, target, "old lock")
	logical := filepath.FromSlash("locks/current/prior.lock")
	for _, link := range []struct{ target, path string }{
		{"version", filepath.FromSlash("locks/current")},
		{logical, "luxo.lock"},
	} {
		if err := os.Symlink(link.target, link.path); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("Windows could not create a symlink: %v", err)
			}
			t.Fatal(err)
		}
	}
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{
			{path: "luxo.lock", data: []byte("new lock"), action: replaceGeneratedFile},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if actual, err := os.Readlink("luxo.lock"); err != nil || actual != logical {
		t.Fatalf("generated lock symlink=%q, error=%v", actual, err)
	}
	assertPublicationContent(t, target, "new lock")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationGuardSpansProcesses(t *testing.T) {
	enterCacheGenerationScratch(t)
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		runPublicationGuardProbe(t, "blocked")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	runPublicationGuardProbe(t, "available")
	if !maps.Equal(before, addProjectSnapshot(t)) {
		t.Fatal("serialized generation left project lock artifacts")
	}
}

func TestGenerationPublicationPreservesUnownedGuard(t *testing.T) {
	for _, contents := range []string{"", "manually managed lock", strings.Repeat("?", len(generationGuardMarker))} {
		t.Run("contents="+contents, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			writeCoverageFile(t, generationGuardPath, contents)
			original, err := os.Lstat(generationGuardPath)
			if err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			err = withGenerationPublication(t.Context(), func() error {
				t.Error("unowned guard admitted a generation")
				return nil
			})
			if err == nil || !maps.Equal(before, addProjectSnapshot(t)) {
				t.Fatalf("generation changed a preexisting guard: %v", err)
			}
			retained, err := os.Lstat(generationGuardPath)
			if err != nil || !os.SameFile(original, retained) {
				t.Fatalf("generation replaced the guard identity: %v", err)
			}
		})
	}
}

func TestGenerationPublicationReusesOwnedGuard(t *testing.T) {
	enterCacheGenerationScratch(t)
	before := addProjectSnapshot(t)
	writeCoverageFile(t, generationGuardPath, generationGuardMarker)
	original, err := os.Lstat(generationGuardPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		held, err := os.Lstat(generationGuardPath)
		if err != nil || !os.SameFile(original, held) {
			t.Fatalf("generation did not use the recorded guard: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, addProjectSnapshot(t)) {
		t.Fatal("using the recorded guard left project lock artifacts")
	}
}

func TestGenerationPublicationGuardProbe(t *testing.T) {
	expectation := os.Getenv("LUXO_TEST_GENERATION_GUARD")
	if expectation == "" {
		t.Skip("subprocess probe")
	}
	entered := false
	timeout := 10 * time.Second
	if expectation == "blocked" {
		timeout = 50 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	err := withGenerationPublication(ctx, func() error {
		entered = true
		return nil
	})
	if expectation == "blocked" {
		if entered || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("competing process entered=%v, err=%v", entered, err)
		}
		return
	}
	if !entered || err != nil {
		t.Fatalf("released project entered=%v, err=%v", entered, err)
	}
}

func runPublicationGuardProbe(t *testing.T, expectation string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestGenerationPublicationGuardProbe$")
	command.Env = append(os.Environ(), "LUXO_TEST_GENERATION_GUARD="+expectation)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generation guard probe %s: %v\n%s", expectation, err, output)
	}
}

func openPublicationTestRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := openGenerationRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}

func publicationTestOperations(t *testing.T) []generationFile {
	t.Helper()
	for path, contents := range map[string]string{
		"luxo.lock":                         "old lock",
		"service/user/luxo/model.gen.go":    "old model",
		"service/user/resolver/resolver.go": "developer code",
		"lucis/old/main.gen.go":             publicationTestGeneratedHeader + "old entry",
	} {
		writeCoverageFile(t, filepath.FromSlash(path), contents)
	}
	return []generationFile{
		{path: "luxo.lock", data: []byte("new lock"), action: replaceGeneratedFile},
		{path: filepath.FromSlash("service/user/luxo/model.gen.go"), data: []byte("new model"), action: replaceGeneratedFile},
		{path: filepath.FromSlash("service/user/resolver/resolver.go"), data: []byte("stub"), action: createGeneratedFile},
		{path: filepath.FromSlash("service/order/resolver/resolver.go"), data: []byte("new stub"), action: createGeneratedFile},
		{path: filepath.FromSlash("service/order/luxo/model.gen.go"), data: []byte("first model"), action: replaceGeneratedFile},
		{path: filepath.FromSlash("lucis/old/main.gen.go"), action: removeGeneratedFile},
	}
}

const publicationTestGeneratedHeader = "// Code generated by luxo. DO NOT EDIT.\n"

func assertPublicationCommitted(t *testing.T) {
	t.Helper()
	assertPublicationCommittedOutputs(t)
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func assertPublicationCommittedOutputs(t *testing.T) {
	t.Helper()
	assertPublicationContent(t, "luxo.lock", "new lock")
	assertPublicationContent(t, "service/user/luxo/model.gen.go", "new model")
	assertPublicationContent(t, "service/user/resolver/resolver.go", "developer code")
	assertPublicationContent(t, "service/order/resolver/resolver.go", "new stub")
	assertPublicationContent(t, "service/order/luxo/model.gen.go", "first model")
	assertPublicationMissing(t, "lucis/old/main.gen.go")
}

func assertPublicationContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func assertPublicationMissing(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(filepath.FromSlash(path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists or could not be checked: %v", path, err)
		}
	}
}

func TestGenerationPublicationRejectsReplacedPrivateStagingDirectory(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := publicationTestOperations(t)
	plan, err := inspectGenerationOperations(t.Context(), root, operations, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	original := transaction.path + "-saved"
	if err := root.Rename(transaction.path, original); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, filepath.Join(transaction.path, "note"), "new directory's contents")

	before := addProjectSnapshot(t)
	_, _, err = stageGenerationPlan(t.Context(), root, transaction, operations, plan, nil, nil, nil)
	assertAddProjectSnapshot(t, before)
	if err == nil || !strings.Contains(err.Error(), "transaction directory changed") {
		t.Fatalf("planning with a replaced private directory returned %v", err)
	}

	if err := root.Remove(filepath.Join(transaction.path, "note")); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(transaction.path); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(original, transaction.path); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, generationTransactionPath, transaction.path)
}

func TestGenerationPublicationRejectsDanglingTransactionMarkers(t *testing.T) {
	const validPath = generationPrivatePrefix + "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, test := range []struct {
		name, privatePath string
		createDirectory   bool
		wantMissing       bool
	}{
		{"invalid private name", generationPrivatePrefix + "ABCDEFGHIJKLMNOPQRSTUVWXY!", false, false},
		{"missing directory", validPath, false, true},
		{"missing owner", validPath, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			if test.createDirectory {
				if err := root.Mkdir(test.privatePath, 0700); err != nil {
					t.Fatal(err)
				}
			}
			writeCoverageFile(t, generationTransactionPath, generationMarkerPrefix+test.privatePath+"\n")
			before := addProjectSnapshot(t)
			err := withGenerationPublication(t.Context(), func() error {
				t.Error("generation ran with an invalid recovery marker")
				return nil
			})
			if test.wantMissing {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("recovery error = %v, want missing transaction or owner", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "invalid generation transaction marker") {
				t.Fatalf("recovery error = %v, want invalid marker", err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestGenerationPublicationRejectsMarkerChangesAfterStat(t *testing.T) {
	for _, test := range []struct {
		name, want string
		replace    bool
	}{
		{"replacement inode", "marker changed while opening", true},
		{"same inode with different length", "marker size changed while reading", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			writeCoverageFile(t, generationTransactionPath, "original marker")
			observed, err := root.Lstat(generationTransactionPath)
			if err != nil {
				t.Fatal(err)
			}
			if test.replace {
				if err := root.Rename(generationTransactionPath, "original-marker"); err != nil {
					t.Fatal(err)
				}
			}
			const changed = "new marker with more bytes"
			if err := root.WriteFile(generationTransactionPath, []byte(changed), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := readGenerationMarker(root, generationTransactionPath, observed)
			if err == nil || !strings.Contains(err.Error(), test.want) || got != "" {
				t.Fatalf("read changed marker = %q, %v, want %q", got, err, test.want)
			}
			assertPublicationContent(t, generationTransactionPath, changed)
		})
	}
}

func TestGenerationPublicationRejectsDirectoryRecordBeforePruning(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveGenerationRecord(root, transaction, generationPreparedName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(transaction.record("old-blocked"), 0700); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	confirmed := false
	err = pruneGenerationTransaction(root, transaction, func(*os.Root, string) error {
		confirmed = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "unrecognized generation transaction object") || confirmed {
		t.Fatalf("pruning a directory record = %v, confirmed = %t", err, confirmed)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationContent(t, transaction.record(generationPreparedName), generationPhaseMarker)
	assertPublicationContent(t, generationTransactionPath, transaction.marker())
}

func TestGenerationPublicationPreservesPrivateRecordReplacedDuringCleanup(t *testing.T) {
	t.Run("small inventory", func(t *testing.T) {
		testGenerationPublicationPreservesPrivateRecordReplacedDuringCleanup(t, 0)
	})
	t.Run("batch inventory", func(t *testing.T) {
		testGenerationPublicationPreservesPrivateRecordReplacedDuringCleanup(t, 16)
	})
}

func testGenerationPublicationPreservesPrivateRecordReplacedDuringCleanup(t *testing.T, backups int) {
	t.Helper()
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveGenerationRecord(root, transaction, generationPreparedName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	for index := range backups {
		name := "old-" + strconv.Itoa(index)
		if err := root.WriteFile(transaction.record(name), []byte("backup"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const saved = "saved-prepared-record"
	const replacement = "retained replacement"
	err = pruneGenerationTransaction(root, transaction, func(records *os.Root, path string) error {
		if err := records.Rename(generationPreparedName, saved); err != nil {
			t.Fatal(err)
		}
		if err := records.WriteFile(generationPreparedName, []byte(replacement), 0600); err != nil {
			t.Fatal(err)
		}
		return syncGenerationDirectory(records, path)
	})
	if err == nil || !strings.Contains(err.Error(), "record changed before removal") {
		t.Fatalf("pruning a replaced record = %v", err)
	}
	assertPublicationContent(t, generationTransactionPath, transaction.marker())
	assertPublicationContent(t, transaction.record(generationPreparedName), replacement)
	assertPublicationContent(t, transaction.record(saved), generationPhaseMarker)

	if err := root.Remove(transaction.record(generationPreparedName)); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(transaction.record(saved), transaction.record(generationPreparedName)); err != nil {
		t.Fatal(err)
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, generationTransactionPath, transaction.path)
}

func TestGenerationPublicationRecoversWithoutLocalStageNames(t *testing.T) {
	for _, phase := range []string{"prepared rollback", "partial rollback", "commit"} {
		t.Run(phase, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			operations := publicationTestOperations(t)
			before := addProjectSnapshot(t)
			root := openPublicationTestRoot(t)
			journal, err := prepareGenerationPublication(t.Context(), root, operations)
			if err != nil {
				t.Fatal(err)
			}
			entry := removeLocalGenerationStageNames(t, root, journal)
			if phase == "commit" {
				if err := commitGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
					t.Fatal(err)
				}
				assertPublicationCommitted(t)
			} else {
				if phase == "partial rollback" {
					if err := applyGenerationEntry(root, journal.transaction, entry); err != nil {
						t.Fatal(err)
					}
					assertPublicationContent(t, entry.Destination, "new stub")
				}
				if err := restoreGenerationPublication(root); err != nil {
					t.Fatal(err)
				}
				assertAddProjectSnapshot(t, before)
			}
			assertPublicationMissing(t, generationTransactionPath, journal.transaction.path)
		})
	}
}

func removeLocalGenerationStageNames(t *testing.T, root *os.Root, journal generationJournal) generationEntry {
	t.Helper()
	var first generationEntry
	for _, entry := range journal.Entries {
		if entry.Backup != "" || entry.Stage == "" {
			continue
		}
		stage := filepath.Join(filepath.Dir(entry.Destination), entry.Stage)
		anchor, err := root.Lstat(journal.transaction.record(entry.Stage))
		if err != nil {
			t.Fatal(err)
		}
		staged, err := root.Lstat(stage)
		if err != nil || !os.SameFile(anchor, staged) {
			t.Fatalf("local staging name and private anchor differ: %v", err)
		}
		if err := root.Remove(stage); err != nil {
			t.Fatal(err)
		}
		if first.Stage == "" && entry.Action == createGeneratedFile {
			first = entry
		}
	}
	if first.Stage == "" {
		t.Fatal("fixture did not stage a new create-only output")
	}
	return first
}

const (
	publicationExitPhase    = "LUXO_TEST_PUBLICATION_EXIT_PHASE"
	publicationExitCode     = 86
	publicationExitResolver = "service/probe/resolver/resolver.go"
)

func TestGenerationPublicationRecoversAfterProcessExit(t *testing.T) {
	if phase := os.Getenv(publicationExitPhase); phase != "" {
		exitGenerationPublicationAtPhase(t, phase)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"prepared", "partially applied", "committed"} {
		t.Run(phase, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			writeCoverageFile(t, "project-notes.txt", "keep user data")
			writeCoverageFile(t, "luxo.schema.json", "prior schema")
			writeCoverageFile(t, "luxo.lock", "prior lock")
			prior := addProjectSnapshot(t)
			command := exec.CommandContext(t.Context(), executable, "-test.run=^TestGenerationPublicationRecoversAfterProcessExit$")
			command.Env = append(command.Environ(), publicationExitPhase+"="+phase)
			output, err := command.CombinedOutput()
			var status *exec.ExitError
			if !errors.As(err, &status) || status.ExitCode() != publicationExitCode {
				t.Fatalf("child stopped at the wrong boundary: %v\n%s", err, output)
			}
			transaction, err := loadGenerationTransaction(root)
			if err != nil || transaction == nil {
				t.Fatalf("process exit did not preserve a recoverable transaction: %v", err)
			}
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if phase == "committed" {
				assertPublicationContent(t, filepath.FromSlash(publicationExitResolver), "new resolver")
				assertPublicationContent(t, "luxo.schema.json", "new schema")
				assertPublicationContent(t, "luxo.lock", "new lock")
				assertPublicationContent(t, "project-notes.txt", "keep user data")
			} else {
				assertAddProjectSnapshot(t, prior)
			}
			assertPublicationMissing(t, generationGuardPath, generationTransactionPath, transaction.path)
		})
	}
}

func exitGenerationPublicationAtPhase(t *testing.T, phase string) {
	t.Helper()
	root := openPublicationTestRoot(t)
	resolver := filepath.FromSlash(publicationExitResolver)
	operations := []generationFile{
		{path: resolver, data: []byte("new resolver"), action: createGeneratedFile},
		{path: "luxo.schema.json", data: []byte("new schema"), action: replaceGeneratedFile},
		{path: "luxo.lock", data: []byte("new lock"), action: replaceGeneratedFile},
	}
	err := withGenerationPublication(t.Context(), func() error {
		journal, err := prepareGenerationPublication(t.Context(), root, operations)
		if err != nil {
			return err
		}
		entry := removeLocalGenerationStageNames(t, root, journal)
		switch phase {
		case "prepared":
		case "partially applied":
			if err := applyGenerationEntry(root, journal.transaction, entry); err != nil {
				return err
			}
			assertPublicationContent(t, resolver, "new resolver")
		case "committed":
			if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
				return err
			}
			if err := saveGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
				return err
			}
		default:
			t.Fatalf("unknown exit checkpoint %q", phase)
		}
		os.Exit(publicationExitCode)
		return nil
	})
	t.Fatalf("child failed to reach the exit checkpoint: %v", err)
}

func TestGenerationInstallConsumesPrivateSlot(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction := &generationTransaction{path: "transaction"}
	if err := root.Mkdir(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(transaction.record("stage"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	install := transaction.record(generationInstallName)
	for _, stale := range []bool{false, true} {
		if err := root.WriteFile("target", []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if stale {
			if err := root.Link("target", install); err != nil {
				t.Fatal(err)
			}
		}
		if err := replaceGenerationEntry(root, transaction, "stage", "target", false); err != nil {
			t.Fatal(err)
		}
		if data, err := root.ReadFile("target"); err != nil || string(data) != "new" {
			t.Fatalf("published bytes = %q, err = %v", data, err)
		}
		if _, err := root.Lstat(install); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("install was not consumed: %v", err)
		}
		if err := root.Remove("target"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerationInstallReportsBlockedCleanupFirst(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction := &generationTransaction{path: "transaction"}
	install := transaction.record(generationInstallName)
	if err := root.MkdirAll(install, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(install, "sentinel")
	if err := root.WriteFile(sentinel, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	var want, got *os.PathError
	if err := root.Remove(install); !errors.As(err, &want) {
		t.Fatalf("expected an error removing the nonempty install directory: %v", err)
	}
	err = replaceGenerationEntry(root, transaction, "missing", "target", false)
	if !errors.As(err, &got) || got.Op != want.Op || got.Path != want.Path || !errors.Is(err, want.Err) {
		t.Fatalf("replacement error = %v, want removal error %v", err, want)
	}
	if data, err := root.ReadFile(sentinel); err != nil || string(data) != "preserve" {
		t.Fatalf("install sentinel changed: %q, %v", data, err)
	}
}

func TestGenerationTransactionMarkerMatchesExactly(t *testing.T) {
	for _, path := range []string{generationPrivatePrefix + strings.Repeat("A", 26), generationPrivatePrefix + strings.Repeat("Z", generationMaxTokenLength), "bytes-\x00\xff\npath"} {
		transaction := &generationTransaction{path: path}
		marker := generationMarkerPrefix + path + "\n"
		for _, test := range []struct {
			name string
			text string
			want bool
		}{
			{"exact", marker, true},
			{"empty", "", false},
			{"missing prefix", path + "\n", false},
			{"changed prefix", "L" + marker[1:], false},
			{"missing newline", generationMarkerPrefix + path, false},
			{"replaced newline", marker[:len(marker)-1] + "x", false},
			{"extra newline", marker + "\n", false},
			{"leading byte", "x" + marker, false},
			{"trailing byte", marker + "x", false},
			{"different path", generationMarkerPrefix + path + "x\n", false},
			{"same length but different path", generationMarkerPrefix + "x" + path[1:] + "\n", false},
			{"prefix only", generationMarkerPrefix, false},
			{"missing path", generationMarkerPrefix + "\n", false},
		} {
			t.Run(test.name, func(t *testing.T) {
				if got := transaction.matchesMarker([]byte(test.text)); got != test.want {
					t.Fatalf("matchesMarker(%q) for %q = %v, want %v", test.text, path, got, test.want)
				}
			})
		}
	}
}

func TestGenerationRecordInventoryKeepsIndependentFreshIdentities(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	records, err := transaction.openRecordsRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer records.Close()
	if err := records.WriteFile("old-0", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := listGenerationRecords(records, transaction)
	if err != nil || len(first) != 1 || first[0].Name() != "old-0" {
		t.Fatalf("first inventory = %v, %v", first, err)
	}
	for _, unused := range first[len(first):cap(first)] {
		var empty generationRecord
		if unused != empty {
			t.Fatal("filtered inventory retained an unused metadata reference")
		}
	}
	if err := root.Rename(transaction.record("old-0"), "retained"); err != nil {
		t.Fatal(err)
	}
	if err := records.WriteFile("old-0", []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := listGenerationRecords(records, transaction)
	if err != nil || len(second) != 1 || second[0].Name() != "old-0" {
		t.Fatalf("second inventory = %v, %v", second, err)
	}
	current, err := records.Lstat("old-0")
	if err != nil || matchesGenerationRecord(first[0], current) || !matchesGenerationRecord(second[0], current) {
		t.Fatalf("second inventory reused the earlier identity: %v, %v, %v", first, second, err)
	}
	retained, err := root.Lstat("retained")
	if err != nil || !matchesGenerationRecord(first[0], retained) {
		t.Fatalf("later inventory changed the earlier snapshot: %v", err)
	}
}

func TestGenerationTransactionMarkerMatchAllocations(t *testing.T) {
	transaction := &generationTransaction{path: generationPrivatePrefix + strings.Repeat("A", generationMaxTokenLength)}
	marker := transaction.marker()
	for _, text := range []string{marker, marker + "\n", generationMarkerPrefix + transaction.path + "x\n"} {
		want := text == marker
		if got := testing.AllocsPerRun(100, func() {
			if transaction.matchesMarker([]byte(text)) != want {
				t.Fatal("marker comparison changed while measuring allocations")
			}
		}); got != 0 {
			t.Errorf("marker comparison allocated %g times, want 0", got)
		}
	}
}

func TestGenerationMarkerReadsUseIndependentBuffers(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	start, results := make(chan struct{}), make(chan error, 8)
	for range 8 {
		go func() {
			<-start
			for range 8 {
				if err := checkActiveGenerationTransaction(root, transaction); err != nil {
					results <- err
					return
				}
			}
			results <- nil
		}()
	}
	close(start)
	for range 8 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestGenerationPublicationRejectsExactMarkerFormatChanges(t *testing.T) {
	for _, phase := range []string{"activation", "retirement"} {
		for _, format := range []string{"missing prefix", "missing newline", "extra newline", "different path"} {
			t.Run(phase+"/"+format, func(t *testing.T) {
				assertGenerationMarkerFormatRejected(t, phase, format)
			})
		}
	}
}

func assertGenerationMarkerFormatRejected(t *testing.T, phase, format string) {
	t.Helper()
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	if phase == "retirement" {
		if err := activateGenerationTransaction(root, transaction); err != nil {
			t.Fatal(err)
		}
	}
	marker := transaction.marker()
	switch format {
	case "missing prefix":
		marker = transaction.path + "\n"
	case "missing newline":
		marker = generationMarkerPrefix + transaction.path
	case "extra newline":
		marker += "\n"
	case "different path":
		marker = generationMarkerPrefix + transaction.path + "x\n"
	}
	if err := root.WriteFile(transaction.record(generationOwnerName), []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	want := "generation transaction owner changed before activation"
	if phase == "activation" {
		err = activateGenerationTransaction(root, transaction)
	} else {
		err = cleanGenerationTransaction(root, transaction)
		want = "generation transaction marker changed before retirement"
	}
	if err == nil || !strings.Contains(err.Error(), want) || !maps.Equal(before, addProjectSnapshot(t)) {
		t.Fatalf("changed marker %q at %s: error=%v, want %q and unchanged project", format, phase, err, want)
	}
}

func TestGenerationEntryApplierInstallRecordText(t *testing.T) {
	var applier generationEntryApplier
	for _, path := range []string{generationPrivatePrefix + strings.Repeat("A", 26), generationPrivatePrefix + strings.Repeat("B", 26), "parent/../private", "bytes-\x00\xff"} {
		transaction := &generationTransaction{path: path}
		want := filepath.Join(path, generationInstallName)
		for range 2 {
			if got := applier.installRecord(transaction); got != want {
				t.Fatalf("install record for %q = %q, want %q", path, got, want)
			}
		}
	}
}

func TestGenerationEntryApplierInstallRecordAllocations(t *testing.T) {
	transaction := &generationTransaction{path: generationPrivatePrefix + strings.Repeat("A", 26)}
	var applier generationEntryApplier
	want := transaction.record(generationInstallName)
	if got := applier.installRecord(transaction); got != want {
		t.Fatal("initial install record differs")
	}
	allocations := testing.AllocsPerRun(100, func() {
		if got := applier.installRecord(transaction); got != want {
			t.Fatal("repeated install record differs")
		}
	})
	if allocations != 0 {
		t.Fatalf("repeated install path allocated %g times, want 0", allocations)
	}
}

func TestGenerationPublicationApplierFollowsEachTransaction(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := withGenerationProject(t.Context(), func(root *os.Root) error {
		var applier generationEntryApplier
		for range 2 {
			operations := publicationTestOperations(t)
			journal, err := prepareGenerationPublication(t.Context(), root, operations)
			if err != nil {
				return err
			}
			if err := commitGenerationPublication(t.Context(), root, journal, applier.apply); err != nil {
				return err
			}
			assertPublicationCommittedOutputs(t)
			assertPublicationMissing(t, generationTransactionPath)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func TestGenerationPlanReserveKeepsExistingWrites(t *testing.T) {
	content := []byte("kept source")
	var plan generationPlan
	plan.write("prior.gen.go", content, replaceGeneratedFile, "prior error", generatedFileAdded)
	beforeNotice := plan.notices[0]
	plan.reserveInitialWrites(8)
	if len(plan.files) != 1 || len(plan.notices) != 1 || plan.notices[0] != beforeNotice {
		t.Fatal("reserving a batch changed pending writes or notices")
	}
	previous := plan.files[0]
	if previous.path != "prior.gen.go" || string(previous.data) != string(content) || previous.action != replaceGeneratedFile || previous.errorContext != "prior error" {
		t.Fatal("reserving a batch changed the previous write")
	}
	fileCapacity, noticeCapacity := cap(plan.files), cap(plan.notices)
	plan.reserveInitialWrites(0)
	if cap(plan.files) != fileCapacity || cap(plan.notices) != noticeCapacity {
		t.Fatal("empty batch changed capacities")
	}
}

func TestGenerationPlanBatchAllocations(t *testing.T) {
	var paths [56]string
	for i := range paths {
		paths[i] = "generated.gen.go"
	}
	measure := func(reserve bool) float64 {
		return testing.AllocsPerRun(25, func() {
			var plan generationPlan
			for start := 0; start < len(paths); start += 7 {
				if reserve {
					plan.reserveInitialWrites(7)
				}
				for _, path := range paths[start : start+7] {
					plan.write(path, nil, replaceGeneratedFile, "write", generatedFileAdded)
				}
			}
			if len(plan.files) != len(paths) || len(plan.notices) != len(paths) {
				t.Fatal("batch planning lost writes or notices")
			}
		})
	}
	ordinary, reserved := measure(false), measure(true)
	t.Logf("ordinary=%g allocations, reserved=%g", ordinary, reserved)
	if reserved >= ordinary {
		t.Fatalf("reserving known batches did not reduce allocation: %g >= %g", reserved, ordinary)
	}
}

func TestGenerationPlanInitialReserveMatchesAppendCapacity(t *testing.T) {
	for _, prefix := range []bool{false, true} {
		for _, count := range []int{1, 2, 3, 6, 7, 8, 9, 16, 31, 64, 65, 129} {
			var ordinary, reserved generationPlan
			if prefix {
				ordinary.write("existing", nil, replaceGeneratedFile, "existing", "")
				reserved.write("existing", nil, replaceGeneratedFile, "existing", "")
			}
			for range 3 {
				reserved.reserveInitialWrites(count)
				for range count {
					ordinary.write("generated", nil, replaceGeneratedFile, "write", generatedFileAdded)
					reserved.write("generated", nil, replaceGeneratedFile, "write", generatedFileAdded)
				}
				if cap(ordinary.files) != cap(reserved.files) || cap(ordinary.notices) != cap(reserved.notices) {
					t.Fatalf("prefix=%v, batch=%d: ordinary capacity=(%d,%d), reserved=(%d,%d)", prefix, count, cap(ordinary.files), cap(ordinary.notices), cap(reserved.files), cap(reserved.notices))
				}
			}
		}
	}
}

func TestGenerationAnchorPathReadsReplacementIdentity(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "source", "original inode")
	original, err := root.Lstat("source")
	if err != nil {
		t.Fatal(err)
	}
	path := transaction.record("old-0")
	if err := root.Link("source", path); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(path, transaction.record("saved-original")); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(path, []byte("replacement inode"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := generationAnchorAt(root, path, "old-0")
	current, currentErr := root.Lstat(path)
	if err != nil || currentErr != nil || !sameGenerationPath(got, current) || sameGenerationPath(got, original) {
		t.Fatalf("anchor did not observe the current name: %v, %v", err, currentErr)
	}
	assertPublicationContent(t, "source", "original inode")
	assertPublicationContent(t, transaction.record("saved-original"), "original inode")
	assertPublicationContent(t, path, "replacement inode")
}

func TestGenerationAnchorPathRejectsChangedType(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "source", "original inode")
	path := transaction.record("old-0")
	if err := root.Link("source", path); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if info, err := generationAnchorAt(root, path, "old-0"); info != nil || err == nil || !strings.Contains(err.Error(), `generation recovery anchor "old-0" is not a regular file`) {
		t.Fatalf("changed anchor type = %v, %v", info, err)
	}
	if info, err := root.Lstat(path); err != nil || !info.IsDir() {
		t.Fatalf("changed directory was modified: %v, %v", info, err)
	}
	assertPublicationContent(t, "source", "original inode")
}

func TestGenerationAnchorPathPreservesLookupFailures(t *testing.T) {
	enterCacheGenerationScratch(t)
	root, err := openGenerationRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	path := transaction.record("old-0")
	assertGenerationAnchorLookupFailure(t, root, path, "old-0", os.ErrNotExist)
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	assertGenerationAnchorLookupFailure(t, root, path, "old-0", os.ErrClosed)
	if info, err := generationAnchor(root, transaction, ""); info != nil || err != nil {
		t.Fatalf("empty anchor must not observe the closed Root: %v, %v", info, err)
	}
}

func assertGenerationAnchorLookupFailure(t *testing.T, root *os.Root, path, name string, want error) {
	t.Helper()
	_, direct := root.Lstat(path)
	_, got := generationAnchorAt(root, path, name)
	var directPath, gotPath *os.PathError
	if !errors.Is(got, want) || !errors.As(direct, &directPath) || !errors.As(got, &gotPath) || directPath.Op != gotPath.Op || directPath.Path != gotPath.Path || direct.Error() != got.Error() {
		t.Fatalf("anchor lookup error = %v, want unchanged Root error %v", got, direct)
	}
}

func TestGenerationPublicationKeepsAnchorLinkFailure(t *testing.T) {
	for _, phase := range []string{"backup", "new-file"} {
		t.Run(phase, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			transaction, err := prepareGenerationTransaction(root)
			if err != nil {
				t.Fatal(err)
			}
			writeCoverageFile(t, "luxo.lock", "original source")
			original, err := root.Lstat("luxo.lock")
			if err != nil {
				t.Fatal(err)
			}
			name := "old-0"
			if phase == "new-file" {
				name = ".luxo-stage-" + strings.Repeat("A", 26)
			}
			writeCoverageFile(t, transaction.record(name), "unowned anchor")
			before := addProjectSnapshot(t)
			if phase == "backup" {
				_, err = stageGenerationEntry(root, transaction, generationFile{path: "luxo.lock", action: replaceGeneratedFile, data: []byte("next source")}, "luxo.lock", original, 0, nil)
			} else {
				file, openErr := root.Open("luxo.lock")
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer file.Close()
				owned, statErr := captureGenerationFileIdentity(file)
				if statErr != nil {
					t.Fatal(statErr)
				}
				records, openErr := transaction.openStageDirectory(root)
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer records.Close()
				err = anchorNewGenerationFileAt(root, records, transaction.record(generationPendingLinkName), "luxo.lock", name, owned)
			}
			if !errors.Is(err, os.ErrExist) || strings.Contains(err.Error(), "changed while") || !maps.Equal(before, addProjectSnapshot(t)) {
				t.Fatalf("%s Link error = %v; source and unowned anchor must remain unchanged", phase, err)
			}
			current, statErr := root.Lstat("luxo.lock")
			if statErr != nil || !sameGenerationPath(current, original) {
				t.Fatalf("Link failure replaced the original inode: %v", statErr)
			}
		})
	}
}

func TestGenerationAnchorPathReuseAllocationDifference(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "source", "original source")
	path := transaction.record("old-0")
	if err := root.Link("source", path); err != nil {
		t.Fatal(err)
	}
	measure := func(read func() (os.FileInfo, error)) float64 {
		return testing.AllocsPerRun(25, func() {
			info, err := read()
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("anchor lookup = %v, %v", info, err)
			}
		})
	}
	ordinary := measure(func() (os.FileInfo, error) { return generationAnchor(root, transaction, "old-0") })
	reused := measure(func() (os.FileInfo, error) { return generationAnchorAt(root, path, "old-0") })
	t.Logf("ordinary=%g allocations, reused=%g", ordinary, reused)
	if ordinary-reused != 1 {
		t.Fatalf("private path reuse must remove only its string allocation: %g - %g", ordinary, reused)
	}
}

func TestGenerationEntryRecordTextKeepsJournalBytes(t *testing.T) {
	entry := generationEntry{Path: "luxo.lock", Destination: "luxo.lock", Action: replaceGeneratedFile,
		Stage: ".luxo-stage-ABCDEFGHIJKLMNOPQRSTUVWXYZ", Backup: "old-0", errorContext: "not persisted",
		stageRecordPath: "unpersisted stage", backupRecordPath: "unpersisted backup"}
	journal := generationJournal{Format: generationFormat, Entries: []generationEntry{entry}}
	want := `{"Format":3,"Entries":[{"Path":"luxo.lock","Destination":"luxo.lock","Action":0,"Stage":".luxo-stage-ABCDEFGHIJKLMNOPQRSTUVWXYZ","Backup":"old-0"}],"Directories":null}`
	encoded, err := json.Marshal(journal)
	if err != nil || string(encoded) != want {
		t.Fatalf("journal bytes changed: %s %v", encoded, err)
	}
	var recovered generationJournal
	if err := json.Unmarshal(encoded, &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered.Entries[0].stageRecordPath != "" || recovered.Entries[0].backupRecordPath != "" {
		t.Fatal("derived path text entered the recovery format")
	}
	replayed, err := json.Marshal(recovered)
	if err != nil || string(replayed) != want {
		t.Fatalf("recovery changed journal bytes: %s %v", replayed, err)
	}
}

func TestGenerationTransactionReusesFixedPublicationPaths(t *testing.T) {
	name := generationPrivatePrefix + strings.Repeat("A", 26)
	var transaction *generationTransaction
	var paths [3]string
	allocations := testing.AllocsPerRun(100, func() {
		transaction = newGenerationTransaction(name, nil, nil)
		paths[0] = transaction.record(generationJournalName)
		paths[1] = transaction.record(generationPreparedName)
		paths[2] = transaction.record(generationCommitName)
	})
	if allocations > 2 {
		t.Fatalf("transaction and fixed paths allocated %g times, want at most two", allocations)
	}
	if want := filepath.Join(name, generationOwnerName); transaction.ownerPath != want {
		t.Fatalf("owner path = %q, want %q", transaction.ownerPath, want)
	}
	for index, record := range [...]string{generationJournalName, generationPreparedName, generationCommitName} {
		if want := filepath.Join(name, record); paths[index] != want {
			t.Fatalf("phase record = %q, want %q", paths[index], want)
		}
	}
	if got, want := transaction.record(generationRollbackName), filepath.Join(name, generationRollbackName); got != want {
		t.Fatalf("rollback path = %q, want %q", got, want)
	}
	transaction.path = generationPrivatePrefix + strings.Repeat("B", generationMaxTokenLength)
	if got, want := transaction.record(generationPreparedName), filepath.Join(transaction.path, generationPreparedName); got != want {
		t.Fatalf("phase record followed the prior transaction name: %q, want %q", got, want)
	}
}

func TestGenerationTransactionJoinsPathsDuringRecovery(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	private := generationPrivatePrefix + strings.Repeat("A", 26)
	unclean := "nested" + string(filepath.Separator) + ".." + string(filepath.Separator) + "other"
	for _, transaction := range []*generationTransaction{
		newGenerationTransaction(private, nil, info),
		newGenerationTransaction(unclean, nil, nil),
	} {
		if transaction.phasePaths != "" {
			t.Fatalf("unexpected fixed paths for %q", transaction.path)
		}
		if got, want := transaction.ownerPath, filepath.Join(transaction.path, generationOwnerName); got != want {
			t.Fatalf("owner path = %q, want %q", got, want)
		}
		if got, want := transaction.record(generationJournalName), filepath.Join(transaction.path, generationJournalName); got != want {
			t.Fatalf("journal path = %q, want %q", got, want)
		}
	}
}

func TestGenerationNewEntrySharesPrivateStagePathAllocation(t *testing.T) {
	transaction := newGenerationTransaction(generationPrivatePrefix+strings.Repeat("A", 26), nil, nil)
	operation := generationFile{path: "luxo.lock", action: replaceGeneratedFile}
	var entry generationEntry
	allocations := testing.AllocsPerRun(100, func() {
		var err error
		entry, err = stageGenerationEntry(nil, transaction, operation, operation.path, nil, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
	})
	if entry.stageRecordPath != transaction.record(entry.Stage) || !validGenerationAnchor(entry.Stage, ".luxo-stage-") {
		t.Fatalf("stage name and record path disagree: %q, %q", entry.Stage, entry.stageRecordPath)
	}
	if allocations != 1 {
		t.Fatalf("new stage operands allocated %g times, want 1", allocations)
	}
}

func TestGenerationTransactionOwnerPathKeepsFreshIdentity(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	prepared, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := loadGenerationTransaction(root)
	if err != nil || recovered == nil {
		t.Fatalf("load active transaction = %v, %v", recovered, err)
	}
	ownerPath := filepath.Join(prepared.path, generationOwnerName)
	savedPath := filepath.Join(prepared.path, "saved-owner")
	if err := root.Rename(ownerPath, savedPath); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(ownerPath, []byte(prepared.marker()), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tx := range []*generationTransaction{prepared, recovered} {
		if _, err := tx.checkOwner(root); err == nil || !strings.Contains(err.Error(), "invalid generation transaction owner") {
			t.Fatalf("checkOwner accepted a replacement with identical contents: %v", err)
		}
	}
	if err := root.Remove(ownerPath); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(savedPath, ownerPath); err != nil {
		t.Fatal(err)
	}
	if err := cleanGenerationTransaction(root, recovered); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationRecordPathMatchesOriginalJoin(t *testing.T) {
	private := generationPrivatePrefix + strings.Repeat("A", 26)
	roots := []string{private, "", ".", "..", "root/../private", "root/private", "/root", `C:root`, `root\private`}
	names := []string{"old-0", ".luxo-stage-" + strings.Repeat("A", 26), "", ".", "..", "a/b", "a/../b", "/x", `\x`, "C:old", "a\x00b", "<>&", "a\xffb"}
	for _, root := range roots {
		transaction := &generationTransaction{path: root}
		for _, name := range names {
			want := transaction.record(name)
			for _, cached := range []string{want, "", "other/" + name, root + string(filepath.Separator) + name, private + string(filepath.Separator) + "old-1"} {
				if got := generationRecordPath(transaction, name, cached); got != want {
					t.Fatalf("root=%q name=%q cached=%q: got %q want %q", root, name, cached, got, want)
				}
			}
		}
	}
}

func TestGenerationRecordPathReuseAllocations(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	name := "old-0"
	cached := transaction.record(name)
	ordinary := testing.AllocsPerRun(25, func() {
		if got := transaction.record(name); got != cached {
			t.Fatal(got)
		}
	})
	reused := testing.AllocsPerRun(25, func() {
		if got := generationRecordPath(transaction, name, cached); got != cached {
			t.Fatal(got)
		}
	})
	t.Logf("record construction ordinary=%g reused=%g", ordinary, reused)
	if ordinary-reused != 1 {
		t.Fatalf("expected one immutable path allocation removed: %g - %g", ordinary, reused)
	}
}

func TestGenerationEntryRetainsPreparedRecordText(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, "luxo.lock", "old lock")
	journal, _ := planPublicationTest(t, root, []generationFile{
		{path: "luxo.lock", data: []byte("new lock"), action: replaceGeneratedFile},
		{path: "luxo.schema.json", data: []byte("new schema"), action: replaceGeneratedFile},
	})
	for _, entry := range journal.Entries {
		if entry.Stage != "" && entry.stageRecordPath != journal.transaction.record(entry.Stage) {
			t.Fatalf("stage text was discarded for %s", entry.Path)
		}
		if entry.Backup != "" && entry.backupRecordPath != journal.transaction.record(entry.Backup) {
			t.Fatalf("backup text was discarded for %s", entry.Path)
		}
	}
	if err := restoreGenerationPublication(root); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "luxo.lock", "old lock")
	assertPublicationMissing(t, "luxo.schema.json")
}

func TestGenerationRecordPathKeepsFreshIdentity(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	cached := transaction.record("old-0")
	writeCoverageFile(t, cached, "original")
	original, err := root.Lstat(cached)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(cached, transaction.record("saved-original")); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, cached, "replacement")
	observed, err := generationAnchorAt(root, generationRecordPath(transaction, "old-0", cached), "old-0")
	current, currentErr := root.Lstat(cached)
	if err != nil || currentErr != nil || !sameGenerationPath(observed, current) || sameGenerationPath(observed, original) {
		t.Fatalf("derived text cached a stale inode: %v %v", err, currentErr)
	}
	transaction.path = generationPrivatePrefix + strings.Repeat("B", 26)
	if got := generationRecordPath(transaction, "old-0", cached); got != transaction.record("old-0") {
		t.Fatal("derived text followed the old transaction")
	}
	transaction.path = filepath.Dir(cached)
	if got := generationRecordPath(transaction, "old-1", cached); got != transaction.record("old-1") {
		t.Fatal("derived text followed the old entry name")
	}
}

func TestGenerationPublicationKeepsRelativeDotLink(t *testing.T) {
	enterCacheGenerationScratch(t)
	stored := filepath.FromSlash("links/stored.json")
	writeCoverageFile(t, stored, "original")
	link := filepath.FromSlash("links/./stored.json")
	makePublicationSymlink(t, link, "luxo.schema.json")
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{{path: "luxo.schema.json", data: []byte("updated"), action: replaceGeneratedFile}})
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, stored, "updated")
	if actual, err := os.Readlink("luxo.schema.json"); err != nil || actual != link {
		t.Fatalf("publication changed the link: %q, %v", actual, err)
	}
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func TestGenerationPublicationPreservesProjectOnLinkResolutionErrors(t *testing.T) {
	for _, test := range []struct {
		name   string
		target string
		want   string
	}{
		{name: "cycle", target: "luxo.schema.json", want: "too many symbolic links"},
		{name: "unclean absolute", want: "absolute generation link must use a clean project path"},
		{name: "non-directory component", target: "links/regular/stored.json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			const previous = "luxo.lock"
			writeCoverageFile(t, previous, "original lock")
			writeCoverageFile(t, filepath.FromSlash("links/regular"), "regular file")
			link := filepath.FromSlash(test.target)
			if link == "" {
				cwd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				link = cwd + filepath.FromSlash("/links/../luxo.lock")
			}
			makePublicationSymlink(t, link, "luxo.schema.json")
			err := withGenerationPublication(t.Context(), func() error {
				return publishGeneratedFiles(t.Context(), []generationFile{
					{path: previous, data: []byte("updated lock"), action: replaceGeneratedFile},
					{path: "luxo.schema.json", data: []byte("schema"), action: replaceGeneratedFile},
				})
			})
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("publication error = %v, want %q", err, test.want)
				}
			} else if !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("publication error = %v, want ENOTDIR", err)
			}
			assertPublicationContent(t, previous, "original lock")
			if actual, err := os.Readlink("luxo.schema.json"); err != nil || actual != link {
				t.Fatalf("failed publication changed the link: %q, %v", actual, err)
			}
			assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
		})
	}
}

func TestGenerationPublicationRetriesRetiredDirectoryConflicts(t *testing.T) {
	for _, test := range []struct {
		name, want string
	}{
		{"file at cleanup slot", "invalid generation directory cleanup slot"},
		{"foreign entry", "unexpected contents in generation directory cleanup slot"},
		{"different witness inode", "invalid retired generation directory witness"},
		{"missing private witness", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			journal, directory, retired := preparedRetiredDirectoryFixture(t, root)
			fix := addRecoveryDirectoryConflict(t, root, journal.transaction, directory, retired, test.name)
			before := addProjectSnapshot(t)
			err := withGenerationPublication(t.Context(), func() error {
				t.Error("generation proceeded before directory recovery finished")
				return nil
			})
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("recovery error = %v, want %q", err, test.want)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery error = %v, want missing private witness", err)
			}
			assertAddProjectSnapshot(t, before)
			fix()
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func preparedRetiredDirectoryFixture(t *testing.T, root *os.Root) (generationJournal, generationDirectory, string) {
	t.Helper()
	if err := root.Mkdir("lucis", 0700); err != nil {
		t.Fatal(err)
	}
	journal, _ := planPublicationTest(t, root, []generationFile{{
		path: filepath.FromSlash("lucis/probe/main.gen.go"), data: []byte("entry"), action: replaceGeneratedFile,
	}})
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
	retired := retiredGenerationDirectoryPath(journal.transaction, directory)
	if err := root.Rename(directory.Path, retired); err != nil {
		t.Fatal(err)
	}
	return journal, directory, retired
}

func addRecoveryDirectoryConflict(t *testing.T, root *os.Root, transaction *generationTransaction, directory generationDirectory, retired, name string) func() {
	t.Helper()
	if name == "foreign entry" {
		extra := filepath.Join(retired, "unexpected.txt")
		writeCoverageFile(t, extra, "foreign contents")
		return func() {
			if err := root.Remove(extra); err != nil {
				t.Fatal(err)
			}
		}
	}
	path := retired
	if name == "different witness inode" {
		path = filepath.Join(retired, directory.Witness)
	} else if name == "missing private witness" {
		path = transaction.record(directory.Witness)
	}
	return displaceRecoveryPath(t, root, path, name != "missing private witness")
}

func displaceRecoveryPath(t *testing.T, root *os.Root, path string, replace bool) func() {
	t.Helper()
	const saved = "fixture-preserved-object"
	if err := root.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	if replace {
		writeCoverageFile(t, path, "foreign replacement")
	}
	return func() {
		if replace {
			if err := root.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := root.Rename(saved, path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerationPublicationRetriesMissingRollbackAnchors(t *testing.T) {
	for _, anchor := range []string{"original", "staged"} {
		t.Run(anchor, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			journal := publishRollbackFixture(t, root)
			entry := journal.Entries[len(journal.Entries)-1]
			if entry.Path != "luxo.lock" {
				t.Fatalf("last publication entry = %q, want the lock", entry.Path)
			}
			name := entry.Backup
			if anchor == "staged" {
				name = entry.Stage
			}
			fix := displaceRecoveryPath(t, root, journal.transaction.record(name), false)
			err := withGenerationPublication(t.Context(), func() error {
				t.Error("generation proceeded with an incomplete rollback")
				return nil
			})
			if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "restore luxo.lock") {
				t.Fatalf("recovery error = %v, want the missing lock anchor", err)
			}
			assertPublicationContent(t, "luxo.lock", "published lock")
			assertPublicationContent(t, "luxo.schema.json", "previous schema")
			fix()
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, "luxo.lock", "previous lock")
			assertPublicationContent(t, "luxo.schema.json", "previous schema")
			assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func publishRollbackFixture(t *testing.T, root *os.Root) generationJournal {
	t.Helper()
	writeCoverageFile(t, "luxo.lock", "previous lock")
	writeCoverageFile(t, "luxo.schema.json", "previous schema")
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{
		{path: "luxo.lock", data: []byte("published lock"), action: replaceGeneratedFile},
		{path: "luxo.schema.json", data: []byte("published schema"), action: replaceGeneratedFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	return journal
}

func TestGenerationPublicationRollsBackDirectoryWhenWitnessLinkFails(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	if err := root.Mkdir("lucis", 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.FromSlash("lucis/probe/main.gen.go")
	journal, writes := planPublicationTest(t, root, []generationFile{{path: path, data: []byte("entry"), action: replaceGeneratedFile}})
	if len(journal.Directories) != 1 {
		t.Fatalf("planned directories = %v, want one", journal.Directories)
	}
	directory := journal.Directories[0]
	if err := root.Remove(journal.transaction.record(directory.Witness)); err != nil {
		t.Fatal(err)
	}
	if err, retry := stageNewGenerationFiles(t.Context(), root, journal, writes, generationNewFileBatchSize); retry || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging with missing witness = %v, want missing anchor", err)
	}
	assertPublicationMissing(t, directory.Path, path)
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationPublicationCleansOwnedStageOnPrivateAnchorCollision(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const output = "luxo.schema.json"
	journal, writes := planPublicationTest(t, root, []generationFile{{
		path: output, data: []byte("generated bytes"), action: replaceGeneratedFile,
	}})
	entry := journal.Entries[0]
	anchor := journal.transaction.record(entry.Stage)
	writeCoverageFile(t, anchor, "pre-existing anchor")
	if err, retry := stageNewGenerationFiles(t.Context(), root, journal, writes, generationNewFileBatchSize); retry || !errors.Is(err, os.ErrExist) {
		t.Fatalf("staging collision = %v, want already exists", err)
	}
	assertPublicationContent(t, anchor, "pre-existing anchor")
	assertPublicationMissing(t, entry.Stage, output, journal.transaction.record(generationPreparedName))
	if err := root.Remove(anchor); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, output, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

type generationCancellationCheckpoint struct {
	context.Context
	check  func() bool
	cancel context.CancelFunc
}

// Observe actual publication files to cancel at a stable point between
// operations without adding a hook to the production path.
func (checkpoint generationCancellationCheckpoint) Err() error {
	if checkpoint.check() {
		checkpoint.cancel()
	}
	return checkpoint.Context.Err()
}

func TestGenerationPublicationCancelsWithoutLeavingUnpublishedFiles(t *testing.T) {
	for _, checkpoint := range []struct {
		name, path string
		matches    int
	}{
		{"durable journal", filepath.Join(generationPrivatePrefix+"*", generationJournalName), 1},
		{"created directory", filepath.FromSlash("lucis/probe"), 1},
		// The created directory already has a witness with the same prefix.
		{"owned stage", filepath.FromSlash("lucis/probe/.luxo-stage-*"), 2},
	} {
		t.Run(checkpoint.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			writeCoverageFile(t, filepath.FromSlash("lucis/keep.txt"), "previous project file")
			before := addProjectSnapshot(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			observed := generationCancellationCheckpoint{Context: ctx, cancel: cancel, check: func() bool {
				names, err := filepath.Glob(checkpoint.path)
				if err != nil {
					t.Fatal(err)
				}
				return len(names) >= checkpoint.matches
			}}
			destination := filepath.FromSlash("lucis/probe/main.gen.go")
			err := withGenerationPublication(observed, func() error {
				return publishGeneratedFiles(observed, []generationFile{{path: destination, data: []byte("entry"), action: replaceGeneratedFile}})
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("publication at %s = %v, want cancellation", checkpoint.name, err)
			}
			assertAddProjectSnapshot(t, before)
			assertPublicationMissing(t, filepath.Dir(destination), generationGuardPath, generationTransactionPath)
		})
	}
}

func TestGenerationPublicationChecksCancellationAfterRecovery(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, "luxo.lock", "previous lock")
	before := addProjectSnapshot(t)
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: "luxo.lock", action: replaceGeneratedFile, data: []byte("uncommitted lock"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, "luxo.lock", "uncommitted lock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	observed := generationCancellationCheckpoint{Context: ctx, cancel: cancel, check: func() bool {
		_, err := root.Lstat(generationTransactionPath)
		return errors.Is(err, os.ErrNotExist)
	}}
	if err := withGenerationPublication(observed, func() error {
		t.Error("canceled generation ran after recovery")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("generation after recovery = %v, want cancellation", err)
	}
	assertAddProjectSnapshot(t, before)
	assertPublicationMissing(t, journal.transaction.path, generationGuardPath, generationTransactionPath)
}

func TestGenerationPublicationCancelsAfterLastAppliedFile(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, "luxo.lock", "previous lock")
	before := addProjectSnapshot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := withGenerationPublication(ctx, func() error {
		journal, err := prepareGenerationPublication(ctx, root, []generationFile{{
			path: "luxo.lock", data: []byte("uncommitted lock"), action: replaceGeneratedFile,
		}})
		if err != nil {
			return err
		}
		return commitGenerationPublication(ctx, root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			assertPublicationContent(t, "luxo.lock", "uncommitted lock")
			cancel()
			return nil
		})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("commit after final applied file = %v, want cancellation", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationStopsWhenProjectDirectoryDisappears(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("fixture requires unlinking an active Unix working directory")
	}
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("project", 0700); err != nil {
		t.Fatal(err)
	}
	project, err := filepath.Abs("project")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation ran in an unlinked working directory")
		return nil
	}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("generation without a working directory = %v, want missing directory", err)
	}
}

func TestGenerationPublicationRetriesReadDeniedRetiredDirectory(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires Unix file permissions and an unprivileged user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, retired := preparedRetiredDirectoryFixture(t, root)
	recoveryRejectsDirectoryPermissionChange(t, root, retired, 0100)
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, retired, directory.Path, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationRetriesReadOnlyDirectoryWitness(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires Unix file permissions and an unprivileged user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	journal, directory, retired := preparedRetiredDirectoryFixture(t, root)
	if err := root.Rename(retired, directory.Path); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(directory.Path, "notes.txt")
	witness := filepath.Join(directory.Path, directory.Witness)
	writeCoverageFile(t, foreign, "existing notes")
	recoveryRejectsDirectoryPermissionChange(t, root, directory.Path, 0500)
	if _, err := root.Stat(witness); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, foreign, "existing notes")
	assertPublicationMissing(t, witness, journal.transaction.path, generationTransactionPath)
}

func recoveryRejectsDirectoryPermissionChange(t *testing.T, root *os.Root, name string, mode os.FileMode) {
	t.Helper()
	original, err := root.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod(name, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Chmod(name, original.Mode().Perm()); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	expected := filepath.Base(name)
	if err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation ran before directory recovery could finish")
		return nil
	}); !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), filepath.Dir(name)) {
		t.Fatalf("directory recovery for %q = %v, want permission denied", expected, err)
	}
	current, err := root.Stat(name)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("failed recovery did not retain %q: %v", expected, err)
	}
	if err := root.Chmod(name, original.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationPublicationPreservesProjectOnInconsistentJournal(t *testing.T) {
	for _, fault := range []struct {
		name, want string
		modify     func(*generationJournal)
	}{
		{"unknown scope", "unsupported generation journal scope", func(journal *generationJournal) {
			journal.Scope = "unknown"
		}},
		{"duplicate stage", "invalid generation journal anchors", func(journal *generationJournal) {
			journal.Entries[1].Stage = journal.Entries[0].Stage
		}},
		{"unplanned cleanup directory", "invalid generation journal directory", func(journal *generationJournal) {
			journal.Directories[0].Path = filepath.FromSlash("lucis/other")
		}},
	} {
		t.Run(fault.name, func(t *testing.T) {
			root, journal := journalRecoveryFixture(t)
			path := journal.transaction.record(generationJournalName)
			original, err := root.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			fault.modify(&journal)
			broken, err := json.Marshal(journal)
			if err != nil {
				t.Fatal(err)
			}
			if err := saveGenerationRecord(root, journal.transaction, generationJournalName, broken); err != nil {
				t.Fatal(err)
			}
			assertGenerationRecoveryRejectsRecord(t, fault.want)
			if err := saveGenerationRecord(root, journal.transaction, generationJournalName, original); err != nil {
				t.Fatal(err)
			}
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
		})
	}
}

func TestGenerationPublicationPreservesNonRegularJournalRecord(t *testing.T) {
	root, journal := journalRecoveryFixture(t)
	path := journal.transaction.record(generationJournalName)
	restore := displaceRecoveryPath(t, root, path, false)
	if err := root.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	assertGenerationRecoveryRejectsRecord(t, "must be a regular file")
	if err := root.Remove(path); err != nil {
		t.Fatal(err)
	}
	restore()
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func TestGenerationPublicationPreservesMalformedRollbackMarker(t *testing.T) {
	root, journal := journalRecoveryFixture(t)
	marker := journal.transaction.record(generationRollbackName)
	if err := saveGenerationRecord(root, journal.transaction, generationRollbackName, []byte("incomplete")); err != nil {
		t.Fatal(err)
	}
	assertGenerationRecoveryRejectsRecord(t, "invalid generation marker")
	if err := root.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath)
}

func journalRecoveryFixture(t *testing.T) (*os.Root, generationJournal) {
	t.Helper()
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, filepath.FromSlash("lucis/other/notes.txt"), "keep this directory")
	writeCoverageFile(t, "luxo.lock", "existing lock")
	journal, _ := planPublicationTest(t, root, []generationFile{
		{path: filepath.FromSlash("lucis/probe/main.gen.go"), data: []byte("entry"), action: replaceGeneratedFile},
		{path: "luxo.schema.json", data: []byte("schema"), action: replaceGeneratedFile},
	})
	if len(journal.Entries) != 2 || len(journal.Directories) != 1 {
		t.Fatalf("incomplete test journal: %+v", journal)
	}
	return root, journal
}

func assertGenerationRecoveryRejectsRecord(t *testing.T, expected string) {
	t.Helper()
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation ran with an invalid recovery record")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), expected) {
		t.Fatalf("recovery = %v, want %q", err, expected)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationRecoveryHandlesParentReplacedByFile(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous bool
	}{
		{"new output", false},
		{"replaced output", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			parent := filepath.Join("service", "probe")
			path := filepath.Join(parent, "luxo", "model.gen.go")
			const parked = "previous-module-directory"
			if tc.previous {
				writeCoverageFile(t, path, "prior model")
			} else if err := root.MkdirAll(parent, 0700); err != nil {
				t.Fatal(err)
			}
			journal := prepareRecoveryOutput(t, root, path, replaceGeneratedFile, "candidate model")
			if err := root.Rename(parent, parked); err != nil {
				t.Fatal(err)
			}
			writeCoverageFile(t, parent, "user file")
			callbackRan := false
			err := withGenerationPublication(t.Context(), func() error {
				callbackRan = true
				return nil
			})
			assertPublicationContent(t, parent, "user file")
			assertPublicationContent(t, filepath.Join(parked, "luxo", "model.gen.go"), "candidate model")
			if !tc.previous {
				if err != nil || !callbackRan {
					t.Fatalf("recovery of detached new output = %v, callback ran %v", err, callbackRan)
				}
				assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
				return
			}
			if !errors.Is(err, errGenerationParentChanged) || callbackRan {
				t.Fatalf("recovery of detached prior output = %v, callback ran %v", err, callbackRan)
			}
			assertPublicationContent(t, journal.transaction.record(journal.Entries[0].Backup), "prior model")
			if err := root.Rename(parent, "preserved-user-file"); err != nil {
				t.Fatal(err)
			}
			if err := root.Rename(parked, parent); err != nil {
				t.Fatal(err)
			}
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			assertPublicationContent(t, path, "prior model")
			assertPublicationContent(t, "preserved-user-file", "user file")
			assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
		})
	}
}

func prepareRecoveryOutput(t *testing.T, root *os.Root, path string, action generationFileAction, data string) generationJournal {
	t.Helper()
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: path, action: action, data: []byte(data),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := applyGenerationPublication(t.Context(), root, journal, applyGenerationEntry); err != nil {
		t.Fatal(err)
	}
	return journal
}

func TestGenerationRecoveryRetriesRestoreOfRemovedOutput(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.Join("lucis", "probe")
	path := filepath.Join(parent, "main.gen.go")
	const previous = publicationTestGeneratedHeader + "old generated entry"
	writeCoverageFile(t, path, previous)
	original, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	journal := prepareRecoveryOutput(t, root, path, removeGeneratedFile, "")
	assertPublicationMissing(t, path)
	t.Run("parent denies restore", func(t *testing.T) {
		restrictCoveragePath(t, parent, 0500)
		assertGenerationRecoveryPermissionError(t, "restore "+path)
		assertPublicationMissing(t, path, generationGuardPath)
		assertPublicationContent(t, journal.transaction.record(journal.Entries[0].Backup), previous)
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	restored, err := root.Lstat(path)
	if err != nil || !os.SameFile(original, restored) {
		t.Fatalf("recovery did not restore the original file identity: %v", err)
	}
	assertPublicationContent(t, path, previous)
	assertPublicationMissing(t, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRetriesCommittedStageRemoval(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	parent := filepath.Join("lucis", "probe")
	path := filepath.Join(parent, "main.gen.go")
	journal := prepareRecoveryOutput(t, root, path, replaceGeneratedFile, "committed generated entry")
	if err := saveGenerationRecord(root, journal.transaction, generationCommitName, []byte(generationPhaseMarker)); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(parent, journal.Entries[0].Stage)
	original, err := root.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("parent denies cleanup", func(t *testing.T) {
		restrictCoveragePath(t, parent, 0500)
		assertGenerationRecoveryPermissionError(t, "generation committed; cleanup pending")
		assertPublicationContent(t, path, "committed generated entry")
		assertPublicationContent(t, stage, "committed generated entry")
		assertPublicationContent(t, journal.transaction.record(generationCommitName), generationPhaseMarker)
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	current, err := root.Lstat(path)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("commit cleanup replaced the published file: %v", err)
	}
	assertPublicationContent(t, path, "committed generated entry")
	for _, directory := range journal.Directories {
		assertPublicationMissing(t, filepath.Join(directory.Path, directory.Witness))
	}
	assertPublicationMissing(t, stage, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func TestGenerationRecoveryRetriesWhenPhaseCannotBeRecorded(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const output = "luxo.schema.json"
	journal, err := prepareGenerationPublication(t.Context(), root, []generationFile{{
		path: output, action: replaceGeneratedFile, data: []byte("new schema"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("private directory denies phase write", func(t *testing.T) {
		err := commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			restrictCoveragePath(t, transaction.path, 0500)
			return nil
		})
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("recording the commit phase = %v, want permission error", err)
		}
		assertPublicationMissing(t, output, journal.transaction.record(generationCommitName), journal.transaction.record(generationRollbackName))
		if _, err := root.Lstat(generationTransactionPath); err != nil {
			t.Fatalf("pending recovery marker was lost: %v", err)
		}
	})
	if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, output, journal.transaction.path, generationTransactionPath, generationGuardPath)
}

func assertGenerationRecoveryPermissionError(t *testing.T, want string) {
	t.Helper()
	err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation proceeded despite pending filesystem recovery")
		return nil
	})
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), want) {
		t.Fatalf("recovery = %v, want permission error from %q", err, want)
	}
}

func TestGenerationPublicationRejectsNonOutputLinkTargets(t *testing.T) {
	for _, tc := range []struct{ name, target string }{
		{"project directory", "."},
		{"handwritten resolver", filepath.FromSlash("service/user/resolver/resolver.go")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			const resolver = "service/user/resolver/resolver.go"
			writeCoverageFile(t, filepath.FromSlash(resolver), "handwritten resolver")
			writeCoverageFile(t, "luxo.lock", "original lock")
			makePublicationSymlink(t, tc.target, "luxo.schema.json")
			before := addProjectSnapshot(t)
			err := attemptGenerationThroughSchemaLink(t)
			if err == nil || !strings.Contains(err.Error(), "generation link must target a project file") {
				t.Fatalf("publication through link = %v, want a rejected target", err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestGenerationPublicationPreservesDeniedResolvedPathError(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	const directory = "locked-output"
	target := filepath.Join(directory, "schema.json")
	writeCoverageFile(t, target, "original schema")
	writeCoverageFile(t, "luxo.lock", "original lock")
	makePublicationSymlink(t, target, "luxo.schema.json")
	before := addProjectSnapshot(t)
	t.Run("resolved directory denies search", func(t *testing.T) {
		restrictCoveragePath(t, directory, 0400)
		err := attemptGenerationThroughSchemaLink(t)
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || !strings.HasSuffix(pathErr.Path, target) {
			t.Fatalf("publication through denied link = %v, want permission error at %q", err, target)
		}
		assertPublicationContent(t, "luxo.lock", "original lock")
		assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
	})
	assertAddProjectSnapshot(t, before)
	if err := attemptGenerationThroughSchemaLink(t); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, target, "updated schema")
	assertPublicationContent(t, "luxo.lock", "updated lock")
	if link, err := os.Readlink("luxo.schema.json"); err != nil || link != target {
		t.Fatalf("publication changed the schema link: %q, %v", link, err)
	}
}

func attemptGenerationThroughSchemaLink(t *testing.T) error {
	t.Helper()
	return withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), []generationFile{
			{path: "luxo.lock", data: []byte("updated lock"), action: replaceGeneratedFile},
			{path: "luxo.schema.json", data: []byte("updated schema"), action: replaceGeneratedFile},
		})
	})
}

func TestGenerationPublicationRejectsLateRedirectCollision(t *testing.T) {
	enterCacheGenerationScratch(t)
	const directory = "service/user/luxo"
	dir := filepath.FromSlash(directory)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	const count = 10
	operations := make([]generationFile, 0, count+1)
	for i := range count + 1 {
		target := "target-" + strconv.Itoa(i%count) + ".gen.go"
		alias := filepath.Join(dir, "alias-"+strconv.Itoa(i)+".gen.go")
		makePublicationSymlink(t, target, alias)
		operations = append(operations, generationFile{path: alias, action: replaceGeneratedFile, data: []byte("generated output")})
	}
	before := addProjectSnapshot(t)
	err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFiles(t.Context(), operations)
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate generation destination") {
		t.Fatalf("duplicate redirect after several distinct targets = %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationReplacementBatchRequiresExistingReplacements(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previous")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	const minimum = 2 * generationReplacementBatchSize
	for _, sample := range []struct {
		name     string
		existing int
		mixed    bool
		want     bool
	}{
		{name: "small plan", existing: minimum - 1},
		{name: "threshold", existing: minimum, want: true},
		{name: "nonreplacement operations do not reach threshold", existing: minimum - 1, mixed: true},
		{name: "ignore other operations when threshold is reached", existing: minimum, mixed: true, want: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			var operations []generationFile
			var plan []plannedGenerationFile
			if sample.mixed {
				operations = []generationFile{{action: removeGeneratedFile}, {action: createGeneratedFile}, {action: replaceGeneratedFile}}
				plan = []plannedGenerationFile{{operationIndex: 0, previous: previous}, {operationIndex: 1}, {operationIndex: 2}}
			}
			for range sample.existing {
				plan = append(plan, plannedGenerationFile{operationIndex: len(operations), previous: previous})
				operations = append(operations, generationFile{action: replaceGeneratedFile})
			}
			if got := enoughGenerationReplacements(operations, plan); got != sample.want {
				t.Fatalf("batch eligibility = %t, want %t", got, sample.want)
			}
		})
	}
}
