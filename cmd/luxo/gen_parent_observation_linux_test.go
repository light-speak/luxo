package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestGenerationParentObservationPathSyscallParity(t *testing.T) {
	path := t.TempDir()
	long := strings.Repeat("a", 255)
	raw := "raw\xff"
	for _, name := range []string{"prefix", long, raw} {
		if err := os.Mkdir(filepath.Join(path, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("prefix", filepath.Join(path, "link")); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	for _, sample := range []struct {
		label, name string
		errno       error
	}{
		{"short", "prefix", nil},
		{"embedded NUL", "prefix\x00suffix", unix.EINVAL},
		{"255 bytes", long, nil},
		{"256 bytes", long + "a", unix.ENAMETOOLONG},
		{"non UTF-8", raw, nil},
		{"empty", "", unix.ENOENT},
		{"symlink", "link", unix.ENOTDIR},
	} {
		t.Run(sample.label, func(t *testing.T) {
			assertGenerationParentSyscallParity(t, int(directory.Fd()), sample.name, sample.errno)
		})
	}
	assertGenerationParentSyscallParity(t, -1, "prefix", unix.EBADF)
}

func assertGenerationParentSyscallParity(t *testing.T, parent int, name string, wantErr error) {
	t.Helper()
	stock, stockErr := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	observed, observedErr := openGenerationObservationParent(parent, name)
	if stockErr == nil {
		defer unix.Close(stock)
	}
	if observedErr == nil {
		defer unix.Close(observed)
	}
	if stockErr != wantErr || observedErr != stockErr || stockErr != nil && observed != stock {
		t.Fatalf("Openat parity for %q: observed (%d, %v), stock (%d, %v), expected error %v", name, observed, observedErr, stock, stockErr, wantErr)
	}
	if stockErr == nil {
		var want, got unix.Stat_t
		if err := unix.Fstat(stock, &want); err != nil {
			t.Fatal(err)
		}
		if err := unix.Fstat(observed, &got); err != nil || got.Dev != want.Dev || got.Ino != want.Ino || got.Mode != want.Mode {
			t.Fatalf("opened a different directory for %q: stat %+v, expected %+v, error %v", name, got, want, err)
		}
	}
	var info unix.Stat_t
	statErr := unix.Fstatat(parent, name, &info, unix.AT_SYMLINK_NOFOLLOW)
	kind, err := generationEntryKindAt(parent, name, true)
	if want := info.Mode & unix.S_IFMT; err != statErr || kind != want {
		t.Fatalf("Fstatat parity for %q: got (%v, %v), want (%v, %v)", name, kind, err, want, statErr)
	}
}

func TestGenerationParentObservationShortNamesDoNotAllocate(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("stack-based syscall paths are enabled on amd64 and arm64")
	}
	path := t.TempDir()
	if err := os.Mkdir(filepath.Join(path, "parent"), 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	if got := testing.AllocsPerRun(20, func() {
		parent := int(directory.Fd())
		fd, err := openGenerationObservationParent(parent, "parent")
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
		if kind, err := generationEntryKindAt(parent, "parent", true); kind != unix.S_IFDIR || err != nil {
			t.Fatal("directory type observation failed")
		}
	}); got != 0 {
		t.Fatalf("parent name syscall allocations = %v, want zero", got)
	}
}

func TestGenerationParentObservationDoesNotReuseChildDirectories(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/luxo", 0700); err != nil {
		t.Fatal(err)
	}
	const path = "service/user/luxo/model.gen.go"
	observed, err := observeDeepGenerationParents(root, path)
	if err != nil || !observed {
		t.Fatalf("deep directory type observation: %v, %v", observed, err)
	}
	if err := root.Rename("service/user/luxo", "service/user/earlier"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("service/user/luxo", []byte("non-directory replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	observed, err = observeDeepGenerationParents(root, path)
	if err != nil || observed {
		t.Fatalf("type observation reused the replaced child: %v, %v", observed, err)
	}
	assertGenerationParentObservation(t, root, path)
	if err := root.Remove("service/user/luxo"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("earlier", "service/user/luxo"); err != nil {
		t.Fatal(err)
	}
	assertGenerationParentObservation(t, root, path)
}

func TestGenerationSparseParentObservationAllocations(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	for _, sample := range []struct{ parent, path string }{
		{"", "service/user/luxo/model.gen.go"},
		{"service", "service/user/luxo/nested/model.gen.go"},
		{"service/user", "service/user/luxo/model.gen.go"},
	} {
		t.Run(sample.path+"/"+sample.parent, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if sample.parent != "" {
				if err := root.MkdirAll(sample.parent, 0700); err != nil {
					t.Fatal(err)
				}
			}
			baseline := testing.AllocsPerRun(20, func() {
				if observed, err := observeDeepGenerationParents(root, sample.path); observed || err != nil {
					t.Fatalf("preliminary parent observation = %v, %v", observed, err)
				}
				if err := originalGenerationParentsForTest(root, sample.path); err != nil {
					t.Fatal(err)
				}
			})
			candidate := testing.AllocsPerRun(20, func() {
				if err := checkGenerationParents(root, sample.path); err != nil {
					t.Fatal(err)
				}
			})
			t.Logf("missing parent allocations: stock=%g candidate=%g", baseline, candidate)
			if candidate >= baseline {
				t.Fatalf("missing parent check allocated %g times, stock %g", candidate, baseline)
			}
		})
	}
}

func TestGenerationSparseParentObservationMatchesStock(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("user", "service/link"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("service/user/file", []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"missing/user/luxo/model.gen.go",
		"service/missing/luxo/nested/model.gen.go",
		"service/user/missing/model.gen.go",
		"service/link/luxo/model.gen.go",
		"service/user/file/model.gen.go",
	} {
		t.Run(path, func(t *testing.T) {
			assertGenerationParentObservation(t, root, path)
		})
	}
}

func TestGenerationResolverObservesMissingParentsWithoutRestat(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user", 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"missing/user/luxo/model.gen.go", "service/user/missing/nested/model.gen.go"} {
		t.Run(path, func(t *testing.T) {
			stock := testing.AllocsPerRun(20, func() {
				for i := range len(path) {
					if path[i] == '/' {
						if _, err := generationPathInfo(root, path[:i]); err != nil {
							t.Fatal(err)
						}
					}
				}
				if _, err := generationPathInfo(root, path); err != nil {
					t.Fatal(err)
				}
			})
			actual := testing.AllocsPerRun(20, func() {
				got, err := resolveGenerationDestination(root, path, replaceGeneratedFile)
				if err != nil || !got.direct || got.path != path || got.info != nil {
					t.Fatalf("missing destination = %+v, %v", got, err)
				}
			})
			t.Logf("sparse destination allocations: stock=%g actual=%g", stock, actual)
			if actual >= stock {
				t.Fatalf("sparse destination must allocate less than rooted metadata checks: got %g, stock %g", actual, stock)
			}
		})
	}
}

func TestGenerationResolverFollowsParentLinkAfterObservedPrefix(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/physical", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("physical", "service/user/alias"); err != nil {
		t.Fatal(err)
	}
	const physical = "service/user/physical/model.gen.go"
	if err := root.WriteFile(physical, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	const logical = "service/user/alias/model.gen.go"
	name, info, err := inspectGenerationDestination(root, logical, replaceGeneratedFile)
	if err != nil || name != physical || info == nil || !info.Mode().IsRegular() {
		t.Fatalf("linked parent resolved to %q, %v, %v", name, info, err)
	}
	entry := generationEntry{Path: logical, Destination: physical, Action: replaceGeneratedFile}
	assertGenerationCheckedDestinationParity(t, root, entry)
}

func TestGenerationParentObservationKeepsDirectoryPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("POSIX permission comparisons require an unprivileged process")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/luxo", 0700); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root.Name(), "service", "user")
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	for _, mode := range []os.FileMode{0100, 0400, 0000} {
		if err := os.Chmod(directory, mode); err != nil {
			t.Fatal(err)
		}
		assertGenerationParentObservation(t, root, "service/user/luxo/model.gen.go")
		if got := checkGenerationParents(root, "service/user/luxo/model.gen.go"); !errors.Is(got, os.ErrPermission) {
			t.Fatalf("mode %o bypassed directory read/search checks: %v", mode, got)
		}
	}
}

const generationParentFDAllowance = "LUXO_TEST_GEN_PARENT_FD_ALLOWANCE"

func TestGenerationParentObservationReleasesFDsBeforeFallback(t *testing.T) {
	if raw := os.Getenv(generationParentFDAllowance); raw != "" {
		allowance, err := strconv.Atoi(raw)
		if err != nil || allowance < 0 || allowance > 2 {
			t.Fatalf("invalid descriptor allowance %q", raw)
		}
		testGenerationParentObservationFDAllowance(t, allowance)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, allowance := range []string{"0", "1", "2"} {
		t.Run(allowance, func(t *testing.T) {
			child := exec.CommandContext(t.Context(), executable,
				"-test.run=^TestGenerationParentObservationReleasesFDsBeforeFallback$", "-test.count=1")
			child.Env = append(os.Environ(), generationParentFDAllowance+"="+allowance)
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("descriptor-constrained parent observation: %v\n%s", err, output)
			}
		})
	}
}

func testGenerationParentObservationFDAllowance(t *testing.T, allowance int) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/luxo", 0700); err != nil {
		t.Fatal(err)
	}
	held := occupyGenerationTestDescriptors(t, 0)
	if len(held) < allowance {
		t.Fatal("could not reserve the requested descriptor allowance")
	}
	for _, file := range held[len(held)-allowance:] {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	const path = "service/user/luxo/model.gen.go"
	assertGenerationParentObservation(t, root, path)
	if err := checkGenerationParents(root, path); allowance == 2 && err != nil {
		t.Fatalf("optional descriptor prevented the stock two-slot traversal: %v", err)
	}
	if observed, err := observeGenerationLeaf(root, path); observed != generationLeafUnobserved || err != nil {
		t.Fatalf("optional leaf walk did not fall back with %d available descriptors: %v, %v", allowance, observed, err)
	}
	entry := generationEntry{Path: path, Destination: path, Action: replaceGeneratedFile}
	assertGenerationCheckedDestinationParity(t, root, entry)
	var reopened []*os.File
	for range allowance {
		file, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatalf("parent observation leaked a descriptor: %v", err)
		}
		reopened = append(reopened, file)
	}
	for _, file := range reopened {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGenerationParentObservationPreservesPOSIXACL(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("POSIX ACL permission comparisons require an unprivileged process")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/luxo", 0700); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root.Name(), "service", "user")
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	for _, owner := range []uint16{5, 4} {
		acl := generationParentTestACL(owner)
		if err := unix.Setxattr(directory, "system.posix_acl_access", acl, 0); err != nil {
			t.Fatalf("set real POSIX ACL fixture: %v", err)
		}
		assertGenerationParentObservation(t, root, "service/user/luxo/model.gen.go")
		if owner == 4 && !errors.Is(checkGenerationParents(root, "service/user/luxo/model.gen.go"), os.ErrPermission) {
			t.Fatal("ACL denying directory search was bypassed")
		}
		var actual [128]byte
		n, err := unix.Getxattr(directory, "system.posix_acl_access", actual[:])
		if err != nil {
			t.Fatalf("read POSIX ACL after observation: %v", err)
		}
		if !bytes.Equal(actual[:n], acl) {
			t.Fatalf("type observation changed directory ACL: %x", actual[:n])
		}
	}
}

func generationParentTestACL(owner uint16) []byte {
	// POSIX ACL version2 with a named group, matching the existing ACL fixtures.
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct{ tag, permission uint16 }{
		{0x01, owner}, {0x04, 0}, {0x08, 4}, {0x10, 4}, {0x20, 0},
	} {
		acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
		acl = binary.LittleEndian.AppendUint16(acl, entry.permission)
		id := ^uint32(0)
		if entry.tag == 0x08 {
			id = uint32(os.Getegid())
		}
		acl = binary.LittleEndian.AppendUint32(acl, id)
	}
	return acl
}

func TestGenerationCheckedDestinationRetainsLeafResolution(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const parent = "service/user/luxo"
	const regular = parent + "/model.gen.go"
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(regular, []byte("retained metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	const link = parent + "/link.gen.go"
	if err := root.Symlink("model.gen.go", link); err != nil {
		t.Fatal(err)
	}
	for _, sample := range []generationEntry{
		{Path: regular, Destination: regular, Action: replaceGeneratedFile},
		{Path: parent + "/missing.gen.go", Destination: parent + "/missing.gen.go", Action: replaceGeneratedFile},
		{Path: link, Destination: regular, Action: replaceGeneratedFile},
		{Path: link, Destination: link, Action: replaceGeneratedFile},
		{Path: parent + "/" + strings.Repeat("l", 256), Action: replaceGeneratedFile},
		{Path: parent + "/\x00", Action: replaceGeneratedFile},
		{Path: "service/user/resolver/resolver.go", Action: replaceGeneratedFile},
		{Path: regular + "/model.gen.go", Action: replaceGeneratedFile},
	} {
		t.Run(sample.Path+" to "+sample.Destination, func(t *testing.T) {
			assertGenerationCheckedDestinationParity(t, root, sample)
		})
	}
	if err := root.Remove(regular); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("new-target.gen.go", regular); err != nil {
		t.Fatal(err)
	}
	entry := generationEntry{Path: regular, Destination: regular, Action: replaceGeneratedFile}
	if _, err := checkedGenerationDestination(root, entry); err == nil || !strings.Contains(err.Error(), "destination changed") {
		t.Fatalf("changed link kept the previous result: %v", err)
	}
	assertGenerationCheckedDestinationParity(t, root, entry)
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	assertGenerationCheckedDestinationParity(t, root, entry)
	if kind, err := observeGenerationLeaf(root, entry.Path); kind != generationLeafUnobserved || err != nil {
		t.Fatalf("closed root selected a leaf observation: %v, %v", kind, err)
	}
}

func assertGenerationCheckedDestinationParity(t *testing.T, root *os.Root, sample generationEntry) {
	t.Helper()
	want, wantErr := checkedGenerationDestinationWithIdentityForTest(root, sample)
	got, gotErr := checkedGenerationDestination(root, sample)
	if got != want || (gotErr == nil) != (wantErr == nil) || wantErr != nil && gotErr.Error() != wantErr.Error() {
		t.Fatalf("checked destination = (%q, %v), want (%q, %v)", got, gotErr, want, wantErr)
	}
	var stock, actual *os.PathError
	if errors.As(wantErr, &stock) && (!errors.As(gotErr, &actual) || actual.Op != stock.Op || actual.Path != stock.Path || !errors.Is(actual, stock.Err)) {
		t.Fatalf("checked destination error = %#v, want path error %#v", gotErr, stock)
	}
}

func TestGenerationCheckedDestinationDiscardsUnusedLeafMetadata(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("stack-based syscall paths are enabled on amd64 and arm64")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const parent = "service/user/luxo"
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(parent+"/existing.gen.go", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"existing.gen.go", "missing.gen.go"} {
		t.Run(name, func(t *testing.T) {
			path := parent + "/" + name
			entry := generationEntry{Path: path, Destination: path, Action: replaceGeneratedFile}
			measure := func(check func(*os.Root, generationEntry) (string, error)) float64 {
				return testing.AllocsPerRun(25, func() {
					if got, err := check(root, entry); got != path || err != nil {
						t.Fatalf("checked destination = (%q, %v)", got, err)
					}
				})
			}
			stock := measure(checkedGenerationDestinationWithIdentityForTest)
			actual := measure(checkedGenerationDestination)
			t.Logf("full metadata: %g allocations, checked path: %g", stock, actual)
			if actual >= stock {
				t.Fatalf("checked path allocations = %g, want less than %g", actual, stock)
			}
		})
	}
}

func checkedGenerationDestinationWithIdentityForTest(root *os.Root, entry generationEntry) (string, error) {
	actual, err := resolveGenerationDestination(root, entry.Path, entry.Action)
	if err != nil {
		return "", err
	}
	if actual.path != entry.Destination {
		return "", errors.New("generation destination changed since preparation")
	}
	return actual.path, checkGenerationParents(root, actual.path)
}

func TestGenerationCheckedDestinationKeepsLeafPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("POSIX permission comparisons require an unprivileged process")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const parent = "service/user/luxo"
	if err := root.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root.Name(), parent)
	t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
	if err := os.Chmod(directory, 0400); err != nil {
		t.Fatal(err)
	}
	path := parent + "/model.gen.go"
	sample := generationEntry{Path: path, Destination: path, Action: replaceGeneratedFile}
	assertGenerationCheckedDestinationParity(t, root, sample)
	if got, err := checkedGenerationDestination(root, sample); got != "" || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("leaf error = (%q, %v), want permission denied", got, err)
	}
}

const generationLeafFaultChild = "LUXO_TEST_GEN_LEAF_FAULT_CHILD"
const generationLeafFaultPath = "service/user/luxo/model.gen.go"

func TestGenerationParentLookupFallsBackAfterOptionalRootCloseFailure(t *testing.T) {
	const mode = "LUXO_TEST_GEN_PARENT_ROOT_CLOSE"
	scenario := os.Getenv(mode)
	if scenario == "" {
		for _, name := range []string{"complete", "incomplete"} {
			t.Run(name, func(t *testing.T) {
				runGenerationApplyIdentityChild(t, "^TestGenerationParentLookupFallsBackAfterOptionalRootCloseFailure$", mode+"="+name, t.TempDir())
			})
		}
		return
	}
	if os.Getenv(generationApplyIdentityFaultChild+"_PARENT") != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("parent close fault requires the explicit single-thread child")
	}
	root := openPublicationTestRoot(t)
	if scenario == "complete" {
		if err := root.MkdirAll(filepath.Dir(generationLeafFaultPath), 0700); err != nil {
			t.Fatal(err)
		}
	} else {
		writeCoverageFile(t, "service/user", "not a directory")
	}
	runtime.LockOSThread()
	optionalFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Close(optionalFD); err != nil {
		t.Fatal(err)
	}
	installGenerationLeafFaults(t, optionalFD, -1)
	err = checkGenerationParents(root, generationLeafFaultPath)
	if scenario == "complete" && err != nil {
		t.Errorf("optional root failure rejected valid parents: %v", err)
	}
	if scenario == "incomplete" && (!errors.Is(err, errGenerationParentChanged) || !errors.Is(err, unix.EIO)) {
		t.Errorf("incomplete observation lost a path or close error: %v", err)
	}
	if _, err := unix.FcntlInt(uintptr(optionalFD), unix.F_GETFD, 0); err != nil {
		t.Fatalf("test did not exercise the optional close: %v", err)
	}
}

func TestGenerationCheckedDestinationKeepsTerminalStatFault(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("the stack-based leaf observation is available on Linux amd64 and arm64")
	}
	if parent := os.Getenv(generationLeafFaultChild); parent != "" {
		if parent != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
			t.Fatal("leaf fault requires the explicit single-thread child")
		}
		testGenerationLeafFaultChild(t)
		return
	}
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, filepath.Dir(generationLeafFaultPath)), 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, executable, "-test.run=^TestGenerationCheckedDestinationKeepsTerminalStatFault$", "-test.v")
	child.Dir = directory
	child.Env = append(os.Environ(), "GOMAXPROCS=1", generationLeafFaultChild+"="+strconv.Itoa(os.Getpid()))
	if output, err := child.CombinedOutput(); err != nil || !bytes.Contains(output, []byte("confirmed terminal EINTR with root close fault")) {
		t.Fatalf("isolated terminal fault: %v\n%s", err, output)
	}
}

