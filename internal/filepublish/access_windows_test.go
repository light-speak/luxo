package filepublish

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestReplaceKeepsWindowsLockWhenExistingHandleDeniesReadSharing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "luxo.lock")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = Replace(path, []byte("new"), 0644)
	if closeErr := windows.CloseHandle(handle); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("replacement with unavailable sharing = %v, want a sharing violation", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
		t.Fatalf("rejected replacement left %q, %v", data, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatalf("rejected replacement left temporary files: %v, %v", entries, err)
	}
	if err := Replace(path, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
		t.Fatalf("published file = %q, %v", data, err)
	}
}

func TestReplacePreservesWindowsAccessDescriptor(t *testing.T) {
	for _, name := range []string{"inherited", "protected", "managed-inheritance"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "published")
			if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "protected":
				setWindowsTestDACL(t, path, windows.PROTECTED_DACL_SECURITY_INFORMATION)
			case "managed-inheritance":
				setWindowsTestDACL(t, path, windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
			}
			before := windowsTestAccess(t, path)
			if err := Replace(path, []byte("new"), 0644); err != nil {
				t.Fatal(err)
			}
			after := windowsTestAccess(t, path)
			if name == "managed-inheritance" {
				same, err := equalRegularFileWindowsAccess(before, after)
				if err != nil || !same {
					t.Fatalf("published inherited access differs: %v", err)
				}
			} else if after.sddl != before.sddl {
				t.Error("published security descriptor differs from the original")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
				t.Fatalf("published file = %q, %v", data, err)
			}
		})
	}
}

func setWindowsTestDACL(t *testing.T, path string, inheritance windows.SECURITY_INFORMATION) {
	t.Helper()
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + current.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|inheritance, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func windowsTestAccess(t *testing.T, path string) windowsAccess {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	access, err := readWindowsAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	return access
}

func TestRegularFileWindowsAccessRetainsOwnerAndEnforcement(t *testing.T) {
	descriptor := func(sddl string) windowsAccess {
		t.Helper()
		access, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		return windowsAccess{descriptor: access}
	}
	original := descriptor("O:BAG:BAD:AI(A;ID;FR;;;SY)")
	for _, sample := range []struct {
		name, sddl string
		equal      bool
	}{
		{"propagation-markers", "O:BAG:BAD:AI(A;OICIID;FR;;;SY)", true},
		{"protection", "O:BAG:BAD:PAI(A;ID;FR;;;SY)", false},
		{"inheritance-control", "O:BAG:BAD:(A;ID;FR;;;SY)", false},
		{"inherited-entry", "O:BAG:BAD:AI(A;;FR;;;SY)", false},
		{"inherit-only", "O:BAG:BAD:AI(A;OICIIOID;FR;;;SY)", false},
		{"access-mask", "O:BAG:BAD:AI(A;ID;FA;;;SY)", false},
		{"access-denied", "O:BAG:BAD:AI(D;ID;FR;;;SY)", false},
		{"principal", "O:BAG:BAD:AI(A;ID;FR;;;WD)", false},
		{"owner", "O:SYG:BAD:AI(A;ID;FR;;;SY)", false},
		{"mandatory-label", "O:BAG:BAD:AI(A;ID;FR;;;SY)S:(ML;;NW;;;HI)", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			got, err := equalRegularFileWindowsAccess(original, descriptor(sample.sddl))
			if err != nil || got != sample.equal {
				t.Fatalf("equal regular file access = %v, %v, want %v", got, err, sample.equal)
			}
		})
	}
}

func TestWindowsLinkTargetInheritsVolumeForRootRelativePath(t *testing.T) {
	const path = `C:\workspace\locks\luxo.lock`
	for _, link := range []string{`\config\previous.lock`, `/config/previous.lock`} {
		if filepath.IsAbs(link) || filepath.VolumeName(link) != "" || !os.IsPathSeparator(link[0]) {
			t.Fatalf("invalid root-relative link fixture %q", link)
		}
		if got, want := linkTarget(path, link), `C:`+link; got != want {
			t.Errorf("linkTarget(%q, %q) = %q, want %q", path, link, got, want)
		}
	}
}

type nonRegularTestFileInfo struct{ os.FileInfo }

func (nonRegularTestFileInfo) Mode() os.FileMode { return os.ModeNamedPipe | 0600 }

func TestWindowsOpenExistingRejectsNonRegularMetadata(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat("lock")
	if err != nil {
		t.Fatal(err)
	}
	file, opened, err := OpenExisting(root, "lock", nonRegularTestFileInfo{info})
	if file != nil {
		file.Close()
	}
	var pathError *os.PathError
	if file != nil || opened != nil || !errors.As(err, &pathError) || pathError.Op != "open" ||
		pathError.Path != filepath.Join(root.Name(), "lock") || pathError.Err == nil ||
		pathError.Err.Error() != "destination must be a regular file" {
		t.Fatalf("opening non-regular metadata = %v, %v, %v", file, opened, err)
	}
	if data, err := root.ReadFile("lock"); err != nil || string(data) != "old" {
		t.Fatalf("existing file = %q, %v", data, err)
	}
}

