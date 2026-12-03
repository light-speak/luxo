package main

import (
	"encoding/binary"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func TestLinuxGenerationInventoryAvoidsTemporaryLongNameCopies(t *testing.T) {
	const count = 104
	root := openLinuxInventoryFixture(t)
	for index := range count {
		name := strings.Repeat("x", 40) + strconv.Itoa(index)
		if err := root.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	directory := openLinuxInventoryDirectory(t, root)
	data := readLinuxInventoryTestData(t, directory)
	records := make([]generationRecord, 0, count)
	allocations := testing.AllocsPerRun(10, func() {
		var names strings.Builder
		names.Grow(count * 43)
		got, err := appendGenerationDirectoryBatch(int(directory.Fd()), directory.Name(), data, &names, records[:0])
		if err != nil || len(got) != count {
			t.Fatalf("long-name inventory returned %d entries: %v", len(got), err)
		}
	})
	limit := float64(1) // Keep one owned name arena; the record slice is reused.
	if generationParentFstatatTrap == 0 {
		limit += count // The stock fallback still owns each NUL-terminated name.
	}
	if allocations > limit {
		t.Fatalf("long-name inventory allocated %g times, limit %g without temporary Go strings", allocations, limit)
	}
	t.Logf("%g allocations for %d long native names", allocations, count)
}

func TestLinuxGenerationInventoryNamesSurviveInputReuse(t *testing.T) {
	root := openLinuxInventoryFixture(t)
	want := make(map[string]generationRecord)
	for _, name := range []string{strings.Repeat("long-", 9), "native-\xff\xfe"} {
		if err := root.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
		info, err := root.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		want[name] = testGenerationRecord(info)
	}
	directory := openLinuxInventoryDirectory(t, root)
	data := readLinuxInventoryTestData(t, directory)
	var names strings.Builder
	got, err := appendGenerationDirectoryBatch(int(directory.Fd()), directory.Name(), data, &names, nil)
	if err != nil || len(got) != len(want) {
		t.Fatalf("native-byte inventory: %v, %v", got, err)
	}
	clear(data)
	for _, record := range got {
		if record != want[record.name] {
			t.Fatalf("input reuse changed a retained record: %+v", record)
		}
	}
	if err := root.WriteFile("again", nil, 0600); err != nil {
		t.Fatal(err)
	}
	next := linuxInventoryTestDirent("again\x00")
	copy(data, next)
	got, err = appendGenerationDirectoryBatch(int(directory.Fd()), directory.Name(), data[:len(next)], &names, got)
	if err != nil || len(got) != len(want)+1 || got[len(want)].name != "again" {
		t.Fatalf("reused batch returned %v, %v", got, err)
	}
	for _, record := range got[:len(want)] {
		if record != want[record.name] {
			t.Fatalf("later arena writes changed an earlier name: %+v", record)
		}
	}
}

func TestLinuxGenerationInventoryCopiesOnlyObservedNames(t *testing.T) {
	root := openLinuxInventoryFixture(t)
	name := strings.Repeat("gone-", 9)
	if err := root.WriteFile(name, nil, 0600); err != nil {
		t.Fatal(err)
	}
	directory := openLinuxInventoryDirectory(t, root)
	data := readLinuxInventoryTestData(t, directory)
	if err := root.Remove(name); err != nil {
		t.Fatal(err)
	}
	var names strings.Builder
	got, err := appendGenerationDirectoryBatch(int(directory.Fd()), directory.Name(), data, &names, nil)
	if err != nil || len(got) != 0 || names.Len() != 0 || names.Cap() != 0 {
		t.Fatalf("vanished names were copied: %v, %v, arena %d/%d", got, err, names.Len(), names.Cap())
	}
	for _, item := range []struct {
		fd   int
		name string
	}{
		{-1, name},
		{int(directory.Fd()), strings.Repeat("x", generationParentNameCapacity+32)},
	} {
		_, want := generationInventoryStat(item.fd, item.name)
		data := linuxInventoryTestDirent(item.name + "\x00")
		got, err := appendGenerationDirectoryBatch(item.fd, directory.Name(), data, &names, nil)
		clear(data)
		if errors.Is(want, unix.ENOENT) {
			if err != nil || len(got) != 0 || names.Len() != 0 || names.Cap() != 0 {
				t.Fatalf("missing fallback name was retained: %v, %v", got, err)
			}
			continue
		}
		var pathErr *os.PathError
		if want == nil || !errors.Is(err, want) || !errors.As(err, &pathErr) || pathErr.Op != "fstatat" ||
			pathErr.Path != directory.Name()+"/"+item.name || len(got) != 0 || names.Len() != 0 || names.Cap() != 0 {
			t.Fatalf("failed stat changed its error or copied a name: %v, %v (want %v)", got, err, want)
		}
	}
}

func readLinuxInventoryTestData(t *testing.T, directory *os.File) []byte {
	t.Helper()
	var data []byte
	var buffer [8192]byte
	for {
		count, err := unix.ReadDirent(int(directory.Fd()), buffer[:])
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			return data
		}
		data = append(data, buffer[:count]...)
	}
}

func linuxInventoryTestDirent(name string) []byte {
	const lengthOffset = int(unsafe.Offsetof(unix.Dirent{}.Reclen))
	const nameOffset = int(unsafe.Offsetof(unix.Dirent{}.Name))
	data := make([]byte, nameOffset+len(name))
	binary.NativeEndian.PutUint16(data[lengthOffset:], uint16(len(data)))
	copy(data[nameOffset:], name)
	return data
}

func TestLinuxGenerationInventoryAvoidsPerRecordHeapObjects(t *testing.T) {
	const count = 256
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	records, err := transaction.openRecordsRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer records.Close()
	for index := range count {
		if err := records.WriteFile("old-"+strconv.Itoa(index), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	allocations := testing.AllocsPerRun(10, func() {
		entries, err := listGenerationRecords(records, transaction)
		if err != nil || len(entries) != count {
			t.Fatalf("inventory has %d records, want %d: %v", len(entries), count, err)
		}
	})
	// Where the stack pathname helper is available, the inventory shares
	// its name storage without allocating a syscall buffer for each entry.
	limit := float64(count + count/4)
	if generationParentFstatatTrap != 0 {
		limit = count / 4
	}
	if allocations >= limit {
		t.Fatalf("inventory allocated %g times for %d records (limit %g)", allocations, count, limit)
	}
	t.Logf("%g allocations for %d records", allocations, count)
}

func TestLinuxGenerationInventoryMatchesDescriptorReaddir(t *testing.T) {
	root := openLinuxInventoryFixture(t)
	for index := range 512 {
		if err := root.WriteFile("old-"+strconv.Itoa(index), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"raw-\xff", strings.Repeat("x", 255)} {
		if err := root.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Symlink("old-0", "link"); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir("directory", 0700); err != nil {
		t.Fatal(err)
	}
	stock := openLinuxInventoryDirectory(t, root)
	want, err := stock.Readdir(-1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readGenerationRecordDirectory(openLinuxInventoryDirectory(t, root))
	if err != nil || len(got) != len(want) || len(want) != 516 {
		t.Fatalf("inventory lengths: got %d, expected %d: %v", len(got), len(want), err)
	}
	for index, info := range want {
		if got[index] != testGenerationRecord(info) {
			t.Fatalf("entry #%d: got %+v, expected %+v", index, got[index], testGenerationRecord(info))
		}
	}
}

func TestLinuxGenerationInventorySkipsVanishedName(t *testing.T) {
	root := openLinuxInventoryFixture(t)
	for _, name := range []string{"vanished", "kept"} {
		if err := root.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	directory := openLinuxInventoryDirectory(t, root)
	fd := int(directory.Fd())
	var data [8192]byte
	count, err := unix.ReadDirent(fd, data[:])
	if err != nil || count == 0 {
		t.Fatalf("enumerate fixture names: %d, %v", count, err)
	}
	if err := root.Remove("vanished"); err != nil {
		t.Fatal(err)
	}
	var names strings.Builder
	got, err := appendGenerationDirectoryBatch(fd, directory.Name(), data[:count], &names, nil)
	if err != nil || len(got) != 1 || got[0].name != "kept" {
		t.Fatalf("inventory after name vanished: %v, %v", got, err)
	}
}

func TestLinuxGenerationInventoryMatchesDescriptorErrors(t *testing.T) {
	root := openLinuxInventoryFixture(t)
	stock := openLinuxInventoryDirectory(t, root)
	compact := openLinuxInventoryDirectory(t, root)
	if err := root.WriteFile("old-0", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(root.Name(), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(root.Name(), 0700); err != nil {
				t.Error(err)
			}
		})
		_, want := stock.Readdir(-1)
		_, got := readGenerationRecordDirectory(compact)
		if !errors.Is(want, os.ErrPermission) || !errors.Is(got, os.ErrPermission) || got.Error() != want.Error() {
			t.Fatalf("stock and compact fstatat errors differ: %v and %v", want, got)
		}
	}
	if _, err := readGenerationRecordDirectoryAt(-1, "invalid descriptor"); !errors.Is(err, unix.EBADF) {
		t.Fatalf("bad descriptor read returned %v", err)
	}
	if _, err := readGenerationRecordDirectory(nil); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("missing descriptor read returned %v", err)
	}
	if err := compact.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stock.Close(); err != nil {
		t.Fatal(err)
	}
	_, want := stock.Readdir(-1)
	_, got := readGenerationRecordDirectory(compact)
	if want == nil || got == nil || got.Error() != want.Error() {
		t.Fatalf("closed descriptor errors differ: %v and %v", want, got)
	}
}

func TestLinuxGenerationInventoryRetriesInterruptedIO(t *testing.T) {
	for _, final := range []error{nil, unix.EIO} {
		calls := 0
		got := retryGenerationInventoryIO(func() error {
			calls++
			if calls <= 2 {
				return unix.EINTR
			}
			return final
		})
		if calls != 3 || got != final {
			t.Fatalf("interrupted I/O retried %d calls and returned %v, want %v", calls, got, final)
		}
	}
}

func TestLinuxGenerationInventoryRejectsMalformedDirents(t *testing.T) {
	const lengthOffset = int(unsafe.Offsetof(unix.Dirent{}.Reclen))
	const nameOffset = int(unsafe.Offsetof(unix.Dirent{}.Name))
	dirent := func(name string) []byte {
		data := make([]byte, nameOffset+len(name))
		binary.NativeEndian.PutUint16(data[lengthOffset:], uint16(len(data)))
		copy(data[nameOffset:], name)
		return data
	}
	valid := dirent("name\x00")
	name, tail, err := generationDirentName(valid)
	if err != nil || string(name) != "name" || len(tail) != 0 {
		t.Fatalf("valid zero-inode entry was lost: %q, %v", name, err)
	}
	for _, bad := range [][]byte{valid[:lengthOffset+1], valid[:len(valid)-1], make([]byte, nameOffset+1), dirent("x"), dirent("\x00"), dirent("a/b\x00")} {
		var names strings.Builder
		got, err := appendGenerationDirectoryBatch(-1, "inventory", bad, &names, nil)
		var pathErr *os.PathError
		if len(got) != 0 || !errors.Is(err, unix.EIO) || !errors.As(err, &pathErr) || pathErr.Op != "readdirent" {
			t.Fatalf("invalid dirent produced records %v and error %v", got, err)
		}
	}
}

func openLinuxInventoryFixture(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func openLinuxInventoryDirectory(t *testing.T, root *os.Root) *os.File {
	t.Helper()
	directory, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { directory.Close() })
	return directory
}
