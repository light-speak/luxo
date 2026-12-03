//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const generationFstatMode = "LUXO_TEST_GEN_CWD_FSTAT_MODE"
const generationFstatParent = "LUXO_TEST_GEN_CWD_FSTAT_PARENT"

// The filtered child thread never returns to the pool. Keep its inherited
// witness and anonymous fd reservations alive until the process exits.
var generationFstatWitness *os.File
var generationFstatReservations []int

func TestGenerationPlanCwdFstatFault(t *testing.T) {
	if mode := os.Getenv(generationFstatMode); mode != "" {
		runGenerationFstatChild(t, mode)
		return
	}
	for _, mode := range []string{"control", "eio", "entry-eio"} {
		t.Run(mode, func(t *testing.T) { runGenerationFstatProcess(t, mode) })
	}
}

func runGenerationFstatProcess(t *testing.T, mode string) {
	t.Helper()
	project := t.TempDir()
	path := filepath.Join(project, "luxo.schema.json")
	if err := os.WriteFile(path, []byte("old schema"), 0640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.Lstat(project)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := os.Open(project)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := witness.Close(); err != nil {
			t.Error(err)
		}
	}()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, program, generationFstatChildArgs(t)...)
	child.Dir, child.ExtraFiles = project, []*os.File{witness}
	child.Env = append(os.Environ(), "GOMAXPROCS=1", generationFstatMode+"="+mode,
		generationFstatParent+"="+strconv.Itoa(os.Getpid()))
	output, err := child.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("verified controlled cwd fstat "+mode)) {
		t.Fatalf("isolated cwd fstat %s failed: %v\n%s", mode, err, output)
	}
	t.Logf("%s", output)
	checkGenerationFstatProject(t, project, path, directory, before, mode)
}

func generationFstatChildArgs(t *testing.T) []string {
	t.Helper()
	args := []string{"-test.run=^TestGenerationPlanCwdFstatFault$", "-test.count=1", "-test.timeout=15s", "-test.v"}
	if testing.CoverMode() != "" {
		directory := flag.Lookup("test.gocoverdir")
		if directory == nil || directory.Value.String() == "" {
			t.Fatal("covered child needs the go test coverage directory")
		}
		args = append(args, "-test.gocoverdir="+directory.Value.String())
	}
	return args
}

func runGenerationFstatChild(t *testing.T, mode string) {
	t.Helper()
	parent, err := strconv.Atoi(os.Getenv(generationFstatParent))
	if err != nil || parent != os.Getppid() || parent == os.Getpid() || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("cwd fstat injection requires the explicit single-thread child")
	}
	if mode != "control" && mode != "eio" && mode != "entry-eio" {
		t.Fatal("unknown cwd fstat mode")
	}
	// Do not unlock: a thread with a filter must never execute unrelated work.
	runtime.LockOSThread()
	generationFstatWitness = os.NewFile(3, "controlled project witness")
	witness, err := generationFstatWitness.Stat()
	cwd, cwdErr := os.Stat(".")
	if err != nil || cwdErr != nil || !witness.IsDir() || !os.SameFile(witness, cwd) {
		t.Fatalf("child cwd is not its parent's owned directory: %v, %v", err, cwdErr)
	}
	var target int
	prepared := false
	if mode == "entry-eio" {
		target = generationFstatNextFD(t)
		installGenerationFstatFault(t, target)
	}
	err = executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
		prepared = true
		plan.write("luxo.schema.json", []byte("new schema"), replaceGeneratedFile, "write schema", "")
		if mode != "entry-eio" {
			target = generationFstatNextFD(t)
			if mode == "eio" {
				installGenerationFstatFault(t, target)
			}
		}
		return nil
	})
	reserveGenerationFstatFD(t, target)
	if mode == "entry-eio" && prepared {
		t.Fatal("entry cwd stat failure reached generation preparation")
	}
	if mode == "control" {
		if err != nil {
			t.Fatal(err)
		}
	} else {
		var pathError *os.PathError
		if !errors.Is(err, unix.EIO) || !errors.As(err, &pathError) || pathError.Op != "stat" ||
			pathError.Path != "." || !errors.Is(pathError.Err, unix.EIO) {
			t.Fatalf("cwd fd=%d lost its precise stat EIO error: %v", target, err)
		}
		t.Logf("confirmed cwd File.Stat op=%s path=%s errorsIsEIO=%t targetFD=%d", pathError.Op, pathError.Path, errors.Is(err, unix.EIO), target)
	}
	t.Logf("verified controlled cwd fstat %s targetFD=%d reserved=%v", mode, target, generationFstatReservations)
}

