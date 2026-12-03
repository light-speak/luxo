package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMigrationGenerationLockPreservesLockWhenAttributesAreDenied(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged macOS user")
	}
	enterCacheGenerationScratch(t)
	keep := filepath.Join("migrations", "keep.sql")
	writeCoverageFile(t, keep, "-- existing migration")
	writeCoverageFile(t, migrationGenerationLockPath, "")
	original, err := os.Lstat(migrationGenerationLockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !t.Run("metadata denied on existing lock", func(t *testing.T) {
		out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny readattr", migrationGenerationLockPath).CombinedOutput()
		if err != nil {
			t.Fatalf("deny lock attributes: %v\n%s", err, out)
		}
		clearGenerationFixtureACL(t, migrationGenerationLockPath)
		err = withMigrationGenerationLock(t.Context(), func() error {
			t.Error("an unverifiable lock admitted the migration")
			return nil
		})
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Op != "statat" || pathErr.Path != migrationGenerationLockPath {
			t.Fatalf("acquisition with unreadable metadata = %v, want stat permission error", err)
		}
	}) {
		return
	}
	current, err := os.Lstat(migrationGenerationLockPath)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("denied acquire replaced or removed the lock: %v", err)
	}
	if err := withMigrationGenerationLock(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, migrationGenerationLockPath)
	assertPublicationContent(t, keep, "-- existing migration")
}
