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
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestGenerationApplyIdentityAvoidsFileInfoAllocation(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	for _, phase := range []string{"first", "replace"} {
		t.Run(phase, func(t *testing.T) {
			root, transaction, entry := newGenerationApplyIdentityFixture(t)
			if phase == "first" {
				entry.Backup, entry.backupRecordPath = "", ""
			} else {
				if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
					t.Fatal(err)
				}
			}
			want := testing.AllocsPerRun(20, func() {
				if _, matched, err := stockGenerationApplyIdentity(root, transaction, entry, entry.Destination); !matched || err != nil {
					t.Fatalf("stock = %v,%v", matched, err)
				}
			})
			got := testing.AllocsPerRun(20, func() {
				if _, matched, err := generationApplyIdentityMatches(root, transaction, &entry, entry.Destination); !matched || err != nil {
					t.Fatalf("candidate = %v,%v", matched, err)
				}
			})
			t.Logf("fresh apply identities: stock=%v candidate=%v", want, got)
			if got >= want {
				t.Fatalf("apply observations did not reduce allocation: %v >= %v", got, want)
			}
		})
	}
}

func TestGenerationApplyIdentityReusesOnlyRootForPair(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	root, transaction, paired := newGenerationApplyIdentityFixture(t)
	if err := root.WriteFile(paired.backupRecordPath, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link(paired.backupRecordPath, paired.Destination); err != nil {
		t.Fatal(err)
	}
	single := paired
	single.Backup, single.backupRecordPath = "", ""
	singleAllocations := testing.AllocsPerRun(20, func() {
		present, matches, err := generationApplyIdentityMatches(root, transaction, &single, single.Destination)
		if present || matches || err != nil {
			t.Fatalf("new-file lookup of an occupied destination = (%v, %v, %v)", present, matches, err)
		}
	})
	pairedAllocations := testing.AllocsPerRun(20, func() {
		present, matches, err := generationApplyIdentityMatches(root, transaction, &paired, paired.Destination)
		if !present || !matches || err != nil {
			t.Fatalf("existing file and matching backup = (%v, %v, %v)", present, matches, err)
		}
	})
	t.Logf("fresh destination and backup allocations: single=%g paired=%g", singleAllocations, pairedAllocations)
	if pairedAllocations != singleAllocations {
		t.Fatalf("a second observation allocated %g objects, want no additional allocation", pairedAllocations-singleAllocations)
	}
}

func TestGenerationApplyIdentityKeepsPermissionAndParentLinkFallback(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission parity requires an unprivileged process")
	}
	root, transaction, entry := newGenerationApplyIdentityFixture(t)
	if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"service/user", transaction.path} {
		absolute := filepath.Join(root.Name(), path)
		t.Cleanup(func() { _ = os.Chmod(absolute, 0700) })
		for _, mode := range []os.FileMode{0100, 0400, 0000} {
			if err := os.Chmod(absolute, mode); err != nil {
				t.Fatal(err)
			}
			assertGenerationApplyIdentityParity(t, root, transaction, entry)
		}
		if err := os.Chmod(absolute, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Rename("service/user/luxo", "service/user/prior"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("prior", "service/user/luxo"); err != nil {
		t.Fatal(err)
	}
	assertGenerationApplyIdentityParity(t, root, transaction, entry)
}

const generationApplyIdentityFDChild = "LUXO_TEST_APPLY_IDENTITY_FD"

func TestGenerationApplyIdentityReleasesOptionalDescriptors(t *testing.T) {
	if raw := os.Getenv(generationApplyIdentityFDChild); raw != "" {
		allowance, err := strconv.Atoi(raw)
		if err != nil || allowance < 0 || allowance > 3 {
			t.Fatal("invalid descriptor allowance")
		}
		root, transaction, entry := newGenerationApplyIdentityFixture(t)
		if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
			t.Fatal(err)
		}
		held := occupyGenerationTestDescriptors(t, 0)
		for _, file := range held[len(held)-allowance:] {
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		assertGenerationApplyIdentityParity(t, root, transaction, entry)
		var reopened []*os.File
		for range allowance {
			file, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatalf("optional observation leaked a descriptor: %v", err)
			}
			reopened = append(reopened, file)
		}
		for _, file := range reopened {
			_ = file.Close()
		}
		for _, file := range held {
			_ = file.Close()
		}
		return
	}
	for _, allowance := range []string{"0", "1", "2", "3"} {
		t.Run(allowance, func(t *testing.T) {
			runGenerationApplyIdentityChild(t, "^TestGenerationApplyIdentityReleasesOptionalDescriptors$", generationApplyIdentityFDChild+"="+allowance, "")
		})
	}
}

const generationApplyIdentityFaultChild = "LUXO_TEST_APPLY_IDENTITY_FAULT"

// A deeper physical target distinguishes the two native terminal descriptors.
const generationApplyIdentityFaultPath = "service/user/luxo/nested/model.gen.go"

func TestGenerationApplyIdentityKeepsTerminalStatFaultOrder(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	if phase := os.Getenv(generationApplyIdentityFaultChild); phase != "" {
		if os.Getenv(generationApplyIdentityFaultChild+"_PARENT") != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
			t.Fatal("fault requires the explicit single-thread child")
		}
		testGenerationApplyIdentityFaultChild(t, phase)
		return
	}
	for _, phase := range []string{"current with close", "anchor"} {
		t.Run(phase, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.MkdirAll(filepath.Join(directory, filepath.Dir(generationApplyIdentityFaultPath)), 0700); err != nil {
				t.Fatal(err)
			}
			runGenerationApplyIdentityChild(t, "^TestGenerationApplyIdentityKeepsTerminalStatFaultOrder$", generationApplyIdentityFaultChild+"="+phase, directory)
		})
	}
}

