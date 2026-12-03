//go:build !windows

package main

import "os"

func syncComposeIgnore(_ *os.Root, _ string, reader *os.File, _ os.FileInfo) error {
	return reader.Sync()
}
