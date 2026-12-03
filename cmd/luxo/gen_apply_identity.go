package main

import "os"

// The fallback keeps the two original observations and their error order.
func stockGenerationApplyIdentityMatches(root *os.Root, transaction *generationTransaction, entry *generationEntry, destination string) (bool, bool, error) {
	current, err := generationPathInfo(root, destination)
	if err != nil {
		return false, false, err
	}
	original, err := generationEntryAnchor(root, transaction, entry.Backup, entry.backupRecordPath)
	if err != nil {
		return false, false, err
	}
	return original != nil, sameGenerationPath(current, original), nil
}
