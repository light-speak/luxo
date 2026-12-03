package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

type generationRecord struct {
	name          string
	device, inode uint64
	mode          uint32
}

func (record generationRecord) Name() string { return record.name }

func isRegularGenerationRecord(record generationRecord) bool {
	return record.mode&unix.S_IFMT == unix.S_IFREG
}

func refreshGenerationRecord(_ *os.Root, record generationRecord) (generationRecord, error) {
	return record, nil
}

// The directory is opened for this inventory alone. Its descriptor supplies
// both iteration and fresh no-follow metadata, matching Root-opened Readdir.
func readGenerationRecordDirectory(directory *os.File) (records []generationRecord, err error) {
	conn, err := directory.SyscallConn()
	if err != nil {
		return nil, err
	}
	if controlErr := conn.Control(func(fd uintptr) {
		records, err = readGenerationRecordDirectoryAt(int(fd), directory.Name())
	}); controlErr != nil {
		return nil, &os.PathError{Op: "readdirent", Path: directory.Name(), Err: controlErr}
	}
	return records, err
}

func readGenerationRecordDirectoryAt(fd int, path string) ([]generationRecord, error) {
	var buffer [8192]byte
	var names strings.Builder
	var records []generationRecord
	for {
		var count int
		err := retryGenerationInventoryIO(func() error {
			var readErr error
			count, readErr = unix.ReadDirent(fd, buffer[:])
			return readErr
		})
		if err != nil {
			return nil, &os.PathError{Op: "readdirent", Path: path, Err: err}
		}
		if count == 0 {
			return records, nil
		}
		records, err = appendGenerationDirectoryBatch(fd, path, buffer[:count], &names, records)
		if err != nil {
			return nil, err
		}
	}
}

func appendGenerationDirectoryBatch(fd int, path string, data []byte, names *strings.Builder, records []generationRecord) ([]generationRecord, error) {
	for len(data) != 0 {
		raw, tail, err := generationDirentName(data)
		if err != nil {
			return nil, &os.PathError{Op: "readdirent", Path: path, Err: err}
		}
		data = tail
		if string(raw) == "." || string(raw) == ".." {
			continue
		}
		// The synchronous stat copies its CString and never retains this name.
		info, err := generationInventoryStat(fd, unsafe.String(unsafe.SliceData(raw), len(raw)))
		switch err {
		case unix.ENOENT:
			continue // The name vanished between enumeration and stat.
		case nil:
		default:
			return nil, &os.PathError{Op: "fstatat", Path: path + "/" + string(raw), Err: err}
		}
		// Builder strings remain valid across subsequent appends and growth.
		start := names.Len()
		names.Write(raw)
		records = append(records, generationRecord{
			name: names.String()[start:], device: uint64(info.Dev), inode: uint64(info.Ino), mode: uint32(info.Mode),
		})
	}
	return records, nil
}

func generationInventoryStat(fd int, name string) (unix.Stat_t, error) {
	var info unix.Stat_t
	err := retryGenerationInventoryIO(func() error {
		return statGenerationParentAt(fd, name, &info)
	})
	return info, err
}

func retryGenerationInventoryIO(call func() error) error {
	for {
		err := call()
		if err != unix.EINTR {
			return err
		}
	}
}

func generationDirentName(data []byte) (name, tail []byte, err error) {
	// Read the native ABI fields without unaligned pointer access. Linux can
	// report real directory entries with an inode number of zero.
	const lengthOffset = int(unsafe.Offsetof(unix.Dirent{}.Reclen))
	const nameOffset = int(unsafe.Offsetof(unix.Dirent{}.Name))
	if len(data) <= nameOffset {
		return nil, nil, unix.EIO
	}
	size := int(binary.NativeEndian.Uint16(data[lengthOffset:]))
	if size <= nameOffset || size > len(data) {
		return nil, nil, unix.EIO
	}
	raw := data[nameOffset:size]
	end := bytes.IndexByte(raw, 0)
	if end < 1 || bytes.IndexByte(raw[:end], '/') >= 0 {
		return nil, nil, unix.EIO
	}
	return raw[:end], data[size:], nil
}
