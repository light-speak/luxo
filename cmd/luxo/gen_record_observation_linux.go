package main

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func openGenerationRecordObservations(root *os.Root, count int) *os.File {
	if count < 16 {
		return nil
	}
	// The records root already confines this observation to the verified
	// private directory. O_PATH adds no requirement to read directory data.
	// If the optional descriptor cannot be opened, use the original observation.
	file, err := root.OpenFile(".", unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil
	}
	return file
}

func removeObservedGenerationRecord(root *os.Root, directory *os.File, record generationRecord) error {
	if directory == nil {
		return removeGenerationRecordMatching(root, record.name, func(actual os.FileInfo) bool {
			return matchesGenerationRecord(record, actual)
		})
	}
	// All record names come from the known single-component directory entry
	// inventory. Keep Root.Remove as the only removal operation.
	var actual unix.Stat_t
	switch err := statGenerationParentAt(int(directory.Fd()), record.name, &actual); err {
	case unix.ENOENT:
		return nil
	case nil:
		if actual.Mode&unix.S_IFMT != unix.S_IFREG ||
			uint64(actual.Dev) != record.device || uint64(actual.Ino) != record.inode {
			return changedGenerationOwnedRecord(record.name)
		}
		return root.Remove(record.name)
	default:
		return &os.PathError{Op: "statat", Path: record.name, Err: err}
	}
}

func matchesGenerationRecord(record generationRecord, info os.FileInfo) bool {
	actual, ok := info.Sys().(*syscall.Stat_t)
	return ok && uint64(actual.Dev) == record.device && uint64(actual.Ino) == record.inode
}
