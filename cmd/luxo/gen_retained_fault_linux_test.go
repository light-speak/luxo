//go:build linux && (amd64 || arm64)

package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

const genRetainedFaultMode = "LUXO_TEST_GEN_RETAINED_FAULT"

func TestGenerationGuardRetriesWhenTheNameDisappearsAtOpen(t *testing.T) {
	const mode = "LUXO_TEST_GEN_GUARD_OPEN_RACE"
	if os.Getenv(mode) == "" {
		runGenerationApplyIdentityChild(t, "^TestGenerationGuardRetriesWhenTheNameDisappearsAtOpen$", mode+"=1", t.TempDir())
		return
	}
	requireCLIFaultChild(t)
	writeCoverageFile(t, generationGuardPath, generationGuardMarker)
	root := openPublicationTestRoot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checkpoint := &cliTestCheckpoint{Context: ctx, at: 2, reached: cancel}
	runtime.LockOSThread()
	installGenerationTestIOFault(t, unix.SYS_OPENAT, unix.ENOENT)
	guard, err := acquireGenerationGuard(checkpoint, root)
	if guard != nil {
		guard.Close()
	}
	if !errors.Is(err, context.Canceled) || checkpoint.checks != 2 {
		t.Fatalf("guard open race returned %v after %d attempts", err, checkpoint.checks)
	}
}

func TestGenRetainedPlanPropagatesNativeIOFaults(t *testing.T) {
	if mode := os.Getenv(genRetainedFaultMode); mode != "" {
		if os.Getenv(generationApplyIdentityFaultChild+"_PARENT") != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
			t.Fatal("Gen fault is restricted to the explicit single-thread child")
		}
		testRetainedGenerationIOFault(t, mode)
		return
	}
	for _, mode := range []string{"initial read", "file sync", "parent sync", "final read", "mixed lock sync"} {
		t.Run(mode, func(t *testing.T) {
			runGenerationApplyIdentityChild(t, "^TestGenRetainedPlanPropagatesNativeIOFaults$", genRetainedFaultMode+"="+mode, t.TempDir())
		})
	}
}

func testRetainedGenerationIOFault(t *testing.T, mode string) {
	t.Helper()
	if mode == "mixed lock sync" {
		testMixedGenerationLockSyncFault(t)
		return
	}
	ops, _ := prepareRetainedGenerationTest(t, false)
	before := addProjectSnapshot(t)
	// The filtered child thread must never return to Go's thread pool.
	runtime.LockOSThread()
	switch mode {
	case "initial read":
		testRetainedGenerationReadFault(t, ops, 1)
	case "final read":
		testRetainedGenerationReadFault(t, ops, 4)
	case "file sync":
		testRetainedGenerationSyncFault(t, ops, 3, "publish luxo.schema.json")
	case "parent sync":
		testRetainedGenerationSyncFault(t, ops, 4, "sync publication directory .")
	default:
		t.Fatalf("unexpected Gen fault mode %q", mode)
	}
	assertAddProjectSnapshot(t, before)
}

func testRetainedGenerationReadFault(t *testing.T, ops []generationFile, phase int) {
	t.Helper()
	root := openPublicationTestRoot(t)
	plan, err := inspectGenerationOperations(t.Context(), root, ops, nil, "")
	if err != nil || len(plan) != 1 {
		t.Fatalf("fault fixture did not inspect its retained file: %v %v", plan, err)
	}
	// Exercise the real comparison with a fixture-owned root so the
	// subsequent guard ReadAt would not also take the injected fault.
	checkpoint := &cliTestCheckpoint{
		Context: t.Context(), at: phase, reached: func() { installRetainedTestIOFault(t, unix.SYS_PREAD64) },
	}
	retained, err := retainCurrentGenerationOutputs(checkpoint, root, ops, plan)
	var pathErr *os.PathError
	if retained || !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "read" || checkpoint.checks != phase {
		t.Fatalf("expected read error at check %d, retained=%v checks=%d error=%v", phase, retained, checkpoint.checks, err)
	}
}

func testRetainedGenerationSyncFault(t *testing.T, ops []generationFile, phase int, operation string) {
	t.Helper()
	checkpoint := &cliTestCheckpoint{
		Context: t.Context(), at: phase, reached: func() { installRetainedTestIOFault(t, unix.SYS_FSYNC) },
	}
	err := withGenerationProject(t.Context(), func(root *os.Root) error {
		return publishGeneratedFilesAtRoot(checkpoint, root, ops)
	})
	var pathErr *os.PathError
	if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "sync" ||
		!strings.Contains(err.Error(), operation) || checkpoint.checks != phase {
		t.Fatalf("expected %q error at check %d, got checks=%d error=%v", operation, phase, checkpoint.checks, err)
	}
}

