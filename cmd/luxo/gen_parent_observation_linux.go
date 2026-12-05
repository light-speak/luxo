package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	generationParentOpenFlags    = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_CLOEXEC
	generationParentNameCapacity = 256
)

// Only deep canonical parents can amortize the optional root descriptor.
// Every type observation reopens its intermediate directories with the same
// readable, no-follow flags as Root.Lstat; no child descriptor is retained.
func observeDeepGenerationParents(root *os.Root, path string) (bool, error) {
	start, err := observeGenerationParentPrefix(root, path, false)
	observed := start != 0 && start == strings.LastIndexByte(path, '/')+1
	if observed && err != nil {
		// Verify through the stock path if the optional descriptor failed to close.
		return true, checkGenerationParentsOriginal(root, path)
	}
	return observed, err
}

// The resolver can continue past a missing prefix. Every later prefix starts
// another walk from the root so it can observe names created in the meantime.
// A link, other type, or inconclusive lookup leaves that component to the
// stock resolver.
func observeGenerationParentPrefix(root *os.Root, path string, allowMissing bool) (start int, closeErr error) {
	if strings.Count(path, "/") < 3 || strings.IndexByte(path, 0) >= 0 || !validGenerationPath(path) {
		return 0, nil
	}
	directory, err := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return 0, nil
	}
	defer func() { closeErr = errors.Join(closeErr, directory.Close()) }()
	for index := range len(path) {
		if path[index] != '/' {
			continue
		}
		kind, statErr, closeErr := walkGenerationPathKindAt(int(directory.Fd()), path[:index], true, allowMissing, nil)
		directoryObserved := statErr == nil && kind == unix.S_IFDIR
		missingObserved := allowMissing && statErr == unix.ENOENT
		if closeErr != nil || (!directoryObserved && !missingObserved) {
			return start, closeErr
		}
		start = index + 1
	}
	return start, nil
}

