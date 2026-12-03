//go:build !linux

package main

import "os"

func observeDeepGenerationParents(_ *os.Root, _ string) (bool, error) {
	return false, nil
}

func checkGenerationParentsAfterObservation(root *os.Root, path string) error {
	return checkGenerationParentsOriginal(root, path)
}

func observeGenerationLeaf(_ *os.Root, _ string) (generationLeafKind, error) {
	return generationLeafUnobserved, nil
}
