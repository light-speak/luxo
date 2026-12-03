//go:build !linux

package filepublish

import "os"

func openForSave(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	return OpenExisting(root, name, expected)
}

func syncTargetMetadataMatches(root *os.Root, path string, file *os.File, expected os.FileInfo) (bool, error) {
	opened, err := openedTargetInfo(root, path, file, expected)
	if err != nil {
		return false, err
	}
	return opened.Size() == expected.Size() && opened.Mode() == expected.Mode() &&
		opened.ModTime().Equal(expected.ModTime()), nil
}

func verifyOpenedReadIdentity(root *os.Root, path string, file *os.File, expected os.FileInfo) error {
	_, err := openedTargetInfo(root, path, file, expected)
	return err
}

func stageObservedReplacement(root *os.Root, dir, _ string, data []byte, previous *os.File, _ os.FileInfo) (string, error) {
	return StageReplacement(root, dir, data, previous)
}

func writeObservedReplacementStage(root *os.Root, dir, _ string, data []byte, previous *os.File, _ os.FileInfo) (string, *os.File, error) {
	access, err := captureAccess(previous)
	if err != nil {
		return "", nil, err
	}
	return writeStageWithAccess(root, dir, data, access)
}

func observeComparisonFile(root *os.Root, name string, file *os.File, expected os.FileInfo) (os.FileInfo, bool, error) {
	opened, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(opened, expected) {
		return nil, false, changedTarget(root, name)
	}
	return opened, opened.Size() == expected.Size() && opened.Mode() == expected.Mode() &&
		opened.ModTime().Equal(expected.ModTime()), nil
}
