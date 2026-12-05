//go:build amd64 || arm64

package main

import (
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

const generationStageRenameFaultChild = "LUXO_TEST_STAGE_RENAME_FAULT_CHILD"

func TestGenerationStageRenameat2PreservesNameBoundaries(t *testing.T) {
	root, transaction, records, owned := openStagePromotionFixture(t)
	pending := transaction.record(generationPendingLinkName)
	prepareStagePromotionFixture(t, root, pending, "owned")
	fd := int(records.Fd())
	defer runtime.KeepAlive(records)

	const prefix = ".luxo-stage-"
	fitting := prefix + strings.Repeat("A", generationParentNameCapacity-1-len(prefix))
	if err := renameGenerationStageExclusive(fd, fitting+"A"); !errors.Is(err, unix.ENAMETOOLONG) {
		t.Fatalf("overlong anchor returned %v, want ENAMETOOLONG", err)
	}
	if err := renameGenerationStageExclusive(fd, prefix+"invalid\x00suffix"); !errors.Is(err, unix.EINVAL) {
		t.Fatalf("anchor with embedded NUL returned %v, want EINVAL", err)
	}
	anchor := transaction.record(fitting)
	assertPublicationMissing(t, anchor, transaction.record(prefix+"invalid"))
	assertPublicationContent(t, pending, "owned data")
	if err := renameGenerationStageExclusive(fd, fitting); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat(anchor)
	if err != nil || !sameGenerationFileIdentity(owned, info) {
		t.Fatalf("rename did not preserve the staged inode: %v", err)
	}
	assertPublicationMissing(t, pending)
}

func TestGenerationStageRenameat2AvoidsCStringAllocations(t *testing.T) {
	root, transaction, records, _ := openStagePromotionFixture(t)
	const name = ".luxo-stage-AAAAAAAAAAAAAAAAAAAAAAAAAA"
	pending := transaction.record(generationPendingLinkName)
	anchor := transaction.record(name)
	prepareStagePromotionFixture(t, root, pending, "owned")
	writeCoverageFile(t, anchor, "existing data")
	fd := int(records.Fd())
	defer runtime.KeepAlive(records)

	stock := testing.AllocsPerRun(20, func() {
		if err := unix.Renameat2(fd, generationPendingLinkName, fd, name, unix.RENAME_NOREPLACE); err != unix.EEXIST {
			t.Fatalf("stock rename returned %v, want EEXIST", err)
		}
	})
	got := testing.AllocsPerRun(20, func() {
		if err := renameGenerationStageExclusive(fd, name); err != unix.EEXIST {
			t.Fatalf("stage rename returned %v, want EEXIST", err)
		}
	})
	t.Logf("rename allocations per call: stock=%g candidate=%g", stock, got)
	if got != 0 {
		t.Fatalf("expected zero allocations, got %g", got)
	}
	assertPublicationContent(t, pending, "owned data")
	assertPublicationContent(t, anchor, "existing data")
}

func TestGenerationStagePromotionRenameat2Fault(t *testing.T) {
	if child := os.Getenv(generationStageRenameFaultChild); child != "" {
		parent, mode, ok := strings.Cut(child, ":")
		if !ok || parent != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
			t.Fatal("rename fault requires the explicit single-thread child")
		}
		// The filtered thread exits with this child instead of returning to the pool.
		runtime.LockOSThread()
		verifyGenerationStageRenameFault(t, mode)
		return
	}
	for _, mode := range []string{"fallback", "collision", "denied"} {
		t.Run(mode, func(t *testing.T) {
			child := generationStageRenameFaultChild + "=" + strconv.Itoa(os.Getpid()) + ":" + mode
			runGenerationStageLeafChild(t, "^TestGenerationStagePromotionRenameat2Fault$", child, t.TempDir())
		})
	}
}