func TestWindowsReplaceRejectsDirectoryThatDeniesNewFiles(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	setWindowsTestDACL(t, existing, windows.PROTECTED_DACL_SECURITY_INFORMATION)
	denyWindowsTestWriteData(t, dir)
	for _, sample := range []struct{ name, op string }{{"first", "openat"}, {"existing", "create protected stage"}} {
		t.Run(sample.name, func(t *testing.T) {
			var pathError *os.PathError
			err := Replace(filepath.Join(dir, sample.name), []byte("new"), 0600)
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || !errors.As(err, &pathError) ||
				pathError.Op != sample.op || !strings.HasPrefix(filepath.Base(pathError.Path), ".luxo-stage-") {
				t.Fatalf("publication = %v, want %s to reject stage creation", err, sample.op)
			}
		})
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "old" {
		t.Fatalf("existing file = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "existing" {
		t.Fatalf("rejected publication left stage files: %v, %v", entries, err)
	}
}

func TestWindowsReplaceRejectsExistingFileThatDeniesWrite(t *testing.T) {
	dir := t.TempDir()
	const name = "existing"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	denyWindowsTestWriteData(t, path)
	previous, opened, err := OpenExisting(root, name, before)
	if previous != nil {
		previous.Close()
	}
	var pathError *os.PathError
	if previous != nil || opened != nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		!errors.As(err, &pathError) || pathError.Op != "openat" || pathError.Path != name {
		t.Fatalf("rooted write open = %v, %v, %v", previous, opened, err)
	}
	err = Replace(path, []byte("new"), 0600)
	pathError = nil
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || !errors.As(err, &pathError) ||
		pathError.Op != "openat" || pathError.Path != name {
		t.Fatalf("replace = %v, want the existing file's rooted write error", err)
	}
	if after, err := root.Lstat(name); err != nil || !os.SameFile(after, before) {
		t.Fatalf("existing file identity changed: %v, %v", after, err)
	}
	if data, err := root.ReadFile(name); err != nil || string(data) != "old" {
		t.Fatalf("existing file = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("rejected publication left stage files: %v, %v", entries, err)
	}
}

func denyWindowsTestWriteData(t *testing.T, path string) {
	t.Helper()
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := current.User.Sid.String()
	// Bit 0x2 denies FILE_WRITE_DATA on a file and FILE_ADD_FILE on a directory.
	descriptor, err := windows.SecurityDescriptorFromString("D:P(D;;0x2;;;" + sid + ")(A;;FA;;;" + sid + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setWindowsTestDACL(t, path, windows.PROTECTED_DACL_SECURITY_INFORMATION) })
	const flags = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsStageRejectsFileHandleWithoutReadControl(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "lock"
	if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Name(), name)
	access := windowsTestAccess(t, path)
	file := openWindowsTestFileWithRights(t, path, windows.FILE_READ_ATTRIBUTES)
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("restricted handle metadata = %v, %v", info, err)
	}
	staged, stageErr := StageReplacement(root, ".", []byte("new"), file)
	for _, err := range []error{stageErr, access.verify(file)} {
		var pathError *os.PathError
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || !errors.As(err, &pathError) ||
			pathError.Op != "read access metadata" || pathError.Path != path {
			t.Fatalf("read security with restricted handle = %v, want access denied for %s", err, path)
		}
	}
	if staged != "" {
		t.Fatalf("stage reported a published path %q", staged)
	}
	if data, err := root.ReadFile(name); err != nil || string(data) != "old" {
		t.Fatalf("existing file = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("rejected stage left files: %v, %v", entries, err)
	}
}

func TestWindowsStagePreservesSourceWhenParentIsMissing(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "lock"
	if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	previous, err := root.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	metadata, err := readWindowsAccess(previous)
	if err != nil {
		t.Fatal(err)
	}
	const parent = "missing"
	staged, err := StageReplacement(root, parent, []byte("new"), previous)
	var pathError *os.PathError
	if staged != "" || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathError) ||
		pathError.Op != "openat" || filepath.Clean(pathError.Path) != parent {
		t.Fatalf("stage in missing parent = %q, %v, want parent open error", staged, err)
	}
	if _, err := previous.Stat(); err != nil {
		t.Fatalf("stage closed its caller's source: %v", err)
	}
	assertWindowsStageKeepsFixture(t, root, name, metadata.sddl)
}

func TestWindowsStageRejectsUnpreservedAccessMetadata(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "lock"
	if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Name(), name)
	file := openWindowsTestFileWithRights(t, path, windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL)
	defer file.Close()
	before, err := readWindowsAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ name, flags, op string }{
		{"restore-denied", "AI", "restore stage DACL"},
		{"descriptor-mismatch", "P", "preserve access metadata"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			descriptor, err := windows.SecurityDescriptorFromString("D:" + sample.flags + "(A;;FA;;;" + current.User.Sid.String() + ")")
			if err != nil {
				t.Fatal(err)
			}
			control, _, err := descriptor.Control()
			if err != nil || (control&windows.SE_DACL_AUTO_INHERITED != 0) != (sample.flags == "AI") {
				t.Fatalf("descriptor control = %#x, %v, want flags %s", control, err, sample.flags)
			}
			expected := windowsAccess{descriptor: descriptor, control: control, sddl: descriptor.String()}
			if expected.sddl == "" || expected.sddl == before.sddl {
				t.Fatal("fixtures must have distinct, valid security descriptors")
			}
			var pathError *os.PathError
			err = expected.verify(file)
			if !errors.As(err, &pathError) || pathError.Op != sample.op || pathError.Path != path || pathError.Err == nil {
				t.Fatalf("metadata verification = %v, want %s for %s", err, sample.op, path)
			}
			if sample.flags == "AI" {
				if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Fatalf("restore without WRITE_DAC = %v, want access denied", err)
				}
			} else if pathError.Err.Error() != "staged file access descriptor differs from the original" {
				t.Fatalf("mismatched access descriptor = %v", err)
			}
			assertWindowsStageKeepsFixture(t, root, name, before.sddl)
		})
	}
}

func openWindowsTestFileWithRights(t *testing.T, path string, rights uint32) *os.File {
	t.Helper()
	return openWindowsTestFileWithFlags(t, path, rights, windows.FILE_ATTRIBUTE_NORMAL)
}

func openWindowsTestFileWithFlags(t *testing.T, path string, rights, flags uint32) *os.File {
	t.Helper()
	nativePath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	handle, err := windows.CreateFile(nativePath, rights|windows.SYNCHRONIZE, share,
		nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), path)
	if file == nil {
		windows.CloseHandle(handle)
		t.Fatal("cannot wrap the fixture handle")
	}
	return file
}

