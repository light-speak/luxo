//go:build linux && (amd64 || arm64)

package filepublish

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

const linuxACLFaultMode = "LUXO_TEST_ACL_FAULT_MODE"
const linuxACLFaultParent = "LUXO_TEST_ACL_FAULT_PARENT"
const linuxACLFaultIdentity = "LUXO_TEST_ACL_FAULT_IDENTITY"
const linuxACLFaultSource = "LUXO_TEST_ACL_FAULT_SOURCE"

// Keep child-only descriptors open until process exit so the filtered fd
// cannot be reused for any other file during coverage teardown.
var linuxACLFaultFiles [2]*os.File

const linuxACLPublicationParent = "LUXO_TEST_ACL_PUBLICATION_PARENT"

func TestLinuxReplaceOnUnsupportedACL(t *testing.T) {
	runLinuxACLPublicationChild(t, verifyLinuxReplaceOnUnsupportedACL)
}

func TestLinuxSyncObservedFilePropagatesDescriptorErrors(t *testing.T) {
	runLinuxACLPublicationChild(t, func(t *testing.T) {
		// Exercise each fault on a separate locked thread. Each filter is
		// restricted to the private file descriptor opened by this call.
		for _, check := range []struct {
			operation string
			trap      uint32
		}{
			{"stat", uint32(unix.SYS_FSTAT)},
			{"sync", uint32(unix.SYS_FSYNC)},
			{"close", uint32(unix.SYS_CLOSE)},
		} {
			t.Run(check.operation, func(t *testing.T) {
				root, err := os.OpenRoot(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				if err := root.WriteFile("original", []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				expected, err := root.Lstat("original")
				if err != nil {
					t.Fatal(err)
				}
				runtime.LockOSThread()
				fd, path := probeLinuxWriteCloseDescriptor(t, root, expected)
				installLinuxACLFault(t, fd, check.trap, unix.EIO, false)
				err = SyncObservedFile(root, "original", expected, errors.New("metadata changed"))
				var pathErr *os.PathError
				if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != check.operation || pathErr.Path != path {
					t.Fatalf("observed sync returned %v; want %s EIO for %s", err, check.operation, path)
				}
			})
		}
	})
}

func TestLinuxVerifiedReadOnlyPreservesStatAndCloseErrors(t *testing.T) {
	runLinuxACLPublicationChild(t, func(t *testing.T) {
		for _, name := range []string{"stat", "stat and close"} {
			t.Run(name, func(t *testing.T) {
				testLinuxVerifiedReadOnlyStatFailure(t, name == "stat and close")
			})
		}
	})
}

func testLinuxVerifiedReadOnlyStatFailure(t *testing.T, closeFault bool) {
	t.Helper()
	root := linuxSaveTestRoot(t)
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	probe, _, err := OpenExistingReadOnly(root, "lock", expected)
	if err != nil {
		t.Fatal(err)
	}
	fd, path := int(probe.Fd()), probe.Name()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	installLinuxACLFault(t, fd, uint32(unix.SYS_FSTAT), unix.EIO, false)
	if closeFault {
		installLinuxACLFault(t, fd, uint32(unix.SYS_CLOSE), unix.EBUSY, false)
	}
	file, err := OpenVerifiedExistingReadOnly(root, "lock", expected)
	if file != nil {
		_ = file.Close()
	}
	var first *os.PathError
	if file != nil || !errors.Is(err, unix.EIO) || !errors.As(err, &first) || first.Op != "stat" || first.Path != path {
		t.Fatalf("verified read-only = %v, %v; want stat EIO for %s", file, err, path)
	}
	if closeFault && !errors.Is(err, unix.EBUSY) {
		t.Fatalf("read identity error lost the close failure: %v", err)
	}
	if !closeFault {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
			t.Fatalf("failed identity check left fd %d open: %v", fd, err)
		}
	}
}

func runLinuxACLPublicationChild(t *testing.T, verify func(*testing.T)) {
	t.Helper()
	if marker := os.Getenv(linuxACLPublicationParent); marker != "" {
		if marker != strconv.Itoa(os.Getppid()) {
			t.Fatal("unexpected ACL fault test parent")
		}
		verify(t)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	args := linuxACLFaultChildArgs(t)
	args[0] = "-test.run=^" + t.Name() + "$"
	child := exec.CommandContext(ctx, executable, args...)
	child.Env = append(os.Environ(), linuxACLPublicationParent+"="+strconv.Itoa(os.Getpid()))
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated ACL publication test: %v\n%s", err, output)
	}
}

func verifyLinuxReplaceOnUnsupportedACL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lock")
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	before := linuxTestStat(t, path)
	runtime.LockOSThread()
	installLinuxACLFault(t, -1, uint32(unix.SYS_FGETXATTR), unix.EOPNOTSUPP, false)
	if err := Replace(path, []byte("old"), 0600); err != nil {
		t.Fatalf("save identical lock: %v", err)
	}
	if unchanged := linuxTestStat(t, path); unchanged.Ino != before.Ino {
		t.Fatal("saving identical contents replaced the inode")
	}
	if err := Replace(path, []byte("updated"), 0600); err != nil {
		t.Fatalf("save updated lock: %v", err)
	}
	after := linuxTestStat(t, path)
	if after.Ino == before.Ino || after.Uid != before.Uid || after.Gid != before.Gid || after.Mode != before.Mode {
		t.Fatalf("replacement identity or metadata: %+v, before %+v", after, before)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "updated" {
		t.Fatalf("replacement contents = %q, %v", got, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("left staged files: %v, %v", entries, err)
	}
	verifyLinuxObservedStagesWithoutACL(t, dir)
}

func verifyLinuxObservedStagesWithoutACL(t *testing.T, dir string) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	observed, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("candidate")
	synced, err := StageObservedReplacement(root, ".", "lock", data, observed)
	if err != nil {
		t.Fatal(err)
	}
	written, output, err := WriteObservedReplacementStage(root, ".", "lock", data, observed)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(output.Sync(), output.Close()); err != nil {
		t.Fatal(err)
	}
	original := linuxTestStat(t, filepath.Join(dir, "lock"))
	for _, path := range []string{synced, written} {
		info := linuxTestStat(t, filepath.Join(dir, path))
		if info.Mode != original.Mode || info.Uid != original.Uid || info.Gid != original.Gid {
			t.Fatalf("stage %q inherited incorrect metadata", path)
		}
		if content, err := root.ReadFile(path); err != nil || !bytes.Equal(content, data) {
			t.Fatalf("stage %q = %q, %v", path, content, err)
		}
		if err := root.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if content, err := root.ReadFile("lock"); err != nil || string(content) != "updated" {
		t.Fatalf("staging changed the visible lock: %q, %v", content, err)
	}
}

func TestLinuxReplacePropagatesComparisonStatFailure(t *testing.T) {
	runLinuxACLPublicationChild(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "lock")
		if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
			t.Fatal(err)
		}
		before := linuxTestStat(t, path)
		runtime.LockOSThread()
		installLinuxACLFault(t, -1, uint32(unix.SYS_FSTAT), unix.EIO, false)
		err := Replace(path, []byte("new"), 0600)
		var pathErr *os.PathError
		if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "stat" {
			t.Fatalf("comparison stat failure = %v", err)
		}
		after := linuxTestStat(t, path)
		if before.Ino != after.Ino || before.Mode != after.Mode {
			t.Fatal("failed comparison replaced the original file")
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
			t.Fatalf("failed comparison left %q, %v", got, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Fatalf("failed comparison left temporary files: %v, %v", entries, err)
		}
	})
}

