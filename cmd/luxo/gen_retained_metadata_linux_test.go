package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/light-speak/luxo/internal/filepublish"
	"golang.org/x/sys/unix"
)

const retainedMetadataPath = "service/user/luxo/nested/output.gen.go"

func retainedMetadataFixture(t *testing.T) (*os.Root, os.FileInfo, []byte) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.MkdirAll(filepath.Dir(retainedMetadataPath), 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("retained bytes")
	if err := root.WriteFile(retainedMetadataPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := root.Lstat(retainedMetadataPath)
	if err != nil {
		t.Fatal(err)
	}
	return root, info, data
}

// This is the exact pre-change final observation and comparison sequence.
func stockRetainedMetadataComparison(root *os.Root, path string, expected os.FileInfo, data []byte) (bool, error) {
	current, err := generationPathInfo(root, path)
	if err != nil || !sameGenerationOutputObservation(expected, current) {
		return false, err
	}
	return filepublish.ObservedContentsEqual(root, path, current, data)
}

func assertRetainedMetadataParity(t *testing.T, root *os.Root, path string, expected os.FileInfo, data []byte) {
	t.Helper()
	want, wantErr := stockRetainedMetadataComparison(root, path, expected, data)
	got, gotErr := retainedGenerationContentsEqual(root, path, expected, data)
	if got != want || (gotErr == nil) != (wantErr == nil) || gotErr != nil && gotErr.Error() != wantErr.Error() {
		t.Fatalf("final observation differs: got %v,%v; stock %v,%v", got, gotErr, want, wantErr)
	}
}

func TestRetainedMetadataAvoidsFreshFileInfoAllocation(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	root, expected, data := retainedMetadataFixture(t)
	stock := testing.AllocsPerRun(20, func() {
		if same, err := stockRetainedMetadataComparison(root, retainedMetadataPath, expected, data); !same || err != nil {
			t.Fatalf("stock: %v,%v", same, err)
		}
	})
	got := testing.AllocsPerRun(20, func() {
		if same, err := retainedGenerationContentsEqual(root, retainedMetadataPath, expected, data); !same || err != nil {
			t.Fatalf("candidate: %v,%v", same, err)
		}
	})
	t.Logf("same-call final observation allocations: stock=%v candidate=%v", stock, got)
	limit := stock - 1
	if got > limit {
		t.Fatalf("final observation allocated %v times, limit %v (stock %v)", got, limit, stock)
	}
}

func TestGenerationComparisonReducesPathObservationAllocations(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	root, _, data := retainedMetadataFixture(t)
	for _, path := range []string{"service/user/luxo/other.gen.go", retainedMetadataPath} {
		t.Run(path, func(t *testing.T) {
			if err := root.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			info, err := root.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			allocations := func(compare func(*os.Root, string, os.FileInfo, []byte) (bool, error)) float64 {
				return testing.AllocsPerRun(20, func() {
					if same, err := compare(root, path, info, data); !same || err != nil {
						t.Fatalf("compare: %v, %v", same, err)
					}
				})
			}
			stock := allocations(filepublish.ObservedContentsEqual)
			candidate := allocations(compareGenerationFileContents)
			t.Logf("post-read path check allocations: stock=%v candidate=%v", stock, candidate)
			if candidate >= stock {
				t.Fatalf("post-read path check allocated %v times, stock %v", candidate, stock)
			}
		})
	}
}

func TestGenerationComparisonPreservesObservedPostReadChanges(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	for _, sample := range []struct {
		name string
		edit func(*os.Root) error
		same bool
		op   string
	}{
		{"mode", func(root *os.Root) error { return root.Chmod(retainedMetadataPath, 0400) }, false, ""},
		{"size", func(root *os.Root) error { return root.WriteFile(retainedMetadataPath, []byte("short"), 0600) }, false, ""},
		{"mtime", func(root *os.Root) error {
			stamp := time.Unix(2000000000, 123456789)
			return root.Chtimes(retainedMetadataPath, stamp, stamp)
		}, false, ""},
		{"missing", func(root *os.Root) error { return root.Remove(retainedMetadataPath) }, false, "statat"},
		{"leaf link", func(root *os.Root) error {
			if err := root.Rename(retainedMetadataPath, retainedMetadataPath+".old"); err != nil {
				return err
			}
			return root.Symlink(filepath.Base(retainedMetadataPath)+".old", retainedMetadataPath)
		}, false, "publish"},
		{"linked parent", func(root *os.Root) error {
			parent := filepath.Dir(retainedMetadataPath)
			if err := root.Rename(parent, parent+".old"); err != nil {
				return err
			}
			return root.Symlink(filepath.Base(parent)+".old", parent)
		}, true, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			root, expected, data := retainedMetadataFixture(t)
			probed := false
			same, err := filepublish.ObservedContentsEqualWithPathCheck(root, retainedMetadataPath, expected, data,
				func(root *os.Root, path string, observed os.FileInfo) (filepublish.ObservedPathStatus, error) {
					probed = true
					if err := sample.edit(root); err != nil {
						t.Fatal(err)
					}
					return observeComparisonPath(root, path, observed)
				})
			if !probed || same != sample.same {
				t.Fatalf("post-read comparison = %v, %v, checked=%v", same, err, probed)
			}
			if sample.op == "" && err != nil {
				t.Fatal(err)
			}
			if sample.op != "" {
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || pathErr.Op != sample.op {
					t.Fatalf("post-read error = %v, want operation %q", err, sample.op)
				}
				if sample.op == "statat" && (pathErr.Path != retainedMetadataPath || !errors.Is(pathErr.Err, unix.ENOENT)) {
					t.Fatalf("terminal missing error differed: %+v", pathErr)
				}
			}
		})
	}
}

