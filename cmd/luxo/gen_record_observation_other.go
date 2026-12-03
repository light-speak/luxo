//go:build !linux

package main

import (
	"fmt"
	"os"
	"runtime"
)

type generationRecord = os.FileInfo

func readGenerationRecordDirectory(directory *os.File) ([]generationRecord, error) {
	return directory.Readdir(-1)
}

func isRegularGenerationRecord(record generationRecord) bool {
	return record.Mode().IsRegular()
}

func refreshGenerationRecord(root *os.Root, record generationRecord) (generationRecord, error) {
	// Darwin collected no-follow metadata on the Root-opened directory.
	if runtime.GOOS == "darwin" {
		return record, nil
	}
	info, err := root.Lstat(record.Name())
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("generation transaction object changed type: %q", record.Name())
	}
	return info, nil
}

func openGenerationRecordObservations(_ *os.Root, _ int) *os.File {
	return nil
}

func removeObservedGenerationRecord(root *os.Root, _ *os.File, record generationRecord) error {
	return removeGenerationRecordMatching(root, record.Name(), func(actual os.FileInfo) bool {
		return matchesGenerationRecord(record, actual)
	})
}

func matchesGenerationRecord(record generationRecord, info os.FileInfo) bool {
	return sameGenerationPath(record, info)
}
