//go:build !darwin && !linux && !windows

package filepublish

import (
	"errors"
	"os"
)

func stageExisting(root *os.Root, _ string, data []byte, _ *os.File, info os.FileInfo) (string, error) {
	return Stage(root, ".", data, info.Mode().Perm(), true)
}

func captureAccess(file *os.File) (stageAccess, error) {
	return stageAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: errors.ErrUnsupported}
}
