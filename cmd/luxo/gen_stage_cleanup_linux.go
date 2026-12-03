package main

import (
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func generationStagePathMatches(root *os.Root, path string, owned generationFileIdentity) (bool, error) {
	if canObserveRetainedGenerationMetadata(path) {
		actual, kind, err, observed := observeDeepGenerationStage(root, path)
		if observed {
			return kind != 0 && actual == owned, err
		}
	}
	return generationStagePathMatchesWithFileInfo(root, path, owned)
}

func removeGenerationStage(root *os.Root, path string, owned os.FileInfo) (bool, error) {
	if canObserveRetainedGenerationMetadata(path) && owned != nil && os.SameFile(owned, owned) {
		// SameFile only accepts os's own FileInfo. Its Linux Sys is Stat_t.
		expected := owned.Sys().(*syscall.Stat_t)
		actual, kind, err, observed := observeDeepGenerationStage(root, path)
		if observed {
			if err != nil || kind != unix.S_IFREG || actual.device != uint64(expected.Dev) || actual.inode != uint64(expected.Ino) {
				return false, err
			}
			err = root.Remove(path)
			return err == nil, err
		}
	}
	return removeGenerationStageWithFileInfo(root, path, owned)
}

// Observe a fresh deep stage pathname for anchoring or cleanup. All
// other observations and rooted mutations stay with their callers.
//
//go:noinline
func observeDeepGenerationStage(root *os.Root, path string) (generationFileIdentity, uint32, error, bool) {
	if strings.IndexByte(path, 0) >= 0 || !validGenerationPath(path) {
		return generationFileIdentity{}, 0, nil, false
	}
	directory, err := root.OpenFile(".", os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return generationFileIdentity{}, 0, nil, false
	}
	var info unix.Stat_t
	kind, statErr, _ := generationPathKindAtWithStat(int(directory.Fd()), path, false, &info)
	_ = directory.Close()
	// Fall back after an inconclusive parent walk. A completed terminal
	// stat has precedence over closing intermediate descriptors.
	if kind == 0 && statErr == nil {
		return generationFileIdentity{}, 0, nil, false
	}
	if statErr == unix.ENOENT {
		return generationFileIdentity{}, 0, nil, true
	}
	if statErr != nil {
		return generationFileIdentity{}, 0, &os.PathError{Op: "statat", Path: path, Err: statErr}, true
	}
	return generationFileIdentity{device: uint64(info.Dev), inode: uint64(info.Ino)}, kind, nil, true
}
