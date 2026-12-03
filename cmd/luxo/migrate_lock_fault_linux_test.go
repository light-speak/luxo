//go:build amd64 || arm64

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMigrationGenerationLockRetriesDisappearingNameBeforeOpen(t *testing.T) {
	const child = "LUXO_TEST_MIGRATION_LOCK_DISAPPEARANCE"
	if os.Getenv(child) != "" {
		requireCLIFaultChild(t)
		// The filter belongs to this test thread until the child exits.
		runtime.LockOSThread()
		checkMigrationLockDisappearanceRetry(t)
		return
	}
	t.Chdir(t.TempDir())
	writeCoverageFile(t, filepath.Join("migrations", "keep.sql"), "-- existing migration")
	writeCoverageFile(t, migrationGenerationLockPath, "")
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	runGenerationApplyIdentityChild(t, "^TestMigrationGenerationLockRetriesDisappearingNameBeforeOpen$", child+"=1", directory)
	assertPublicationMissing(t, migrationGenerationLockPath)
	assertPublicationContent(t, filepath.Join("migrations", "keep.sql"), "-- existing migration")
}

func checkMigrationLockDisappearanceRetry(t *testing.T) {
	t.Helper()
	previous, err := os.OpenFile(migrationGenerationLockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	prior, err := previous.Stat()
	if err != nil {
		t.Fatal(err)
	}
	target, reserved := -1, -1
	defer func() {
		if reserved != -1 {
			_ = unix.Close(reserved)
		}
	}()
	retry := &cliTestCheckpoint{Context: t.Context(), at: 3, reached: func() {
		reserved = removeMigrationLockForRetry(t, target, previous, prior)
	}}
	initial := &cliTestCheckpoint{Context: retry, at: 2, reached: func() {
		target = installMigrationLockLookupDisappearance(t)
	}}
	entered := false
	err = withMigrationGenerationLock(initial, func() error {
		assertReplacementMigrationLock(t, prior)
		entered = true
		return nil
	})
	if err != nil || !entered || reserved == -1 || retry.checks != 4 {
		t.Fatalf("migration lock retry = %v, entered=%t, checks=%d", err, entered, retry.checks)
	}
	assertPublicationMissing(t, migrationGenerationLockPath)
}

func installMigrationLockLookupDisappearance(t *testing.T) int {
	t.Helper()
	parent, name := filepath.Split(migrationGenerationLockPath)
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	var info unix.Stat_t
	if err := unix.Fstatat(fd, name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		t.Fatalf("lock did not exist before the attempted open: %v", err)
	}
	// Root opens this parent in the same temporary descriptor for both the
	// exclusive open and the following Lstat. Fail only the latter syscall.
	installGenerationTestIOFault(t, unix.SYS_NEWFSTATAT, unix.ENOENT, fd)
	if err := unix.Fstatat(fd, name, &info, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("first lookup fault = %v, want ENOENT on the selected descriptor", err)
	}
	return fd
}

func removeMigrationLockForRetry(t *testing.T, target int, previous *os.File, prior os.FileInfo) int {
	t.Helper()
	// Keep the fault on an inert descriptor while the real path is retried.
	reserved, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil || reserved != target {
		t.Fatalf("reserve first directory descriptor = %d, %v, want %d", reserved, err, target)
	}
	current, err := os.Lstat(migrationGenerationLockPath)
	if err != nil || !os.SameFile(prior, current) {
		t.Fatalf("unexpected change to the lock before retry: %v", err)
	}
	if locked, err := tryMigrationGenerationLock(previous); err != nil || !locked {
		t.Fatalf("first attempt must have retried without acquiring the old lock: %t, %v", locked, err)
	}
	if err := os.Remove(migrationGenerationLockPath); err != nil {
		t.Fatal(err)
	}
	assertPublicationMissing(t, migrationGenerationLockPath)
	return reserved
}

func assertReplacementMigrationLock(t *testing.T, prior os.FileInfo) {
	t.Helper()
	probe, err := os.OpenFile(migrationGenerationLockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	info, err := probe.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 || os.SameFile(prior, info) {
		t.Fatalf("retry did not open a new empty lock inode: %v", err)
	}
	if locked, err := tryMigrationGenerationLock(probe); err != nil || locked {
		t.Fatalf("retry did not hold the new inode exclusively: %t, %v", locked, err)
	}
}
