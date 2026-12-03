//go:build linux && amd64

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

const generationRootOpeningMode = "LUXO_TEST_GEN_ROOT_OPEN_MODE"

func TestGenerationRootOpeningErrorBoundaries(t *testing.T) {
	if mode := os.Getenv(generationRootOpeningMode); mode != "" {
		runGenerationRootOpeningChild(t, mode)
		return
	}
	for _, mode := range []string{"open cwd", "getwd", "resolve cwd", "open root", "close without root", "close with root", "validate root"} {
		t.Run(mode, func(t *testing.T) {
			if os.Geteuid() == 0 && (mode == "open cwd" || mode == "resolve cwd") {
				t.Skip("real search/read permission checks require an unprivileged process")
			}
			runGenerationApplyIdentityChild(t, "^TestGenerationRootOpeningErrorBoundaries$", generationRootOpeningMode+"="+mode, t.TempDir())
		})
	}
}

func runGenerationRootOpeningChild(t *testing.T, mode string) {
	t.Helper()
	if os.Getenv(generationApplyIdentityFaultChild+"_PARENT") != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("root opening fault requires the explicit single-thread child")
	}
	// A filtered thread never returns to Go's thread pool. Reserved descriptors
	// remain private to this child and are reclaimed by process exit.
	runtime.LockOSThread()
	working := prepareGenerationRootOpeningDirectory(t, mode)
	resolved, resolveErr := checkGenerationRootOpeningPreconditions(t, mode, working)
	cwdFD, rootFD := -1, -1
	switch mode {
	case "open root":
		occupyGenerationTestDescriptors(t, 1)
	case "close without root", "close with root", "validate root":
		cwdFD, rootFD = probeGenerationRootOpeningFDs(t)
		trap, target := uint32(unix.SYS_CLOSE), cwdFD
		if mode == "validate root" {
			trap, target = unix.SYS_NEWFSTATAT, rootFD
		}
		installGenerationRootOpeningFault(t, trap, target)
	}
	root, err := openGenerationRoot()
	if root != nil {
		closeErr := root.Close()
		checkGenerationRootOpeningFDs(t, mode, cwdFD, rootFD)
		t.Fatalf("failed root opening returned a live Root: %v, close=%v", err, closeErr)
	}
	checkGenerationRootOpeningFDs(t, mode, cwdFD, rootFD)
	assertGenerationRootOpeningError(t, mode, err, resolveErr, resolved)
	t.Logf("verified root opening boundary %q with no returned Root", mode)
}

