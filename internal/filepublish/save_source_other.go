//go:build !linux

package filepublish

import "os"

func openForSave(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	return OpenExisting(root, name, expected)
}
