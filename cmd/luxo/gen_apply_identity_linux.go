package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type generationApplyIdentity struct {
	device, inode       uint64
	present, comparable bool
}

func generationApplyIdentityMatches(root *os.Root, transaction *generationTransaction, entry *generationEntry, destination string) (bool, bool, error) {
	// Shallow paths, including Compose outputs, keep the original reads.
	if entry.Action != replaceGeneratedFile || generationParentFstatatTrap == 0 || strings.Count(destination, "/") < 3 || strings.IndexByte(destination, 0) >= 0 || !validGenerationPath(destination) {
		return stockGenerationApplyIdentityMatches(root, transaction, entry, destination)
	}
	var directory *os.File
	defer closeGenerationApplyDirectory(&directory)
	current, err := readObservedGenerationApplyIdentity(root, &directory, destination, "", true)
	if err != nil {
		return false, false, err
	}
	var original generationApplyIdentity
	if entry.Backup != "" {
		path := generationRecordPath(transaction, entry.Backup, entry.backupRecordPath)
		observe := validGenerationPrivateName(transaction.path) && validGenerationAnchor(entry.Backup, "old-")
		original, err = readObservedGenerationApplyIdentity(root, &directory, path, entry.Backup, observe)
		if err != nil {
			return false, false, err
		}
	}
	matches := current.present == original.present && (!current.present || current.comparable && original.comparable && current.device == original.device && current.inode == original.inode)
	return original.present, matches, nil
}

// Keep the raw stat buffer out of the shallow fallback's stack frame.
//
//go:noinline
func readObservedGenerationApplyIdentity(root *os.Root, directory **os.File, path, anchor string, observe bool) (generationApplyIdentity, error) {
	if !observe || strings.IndexByte(path, 0) >= 0 {
		closeGenerationApplyDirectory(directory)
		return readStockGenerationApplyIdentity(root, path, anchor)
	}
	if *directory == nil {
		file, err := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
		if err != nil {
			return readStockGenerationApplyIdentity(root, path, anchor)
		}
		*directory = file
	}
	// Reuse only the project root. The walker opens and closes every child
	// directory independently and observes the terminal name afresh.
	var info unix.Stat_t
	kind, statErr, _ := generationPathKindAtWithStat(int((*directory).Fd()), path, false, &info)
	// A completed terminal stat outranks temporary Close failures. Otherwise
	// release every optional descriptor before the original rooted fallback.
	if kind == 0 && statErr == nil {
		closeGenerationApplyDirectory(directory)
		return readStockGenerationApplyIdentity(root, path, anchor)
	}
	if statErr == unix.ENOENT && anchor == "" {
		return generationApplyIdentity{}, nil
	}
	if statErr != nil {
		return generationApplyIdentity{}, &os.PathError{Op: "statat", Path: path, Err: statErr}
	}
	if anchor != "" && kind != unix.S_IFREG {
		return generationApplyIdentity{}, fmt.Errorf("generation recovery anchor %q is not a regular file", anchor)
	}
	return generationApplyIdentity{device: uint64(info.Dev), inode: uint64(info.Ino), present: true, comparable: true}, nil
}

func closeGenerationApplyDirectory(directory **os.File) {
	if *directory != nil {
		_ = (*directory).Close()
		*directory = nil
	}
}

func readStockGenerationApplyIdentity(root *os.Root, path, anchor string) (generationApplyIdentity, error) {
	var info os.FileInfo
	var err error
	if anchor == "" {
		info, err = generationPathInfo(root, path)
	} else {
		info, err = generationAnchorAt(root, path, anchor)
	}
	if err != nil || info == nil {
		return generationApplyIdentity{}, err
	}
	identity := generationApplyIdentity{present: true}
	actual, ok := info.Sys().(*syscall.Stat_t)
	if ok && actual != nil && os.SameFile(info, info) {
		identity.device, identity.inode, identity.comparable = uint64(actual.Dev), uint64(actual.Ino), true
	}
	return identity, nil
}
