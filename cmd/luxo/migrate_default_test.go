package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lux"
	pgdialect "github.com/light-speak/luxo/pkg/lux/dialect/pg"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/pg/migrate"
	"github.com/spf13/cobra"
)

// Exercise individual SQL writers without timing lock acquisition in their benchmarks.
func standaloneMigrationOutput(write func(*os.Root) (string, error)) (string, error) {
	root, err := os.OpenRoot(".")
	if err != nil {
		return "", err
	}
	defer root.Close()
	dir, err := root.OpenRoot("migrations")
	if errors.Is(err, os.ErrNotExist) {
		return testMigrationOutputWithLock(write)
	}
	if err != nil {
		return "", err
	}
	defer dir.Close()
	return write(dir)
}

func testMigrationOutputWithLock(write func(*os.Root) (string, error)) (string, error) {
	var path string
	err := withMigrationDirectory(context.Background(), func(dir *os.Root) error {
		var err error
		path, err = write(dir)
		return err
	})
	return path, err
}

func writeMigrationFile(ops []codegen.DiffOp, desired *codegen.SchemaState, name string, dialect lux.Dialect) (string, error) {
	// The standalone writer measures the original unlocked sequence lookup
	// before opening an output root. Transaction benchmarks include the
	// directory pin and identity checks performed by the actual CLI.
	output, err := numberedMigration(name, nextMigrationSeq)
	if err != nil {
		return "", err
	}
	return writeMigrationOutput(ops, desired, dialect, output)
}

func writeMigrationOutput(ops []codegen.DiffOp, desired *codegen.SchemaState, dialect lux.Dialect, output migrationOutput) (string, error) {
	return standaloneMigrationOutput(func(dir *os.Root) (string, error) {
		return writeMigrationOutputAt(dir, ops, desired, dialect, output)
	})
}

func writeInitialMigration(desired *codegen.SchemaState, dialect lux.Dialect, output migrationOutput) (string, error) {
	return testMigrationOutputWithLock(func(dir *os.Root) (string, error) {
		return writeInitialMigrationAt(dir, desired, dialect, output)
	})
}

func writeMigrationWithState(desired *codegen.SchemaState, writeSQL func() (string, error)) (string, error) {
	return testMigrationOutputWithLock(func(dir *os.Root) (string, error) {
		state, _, err := loadMigrationState(dir)
		if err != nil {
			return "", err
		}
		return state.publish(desired, writeSQL)
	})
}

func nextMigrationSeq() (int, error) {
	entries, err := os.ReadDir("migrations")
	if errors.Is(err, os.ErrNotExist) {
		return migrationSequence(nil, nil)
	}
	return migrationSequence(entries, err)
}

