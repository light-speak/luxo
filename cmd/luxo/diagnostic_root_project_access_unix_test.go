//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerationPlanRechecksProjectAccess(t *testing.T) {
	for _, scenario := range []string{"read removed", "search removed after cwd change"} {
		t.Run(scenario, func(t *testing.T) {
			base := t.TempDir()
			project, other := filepath.Join(base, "project"), filepath.Join(base, "other")
			for _, directory := range []string{project, other} {
				if err := os.Mkdir(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(project)
			t.Cleanup(func() { _ = os.Chmod(project, 0700) })
			writeCoverageFile(t, "luxo.schema.json", "original schema")
			original, err := os.Lstat("luxo.schema.json")
			if err != nil {
				t.Fatal(err)
			}
			var guard os.FileInfo
			err = executeGenerationPlan(t.Context(), func(plan *generationPlan) error {
				var err error
				guard, err = os.Lstat(generationGuardPath)
				if err != nil {
					return err
				}
				plan.write("luxo.schema.json", []byte("new schema"), replaceGeneratedFile, "write schema", "")
				return removeGenerationProjectAccess(t, project, other, scenario)
			})
			if err == nil || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("access loss was not preserved: %v", err)
			}
			if err := os.Chmod(project, 0700); err != nil {
				t.Fatal(err)
			}
			if scenario == "search removed after cwd change" {
				current, err := os.Lstat(filepath.Join(project, generationGuardPath))
				if err != nil || !os.SameFile(current, guard) {
					t.Fatalf("cleanup did not retain the inaccessible owned guard: %v", err)
				}
			}
			if err := os.Chdir(project); err != nil {
				t.Fatal(err)
			}
			if err := withGenerationPublication(t.Context(), func() error { return nil }); err != nil {
				t.Fatalf("restored project did not recover its guard: %v", err)
			}
			checkGenerationProjectUnchanged(t, project, "original schema", original)
			entries, err := os.ReadDir(other)
			if err != nil || len(entries) != 0 {
				t.Fatalf("generation wrote to the unrelated cwd: %v, %v", entries, err)
			}
		})
	}
}

func removeGenerationProjectAccess(t *testing.T, project, other, scenario string) error {
	t.Helper()
	mode := os.FileMode(0300)
	if scenario == "search removed after cwd change" {
		mode = 0
	}
	if err := os.Chmod(project, mode); err != nil {
		return err
	}
	if scenario == "search removed after cwd change" {
		_, err := os.Lstat(filepath.Join(project, "luxo.schema.json"))
		if err == nil {
			t.Skip("host can search a directory with no search permissions")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("unexpected search probe error: %v", err)
		}
		return os.Chdir(other)
	}
	// A real search-only cwd remains stat-able while opening it for read fails.
	_, statErr := os.Stat(".")
	opened, openErr := os.Open(".")
	if opened != nil {
		if err := opened.Close(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("mode=%#o uid=%d statError=%v openError=%v", mode, os.Geteuid(), statErr, openErr)
	if statErr != nil {
		t.Fatalf("search-only directory could not be inspected: %v", statErr)
	}
	if openErr == nil {
		t.Skip("host can read a directory with no read permissions")
	}
	if !errors.Is(openErr, os.ErrPermission) {
		t.Fatalf("host did not enforce the real access boundary: stat=%v open=%v", statErr, openErr)
	}
	return nil
}
