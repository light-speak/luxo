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
		if err == syscall.ENOENT {
			// Resolution treats an absent destination as a path to publish.
			return 0, err
		}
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

func publicationReadlink(path string) (string, error) {
	var short [128]byte
	buffer := short[:]
	for {
		var n int
		var err error = syscall.EINTR
		for err == syscall.EINTR {
			n, err = syscall.Readlink(path, buffer)
		}
		if err != nil {
			return "", &os.PathError{Op: "readlink", Path: path, Err: err}
		}
		if n < len(buffer) {
			return string(buffer[:max(0, n)]), nil
		}
		// A full buffer may be truncated. Retry with the next size, as os.Readlink does.
		buffer = make([]byte, len(buffer)*2)
	}
}