func testGenerationApplyIdentityFaultChild(t *testing.T, phase string) {
	t.Helper()
	runtime.LockOSThread()
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction := &generationTransaction{path: generationPrivatePrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAA"}
	if err := root.Mkdir(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	entry := generationEntry{Destination: generationApplyIdentityFaultPath, Backup: "old-0"}
	entry.backupRecordPath = transaction.record(entry.Backup)
	if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
		t.Fatal(err)
	}
	var slots [3]int
	for i := range slots {
		slots[i], err = unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, fd := range slots {
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
	// The four-parent current walk ends in slot2 and the one-parent anchor
	// in slot1. Only the root can remain open between walks.
	faultFD, closeFD, wantPath := slots[1], -1, entry.backupRecordPath
	if phase == "current with close" {
		faultFD, closeFD, wantPath = slots[2], slots[0], entry.Destination
	}
	installGenerationLeafFaults(t, closeFD, faultFD)
	_, matched, err := generationApplyIdentityMatches(root, transaction, &entry, entry.Destination)
	var pathErr *os.PathError
	if matched || !errors.As(err, &pathErr) || pathErr.Op != "statat" || pathErr.Path != wantPath || !errors.Is(pathErr.Err, unix.EINTR) {
		t.Fatalf("terminal error/order changed: matched=%v error=%v, want %q", matched, err, wantPath)
	}
	if closeFD >= 0 {
		if _, err := unix.FcntlInt(uintptr(closeFD), unix.F_GETFD, 0); err != nil {
			t.Fatalf("missing injected optional-root close error: %v", err)
		}
	}
	t.Log("confirmed native apply terminal EINTR and observation order")
}

func requireCLIFaultChild(t *testing.T) {
	t.Helper()
	if os.Getenv(generationApplyIdentityFaultChild+"_PARENT") != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("CLI fault is restricted to the explicit single-thread child")
	}
}

func runGenerationApplyIdentityChild(t *testing.T, pattern, variable, directory string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	args := []string{"-test.run=" + pattern, "-test.count=1", "-test.v"}
	if testing.CoverMode() != "" {
		cover := flag.Lookup("test.gocoverdir")
		if cover == nil || cover.Value.String() == "" {
			t.Fatal("covered child requires its coverage directory")
		}
		args = append(args, "-test.gocoverdir="+cover.Value.String())
	}
	child := exec.CommandContext(ctx, executable, args...)
	child.Dir = directory
	child.Env = append(os.Environ(), "GOMAXPROCS=1", variable, generationApplyIdentityFaultChild+"_PARENT="+strconv.Itoa(os.Getpid()))
	output, err := child.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("PASS")) {
		t.Fatalf("apply identity child: %v\n%s", err, output)
	}
}
