package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const appTestWindowsHelperMode = "LUXO_WINDOWS_TEST_PROCESS_MODE"
const appTestWindowsReadyPath = "LUXO_WINDOWS_TEST_PROCESS_READY"

func TestWindowsAppTestLauncherStopsItsTestProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, appTestExec, exe, "-test.v=test2json", "-test.run=^TestWindowsAppTestProcessHelper$")
	cmd.Env = append(cmd.Environ(), appTestWindowsHelperMode+"=wait", appTestWindowsReadyPath+"="+ready)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	pid := waitForWindowsAppTestPID(ctx, t, ready)
	child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = windows.TerminateProcess(child, 1)
		_ = windows.CloseHandle(child)
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if status, err := windows.WaitForSingleObject(child, 5000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("test process %d survived launcher termination: wait status %#x, %v", pid, status, err)
	}
}

func TestWindowsAppTestProcessPreservesChildExitError(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWindowsAppTestProcessHelper$")
	cmd.Env = append(cmd.Environ(), appTestWindowsHelperMode+"=check-exit")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test launcher did not preserve the child outcome: %v\n%s", err, out)
	}
}

func TestWindowsAppTestProcessHelper(t *testing.T) {
	switch os.Getenv(appTestWindowsHelperMode) {
	case "wait":
		path := os.Getenv(appTestWindowsReadyPath)
		temp := path + ".pending"
		if err := os.WriteFile(temp, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(temp, path); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
	case "check-exit":
		t.Setenv(appTestWindowsHelperMode, "exit")
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		err = execAppTestBinary([]string{exe, "-test.run=^TestWindowsAppTestProcessHelper$"})
		if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 23 {
			t.Fatalf("wanted original exit status 23, got %v", err)
		}
	case "exit":
		os.Exit(23)
	}
}

func waitForWindowsAppTestPID(ctx context.Context, t *testing.T, path string) uint32 {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			pid, err := strconv.ParseUint(string(data), 10, 32)
			if err != nil || pid == 0 {
				t.Fatalf("invalid test process ID %q", data)
			}
			return uint32(pid)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("test process did not signal readiness: %v", ctx.Err())
		}
	}
}
