//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	pgdialect "github.com/light-speak/luxo/pkg/lux/dialect/pg"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

// The size limit applies only to the already compiled child test process.
func TestMigrationStateWriteFailurePreservesProject(t *testing.T) {
	if os.Getenv("LUXO_TEST_MIGRATION_STATE_CHILD") == "1" {
		runMigrationStateFailureChild(t)
		return
	}
	for _, kind := range []string{"diff", "squash"} {
		for _, phase := range []string{"state", "sql"} {
			for _, layout := range []string{"regular", "linked"} {
				t.Run(kind+"/"+phase+"/"+layout, func(t *testing.T) {
					fields := 24
					if phase == "sql" {
						fields = 0
					}
					prepareMigrationStateFailureProject(t, fields, layout == "linked")
					before := addProjectSnapshot(t)
					cap := migrationStateFailureLimit(t, kind, phase)
					command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMigrationStateWriteFailurePreservesProject$", "-test.v")
					if directory := flag.Lookup("test.gocoverdir"); directory != nil && directory.Value.String() != "" {
						command.Args = append(command.Args, "-test.gocoverdir="+directory.Value.String())
					}
					command.Env = append(os.Environ(), "LUXO_TEST_MIGRATION_STATE_CHILD=1", "LUXO_TEST_MIGRATION_STATE_KIND="+kind, "LUXO_TEST_MIGRATION_STATE_LIMIT="+strconv.FormatInt(cap, 10))
					output, err := command.CombinedOutput()
					if err != nil || !bytes.Contains(output, []byte("observed file-size error")) {
						t.Fatalf("child did not exercise a state write error: %v\n%s", err, output)
					}
					assertAddProjectSnapshot(t, before)
				})
			}
		}
	}
}

