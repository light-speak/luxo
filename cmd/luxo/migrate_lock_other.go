//go:build !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd && !windows

package main

import (
	"errors"
	"os"
)

const migrationStateOpenFlags = 0

func tryMigrationGenerationLock(file *os.File) (bool, error) {
	return false, errors.ErrUnsupported
}
