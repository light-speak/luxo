//go:build !windows

package lsp

func localFilePath(path string) string { return path }
func fileURIPath(path string) string   { return path }
