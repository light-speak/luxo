package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func denyMigrationAttributes(t *testing.T, name string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny readattr", name).CombinedOutput()
	if err != nil {
		t.Fatalf("deny attributes on %s: %v\n%s", name, err, out)
	}
	clearGenerationFixtureACL(t, name)
}

func TestMigrationStateRefusesDeniedAttributes(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged macOS user")
	}
	enterCacheGenerationScratch(t)
	const name = "migrations/.state.json"
	writeCoverageFile(t, name, `{"models":{}}`)
	denyMigrationAttributes(t, name)
	err := withMigrationDirectory(t.Context(), func(dir *os.Root) error {
		_, _, err := loadMigrationState(dir)
		return err
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable metadata treated as absent: %v", err)
	}
	assertPublicationMissing(t, migrationGenerationLockPath)
}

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
		denyMigrationAttributes(t, migrationGenerationLockPath)
		err := withMigrationGenerationLock(t.Context(), func() error {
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

func TestMigrationDirectoryChecksKeepStatPermissionErrors(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged macOS user")
	}
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "migrations/.state.json", "{\"models\":{}}\n")
	dir, err := os.OpenRoot("migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	state, _, err := loadMigrationState(dir)
	if err != nil {
		t.Fatal(err)
	}
	denyMigrationAttributes(t, "migrations")
	if err := state.checkDirectory(); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("pathname check accepted denied attributes: %v", err)
	}
	if _, err := readMigrationDirectory(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("directory listing accepted denied attributes: %v", err)
	}
}
