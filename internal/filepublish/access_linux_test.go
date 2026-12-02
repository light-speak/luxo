package filepublish

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const testACLAttribute = "system.posix_acl_access"

func TestLinuxSyncObservedFilePreservesWriteAuthorization(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("access checks require an unprivileged process")
	}
	root := linuxSaveTestRoot(t)
	if err := root.Chmod("lock", 0200); err != nil {
		t.Fatal(err)
	}
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	changed := errors.New("metadata changed")
	if err := SyncObservedFile(root, "lock", expected, changed); err != nil {
		t.Fatalf("sync write-only file: %v", err)
	}
	if err := root.Chmod("lock", 0400); err != nil {
		t.Fatal(err)
	}
	if err := SyncObservedFile(root, "lock", expected, changed); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("sync read-only file returned %v, want permission denied", err)
	}
}

func TestLinuxVerifiedReadOnlyRequiresReadAuthorization(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("access checks require an unprivileged process")
	}
	root := linuxSaveTestRoot(t)
	if err := root.Chmod("lock", 0200); err != nil {
		t.Fatal(err)
	}
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	file, err := OpenVerifiedExistingReadOnly(root, "lock", expected)
	if file != nil {
		_ = file.Close()
	}
	if file != nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("verified read-only open = %v, %v; want permission denied", file, err)
	}
}