func assertWindowsStageKeepsFixture(t *testing.T, root *os.Root, name, sddl string) {
	t.Helper()
	if got := windowsTestAccess(t, filepath.Join(root.Name(), name)); got.sddl != sddl {
		t.Error("rejected stage changed the fixture's security descriptor")
	}
	if data, err := root.ReadFile(name); err != nil || string(data) != "old" {
		t.Fatalf("existing file = %q, %v", data, err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 || entries[0].Name() != name {
		t.Fatalf("rejected stage left files: %v, %v", entries, err)
	}
}

func TestWindowsReplacePreservesNativeSymlinkTargets(t *testing.T) {
	for _, kind := range []string{"relative", "absolute"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path, link := filepath.Join(dir, "lock"), filepath.Join(dir, "link")
			if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			target := "lock"
			if kind == "absolute" {
				target = path
			}
			createWindowsTestSymlink(t, target, link)
			if err := Replace(link, []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Fatalf("original link = %q, %v, want %q", got, err, target)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
				t.Fatalf("published link target = %q, %v", data, err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
				t.Fatalf("publication left stage files: %v, %v", entries, err)
			}
		})
	}
}

func TestWindowsReplacePreservesNativeSymlinkCycleError(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "loop")
	createWindowsTestSymlink(t, "loop", link)
	var expected *os.PathError
	if _, err := os.Stat(link); !errors.As(err, &expected) || expected.Err == nil ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		t.Fatalf("native cycle fixture = %v, want a link resolution error", err)
	}
	var actual *os.PathError
	if err := Replace(link, []byte("new"), 0600); !errors.Is(err, expected.Err) ||
		!errors.As(err, &actual) || actual.Op != expected.Op || actual.Path != expected.Path {
		t.Fatalf("publish through cycle = %v, want %v", err, expected)
	}
	if target, err := os.Readlink(link); err != nil || target != "loop" {
		t.Fatalf("cycle link = %q, %v", target, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("rejected cycle left stage files: %v, %v", entries, err)
	}
}

func createWindowsTestSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, os.ErrPermission) {
			t.Skipf("symbolic link creation is unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestWindowsCaptureWithRestrictedReparseHandle(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	before := windowsTestAccess(t, filepath.Join(root.Name(), "lock"))
	link := filepath.Join(root.Name(), "link")
	createWindowsTestSymlink(t, "lock", link)
	t.Run("restricted", func(t *testing.T) { observeWindowsReparseStat(t, root, link) })
	if target, err := os.Readlink(link); err != nil || target != "lock" {
		t.Fatalf("probe changed the existing link: %q, %v", target, err)
	}
	if err := root.Remove("link"); err != nil {
		t.Fatal(err)
	}
	assertWindowsStageKeepsFixture(t, root, "lock", before.sddl)
}

func observeWindowsReparseStat(t *testing.T, root *os.Root, link string) {
	t.Helper()
	const flags = windows.FILE_ATTRIBUTE_NORMAL | windows.FILE_FLAG_OPEN_REPARSE_POINT
	full := openWindowsTestFileWithFlags(t, link, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES, flags)
	defer full.Close()
	if info, err := full.Stat(); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected the native reparse point without following it: %v, %v", info, err)
	}
	metadata, err := readWindowsAccess(full)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := metadata.descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("reparse fixture DACL = %v, %v", dacl, err)
	}
	if err := windows.SetSecurityInfo(windows.Handle(full.Fd()), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	limited := openWindowsTestFileWithFlags(t, link, windows.READ_CONTROL, flags)
	defer limited.Close()
	observeWindowsRestrictedStat(t, root, limited)
}

func observeWindowsRestrictedStat(t *testing.T, root *os.Root, file *os.File) {
	t.Helper()
	metadata, readErr := readWindowsAccess(file)
	access, captureErr := captureAccess(file)
	if readErr != nil {
		assertWindowsSameStatError(t, captureErr, readErr)
		t.Logf("restricted-reparse-stat=security-query-failed (%v)", readErr)
		return
	}
	control, _, err := metadata.descriptor.Control()
	if err != nil {
		t.Fatal(err)
	}
	_, statErr := file.Stat()
	needsStat := control&windows.SE_DACL_AUTO_INHERITED != 0 && control&windows.SE_DACL_PROTECTED == 0
	if needsStat && statErr != nil {
		var pathErr *os.PathError
		if !errors.Is(statErr, windows.ERROR_ACCESS_DENIED) || !errors.As(statErr, &pathErr) ||
			(pathErr.Op != "GetFileInformationByHandleEx" && pathErr.Op != "GetFileInformationByHandle") {
			t.Fatalf("unexpected restricted Stat error: %v", statErr)
		}
		assertWindowsSameStatError(t, captureErr, statErr)
		if access.create != nil || access.verify != nil {
			t.Fatal("failed access capture returned partial operations")
		}
		staged, err := StageReplacement(root, ".", []byte("new"), file)
		assertWindowsSameStatError(t, err, statErr)
		if staged != "" {
			t.Fatalf("failed restricted Stat left a stage %q", staged)
		}
		t.Logf("restricted-reparse-stat=access-denied (control=%#x, op=%s)", control, pathErr.Op)
		return
	}
	if captureErr != nil || access.create == nil || access.verify == nil {
		t.Fatalf("restricted capture without a Stat guard error = %v", captureErr)
	}
	if needsStat {
		t.Logf("restricted-reparse-stat=stat-succeeded (control=%#x)", control)
	} else {
		t.Logf("restricted-reparse-stat=inheritance-unavailable (control=%#x, stat=%v)", control, statErr)
	}
}

func assertWindowsSameStatError(t *testing.T, actual, expected error) {
	t.Helper()
	var got, want *os.PathError
	if !errors.As(actual, &got) || !errors.As(expected, &want) || got.Op != want.Op ||
		got.Path != want.Path || got.Err == nil || want.Err == nil ||
		(!errors.Is(got.Err, want.Err) && got.Err.Error() != want.Err.Error()) {
		t.Fatalf("access capture = %v, want native error %v", actual, expected)
	}
}

