//go:build !unix

package filepublish

import (
	"errors"
	"os"
	"syscall"
)

const openExistingFlags = os.O_WRONLY
const openExistingReadOnlyFlags = os.O_RDONLY

// OpenDirectory opens a directory for syncing its entries.
func OpenDirectory(root *os.Root, path string) (*os.File, error) {
	directory, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := directory.Stat()
	if err != nil {
		return nil, errors.Join(err, directory.Close())
	}
	if !info.IsDir() {
		return nil, errors.Join(&os.PathError{Op: "open", Path: path, Err: syscall.ENOTDIR}, directory.Close())
	}
	return directory, nil
}
