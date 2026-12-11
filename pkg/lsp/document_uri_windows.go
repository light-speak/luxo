package lsp

import (
	"path/filepath"
	"strings"
)

func localFilePath(host, path string) string {
	if host != "" && !strings.EqualFold(host, "localhost") {
		return filepath.FromSlash("//" + host + path)
	}
	if strings.HasPrefix(path, "/") {
		native := filepath.FromSlash(path[1:])
		if filepath.IsAbs(native) && len(filepath.VolumeName(native)) == 2 {
			return native
		}
	}
	return path
}

func fileURIPath(path string) (string, string) {
	if !filepath.IsAbs(path) {
		return "", path
	}
	slashed := filepath.ToSlash(path)
	if len(filepath.VolumeName(path)) == 2 {
		return "", "/" + slashed
	}
	if share, ok := strings.CutPrefix(slashed, "//"); ok {
		host, rest, found := strings.Cut(share, "/")
		if found && host != "?" && host != "." {
			return host, "/" + rest
		}
	}
	return "", path
}