func testGenerationLeafFaultChild(t *testing.T) {
	t.Helper()
	// The filter applies to this child thread only, until process exit.
	runtime.LockOSThread()
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if kind, err := observeGenerationLeaf(root, generationLeafFaultPath); kind != generationLeafDirect || err != nil {
		t.Fatalf("unfiltered missing leaf: %v, %v", kind, err)
	}
	var slots [3]int
	for i := range slots {
		slots[i], err = unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, fd := range slots {
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
	// The leaf walk keeps slot 0 for the optional root. It reuses the first
	// child slot for the leaf's parent after opening the second child slot.
	installGenerationLeafFaults(t, slots[0], slots[1])
	kind, err := observeGenerationLeaf(root, generationLeafFaultPath)
	var pathErr *os.PathError
	if kind != generationLeafUnobserved || !errors.As(err, &pathErr) || pathErr.Op != "statat" ||
		pathErr.Path != generationLeafFaultPath || !errors.Is(pathErr.Err, unix.EINTR) {
		t.Fatalf("authoritative terminal fault = %v, %v", kind, err)
	}
	if _, err := unix.FcntlInt(uintptr(slots[0]), unix.F_GETFD, 0); err != nil {
		t.Fatalf("root close fault was not observed on descriptor %d: %v", slots[0], err)
	}
	t.Log("confirmed terminal EINTR with root close fault")
}

func installGenerationLeafFaults(t *testing.T, rootFD, terminalFD int) {
	t.Helper()
	// Both fds were reserved by this child. Other syscall arguments pass.
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0}, // syscall number
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(generationParentFstatatTrap), Jf: 3},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16}, // descriptor argument
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(terminalFD), Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EINTR)},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_CLOSE, Jf: 3},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: uint32(rootFD), Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EIO)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER,
		uintptr(unsafe.Pointer(&program)), 0, 0, 0)
	runtime.KeepAlive(filter)
	if errno != 0 {
		t.Fatalf("isolated leaf fixture cannot install descriptor fault filter: %v", errno)
	}
}