func checkGenerationParentsAfterObservation(root *os.Root, path string) error {
	start, err := observeSparseGenerationParents(root, path)
	if err != nil || start < 0 {
		return err
	}
	if start == 0 {
		return checkGenerationParentsOriginal(root, path)
	}
	for i := start; i < len(path); i++ {
		if path[i] == '/' {
			if err := checkGenerationParentDirectory(root, path[:i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// Reobserve every prefix from the root, even when an earlier lookup found it
// missing. Incomplete optional traversals resume stock lookups at that prefix.
func observeSparseGenerationParents(root *os.Root, path string) (int, error) {
	if generationParentFstatatTrap == 0 || strings.Count(path, "/") < 3 ||
		strings.IndexByte(path, 0) >= 0 || !validGenerationPath(path) {
		return 0, nil
	}
	directory, err := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return 0, nil
	}
	defer directory.Close()
	fd := int(directory.Fd())
	for i := range len(path) {
		if path[i] != '/' {
			continue
		}
		prefix := path[:i]
		kind, err, _ := walkGenerationPathKindAt(fd, prefix, false, true, nil)
		if err == unix.ENOENT {
			continue
		}
		if err != nil {
			return -1, &os.PathError{Op: "statat", Path: prefix, Err: err}
		}
		if kind == 0 {
			return i, nil
		}
		if kind != unix.S_IFDIR {
			return -1, fmt.Errorf("%s: %w", prefix, errGenerationParentChanged)
		}
	}
	return -1, nil
}

// The parent pass has closed its descriptor before this fresh leaf lookup.
// An inconclusive walk delegates to Root.Lstat. Once the terminal stat runs,
// its result takes priority over temporary closes, as it does in Root.Lstat.
func observeGenerationLeaf(root *os.Root, path string) (generationLeafKind, error) {
	if generationParentFstatatTrap == 0 {
		return generationLeafUnobserved, nil
	}
	directory, err := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return generationLeafUnobserved, nil
	}
	kind, statErr, _ := generationPathKindAt(int(directory.Fd()), path, false)
	_ = directory.Close()
	if statErr == unix.ENOENT {
		return generationLeafDirect, nil
	}
	if statErr != nil {
		return generationLeafUnobserved, &os.PathError{Op: "statat", Path: path, Err: statErr}
	}
	switch kind {
	case 0:
		return generationLeafUnobserved, nil
	case unix.S_IFLNK:
		return generationLeafLink, nil
	default:
		return generationLeafDirect, nil
	}
}

func generationPathKindAt(root int, path string, retryStat bool) (kind uint32, statErr, closeErr error) {
	return generationPathKindAtWithStat(root, path, retryStat, nil)
}

func generationPathKindAtWithStat(root int, path string, retryStat bool, info *unix.Stat_t) (kind uint32, statErr, closeErr error) {
	return walkGenerationPathKindAt(root, path, retryStat, false, info)
}

func walkGenerationPathKindAt(root int, path string, retryStat, acceptMissingParent bool, info *unix.Stat_t) (kind uint32, statErr, closeErr error) {
	current := root
	defer func() {
		if current != root {
			closeErr = errors.Join(closeErr, closeGenerationParentDescriptor(current, path))
		}
	}()
	remaining := path
	for {
		component, tail, more := strings.Cut(remaining, "/")
		if !more {
			if info != nil {
				err := generationEntryStatAt(current, component, retryStat, info)
				return info.Mode & unix.S_IFMT, err, nil
			}
			kind, err := generationEntryKindAt(current, component, retryStat)
			return kind, err, nil
		}
		next, err := openGenerationObservationParent(current, component)
		if err != nil {
			if acceptMissingParent && err == unix.ENOENT {
				return 0, err, nil
			}
			return 0, nil, nil
		}
		previous := current
		current = next
		if previous != root {
			if err := closeGenerationParentDescriptor(previous, path); err != nil {
				return 0, nil, err
			}
		}
		remaining = tail
	}
}

func openGenerationObservationParent(parent int, name string) (int, error) {
	for {
		fd, err := openGenerationParentAt(parent, name)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

func generationEntryKindAt(parent int, name string, retry bool) (uint32, error) {
	var info unix.Stat_t
	err := generationEntryStatAt(parent, name, retry, &info)
	return info.Mode & unix.S_IFMT, err
}

func generationEntryStatAt(parent int, name string, retry bool, info *unix.Stat_t) error {
	for {
		err := statGenerationParentAt(parent, name, info)
		if !retry || err != unix.EINTR {
			return err
		}
	}
}

func generationParentNameFitsStack(name string) bool {
	return generationParentFstatatTrap != 0 && len(name) < generationParentNameCapacity && strings.IndexByte(name, 0) < 0
}

func openGenerationParentAt(parent int, name string) (int, error) {
	if !generationParentNameFitsStack(name) {
		return unix.Openat(parent, name, generationParentOpenFlags, 0)
	}
	var path [generationParentNameCapacity]byte
	copy(path[:], name)
	fd, _, errno := syscall.Syscall6(unix.SYS_OPENAT, uintptr(parent), uintptr(unsafe.Pointer(&path[0])),
		generationParentOpenFlags|unix.O_LARGEFILE, 0, 0, 0)
	if errno != 0 {
		return int(fd), errno
	}
	return int(fd), nil
}

func statGenerationParentAt(parent int, name string, info *unix.Stat_t) error {
	if !generationParentNameFitsStack(name) {
		return unix.Fstatat(parent, name, info, unix.AT_SYMLINK_NOFOLLOW)
	}
	var path [generationParentNameCapacity]byte
	copy(path[:], name)
	// The scheduled Syscall6 keeps both direct pointer arguments live through the call.
	_, _, errno := syscall.Syscall6(generationParentFstatatTrap, uintptr(parent), uintptr(unsafe.Pointer(&path[0])),
		uintptr(unsafe.Pointer(info)), unix.AT_SYMLINK_NOFOLLOW, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func closeGenerationParentDescriptor(fd int, path string) error {
	if err := unix.Close(fd); err != nil {
		return &os.PathError{Op: "close", Path: path, Err: err}
	}
	return nil
}