func prepareGenerationRootOpeningDirectory(t *testing.T, mode string) string {
	t.Helper()
	original, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	working := filepath.Join(parent, "working")
	if err := os.Mkdir(working, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(working); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, path := range []string{parent, working} {
			if err := os.Chmod(path, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		}
		if err := os.Chdir(original); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("PWD", "")
	switch mode {
	case "open cwd":
		if err := os.Chmod(working, 0100); err != nil {
			t.Fatal(err)
		}
	case "getwd", "close without root":
		if err := os.Remove(working); err != nil {
			t.Fatal(err)
		}
	case "resolve cwd":
		if err := os.Chmod(parent, 0600); err != nil {
			t.Fatal(err)
		}
	case "open root", "close with root", "validate root":
	default:
		t.Fatalf("unknown root opening boundary %q", mode)
	}
	return working
}

func checkGenerationRootOpeningPreconditions(t *testing.T, mode, working string) (string, error) {
	t.Helper()
	if mode == "open cwd" {
		return "", nil
	}
	current, err := os.Open(".")
	if err != nil {
		t.Fatalf("cwd open consumed the intended later failure: %v", err)
	}
	_, statErr := current.Stat()
	if err := errors.Join(statErr, current.Close()); err != nil {
		t.Fatalf("cwd stat/close consumed the intended later failure: %v", err)
	}
	directory, err := os.Getwd()
	if mode == "getwd" || mode == "close without root" {
		if !errors.Is(err, unix.ENOENT) {
			t.Fatalf("removed cwd did not establish Getwd ENOENT: %q, %v", directory, err)
		}
		return "", nil
	}
	if err != nil || !filepath.IsAbs(directory) {
		t.Fatalf("Getwd consumed the intended later failure for %q: %q, %v", working, directory, err)
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if mode == "resolve cwd" {
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("missing ancestor search permission did not establish EvalSymlinks failure: %q, %v", resolved, err)
		}
		return "", err
	}
	if err != nil {
		t.Fatal(err)
	}
	return resolved, nil
}

func assertGenerationRootOpeningError(t *testing.T, mode string, err, resolveErr error, resolved string) {
	t.Helper()
	switch mode {
	case "open cwd":
		assertGenerationRootOpeningPathError(t, err, "open", ".", os.ErrPermission)
	case "getwd":
		var call *os.SyscallError
		if !errors.As(err, &call) || call.Syscall != "getwd" || !errors.Is(err, unix.ENOENT) {
			t.Fatalf("Getwd lost its actual removed-directory error: %v", err)
		}
	case "resolve cwd":
		if err == nil || resolveErr == nil || err.Error() != resolveErr.Error() {
			t.Fatalf("EvalSymlinks lost its actual permission error: got %v, want %v", err, resolveErr)
		}
	case "open root":
		assertGenerationRootOpeningPathError(t, err, "open", resolved, unix.EMFILE)
	case "close without root", "close with root":
		assertGenerationRootOpeningPathError(t, err, "close", ".", unix.EIO)
		if mode == "close without root" && !errors.Is(err, unix.ENOENT) {
			t.Fatalf("cwd Close masked the earlier Getwd error: %v", err)
		}
	case "validate root":
		assertGenerationRootOpeningPathError(t, err, "statat", ".", unix.EIO)
		if !strings.Contains(err.Error(), "verify generation project root") {
			t.Fatalf("initial rooted Lstat lost its operation: %v", err)
		}
	}
}

func assertGenerationRootOpeningPathError(t *testing.T, err error, operation, path string, cause error) {
	t.Helper()
	var actual *os.PathError
	if !errors.As(err, &actual) || actual.Op != operation || actual.Path != path || !errors.Is(err, cause) {
		t.Fatalf("root opening lost %s %q with %v: %v", operation, path, cause, err)
	}
}

func probeGenerationRootOpeningFDs(t *testing.T) (int, int) {
	t.Helper()
	first, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	second, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		unix.Close(first)
		t.Fatal(err)
	}
	if err := errors.Join(unix.Close(second), unix.Close(first)); err != nil {
		t.Fatal(err)
	}
	if first < 3 || second <= first || second > 128 {
		t.Fatalf("unexpected anonymous root-opening fd slots: %d, %d", first, second)
	}
	return first, second
}

func installGenerationRootOpeningFault(t *testing.T, trap uint32, target int) {
	t.Helper()
	filter := generationFstatFilter(target)
	if filter[3].K != unix.SYS_FSTAT {
		t.Fatal("existing fd-specific filter changed its syscall selector")
	}
	filter[3].K = trap
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&program)), 0, 0, 0)
	runtime.KeepAlive(filter)
	if errno != 0 {
		t.Fatal(errno)
	}
}

func checkGenerationRootOpeningFDs(t *testing.T, mode string, cwdFD, rootFD int) {
	t.Helper()
	if mode == "open root" {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatalf("OpenRoot failure leaked the only available fd: %v", err)
		}
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
	if cwdFD < 0 {
		return
	}
	_, cwdErr := unix.FcntlInt(uintptr(cwdFD), unix.F_GETFD, 0)
	_, rootErr := unix.FcntlInt(uintptr(rootFD), unix.F_GETFD, 0)
	// Protect a freed filtered slot before any assertion can invoke test
	// cleanup. A denied Close leaves only this child's cwd fd open.
	if errors.Is(rootErr, unix.EBADF) {
		reserveGenerationFstatFD(t, rootFD)
	} else if errors.Is(cwdErr, unix.EBADF) {
		reserveGenerationFstatFD(t, cwdFD)
	}
	if mode == "validate root" && !errors.Is(cwdErr, unix.EBADF) || mode != "validate root" && cwdErr != nil {
		t.Fatalf("cwd fd=%d did not reflect the selected close behavior: %v", cwdFD, cwdErr)
	}
	if !errors.Is(rootErr, unix.EBADF) {
		t.Fatalf("failed opening retained its root fd=%d: %v", rootFD, rootErr)
	}
}