func TestMigrationNameCannotEscapeOutputDirectory(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.WriteFile("victim.sql", []byte("keep existing SQL\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := writeMigrationFile(nil, nil, "../../../victim", pgdialect.Dialect{})
	if err == nil || path != "" {
		t.Errorf("migration name escaped output directory: path=%q error=%v", path, err)
	}
	if path, err := writeMigrationFileAt(nil, nil, nil, "../victim", pgdialect.Dialect{}); err == nil || path != "" {
		t.Errorf("invalid name reached directory lookup: path=%q error=%v", path, err)
	}
	if data, err := os.ReadFile("victim.sql"); err != nil || string(data) != "keep existing SQL\n" {
		t.Errorf("migration name overwrote another SQL file: content=%q error=%v", data, err)
	}
}

func TestMigrationOutputPreservesExistingSQL(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("migrations", "collision.sql")
	if err := os.WriteFile(path, []byte("keep existing migration\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before := addProjectSnapshot(t)
	_, err := writeMigrationOutput(nil, nil, pgdialect.Dialect{}, migrationOutput{fileName: "collision.sql", header: "-- replacement\n"})
	if !errors.Is(err, os.ErrExist) {
		t.Errorf("existing SQL was not rejected: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationSequenceSkipsExistingOrdinals(t *testing.T) {
	date := time.Now().Format("20060102")
	for _, sample := range []struct {
		name  string
		files []string
		want  string
	}{
		{"legacy_gap", []string{"001_first.sql", "009_latest.sql"}, "_010_next.sql"},
		{"dated_gap", []string{date + "_002_existing.sql"}, "_003_next.sql"},
		{"mixed", []string{"010_legacy.sql", date + "_008_existing.sql"}, "_011_next.sql"},
		{"unnumbered", []string{"manual.sql"}, "_002_next.sql"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			if err := os.Mkdir("migrations", 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range sample.files {
				if err := os.WriteFile(filepath.Join("migrations", name), []byte("keep existing SQL\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			path, err := writeMigrationFile(nil, nil, "next", pgdialect.Dialect{})
			if err != nil || !strings.HasSuffix(path, sample.want) {
				t.Fatalf("migration ordinal reused: path=%q want suffix=%q error=%v", path, sample.want, err)
			}
		})
	}
}

func TestMigrationDiffPreservesSQLAcrossSequenceGap(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	for _, path := range []string{"origin", "migrations"} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	existing := filepath.Join("migrations", time.Now().Format("20060102")+"_002_repeat.sql")
	for name, content := range map[string]string{
		"origin/main.luxo":       "model Probe @noTime { id: Int @id }",
		"migrations/.state.json": "{\"models\":{}}\n",
		existing:                 "keep existing migration\n",
	} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	output, err := captureCLIResponse(t, func() error { return runMigrateDiff(nil, []string{"repeat"}) })
	if err != nil || !strings.Contains(output, "Migration generated") {
		t.Fatal("valid new migration failed", output, err)
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep existing migration\n" {
		t.Errorf("sequence gap overwrote existing SQL: %q %v", data, err)
	}
	paths, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(paths) != 2 {
		t.Errorf("new migration replaced existing SQL instead of creating a second file: %v %v", paths, err)
	}
}

func TestMigrationSequenceRejectsUnreadableDirectory(t *testing.T) {
	for _, sample := range []struct {
		name string
		mode os.FileMode
	}{
		{"unreadable", 0000},
		{"unsearchable", 0444},
	} {
		t.Run(sample.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			if err := os.Mkdir("migrations", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile("migrations/009_existing.sql", []byte("keep\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod("migrations", sample.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod("migrations", 0700) })
			path, err := writeMigrationFile(nil, nil, "next", pgdialect.Dialect{})
			if err == nil || path != "" || !errors.Is(err, os.ErrPermission) {
				t.Errorf("inaccessible migration directory accepted: path=%q error=%v", path, err)
			}
		})
	}
}

func TestMigrationSequenceFilesystemBoundaries(t *testing.T) {
	for _, sample := range []struct {
		name  string
		files []string
		want  int
	}{
		{"empty", nil, 1},
		{"non_sql", []string{"999_ignore.txt", ".state.json"}, 1},
		{"date_without_ordinal", []string{"20261113_label.sql"}, 20261114},
		{"date_bad_ordinal", []string{"20261113_bad_label.sql"}, 20261114},
		{"empty_ordinal", []string{"20261113__label.sql", "_label.sql"}, 20261114},
		{"no_numeric_prefix", []string{"manual.sql", "text_001.sql"}, 3},
		{"zero", []string{"000_zero.sql"}, 2},
	} {
		t.Run(sample.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			if err := os.MkdirAll("migrations/999_directory.sql", 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range sample.files {
				if err := os.WriteFile(filepath.Join("migrations", name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			seq, err := nextMigrationSeq()
			if err != nil || seq != sample.want {
				t.Fatalf("sequence=%d want=%d error=%v", seq, sample.want, err)
			}
		})
	}
	for _, name := range []string{strconv.Itoa(int(^uint(0)>>1)) + "_max.sql", "999999999999999999999999999999_overflow.sql"} {
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			if err := os.Mkdir("migrations", 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join("migrations", name), []byte("keep\n"), 0600); err != nil {
				t.Fatal(err)
			}
			before := addProjectSnapshot(t)
			path, err := writeMigrationFile(nil, nil, "next", pgdialect.Dialect{})
			if err == nil || path != "" {
				t.Errorf("exhausted sequence accepted: path=%q error=%v", path, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestMigrationOutputRejectsEscapesAndExistingTargets(t *testing.T) {
	for _, sample := range []string{"outside_directory", "outside_file", "dangling", "directory", "parent_path"} {
		t.Run(sample, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			for _, dir := range []string{"outside", "project/migrations"} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile("outside/sentinel.sql", []byte("keep\n"), 0600); err != nil {
				t.Fatal(err)
			}
			name := "next.sql"
			switch sample {
			case "outside_directory":
				if err := os.Remove("project/migrations"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../outside", "project/migrations"); err != nil {
					t.Fatal(err)
				}
			case "outside_file":
				if err := os.Symlink("../../outside/sentinel.sql", "project/migrations/next.sql"); err != nil {
					t.Fatal(err)
				}
			case "dangling":
				if err := os.Symlink("missing.sql", "project/migrations/next.sql"); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir("project/migrations/next.sql", 0700); err != nil {
					t.Fatal(err)
				}
			case "parent_path":
				name = "../../outside/sentinel.sql"
			}
			before := addProjectSnapshot(t)
			if err := os.Chdir("project"); err != nil {
				t.Fatal(err)
			}
			path, err := writeMigrationOutput(nil, nil, pgdialect.Dialect{}, migrationOutput{fileName: name})
			if err == nil || path != "" {
				t.Errorf("unsafe target accepted: path=%q error=%v", path, err)
			}
			if err := os.Chdir(".."); err != nil {
				t.Fatal(err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestMigrationDiffWriteFailurePreservesState(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	if err := os.Mkdir("origin", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"origin/main.luxo":       "model Probe @noTime { id: Int @id }",
		"migrations/.state.json": "{\"models\":{}}\n",
	} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := addProjectSnapshot(t)
	if err := os.Chmod("migrations", 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod("migrations", 0700) })
	output, err := captureCLIResponse(t, func() error { return runMigrateDiff(nil, []string{"next"}) })
	if err == nil || strings.Contains(output, "Migration generated") {
		t.Errorf("write failure reported success: output=%q error=%v", output, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationSquashPreservesExistingOutput(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	for _, dir := range []string{"origin", "migrations"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("origin/main.luxo", []byte("model Probe @noTime { id: Int @id }"), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
	if err != nil || !strings.Contains(output, "Migrations squashed") {
		t.Fatalf("initial squash failed: %q %v", output, err)
	}
	before := addProjectSnapshot(t)
	output, err = captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
	if !errors.Is(err, os.ErrExist) || output != "" {
		t.Errorf("existing squash replaced: output=%q error=%v", output, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationOutputRootAndFilenameErrors(t *testing.T) {
	for _, name := range []string{"", "../outside.sql", "nested/output.sql", "/absolute.sql"} {
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			before := addProjectSnapshot(t)
			path, err := writeMigrationOutput(nil, nil, pgdialect.Dialect{}, migrationOutput{fileName: name})
			if err == nil || path != "" {
				t.Errorf("invalid output name accepted: %q %v", path, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
	t.Run("root_permission", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		if err := os.Chmod(".", 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(".", 0700) })
		path, err := writeMigrationOutput(nil, nil, pgdialect.Dialect{}, migrationOutput{fileName: "new.sql"})
		if !errors.Is(err, os.ErrPermission) || path != "" {
			t.Errorf("unreadable root accepted: %q %v", path, err)
		}
	})
	t.Run("directory_is_file", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		if err := os.WriteFile("migrations", []byte("keep\n"), 0600); err != nil {
			t.Fatal(err)
		}
		before := addProjectSnapshot(t)
		path, err := writeMigrationFile(nil, nil, "new", pgdialect.Dialect{})
		if err == nil || path != "" {
			t.Errorf("file used as output directory: %q %v", path, err)
		}
		assertAddProjectSnapshot(t, before)
	})
}

func TestMigrationCommandsPreserveOccupiedDirectoryName(t *testing.T) {
	for _, action := range []string{"diff", "squash"} {
		t.Run(action, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			t.Setenv("DATABASE_DRIVER", "pg")
			writeCoverageFile(t, "origin/main.luxo", "model Probe @noTime { id: Int @id }")
			writeCoverageFile(t, "migrations", "keep")
			before := addProjectSnapshot(t)
			output, err := captureCLIResponse(t, func() error {
				if action == "diff" {
					return runMigrateDiff(nil, []string{"test"})
				}
				return runMigrateSquash(nil, nil)
			})
			if err == nil || output != "" || !strings.Contains(err.Error(), "migrations") {
				t.Errorf("missing directory diagnostic: %q %v", output, err)
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func TestMigrationCLISetupFailuresPreserveProject(t *testing.T) {
	for _, command := range []struct {
		name   string
		run    func(*cobra.Command, []string) error
		schema bool
	}{
		{"up", runMigrateUp, false}, {"down", runMigrateDown, false},
		{"status", runMigrateStatus, false}, {"verify", runMigrateVerify, false},
		{"diff", runMigrateDiff, true}, {"squash", runMigrateSquash, true},
	} {
		modes := []string{"env_directory", "invalid_port"}
		if command.schema {
			modes = []string{"env_directory", "mysql", "unknown", "invalid_origin"}
		} else if command.name == "verify" {
			modes = append(modes, "mysql", "unknown")
		}
		for _, mode := range modes {
			t.Run(command.name+"/"+mode, func(t *testing.T) {
				cmd := prepareMigrationCLISetupFailure(t, mode)
				before := addProjectSnapshot(t)
				output, err := captureCLIResponse(t, func() error { return command.run(cmd, nil) })
				if err == nil || output != "" {
					t.Fatalf("failed setup reported success: output=%q error=%v", output, err)
				}
				switch mode {
				case "env_directory":
					if !strings.Contains(err.Error(), ".env") {
						t.Errorf("environment error lost path: %v", err)
					}
				case "invalid_port":
					if !strings.Contains(err.Error(), "port") || !strings.Contains(err.Error(), "connect:") {
						t.Errorf("configuration error lost: %v", err)
					}
				case "mysql", "unknown":
					if !strings.Contains(err.Error(), "DATABASE_DRIVER") {
						t.Errorf("driver error lost: %v", err)
					}
				}
				assertAddProjectSnapshot(t, before)
			})
		}
	}
}

func prepareMigrationCLISetupFailure(t *testing.T, mode string) *cobra.Command {
	t.Helper()
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	for _, dir := range []string{"origin", "migrations"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		"origin/main.luxo":            "model Probe @noTime { id: Int @id }",
		"migrations/.state.json":      "{\"models\":{}}\n",
		"migrations/001_existing.sql": "keep existing SQL\n",
	} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	command := newMigrationCLICommand(t)
	switch mode {
	case "env_directory":
		if err := os.Mkdir(".env", 0700); err != nil {
			t.Fatal(err)
		}
	case "invalid_port":
		t.Setenv("DATABASE_PORT", "invalid-port")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		command.SetContext(ctx)
	case "mysql", "unknown":
		t.Setenv("DATABASE_DRIVER", mode)
	case "invalid_origin":
		if err := os.WriteFile("origin/main.luxo", []byte("model {"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return command
}

func TestMigrationStateCommitPreservesPermissions(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("migrations/.state.json", []byte("{\"models\":{}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := writeMigrationWithState(&codegen.SchemaState{Models: map[string]*codegen.ModelState{}}, func() (string, error) {
		return writeMigrationFile(nil, nil, "next", pgdialect.Dialect{})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat("migrations/.state.json")
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("state permissions changed: %v %v", info, err)
	}
	if _, err := codegen.LoadState("migrations/.state.json"); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir("migrations")
	if err != nil || len(files) != 2 {
		t.Fatalf("staging files leaked: %v %v", files, err)
	}
}

func TestMigrationStateRejectsShortenedSnapshot(t *testing.T) {
	enterCacheGenerationScratch(t)
	const name = "migrations/.state.json"
	const content = `{"models":{}}`
	writeCoverageFile(t, name, content+"\n")
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := file.Truncate(int64(len(content))); err != nil {
		t.Fatal(err)
	}
	state, err := readMigrationStateFile(file, int64(len(content)+1))
	if state != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated but parseable JSON accepted: state=%v err=%v", state, err)
	}
	if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("snapshot descriptor was not closed: %v", err)
	}
}

func TestMigrationStatePreparationRejectsInvalidTargets(t *testing.T) {
	for _, mode := range []string{"state_directory", "state_symlink_cycle", "state_readonly", "directory_file", "root_unreadable", "root_readonly", "invalid_state"} {
		t.Run(mode, func(t *testing.T) {
			prepareMigrationStateTargetFailure(t, mode)
			desired := &codegen.SchemaState{Models: map[string]*codegen.ModelState{}}
			if mode == "invalid_state" {
				desired = nil
			}
			before := addProjectSnapshot(t)
			directory, directoryErr := os.Getwd()
			if directoryErr != nil {
				t.Fatal(directoryErr)
			}
			if mode == "root_unreadable" || mode == "root_readonly" {
				permission := os.FileMode(0000)
				if mode == "root_readonly" {
					permission = 0500
				}
				if err := os.Chmod(directory, permission); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(directory, 0700) })
			}
			called := false
			path, err := writeMigrationWithState(desired, func() (string, error) {
				called = true
				return writeMigrationFile(nil, nil, "next", pgdialect.Dialect{})
			})
			if err == nil || path != "" || called {
				t.Errorf("invalid state target reached SQL output: path=%q called=%v error=%v", path, called, err)
			}
			if mode == "root_unreadable" || mode == "root_readonly" {
				if err := os.Chmod(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			assertAddProjectSnapshot(t, before)
		})
	}
}

func prepareMigrationStateTargetFailure(t *testing.T, mode string) {
	t.Helper()
	enterCacheGenerationScratch(t)
	if mode == "directory_file" {
		if err := os.WriteFile("migrations", []byte("keep\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if mode == "root_readonly" {
		return
	}
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "state_directory":
		if err := os.Mkdir("migrations/.state.json", 0700); err != nil {
			t.Fatal(err)
		}
	case "state_symlink_cycle":
		if err := os.Symlink(".state.json", "migrations/.state.json"); err != nil {
			t.Fatal(err)
		}
	case "state_readonly":
		if err := os.WriteFile("migrations/.state.json", []byte(`{"models":{}}`), 0400); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigrationStateSQLFailureRemovesOwnedStaging(t *testing.T) {
	enterCacheGenerationScratch(t)
	before := addProjectSnapshot(t)
	path, err := writeMigrationWithState(&codegen.SchemaState{Models: map[string]*codegen.ModelState{}}, func() (string, error) {
		return writeMigrationFile(nil, nil, "../invalid", pgdialect.Dialect{})
	})
	if err == nil || path != "" || !strings.Contains(err.Error(), "migration name") {
		t.Fatalf("SQL validation error lost: %q %v", path, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationStatePreservesSymlinkTargets(t *testing.T) {
	for _, kind := range []string{"internal", "external", "absolute", "dangling", "chain", "writeonly_parent"} {
		t.Run(kind, func(t *testing.T) {
			target, link := prepareMigrationStateSymlink(t, kind)
			output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
			if kind == "writeonly_parent" {
				if err := os.Chmod(filepath.Dir(target), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err != nil || !strings.Contains(output, "Migrations squashed") {
				t.Fatalf("state symlink rejected: output=%q error=%v", output, err)
			}
			assertMigrationStateSymlink(t, target, link, kind)
		})
	}
}

func TestMigrationStateFollowsDirectoryLinksBeforeParentTraversal(t *testing.T) {
	for _, op := range []string{"diff", "squash"} {
		for _, kind := range []string{"relative", "absolute", "dangling", "missing_parent", "trailing_separator"} {
			t.Run(op+"/"+kind, func(t *testing.T) {
				target, link := prepareMigrationStateTraversal(t, kind)
				_, err := captureCLIResponse(t, func() error {
					if op == "diff" {
						return runMigrateDiff(nil, []string{"probe"})
					}
					return runMigrateSquash(nil, nil)
				})
				if data, readErr := os.ReadFile("state.json"); readErr != nil || string(data) != "untouched" {
					t.Fatalf("state published to the lexically cleaned path: %q %v", data, readErr)
				}
				if kind == "missing_parent" || kind == "trailing_separator" {
					if err == nil {
						t.Fatal("accepted an invalid state link")
					}
					files, readErr := os.ReadDir("migrations")
					if readErr != nil || len(files) != 1 || files[0].Name() != ".state.json" {
						t.Fatalf("unexpected migration files after failure: %v %v", files, readErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				assertMigrationStateSymlink(t, target, link, kind)
				same, err := os.Stat("migrations/.state.json")
				want, targetErr := os.Stat(target)
				if err != nil || targetErr != nil || !os.SameFile(same, want) {
					t.Fatalf("state no longer points to the updated file: %v %v", err, targetErr)
				}
			})
		}
	}
}

func prepareMigrationStateTraversal(t *testing.T, kind string) (string, string) {
	t.Helper()
	target, _ := prepareMigrationStateSymlink(t, kind)
	if err := os.Remove("migrations/.state.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("../shared/deep", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../shared/deep", "alias"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("state.json", []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	link := "../alias/../state.json"
	switch kind {
	case "absolute":
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		link = dir + "/alias/../state.json"
	case "missing_parent":
		link = "../missing/../state.json"
	case "trailing_separator":
		link = "../absent/"
	}
	if err := os.Symlink(link, "migrations/.state.json"); err != nil {
		t.Fatal(err)
	}
	return target, link
}

func prepareMigrationStateSymlink(t *testing.T, kind string) (string, string) {
	t.Helper()
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	for _, dir := range []string{"project/origin", "project/migrations", "project/cache", "shared"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("project/origin/main.luxo", []byte("model Probe @noTime { id: Int @id }"), 0600); err != nil {
		t.Fatal(err)
	}
	target, link := "shared/state.json", "../../shared/state.json"
	if kind == "internal" {
		target, link = "project/cache/state.json", "../cache/state.json"
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		t.Fatal(err)
	}
	if kind == "absolute" {
		link = absolute
	}
	if kind != "dangling" {
		if err := os.WriteFile(target, []byte("{\"models\":{}}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "chain" {
		if err := os.Symlink("state.json", "shared/alias.json"); err != nil {
			t.Fatal(err)
		}
		link = "../../shared/alias.json"
	}
	if err := os.Symlink(link, "project/migrations/.state.json"); err != nil {
		t.Fatal(err)
	}
	if kind == "writeonly_parent" {
		directory := filepath.Dir(absolute)
		if err := os.Chmod(directory, 0333); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(directory, 0700) })
	}
	t.Chdir("project")
	return absolute, link
}

func assertMigrationStateSymlink(t *testing.T, target, link, kind string) {
	t.Helper()
	if got, err := os.Readlink("migrations/.state.json"); err != nil || got != link {
		t.Fatalf("state symlink replaced: %q %v", got, err)
	}
	state, err := codegen.LoadState(target)
	if err != nil || state.Models["Probe"] == nil {
		t.Fatalf("symlink target state not committed: %v %v", state, err)
	}
	if kind != "dangling" {
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("target permissions changed: %v %v", info, err)
		}
	}
	if kind == "chain" {
		if got, err := os.Readlink(filepath.Join(filepath.Dir(target), "alias.json")); err != nil || got != "state.json" {
			t.Fatalf("intermediate symlink replaced: %q %v", got, err)
		}
	}
	for _, dir := range []string{filepath.Dir(target), "migrations"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file.Name(), ".tmp") {
				t.Errorf("staging file leaked: %s", file.Name())
			}
		}
	}
}

func TestMigrationStateReadonlySymlinkParentPreservesProject(t *testing.T) {
	target, _ := prepareMigrationStateSymlink(t, "external")
	directory := filepath.Dir(target)
	before, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	project := addProjectSnapshot(t)
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(directory, 0700) })
	output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
	if !errors.Is(err, os.ErrPermission) || output != "" {
		t.Fatalf("non-replaceable state target accepted: output=%q error=%v", output, err)
	}
	after, err := os.ReadFile(target)
	if err != nil || string(after) != string(before) {
		t.Fatalf("non-replaceable state target changed: before=%q after=%q error=%v", before, after, err)
	}
	assertAddProjectSnapshot(t, project)
}

func TestMigrationInvalidNameDoesNotPrepareState(t *testing.T) {
	target, _ := prepareMigrationStateSymlink(t, "external")
	directory := filepath.Dir(target)
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(directory, 0700) })
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runMigrateDiff(nil, []string{"../invalid"}) })
	if err == nil || !strings.Contains(err.Error(), "migration name") || output != "" {
		t.Fatalf("invalid name reached state preparation: output=%q error=%v", output, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationSquashCollisionDoesNotPrepareState(t *testing.T) {
	target, _ := prepareMigrationStateSymlink(t, "external")
	path := filepath.Join("migrations", time.Now().Format("20060102")+"_001_initial.sql")
	if err := os.WriteFile(path, []byte("keep existing SQL\n"), 0600); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Dir(target)
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(directory, 0700) })
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runMigrateSquash(nil, nil) })
	if !errors.Is(err, os.ErrExist) || output != "" {
		t.Fatalf("existing SQL reached state preparation: output=%q error=%v", output, err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestMigrationStateRenameFailureRemovesSQL(t *testing.T) {
	enterCacheGenerationScratch(t)
	path, err := writeMigrationWithState(&codegen.SchemaState{Models: map[string]*codegen.ModelState{}}, func() (string, error) {
		path, err := writeMigrationFile(nil, nil, "next", pgdialect.Dialect{})
		if err != nil {
			return "", err
		}
		if err := os.Mkdir("migrations/.state.json", 0700); err != nil {
			return "", err
		}
		return path, nil
	})
	if err == nil || path != "" || !strings.Contains(err.Error(), "rename") {
		t.Fatalf("state commit error lost: %q %v", path, err)
	}
	after := addProjectSnapshot(t)
	if len(after) != 3 || after["migrations/.state.json"] != "directory" {
		t.Fatalf("failed commit left SQL/staging or deleted another actor's directory: %v", after)
	}
}

func TestMigrationStateRejectsConcurrentReplacement(t *testing.T) {
	for _, change := range []string{"new", "existing", "linked_target", "link", "link_chain", "removed"} {
		t.Run(change, func(t *testing.T) {
			const original = "{\"models\":{}}\n"
			const incoming = "{\"models\":{\"New\":{\"table\":\"new\",\"columns\":{}}}}"
			const path = "migrations/.state.json"
			target := path
			switch change {
			case "new", "existing", "removed":
				enterCacheGenerationScratch(t)
				if change != "new" {
					writeCoverageFile(t, path, original)
				}
			case "link_chain":
				target, _ = prepareMigrationStateSymlink(t, "chain")
			default:
				target, _ = prepareMigrationStateSymlink(t, "external")
			}
			writeCoverageFile(t, "incoming.json", incoming)
			_, err := writeMigrationWithState(&codegen.SchemaState{}, func() (string, error) {
				switch change {
				case "link", "link_chain":
					alias := path
					if change == "link_chain" {
						alias = "../shared/alias.json"
					}
					if err := os.Remove(alias); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(mustWorkingDirectory(t), "incoming.json"), alias); err != nil {
						t.Fatal(err)
					}
				case "removed":
					if err := os.Remove(target); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.Rename("incoming.json", target); err != nil {
						t.Fatal(err)
					}
				}
				writeCoverageFile(t, "migrations/next.sql", "-- next")
				return "migrations/next.sql", nil
			})
			if err == nil || !strings.Contains(err.Error(), "state changed") {
				t.Errorf("replaced state was accepted: %v", err)
			}
			assertPublicationMissing(t, "migrations/next.sql", migrationGenerationLockPath)
			if change == "removed" {
				assertPublicationMissing(t, path)
			} else {
				assertPublicationContent(t, path, incoming)
			}
			if change == "link" || change == "link_chain" {
				assertPublicationContent(t, target, original)
			}
		})
	}
}

func TestMigrationCLIWithPostgreSQL(t *testing.T) {
	fixture := newMigrationCLIFixture(t)

	for _, sample := range []struct {
		name string
		run  func(*testing.T, *pg.DB)
	}{
		{"apply_and_report", testMigrationCLIApplyAndReport},
		{"verify_table_drift", testMigrationCLIVerifyTableDrift},
		{"verify_column_drift", testMigrationCLIVerifyColumnDrift},
		{"int_auto", testMigrationCLIIntAuto},
		{"int_auto_upgrade", testMigrationCLIUpgradeIntAuto},
		{"int_auto_upgrade_empty", func(t *testing.T, db *pg.DB) { verifyIntAutoUpgrade(t, db, "", 1) }},
		{"int_auto_upgrade_nonpositive", func(t *testing.T, db *pg.DB) { verifyIntAutoUpgrade(t, db, "(-7), (0)", 1) }},
		{"decimal_array_precision", testMigrationCLIDecimalArrayPrecision},
		{"float_array_decimal", testMigrationCLIFloatArrayDecimal},
		{"verify_before_migration", testMigrationCLIVerifyBeforeMigration},
		{"verify_invalid_origin", testMigrationCLIVerifyInvalidOrigin},
		{"sql_failure", testMigrationCLISQLFailurePreservesCommittedSteps},
		{"invalid_rollback_count", testMigrationDownInvalidCountPreservesAppliedSchema},
		{"valid_rollback_count", testMigrationDownValidCountUsesRequestedLimit},
	} {
		t.Run(sample.name, func(t *testing.T) { sample.run(t, fixture.open(t)) })
	}
	t.Run("metadata_schema_errors", func(t *testing.T) { testMigrationCommandsPropagateMetadataSchemaErrors(t, fixture) })
	t.Run("autocommit_history_diagnostics", func(t *testing.T) { testMigrationCLIHistoryDiagnostics(t, fixture) })
	t.Run("database_and_schema_isolation", func(t *testing.T) { testMigrationCLIDatabaseIsolation(t, fixture) })
}

func testMigrationCLIApplyAndReport(t *testing.T, db *pg.DB) {
	command := newMigrationCLICommand(t)
	assertMigrationCLICommand(t, db, command, runMigrateStatus, nil, 0, "No migrations found")
	writeMigrationCountFixture(t)
	for _, sample := range []struct {
		name    string
		run     func(*cobra.Command, []string) error
		args    []string
		dry     bool
		applied int64
		want    []string
	}{
		{"pending", runMigrateStatus, nil, false, 0, []string{"001_base.sql", "002_marker.sql", "(pending)"}},
		{"dry_pending", runMigrateUp, nil, true, 0, []string{"DRY RUN", "CREATE TABLE cli_rollback_probe", "002_marker.sql"}},
		{"apply", runMigrateUp, nil, false, 2, []string{"2 migration(s) applied", "001_base.sql", "002_marker.sql"}},
		{"dry_applied", runMigrateUp, nil, true, 2, []string{"No pending migrations"}},
		{"apply_again", runMigrateUp, nil, false, 2, []string{"No pending migrations"}},
		{"applied_status", runMigrateStatus, nil, false, 2, []string{"001_base.sql", "002_marker.sql"}},
		{"rollback", runMigrateDown, []string{"2"}, false, 0, []string{"2 migration(s) rolled back", "001_base.sql", "002_marker.sql"}},
		{"rollback_empty", runMigrateDown, nil, false, 0, []string{"No migrations to rollback"}},
		{"pending_again", runMigrateStatus, nil, false, 0, []string{"001_base.sql", "002_marker.sql", "(pending)"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			dryRun = sample.dry
			output := assertMigrationCLICommand(t, db, command, sample.run, sample.args, sample.applied, sample.want...)
			if sample.name == "applied_status" && strings.Contains(output, "(pending)") {
				t.Fatal("applied migrations were reported pending", output)
			}
			if sample.applied == 2 {
				payload, err := pg.QueryScalar[string](t.Context(), db, "SELECT payload FROM cli_rollback_probe WHERE id=1")
				if err != nil || payload != "keep" {
					t.Fatal("command changed applied data", payload, err)
				}
			}
		})
	}
}

func testMigrationCLIHistoryDiagnostics(t *testing.T, fixture *migrationCLIFixture) {
	const build = "CREATE INDEX CONCURRENTLY cli_migration_diag ON cli_rollback_probe (payload);"
	for _, sample := range []struct {
		name, up, trigger string
		down              bool
		code, diagnostic  string
		exists, valid     bool
	}{
		{"statement", "CREATE UNIQUE INDEX CONCURRENTLY cli_migration_diag ON cli_rollback_probe (payload);", "", false, "23505", "autocommit statement success is unconfirmed", true, false},
		{"record", build, "BEFORE DELETE", true, "P0001", "migration history remains uncommitted", false, false},
		{"commit", build, "AFTER INSERT", false, "P0001", "migration history commit is unconfirmed", true, true},
		{"ordinary", "CREATE TABLE cli_migration_diag (id bigint);", "BEFORE INSERT", false, "P0001", "fixture rejected migration history", false, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			db := fixture.open(t)
			writeMigrationCountFixture(t)
			cmd := newMigrationCLICommand(t)
			assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 2, "2 migration(s) applied")
			script := "-- ====== UP ======\n" + sample.up + "\n-- ====== DOWN ======\nDROP INDEX CONCURRENTLY IF EXISTS cli_migration_diag;\n"
			if err := os.WriteFile(filepath.Join("migrations", "003_diagnostic.sql"), []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			if sample.name == "statement" {
				if _, err := pg.Exec(t.Context(), db, "INSERT INTO cli_rollback_probe VALUES (2, 'keep')"); err != nil {
					t.Fatal(err)
				}
			}
			run, command, applied := runMigrateUp, "migrate up:", int64(2)
			if sample.down {
				assertMigrationCLICommand(t, db, cmd, runMigrateUp, nil, 3, "1 migration(s) applied")
				run, command, applied = runMigrateDown, "migrate down:", 3
			}
			if sample.trigger != "" {
				installMigrationDiagnosticTrigger(t, db, sample.trigger)
			}
			output, err := captureCLIResponse(t, func() error { return run(cmd, nil) })
			assertMigrationDiagnosticError(t, err, output, command, sample.name, sample.code, sample.diagnostic)
			assertMigrationDiagnosticState(t, db, applied, sample.exists, sample.valid)
		})
	}
}

func installMigrationDiagnosticTrigger(t *testing.T, db *pg.DB, operation string) {
	t.Helper()
	const reject = "CREATE FUNCTION cli_reject_history() RETURNS trigger LANGUAGE plpgsql AS " +
		"$$ BEGIN RAISE EXCEPTION 'fixture rejected migration history'; END; $$; "
	create := "CREATE TRIGGER cli_reject_history " + operation + " ON _migrations "
	if operation == "AFTER INSERT" {
		create = "CREATE CONSTRAINT TRIGGER cli_reject_history AFTER INSERT ON _migrations DEFERRABLE INITIALLY DEFERRED "
	}
	if _, err := pg.Exec(t.Context(), db, reject+create+"FOR EACH ROW EXECUTE FUNCTION cli_reject_history()"); err != nil {
		t.Fatal(err)
	}
}

func assertMigrationDiagnosticError(t *testing.T, err error, output, command, phase, code, want string) {
	t.Helper()
	var state interface{ SQLState() string }
	if !errors.As(err, &state) || state.SQLState() != code || output != "" ||
		!strings.HasPrefix(err.Error(), command) || !strings.Contains(err.Error(), "003_diagnostic.sql") || !strings.Contains(err.Error(), want) {
		t.Errorf("migration reported the wrong failure phase: output=%q error=%v", output, err)
	}
	if err != nil && phase == "ordinary" && strings.Contains(err.Error(), "autocommit statement") {
		t.Errorf("ordinary transaction reported a standalone statement failure: %v", err)
	}
}

func assertMigrationDiagnosticState(t *testing.T, db *pg.DB, applied int64, wantIndex, wantValid bool) {
	t.Helper()
	assertMigrationCLIHistory(t, db, applied)
	const relation = "pg_catalog.to_regclass('public.cli_migration_diag')"
	index, err := pg.QueryScalar[bool](t.Context(), db, "SELECT "+relation+" IS NOT NULL")
	if err != nil || index != wantIndex {
		t.Fatalf("index exists=%t want=%t error=%v", index, wantIndex, err)
	}
	valid, err := pg.QueryScalar[bool](t.Context(), db, "SELECT COALESCE((SELECT indisvalid FROM pg_index WHERE indexrelid="+relation+"), false)")
	if err != nil || valid != wantValid {
		t.Fatalf("index valid=%t want=%t error=%v", valid, wantValid, err)
	}
}

func newMigrationCLICommand(t *testing.T) *cobra.Command {
	t.Helper()
	previous := dryRun
	dryRun = false
	t.Cleanup(func() { dryRun = previous })
	command := &cobra.Command{}
	command.SetContext(t.Context())
	return command
}

func assertMigrationCLICommand(t *testing.T, db *pg.DB, command *cobra.Command, run func(*cobra.Command, []string) error, args []string, applied int64, want ...string) string {
	t.Helper()
	output, err := captureCLIResponse(t, func() error { return run(command, args) })
	if err != nil {
		t.Fatal(err, output)
	}
	for _, text := range want {
		if !strings.Contains(output, text) {
			t.Fatalf("migration command omitted %q: %s", text, output)
		}
	}
	assertMigrationCLIHistory(t, db, applied)
	return output
}

func assertMigrationCLIHistory(t *testing.T, db *pg.DB, want int64) {
	t.Helper()
	count, err := pg.QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM _migrations")
	if err != nil || count != want {
		t.Fatalf("migration history changed: got=%d want=%d error=%v", count, want, err)
	}
	if want == 0 {
		count, err = pg.QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name IN ('cli_rollback_probe','cli_rollback_marker')")
		if err != nil || count != 0 {
			t.Fatal("empty migration history retained application tables", count, err)
		}
	}
}

func testMigrationCLIVerifyTableDrift(t *testing.T, db *pg.DB) {
	command := prepareMigrationCLIVerifySchema(t)
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1, "1 migration(s) applied")
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 1)
	if _, err := pg.Exec(t.Context(), db, "CREATE TABLE cli_unexpected()"); err != nil {
		t.Fatal(err)
	}
	output, err := captureCLIResponse(t, func() error { return runMigrateVerify(command, nil) })
	if err == nil || !strings.Contains(err.Error(), "1 drift(s) found") || !strings.Contains(output, "unexpected table: cli_unexpected") {
		t.Fatal("table drift was reported healthy", output, err)
	}
	assertMigrationCLIHistory(t, db, 1)
	if _, err := pg.Exec(t.Context(), db, "DROP TABLE cli_unexpected"); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 1)
}

const verifyOrigin = `model Account {
	id: Int @id @serial
	tags: [String]
	balance: Decimal?
	label: String? @varchar(40)
	openingTime: DateTime? @time
	ratio: Float? @decimal(precision: 10)
}`

func prepareMigrationCLIVerifySchema(t *testing.T) *cobra.Command {
	t.Helper()
	writeCoverageFile(t, "origin/account.luxo", verifyOrigin)
	command := newMigrationCLICommand(t)
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	return command
}

func testMigrationCLIVerifyColumnDrift(t *testing.T, db *pg.DB) {
	command := prepareMigrationCLIVerifySchema(t)
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 1)
	for _, sample := range []struct {
		name, change, restore string
		want                  []string
	}{
		{"renamed", "RENAME COLUMN created_at TO legacy_created_at", "RENAME COLUMN legacy_created_at TO created_at",
			[]string{"missing column: accounts.created_at", "unexpected column: accounts.legacy_created_at"}},
		{"type", "ALTER COLUMN balance TYPE bigint", "ALTER COLUMN balance TYPE numeric",
			[]string{"accounts.balance", "numeric", "bigint"}},
		{"type_modifier", "ALTER COLUMN label TYPE varchar(60)", "ALTER COLUMN label TYPE varchar(40)",
			[]string{"accounts.label", "character varying(40)", "character varying(60)"}},
		{"decimal_scale", "ALTER COLUMN ratio TYPE numeric(10, 2)", "ALTER COLUMN ratio TYPE numeric(10)",
			[]string{"accounts.ratio", "numeric(10,0)", "numeric(10,2)"}},
		{"nullability", "ALTER COLUMN balance SET NOT NULL", "ALTER COLUMN balance DROP NOT NULL",
			[]string{"accounts.balance", "nullable"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if _, err := pg.Exec(t.Context(), db, "ALTER TABLE accounts "+sample.change); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := pg.Exec(t.Context(), db, "ALTER TABLE accounts "+sample.restore); err != nil {
					t.Error(err)
				}
			}()
			assertMigrationCLIVerifyDrift(t, command, sample.want...)
		})
	}
	writeCoverageFile(t, "origin/account.luxo", strings.Replace(verifyOrigin, "balance: Decimal?", "balance: Decimal?\nname: String?", 1))
	assertMigrationCLIVerifyDrift(t, command, "missing column: accounts.name")
	assertMigrationCLIHistory(t, db, 1)
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLIVerifyDrift(t, command, "pending migration:", "missing column: accounts.name")
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 2)
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 2)
}

func testMigrationCLIIntAuto(t *testing.T, db *pg.DB) {
	writeCoverageFile(t, "origin/task.luxo", `model Task @crud @noTime {
		id: Int @id @auto
		name: String
	}`)
	command := newMigrationCLICommand(t)
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 1)
	ctx := t.Context()
	insert := func(want int64) {
		t.Helper()
		id, err := pg.QueryScalar[int64](ctx, db, "INSERT INTO tasks(name) VALUES ('new') RETURNING id")
		if err != nil || id != want {
			t.Fatalf("generated ID = %d, want %d: %v", id, want, err)
		}
	}
	insert(1)
	if _, err := pg.Exec(ctx, db, "INSERT INTO tasks(id, name) VALUES (100, 'import')"); err != nil {
		t.Fatal(err)
	}
	insert(2)
	if _, err := pg.Exec(ctx, db, "ALTER TABLE tasks ALTER COLUMN id RESTART WITH 2147483648"); err != nil {
		t.Fatal(err)
	}
	insert(2147483648)
	insert(2147483649)
	if _, err := pg.Exec(ctx, db, "ALTER TABLE tasks ALTER COLUMN id DROP IDENTITY"); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLIVerifyDrift(t, command, "tasks.id", "identity")
	assertMigrationCLIHistory(t, db, 1)
}

func testMigrationCLIUpgradeIntAuto(t *testing.T, db *pg.DB) {
	verifyIntAutoUpgrade(t, db, "(1), (2147483648)", 2147483649)
}

func verifyIntAutoUpgrade(t *testing.T, db *pg.DB, values string, want int64) {
	t.Helper()
	const path = "origin/task.luxo"
	writeCoverageFile(t, path, "model Task @noTime { id: Int @id }")
	command := newMigrationCLICommand(t)
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	if values != "" {
		if _, err := pg.Exec(t.Context(), db, "INSERT INTO tasks (id) VALUES "+values); err != nil {
			t.Fatal(err)
		}
	}
	writeCoverageFile(t, path, "model Task @noTime { id: Int @id @auto }")
	if err := runMigrateDiff(command, nil); err == nil || !strings.Contains(err.Error(), "explicit migration") {
		t.Fatalf("expected an explicit migration for an existing primary key, got %v", err)
	}
	assertMigrationCLIVerifyDrift(t, command, "tasks.id", "identity")
	// Keep the original migration immutable. Exercise the upgrade in the reference guide.
	writeCoverageFile(t, "migrations/"+time.Now().Format("20060102")+"_002_identity.sql", `-- ====== UP ======
ALTER TABLE tasks ALTER COLUMN id ADD GENERATED BY DEFAULT AS IDENTITY;
SELECT setval(pg_get_serial_sequence('tasks', 'id'),
              GREATEST(MAX(id), 1), COALESCE(MAX(id), 0) >= 1)
FROM tasks;
-- ====== DOWN ======
ALTER TABLE tasks ALTER COLUMN id DROP IDENTITY;
`)
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 2)
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 2)
	id, err := pg.QueryScalar[int64](t.Context(), db, "INSERT INTO tasks DEFAULT VALUES RETURNING id")
	if err != nil || id != want {
		t.Fatalf("upgraded sequence = %d, want %d: %v", id, want, err)
	}
	const snapshot = "migrations/.state.json"
	state, err := codegen.LoadState(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	column := state.Models["Task"].Columns["id"]
	column.Type, column.Serial = "BIGINT GENERATED BY DEFAULT AS IDENTITY", true
	if err := codegen.SaveState(snapshot, state); err != nil {
		t.Fatal(err)
	}
	output, err := captureCLIResponse(t, func() error { return runMigrateDiff(command, nil) })
	if err != nil || !strings.Contains(output, "No changes detected") {
		t.Fatalf("unexpected diff after upgrade: %q, %v", output, err)
	}
}

func testMigrationCLIDecimalArrayPrecision(t *testing.T, db *pg.DB) {
	const origin = `model Account @noTime { id: Int @id @serial amounts: [Decimal]%s }`
	command := newMigrationCLICommand(t)
	change := func(annotation string) {
		t.Helper()
		writeCoverageFile(t, "origin/account.luxo", fmt.Sprintf(origin, annotation))
		if err := runMigrateDiff(command, nil); err != nil {
			t.Fatal(err)
		}
	}
	change("")
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	ctx := t.Context()
	if _, err := pg.Exec(ctx, db, "INSERT INTO accounts(amounts) VALUES (ARRAY[12.3456, -2.6789])"); err != nil {
		t.Fatal(err)
	}

	change(" @decimal(10, 2)")
	assertMigrationCLIVerifyDrift(t, command, "pending migration:", "accounts.amounts expected numeric(10,2)[], found numeric[]")
	assertDecimalArrayUpgradeRejectsOverflow(t, db, command)
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 2)
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 2)
	assertStoredAmounts := func(query string) {
		t.Helper()
		got, err := pg.QueryScalar[string](ctx, db, query)
		if err != nil || got != "{12.35,-2.68}" {
			t.Fatalf("stored amounts = %q, want rounded numeric elements: %v", got, err)
		}
	}
	assertStoredAmounts("SELECT amounts::text FROM accounts WHERE id = 1")
	assertStoredAmounts("INSERT INTO accounts(amounts) VALUES (ARRAY[12.3456, -2.6789]) RETURNING amounts::text")
	_, err := pg.Exec(ctx, db, "INSERT INTO accounts(amounts) VALUES (ARRAY[99999999.995])")
	assertMigrationNumericOverflow(t, err)
	assertMigrationCLICommand(t, db, command, runMigrateDown, []string{"1"}, 1)
	assertMigrationCLIVerifyDrift(t, command, "accounts.amounts expected numeric(10,2)[], found numeric[]")
}

func assertDecimalArrayUpgradeRejectsOverflow(t *testing.T, db *pg.DB, command *cobra.Command) {
	t.Helper()
	ctx := t.Context()
	if _, err := pg.Exec(ctx, db, "INSERT INTO accounts(id, amounts) VALUES (100, ARRAY[99999999.995])"); err != nil {
		t.Fatal(err)
	}
	output, err := captureCLIResponse(t, func() error { return runMigrateUp(command, nil) })
	assertMigrationNumericOverflow(t, err)
	if output != "" {
		t.Fatal("failed migration printed success", output)
	}
	assertMigrationCLIHistory(t, db, 1)
	assertMigrationCLIVerifyDrift(t, command, "accounts.amounts expected numeric(10,2)[], found numeric[]")
	got, err := pg.QueryScalar[string](ctx, db, "SELECT amounts::text FROM accounts WHERE id = 1")
	if err != nil || got != "{12.3456,-2.6789}" {
		t.Fatalf("failed migration changed existing amounts to %q: %v", got, err)
	}
	if _, err := pg.Exec(ctx, db, "DELETE FROM accounts WHERE id = 100"); err != nil {
		t.Fatal(err)
	}
}

func assertMigrationNumericOverflow(t *testing.T, err error) {
	t.Helper()
	var state interface{ SQLState() string }
	if !errors.As(err, &state) || state.SQLState() != "22003" {
		t.Fatalf("expected numeric overflow, got %v", err)
	}
}

func testMigrationCLIFloatArrayDecimal(t *testing.T, db *pg.DB) {
	const origin = `model Account @noTime { id: Int @id @serial ratios: [Float]%s }`
	command := newMigrationCLICommand(t)
	writeCoverageFile(t, "origin/account.luxo", fmt.Sprintf(origin, ""))
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	writeCoverageFile(t, "origin/account.luxo", fmt.Sprintf(origin, " @decimal(10, 2)"))
	if err := runMigrateDiff(command, nil); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLIVerifyDrift(t, command, "accounts.ratios expected numeric(10,2)[], found double precision[]")
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 2)
	assertMigrationCLICommand(t, db, command, runMigrateVerify, nil, 2)
	const insert = "INSERT INTO accounts(ratios) VALUES ($1) RETURNING ratios"
	got, err := pg.QueryScalar[[]float64](t.Context(), db, insert, []float64{12.3456, -2.6789})
	if err != nil || len(got) != 2 || got[0] != 12.35 || got[1] != -2.68 {
		t.Fatalf("stored Float list = %v, want [12.35 -2.68]: %v", got, err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateDown, []string{"1"}, 1)
	assertMigrationCLIVerifyDrift(t, command, "accounts.ratios expected numeric(10,2)[], found double precision[]")
}

func testMigrationCLIVerifyBeforeMigration(t *testing.T, db *pg.DB) {
	command := prepareMigrationCLIVerifySchema(t)
	assertMigrationCLIVerifyDrift(t, command, "pending migration:", "missing table: accounts")
	exists, err := pg.QueryScalar[bool](t.Context(), db, "SELECT pg_catalog.to_regclass('_migrations') IS NOT NULL")
	if err != nil || exists {
		t.Errorf("verify created migration history: exists=%v error=%v", exists, err)
	}
}

func testMigrationCLIVerifyInvalidOrigin(t *testing.T, db *pg.DB) {
	command := prepareMigrationCLIVerifySchema(t)
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 1)
	writeCoverageFile(t, "origin/account.luxo", "model {")
	before := addProjectSnapshot(t)
	output, err := captureCLIResponse(t, func() error { return runMigrateVerify(command, nil) })
	if err == nil || !strings.Contains(err.Error(), "parse") || strings.Contains(output, migrationVerifySuccess) {
		t.Fatalf("verify did not report the origin parser error: output=%q error=%v", output, err)
	}
	assertAddProjectSnapshot(t, before)
	assertMigrationCLIHistory(t, db, 1)
}

func assertMigrationCLIVerifyDrift(t *testing.T, command *cobra.Command, want ...string) {
	t.Helper()
	output, err := captureCLIResponse(t, func() error { return runMigrateVerify(command, nil) })
	if err == nil || !strings.Contains(err.Error(), "drift(s) found") {
		t.Errorf("verify accepted drift: %v\n%s", err, output)
	}
	for _, fragment := range want {
		if !strings.Contains(output, fragment) {
			t.Errorf("verify omitted %q: %s", fragment, output)
		}
	}
}

func testMigrationCLISQLFailurePreservesCommittedSteps(t *testing.T, db *pg.DB) {
	writeMigrationCountFixture(t)
	path := filepath.Join("migrations", "002_marker.sql")
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(valid), "CREATE TABLE cli_rollback_marker(id bigint PRIMARY KEY);", "CREATE TABLE cli_rollback_marker(id bigint PRIMARY KEY); SELECT * FROM cli_missing_table;", 1)
	if err := os.WriteFile(path, []byte(broken), 0600); err != nil {
		t.Fatal(err)
	}
	command := newMigrationCLICommand(t)
	output, err := captureCLIResponse(t, func() error { return runMigrateUp(command, nil) })
	if err == nil || !strings.Contains(err.Error(), "migrate up") || output != "" {
		t.Fatal("failed SQL reported success", output, err)
	}
	assertMigrationCLIHistory(t, db, 1)
	count, err := pg.QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='cli_rollback_marker'")
	if err != nil || count != 0 {
		t.Fatal("failed migration retained an uncommitted table", count, err)
	}
	payload, err := pg.QueryScalar[string](t.Context(), db, "SELECT payload FROM cli_rollback_probe WHERE id=1")
	if err != nil || payload != "keep" {
		t.Fatal("failed step changed earlier committed data", payload, err)
	}
	if err := os.WriteFile(path, valid, 0600); err != nil {
		t.Fatal(err)
	}
	assertMigrationCLICommand(t, db, command, runMigrateUp, nil, 2, "1 migration(s) applied", "002_marker.sql")
}

func TestMigrationNameRejectsInvalidComponentsBeforeOutput(t *testing.T) {
	for _, name := range []string{"", "nested/name", `nested\name`, "line\nbreak", "line\rbreak", "nul\x00name", string([]byte{0xff})} {
		t.Run(strconv.Quote(name), func(t *testing.T) {
			enterCacheGenerationScratch(t)
			path, err := writeMigrationFile(nil, nil, name, pgdialect.Dialect{})
			if err == nil || path != "" || !strings.Contains(err.Error(), "migration name") {
				t.Errorf("invalid migration component reached output: path=%q error=%v", path, err)
			}
			if _, err := os.Stat("migrations"); !os.IsNotExist(err) {
				t.Errorf("invalid migration name created an output directory: %v", err)
			}
		})
	}
}

func TestMigrationNamePreservesValidComponents(t *testing.T) {
	for _, name := range []string{"add_column", "添加字段", "schema version", "fix.v2", "trailing space ", ".hidden", "name..dots", ".", ".."} {
		t.Run(name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			path, err := writeMigrationFile(nil, nil, name, pgdialect.Dialect{})
			if err != nil || filepath.Dir(path) != "migrations" || !strings.HasSuffix(path, "_"+name+".sql") {
				t.Fatalf("valid migration name changed: path=%q error=%v", path, err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "-- Migration: "+name+"\n") {
				t.Fatal("migration header changed", string(data), err)
			}
		})
	}
}

func TestMigrationDiffInvalidNamePreservesState(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("DATABASE_DRIVER", "pg")
	for _, directory := range []string{"origin", "migrations"} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"origin/main.luxo":       "model Probe @noTime { id: Int @id }",
		"migrations/.state.json": "{\"models\":{}}\n",
		"victim.sql":             "keep existing SQL\n",
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	output, err := captureCLIResponse(t, func() error { return runMigrateDiff(nil, []string{"../../../victim"}) })
	if err == nil || output != "" {
		t.Errorf("invalid migration name reported success: output=%q error=%v", output, err)
	}
	for name, want := range files {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Errorf("invalid migration name changed %s: %v", name, err)
		}
	}
}

func TestMigrationDownRejectsInvalidCountBeforeEnvironment(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Mkdir(".env", 0700); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"abc", "1junk", "1.5", "0", "-1", "", " 1", "1 ", "0x10", "9223372036854775808", "999999999999999999999999"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			output, err := captureCLIResponse(t, func() error { return runMigrateDown(nil, []string{value}) })
			if err == nil || !strings.Contains(err.Error(), "rollback count") || output != "" {
				t.Fatalf("invalid count reached configuration or reported success: output=%q error=%v", output, err)
			}
		})
	}
}

func testMigrationDownInvalidCountPreservesAppliedSchema(t *testing.T, db *pg.DB) {
	writeMigrationCountFixture(t)
	runner, err := migrate.New(t.Context(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	for _, value := range []string{"abc", "1junk", "1.5", "0", "-1"} {
		t.Run(value, func(t *testing.T) {
			if _, err := runner.Up(t.Context()); err != nil {
				t.Fatal(err)
			}
			command := &cobra.Command{}
			command.SetContext(t.Context())
			output, err := captureCLIResponse(t, func() error { return runMigrateDown(command, []string{value}) })
			if err == nil || !strings.Contains(err.Error(), "rollback count") || output != "" {
				t.Errorf("invalid count executed rollback: output=%q error=%v", output, err)
			}
			valueAfter, err := pg.QueryScalar[string](t.Context(), db, "SELECT payload FROM cli_rollback_probe WHERE id=1")
			if err != nil || valueAfter != "keep" {
				t.Errorf("invalid count changed stored data: value=%q error=%v", valueAfter, err)
			}
			applied, err := pg.QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM _migrations")
			if err != nil || applied != 2 {
				t.Errorf("invalid count changed migration history: count=%d error=%v", applied, err)
			}
		})
	}
}

func testMigrationDownValidCountUsesRequestedLimit(t *testing.T, db *pg.DB) {
	writeMigrationCountFixture(t)
	runner, err := migrate.New(t.Context(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.Close)
	for _, sample := range []struct {
		name string
		args []string
		left int64
	}{
		{"default", nil, 1}, {"one", []string{"1"}, 1}, {"positive-sign", []string{"+1"}, 1},
		{"leading-zero", []string{"01"}, 1}, {"two", []string{"2"}, 0}, {"more-than-applied", []string{"3"}, 0},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if _, err := runner.Up(t.Context()); err != nil {
				t.Fatal(err)
			}
			command := &cobra.Command{}
			command.SetContext(t.Context())
			if _, err := captureCLIResponse(t, func() error { return runMigrateDown(command, sample.args) }); err != nil {
				t.Fatal(err)
			}
			applied, err := pg.QueryScalar[int64](t.Context(), db, "SELECT count(*) FROM _migrations")
			if err != nil || applied != sample.left {
				t.Fatalf("wrong rollback count: remaining=%d want=%d error=%v", applied, sample.left, err)
			}
			if sample.left == 1 {
				value, err := pg.QueryScalar[string](t.Context(), db, "SELECT payload FROM cli_rollback_probe WHERE id=1")
				if err != nil || value != "keep" {
					t.Fatal("earlier migration was rolled back", value, err)
				}
			}
		})
	}
}

func writeMigrationCountFixture(t *testing.T) {
	t.Helper()
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"001_base.sql":   "-- ====== UP ======\nCREATE TABLE cli_rollback_probe(id bigint PRIMARY KEY,payload text NOT NULL); INSERT INTO cli_rollback_probe VALUES(1,'keep');\n-- ====== DOWN ======\nDROP TABLE cli_rollback_probe;\n",
		"002_marker.sql": "-- ====== UP ======\nCREATE TABLE cli_rollback_marker(id bigint PRIMARY KEY);\n-- ====== DOWN ======\nDROP TABLE cli_rollback_marker;\n",
	} {
		if err := os.WriteFile(filepath.Join("migrations", name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

type migrationCLIFixture struct {
	connection *url.URL
	name       string
	opened     bool
}

func newMigrationCLIFixture(t *testing.T) *migrationCLIFixture {
	t.Helper()
	connection := os.Getenv("LUXO_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("requires isolated LUXO_TEST_DATABASE_URL")
	}
	u, err := url.Parse(connection)
	if err != nil || u.User == nil {
		t.Fatal("invalid test database URL")
	}
	admin, err := pg.NewDB(t.Context(), connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	name := "luxo_cli_count_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := pg.Exec(t.Context(), admin, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pg.Exec(ctx, admin, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	return &migrationCLIFixture{connection: u, name: name}
}

func (fixture *migrationCLIFixture) open(t *testing.T) *pg.DB {
	t.Helper()
	// Both helpers require serial subtests. A case closes its pools before the
	// next case opens a connection and resets the exclusively owned database.
	enterCacheGenerationScratch(t)
	u := fixture.connection
	password, _ := u.User.Password()
	for key, value := range map[string]string{"DATABASE_HOST": u.Hostname(), "DATABASE_PORT": u.Port(), "DATABASE_USER": u.User.Username(), "DATABASE_PASSWORD": password, "DATABASE_PREFIX": fixture.name, "DATABASE_SSL": u.Query().Get("sslmode")} {
		t.Setenv(key, value)
	}
	db, err := pg.NewDB(t.Context(), migrate.BuildDatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	owned, err := pg.QueryScalar[bool](t.Context(), db, `SELECT EXISTS (
		SELECT 1 FROM pg_catalog.pg_database
		WHERE datname = $1 AND datname = current_database()
		AND datdba = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user)
	)`, fixture.name)
	if err != nil || !owned {
		t.Fatalf("migration fixture must connect to its owned database: %v", err)
	}
	if fixture.opened {
		if _, err := pg.Exec(t.Context(), db, "DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public"); err != nil {
			t.Fatalf("reset migration fixture schema: %v", err)
		}
	}
	fixture.opened = true
	return db
}

func testMigrationCLIDatabaseIsolation(t *testing.T, fixture *migrationCLIFixture) {
	const oidQuery = "SELECT oid::bigint FROM pg_catalog.pg_database WHERE datname = current_database()"
	var firstOID int64
	t.Run("leave_table", func(t *testing.T) {
		db := fixture.open(t)
		var err error
		firstOID, err = pg.QueryScalar[int64](t.Context(), db, oidQuery)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Exec(t.Context(), db, "CREATE TABLE public.cli_migration_fixture_marker (id int)"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("reopen_clean_schema", func(t *testing.T) {
		db := fixture.open(t)
		oid, err := pg.QueryScalar[int64](t.Context(), db, oidQuery)
		if err != nil || oid != firstOID || oid == 0 {
			t.Fatalf("migration cases did not reuse their database: first=%d current=%d err=%v", firstOID, oid, err)
		}
		empty, err := pg.QueryScalar[bool](t.Context(), db, "SELECT pg_catalog.to_regclass('public.cli_migration_fixture_marker') IS NULL")
		if err != nil || !empty {
			t.Fatalf("migration fixture leaked a table from the preceding case: %v", err)
		}
	})
}

func TestMigrationSQLErrorsDoNotCreateOutput(t *testing.T) {
	enterCacheGenerationScratch(t)
	ops := []codegen.DiffOp{{Kind: codegen.DropTable, Table: strings.Repeat("a", 64)}}
	path, err := writeMigrationFile(ops, nil, "invalid", pgdialect.Dialect{})
	if err == nil || path != "" || !strings.Contains(err.Error(), "generate migration SQL") {
		t.Fatal("SQL validation did not reach the CLI caller", path, err)
	}
	if _, err := os.Stat("migrations"); !os.IsNotExist(err) {
		t.Fatal("rejected SQL created a migration directory", err)
	}
}

func TestMigrationDiffFailureDoesNotWriteInitialOutput(t *testing.T) {
	enterCacheGenerationScratch(t)
	path, err := writeInitialMigration(nil, pgdialect.Dialect{}, migrationOutput{fileName: "initial.sql"})
	if err == nil || path != "" || !strings.Contains(err.Error(), "diff migration state") {
		t.Fatal("invalid state did not propagate through squash writer", path, err)
	}
	if _, err := os.Stat("migrations"); !os.IsNotExist(err) {
		t.Fatal("invalid initial diff created output", err)
	}
}

func TestMigrationSQLRejectsOldStateWithoutChangingFiles(t *testing.T) {
	for _, sample := range []struct{ name, state, prefix string }{
		{"sql", `{"models":{"Old":{"table":"` + strings.Repeat("a", 64) + `","columns":{}}}}`, "generate migration SQL"},
		{"diff", `{"models":{"Probe":{"table":"legacy","columns":{"id":{"type":"BIGINT","pk":true}}}}}`, "diff migration state"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			t.Setenv("DATABASE_DRIVER", "pg")
			for _, directory := range []string{"origin", "migrations"} {
				if err := os.Mkdir(directory, 0755); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				"origin/main.luxo":        "model Probe @noTime { id: Int @id }",
				"migrations/.state.json":  sample.state,
				"migrations/existing.sql": "-- keep existing migration\n",
			}
			for name, content := range files {
				if err := os.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := runMigrateDiff(nil, nil); err == nil || !strings.Contains(err.Error(), sample.prefix) {
				t.Fatal("old state bypassed migration SQL validation", err)
			}
			for name, want := range files {
				if got, err := os.ReadFile(name); err != nil || string(got) != want {
					t.Fatal("invalid old state changed an existing file", name, string(got), err)
				}
			}
			if entries, err := os.ReadDir("migrations"); err != nil || len(entries) != 2 {
				t.Fatal("invalid old state created output", entries, err)
			}
		})
	}
}

func TestMigrationDefaultErrorsPreserveExistingFiles(t *testing.T) {
	for _, operation := range []string{"diff", "squash"} {
		t.Run(operation, func(t *testing.T) {
			enterCacheGenerationScratch(t)
			t.Setenv("DATABASE_DRIVER", "pg")
			for _, directory := range []string{"origin", "migrations"} {
				if err := os.Mkdir(directory, 0755); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				"origin/main.luxo":        "model Probe @noTime { value: String = \"" + string([]byte{0xff}) + "\" }",
				"migrations/.state.json":  "{\"models\":{}}\n",
				"migrations/existing.sql": "-- existing migration\n",
			}
			for name, content := range files {
				if err := os.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			if operation == "diff" {
				err = runMigrateDiff(nil, nil)
			} else {
				err = runMigrateSquash(nil, nil)
			}
			if err == nil || !strings.Contains(err.Error(), "compute migration state") || !strings.Contains(err.Error(), "Probe.value") {
				t.Fatal("migration default error was not propagated", err)
			}
			for name, want := range files {
				if got, err := os.ReadFile(name); err != nil || string(got) != want {
					t.Fatal("rejected migration changed an existing file", name, string(got), err)
				}
			}
			entries, err := os.ReadDir("migrations")
			if err != nil || len(entries) != 2 {
				t.Fatal("rejected migration created output", entries, err)
			}
		})
	}
}

func testMigrationCommandsPropagateMetadataSchemaErrors(t *testing.T, fixture *migrationCLIFixture) {
	for _, sample := range []struct {
		name, prefix string
		run          func(*cobra.Command, []string) error
		dry          bool
	}{
		{"dry-run", "dry run:", runMigrateUp, true},
		{"down", "migrate down:", runMigrateDown, false},
		{"status", "", runMigrateStatus, false},
		{"verify", "verify:", runMigrateVerify, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			db := fixture.open(t)
			if sample.name == "verify" {
				writeCoverageFile(t, "origin/account.luxo", verifyOrigin)
			}
			if _, err := pg.Exec(t.Context(), db, "CREATE TABLE _migrations (unexpected bigint); INSERT INTO _migrations VALUES (7)"); err != nil {
				t.Fatal(err)
			}
			before := dryRun
			t.Cleanup(func() { dryRun = before })
			dryRun = sample.dry
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			output, err := captureCLIResponse(t, func() error { return sample.run(cmd, nil) })
			var state interface{ SQLState() string }
			if !errors.As(err, &state) || state.SQLState() != "42703" || !strings.HasPrefix(err.Error(), sample.prefix) || output != "" {
				t.Fatalf("migration metadata failure was not preserved: error=%v output=%q", err, output)
			}
			value, err := pg.QueryScalar[int64](t.Context(), db, "SELECT unexpected FROM _migrations")
			if err != nil || value != 7 {
				t.Fatal("failed migration command modified incompatible metadata", value, err)
			}
		})
	}
}
func TestEncryptedColumnMigrationNeedsOfflineConversion(t *testing.T) {
	enterCacheGenerationScratch(t)
	if err := os.Mkdir("migrations", 0700); err != nil {
		t.Fatal(err)
	}
	op := codegen.DiffOp{Kind: codegen.AlterColumn, Table: "records", Column: "note",
		OldColumn: &codegen.ColumnState{Type: "TEXT", Default: "'legacy-default'"},
		NewColumn: &codegen.ColumnState{Type: "TEXT", Encrypted: true},
	}
	file, err := writeMigrationOutput([]codegen.DiffOp{op}, nil, pgdialect.Dialect{}, migrationOutput{fileName: "adopt.sql"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sql := string(data)
	if strings.Contains(sql, "legacy-default") || strings.Contains(sql, "-- ====== DOWN ======") || !strings.Contains(sql, "luxo migrate encrypt") || !strings.Contains(sql, "-- ====== MANUAL DOWN ======") || !strings.Contains(sql, "before UP") {
		t.Errorf("unsafe migration output: %s", sql)
	}
}
