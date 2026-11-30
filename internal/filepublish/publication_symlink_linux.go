//go:build linux && !android

package filepublish

import (
	"os"
	"syscall"
)

// Detect directories and symbolic links without constructing a FileInfo.
func publicationPathType(path string) (os.FileMode, error) {
	var info syscall.Stat_t
	var err error = syscall.EINTR
	for err == syscall.EINTR {
		err = syscall.Lstat(path, &info)
	}
	if err != nil {
		return 0, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	switch info.Mode & syscall.S_IFMT {
	case syscall.S_IFLNK:
		return os.ModeSymlink, nil
	case syscall.S_IFDIR:
		return os.ModeDir, nil
	default:
		return 0, nil
	}
}
