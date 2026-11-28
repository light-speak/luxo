//go:build !windows

package lockfile

import "os"

func missingLockFile(_ string, err error) bool {
	return os.IsNotExist(err)
}
