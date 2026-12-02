//go:build unix

package filepublish

import (
	"os"
	"syscall"
)

// A pathname may no longer refer to a regular file when the open takes place.
const openExistingFlags = os.O_WRONLY | syscall.O_NONBLOCK
const openExistingReadOnlyFlags = os.O_RDONLY | syscall.O_NONBLOCK

// OpenDirectory opens a directory for syncing its entries. The kernel checks
// the type at open time, even if the path changed since it was inspected.
func OpenDirectory(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY, 0)
}
