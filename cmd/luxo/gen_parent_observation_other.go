//go:build !linux

package main

import "os"

func observeDeepGenerationParents(_ *os.Root, _ string) (bool, error) {
	return false, nil
}

func observeGenerationLeaf(_ *os.Root, _ string) (generationLeafKind, error) {
	return generationLeafUnobserved, nil
}