func generationFstatNextFD(t *testing.T) int {
	t.Helper()
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Close(fd); err != nil {
		t.Fatal(err)
	}
	if fd < 4 || fd > 128 {
		t.Fatalf("unexpected anonymous fd probe: %d", fd)
	}
	// Probe immediately before the selected production open: the initial
	// openGenerationRoot cwd capture or checkGenerationProject after planning.
	// A different fd must fail the test.
	return fd
}

func reserveGenerationFstatFD(t *testing.T, target int) {
	t.Helper()
	if _, err := unix.FcntlInt(uintptr(target), unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
		t.Fatalf("filtered fd slot was not free after the production close: %v", err)
	}
	for range 128 {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
		generationFstatReservations = append(generationFstatReservations, fd)
		if fd == target {
			return
		}
		if fd > target {
			t.Fatalf("filtered fd slot was reused before reservation: got %d want %d", fd, target)
		}
	}
	t.Fatal("anonymous fd reservation exceeded its fixed bound")
}

func installGenerationFstatFault(t *testing.T, target int) {
	t.Helper()
	filter := generationFstatFilter(target)
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatalf("child cannot set no-new-privileges: %v", err)
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&program)), 0, 0, 0)
	runtime.KeepAlive(filter)
	if errno != 0 {
		t.Fatalf("child cannot install its fd-specific fstat filter: %v", errno)
	}
}

func generationFstatFilter(target int) []unix.SockFilter {
	// The same little-endian ABI/descriptor checks as access_fault_linux_test.go.
	// All other calls and descriptors pass unchanged; no TSYNC is requested.
	return []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.AUDIT_ARCH_X86_64, Jf: 7},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_FSTAT, Jf: 5},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 20},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: 0, Jf: 3},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(target), Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EIO)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
}

func checkGenerationFstatProject(t *testing.T, project, path string, directory, before os.FileInfo, mode string) {
	t.Helper()
	want := "old schema"
	if mode == "control" {
		want = "new schema"
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("child changed output outside its mode: %q, %v", data, err)
	}
	after, err := os.Lstat(path)
	if err != nil || after.Mode() != before.Mode() || mode == "eio" && !os.SameFile(before, after) {
		t.Fatalf("child changed original output identity or mode: %v", err)
	}
	oldStat, oldOK := before.Sys().(*syscall.Stat_t)
	newStat, newOK := after.Sys().(*syscall.Stat_t)
	if !oldOK || !newOK || oldStat.Uid != newStat.Uid || oldStat.Gid != newStat.Gid ||
		mode == "eio" && (oldStat.Mtim != newStat.Mtim || oldStat.Ctim != newStat.Ctim) {
		t.Fatal("child changed the original output's ownership or timestamps")
	}
	current, err := os.Lstat(project)
	if err != nil || !os.SameFile(current, directory) || current.Mode() != directory.Mode() {
		t.Fatalf("child replaced its project directory: %v", err)
	}
	entries, err := os.ReadDir(project)
	if err != nil || len(entries) != 1 || entries[0].Name() != "luxo.schema.json" {
		t.Fatalf("child retained a guard, journal, or staged output: %v, %v", entries, err)
	}
}
