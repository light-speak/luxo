package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestGenerationPublicationRetriesDirectoryWitnessBatchWithFewDescriptors(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := []generationFile{
		{path: filepath.Join("service", "one", "luxo", "output.gen.go"), data: []byte("one")},
		{path: filepath.Join("service", "two", "luxo", "output.gen.go"), data: []byte("two")},
	}
	const available = 4
	reserveGenerationTestDescriptorSlots(t, available)
	journal, err, retry := prepareGenerationAttempt(t.Context(), root, operations, "", nil, true)
	if !retry || !errors.Is(err, unix.EMFILE) {
		t.Fatalf("witness batch returned retry=%v, err=%v with %d spare descriptors", retry, err, available)
	}
	assertPublicationMissing(t, "service", journal.transaction.path, generationTransactionPath)
	if err := publishGeneratedFilesAtRoot(t.Context(), root, operations); err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		assertPublicationContent(t, op.path, string(op.data))
	}
	assertPublicationMissing(t, generationTransactionPath)
}

func TestGenerationPublicationRetriesReplacementBatchWithFewDescriptors(t *testing.T) {
	if !runGenerationDescriptorChild(t) {
		return
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	operations := make([]generationFile, 8)
	for i := range operations {
		path := filepath.Join("service", "user", "luxo", "output"+strconv.Itoa(i)+".gen.go")
		writeCoverageFile(t, path, "original")
		operations[i] = generationFile{path: path, data: []byte("replacement")}
	}
	const available = 4
	reserveGenerationTestDescriptorSlots(t, available)
	_, err, retry := prepareGenerationAttempt(t.Context(), root, operations, "", nil, true)
	if !retry || !errors.Is(err, unix.EMFILE) {
		t.Fatalf("batch returned retry=%v, err=%v with %d spare descriptors", retry, err, available)
	}
	for _, op := range operations {
		assertPublicationContent(t, op.path, "original")
	}
	assertPublicationMissing(t, generationTransactionPath)
	if err := publishGeneratedFilesAtRoot(t.Context(), root, operations); err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		assertPublicationContent(t, op.path, "replacement")
	}
}

func TestPrivateRecordObservationMissingNameDoesNotAllocate(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	directory := openGenerationRecordObservations(root, 16)
	if directory == nil {
		t.Fatal("missing Linux observation descriptor")
	}
	defer directory.Close()
	// A missing inventory name exercises each fresh stat without allocating
	// a replacement fixture or entering the separate Root.Remove path.
	record := generationRecord{name: "old-0"}
	allocations := testing.AllocsPerRun(20, func() {
		if err := removeObservedGenerationRecord(root, directory, record); err != nil {
			t.Fatalf("missing record observation: %v", err)
		}
	})
	if allocations != 0 {
		t.Fatalf("missing record observation allocated %g objects, want zero", allocations)
	}
}

func TestPrivateRecordObservationKeepsPathError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission errors require an unprivileged process")
	}
	path := t.TempDir()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "old-0"
	if err := root.WriteFile(name, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	prior, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := openGenerationRecordObservations(root, 16)
	if descriptor == nil {
		t.Fatal("missing Linux observation descriptor")
	}
	defer descriptor.Close()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(path, 0700); err != nil {
			t.Error(err)
		}
	}()
	_, stock := root.Lstat(name)
	candidate := removeObservedGenerationRecord(root, descriptor, testGenerationRecord(prior))
	var pathErr *os.PathError
	if !errors.Is(stock, os.ErrPermission) || !errors.As(candidate, &pathErr) ||
		!errors.Is(candidate, os.ErrPermission) || pathErr.Op != "statat" || pathErr.Path != name ||
		stock.Error() != candidate.Error() {
		t.Fatalf("observation errors differ: Root.Lstat %v; descriptor %v", stock, candidate)
	}
}

func TestPrivateRecordObservationFallsBackOnClosedRoot(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	descriptor := openGenerationRecordObservations(root, 16)
	if descriptor != nil {
		descriptor.Close()
		t.Fatal("opened a descriptor for a closed root")
	}
	const name = "old-0"
	want := removeGenerationOwnedRecord(root, name, nil)
	got := removeObservedGenerationRecord(root, descriptor, generationRecord{name: name})
	if !errors.Is(want, os.ErrClosed) || !errors.Is(got, os.ErrClosed) || got.Error() != want.Error() {
		t.Fatalf("closed root errors differ: Root.Lstat %v; fallback %v", want, got)
	}
}

