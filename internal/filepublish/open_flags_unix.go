//go:build unix

package filepublish

import (
	"os"
	"syscall"
)

// A pathname may no longer refer to a regular file when the open takes place.
const openExistingFlags = os.O_WRONLY | syscall.O_NONBLOCK