func TestLinuxUnsupportedACLStagePropagatesProbeFailure(t *testing.T) {
	runLinuxACLPublicationChild(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "stage")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0640)
		if err != nil {
			t.Fatal(err)
		}
		linuxACLFaultFiles[0] = file
		setLinuxTestACL(t, path, testACLAttribute)
		before, acl := linuxTestStat(t, path), getLinuxTestACL(t, path)
		wanted := linuxAccess{mode: 0600, uid: before.Uid, gid: before.Gid, aclUnsupported: true}
		runtime.LockOSThread()
		installLinuxACLFault(t, int(file.Fd()), uint32(unix.SYS_FGETXATTR), unix.EIO, false)
		err = wanted.restore(file)
		var pathErr *os.PathError
		if !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "preserve access metadata" {
			t.Fatalf("stage probe failure = %v", err)
		}
		after := linuxTestStat(t, path)
		if before.Mode != after.Mode || before.Uid != after.Uid || before.Gid != after.Gid ||
			!bytes.Equal(acl, getLinuxTestACL(t, path)) {
			t.Fatal("failed stage probe changed access metadata")
		}
	})
}

func TestLinuxACLReadFaults(t *testing.T) {
	if mode := os.Getenv(linuxACLFaultMode); mode != "" {
		runLinuxACLFaultChild(t, mode)
		return
	}
	for _, mode := range []string{"retry-budget", "fetch-error", "unsupported-fetch", "verification-read", "save-stat", "save-acl", "write-source-close", "stage-source-close"} {
		t.Run(mode, func(t *testing.T) { runLinuxACLFaultProcess(t, mode) })
	}
}