type wrappedRecordInfo struct{ os.FileInfo }

func (wrappedRecordInfo) Sys() any { return nil }

func TestPrivateRecordObservationRejectsWrappedIdentity(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "old-0"
	if err := root.WriteFile(name, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	prior, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	if matchesGenerationRecord(testGenerationRecord(prior), wrappedRecordInfo{prior}) {
		t.Fatal("matched a FileInfo without native identity")
	}
}

func testGenerationRecord(info os.FileInfo) generationRecord {
	stat := info.Sys().(*syscall.Stat_t)
	return generationRecord{info.Name(), uint64(stat.Dev), uint64(stat.Ino), uint32(stat.Mode)}
}

func TestPrivateRecordObservationAfterNameChanges(t *testing.T) {
	for _, sample := range []struct {
		name        string
		replaceLink bool
	}{
		{name: "removed"},
		{name: "symlink", replaceLink: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			const name, retained = "old-0", "retained"
			if err := root.WriteFile(name, []byte("owned"), 0600); err != nil {
				t.Fatal(err)
			}
			prior, err := root.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			descriptor := openGenerationRecordObservations(root, 16)
			if descriptor == nil {
				t.Fatal("missing Linux observation descriptor")
			}
			defer descriptor.Close()
			if err := root.Rename(name, retained); err != nil {
				t.Fatal(err)
			}
			if sample.replaceLink {
				if err := root.Symlink(retained, name); err != nil {
					t.Fatal(err)
				}
			}
			record := testGenerationRecord(prior)
			got := removeObservedGenerationRecord(root, descriptor, record)
			if sample.replaceLink {
				if want := changedGenerationOwnedRecord(name); got == nil || got.Error() != want.Error() {
					t.Fatalf("symlink observation = %v, want %v", got, want)
				}
				if target, err := root.Readlink(name); err != nil || target != retained {
					t.Fatalf("replacement link = %q, %v", target, err)
				}
			} else if got != nil {
				t.Fatalf("missing record observation = %v", got)
			}
			if contents, err := root.ReadFile(retained); err != nil || string(contents) != "owned" {
				t.Fatalf("retained record = %q, %v", contents, err)
			}
		})
	}
}

const generationRecordFDSlots = "LUXO_TEST_GENERATION_RECORD_FD_SLOTS"

func TestPrivateRecordObservationLeavesFDForSecondConfirmation(t *testing.T) {
	if raw := os.Getenv(generationRecordFDSlots); raw != "" {
		slots, err := strconv.Atoi(raw)
		if err != nil || slots < 0 || slots > 1 {
			t.Fatalf("invalid descriptor allowance %q", raw)
		}
		testPrivateRecordObservationUnderFDLimit(t, slots)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, slots := range []string{"1", "0"} {
		t.Run(slots, func(t *testing.T) {
			child := exec.CommandContext(t.Context(), executable,
				"-test.run=^TestPrivateRecordObservationLeavesFDForSecondConfirmation$", "-test.count=1")
			child.Env = append(os.Environ(), generationRecordFDSlots+"="+slots)
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("descriptor-constrained cleanup: %v\n%s", err, output)
			}
		})
	}
}

func testPrivateRecordObservationUnderFDLimit(t *testing.T, slots int) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	for index := range 32 {
		name := "old-" + strconv.Itoa(index)
		if err := root.WriteFile(transaction.record(name), []byte("owned"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var held []*os.File
	confirmations := 0
	err = pruneGenerationTransaction(root, transaction, func(records *os.Root, path string) error {
		confirmations++
		if confirmations == 1 {
			if err := syncGenerationDirectory(records, path); err != nil {
				return err
			}
			held = occupyGenerationTestDescriptors(t, slots)
			return nil
		}
		if slots == 0 {
			if err := held[len(held)-1].Close(); err != nil {
				return err
			}
		}
		return syncGenerationDirectory(records, path)
	})
	if err != nil || confirmations != 2 {
		t.Fatalf("private cleanup with %d initial spare descriptors: %d confirmations, %v", slots, confirmations, err)
	}
}
