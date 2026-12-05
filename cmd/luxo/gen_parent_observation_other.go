//go:build !linux

package main

import "os"

func observeDeepGenerationParents(_ *os.Root, _ string) (bool, error) {
	return false, nil
}

func observeGenerationParentPrefix(_ *os.Root, _ string, _ bool) (int, error) {
	return 0, nil
}

func checkGenerationParentsAfterObservation(root *os.Root, path string) error {
	return checkGenerationParentsOriginal(root, path)
}

func observeGenerationLeaf(_ *os.Root, _ string) (generationLeafKind, error) {
	return generationLeafUnobserved, nil
}
