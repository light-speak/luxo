package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/light-speak/luxo/internal/filepublish"
)

func syncComposeIgnore(root *os.Root, path string, _ *os.File, opened os.FileInfo) error {
	// FlushFileBuffers requires a handle with write access.
	err := filepublish.SyncObservedFile(root, path, opened, errComposeIgnoreChanged)
	var openErr *os.PathError
	if errors.Is(err, os.ErrPermission) && errors.As(err, &openErr) && openErr.Op == "openat" {
		return fmt.Errorf("Windows requires write access to flush the effective Docker ignore file: %w", err)
	}
	return err
}
