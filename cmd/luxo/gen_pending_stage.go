package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Before preparation, an old journal's anchors and a new journal's pending
// link may refer to an external replacement. Neither proves the stage is ours.
func discardUnverifiedGenerationLinks(root *os.Root, journal generationJournal) error {
	if journal.Format == legacyGenerationFormat {
		for _, entry := range journal.Entries {
			if entry.Backup == "" && entry.Stage != "" {
				if err := discardGenerationLink(root, journal.transaction, entry.Stage, []generationEntry{entry}, false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return discardGenerationLink(root, journal.transaction, generationPendingLinkName, journal.Entries, true)
}

func discardGenerationLink(root *os.Root, transaction *generationTransaction, name string, entries []generationEntry, canonical bool) (err error) {
	info, err := generationPathInfo(root, transaction.record(name))
	if err != nil || info == nil {
		return err
	}
	if info.IsDir() {
		return changedGenerationOwnedRecord(name)
	}
	if err := checkActiveGenerationTransaction(root, transaction); err != nil {
		return err
	}
	records, err := transaction.openVerifiedRecordsRoot(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, records.Close()) }()
	linked, err := anotherGenerationStageLink(root, records, entries, info, transaction.directory, canonical)
	if err != nil {
		return err
	}
	if !linked {
		return fmt.Errorf("cannot verify another link to unconfirmed generation stage %q", name)
	}
	current, err := generationPathInfo(records, name)
	if err != nil || current == nil {
		return err
	}
	if !sameGenerationPath(info, current) {
		return changedGenerationOwnedRecord(name)
	}
	if (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && !hasAnotherGenerationBackupLink(current) {
		return fmt.Errorf("another link to unconfirmed generation stage %q disappeared", name)
	}
	return records.Remove(name)
}

func (transaction *generationTransaction) openVerifiedRecordsRoot(root *os.Root) (*os.Root, error) {
	records, err := transaction.openRecordsRoot(root)
	if err != nil {
		return nil, err
	}
	directory, err := records.Stat(".")
	if err != nil || !sameGenerationPath(directory, transaction.directory) {
		return nil, errors.Join(err, fmt.Errorf("generation transaction directory changed while opening"), records.Close())
	}
	return records, nil
}

func anotherGenerationStageLink(root, records *os.Root, entries []generationEntry, pending, privateDir os.FileInfo, canonical bool) (bool, error) {
	for _, entry := range entries {
		if entry.Backup != "" || entry.Stage == "" {
			continue
		}
		if canonical {
			anchor, err := generationPathInfo(records, entry.Stage)
			if err != nil {
				return false, err
			}
			if anchor != nil && anchor.Mode().IsRegular() && sameGenerationPath(anchor, pending) {
				return true, nil
			}
		}
		if same, err := visibleGenerationStageMatches(root, entry, pending, privateDir); same || err != nil {
			return same, err
		}
	}
	return false, nil
}

func visibleGenerationStageMatches(root *os.Root, entry generationEntry, pending, privateDir os.FileInfo) (_ bool, err error) {
	if err := checkGenerationParents(root, entry.Destination); err != nil {
		if errors.Is(err, errGenerationParentChanged) {
			return false, nil
		}
		return false, err
	}
	parent, err := root.OpenRoot(filepath.Dir(entry.Destination))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	directory, err := parent.Stat(".")
	if err != nil || sameGenerationPath(directory, privateDir) {
		return false, err
	}
	visible, err := generationPathInfo(parent, entry.Stage)
	return sameGenerationPath(visible, pending), err
}