func runLinuxACLFaultProcess(t *testing.T, mode string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	setLinuxTestACL(t, path, testACLAttribute)
	wantACL, wantInfo := getLinuxTestACL(t, path), linuxTestStat(t, path)
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, executable, linuxACLFaultChildArgs(t)...)
	child.ExtraFiles = []*os.File{file}
	identity := strconv.FormatUint(uint64(wantInfo.Dev), 10) + ":" + strconv.FormatUint(wantInfo.Ino, 10)
	child.Env = append(os.Environ(), linuxACLFaultMode+"="+mode,
		linuxACLFaultParent+"="+strconv.Itoa(os.Getpid()), linuxACLFaultIdentity+"="+identity,
		linuxACLFaultSource+"="+path)
	output, err := child.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("verified ACL syscall fault "+mode)) {
		t.Fatalf("isolated ACL fault %s: %v\n%s", mode, err, output)
	}
	t.Logf("%s", output)
	if got := getLinuxTestACL(t, path); !bytes.Equal(got, wantACL) {
		t.Errorf("child changed the original ACL: %x, want %x", got, wantACL)
	}
	if got := linuxTestStat(t, path); got.Mode != wantInfo.Mode || got.Uid != wantInfo.Uid || got.Gid != wantInfo.Gid {
		t.Error("child changed the original ownership or permissions")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
		t.Fatalf("child changed the original contents: %q, %v", got, err)
	}
}

func linuxACLFaultChildArgs(t *testing.T) []string {
	t.Helper()
	args := []string{"-test.run=^TestLinuxACLReadFaults$", "-test.count=1", "-test.timeout=15s", "-test.v"}
	if testing.CoverMode() != "" {
		directory := flag.Lookup("test.gocoverdir")
		if directory == nil || directory.Value.String() == "" {
			t.Fatal("covered subprocess needs the go test coverage directory")
		}
		args = append(args, "-test.gocoverdir="+directory.Value.String())
	}
	return args
}

func runLinuxACLFaultChild(t *testing.T, mode string) {
	t.Helper()
	parent, err := strconv.Atoi(os.Getenv(linuxACLFaultParent))
	if err != nil || parent != os.Getppid() || parent == os.Getpid() {
		t.Fatal("ACL fault filter is restricted to the explicitly spawned child")
	}
	fault, fetchOnly, number := linuxACLFaultParameters(t, mode)
	// Do not unlock: this thread and its filter must never return to other work.
	runtime.LockOSThread()
	target, witness, before := linuxACLFaultDescriptors(t)
	if mode == "write-source-close" || mode == "stage-source-close" {
		checkLinuxStageSourceCloseFault(t, target, before, mode)
		t.Logf("verified ACL syscall fault %s", mode)
		return
	}
	installLinuxACLFault(t, int(target.Fd()), number, fault, fetchOnly)
	if mode == "save-stat" || mode == "save-acl" {
		checkLinuxSaveAccessFault(t, mode, target, witness, fault)
		t.Logf("verified ACL syscall fault %s", mode)
		return
	}
	if fetchOnly {
		if size, err := unix.Fgetxattr(int(target.Fd()), accessACLName, nil); err != nil || size != len(before.acl) {
			t.Fatalf("real ACL sizing failed before the injected fetch: %d, %v", size, err)
		}
	}
	if mode == "verification-read" {
		err = before.restore(target)
	} else {
		var acl []byte
		var unsupported bool
		acl, unsupported, err = readLinuxACL(int(target.Fd()))
		if acl != nil || unsupported {
			t.Fatalf("failed fetch returned ACL bytes or lost the supported state: %x, %v", acl, unsupported)
		}
	}
	if !errors.Is(err, fault) {
		t.Fatalf("ACL fault %s = %v, want %v", mode, err, fault)
	}
	if mode == "verification-read" {
		var pathError *os.PathError
		if !errors.As(err, &pathError) || pathError.Op != "preserve access metadata" || pathError.Path != target.Name() {
			t.Fatalf("verification failure lost its file operation: %v", err)
		}
	}
	got, err := readLinuxAccess(int(witness.Fd()))
	if err != nil || got.mode != before.mode || got.uid != before.uid || got.gid != before.gid || !bytes.Equal(got.acl, before.acl) {
		t.Fatalf("unfiltered duplicate descriptor changed metadata: %+v, %v", got, err)
	}
	t.Logf("verified ACL syscall fault %s", mode)
}

