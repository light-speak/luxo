package lsp

import (
	"path/filepath"
	"strings"
)

func localFilePath(path string) string {
	if strings.HasPrefix(path, "/") {
		native := filepath.FromSlash(path[1:])
		if filepath.IsAbs(native) && len(filepath.VolumeName(native)) == 2 {
			return native
		}
	}
	return path
}

func fileURIPath(path string) string {
	if filepath.IsAbs(path) && len(filepath.VolumeName(path)) == 2 {
		return "/" + filepath.ToSlash(path)
	}
	return path
}
