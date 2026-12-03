//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerationPlanKeepsPreparationErrorAfterDirectoryRename(t *testing.T) {
	base := t.TempDir()
	project, moved := filepath.Join(base, "project"), filepath.Join(base, "moved")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	injected := errors.New("preparation stopped")
	err := executeGenerationPlan(t.Context(), func(*generationPlan) error {
		if err := os.Rename(project, moved); err != nil {
			t.Fatal(err)
		}
		return injected
	})
	if !errors.Is(err, injected) || strings.Contains(err.Error(), "generation project changed") {
		t.Fatalf("preparation error changed: %v", err)
	}
	entries, readErr := os.ReadDir(moved)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("failed preparation retained objects: %v, %v", entries, readErr)
	}
}
