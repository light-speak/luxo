package filepublish

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func TestDarwinACLLoadMissingLibrary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-luxo-lib.dylib")
	called := false
	api, err := loadDarwinACLFrom(path, func(library uintptr, symbol string) (uintptr, error) {
		called = true
		return purego.Dlsym(library, symbol)
	}, purego.Dlclose)
	if api != nil || err == nil || !strings.Contains(err.Error(), path) || called {
		t.Fatalf("missing native library returned %v, %v, resolved symbol %t", api, err, called)
	}
}

func TestDarwinACLLoadFailureClosesPartialLibrary(t *testing.T) {
	const missingSymbol = "luxo_filepublish_missing_acl_test"
	var resolved, closed uintptr
	var calls int
	api, err := loadDarwinACLFrom(darwinSystemLibrary, func(library uintptr, symbol string) (uintptr, error) {
		resolved = library
		calls++
		if symbol == "filesec_init" {
			symbol = missingSymbol
		}
		return purego.Dlsym(library, symbol)
	}, func(library uintptr) error {
		closed = library
		return purego.Dlclose(library)
	})
	if api != nil || err == nil || !strings.Contains(err.Error(), missingSymbol) {
		t.Fatalf("incomplete native library returned %v, %v", api, err)
	}
	if calls < 2 || resolved == 0 || closed != resolved {
		t.Fatalf("cleanup after %d resolutions closed %x, want %x", calls, closed, resolved)
	}
}

func TestDarwinReplaceExistingRejectsChangedPathAndCleansStage(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "removed"
		if replace {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			root := openDarwinTestRoot(t)
			writeDarwinAccessFixture(t, filepath.Join(root.Name(), "lock"))
			previous, info, _, err := openTarget(root, "lock", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer previous.Close()
			if err := root.Rename("lock", "original"); err != nil {
				t.Fatal(err)
			}
			if replace {
				if err := root.WriteFile("lock", []byte("different"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = replaceExisting(root, "lock", []byte("new"), previous, info)
			if replace {
				if err == nil || !strings.Contains(err.Error(), "destination changed") {
					t.Fatalf("changed destination published: %v", err)
				}
				if data, err := root.ReadFile("lock"); err != nil || string(data) != "different" {
					t.Fatalf("replacement changed: %q, %v", data, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("removed destination = %v", err)
			}
			if data, err := root.ReadFile("original"); err != nil || string(data) != "old" {
				t.Fatalf("original changed: %q, %v", data, err)
			}
			assertNoDarwinStages(t, root)
		})
	}
}

func TestDarwinReplaceExistingClosesSourceAfterStageFailure(t *testing.T) {
	root := openDarwinTestRoot(t)
	writeDarwinAccessFixture(t, filepath.Join(root.Name(), "lock"))
	previous, info, _, err := openTarget(root, "lock", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := replaceExisting(root, "lock", []byte("new"), previous, info); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stage with closed root = %v", err)
	}
	if _, err := previous.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("failed publication left metadata source open: %v", err)
	}
}

func TestDarwinReplaceRejectsSpecialFilesAndReadOnlyTarget(t *testing.T) {
	root := openDarwinTestRoot(t)
	regular := filepath.Join(root.Name(), "plain")
	writeDarwinAccessFixture(t, regular)
	if err := Replace(filepath.Join(regular, "child"), nil, 0644); !errors.Is(err, unix.ENOTDIR) {
		t.Errorf("non-directory parent = %v", err)
	}
	fifo := filepath.Join(root.Name(), "pipe")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := unix.Open(fifo, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(reader)
	if err := Replace(fifo, nil, 0644); err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Errorf("FIFO replacement = %v", err)
	}
	if err := os.Chmod(regular, 0400); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := Replace(regular, nil, 0644); !errors.Is(err, os.ErrPermission) {
			t.Errorf("read-only replacement = %v", err)
		}
	}
	assertNoDarwinStages(t, root)
}

func TestDarwinFirstPublicationSurfacesDirectoryPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write in an otherwise read-only directory")
	}
	root := openDarwinTestRoot(t)
	if err := os.Chmod(root.Name(), 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(root.Name(), 0700); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(root.Name(), "new")
	if err := Replace(path, []byte("new"), 0644); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("first publication in read-only parent = %v", err)
	}
	if _, err := root.Lstat("new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed first publication created a target: %v", err)
	}
	assertNoDarwinStages(t, root)
}

