//go:build !darwin && !linux

package main

import "os"

type generationFileIdentity = os.FileInfo

func captureGenerationFileIdentity(file *os.File) (generationFileIdentity, error) {
	return file.Stat()
}

func captureGenerationPathIdentity(path string) (generationFileIdentity, error) {
	return os.Stat(path)
}

func captureGenerationGuardMetadata(file *os.File) (generationFileIdentity, bool, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	return info, isGenerationGuardCandidate(info), nil
}

func sameGenerationFileIdentity(owned generationFileIdentity, observed os.FileInfo) bool {
	return sameGenerationPath(owned, observed)
}
