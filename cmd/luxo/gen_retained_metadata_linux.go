package main

import (
	"os"
	"strings"
	"syscall"

	"github.com/light-speak/luxo/internal/filepublish"
	"golang.org/x/sys/unix"
)

func compareGenerationFileContents(root *os.Root, path string, expected os.FileInfo, data []byte) (bool, error) {
	if canObserveRetainedGenerationMetadata(path) {
		return filepublish.ObservedContentsEqualWithPathCheck(root, path, expected, data, observeComparisonPath)
	}
	return filepublish.ObservedContentsEqual(root, path, expected, data)
}

func observeComparisonPath(root *os.Root, path string, expected os.FileInfo) (filepublish.ObservedPathStatus, error) {
	if strings.IndexByte(path, 0) >= 0 || !validGenerationPath(path) || !os.SameFile(expected, expected) {
		return filepublish.ComparisonPathUnobserved, nil
	}
	previous := expected.Sys().(*syscall.Stat_t)
	var current unix.Stat_t
	kind, err := readRetainedGenerationStat(root, path, &current)
	if err != nil {
		return filepublish.ComparisonPathUnobserved, &os.PathError{Op: "statat", Path: path, Err: err}
	}
	if kind == 0 {
		return filepublish.ComparisonPathUnobserved, nil
	}
	if kind != unix.S_IFREG || uint64(current.Dev) != uint64(previous.Dev) || uint64(current.Ino) != uint64(previous.Ino) {
		return filepublish.ComparisonPathIdentityChanged, nil
	}
	if current.Size != previous.Size || current.Mode != previous.Mode ||
		current.Mtim.Sec != previous.Mtim.Sec || current.Mtim.Nsec != previous.Mtim.Nsec {
		return filepublish.ComparisonPathMetadataChanged, nil
	}
	return filepublish.ComparisonPathUnchanged, nil
}

func retainedGenerationPathInfo(root *os.Root, path string, expected os.FileInfo) (os.FileInfo, error) {
	if canObserveRetainedGenerationMetadata(path) {
		if observed, same, err := observeRetainedGenerationMetadata(root, path, expected); observed {
			if err != nil || !same {
				return nil, err
			}
			// Only equal metadata can substitute the caller's existing snapshot.
			return expected, nil
		}
	}
	return generationPathInfo(root, path)
}

// Keep shallow calls outside the large native observation frame.
func canObserveRetainedGenerationMetadata(path string) bool {
	separators := 0
	for index := range len(path) {
		if path[index] == '/' {
			separators++
			if separators == 3 {
				return generationParentFstatatTrap != 0
			}
		}
	}
	return false
}

// Keep the optional native observation out of shallow Compose call frames.
// No descriptor or metadata survives this single final pathname observation.
//
//go:noinline
func observeRetainedGenerationMetadata(root *os.Root, path string, expected os.FileInfo) (observed, matches bool, err error) {
	if strings.IndexByte(path, 0) >= 0 || !validGenerationPath(path) || expected == nil ||
		!os.SameFile(expected, expected) {
		return false, false, nil
	}
	// SameFile only accepts os's own FileInfo; its Linux Sys is Stat_t.
	previous := expected.Sys().(*syscall.Stat_t)
	if previous.Mode&unix.S_IFMT != unix.S_IFREG {
		return false, false, nil
	}
	var current unix.Stat_t
	kind, statErr := readRetainedGenerationStat(root, path, &current)
	if statErr == unix.ENOENT {
		return true, false, nil
	}
	if statErr != nil {
		return true, false, &os.PathError{Op: "statat", Path: path, Err: statErr}
	}
	if kind != unix.S_IFREG {
		return false, false, nil
	}
	return true, uint64(current.Dev) == uint64(previous.Dev) && uint64(current.Ino) == uint64(previous.Ino) &&
		current.Size == previous.Size && current.Mode == previous.Mode &&
		current.Mtim.Sec == previous.Mtim.Sec && current.Mtim.Nsec == previous.Mtim.Nsec, nil
}

func readRetainedGenerationStat(root *os.Root, path string, current *unix.Stat_t) (uint32, error) {
	directory, err := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return 0, nil
	}
	kind, statErr, _ := generationPathKindAtWithStat(int(directory.Fd()), path, false, current)
	_ = directory.Close()
	// As with Root.Lstat, a completed terminal stat outranks temporary closes.
	return kind, statErr
}
