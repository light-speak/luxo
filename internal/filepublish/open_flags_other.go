//go:build !unix

package filepublish

import "os"

const openExistingFlags = os.O_WRONLY
