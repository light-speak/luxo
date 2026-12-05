//go:build darwin || linux

package filepublish

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOpenDirectoryRequiresKernelDirectoryType(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("file", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	directory, err := OpenDirectory(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	info, statErr := directory.Stat()
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if statErr != nil || !info.IsDir() {
		t.Fatalf("root directory handle = %v, %v", info, statErr)
	}
	file, err := OpenDirectory(root, "file")
	if file != nil {
		_ = file.Close()
	}
	if file != nil || !errors.Is(err, unix.ENOTDIR) {
		t.Fatalf("opening a regular file as a directory = %v, %v; want ENOTDIR", file, err)
	}
	if data, err := root.ReadFile("file"); err != nil || string(data) != "old" {
		t.Fatalf("directory check changed the regular file: %q, %v", data, err)
	}
}

func TestReplacePreservesSymlinkAndKernelParentResolution(t *testing.T) {
	for _, name := range []string{"relative with a linked parent", "absolute"} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			store := filepath.Join(directory, "store")
			child := filepath.Join(store, "child")
			if err := os.MkdirAll(child, 0700); err != nil {
				t.Fatal(err)
			}
			actual := filepath.Join(store, "lock")
			untouched := filepath.Join(directory, "lock")
			for path, content := range map[string]string{actual: "old", untouched: "keep"} {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			target := actual
			if name == "relative with a linked parent" {
				if err := os.Symlink(child, filepath.Join(directory, "jump")); err != nil {
					t.Fatal(err)
				}
				target = "jump/../lock"
			}
			link := filepath.Join(directory, "published")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			if err := Replace(link, []byte("new"), 0644); err != nil {
				t.Fatal(err)
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Fatalf("published link = %q, %v, want %q", got, err, target)
			}
			for path, want := range map[string]string{actual: "new", untouched: "keep"} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Fatalf("%s = %q, %v, want %q", path, got, err, want)
				}
			}
			if info, err := os.Stat(actual); err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("replacement did not preserve target permissions: %v, %v", info, err)
			}
		})
	}
}

func TestReplaceRejectsLinkCycleWithoutCreatingAStage(t *testing.T) {
	directory := t.TempDir()
	first, second := filepath.Join(directory, "first"), filepath.Join(directory, "second")
	if err := os.Symlink("second", first); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("first", second); err != nil {
		t.Fatal(err)
	}
	if err := Replace(first, []byte("new"), 0644); !errors.Is(err, unix.ELOOP) {
		t.Fatalf("replace through a link cycle = %v, want ELOOP", err)
	}
	for path, target := range map[string]string{first: "second", second: "first"} {
		if got, err := os.Readlink(path); err != nil || got != target {
			t.Fatalf("link %s = %q, %v, want %q", path, got, err, target)
		}
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 2 {
		t.Fatalf("failed replacement changed the directory: %v, %v", entries, err)
	}
}

func TestReplaceRejectsDirectoryInSearchOnlyParent(t *testing.T) {
	directory := t.TempDir()
	parent := filepath.Join(directory, "parent")
	target := filepath.Join(parent, "target")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0700); err != nil {
			t.Error(err)
		}
	})
	if root, err := os.OpenRoot(parent); err == nil {
		if err := root.Close(); err != nil {
			t.Fatal(err)
		}
		t.Skip("current user can open the search-only parent for reading")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	for _, path := range []string{target, link} {
		if err := os.WriteFile(path, nil, 0644); !errors.Is(err, unix.EISDIR) {
			t.Fatalf("write %s = %v, want reference EISDIR", path, err)
		}
		if err := Replace(path, []byte("new"), 0644); !errors.Is(err, unix.EISDIR) {
			t.Errorf("replace %s = %v, want EISDIR", path, err)
		}
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("directory target was modified: %v, %v", entries, err)
	}
}

