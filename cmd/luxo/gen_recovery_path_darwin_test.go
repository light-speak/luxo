package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerationRecoveryReportsUnresolvableDeepWorkingDirectory(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged Unix user")
	}
	enterCacheGenerationScratch(t)
	start, err := os.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(start.Chdir(), start.Close()); err != nil {
			t.Error(err)
		}
	})
	ancestor, err := filepath.Abs("ancestor")
	if err != nil {
		t.Fatal(err)
	}
	enterDeepGenerationDirectory(t, ancestor)
	if directory, err := os.Getwd(); err != nil || len(directory) <= 1024 {
		t.Fatalf("deep directory precondition = %d bytes, %v", len(directory), err)
	}
	writeCoverageFile(t, "luxo.lock", "previous lock")
	restrictCoveragePath(t, ancestor, 0600)
	_, want := os.Getwd()
	if want == nil {
		t.Fatal("working directory remained resolvable")
	}
	if err := withGenerationPublication(t.Context(), func() error {
		t.Error("generation ran before resolving its working directory")
		return nil
	}); err == nil || err.Error() != want.Error() {
		t.Fatalf("generation error = %v, want the Getwd error %v", err, want)
	}
	assertPublicationContent(t, "luxo.lock", "previous lock")
	assertPublicationMissing(t, generationGuardPath, generationTransactionPath)
}

func enterDeepGenerationDirectory(t *testing.T, ancestor string) {
	t.Helper()
	t.Setenv("PWD", "")
	// Relative directory operations can reach a project past Darwin's
	// single-syscall PATH_MAX. Getwd must then walk up the directory tree.
	component := strings.Repeat("d", 240)
	path := ancestor
	for range 6 {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(path); err != nil {
			t.Fatal(err)
		}
		path = component
	}
}