func TestDarwinStageCleansUpAfterUnpreservableOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can assign the requested owner")
	}
	root := openDarwinTestRoot(t)
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	path, err := stageWithAccess(root, ".", []byte("new"), stageAccess{
		create: api.createStage,
		verify: func(file *os.File) error {
			original, err := api.readAccess(file)
			if err != nil {
				return err
			}
			original.uid = 0
			return api.restoreAccess(file, original)
		},
	})
	if path != "" || !errors.Is(err, unix.EPERM) {
		t.Fatalf("stage for an unassignable owner = %q, %v", path, err)
	}
	assertNoDarwinStages(t, root)
}

func TestDarwinMetadataRejectsNativeDescriptorErrors(t *testing.T) {
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.readACL(-1); !errors.Is(err, unix.EBADF) {
		t.Errorf("get ACL on invalid descriptor = %v", err)
	}
	if err := api.applyACL(-1, 0640, nil); !errors.Is(err, unix.EBADF) {
		t.Errorf("set ACL on invalid descriptor = %v", err)
	}
	root := openDarwinTestRoot(t)
	file, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	if path, err := StageReplacement(root, ".", []byte("new"), file); path != "" || err == nil {
		t.Errorf("stage with directory as access source = %q, %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	path, staged, err := writeObservedReplacementStage(root, ".", ".", []byte("new"), file, nil)
	if path != "" || staged != nil || !errors.Is(err, unix.EBADF) {
		t.Fatalf("write stage with closed metadata source = %q, %v, %v", path, staged, err)
	}
	if err := api.restoreAccess(file, darwinAccess{}); !errors.Is(err, unix.EBADF) {
		t.Errorf("restore access on closed file = %v", err)
	}
	if err := api.validateStageProtection(file); !errors.Is(err, unix.EBADF) {
		t.Errorf("verify access on closed file = %v", err)
	}
	if err := validateDarwinStage(root, ".", file); !errors.Is(err, os.ErrClosed) {
		t.Errorf("validate identity on closed file = %v", err)
	}
	if err := discardDarwinStage(file, "closed"); !errors.Is(err, unix.EBADF) {
		t.Errorf("discard closed stage = %v", err)
	}
	assertNoDarwinStages(t, root)
}

func TestDarwinACLDistinguishesMissingACLFromNativeTimeout(t *testing.T) {
	nativeErr := lockDarwinTestErrno(t)
	fail := int32(unix.ENOENT)
	api := darwinACLAPI{getACL: purego.NewCallback(func(int32, int32) uintptr {
		*nativeErr = fail
		return 0
	})}
	if got, err := api.readACL(0); got != nil || err != nil {
		t.Fatalf("missing ACL = %v, %v", got, err)
	}
	fail = int32(unix.ETIMEDOUT)
	if got, err := api.readACL(0); got != nil || !errors.Is(err, unix.ETIMEDOUT) {
		t.Fatalf("timed out ACL read = %v, %v", got, err)
	}
	fail = 0
	if got, err := api.readACL(0); got != nil || !errors.Is(err, unix.EIO) {
		t.Fatalf("failed ACL read without errno = %v, %v", got, err)
	}
}

func TestDarwinRestoreRequiresReadableAndMatchingAccess(t *testing.T) {
	root := openDarwinTestRoot(t)
	writeDarwinAccessFixture(t, filepath.Join(root.Name(), "original"))
	file, err := root.OpenFile("original", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	base, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	before, err := base.readAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	nativeErr := lockDarwinTestErrno(t)
	unreadable := *base
	unreadable.getACL = purego.NewCallback(func(int32, int32) uintptr {
		*nativeErr = int32(unix.ETIMEDOUT)
		return 0
	})
	if _, err := unreadable.readAccess(file); !errors.Is(err, unix.ETIMEDOUT) {
		t.Fatalf("read ACL metadata = %v", err)
	}
	if err := unreadable.restoreAccess(file, before); !errors.Is(err, unix.ETIMEDOUT) {
		t.Fatalf("restore with unreadable resulting ACL = %v", err)
	}
	unchanged := *base
	unchanged.chmod = purego.NewCallback(func(int32, uintptr) int32 { return 0 })
	wanted := before
	wanted.mode ^= 0040
	if err := unchanged.restoreAccess(file, wanted); err == nil || !strings.Contains(err.Error(), "access metadata differs") {
		t.Fatalf("restore without applying the new permissions = %v", err)
	}
	if after, err := base.readAccess(file); err != nil || !before.equal(after) {
		t.Fatalf("original permissions changed: %o, %v", after.mode, err)
	}
}

func TestDarwinACLRejectsInvalidNativeSizeAndCopy(t *testing.T) {
	nativeErr := lockDarwinTestErrno(t)
	var size, copied int64
	var sizeErr, copyErr unix.Errno
	var copies, frees int
	// Only the callbacks below see this opaque fixture handle.
	const testACL = 42
	api := darwinACLAPI{
		getACL: purego.NewCallback(func(int32, int32) uintptr { return testACL }),
		aclSize: purego.NewCallback(func(uintptr) int64 {
			*nativeErr = int32(sizeErr)
			return size
		}),
		encodeACL: purego.NewCallback(func(uintptr, uintptr, uintptr) int64 {
			copies++
			*nativeErr = int32(copyErr)
			return copied
		}),
		freeACL: purego.NewCallback(func(handle uintptr) int32 {
			if handle == testACL {
				frees++
			}
			return 0
		}),
	}
	for _, sample := range []struct {
		name             string
		size, copied     int64
		sizeErr, copyErr unix.Errno
		want             error
		wantCopies       int
	}{
		{"size error", -1, 0, unix.ERANGE, 0, unix.ERANGE, 0},
		{"zero size", 0, 0, unix.ETIMEDOUT, 0, unix.EIO, 0},
		{"copy error", 8, -1, 0, unix.EACCES, unix.EACCES, 1},
		{"short copy", 8, 7, 0, unix.ETIMEDOUT, unix.EIO, 1},
	} {
		size, copied = sample.size, sample.copied
		sizeErr, copyErr = sample.sizeErr, sample.copyErr
		copies, frees = 0, 0
		if got, err := api.readACL(0); got != nil || !errors.Is(err, sample.want) {
			t.Errorf("%s: read ACL = %v, %v, want %v", sample.name, got, err, sample.want)
		}
		if copies != sample.wantCopies || frees != 1 {
			t.Errorf("%s: copy=%d free=%d, want %d and 1", sample.name, copies, frees, sample.wantCopies)
		}
	}
}

func TestDarwinProtectedStagePropagatesNativeErrors(t *testing.T) {
	root := openDarwinTestRoot(t)
	base, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	if file, err := base.createStage(root, "missing/stage"); file != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("create under a missing stage directory = %v, %v", file, err)
	}
	nativeErr := lockDarwinTestErrno(t)
	api := *base
	var failedProperty int32
	var propertyError unix.Errno
	var openCalls int
	// Successful property calls are simulated. The open callback always fails
	// before any file can be created with that synthetic configuration.
	api.property = purego.NewCallback(func(_ uintptr, property int32, _ uintptr) int32 {
		if property == failedProperty {
			*nativeErr = int32(propertyError)
			return -1
		}
		return 0
	})
	api.open = purego.NewCallback(func(uintptr, int32, uintptr) int32 {
		openCalls++
		*nativeErr = int32(unix.EACCES)
		return -1
	})
	for _, sample := range []struct {
		name     string
		property int32
		want     unix.Errno
		wantOpen int
	}{
		{"mode", darwinFileSecMode, unix.EPERM, 0},
		{"ACL", darwinFileSecACL, unix.EOPNOTSUPP, 0},
		{"open", 0, unix.EACCES, 1},
	} {
		failedProperty, propertyError, openCalls = sample.property, sample.want, 0
		path, err := stageWithAccess(root, ".", []byte("new"), stageAccess{create: api.createStage})
		if path != "" || !errors.Is(err, sample.want) || openCalls != sample.wantOpen {
			t.Errorf("%s: stage = %q, %v, open=%d, want %v and open=%d", sample.name, path, err, openCalls, sample.want, sample.wantOpen)
		}
		assertNoDarwinStages(t, root)
	}
}

func TestDarwinProtectedStageDiscardsUnexpectedPermissions(t *testing.T) {
	root := openDarwinTestRoot(t)
	base, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	api := *base
	nativeErr := lockDarwinTestErrno(t)
	const name = ".luxo-stage-mode"
	path := filepath.Join(root.Name(), name)
	api.open = purego.NewCallback(func(uintptr, int32, uintptr) int32 {
		fd, err := unix.Open(path, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
		if err != nil {
			*nativeErr = int32(unix.EIO)
			return -1
		}
		return int32(fd)
	})
	file, err := api.createStage(root, name)
	if file != nil {
		file.Close()
	}
	if file != nil || err == nil || !strings.Contains(err.Error(), "staged file inherited access") {
		t.Fatalf("create stage with unexpected permissions = %v, %v", file, err)
	}
	assertNoDarwinStages(t, root)
}

func TestDarwinRestoreRejectsMalformedNativeACLWithoutChangingFile(t *testing.T) {
	root := openDarwinTestRoot(t)
	path := filepath.Join(root.Name(), "original")
	writeDarwinAccessFixture(t, path)
	setDarwinTestACL(t, path, "everyone deny execute")
	before := darwinTestAccess(t, path)
	if len(before.acl) < 4 {
		t.Fatal("fixture has no encoded ACL header")
	}
	bad := before
	bad.mode = 0600
	bad.acl = bytes.Clone(before.acl)
	clear(bad.acl[:4])

	file, err := root.OpenFile("original", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := api.restoreAccess(file, bad); !errors.Is(err, unix.EINVAL) {
		t.Fatalf("restore malformed native ACL = %v, want EINVAL", err)
	}
	if current := darwinTestAccess(t, path); !before.equal(current) {
		t.Error("failed ACL decoding changed file access")
	}
	if contents, err := root.ReadFile("original"); err != nil || string(contents) != "old" {
		t.Errorf("failed ACL decoding changed contents: %q, %v", contents, err)
	}
}

func lockDarwinTestErrno(t *testing.T) *int32 {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	library, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := purego.Dlclose(library); err != nil {
			t.Error(err)
		}
	})
	symbol, err := purego.Dlsym(library, "__error")
	if err != nil {
		t.Fatal(err)
	}
	var errno func() *int32
	purego.RegisterFunc(&errno, symbol)
	return errno()
}

func TestDarwinDiscardRenamedStageDoesNotRemoveIt(t *testing.T) {
	root := openDarwinTestRoot(t)
	staged, err := root.OpenFile("stage", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	if err := validateDarwinStage(root, "missing", staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validate stage at missing path = %v", err)
	}
	if err := root.Rename("stage", "moved"); err != nil {
		t.Fatal(err)
	}
	if err := discardDarwinStage(staged, "stage"); err == nil || !strings.Contains(err.Error(), "staged file was renamed") {
		t.Fatalf("discard renamed stage = %v", err)
	}
	if _, err := root.Lstat("moved"); err != nil {
		t.Fatalf("moved file disappeared: %v", err)
	}
}

func TestDarwinApplyPreservedMode(t *testing.T) {
	root := openDarwinTestRoot(t)
	staged, err := Stage(root, ".", []byte("new"), 0640, true)
	if err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat(staged)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0640 {
		t.Fatalf("preserved mode = %o", info.Mode().Perm())
	}
}

func openDarwinTestRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func assertNoDarwinStages(t *testing.T, root *os.Root) {
	t.Helper()
	entries, err := os.ReadDir(root.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".luxo-stage-") {
			t.Fatalf("failed publication left staging file %s", entry.Name())
		}
	}
}