func TestResolveTargetReportsLinkRemovedAfterLstat(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("target", link); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveTarget(link, func(path string) (string, error) {
		if path != link {
			t.Fatalf("read unexpected link %q", path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return os.Readlink(path)
	})
	var pathError *os.PathError
	if resolved != "" || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathError) ||
		pathError.Op != "readlink" || pathError.Path != link {
		t.Fatalf("resolution after link removal = %q, %v", resolved, err)
	}
}

func TestResolveTargetRejectsLimitEvenIfOriginalBecomesResolvable(t *testing.T) {
	link := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink("loop", link); err != nil {
		t.Fatal(err)
	}
	reads := 0
	resolved, err := resolveTarget(link, func(path string) (string, error) {
		target, err := os.Readlink(path)
		if err != nil || path != link || target != "loop" {
			t.Fatalf("read loop %q = %q, %v", path, target, err)
		}
		reads++
		if reads == 255 {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return target, nil
	})
	var pathError *os.PathError
	if reads != 255 || resolved != "" || !errors.As(err, &pathError) || pathError.Op != "open" ||
		pathError.Path != link || pathError.Err == nil || pathError.Err.Error() != "too many symbolic links" {
		t.Fatalf("exhausted link resolution after %d reads = %q, %v", reads, resolved, err)
	}
	if data, err := os.ReadFile(link); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement = %q, %v", data, err)
	}
}

func TestReplaceRejectsNonRegularUnixPath(t *testing.T) {
	directory := t.TempDir()
	regular := filepath.Join(directory, "regular")
	if err := os.WriteFile(regular, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(regular, "lock")
	var pathError *os.PathError
	if err := Replace(child, []byte("new"), 0644); !errors.Is(err, unix.ENOTDIR) ||
		!errors.As(err, &pathError) || pathError.Op != "lstat" || pathError.Path != child {
		t.Fatalf("replace through regular file = %v, want lstat ENOTDIR for %s", err, child)
	}
	pipe := filepath.Join(directory, "pipe")
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := unix.Open(pipe, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(reader)
	pathError = nil
	if err := Replace(pipe, []byte("new"), 0644); !errors.As(err, &pathError) || pathError.Op != "open" ||
		pathError.Path != pipe || pathError.Err == nil || pathError.Err.Error() != "destination must be a regular file" {
		t.Fatalf("replace FIFO = %v, want regular-file error for %s", err, pipe)
	}
	if info, err := os.Lstat(pipe); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("FIFO replaced: %v, %v", info, err)
	}
	if data, err := os.ReadFile(regular); err != nil || string(data) != "old" {
		t.Fatalf("regular file = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 2 {
		t.Fatalf("rejected path left stage files: %v, %v", entries, err)
	}
}

func TestOpenExistingKeepsAccessAndNonblockingFlags(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "published"
	if err := root.WriteFile(name, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		open   func(*os.Root, string, os.FileInfo) (*os.File, os.FileInfo, error)
		access int
	}{
		{"write", OpenExisting, unix.O_WRONLY},
		{"read", OpenExistingReadOnly, unix.O_RDONLY},
		{"verified-read", func(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
			file, err := OpenVerifiedExistingReadOnly(root, name, expected)
			if err != nil {
				return nil, nil, err
			}
			return file, expected, nil
		}, unix.O_RDONLY},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, opened, err := tt.open(root, name, info)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if !opened.Mode().IsRegular() || !os.SameFile(opened, info) {
				t.Fatal("opened file does not match the observed regular file")
			}
			connection, err := file.SyscallConn()
			if err != nil {
				t.Fatal(err)
			}
			var flags int
			var flagErr error
			if err := connection.Control(func(fd uintptr) { flags, flagErr = unix.FcntlInt(fd, unix.F_GETFL, 0) }); err != nil {
				t.Fatal(err)
			}
			if flagErr != nil {
				t.Fatal(flagErr)
			}
			const mask = unix.O_ACCMODE | unix.O_NONBLOCK
			want := tt.access | unix.O_NONBLOCK
			if got := flags & mask; got != want {
				t.Fatalf("selected open flags = %#x, want %#x", got, want)
			}
		})
	}
	if data, err := root.ReadFile(name); err != nil || string(data) != "old" {
		t.Fatalf("existing contents = %q, %v", data, err)
	}
}
