//go:build !linux

package main

import (
	"os"

	"github.com/light-speak/luxo/internal/filepublish"
)

func compareGenerationFileContents(root *os.Root, path string, expected os.FileInfo, data []byte) (bool, error) {
	return filepublish.ObservedContentsEqual(root, path, expected, data)
}

func retainedGenerationPathInfo(root *os.Root, path string, _ os.FileInfo) (os.FileInfo, error) {
	return generationPathInfo(root, path)
}
