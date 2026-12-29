//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAppTestProcessGroupErrors(t *testing.T) {
	for _, tc := range []struct{ err, want error }{
		{nil, nil},
		{syscall.ESRCH, os.ErrProcessDone},
		{syscall.EPERM, syscall.EPERM},
	} {
		if got := appTestGroupSignalError(tc.err); got != tc.want {
			t.Fatalf("group signal %v: got %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestAppTestInterruptStopsDescendants(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) { assertAppTestInterruptStopsDescendants(t, sig) })
	}
}

func assertAppTestInterruptStopsDescendants(t *testing.T, sig os.Signal) {
	t.Helper()
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 7}"})
	writeCoverageFile(t, "checks/interrupt_test.go", appTestInterruptSource)
	if _, _, err := generateProject(t.Context(), io.Discard, generationOptions{}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAppTestInterruptHelper$")
	cmd.Env = append(cmd.Environ(), "LUXO_APP_TEST_INTERRUPT_HELPER=1")
	cmd.WaitDelay = time.Second
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove("checks/interrupt.ready") })
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
ready:
	for {
		_, err := os.Stat("checks/interrupt.ready")
		if err == nil {
			break ready
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("CLI exited before the application test started: %v / %s", err, &log)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}

	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exit *exec.ExitError
		var report appTestReport
		decodeErr := json.Unmarshal(out.Bytes(), &report)
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || decodeErr != nil || report.Status != "incomplete" {
			t.Fatalf("interrupted test result: %v / %s / %s / %v", err, &out, &log, decodeErr)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	lock, err := os.OpenFile("checks/interrupt.lock", os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	deadline := time.Now().Add(time.Second)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			t.Fatalf("the application test retained its lock after interruption: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAppTestInterruptHelper(t *testing.T) {
	if os.Getenv("LUXO_APP_TEST_INTERRUPT_HELPER") != "1" {
		return
	}
	cmd := newAppTestCommand()
	cmd.SetArgs([]string{"--json", "TestInterrupt"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

const appTestInterruptSource = `package checks

import (
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

func TestInterrupt(t *testing.T) {
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	lock, err := os.Create("interrupt.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("interrupt.ready", nil, 0600); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		if _, err := os.Stat("interrupt.ready"); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
`

func TestAppTestDiscoversPackagesAndPlatformTogether(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 7}"})
	writeCoverageFile(t, "checks/quantity_test.go", "package checks\nimport \"testing\"\nfunc TestQuantity(t *testing.T) {}\n")
	if _, _, err := generateProject(t.Context(), io.Discard, generationOptions{}); err != nil {
		t.Fatal(err)
	}
	driver, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("GO_TEST_DRIVER", driver)
	t.Setenv("GO_PLATFORM_STARTED", filepath.Join(dir, "platform"))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Require both independent commands to start before listing can finish.
	script := `#!/bin/sh
case "$1" in
    env) : > "$GO_PLATFORM_STARTED" ;;
    list) while ! test -f "$GO_PLATFORM_STARTED"; do sleep 0.02; done ;;
esac
exec "$GO_TEST_DRIVER" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var log bytes.Buffer
	result, err := runAppTests(ctx, []string{"TestQuantity"}, false, &log)
	if err != nil || result.Status != "passed" {
		t.Fatalf("independent Go commands did not finish: %v / %v / %s", err, result, &log)
	}
}