func testMixedGenerationLockSyncFault(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	const name = "luxo.lock"
	writeCoverageFile(t, name, "old lock")
	before := addProjectSnapshot(t)
	root := openPublicationTestRoot(t)
	observed, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	operation := generationFile{path: name, action: replaceGeneratedFile, data: []byte("old lock")}
	planned := plannedGenerationFile{destination: name, previous: observed}
	// Do not leak the fault into the isolated child's other Go threads.
	runtime.LockOSThread()
	installRetainedTestIOFault(t, unix.SYS_FSYNC)
	retained, err := observeUnchangedGenerationLock(root, operation, planned)
	var pathErr *os.PathError
	if retained != nil || !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "sync" {
		t.Fatalf("retained lock lost its file Sync error: retained=%v error=%v", retained != nil, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationPublicationRollsBackWhenRetainedLockParentCannotSync(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	const directory = "lock-state/current"
	const target = directory + "/stable.lock"
	if err := root.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, target, "old lock")
	original, err := root.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(target, "luxo.lock"); err != nil {
		t.Fatal(err)
	}
	checkRetainedLockParentPermissions(t, root, directory)
	writeCoverageFile(t, "luxo.schema.json", "old schema")
	before := addProjectSnapshot(t)
	ops := []generationFile{
		{path: "luxo.lock", action: replaceGeneratedFile, data: []byte("old lock"), errorContext: "write luxo.lock"},
		{path: "luxo.schema.json", action: replaceGeneratedFile, data: []byte("new schema"), errorContext: "write luxo.schema.json"},
	}
	err = withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareGenerationPublication(t.Context(), root, ops)
		if err != nil {
			return err
		}
		if journal.unchangedLock == nil || journal.unchangedLock.destination != target || len(journal.Entries) != 1 {
			t.Fatal("fixture did not prepare one changed output and one retained lock")
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			assertPublicationContent(t, "luxo.schema.json", "new schema")
			return root.Chmod(directory, 0300)
		})
	})
	if restoreErr := root.Chmod(directory, 0700); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "sync publication directory "+directory) {
		t.Fatalf("target parent Sync lost its path or permission error: %v", err)
	}
	assertAddProjectSnapshot(t, before)
	assertRetainedLockAfterRetry(t, root, target, original, ops)
}

func assertRetainedLockAfterRetry(t *testing.T, root *os.Root, target string, original os.FileInfo, ops []generationFile) {
	t.Helper()
	if err := withGenerationProject(t.Context(), func(root *os.Root) error {
		return publishGeneratedFilesAtRoot(t.Context(), root, ops)
	}); err != nil {
		t.Fatalf("retrying publication with an accessible target parent: %v", err)
	}
	current, err := root.Lstat(target)
	if err != nil || !os.SameFile(original, current) || current.Mode() != original.Mode() || !current.ModTime().Equal(original.ModTime()) {
		t.Fatalf("retry changed the retained lock: %v", err)
	}
	if destination, err := root.Readlink("luxo.lock"); err != nil || destination != target {
		t.Fatalf("retry changed the original lock link to %q: %v", destination, err)
	}
	assertPublicationContent(t, target, "old lock")
	assertPublicationContent(t, "luxo.schema.json", "new schema")
	assertPublicationMissing(t, generationTransactionPath, generationGuardPath)
}

func checkRetainedLockParentPermissions(t *testing.T, root *os.Root, directory string) {
	t.Helper()
	if err := root.Chmod(directory, 0300); err != nil {
		t.Fatal(err)
	}
	parent, err := root.Open(directory)
	if restoreErr := root.Chmod(directory, 0700); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if err == nil {
		if closeErr := parent.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		t.Skip("test user can read the directory without the read bit")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
}

func TestGenerationPublicationRollsBackWhenRetainedLockModeChanges(t *testing.T) {
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	writeCoverageFile(t, "luxo.lock", "old lock")
	writeCoverageFile(t, "luxo.schema.json", "old schema")
	before := addProjectSnapshot(t)
	original, err := root.Lstat("luxo.lock")
	if err != nil {
		t.Fatal(err)
	}
	ops := []generationFile{
		{path: "luxo.lock", action: replaceGeneratedFile, data: []byte("old lock"), errorContext: "write luxo.lock"},
		{path: "luxo.schema.json", action: replaceGeneratedFile, data: []byte("new schema"), errorContext: "write luxo.schema.json"},
	}
	err = withGenerationProject(t.Context(), func(root *os.Root) error {
		journal, err := prepareGenerationPublication(t.Context(), root, ops)
		if err != nil {
			return err
		}
		return commitGenerationPublication(t.Context(), root, journal, func(root *os.Root, transaction *generationTransaction, entry generationEntry) error {
			if err := applyGenerationEntry(root, transaction, entry); err != nil {
				return err
			}
			return root.Chmod("luxo.lock", original.Mode().Perm()^0040)
		})
	})
	current, statErr := root.Lstat("luxo.lock")
	if statErr != nil || !os.SameFile(original, current) || current.Mode().Perm() == original.Mode().Perm() {
		t.Fatalf("caller lock did not retain its external mode change: %v", statErr)
	}
	if err == nil || !strings.Contains(err.Error(), "unchanged lock file changed during generation") {
		t.Fatalf("publication did not reject modified lock metadata: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func installRetainedTestIOFault(t *testing.T, trap uint32, target ...int) {
	t.Helper()
	installGenerationTestIOFault(t, trap, unix.EIO, target...)
}

func installGenerationTestIOFault(t *testing.T, trap uint32, cause unix.Errno, target ...int) {
	t.Helper()
	// Only a single syscall on the already isolated test thread fails.
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: trap, Jf: 1},
	}
	if len(target) > 0 {
		filter[1].Jf = 3
		filter = append(filter,
			unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16}, // descriptor argument
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(target[0]), Jf: 1})
	}
	filter = append(filter,
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(cause)},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&program)), 0, 0, 0)
	runtime.KeepAlive(filter)
	if errno != 0 {
		t.Fatalf("isolated generation fixture cannot install its I/O fault: %v", errno)
	}
}