func TestGenerationComparisonDoesNotRetryAnObservedReplacement(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	root, expected, data := retainedMetadataFixture(t)
	same, err := filepublish.ObservedContentsEqualWithPathCheck(root, retainedMetadataPath, expected, data,
		func(root *os.Root, path string, observed os.FileInfo) (filepublish.ObservedPathStatus, error) {
			if err := root.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			status, err := observeComparisonPath(root, path, observed)
			if restoreErr := root.Rename(path+".old", path); restoreErr != nil {
				t.Fatal(restoreErr)
			}
			return status, err
		})
	var pathErr *os.PathError
	if same || !errors.As(err, &pathErr) || pathErr.Op != "publish" {
		t.Fatalf("observed replacement was lost: %v, %v", same, err)
	}
}

func TestGenerationComparisonTerminalFailureBeforeClose(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	const mode = "LUXO_TEST_GEN_COMPARISON_PATH_FAULT"
	if os.Getenv(mode) == "" {
		runGenerationApplyIdentityChild(t, "^TestGenerationComparisonTerminalFailureBeforeClose$", mode+"=1", t.TempDir())
		return
	}
	requireCLIFaultChild(t)
	writeCoverageFile(t, generationLeafFaultPath, "generated content")
	root := openPublicationTestRoot(t)
	expected, err := root.Lstat(generationLeafFaultPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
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
	installGenerationLeafFaults(t, slots[0], slots[1])
	state, err := observeComparisonPath(root, generationLeafFaultPath, expected)
	var pathErr *os.PathError
	if state != filepublish.ComparisonPathUnobserved || !errors.As(err, &pathErr) ||
		pathErr.Op != "statat" || pathErr.Path != generationLeafFaultPath || !errors.Is(err, unix.EINTR) {
		t.Fatalf("post-read comparison lost the terminal error: %v, %v", state, err)
	}
	if _, err := unix.FcntlInt(uintptr(slots[0]), unix.F_GETFD, 0); err != nil {
		t.Fatalf("close fault was not observed: %v", err)
	}
}

func TestRetainedMetadataKeepsFreshBoundaries(t *testing.T) {
	for _, sample := range []struct {
		name   string
		mutate func(*os.Root) error
	}{
		{"unchanged", func(*os.Root) error { return nil }},
		{"same-sized changed contents", func(root *os.Root) error { return root.WriteFile(retainedMetadataPath, []byte("modified bytes"), 0600) }},
		{"size", func(root *os.Root) error { return root.WriteFile(retainedMetadataPath, []byte("short"), 0600) }},
		{"mode", func(root *os.Root) error { return root.Chmod(retainedMetadataPath, 0640) }},
		{"mtime seconds and nanoseconds", func(root *os.Root) error {
			stamp := time.Unix(2000000000, 123456789)
			return os.Chtimes(filepath.Join(root.Name(), retainedMetadataPath), stamp, stamp)
		}},
		{"missing", func(root *os.Root) error { return root.Remove(retainedMetadataPath) }},
		{"different inode", func(root *os.Root) error {
			if err := root.Rename(retainedMetadataPath, retainedMetadataPath+".old"); err != nil {
				return err
			}
			return root.WriteFile(retainedMetadataPath, []byte("retained bytes"), 0600)
		}},
		{"nonregular leaf", func(root *os.Root) error {
			if err := root.Remove(retainedMetadataPath); err != nil {
				return err
			}
			return root.Mkdir(retainedMetadataPath, 0700)
		}},
		{"leaf link", func(root *os.Root) error {
			if err := root.Rename(retainedMetadataPath, retainedMetadataPath+".old"); err != nil {
				return err
			}
			return root.Symlink("output.gen.go.old", retainedMetadataPath)
		}},
		{"linked parent", func(root *os.Root) error {
			if err := root.Rename("service/user/luxo/nested", "service/user/luxo/original"); err != nil {
				return err
			}
			return root.Symlink("original", "service/user/luxo/nested")
		}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			root, expected, data := retainedMetadataFixture(t)
			if err := sample.mutate(root); err != nil {
				t.Fatal(err)
			}
			assertRetainedMetadataParity(t, root, retainedMetadataPath, expected, data)
		})
	}
}

