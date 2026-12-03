package main

import (
	"os"

	"github.com/light-speak/luxo/internal/filepublish"
)

func syncComposeIgnore(root *os.Root, path string, _ *os.File, opened os.FileInfo) error {
	// FlushFileBuffers requires a handle with write access.
	return filepublish.SyncObservedFile(root, path, opened, errComposeIgnoreChanged)
}
