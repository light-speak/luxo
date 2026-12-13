//go:build !windows

package lsp

func localFilePath(_, path string) string      { return path }
func fileURIPath(path string) (string, string) { return "", path }
