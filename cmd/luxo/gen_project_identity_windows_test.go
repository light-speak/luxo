//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestGenerationPlanPreservesWindowsBlockedRename(t *testing.T) {
	for _, scenario := range []string{"renamed directory", "replaced path", "replaced path and cwd"} {
		t.Run(scenario, func(t *testing.T) {
			expected := windowsHeldProjectRenameError(t)
			base := t.TempDir()
			project, moved := filepath.Join(base, "project"), filepath.Join(base, "moved")
			if err := os.Mkdir(project, 0700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(project)
			writeCoverageFile(t, "luxo.schema.json", "original schema")
			original, err := os.Lstat("luxo.schema.json")
			if err != nil {
				t.Fatal(err)
			}
			var renameErr error
			var reached bool
			err = executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
				plan.write("luxo.schema.json", []byte("new schema"), replaceGeneratedFile, "write schema", "")
				if _, err := os.Lstat(generationGuardPath); err != nil {
					return err
				}
				reached = true
				renameErr = os.Rename(project, moved)
				return renameErr
			})
			if !reached || !errors.Is(renameErr, expected) || !errors.Is(err, expected) || strings.Contains(err.Error(), "generation project changed") {
				t.Fatalf("blocked rename changed phase or error: reached=%v rename=%v result=%v expected=%d", reached, renameErr, err, expected)
			}
			t.Logf("stage=prepare/rename identityCheckReached=false controlErrno=%d resultErrno=%d", expected, expected)
			checkGenerationProjectUnchanged(t, project, "original schema", original)
			if _, err := os.Lstat(moved); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("blocked rename created its destination: %v", err)
			}
		})
	}
}

func windowsHeldProjectRenameError(t *testing.T) syscall.Errno {
	t.Helper()
	base := t.TempDir()
	project, moved := filepath.Join(base, "control"), filepath.Join(base, "moved")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	root, err := openGenerationRoot()
	if err != nil {
		t.Fatal(err)
	}
	renameErr := os.Rename(project, moved)
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	var code syscall.Errno
	if !errors.As(renameErr, &code) || code != syscall.ERROR_ACCESS_DENIED && code != windows.ERROR_SHARING_VIOLATION {
		t.Fatalf("native held-root control did not reject rename with a documented access/share error: %v", renameErr)
	}
	t.Logf("nativeRenameControlErrno=%d", code)
	return code
}
