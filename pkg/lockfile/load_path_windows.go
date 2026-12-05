package lockfile

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func missingLockFile(path string, err error) bool {
	if !errors.Is(err, syscall.ERROR_PATH_NOT_FOUND) {
		return os.IsNotExist(err)
	}

	// Windows reports the same error for missing parents and file ancestors.
	return missingLockParent(filepath.Dir(path), os.Stat)
}

func missingLockParent(parent string, stat func(string) (os.FileInfo, error)) bool {
	for {
		info, statErr := stat(parent)
		if statErr == nil {
			return info.IsDir()
		}
		if !os.IsNotExist(statErr) {
			return false
		}
		next := filepath.Dir(parent)
		if next == parent {
			return true
		}
		parent = next
	}
}