func TestWindowsReplacementAccessPropagatesSourceStatError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "lock"
	if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Name(), name)
	setWindowsTestDACL(t, path, windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	file, err := root.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	access, err := readWindowsAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := access.descriptor.Control()
	const flags = windows.SE_DACL_AUTO_INHERITED | windows.SE_DACL_PROTECTED
	if err != nil || control&flags != windows.SE_DACL_AUTO_INHERITED {
		t.Fatalf("source descriptor must require a Stat check: control=%#x, error=%v", control, err)
	}
	stage, err := access.forReplacement(file)
	if err != nil || stage.create == nil || stage.verify == nil {
		t.Fatalf("open source did not produce staging operations: %v", err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	_, statErr := file.Stat()
	if statErr == nil {
		t.Fatal("closed source did not report a native Stat error")
	}
	stage, err = access.forReplacement(file)
	assertWindowsSameStatError(t, err, statErr)
	if stage.create != nil || stage.verify != nil {
		t.Fatal("failed source check returned partial staging operations")
	}
	assertWindowsStageKeepsFixture(t, root, name, access.sddl)
}

func TestWindowsReplacementAccessPropagatesControlReaderError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "lock"
	if err := root.WriteFile(name, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := root.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	access, err := readWindowsAccess(file)
	if err != nil || !access.descriptor.IsValid() {
		t.Fatalf("source did not produce a Windows descriptor: %v", err)
	}

	failure := errors.New("control read failed")
	calls := 0
	stage, err := access.forReplacementWithControl(file, func(descriptor *windows.SECURITY_DESCRIPTOR) (windows.SECURITY_DESCRIPTOR_CONTROL, error) {
		calls++
		if descriptor != access.descriptor {
			t.Fatal("control reader did not receive the captured descriptor")
		}
		return 0, failure
	})
	var pathErr *os.PathError
	if calls != 1 || stage.create != nil || stage.verify != nil || !errors.As(err, &pathErr) ||
		pathErr.Op != "read access metadata" || pathErr.Path != file.Name() || pathErr.Err != failure {
		t.Fatalf("control failure returned partial staging operations or changed the error: %v", err)
	}
	assertWindowsStageKeepsFixture(t, root, name, access.sddl)
}

func TestWindowsAccessNormalizerPropagatesACEReaderError(t *testing.T) {
	descriptor, err := windows.SecurityDescriptorFromString("D:AI(A;OICIID;FR;;;SY)(A;;FR;;;WD)")
	if err != nil || !descriptor.IsValid() {
		t.Fatalf("Windows did not create the valid inheritance descriptor: %v", err)
	}
	before := descriptor.String()
	if before == "" {
		t.Fatal("source descriptor must be representable")
	}

	failure := errors.New("ACE read failed")
	var next uint32
	normalized, err := normalizeWindowsAccess(descriptor, func(dacl *windows.ACL, index uint32) (*windows.ACCESS_ALLOWED_ACE, error) {
		if dacl == nil || dacl.AceCount != 2 || index != next {
			t.Fatalf("unexpected ACE reader request: ACL present=%v, index=%d, want %d", dacl != nil, index, next)
		}
		next++
		if index == 1 {
			return nil, failure
		}
		var ace *windows.ACCESS_ALLOWED_ACE
		err := windows.GetAce(dacl, index, &ace)
		return ace, err
	})
	if normalized != "" || err != failure || next != 2 {
		t.Fatalf("ACE reader failure was not propagated: %q, %v, %d reads", normalized, err, next)
	}
	if descriptor.String() != before {
		t.Fatal("normalization changed the captured descriptor")
	}
}

func TestWindowsReplacePreservesInvalidDestinationError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Name(), "lock")
	before := windowsTestAccess(t, path)
	invalid := path + "\x00.invalid"
	var want, got *os.PathError
	if _, err := os.Lstat(invalid); !errors.Is(err, syscall.EINVAL) || !errors.As(err, &want) {
		t.Fatalf("native invalid destination error = %v", err)
	}
	if err := Replace(invalid, []byte("new"), 0600); !errors.Is(err, want.Err) ||
		!errors.As(err, &got) || got.Op != want.Op || got.Path != invalid {
		t.Fatalf("replace with invalid destination = %v, want %v", err, want)
	}
	assertWindowsStageKeepsFixture(t, root, "lock", before.sddl)
}

