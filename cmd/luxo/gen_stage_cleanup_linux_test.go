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

const generationStageLeafPath = "service/user/luxo/.luxo-stage-observed"

const generationStageLeafFDChild = "LUXO_TEST_STAGE_LEAF_FD_CHILD"

func TestGenerationStageLeafObservationFallsBackWithFewDescriptors(t *testing.T) {
	if raw := os.Getenv(generationStageLeafFDChild); raw != "" {
		allowance, err := strconv.Atoi(raw)
		if err != nil || allowance < 0 || allowance > 2 {
			t.Fatal("invalid descriptor allowance")
		}
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := root.MkdirAll(filepath.Dir(generationStageLeafPath), 0700); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(generationStageLeafPath, []byte("owned"), 0600); err != nil {
			t.Fatal(err)
		}
		owned, err := root.Lstat(generationStageLeafPath)
		if err != nil {
			t.Fatal(err)
		}
		held := occupyGenerationTestDescriptors(t, 0)
		for _, f := range held[len(held)-allowance:] {
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		_, want := root.Lstat(generationStageLeafPath)
		_, _, err, observed := observeDeepGenerationStage(root, generationStageLeafPath)
		if observed || err != nil {
			t.Fatalf("optional lookup must fall back: %v, %v", observed, err)
		}
		removed, got := removeGenerationStage(root, generationStageLeafPath, owned)
		if want == nil {
			if !removed || got != nil {
				t.Fatalf("stock success changed: %v, %v", removed, got)
			}
		} else if removed || got == nil || got.Error() != want.Error() {
			t.Fatalf("stock failure changed: %v, %v; want %v", removed, got, want)
		}
		var reopened []*os.File
		for range allowance {
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatalf("leaked optional fd: %v", err)
			}
			reopened = append(reopened, f)
		}
		for _, f := range reopened {
			_ = f.Close()
		}
		for _, f := range held {
			_ = f.Close()
		}
		return
	}
	for _, allowance := range []string{"0", "1", "2"} {
		t.Run(allowance, func(t *testing.T) {
			runGenerationStageLeafChild(t, "^TestGenerationStageLeafObservationFallsBackWithFewDescriptors$", generationStageLeafFDChild+"="+allowance, "")
		})
	}
}

const generationStageLeafFaultChild = "LUXO_TEST_STAGE_LEAF_FAULT_CHILD"

func TestGenerationStageCleanupKeepsTerminalStatFault(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on amd64 and arm64")
	}
	if parent := os.Getenv(generationStageLeafFaultChild); parent != "" {
		if parent != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
			t.Fatal("fault requires explicit single-thread child")
		}
		runtime.LockOSThread()
		root, err := os.OpenRoot(".")
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		owned, err := root.Lstat(generationStageLeafPath)
		if err != nil {
			t.Fatal(err)
		}
		// Initialize the runtime's own descriptors before reserving the
		// descriptor numbers the isolated fault is meant to affect.
		if _, kind, err, observed := observeDeepGenerationStage(root, generationStageLeafPath); !observed || err != nil || kind != unix.S_IFREG {
			t.Fatalf("unfiltered terminal observation: %v, %v, %v", observed, kind, err)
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
		installGenerationLeafFaults(t, slots[0], slots[1])
		removed, err := removeGenerationStage(root, generationStageLeafPath, owned)
		var pathErr *os.PathError
		if removed || !errors.As(err, &pathErr) || pathErr.Op != "statat" || pathErr.Path != generationStageLeafPath || !errors.Is(pathErr.Err, unix.EINTR) {
			t.Fatalf("terminal error changed: %v, %v", removed, err)
		}
		if _, err := unix.FcntlInt(uintptr(slots[0]), unix.F_GETFD, 0); err != nil {
			t.Fatalf("missing injected close failure: %v", err)
		}
		t.Log("confirmed stage terminal EINTR before optional close EIO")
		return
	}
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, filepath.Dir(generationStageLeafPath)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, generationStageLeafPath), []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	runGenerationStageLeafChild(t, "^TestGenerationStageCleanupKeepsTerminalStatFault$", generationStageLeafFaultChild+"="+strconv.Itoa(os.Getpid()), directory)
}

func runGenerationStageLeafChild(t *testing.T, pattern, variable, directory string) {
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
	child.Env = append(os.Environ(), "GOMAXPROCS=1", variable)
	child.Dir = directory
	output, err := child.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("PASS")) {
		t.Fatalf("stage child: %v\n%s", err, output)
	}
}

func TestGenerationStageLeafObservationKeepsStockFallbacks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission parity requires an unprivileged process")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(generationStageLeafPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(generationStageLeafPath, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := root.Lstat(generationStageLeafPath)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root.Name(), "service/user")
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	for _, mode := range []os.FileMode{0100, 0400, 0000} {
		if err := os.Chmod(directory, mode); err != nil {
			t.Fatal(err)
		}
		_, want := root.Lstat(generationStageLeafPath)
		_, _, err, observed := observeDeepGenerationStage(root, generationStageLeafPath)
		if observed || err != nil {
			t.Fatalf("mode %o bypassed stock fallback: %v, %v", mode, observed, err)
		}
		removed, got := removeGenerationStage(root, generationStageLeafPath, owned)
		if removed || !errors.Is(want, os.ErrPermission) || got == nil || got.Error() != want.Error() {
			t.Fatalf("mode %o: %v, %v; want %v", mode, removed, got, want)
		}
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("service/user/luxo", "service/user/prior"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("prior", "service/user/luxo"); err != nil {
		t.Fatal(err)
	}
	_, _, err, observed := observeDeepGenerationStage(root, generationStageLeafPath)
	if observed || err != nil {
		t.Fatalf("linked parent did not delegate to Root.Lstat: %v, %v", observed, err)
	}
	removed, err := removeGenerationStage(root, generationStageLeafPath, owned)
	if !removed || err != nil {
		t.Fatalf("stock rooted link traversal changed: %v, %v", removed, err)
	}
}

func TestGenerationStageCleanupKeepsRootedRemovalError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission failure requires an unprivileged process")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	parent := filepath.Dir(generationStageLeafPath)
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(generationStageLeafPath, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := root.Lstat(generationStageLeafPath)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root.Name(), parent)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	want := root.Remove(generationStageLeafPath)
	removed, err := removeGenerationStage(root, generationStageLeafPath, owned)
	if removed || !errors.Is(want, os.ErrPermission) || err == nil || err.Error() != want.Error() {
		t.Fatalf("removed = %v, %v; want %v", removed, err, want)
	}
}