func prepareMigrationStateFailureProject(t *testing.T, fields int, linked bool) {
	t.Helper()
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	for _, dir := range []string{"origin", "migrations"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	var source strings.Builder
	source.WriteString("model Probe @noTime { id: Int @id\n")
	for i := range fields {
		fmt.Fprintf(&source, "value%02d: String\n", i)
	}
	source.WriteString("}\n")
	if err := os.WriteFile("origin/main.luxo", []byte(source.String()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("migrations/.state.json", []byte("{\"models\":{}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if linked {
		if err := os.Mkdir("cache", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename("migrations/.state.json", "cache/state.json"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../cache/state.json", "migrations/.state.json"); err != nil {
			t.Fatal(err)
		}
	}
}

func migrationStateFailureLimit(t *testing.T, kind, phase string) int64 {
	t.Helper()
	before, err := os.ReadFile("migrations/.state.json")
	if err != nil {
		t.Fatal(err)
	}
	_, err = captureCLIResponse(t, func() error { return invokeMigrationStateCommand(kind) })
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(paths) != 1 {
		t.Fatalf("healthy control SQL paths: %v %v", paths, err)
	}
	sql, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	state, err := os.Stat("migrations/.state.json")
	if err != nil {
		t.Fatal(err)
	}
	first, last := sql.Size(), state.Size()
	if phase == "sql" {
		first, last = state.Size(), sql.Size()
	}
	if last <= first+1 {
		t.Fatalf("no size threshold for %s: sql=%v state=%v", phase, sql, state)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("migrations/.state.json", before, 0600); err != nil {
		t.Fatal(err)
	}
	return first + 1
}

func runMigrationStateFailureChild(t *testing.T) {
	t.Helper()
	cap, err := strconv.ParseUint(os.Getenv("LUXO_TEST_MIGRATION_STATE_LIMIT"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	original := limit
	defer func() {
		// Coverage reports are written after this helper; the CLI ran under the limit.
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
			t.Error(err)
		}
	}()
	limit.Cur = cap
	signal.Ignore(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	err = invokeMigrationStateCommand(os.Getenv("LUXO_TEST_MIGRATION_STATE_KIND"))
	if !errors.Is(err, syscall.EFBIG) {
		t.Fatalf("expected physical file-size error, got %v", err)
	}
	t.Log("observed file-size error:", err)
}

func invokeMigrationStateCommand(kind string) error {
	command := &cobra.Command{}
	command.SetContext(context.Background())
	if kind == "diff" {
		return runMigrateDiff(command, []string{"repeat"})
	}
	return runMigrateSquash(command, nil)
}

func TestMigrationGenerationLockRejectsDanglingDirectory(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Symlink("absent", "migrations"); err != nil {
		t.Fatal(err)
	}
	// Bound retries without waiting on a wall-clock deadline.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bounded := &cliTestCheckpoint{Context: ctx, at: 8, reached: cancel}
	err := withMigrationDirectory(bounded, func(*os.Root) error {
		t.Fatal("unexpected generation through a dangling directory")
		return nil
	})
	if !errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
		t.Fatalf("expected a missing directory before cancellation, got %v", err)
	}
	if link, err := os.Readlink("migrations"); err != nil || link != "absent" {
		t.Fatalf("directory link changed: %q (%v)", link, err)
	}
	assertPublicationMissing(t, "absent")
}

func TestMigrationDirectoryReplacementAbortsPublication(t *testing.T) {
	for _, action := range []string{"diff", "squash"} {
		t.Run(action, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			t.Setenv("DATABASE_DRIVER", "pg")
			const empty = "{\"models\":{}}\n"
			writeCoverageFile(t, "origin/main.luxo", "model Probe @noTime { id: Int @id }")
			writeCoverageFile(t, "migrations/.state.json", empty)
			// The last cancellation checkpoint runs under the acquired lock.
			ctx := &cliTestCheckpoint{Context: t.Context(), at: 3, reached: func() {
				if _, err := os.Stat(migrationGenerationLockPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename("migrations", "original"); err != nil {
					t.Fatal(err)
				}
				writeCoverageFile(t, "migrations/.state.json", empty)
				writeCoverageFile(t, migrationGenerationLockPath, "")
			}}
			command := &cobra.Command{}
			command.SetContext(ctx)
			_, err := captureCLIResponse(t, func() error {
				if action == "diff" {
					return runMigrateDiff(command, []string{"sample"})
				}
				return runMigrateSquash(command, nil)
			})
			if err == nil || !strings.Contains(err.Error(), "generation lock changed") {
				t.Errorf("did not reject switched migration directory: %v", err)
			}
			for dir, count := range map[string]int{"original": 1, "migrations": 2} {
				assertPublicationContent(t, filepath.Join(dir, ".state.json"), empty)
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != count {
					t.Errorf("%s was changed: %v (%v)", dir, entries, err)
				}
			}
			assertPublicationContent(t, migrationGenerationLockPath, "")
		})
	}
}

func TestMigrationDirectoryCleanupKeepsReplacement(t *testing.T) {
	enterCacheGenerationScratch(t)
	err := withMigrationDirectory(t.Context(), func(_ *os.Root) error {
		if err := os.Rename("migrations", "original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir("migrations", 0700); err != nil {
			t.Fatal(err)
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost generation failure: %v", err)
	}
	if fi, err := os.Lstat("migrations"); err != nil || !fi.IsDir() {
		t.Fatalf("rollback removed another directory: %v", err)
	}
	assertPublicationMissing(t, "original/.luxo-migrate.lock")
}

func TestMigrationDirectoryGoneDoesNotResetSequence(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "migrations/001_existing.sql", "-- keep")
	err := withMigrationDirectory(t.Context(), func(dir *os.Root) error {
		state, _, err := loadMigrationState(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename("migrations", "original"); err != nil {
			t.Fatal(err)
		}
		if err := state.checkDirectory(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing directory accepted: %v", err)
		}
		_, err = writeMigrationFileAt(dir, nil, nil, "next", pgdialect.Dialect{})
		return err
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lost missing directory error: %v", err)
	}
	entries, err := os.ReadDir("original")
	if err != nil || len(entries) != 1 {
		t.Errorf("wrote SQL into detached directory: %v %v", entries, err)
	}
}

func TestMigrationStateRefusesUnavailableMetadata(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "migrations/.state.json", `{"models":{}}`)
	dir, err := os.OpenRoot("migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	for _, path := range []string{"migrations/.state.json", "migrations"} {
		if err := os.Chmod(path, 0200); err != nil {
			t.Fatal(err)
		}
		_, _, err := loadMigrationState(dir)
		if restoreErr := os.Chmod(path, 0700); restoreErr != nil {
			t.Fatal(restoreErr)
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("unreadable %s accepted: %v", path, err)
		}
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadMigrationState(dir); !errors.Is(err, os.ErrClosed) {
		t.Errorf("closed migration root accepted: %v", err)
	}
	if _, err := readMigrationDirectory(dir); !errors.Is(err, os.ErrClosed) {
		t.Errorf("directory listing lost the closed handle: %v", err)
	}
}

func TestMigrationDirectoryListingKeepsIdentity(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "migrations/001_keep.sql", "-- keep")
	err := withMigrationDirectory(t.Context(), func(dir *os.Root) error {
		substituteMigrationDirectory(t)
		_, err := readMigrationDirectory(dir)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "directory changed") {
		t.Fatalf("detached directory used for sequence: %v", err)
	}
	assertPublicationContent(t, "original/001_keep.sql", "-- keep")
	assertPublicationMissing(t, "original/.luxo-migrate.lock")
}

func TestMigrationStateRejectsUnlinkedDestination(t *testing.T) {
	target, _ := prepareMigrationStateSymlink(t, "external")
	err := withMigrationDirectory(t.Context(), func(dir *os.Root) error {
		state, current, err := loadMigrationState(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = state.publish(current, func() (string, error) {
			if err := dir.Remove(".state.json"); err != nil {
				t.Fatal(err)
			}
			writeCoverageFile(t, "migrations/next.sql", "-- next")
			return "migrations/next.sql", nil
		})
		return err
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed link did not abort publication: %v", err)
	}
	assertPublicationContent(t, target, "{\"models\":{}}\n")
	assertPublicationMissing(t, "migrations/next.sql", "migrations/.state.json", migrationGenerationLockPath)
}

func TestMigrationLockDoesNotReleaseAReplacementFile(t *testing.T) {
	enterCacheGenerationScratch(t)
	err := withGenerationFile(t.Context(), migrationGenerationLockPath, func(root *os.Root, lock generationLock) error {
		if err := os.Rename("migrations", "original"); err != nil {
			t.Fatal(err)
		}
		writeCoverageFile(t, "migrations", "external")
		return runLockedMigration(t.Context(), root, lock, func(*os.Root) error {
			t.Error("replacement file admitted generation")
			return nil
		})
	})
	if err == nil {
		t.Fatal("lost directory open error")
	}
	assertPublicationContent(t, "migrations", "external")
	assertPublicationContent(t, "original/.luxo-migrate.lock", "")
}

func TestMigrationLockReleasesAfterDirectoryOpenFailure(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("migrations", 0333); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod("migrations", 0700)
	err := withMigrationDirectory(t.Context(), func(*os.Root) error {
		t.Error("unreadable directory admitted generation")
		return nil
	})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("lost unreadable directory error: %v", err)
	}
	assertPublicationMissing(t, migrationGenerationLockPath)
}

func TestMigrationStateDoesNotFollowAReplacedDirectory(t *testing.T) {
	for _, phase := range []string{"read", "write", "commit"} {
		t.Run(phase, func(t *testing.T) {
			original, _ := prepareMigrationStateSymlink(t, "external")
			const initial = "{\"models\":{}}\n"
			const other = "{\"models\":{}}"
			writeCoverageFile(t, "other.json", other)
			replace := func(at string) {
				if phase != at {
					return
				}
				substituteMigrationDirectory(t)
			}
			err := withMigrationDirectory(t.Context(), func(dir *os.Root) error {
				replace("read")
				state, current, err := loadMigrationState(dir)
				if err != nil {
					return err
				}
				if phase == "read" {
					t.Error("loaded state through a detached directory")
				}
				replace("write")
				_, err = state.publish(current, func() (string, error) {
					if phase == "write" {
						t.Error("started writing SQL through a detached directory")
					}
					replace("commit")
					if err := dir.WriteFile("probe.sql", []byte("-- probe"), 0600); err != nil {
						return "", err
					}
					return "migrations/probe.sql", nil
				})
				return err
			})
			if err == nil {
				t.Fatal("published migration with a detached directory")
			}
			assertPublicationContent(t, original, initial)
			assertPublicationContent(t, "other.json", other)
			assertPublicationMissing(t, "migrations/probe.sql", "original/probe.sql", "original/.luxo-migrate.lock")
		})
	}
}

func substituteMigrationDirectory(t *testing.T) {
	t.Helper()
	if err := os.Rename("migrations", "original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../other.json", "migrations/.state.json"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationSquashCollisionPrecedesReadonlyMigrationDirectory(t *testing.T) {
	prepareConcurrentMigrationProject(t)
	if _, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) }); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	dir := filepath.Join(mustWorkingDirectory(t), "migrations")
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
	if !errors.Is(err, os.ErrExist) || output != "" {
		t.Fatalf("collision diagnostic was hidden by lock creation: %v %q", err, output)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationGenerationLockDirectoryRetryFailure(t *testing.T) {
	enterCacheGenerationScratch(t)
	dir := mustWorkingDirectory(t)
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	created := false
	if _, err := lockMigrationGeneration(t.Context(), root, &created); !errors.Is(err, os.ErrPermission) || created {
		t.Fatalf("directory retry hid permission error or took ownership: %v %v", err, created)
	}
}

func TestMigrationGenerationLockRejectsDirectoryPermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0000, 0500} {
		t.Run(fmt.Sprintf("root_%04o", mode), func(t *testing.T) {
			enterCacheGenerationScratch(t)
			dir := mustWorkingDirectory(t)
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(dir, 0700)
			err := withMigrationGenerationLock(t.Context(), func() error {
				t.Error("unwritable project admitted generation")
				return nil
			})
			if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("lost filesystem permission error: %v", err)
			}
		})
	}
}

func TestMigrationStateRejectsChangedTargetBeforeSQL(t *testing.T) {
	for _, kind := range []string{"direct", "linked"} {
		for _, replacement := range []string{"fifo", "fifo_with_reader", "file"} {
			t.Run(kind+"/"+replacement, func(t *testing.T) {
				target := "migrations/.state.json"
				if kind == "linked" {
					target, _ = prepareMigrationStateSymlink(t, "external")
				} else {
					enterCacheGenerationScratch(t)
					writeCoverageFile(t, target, `{"models":{}}`)
				}
				err := withMigrationDirectory(t.Context(), func(dir *os.Root) error {
					state, current, err := loadMigrationState(dir)
					if err != nil {
						t.Fatal(err)
					}
					swapMigrationState(t, target, replacement)
					done := make(chan error, 1)
					called := false
					go func() {
						_, err := state.publish(current, func() (string, error) {
							called = true
							return "", errors.New("unexpected SQL writer")
						})
						done <- err
					}()
					select {
					case err = <-done:
						if called || err == nil {
							t.Fatalf("replacement reached SQL output: called=%v err=%v", called, err)
						}
					case <-time.After(3 * time.Second):
						// Release a blocked writer before reporting a regression.
						if replacement == "fifo" {
							openMigrationPipeReader(t, target)
							<-done
						}
						t.Fatal("migration preparation blocked on the replacement")
					}
					return err
				})
				if err == nil {
					t.Fatal("accepted a replacement state file")
				}
				assertPublicationMissing(t, migrationGenerationLockPath)
				assertMigrationStateReplacement(t, target, replacement)
			})
		}
	}
}

func swapMigrationState(t *testing.T, target, replacement string) {
	t.Helper()
	if err := os.Rename(target, target+".old"); err != nil {
		t.Fatal(err)
	}
	if replacement == "file" {
		writeCoverageFile(t, target, "replacement")
		return
	}
	if err := unix.Mkfifo(target, 0600); err != nil {
		t.Fatal(err)
	}
	if replacement == "fifo_with_reader" {
		openMigrationPipeReader(t, target)
	}
}

func openMigrationPipeReader(t *testing.T, target string) {
	t.Helper()
	reader, err := os.OpenFile(target, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
}

func assertMigrationStateReplacement(t *testing.T, target, replacement string) {
	t.Helper()
	if replacement == "file" {
		assertPublicationContent(t, target, "replacement")
	} else if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("replacement pipe lost: %v %v", info, err)
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(target), ".state-*.tmp"))
	if err != nil || len(files) != 0 {
		t.Fatalf("staging files left behind: %v %v", files, err)
	}
}