func TestWindowsResolveTargetPreservesRemovedLinkError(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	if err := os.WriteFile(lock, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	createWindowsTestSymlink(t, "lock", link)
	var nativeErr error
	resolved, err := resolveTarget(link, func(path string) (string, error) {
		if path != link || nativeErr != nil {
			t.Fatalf("unexpected link lookup: %q", path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		target, err := os.Readlink(path)
		nativeErr = err
		return target, err
	})
	if resolved != "" || !errors.Is(nativeErr, os.ErrNotExist) || err != nativeErr {
		t.Fatalf("resolved removed link = %q, %v, want native error %v", resolved, err, nativeErr)
	}
	if data, err := os.ReadFile(lock); err != nil || string(data) != "old" {
		t.Fatalf("existing lock = %q, %v", data, err)
	}
}

func TestWindowsResolveTargetKeepsLinkBudgetAfterReplacement(t *testing.T) {
	link := filepath.Join(t.TempDir(), "loop")
	createWindowsTestSymlink(t, "loop", link)
	reads := 0
	resolved, err := resolveTarget(link, func(path string) (string, error) {
		target, err := os.Readlink(path)
		if path != link || err != nil || target != "loop" {
			t.Fatalf("read native link = %q, %q, %v", path, target, err)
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
	if reads != 255 || resolved != "" || !errors.As(err, &pathError) ||
		pathError.Op != "open" || pathError.Path != link || pathError.Err == nil ||
		pathError.Err.Error() != "too many symbolic links" {
		t.Fatalf("resolve after %d reads = %q, %v, want link budget error", reads, resolved, err)
	}
	if data, err := os.ReadFile(link); err != nil || string(data) != "replacement" {
		t.Fatalf("replacement = %q, %v", data, err)
	}
}

func TestWindowsStageRejectsInvalidNativeBasename(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	access := windowsTestAccess(t, filepath.Join(root.Name(), "lock"))
	for _, sample := range []struct{ name, value string }{
		{"embedded-nul", "stage\x00name"},
		{"unicode-length-limit", strings.Repeat("a", 1<<15)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			file, err := access.create(root, sample.value)
			if file != nil {
				file.Close()
			}
			if file != nil || !errors.Is(err, syscall.EINVAL) {
				t.Fatalf("invalid native basename = %v, %v, want EINVAL", file, err)
			}
			assertWindowsStageKeepsFixture(t, root, "lock", access.sddl)
		})
	}
}

func TestWindowsAccessReapplyRejectsMissingDACL(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	before := windowsTestAccess(t, filepath.Join(root.Name(), "lock"))
	file, err := root.Open("lock")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	access := windowsAccess{descriptor: windowsTestDescriptorWithoutDACL(t)}
	if err := access.reapplyDACL(file); !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		t.Fatalf("reapply absent DACL = %v, want ERROR_OBJECT_NOT_FOUND", err)
	}
	if _, err := file.Stat(); err != nil {
		t.Fatalf("rejected metadata closed the caller's handle: %v", err)
	}
	assertWindowsStageKeepsFixture(t, root, "lock", before.sddl)
}

func TestRegularFileWindowsAccessRejectsSnapshotForms(t *testing.T) {
	valid, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)")
	if err != nil || !valid.IsValid() {
		t.Fatalf("valid relative descriptor: %v", err)
	}
	if same, err := equalRegularFileWindowsAccess(windowsAccess{descriptor: valid}, windowsAccess{descriptor: valid}); err != nil || !same {
		t.Fatalf("valid descriptor comparison = %v, %v", same, err)
	}
	for _, sample := range []struct {
		name       string
		descriptor *windows.SECURITY_DESCRIPTOR
		failure    error
	}{
		{"absolute", windowsTestAbsoluteDescriptor(t), windows.ERROR_INVALID_PARAMETER},
		{"absent-dacl", windowsTestDescriptorWithoutDACL(t), windows.ERROR_OBJECT_NOT_FOUND},
	} {
		t.Run(sample.name, func(t *testing.T) {
			for _, side := range []string{"original", "staged"} {
				t.Run(side, func(t *testing.T) {
					original, staged := windowsAccess{descriptor: valid}, windowsAccess{descriptor: valid}
					if side == "original" {
						original.descriptor = sample.descriptor
					} else {
						staged.descriptor = sample.descriptor
					}
					same, err := equalRegularFileWindowsAccess(original, staged)
					if same || !errors.Is(err, sample.failure) {
						t.Fatalf("unsupported %s descriptor = %v, %v, want %v", side, same, err, sample.failure)
					}
					if !sample.descriptor.IsValid() || !valid.IsValid() {
						t.Fatal("comparison invalidated an API-created descriptor")
					}
				})
			}
		})
	}
}

func TestWindowsAccessNormalizerPreservesNullDACL(t *testing.T) {
	absolute := windowsTestAbsoluteDescriptor(t)
	if err := absolute.SetDACL(nil, true, false); err != nil {
		t.Fatal(err)
	}
	descriptor, err := absolute.ToSelfRelative()
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PRESENT == 0 || !descriptor.IsValid() {
		t.Fatalf("NULL DACL must be present and valid: %#x, %v", control, err)
	}
	if dacl, _, err := descriptor.DACL(); err != nil || dacl != nil {
		t.Fatalf("NULL DACL query = %v, %v", dacl, err)
	}
	before := descriptor.String()
	got, err := withoutChildInheritanceFlags(descriptor)
	if err != nil || before == "" || got != before || descriptor.String() != before {
		t.Fatalf("NULL DACL normalization = %q, %v, want unchanged %q", got, err, before)
	}
}

func windowsTestAbsoluteDescriptor(t *testing.T) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	descriptor, err := windows.NewSecurityDescriptor()
	if err != nil || !descriptor.IsValid() {
		t.Fatalf("new absolute descriptor: %v", err)
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_SELF_RELATIVE != 0 {
		t.Fatalf("absolute descriptor control = %#x, %v", control, err)
	}
	return descriptor
}

func windowsTestDescriptorWithoutDACL(t *testing.T) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	descriptor, err := windowsTestAbsoluteDescriptor(t).ToSelfRelative()
	if err != nil || !descriptor.IsValid() {
		t.Fatalf("relative descriptor without DACL: %v", err)
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_SELF_RELATIVE == 0 || control&windows.SE_DACL_PRESENT != 0 {
		t.Fatalf("absent DACL descriptor control = %#x, %v", control, err)
	}
	if dacl, _, err := descriptor.DACL(); dacl != nil || !errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) {
		t.Fatalf("absent DACL query = %v, %v", dacl, err)
	}
	return descriptor
}

func TestWindowsVerifyPropagatesAbsoluteComparisonError(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("lock", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	original := windowsTestAccess(t, filepath.Join(root.Name(), "lock"))
	const stage = ".luxo-stage-compare"
	if err := root.WriteFile(stage, nil, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root.Name(), stage)
	setWindowsTestDACL(t, path, windows.PROTECTED_DACL_SECURITY_INFORMATION)
	file := openWindowsTestFileWithRights(t, path, windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL|windows.WRITE_DAC)
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("comparison fixture must be a real regular file: %v, %v", info, err)
	}
	before, err := readWindowsAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	expected := windowsTestAbsoluteComparisonMetadata(t, before)
	expected.regular = info.Mode().IsRegular()
	wantDACL := windowsTestDACLString(t, expected.descriptor)
	if wantDACL == windowsTestDACLString(t, before.descriptor) {
		t.Fatal("comparison fixture must require a real DACL change")
	}
	var pathError *os.PathError
	err = expected.verify(file)
	if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) || !errors.As(err, &pathError) ||
		pathError.Op != "compare access metadata" || pathError.Path != path {
		t.Fatalf("complete metadata verification = %v, want comparison error", err)
	}
	after, err := readWindowsAccess(file)
	if err != nil || windowsTestDACLString(t, after.descriptor) != wantDACL {
		t.Fatalf("verification did not actually apply the expected DACL: %v", err)
	}
	beforeOwner, _, beforeErr := before.descriptor.Owner()
	afterOwner, _, afterErr := after.descriptor.Owner()
	if beforeErr != nil || afterErr != nil || beforeOwner == nil || !beforeOwner.Equals(afterOwner) {
		t.Fatalf("DACL verification changed the real owner: %v, %v", beforeErr, afterErr)
	}
	if data, err := root.ReadFile(stage); err != nil || len(data) != 0 {
		t.Fatalf("failed metadata verification wrote stage data: %q, %v", data, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(stage); err != nil {
		t.Fatal(err)
	}
	assertWindowsStageKeepsFixture(t, root, "lock", original.sddl)
}

func windowsTestAbsoluteComparisonMetadata(t *testing.T, actual windowsAccess) windowsAccess {
	t.Helper()
	owner, _, err := actual.descriptor.Owner()
	if err != nil || owner == nil {
		t.Fatalf("regular file needs an owner: %v", err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	other := system
	if owner.Equals(system) {
		other, err = windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
		if err != nil {
			t.Fatal(err)
		}
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	extra := "SY"
	if current.User.Sid.Equals(system) {
		extra = "BA"
	}
	sddl := "O:" + other.String() + "D:PAI(A;;FA;;;" + current.User.Sid.String() + ")(A;;FR;;;" + extra + ")"
	relative, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := relative.ToAbsolute()
	if err != nil || !absolute.IsValid() {
		t.Fatalf("API-created absolute descriptor: %v", err)
	}
	control, _, err := absolute.Control()
	if err != nil || control&windows.SE_SELF_RELATIVE != 0 || control&windows.SE_DACL_AUTO_INHERITED == 0 ||
		control&windows.SE_DACL_PROTECTED == 0 || absolute.String() == "" {
		t.Fatalf("absolute comparison descriptor control = %#x, %v", control, err)
	}
	return windowsAccess{descriptor: absolute, control: control, sddl: absolute.String()}
}

func windowsTestDACLString(t *testing.T, descriptor *windows.SECURITY_DESCRIPTOR) string {
	t.Helper()
	defer runtime.KeepAlive(descriptor)
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	absolute := windowsTestAbsoluteDescriptor(t)
	if err := absolute.SetDACL(dacl, true, false); err != nil {
		t.Fatal(err)
	}
	value := absolute.String()
	if value == "" {
		t.Fatal("cannot format the API-created DACL fixture")
	}
	return value
}

func TestWindowsNativeOpaqueCallbackAccessDescriptor(t *testing.T) {
	for _, sample := range []struct {
		name    string
		aceType byte
		payload string
	}{
		{"standard-control", windows.ACCESS_ALLOWED_ACE_TYPE, ""},
		// A nonconditional callback ACE carries application-owned opaque data.
		{"opaque-callback", 0x09, "luxo-filepublish"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			probeWindowsNativeDescriptor(t, sample.aceType, []byte(sample.payload))
		})
	}
}

func probeWindowsNativeDescriptor(t *testing.T, aceType byte, payload []byte) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	file, fixture := createWindowsNativeProbeSource(t, filepath.Join(root.Name(), "lock"))
	before := nativeWindowsProbeAccess(t, file)
	initial := nativeWindowsProbeACEs(t, before.descriptor)
	want := nativeWindowsProbeACEs(t, fixture)
	if len(initial) != 1 || len(want) != 1 || !bytes.Equal(initial[0], want[0]) {
		t.Fatalf("native fixture DACL differs from the explicit creator entry: got %d ACEs, want one", len(initial))
	}
	fingerprint := nativeWindowsProbeFingerprint(t, before.descriptor)
	initialControl := fingerprint.control
	var outcome string
	defer func() {
		if err := before.reapplyDACL(file); err != nil {
			t.Errorf("restore owned original DACL: %v", err)
			return
		}
		restored := nativeWindowsProbeFingerprint(t, nativeWindowsProbeDescriptor(t, file))
		if restored != fingerprint {
			t.Fatalf("restored DACL differs from the owned baseline: want control=%#x, got %#x", fingerprint.control, restored.control)
		}
		assertWindowsStageKeepsFixture(t, root, "lock", before.sddl)
		if outcome != "" && !t.Failed() {
			retained := 1
			if outcome == "native-rejected" || outcome == "not-retained" {
				retained = 0
			}
			t.Logf("opaque-callback-sddl=%s protected-explicit=1 retained=%d restored=1 baseline-control=%#x->%#x restored-control=%#x",
				outcome, retained, initialControl, fingerprint.control, restored.control)
		}
	}()
	before, fingerprint = normalizeWindowsNativeProbe(t, file, before, fingerprint)
	assertWindowsStageKeepsFixture(t, root, "lock", before.sddl)
	outcome = applyWindowsNativeProbe(t, root, file, before.descriptor, aceType, payload)
}

func nativeWindowsProbeAccess(t *testing.T, file *os.File) windowsAccess {
	t.Helper()
	access, err := readWindowsAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	access.control, _, err = access.descriptor.Control()
	const required = windows.SE_DACL_PROTECTED | windows.SE_DACL_PRESENT | windows.SE_SELF_RELATIVE
	if err != nil || access.control&required != required {
		t.Fatalf("native descriptor must have a protected DACL: control=%#x, %v", access.control, err)
	}
	return access
}

func normalizeWindowsNativeProbe(t *testing.T, file *os.File, original windowsAccess, want windowsNativeProbeFingerprint) (windowsAccess, windowsNativeProbeFingerprint) {
	t.Helper()
	// SetSecurityInfo can mark the existing DACL auto-inherited even when its
	// protection and explicit entries are unchanged. Restore uses this same API.
	if err := original.reapplyDACL(file); err != nil {
		t.Fatalf("normalize owned original DACL: %v", err)
	}
	normalized := nativeWindowsProbeAccess(t, file)
	got := nativeWindowsProbeFingerprint(t, normalized.descriptor)
	t.Logf("native baseline control before restoration API: %#x, after: %#x", want.control, got.control)
	if got.control != want.control && got.control != want.control|windows.SE_DACL_AUTO_INHERITED {
		t.Fatalf("unexpected control change during DACL normalization: %#x -> %#x", want.control, got.control)
	}
	expectedSDDL := original.sddl
	if got.control != want.control {
		absolute, err := original.descriptor.ToAbsolute()
		if err != nil {
			t.Fatal(err)
		}
		const flag = windows.SE_DACL_AUTO_INHERITED
		if err := absolute.SetControl(flag, flag); err != nil {
			t.Fatal(err)
		}
		expectedSDDL = absolute.String()
	}
	want.control = got.control
	if got != want || expectedSDDL == "" || normalized.sddl != expectedSDDL {
		t.Fatal("DACL normalization changed descriptor data beyond the allowed control bit")
	}
	return normalized, got
}

func createWindowsNativeProbeSource(t *testing.T, path string) (*os.File, *windows.SECURITY_DESCRIPTOR) {
	t.Helper()
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + current.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	const rights = windows.GENERIC_WRITE | windows.READ_CONTROL | windows.WRITE_DAC | windows.FILE_READ_ATTRIBUTES
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	const flags = windows.FILE_ATTRIBUTE_NORMAL | windows.FILE_FLAG_OPEN_REPARSE_POINT
	handle, err := windows.CreateFile(name, rights, share, &attributes, windows.CREATE_NEW, flags, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), path)
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := file.WriteString("old"); err != nil {
		t.Fatal(err)
	}
	return file, descriptor
}

func applyWindowsNativeProbe(t *testing.T, root *os.Root, file *os.File, before *windows.SECURITY_DESCRIPTOR, aceType byte, payload []byte) string {
	t.Helper()
	acl, storage, added := appendWindowsNativeProbeACE(t, before, aceType, payload)
	defer runtime.KeepAlive(storage)
	if err := windows.SetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		if aceType == 0x09 && (errors.Is(err, windows.ERROR_INVALID_ACL) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_PARAMETER)) {
			t.Logf("native Windows rejected callback ACE: %v", err)
			if nativeWindowsProbeFingerprint(t, nativeWindowsProbeDescriptor(t, file)) != nativeWindowsProbeFingerprint(t, before) {
				t.Fatal("rejected callback ACE changed the native descriptor")
			}
			return "native-rejected"
		}
		t.Fatal(err)
	}
	descriptor := nativeWindowsProbeDescriptor(t, file)
	if !windowsNativeProbeACERetained(t, before, descriptor, added, aceType) {
		return "not-retained"
	}
	return checkWindowsNativeDescriptorStage(t, root, file, descriptor, aceType)
}

func windowsNativeProbeACERetained(t *testing.T, before, descriptor *windows.SECURITY_DESCRIPTOR, added []byte, aceType byte) bool {
	t.Helper()
	entries := nativeWindowsProbeACEs(t, descriptor)
	original := nativeWindowsProbeACEs(t, before)
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("native DACL lost its protected state: control=%#x, %v", control, err)
	}
	t.Logf("native DACL after Set/Get: oldACEs=%d expectedACEs=%d actualACEs=%d control=%#x proposedType=%#x proposedMask=%#x",
		len(original), len(original)+1, len(entries), control, aceType, binary.LittleEndian.Uint32(added[4:8]))
	if aceType == 0x09 && len(entries) == len(original) &&
		nativeWindowsProbeFingerprint(t, descriptor) == nativeWindowsProbeFingerprint(t, before) {
		return false
	}
	if len(entries) != len(original)+1 {
		t.Fatal("native DACL count differs from the explicit original plus the new ACE")
	}
	for index, entry := range original {
		if !bytes.Equal(entry, entries[index]) {
			t.Fatal("native DACL changed an existing ordered access entry")
		}
	}
	if !bytes.Equal(entries[len(entries)-1], added) {
		t.Fatal("native DACL did not retain the exact added ACE")
	}
	return true
}

