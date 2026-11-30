//go:build !linux || android

package filepublish

import "os"

func publicationPathType(path string) (os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode() & (os.ModeDir | os.ModeSymlink), nil
}
