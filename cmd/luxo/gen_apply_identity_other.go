//go:build !linux

package main

import "os"

func generationApplyIdentityMatches(root *os.Root, transaction *generationTransaction, entry *generationEntry, destination string) (bool, bool, error) {
	return stockGenerationApplyIdentityMatches(root, transaction, entry, destination)
}
