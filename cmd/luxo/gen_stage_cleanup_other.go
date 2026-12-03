//go:build !linux

package main

import "os"

func generationStagePathMatches(root *os.Root, path string, owned generationFileIdentity) (bool, error) {
	return generationStagePathMatchesWithFileInfo(root, path, owned)
}

func removeGenerationStage(root *os.Root, path string, owned os.FileInfo) (bool, error) {
	return removeGenerationStageWithFileInfo(root, path, owned)
}
