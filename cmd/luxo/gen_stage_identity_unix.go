//go:build darwin || linux

package main

import (
	"os"
	"syscall"
)

type generationFileIdentity struct {
	device uint64
	inode  uint64
}

// Observe the held file without allocating a FileInfo. Preserve File.Stat's
// syscall and error shape.
func captureGenerationFileIdentity(file *os.File) (generationFileIdentity, error) {
	var info syscall.Stat_t
	if err := readGenerationFileStat(file, &info); err != nil {
		return generationFileIdentity{}, err
	}
	return generationIdentityFromStat(&info), nil
}

// Observe the current pathname with the same link following and retry as os.Stat.
func captureGenerationPathIdentity(path string) (generationFileIdentity, error) {
	var info syscall.Stat_t
	var err error = syscall.EINTR
	for err == syscall.EINTR {
		err = syscall.Stat(path, &info)
	}
	if err != nil {
		return generationFileIdentity{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return generationIdentityFromStat(&info), nil
}

func generationIdentityFromStat(info *syscall.Stat_t) generationFileIdentity {
	return generationFileIdentity{device: uint64(info.Dev), inode: uint64(info.Ino)}
}

func captureGenerationGuardMetadata(file *os.File) (generationFileIdentity, bool, error) {
	var info syscall.Stat_t
	if err := readGenerationFileStat(file, &info); err != nil {
		return generationFileIdentity{}, false, err
	}
	identity := generationIdentityFromStat(&info)
	// Match FileInfo's regular-file predicate, which marks the known special types.
	switch info.Mode & syscall.S_IFMT {
	case syscall.S_IFBLK, syscall.S_IFCHR, syscall.S_IFDIR, syscall.S_IFIFO, syscall.S_IFLNK, syscall.S_IFSOCK:
		return identity, false, nil
	}
	return identity, info.Size == int64(len(generationGuardMarker)), nil
}

func readGenerationFileStat(file *os.File, info *syscall.Stat_t) error {
	connection, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var statErr error = syscall.EINTR
	if err := connection.Control(func(fd uintptr) {
		for statErr == syscall.EINTR {
			statErr = syscall.Fstat(int(fd), info)
		}
	}); err != nil {
		// Control could not acquire the file. Retain File.Stat's error for
		// a closed file without attempting a syscall on a stale descriptor.
		_, err := file.Stat()
		return err
	}
	if statErr != nil {
		return &os.PathError{Op: "stat", Path: file.Name(), Err: statErr}
	}
	return nil
}

func sameGenerationFileIdentity(owned generationFileIdentity, observed os.FileInfo) bool {
	if observed == nil || !os.SameFile(observed, observed) {
		return false
	}
	info, ok := observed.Sys().(*syscall.Stat_t)
	return ok && owned.device == uint64(info.Dev) && owned.inode == uint64(info.Ino)
}