func TestRetainedMetadataKeepsPermissionsAndStockPaths(t *testing.T) {
	root, expected, data := retainedMetadataFixture(t)
	for _, path := range []string{"service/user/luxo/./nested/output.gen.go", "service/user/luxo/nested/output.gen.go\x00", ""} {
		assertRetainedMetadataParity(t, root, path, expected, data)
	}
	for _, path := range []string{"flat", "service/one", "service/user/two"} {
		if err := root.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		info, err := root.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		assertRetainedMetadataParity(t, root, path, info, data)
	}
	directoryInfo, err := root.Lstat(filepath.Dir(retainedMetadataPath))
	if err != nil {
		t.Fatal(err)
	}
	assertRetainedMetadataParity(t, root, retainedMetadataPath, directoryInfo, data)
	assertRetainedMetadataParity(t, root, retainedMetadataPath, retainedMetadataWrappedInfo{expected}, data)
	if os.Geteuid() != 0 {
		directory := filepath.Join(root.Name(), "service/user")
		t.Cleanup(func() { _ = os.Chmod(directory, 0700) })
		for _, mode := range []os.FileMode{0100, 0400, 0000} {
			if err := os.Chmod(directory, mode); err != nil {
				t.Fatal(err)
			}
			assertRetainedMetadataParity(t, root, retainedMetadataPath, expected, data)
			if err := os.Chmod(directory, 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	assertRetainedMetadataParity(t, root, retainedMetadataPath, expected, data)
}

type retainedMetadataWrappedInfo struct{ os.FileInfo }

func TestRetainedMetadataKeepsFullMode(t *testing.T) {
	root, _, data := retainedMetadataFixture(t)
	for _, mode := range []os.FileMode{0600, 0600 | os.ModeSetuid, 0600 | os.ModeSetgid, 0600 | os.ModeSticky} {
		if err := root.Chmod(retainedMetadataPath, mode); err != nil {
			t.Fatal(err)
		}
		expected, err := root.Lstat(retainedMetadataPath)
		if err != nil {
			t.Fatal(err)
		}
		if expected.Mode() != mode {
			t.Fatalf("fixture mode = %v, want %v", expected.Mode(), mode)
		}
		assertRetainedMetadataParity(t, root, retainedMetadataPath, expected, data)
	}
}

func TestRetainedMetadataKeepsWideTimestamps(t *testing.T) {
	root, _, data := retainedMetadataFixture(t)
	stamp := time.Date(2400, time.January, 1, 0, 0, 0, 123456789, time.UTC)
	original := observeRetainedMetadataTimestamp(t, root, stamp)
	assertRetainedMetadataParity(t, root, retainedMetadataPath, original, data)
	observeRetainedMetadataTimestamp(t, root, stamp.Add(time.Nanosecond))
	assertRetainedMetadataParity(t, root, retainedMetadataPath, original, data)
	if same, err := retainedGenerationContentsEqual(root, retainedMetadataPath, original, data); same || err != nil {
		t.Fatalf("comparison accepted a one-nanosecond change: %v, %v", same, err)
	}
}

func observeRetainedMetadataTimestamp(t *testing.T, root *os.Root, want time.Time) os.FileInfo {
	t.Helper()
	path := filepath.Join(root.Name(), retainedMetadataPath)
	err := setRetainedMetadataTimestamp(path, want)
	if errors.Is(err, unix.ERANGE) || errors.Is(err, unix.EOVERFLOW) || errors.Is(err, unix.EINVAL) {
		t.Skipf("fixture cannot store %v: %v", want, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	current, err := root.Lstat(retainedMetadataPath)
	if err != nil {
		t.Fatal(err)
	}
	if !current.ModTime().Equal(want) {
		t.Skipf("fixture stored %v instead of %v", current.ModTime(), want)
	}
	return current
}

func setRetainedMetadataTimestamp(path string, stamp time.Time) error {
	value, err := unix.TimeToTimespec(stamp)
	if err != nil {
		return err
	}
	// os.Chtimes converts through UnixNano, which wraps the year-2400 value.
	return unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{value, value}, 0)
}

const retainedMetadataFDChild = "LUXO_TEST_RETAINED_METADATA_FD"

func TestRetainedMetadataReleasesOptionalDescriptors(t *testing.T) {
	if raw := os.Getenv(retainedMetadataFDChild); raw != "" {
		allowance, err := strconv.Atoi(raw)
		if err != nil || allowance < 0 || allowance > 3 {
			t.Fatal("invalid descriptor allowance")
		}
		root, expected, data := retainedMetadataFixture(t)
		held := occupyGenerationTestDescriptors(t, 0)
		if len(held) < allowance {
			t.Fatal("insufficient occupied descriptors")
		}
		for _, file := range held[len(held)-allowance:] {
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		assertRetainedMetadataParity(t, root, retainedMetadataPath, expected, data)
		var reopened []*os.File
		for range allowance {
			file, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatalf("optional descriptor leaked: %v", err)
			}
			reopened = append(reopened, file)
		}
		for _, file := range reopened {
			_ = file.Close()
		}
		for _, file := range held {
			_ = file.Close()
		}
		return
	}
	for _, allowance := range []string{"0", "1", "2", "3"} {
		t.Run(allowance, func(t *testing.T) {
			runGenerationApplyIdentityChild(t, "^TestRetainedMetadataReleasesOptionalDescriptors$", retainedMetadataFDChild+"="+allowance, "")
		})
	}
}

const retainedMetadataFaultChild = "LUXO_TEST_RETAINED_METADATA_FAULT"

func TestRetainedMetadataKeepsTerminalStatErrorBeforeClose(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on Linux amd64 and arm64")
	}
	if os.Getenv(retainedMetadataFaultChild) == "" {
		runGenerationApplyIdentityChild(t, "^TestRetainedMetadataKeepsTerminalStatErrorBeforeClose$", retainedMetadataFaultChild+"=1", "")
		return
	}
	if os.Getenv(generationApplyIdentityFaultChild+"_PARENT") != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("fault requires the explicit single-thread child")
	}
	runtime.LockOSThread()
	root, expected, data := retainedMetadataFixture(t)
	var slots [3]int
	for i := range slots {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
		slots[i] = fd
	}
	for _, fd := range slots {
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
	// The optional root uses slot0; the four fresh parent opens alternate
	// slot1/slot2 and end in slot2. No unrelated I/O runs on this thread.
	installGenerationLeafFaults(t, slots[0], slots[2])
	same, err := retainedGenerationContentsEqual(root, retainedMetadataPath, expected, data)
	var pathErr *os.PathError
	if same || !errors.As(err, &pathErr) || pathErr.Op != "statat" || pathErr.Path != retainedMetadataPath || !errors.Is(pathErr.Err, unix.EINTR) {
		t.Fatalf("terminal stat error/order changed: same=%v error=%v", same, err)
	}
}
