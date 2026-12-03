//go:build amd64 || arm64

package main

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func statPendingGenerationStage(fd int, info *unix.Stat_t) error {
	return statGenerationParentAt(fd, generationPendingLinkName, info)
}

func renameGenerationStageExclusive(fd int, name string) error {
	if !generationParentNameFitsStack(name) {
		return unix.Renameat2(fd, generationPendingLinkName, fd, name, unix.RENAME_NOREPLACE)
	}
	var pending [len(generationPendingLinkName) + 1]byte
	var target [generationParentNameCapacity]byte
	copy(pending[:], generationPendingLinkName)
	copy(target[:], name)
	// The scheduled syscall keeps the two direct stack pointers live until return.
	_, _, errno := syscall.Syscall6(unix.SYS_RENAMEAT2, uintptr(fd), uintptr(unsafe.Pointer(&pending[0])),
		uintptr(fd), uintptr(unsafe.Pointer(&target[0])), unix.RENAME_NOREPLACE, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
