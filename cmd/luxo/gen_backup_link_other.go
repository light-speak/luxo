//go:build !darwin && !linux

package main

import "os"

func hasAnotherGenerationBackupLink(os.FileInfo) bool { return false }