func verifyGenerationStageRenameFault(t *testing.T, mode string) {
	t.Helper()
	root := openPublicationTestRoot(t)
	const output = "luxo.schema.json"
	journal, _ := planPublicationTest(t, root, []generationFile{{path: output, action: replaceGeneratedFile}})
	tx, entry := journal.transaction, journal.Entries[0]
	records, err := tx.openStageDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer records.Close()
	const data = "staged bytes"
	file, err := root.OpenFile(entry.Stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(data); err != nil {
		t.Fatal(err)
	}
	owned, err := captureGenerationFileIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	anchor := tx.record(entry.Stage)
	collision, injected, want := prepareGenerationRenameFault(t, root, anchor, mode)
	installGenerationRenameFault(t, int(records.Fd()), injected)
	// Probe the exact descriptor and flags while the pending name is absent.
	if err := renameGenerationStageExclusive(int(records.Fd()), entry.Stage); !errors.Is(err, injected) {
		t.Fatalf("filtered renameat2 = %v, want %v", err, injected)
	}
	pending := tx.record(generationPendingLinkName)
	err = anchorNewGenerationFileAt(root, records, pending, entry.Stage, entry.Stage, owned)
	assertGenerationRenameFaultOutcome(t, root, entry, anchor, owned, collision, want, err)
	assertPublicationContent(t, entry.Stage, data)
	assertPublicationMissing(t, pending, output)
}

func prepareGenerationRenameFault(t *testing.T, root *os.Root, anchor, mode string) (os.FileInfo, unix.Errno, error) {
	t.Helper()
	switch mode {
	case "fallback":
		return nil, unix.ENOSYS, nil
	case "collision":
		writeCoverageFile(t, anchor, "prior anchor")
		info, err := root.Lstat(anchor)
		if err != nil {
			t.Fatal(err)
		}
		return info, unix.ENOSYS, unix.EEXIST
	case "denied":
		return nil, unix.EPERM, unix.EPERM
	default:
		t.Fatalf("unknown rename fault mode %q", mode)
		return nil, 0, nil
	}
}

func assertGenerationRenameFaultOutcome(t *testing.T, root *os.Root, entry generationEntry, anchor string,
	owned generationFileIdentity, collision os.FileInfo, want, err error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("stage promotion = %v, want %v", err, want)
	}
	if want != nil {
		op := "renameat"
		if collision != nil {
			op = "linkat"
		}
		var failure *os.LinkError
		if !errors.As(err, &failure) || failure.Op != op || failure.Old != generationPendingLinkName || failure.New != entry.Stage {
			t.Fatalf("lost promotion failure context: %v", err)
		}
	}
	info, err := root.Lstat(entry.Stage)
	if err != nil || !sameGenerationFileIdentity(owned, info) {
		t.Fatalf("promotion changed the opened stage's original name: %v", err)
	}
	switch {
	case want == nil:
		installed, err := root.Lstat(anchor)
		if err != nil || !os.SameFile(info, installed) {
			t.Fatalf("fallback did not anchor the opened stage inode: %v", err)
		}
	case collision != nil:
		installed, err := root.Lstat(anchor)
		if err != nil || !os.SameFile(collision, installed) {
			t.Fatalf("fallback replaced the pre-existing anchor: %v", err)
		}
		assertPublicationContent(t, anchor, "prior anchor")
	default:
		assertPublicationMissing(t, anchor)
	}
}

func installGenerationRenameFault(t *testing.T, fd int, errno unix.Errno) {
	t.Helper()
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	if runtime.GOARCH == "arm64" {
		arch = uint32(unix.AUDIT_ARCH_AARCH64)
	}
	// Match only the chosen directory descriptor and the no-replacement call.
	const load = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
	const equal = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
	const result = unix.BPF_RET | unix.BPF_K
	filter := []unix.SockFilter{
		{Code: load, K: 4}, {Code: equal, K: arch, Jf: 9},
		{Code: load, K: 0}, {Code: equal, K: unix.SYS_RENAMEAT2, Jf: 7},
		{Code: load, K: 16}, {Code: equal, K: uint32(fd), Jf: 5},
		{Code: load, K: 32}, {Code: equal, K: uint32(fd), Jf: 3},
		{Code: load, K: 48}, {Code: equal, K: unix.RENAME_NOREPLACE, Jf: 1},
		{Code: result, K: unix.SECCOMP_RET_ERRNO | uint32(errno)},
		{Code: result, K: unix.SECCOMP_RET_ALLOW},
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	_, _, err := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&program)), 0, 0, 0)
	runtime.KeepAlive(filter)
	if err != 0 {
		t.Fatalf("install renameat2 fault: %v", err)
	}
}
