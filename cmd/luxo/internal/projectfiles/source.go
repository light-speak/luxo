// Package projectfiles identifies files consumed by the project compiler.
package projectfiles

import "strings"

// IsSourceName reports whether a file uses the Luxo source suffix.
func IsSourceName(name string) bool {
	return strings.HasSuffix(name, ".luxo")
}

// IsSource reports whether a slash-separated path belongs to a source module.
// The basename may begin with a dot, as in origin/shop/.validation.luxo.
func IsSource(path string) bool {
	relative, ok := strings.CutPrefix(path, "origin/")
	if !ok || !IsSourceName(relative) {
		return false
	}
	module, filename, nested := strings.Cut(relative, "/")
	return !nested || (module != "" && module[0] != '.' && !strings.Contains(filename, "/"))
}