func appendWindowsNativeProbeACE(t *testing.T, descriptor *windows.SECURITY_DESCRIPTOR, aceType byte, payload []byte) (*windows.ACL, []uint32, []byte) {
	t.Helper()
	sid, err := windows.StringToSid("S-1-0-0")
	if err != nil {
		t.Fatal(err)
	}
	// The Null SID has no members. A nonzero concrete mask avoids a zero-mask ACE.
	aceSize := 8 + sid.Len() + len(payload)
	if aceSize%4 != 0 || aceSize > 65535 {
		t.Fatal("invalid aligned probe ACE size")
	}
	aceWords := make([]uint32, aceSize/4)
	ace := unsafe.Slice((*byte)(unsafe.Pointer(&aceWords[0])), aceSize)
	ace[0] = aceType
	binary.LittleEndian.PutUint16(ace[2:4], uint16(aceSize))
	binary.LittleEndian.PutUint32(ace[4:8], windows.FILE_READ_ATTRIBUTES)
	if err := windows.CopySid(uint32(sid.Len()), (*windows.SID)(unsafe.Pointer(&ace[8])), sid); err != nil {
		t.Fatal(err)
	}
	copy(ace[8+sid.Len():], payload)
	rows := nativeWindowsProbeACEs(t, descriptor)
	size := 8 + len(ace)
	for _, row := range rows {
		size += len(row)
	}
	if size > 65535 || len(rows) >= 65535 {
		t.Fatal("owned ACL exceeds the probe's bounded format")
	}
	storage := make([]uint32, (size+3)/4)
	data := unsafe.Slice((*byte)(unsafe.Pointer(&storage[0])), size)
	data[0] = 4 // ACL_REVISION_DS supports callback and ordinary ACEs.
	binary.LittleEndian.PutUint16(data[2:4], uint16(size))
	binary.LittleEndian.PutUint16(data[4:6], uint16(len(rows)+1))
	offset := 8
	for _, row := range rows {
		offset += copy(data[offset:], row)
	}
	copy(data[offset:], ace)
	acl := (*windows.ACL)(unsafe.Pointer(&storage[0]))
	absolute, err := descriptor.ToAbsolute()
	if err != nil {
		t.Fatal(err)
	}
	if err := absolute.SetDACL(acl, true, false); err != nil || !absolute.IsValid() {
		t.Fatalf("SDK rejected the bounded valid ACL fixture: %v", err)
	}
	proposed := nativeWindowsProbeACEs(t, absolute)
	if len(proposed) != len(rows)+1 || !bytes.Equal(proposed[len(proposed)-1], ace) {
		t.Fatalf("SDK did not expose the prepared ACE before SetSecurityInfo: got %d ACEs, want %d", len(proposed), len(rows)+1)
	}
	return acl, storage, bytes.Clone(ace)
}

