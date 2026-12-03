//go:build !linux

package main

import "os"

func retainedGenerationPathInfo(root *os.Root, path string, _ os.FileInfo) (os.FileInfo, error) {
	return generationPathInfo(root, path)
}