func linuxACLFaultParameters(t *testing.T, mode string) (unix.Errno, bool, uint32) {
	t.Helper()
	fault, fetchOnly := unix.EIO, true
	number := uint32(unix.SYS_FGETXATTR)
	switch mode {
	case "retry-budget":
		fault = unix.ERANGE
	case "fetch-error":
	case "unsupported-fetch":
		fault = unix.EOPNOTSUPP
	case "verification-read", "save-acl":
		fetchOnly = false
	case "save-stat":
		fetchOnly = false
		number = uint32(unix.SYS_FSTAT)
	case "write-source-close", "stage-source-close":
		fetchOnly = false
	default:
		t.Fatal("unknown ACL fault case")
	}
	return fault, fetchOnly, number
}

func checkLinuxStageSourceCloseFault(t *testing.T, target *os.File, before linuxAccess, mode string) {
	t.Helper()
	source := os.Getenv(linuxACLFaultSource)
	root, err := os.OpenRoot(filepath.Dir(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	expected, err := root.Lstat("original")
	if err != nil {
		t.Fatal(err)
	}
	witness, err := target.Stat()
	if err != nil || !os.SameFile(witness, expected) {
		t.Fatalf("source name does not match inherited private file: %v", err)
	}
	prepareLinuxWriteCloseFixture(t, root, expected)
	fd, closePath := probeLinuxWriteCloseDescriptor(t, root, expected)
	// No concurrent I/O is started. Keep the rejected-close descriptor open
	// until child exit, so coverage teardown cannot reuse the filtered fd.
	installLinuxACLFault(t, fd, uint32(unix.SYS_CLOSE), unix.EIO, false)
	var path string
	var stage *os.File
	if mode == "stage-source-close" {
		path, err = StageObservedReplacement(root, "private", "original", []byte("new"), expected)
	} else {
		path, stage, err = WriteObservedReplacementStage(root, "private", "original", []byte("new"), expected)
		if stage != nil {
			_ = stage.Close()
		}
	}
	var pathError *os.PathError
	if path != "" || stage != nil || !errors.Is(err, unix.EIO) || !errors.As(err, &pathError) ||
		pathError.Op != "close" || pathError.Path != closePath {
		t.Fatalf("source close failure = %q, %v, %v; want empty stage and close EIO", path, stage, err)
	}
	assertLinuxWriteCloseCleanup(t, root, expected, fd, before)
}

func prepareLinuxWriteCloseFixture(t *testing.T, root *os.Root, expected os.FileInfo) {
	t.Helper()
	if err := root.Mkdir("private", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("private/retained", []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	// Warm the shared stage setup before reserving the next source fd.
	path, stage, err := WriteObservedReplacementStage(root, "private", "original", []byte("warm"), expected)
	if err != nil || stage == nil {
		t.Fatalf("unfiltered stage preparation = %q, %v, %v", path, stage, err)
	}
	if err := errors.Join(stage.Close(), root.Remove(path)); err != nil {
		t.Fatal(err)
	}
}

func probeLinuxWriteCloseDescriptor(t *testing.T, root *os.Root, expected os.FileInfo) (int, string) {
	t.Helper()
	file, _, err := openForSave(root, "original", expected)
	if err != nil {
		t.Fatal(err)
	}
	fd, path := int(file.Fd()), file.Name()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
		t.Fatalf("source fd %d was not released before filtering: %v", fd, err)
	}
	return fd, path
}

func assertLinuxWriteCloseCleanup(t *testing.T, root *os.Root, expected os.FileInfo, fd int, before linuxAccess) {
	t.Helper()
	var pinned unix.Stat_t
	want := expected.Sys().(*syscall.Stat_t)
	if err := unix.Fstat(fd, &pinned); err != nil || pinned.Dev != uint64(want.Dev) || pinned.Ino != want.Ino {
		t.Fatalf("rejected close did not retain the exact source fd: %+v, %v", pinned, err)
	}
	access, err := readLinuxAccess(fd)
	if err != nil || access.mode != before.mode || access.uid != before.uid || access.gid != before.gid ||
		!bytes.Equal(access.acl, before.acl) {
		t.Fatalf("source close failure changed access metadata: %+v, %v", access, err)
	}
	entries, err := os.ReadDir(filepath.Join(root.Name(), "private"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "retained" {
		t.Fatalf("source close failure retained a private stage: %v, %v", entries, err)
	}
	if data, err := root.ReadFile("private/retained"); err != nil || string(data) != "retained" {
		t.Fatalf("source close failure changed the retained sibling: %q, %v", data, err)
	}
	actual, err := root.Lstat("original")
	if err != nil || !os.SameFile(actual, expected) {
		t.Fatalf("source close failure changed the original identity: %v", err)
	}
	if data, err := root.ReadFile("original"); err != nil || string(data) != "old" {
		t.Fatalf("source close failure changed the original contents: %q, %v", data, err)
	}
}

func checkLinuxSaveAccessFault(t *testing.T, mode string, target, witness *os.File, fault error) {
	t.Helper()
	expected, err := witness.Stat()
	if err != nil {
		t.Fatal(err)
	}
	root := linuxSaveTestRoot(t)
	wantOp := "read access metadata"
	if mode == "save-stat" {
		wantOp = "stat"
	}
	_, err = captureLinuxSaveAccess(root, "lock", target, expected)
	var pathError *os.PathError
	if !errors.Is(err, fault) || !errors.As(err, &pathError) ||
		pathError.Op != wantOp || pathError.Path != target.Name() {
		t.Fatalf("save %s fault returned %v, want %s and %v", mode, err, wantOp, fault)
	}
	_, err = stageObservedReplacement(root, ".", "lock", []byte("new"), target, expected)
	if !errors.Is(err, fault) || !errors.As(err, &pathError) ||
		pathError.Op != wantOp || pathError.Path != target.Name() {
		t.Fatalf("observed stage %s fault returned %v, want %s and %v", mode, err, wantOp, fault)
	}
	path, stage, err := writeObservedReplacementStage(root, ".", "lock", []byte("new"), target, expected)
	if stage != nil {
		_ = stage.Close()
	}
	if path != "" || stage != nil || !errors.Is(err, fault) || !errors.As(err, &pathError) ||
		pathError.Op != wantOp || pathError.Path != target.Name() {
		t.Fatalf("written stage %s fault returned %q, %v, %v; want original access error", mode, path, stage, err)
	}
}

func linuxACLFaultDescriptors(t *testing.T) (*os.File, *os.File, linuxAccess) {
	t.Helper()
	target := os.NewFile(3, "private ACL target")
	var info unix.Stat_t
	if err := unix.Fstat(int(target.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	identity := strconv.FormatUint(uint64(info.Dev), 10) + ":" + strconv.FormatUint(info.Ino, 10)
	if info.Mode&unix.S_IFMT != unix.S_IFREG || identity != os.Getenv(linuxACLFaultIdentity) {
		t.Fatal("child descriptor does not match its parent's private regular file")
	}
	fd, err := unix.Dup(int(target.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	witness := os.NewFile(uintptr(fd), "private unfiltered ACL witness")
	linuxACLFaultFiles = [2]*os.File{target, witness}
	before, err := readLinuxAccess(int(target.Fd()))
	if err != nil || len(before.acl) == 0 {
		t.Fatalf("child needs a real named ACL: %+v, %v", before, err)
	}
	return target, witness, before
}

func installLinuxACLFault(t *testing.T, fd int, number uint32, fault unix.Errno, fetchOnly bool) {
	t.Helper()
	filter := linuxACLFaultFilter(fd, number, fault, fetchOnly)
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatalf("child cannot set no-new-privileges: %v", err)
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&program)), 0, 0, 0)
	runtime.KeepAlive(filter)
	if errno != 0 {
		t.Fatalf("child cannot install its descriptor-specific ACL filter: %v", errno)
	}
}

func linuxACLFaultFilter(fd int, number uint32, fault unix.Errno, fetchOnly bool) []unix.SockFilter {
	architecture := uint32(unix.AUDIT_ARCH_X86_64)
	if runtime.GOARCH == "arm64" {
		architecture = unix.AUDIT_ARCH_AARCH64
	}
	// seccomp_data offsets below use the native little-endian 64-bit ABI.
	// All mismatches go to ALLOW; only the selected call on this fd is changed.
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: architecture, Jf: 11},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: number, Jf: 9},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 20},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: 0, Jf: 7},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(fd), Jf: 5},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 40},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: 0, Jf: 2},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 44},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: 0, Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(fault)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	if !fetchOnly {
		filter[8] = filter[12]
	}
	if fd < 0 {
		filter[4] = unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JA, K: 3}
	}
	return filter
}
