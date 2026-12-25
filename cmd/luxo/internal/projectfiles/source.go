// Package projectfiles identifies files consumed by the project compiler.
package projectfiles

import "strings"

// IsSourceName reports whether a file uses the Luxo source suffix.
func IsSourceName(name string) bool {
	return strings.HasSuffix(name, ".luxo")
}

// IsSource reports whether a slash-separated path belongs to a source module.
// Generation reads one directory level, including dot-prefixed names.
func IsSource(path string) bool {
	relative, ok := strings.CutPrefix(path, "origin/")
	if !ok || !IsSourceName(relative) {
		return false
	}
	module, filename, nested := strings.Cut(relative, "/")
	return !nested || (module != "" && module != "." && module != ".." && !strings.Contains(filename, "/"))
}