func TestLinuxVerifiedReadOnlyAvoidsFileInfoAllocation(t *testing.T) {
	root := linuxSaveTestRoot(t)
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	stock := testing.AllocsPerRun(40, func() {
		file, _, err := OpenExistingReadOnly(root, "lock", expected)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	})
	verified := testing.AllocsPerRun(40, func() {
		file, err := OpenVerifiedExistingReadOnly(root, "lock", expected)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if verified >= stock {
		t.Fatalf("verified read-only allocated %g objects, stock allocated %g", verified, stock)
	}
}

func TestLinuxSyncTargetMetadataDoesNotAllocateFileInfo(t *testing.T) {
	root := linuxSaveTestRoot(t)
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	file, err := openExistingFile(root, "lock", expected)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if n := testing.AllocsPerRun(100, func() {
		same, err := syncTargetMetadataMatches(root, "lock", file, expected)
		if !same || err != nil {
			t.Fatalf("expected the current file metadata: %t, %v", same, err)
		}
	}); n != 0 {
		t.Fatalf("current metadata check made %g allocations", n)
	}
	if err := file.Chmod(expected.Mode() | os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if same, err := syncTargetMetadataMatches(root, "lock", file, expected); same || err != nil {
		t.Fatalf("sticky bit change returned %t, %v", same, err)
	}
}

func TestLinuxReadAbsentACLHasNoNameAllocation(t *testing.T) {
	root := linuxSaveTestRoot(t)
	file, err := root.Open("lock")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	fd := int(file.Fd())
	if err := unix.Fremovexattr(fd, testACLAttribute); err != nil && !errors.Is(err, unix.ENODATA) {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(100, func() {
		value, unsupported, err := readLinuxACL(fd)
		if value != nil || unsupported || err != nil {
			t.Fatalf("absent ACL = %x, unsupported %v, error %v", value, unsupported, err)
		}
	}); n != 0 {
		t.Fatalf("reading an absent ACL allocated %g times, want zero", n)
	}
	runtime.KeepAlive(file)
}

func TestLinuxFixedACLSyscallsPreserveBadDescriptorErrors(t *testing.T) {
	if _, unsupported, err := readLinuxACL(-1); unsupported || !errors.Is(err, unix.EBADF) {
		t.Errorf("reading ACL with a bad descriptor = %v", err)
	}
	for _, acl := range [][]byte{nil, {1}} {
		access := linuxAccess{acl: acl}
		if err := access.restorePermissions(-1); !errors.Is(err, unix.EBADF) {
			t.Errorf("restoring ACL %x with a bad descriptor = %v", acl, err)
		}
	}
}

func TestLinuxUnsupportedSourceRejectsAnACLSupportingStage(t *testing.T) {
	root := linuxSaveTestRoot(t)
	file, err := root.Open("lock")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	original, err := readLinuxAccess(int(file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if original.aclUnsupported {
		t.Skip("requires a filesystem with ACL support")
	}
	unsupported := original
	unsupported.acl, unsupported.aclUnsupported = nil, true
	path, err := stageWithAccess(root, ".", []byte("updated"), stageAccess{verify: unsupported.restore})
	if path != "" || err == nil || !strings.Contains(err.Error(), "staged file supports access ACLs") {
		t.Fatalf("staged access with mismatched capability: %q, %v", path, err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 || entries[0].Name() != "lock" {
		t.Fatalf("failed stage left a new file: %v, %v", entries, err)
	}
}

func TestLinuxSaveRejectsReplacementBetweenObservationAndOpen(t *testing.T) {
	root := linuxSaveTestRoot(t)
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("lock", "earlier"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("lock", []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	previous, err := openExistingFile(root, "lock", expected)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	// A closed root makes staging fail. The opened inode mismatch must win.
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	err = replaceExisting(root, "lock", []byte("new"), previous, expected)
	var pathError *os.PathError
	if !errors.As(err, &pathError) || pathError.Op != "publish" || pathError.Path != filepath.Join(root.Name(), "lock") {
		t.Fatalf("changed source returned %v", err)
	}
	if err := previous.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("rejected source handle remains open: %v", err)
	}
	for name, want := range map[string]string{"earlier": "old", "lock": "replacement"} {
		if got, err := os.ReadFile(filepath.Join(root.Name(), name)); err != nil || string(got) != want {
			t.Fatalf("file %q = %q, %v, want %q", name, got, err, want)
		}
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 2 {
		t.Fatalf("replacement failure left staged output: %v, %v", entries, err)
	}
}

func TestLinuxSaveUsesAccessFromOpenedInode(t *testing.T) {
	root := linuxSaveTestRoot(t)
	previous, expected, _, err := openTarget(root, "lock", nil)
	if err != nil || previous == nil {
		t.Fatalf("open source = %v, %v", previous, err)
	}
	defer previous.Close()
	if expected.Mode().Perm() != 0600 {
		t.Fatalf("initial mode = %o", expected.Mode().Perm())
	}
	if err := previous.Chmod(0640); err != nil {
		t.Fatal(err)
	}
	if got, err := previous.Stat(); err != nil || got.Mode().Perm() != 0640 || !os.SameFile(got, expected) {
		t.Fatalf("access change did not affect the observed inode: %v, %v", got, err)
	}
	if err := replaceExisting(root, "lock", []byte("new"), previous, expected); err != nil {
		t.Fatal(err)
	}
	if got, err := root.Lstat("lock"); err != nil || got.Mode().Perm() != 0640 || os.SameFile(got, expected) {
		t.Fatalf("replacement did not use the updated mode from the opened inode: %v, %v", got, err)
	}
	if got, err := root.ReadFile("lock"); err != nil || string(got) != "new" {
		t.Fatalf("replacement data = %q, %v", got, err)
	}
}

func TestLinuxSavePreservesSourceStatError(t *testing.T) {
	root := linuxSaveTestRoot(t)
	previous, expected, _, err := openTarget(root, "lock", nil)
	if err != nil || previous == nil {
		t.Fatalf("open source = %v, %v", previous, err)
	}
	if err := previous.Close(); err != nil {
		t.Fatal(err)
	}
	err = replaceExisting(root, "lock", []byte("new"), previous, expected)
	var pathError *os.PathError
	if !errors.Is(err, os.ErrClosed) || !errors.As(err, &pathError) ||
		pathError.Op != "stat" || pathError.Path != previous.Name() {
		t.Fatalf("closed source returned %v", err)
	}
	if got, err := root.ReadFile("lock"); err != nil || string(got) != "old" {
		t.Fatalf("failed replacement changed the original: %q, %v", got, err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 {
		t.Fatalf("source stat failed and left staged output: %v, %v", entries, err)
	}
}

func linuxSaveTestRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestPublicationPathTypeMatchesLinuxLstat(t *testing.T) {
	directory := t.TempDir()
	regular := filepath.Join(directory, "regular")
	if err := os.WriteFile(regular, nil, 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(directory, "missing")
	link := filepath.Join(directory, "link")
	dangling := filepath.Join(directory, "dangling")
	for path, target := range map[string]string{link: "regular", dangling: missing} {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(directory, "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{regular, directory, link, dangling, fifo, missing,
		filepath.Join(missing, "leaf"), regular + "/", missing + "\x00"} {
		observed, err := publicationPathType(path)
		baseline, baselineErr := os.Lstat(path)
		if baselineErr == nil {
			if want := baseline.Mode() & (os.ModeDir | os.ModeSymlink); err != nil || observed != want {
				t.Errorf("path %q: mode=%v, error=%v, want mode=%v", path, observed, err, want)
			}
			continue
		}
		if runtime.GOOS == "linux" && errors.Is(baselineErr, os.ErrNotExist) {
			if observed != 0 || err != unix.ENOENT {
				t.Errorf("missing path %q: mode=%v, error=%v, want bare ENOENT", path, observed, err)
			}
			continue
		}
		var actual, expected *os.PathError
		if observed != 0 || !errors.As(err, &actual) || !errors.As(baselineErr, &expected) ||
			actual.Op != expected.Op || actual.Path != expected.Path || !errors.Is(actual.Err, expected.Err) {
			t.Errorf("path %q: mode=%v, error=%v, want %v", path, observed, err, baselineErr)
		}
	}
}

func TestReplaceMissingParentKeepsOpenPathError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-parent", "lock")
	parent, _ := filepath.Split(path)
	err := Replace(path, nil, 0644)
	var pathError *os.PathError
	if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathError) ||
		pathError.Op != "open" || pathError.Path != parent {
		t.Fatalf("publication without a parent = %v, want open error on %q", err, parent)
	}
}

func TestPublicationReadlinkMatchesLinuxReadlink(t *testing.T) {
	directory := t.TempDir()
	regular := filepath.Join(directory, "regular")
	if err := os.WriteFile(regular, nil, 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(directory, "missing")
	paths := []string{directory, regular, regular + "/", missing, missing + "\x00"}
	for _, size := range []int{1, 127, 128, 129, 255, 256, 513} {
		path := filepath.Join(directory, "link-"+strconv.Itoa(size))
		if err := os.Symlink(strings.Repeat("x", size), path); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	for _, path := range paths {
		got, err := publicationReadlink(path)
		want, baselineErr := os.Readlink(path)
		if got != want {
			t.Fatalf("readlink %q returned %d bytes, want %d", path, len(got), len(want))
		}
		if baselineErr == nil {
			if err != nil {
				t.Fatalf("readlink %q = %v", path, err)
			}
			continue
		}
		var actual, expected *os.PathError
		if !errors.As(err, &actual) || !errors.As(baselineErr, &expected) ||
			actual.Op != expected.Op || actual.Path != expected.Path || !errors.Is(actual.Err, expected.Err) {
			t.Fatalf("readlink %q = %v, want %v", path, err, baselineErr)
		}
	}
}

func TestReplacePreservesSymlinkAtReadlinkBufferBoundary(t *testing.T) {
	directory := t.TempDir()
	targetName := strings.Repeat("x", 128)
	target, link := filepath.Join(directory, targetName), filepath.Join(directory, "link")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetName, link); err != nil {
		t.Fatal(err)
	}
	if err := Replace(link, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(link); err != nil || got != targetName {
		t.Fatalf("published link = %q, %v, want %q", got, err, targetName)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "new" {
		t.Fatalf("published target = %q, %v", got, err)
	}
}

func TestReplacePreservesLinuxNamedACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "published")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	setLinuxTestACL(t, path, testACLAttribute)
	wantACL := getLinuxTestACL(t, path)
	wantInfo := linuxTestStat(t, path)
	if err := Replace(path, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	gotACL := getLinuxTestACL(t, path)
	if len(wantACL) == 0 || !bytes.Equal(wantACL, gotACL) {
		t.Errorf("ACL after replacement = %x, want %x", gotACL, wantACL)
	}
	gotInfo := linuxTestStat(t, path)
	if gotInfo.Mode != wantInfo.Mode || gotInfo.Uid != wantInfo.Uid || gotInfo.Gid != wantInfo.Gid {
		t.Errorf("stat after replacement = mode %o owner %d:%d, want %o %d:%d", gotInfo.Mode, gotInfo.Uid, gotInfo.Gid, wantInfo.Mode, wantInfo.Uid, wantInfo.Gid)
	}
}

func TestStageReplacementPreservesLinuxNamedACL(t *testing.T) {
	root := linuxSaveTestRoot(t)
	source := filepath.Join(root.Name(), "lock")
	setLinuxTestACL(t, source, testACLAttribute)
	wantInfo, wantACL := linuxTestStat(t, source), getLinuxTestACL(t, source)
	if len(wantACL) == 0 {
		t.Fatal("source has no named ACL")
	}
	previous, err := root.OpenFile("lock", openExistingFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	staged, err := StageReplacement(root, ".", []byte("new"), previous)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Remove(staged)
	if data, err := root.ReadFile(staged); err != nil || string(data) != "new" {
		t.Fatalf("staged file = %q, %v", data, err)
	}
	stagedPath := filepath.Join(root.Name(), staged)
	gotInfo := linuxTestStat(t, stagedPath)
	if gotInfo.Mode != wantInfo.Mode || gotInfo.Uid != wantInfo.Uid || gotInfo.Gid != wantInfo.Gid || gotInfo.Ino == wantInfo.Ino {
		t.Fatalf("staged metadata = %o %d:%d inode %d, want %o %d:%d on a new inode",
			gotInfo.Mode, gotInfo.Uid, gotInfo.Gid, gotInfo.Ino, wantInfo.Mode, wantInfo.Uid, wantInfo.Gid)
	}
	if acl := getLinuxTestACL(t, stagedPath); !bytes.Equal(acl, wantACL) {
		t.Fatalf("staged ACL = %x, want %x", acl, wantACL)
	}
	if data, err := root.ReadFile("lock"); err != nil || string(data) != "old" {
		t.Fatalf("source changed after staging: %q, %v", data, err)
	}
	if info := linuxTestStat(t, source); info.Dev != wantInfo.Dev || info.Ino != wantInfo.Ino ||
		info.Mode != wantInfo.Mode || info.Uid != wantInfo.Uid || info.Gid != wantInfo.Gid ||
		!bytes.Equal(getLinuxTestACL(t, source), wantACL) {
		t.Fatal("staging changed the source inode or its access metadata")
	}
}

func TestReplacePreservesLinuxAbsentACLUnderInheritance(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "published")
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	setLinuxTestACL(t, dir, "system.posix_acl_default")
	witness := filepath.Join(dir, "new")
	if err := os.WriteFile(witness, nil, 0640); err != nil {
		t.Fatal(err)
	}
	witnessACL := getLinuxTestACL(t, witness)
	if len(witnessACL) == 0 {
		t.Fatal("new sibling did not inherit the expected ACL")
	}
	if acl := getLinuxTestACL(t, path); len(acl) != 0 {
		t.Fatalf("old file had an inherited ACL: %x", acl)
	}
	if err := Replace(path, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if acl := getLinuxTestACL(t, path); len(acl) != 0 {
		t.Errorf("replacement added an inherited ACL: %x", acl)
	}
	firstPublication := filepath.Join(dir, "first-publication")
	if err := Replace(firstPublication, []byte("new"), 0640); err != nil {
		t.Fatal(err)
	}
	if acl := getLinuxTestACL(t, firstPublication); !bytes.Equal(acl, witnessACL) {
		t.Errorf("first publication inherited ACL = %x, want %x", acl, witnessACL)
	}
}

func TestReplacePreservesLinuxSupplementaryGroup(t *testing.T) {
	groups, err := unix.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "published")
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	before := linuxTestStat(t, path)
	for _, group := range groups {
		if uint32(group) == before.Gid {
			continue
		}
		if err := os.Chown(path, -1, group); err != nil {
			t.Fatal(err)
		}
		if err := Replace(path, []byte("new"), 0644); err != nil {
			t.Fatal(err)
		}
		after := linuxTestStat(t, path)
		if int(after.Gid) != group || after.Uid != before.Uid || after.Mode != before.Mode {
			t.Errorf("replacement credentials = owner %d:%d mode %o, want %d:%d mode %o", after.Uid, after.Gid, after.Mode, before.Uid, group, before.Mode)
		}
		return
	}
	t.Skip("test user has no distinct supplementary group")
}

func TestLinuxStageRejectsInvalidAccessSources(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	if path, err := StageReplacement(root, ".", []byte("new"), directory); path != "" || err == nil {
		t.Errorf("stage with a directory as access source = %q, %v", path, err)
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if path, err := StageReplacement(root, ".", []byte("new"), directory); path != "" || !errors.Is(err, unix.EBADF) {
		t.Errorf("stage with a closed access source = %q, %v", path, err)
	}
	if err := (linuxAccess{}).restore(directory); !errors.Is(err, unix.EBADF) {
		t.Errorf("restore access on a closed file = %v", err)
	}
	if acl, unsupported, err := readLinuxACL(-1); acl != nil || unsupported || !errors.Is(err, unix.EBADF) {
		t.Errorf("read ACL on a closed descriptor = %x, %v", acl, err)
	}
	entries, err := os.ReadDir(root.Name())
	if err != nil || len(entries) != 0 {
		t.Fatalf("failure left staged output: %v, %v", entries, err)
	}
}

func TestLinuxMetadataRejectsPathOnlyDescriptor(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	path := filepath.Join(root.Name(), "original")
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var before unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		t.Fatalf("path descriptor must permit stat: %v", err)
	}
	var pathError *os.PathError
	staged, err := StageReplacement(root, ".", []byte("new"), file)
	if staged != "" || !errors.Is(err, unix.EBADF) || !errors.As(err, &pathError) || pathError.Op != "read access metadata" {
		t.Fatalf("path-only access source = %q, %v", staged, err)
	}
	access := linuxAccess{mode: before.Mode & 0777, uid: before.Uid, gid: before.Gid}
	pathError = nil
	if err := access.restore(file); !errors.Is(err, unix.EBADF) || !errors.As(err, &pathError) || pathError.Op != "preserve access metadata" {
		t.Fatalf("path-only metadata target = %v", err)
	}
	if got := linuxTestStat(t, path); got.Mode != before.Mode || got.Uid != before.Uid || got.Gid != before.Gid {
		t.Error("rejected descriptor changed original access")
	}
	if data, err := root.ReadFile("original"); err != nil || string(data) != "old" {
		t.Fatalf("rejected descriptor changed contents: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 || entries[0].Name() != "original" {
		t.Fatalf("rejected descriptor left staged output: %v, %v", entries, err)
	}
}

func TestLinuxRestoreRejectsInconsistentAccessSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	setLinuxTestACL(t, path, testACLAttribute)
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	access, err := readLinuxAccess(int(file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if err := access.restore(file); err != nil {
		t.Fatalf("consistent metadata must restore: %v", err)
	}
	before := linuxTestStat(t, path)
	// Stat and ACL capture can observe different generations during a change.
	// Retain a valid ACL but disagree with its owner execute permission.
	access.mode ^= 0100
	var pathError *os.PathError
	err = access.restore(file)
	if !errors.As(err, &pathError) || pathError.Op != "preserve access metadata" || pathError.Err.Error() != "staged file access metadata differs from the original" {
		t.Fatalf("inconsistent metadata was accepted: %v", err)
	}
	if got := linuxTestStat(t, path); got.Mode != before.Mode || got.Uid != before.Uid || got.Gid != before.Gid {
		t.Error("failed verification changed original access")
	}
	if got := getLinuxTestACL(t, path); !bytes.Equal(got, access.acl) {
		t.Fatalf("failed verification changed original ACL: %x, want %x", got, access.acl)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
		t.Fatalf("failed verification changed original contents: %q, %v", data, err)
	}
}

func TestLinuxRestoreRejectsInvalidACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	setLinuxTestACL(t, path, testACLAttribute)
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	before := getLinuxTestACL(t, path)
	if len(before) < 4 {
		t.Fatal("fixture has no ACL header")
	}
	info := linuxTestStat(t, path)
	invalid := linuxAccess{mode: info.Mode & 0777, uid: info.Uid, gid: info.Gid, acl: before[:len(before)-1]}
	if err := invalid.restore(file); !errors.Is(err, unix.EINVAL) {
		t.Fatalf("restore invalid ACL = %v, want EINVAL", err)
	}
	if got := getLinuxTestACL(t, path); !bytes.Equal(got, before) {
		t.Errorf("invalid ACL changed the original: %x != %x", got, before)
	}
	if got := linuxTestStat(t, path); got.Mode != info.Mode || got.Uid != info.Uid || got.Gid != info.Gid {
		t.Error("invalid ACL changed the original permissions or ownership")
	}
}

func TestLinuxRestoreRejectsUnavailableOwner(t *testing.T) {
	if unix.Geteuid() == 0 {
		t.Skip("test needs a non-root user")
	}
	path := filepath.Join(t.TempDir(), "original")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	before := linuxTestStat(t, path)
	access := linuxAccess{mode: 0600, uid: 0, gid: before.Gid}
	if err := access.restore(file); !errors.Is(err, unix.EPERM) {
		t.Fatalf("restore unavailable owner = %v, want EPERM", err)
	}
	if got := linuxTestStat(t, path); got.Uid != before.Uid || got.Gid != before.Gid || got.Mode != before.Mode {
		t.Error("failed chown changed file access")
	}
}

func TestLinuxReplaceRejectsUnwritableDirectory(t *testing.T) {
	if unix.Geteuid() == 0 {
		t.Skip("test needs a non-root user")
	}
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	for _, path := range []string{existing, filepath.Join(dir, "new")} {
		if err := Replace(path, []byte("new"), 0600); !errors.Is(err, unix.EACCES) {
			t.Errorf("Replace(%q) = %v, want EACCES", path, err)
		}
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "old" {
		t.Fatalf("failed replace changed existing file: %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "existing" {
		t.Fatalf("failed replace left staged output: %v, %v", entries, err)
	}
}

func setLinuxTestACL(t *testing.T, path, attribute string) {
	t.Helper()
	// Linux POSIX ACL xattr version 2, with one named group and matching mask.
	value := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag   uint16
		perm  uint16
		group uint32
	}{
		{0x01, 6, ^uint32(0)}, {0x04, 0, ^uint32(0)}, {0x08, 4, 65534},
		{0x10, 4, ^uint32(0)}, {0x20, 0, ^uint32(0)},
	} {
		value = binary.LittleEndian.AppendUint16(value, entry.tag)
		value = binary.LittleEndian.AppendUint16(value, entry.perm)
		value = binary.LittleEndian.AppendUint32(value, entry.group)
	}
	if err := unix.Setxattr(path, attribute, value, 0); err != nil {
		t.Fatalf("set POSIX ACL fixture: %v", err)
	}
}

func getLinuxTestACL(t *testing.T, path string) []byte {
	t.Helper()
	value := make([]byte, 1024)
	n, err := unix.Getxattr(path, testACLAttribute, value)
	if errors.Is(err, unix.ENODATA) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return value[:n]
}

func linuxTestStat(t *testing.T, path string) unix.Stat_t {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return stat
}

func TestStageObservedReplacementUsesFreshLinuxAccess(t *testing.T) {
	root := linuxSaveTestRoot(t)
	if err := root.Mkdir("private", 0700); err != nil {
		t.Fatal(err)
	}
	expected, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Name(), "lock")
	setLinuxTestACL(t, path, testACLAttribute)
	wantInfo, wantACL := linuxTestStat(t, path), getLinuxTestACL(t, path)
	if len(wantACL) == 0 || wantInfo.Mode&0777 == uint32(expected.Mode().Perm()) {
		t.Fatal("fixture must change source access after the original observation")
	}
	staged, err := StageObservedReplacement(root, "private", "lock", []byte("new"), expected)
	if err != nil {
		t.Fatal(err)
	}
	stagedPath := filepath.Join(root.Name(), staged)
	gotInfo := linuxTestStat(t, stagedPath)
	if filepath.Dir(staged) != "private" || gotInfo.Mode != wantInfo.Mode || gotInfo.Uid != wantInfo.Uid || gotInfo.Gid != wantInfo.Gid || gotInfo.Ino == wantInfo.Ino {
		t.Fatalf("staged metadata = %+v, want a private distinct inode with %+v", gotInfo, wantInfo)
	}
	if gotACL := getLinuxTestACL(t, stagedPath); !bytes.Equal(gotACL, wantACL) {
		t.Fatalf("staged ACL = %x, want %x", gotACL, wantACL)
	}
	if data, err := root.ReadFile("lock"); err != nil || string(data) != "old" {
		t.Fatalf("source contents = %q, %v", data, err)
	}
	if gotInfo := linuxTestStat(t, path); gotInfo.Dev != wantInfo.Dev || gotInfo.Ino != wantInfo.Ino || gotInfo.Mode != wantInfo.Mode || gotInfo.Uid != wantInfo.Uid || gotInfo.Gid != wantInfo.Gid || !bytes.Equal(getLinuxTestACL(t, path), wantACL) {
		t.Fatal("staging changed the source inode or access")
	}
}
