package main

import (
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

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
	directory, openErr := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if openErr != nil {
		return false, false, nil
	}
	var current unix.Stat_t
	kind, statErr, _ := generationPathKindAtWithStat(int(directory.Fd()), path, false, &current)
	_ = directory.Close()
	// As with Root.Lstat, a completed terminal stat outranks temporary closes.
	// Failed optional parent opens/closes release every descriptor before stock.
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
