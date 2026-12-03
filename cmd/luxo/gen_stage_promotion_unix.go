//go:build darwin || (linux && (amd64 || arm64))

package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

type generationStageDirectory = *os.File

func (transaction *generationTransaction) openStageDirectory(root *os.Root) (generationStageDirectory, error) {
	if err := transaction.checkDirectory(root); err != nil {
		return nil, err
	}
	directory, err := root.OpenFile(transaction.path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	identity, err := captureGenerationFileIdentity(directory)
	if err != nil || !sameGenerationFileIdentity(identity, transaction.directory) {
		return nil, errors.Join(err, fmt.Errorf("generation transaction directory changed while opening"), directory.Close())
	}
	return directory, nil
}

func matchesPendingGenerationStage(owned generationFileIdentity, pending *unix.Stat_t) bool {
	return owned.device == uint64(pending.Dev) && owned.inode == uint64(pending.Ino)
}

// The caller has validated the single-component anchor name. The fixed pending
// slot and the anchor both belong to the pinned private transaction directory.
func promoteGenerationStage(records generationStageDirectory, name string, owned generationFileIdentity) error {
	fd := int(records.Fd())
	defer runtime.KeepAlive(records)
	var pending unix.Stat_t
	if err := statPendingGenerationStage(fd, &pending); err != nil {
		return fmt.Errorf("observe new generation stage while anchoring: %w", pendingGenerationStageStatError(err))
	}
	if pending.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("observe new generation stage while anchoring: generation recovery anchor %q is not a regular file", name)
	}
	if !matchesPendingGenerationStage(owned, &pending) {
		return fmt.Errorf("new generation stage changed while anchoring")
	}
	err := renameGenerationStageExclusive(fd, name)
	if err == nil {
		return nil
	}
	if err == unix.ENOSYS || err == unix.ENOTSUP || err == unix.EOPNOTSUPP || err == unix.EINVAL {
		return linkVerifiedGenerationStage(fd, name, &pending)
	}
	return errors.Join(&os.LinkError{Op: "renameat", Old: generationPendingLinkName, New: name, Err: err},
		removeVerifiedPendingGenerationStage(fd, &pending))
}

func linkVerifiedGenerationStage(fd int, name string, pending *unix.Stat_t) error {
	var err error
	if cause := unix.Linkat(fd, generationPendingLinkName, fd, name, 0); cause != nil {
		err = &os.LinkError{Op: "linkat", Old: generationPendingLinkName, New: name, Err: cause}
	}
	return errors.Join(err, removeVerifiedPendingGenerationStage(fd, pending))
}

func removeVerifiedPendingGenerationStage(fd int, expected *unix.Stat_t) error {
	var current unix.Stat_t
	err := statPendingGenerationStage(fd, &current)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil {
		return pendingGenerationStageStatError(err)
	}
	if current.Mode&unix.S_IFMT != unix.S_IFREG || current.Dev != expected.Dev || current.Ino != expected.Ino {
		return changedGenerationOwnedRecord(generationPendingLinkName)
	}
	for err = unix.EINTR; err == unix.EINTR; {
		err = unix.Unlinkat(fd, generationPendingLinkName, 0)
	}
	if err != nil {
		return &os.PathError{Op: "removeat", Path: generationPendingLinkName, Err: err}
	}
	return nil
}

func pendingGenerationStageStatError(err error) error {
	return &os.PathError{Op: "statat", Path: generationPendingLinkName, Err: err}
}