func nativeWindowsProbeDescriptor(t *testing.T, file *os.File) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	descriptor, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windowsAccessInformation)
	if err != nil || !descriptor.IsValid() {
		t.Fatalf("query owned native file descriptor: %v", err)
	}
	return descriptor
}

func nativeWindowsProbeACEs(t *testing.T, descriptor *windows.SECURITY_DESCRIPTOR) [][]byte {
	t.Helper()
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("owned native DACL: %v", err)
	}
	var entries [][]byte
	for index := uint32(0); index < uint32(dacl.AceCount); index++ {
		var entry *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, index, &entry); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, bytes.Clone(unsafe.Slice((*byte)(unsafe.Pointer(entry)), int(entry.Header.AceSize))))
	}
	runtime.KeepAlive(descriptor)
	return entries
}

func checkWindowsNativeDescriptorStage(t *testing.T, root *os.Root, file *os.File, descriptor *windows.SECURITY_DESCRIPTOR, aceType byte) string {
	t.Helper()
	before := nativeWindowsProbeFingerprint(t, descriptor)
	handle := file.Fd()
	sddl := descriptor.String()
	staged, err := StageReplacement(root, ".", []byte("new"), file)
	var outcome string
	if sddl == "" {
		var pathErr *os.PathError
		if aceType != 0x09 || staged != "" || !errors.As(err, &pathErr) ||
			pathErr.Op != "read access metadata" || pathErr.Path != file.Name() ||
			pathErr.Err.Error() != "cannot represent file access descriptor" {
			t.Fatalf("native unrepresentable descriptor publication = %q, %v", staged, err)
		}
		outcome = "sddl-unrepresentable"
	} else {
		if aceType == windows.ACCESS_ALLOWED_ACE_TYPE && err != nil {
			t.Fatalf("ordinary native descriptor control failed: %v", err)
		}
		if err != nil {
			t.Logf("native callback represented but staging rejected: %v", err)
			outcome = "represented-stage-rejected"
		} else {
			if staged == "" {
				t.Fatal("successful native stage has no owned name")
			}
			if err := root.Remove(staged); err != nil {
				t.Fatal(err)
			}
			outcome = "represented-stage-succeeded"
		}
	}
	assertWindowsNativeNormalizer(t, descriptor, sddl, before)
	if sddl == "" {
		assertWindowsNativeReadbackError(t, descriptor)
	}
	if file.Fd() != handle || nativeWindowsProbeFingerprint(t, nativeWindowsProbeDescriptor(t, file)) != before {
		t.Fatal("publication changed the source handle or native access descriptor")
	}
	if data, err := root.ReadFile("lock"); err != nil || string(data) != "old" {
		t.Fatalf("owned source changed: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 || entries[0].Name() != "lock" {
		t.Fatalf("probe left unpublished stage files: %v, %v", entries, err)
	}
	return outcome
}

func assertWindowsNativeNormalizer(t *testing.T, descriptor *windows.SECURITY_DESCRIPTOR, sddl string, before windowsNativeProbeFingerprint) {
	t.Helper()
	normalized, err := withoutChildInheritanceFlags(descriptor)
	outcome := "represented"
	if sddl == "" {
		if normalized != "" || err == nil || err.Error() != "cannot represent file access descriptor" {
			t.Fatalf("native normalizer rejection = %q, %v", normalized, err)
		}
		outcome = "sddl-unrepresentable"
	} else if normalized != sddl || err != nil {
		t.Fatalf("native normalizer changed explicitly owned descriptor: %q, %v", normalized, err)
	}
	if descriptor.String() != sddl || nativeWindowsProbeFingerprint(t, descriptor) != before {
		t.Fatal("native normalization mutated the original descriptor")
	}
	t.Logf("windows-normalizer=%s input-preserved=1", outcome)
}

func assertWindowsNativeReadbackError(t *testing.T, opaque *windows.SECURITY_DESCRIPTOR) {
	t.Helper()
	target, _ := createWindowsNativeProbeSource(t, filepath.Join(t.TempDir(), "stage"))
	initial := nativeWindowsProbeAccess(t, target)
	normalized, fingerprint := normalizeWindowsNativeProbe(t, target, initial, nativeWindowsProbeFingerprint(t, initial.descriptor))
	if initial.sddl == normalized.sddl {
		t.Fatal("native read-back fixture needs distinct represented descriptors")
	}
	defer func() {
		if err := normalized.reapplyDACL(target); err != nil {
			t.Errorf("restore owned read-back descriptor: %v", err)
			return
		}
		if nativeWindowsProbeFingerprint(t, nativeWindowsProbeDescriptor(t, target)) != fingerprint {
			t.Error("owned read-back descriptor did not return to its baseline")
		}
	}()
	control, _, err := opaque.Control()
	if err != nil || control&windows.SE_DACL_AUTO_INHERITED == 0 {
		t.Fatalf("native read-back fixture needs auto-inheritance: control=%#x, %v", control, err)
	}
	// Exercise verification after a native restore makes the descriptor unreadable as SDDL.
	// Initial capture rejects this opaque fixture, so use it at the verification boundary.
	recovery := windowsAccess{descriptor: opaque, sddl: initial.sddl, control: control}
	var pathErr *os.PathError
	err = recovery.verify(target)
	if !errors.As(err, &pathErr) || pathErr.Op != "read access metadata" || pathErr.Path != target.Name() ||
		pathErr.Err.Error() != "cannot represent file access descriptor" {
		t.Fatalf("native second read did not propagate its exact error: %v", err)
	}
	if nativeWindowsProbeDescriptor(t, target).String() != "" {
		t.Fatal("native restore did not retain the unrepresentable DACL")
	}
	t.Log("windows-verification-readback=sddl-unrepresentable first-represented=1")
}

type windowsNativeProbeFingerprint struct {
	owner, group, aces string
	control            windows.SECURITY_DESCRIPTOR_CONTROL
	revision           uint32
}

func nativeWindowsProbeFingerprint(t *testing.T, descriptor *windows.SECURITY_DESCRIPTOR) windowsNativeProbeFingerprint {
	t.Helper()
	defer runtime.KeepAlive(descriptor)
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		t.Fatalf("native owner: %v", err)
	}
	group, _, err := descriptor.Group()
	if err != nil || group == nil {
		t.Fatalf("native group: %v", err)
	}
	control, revision, err := descriptor.Control()
	if err != nil {
		t.Fatal(err)
	}
	var data []byte
	for _, entry := range nativeWindowsProbeACEs(t, descriptor) {
		data = append(data, entry...)
	}
	return windowsNativeProbeFingerprint{
		owner: owner.String(), group: group.String(), aces: string(data),
		control: control, revision: revision,
	}
}
