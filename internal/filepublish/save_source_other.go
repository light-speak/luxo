//go:build !linux

package filepublish

import "os"

func openForSave(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	return OpenExisting(root, name, expected)
}

func observeComparisonFile(root *os.Root, name string, file *os.File, expected os.FileInfo) (os.FileInfo, bool, error) {
	opened, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(opened, expected) {
		return nil, false, changedTarget(root, name)
	}
	return opened, opened.Size() == expected.Size() && opened.ModTime().Equal(expected.ModTime()), nil
}
