//go:build darwin || linux

package main

import (
	"os"
	"syscall"
)

func hasAnotherGenerationBackupLink(info os.FileInfo) bool {
	metadata, ok := info.Sys().(*syscall.Stat_t)
	return ok && metadata.Nlink > 1
}
