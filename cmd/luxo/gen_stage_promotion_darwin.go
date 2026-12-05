package main

import "golang.org/x/sys/unix"

func statPendingGenerationStage(fd int, info *unix.Stat_t) error {
	return unix.Fstatat(fd, generationPendingLinkName, info, unix.AT_SYMLINK_NOFOLLOW)
}

func renameGenerationStageExclusive(fd int, name string) error {
	return unix.RenameatxNp(fd, generationPendingLinkName, fd, name, unix.RENAME_EXCL)
}
