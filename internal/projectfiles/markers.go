package projectfiles

import (
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/light-speak/luxo/pkg/cachepolicy"
)

// Markers distinguish a nested project from a module named origin.
func Markers() [3]string {
	return [...]string{"go.mod", "luxo.lock", cachepolicy.Filename}
}

// IsMarker reports whether a base name can change source ownership.
func IsMarker(name string) bool {
	markers := Markers()
	return slices.Contains(markers[:], name)
}

// HasMarker uses the caller's Lstat so links never change ownership between
// an editor, a local compilation and a Git snapshot.
func HasMarker(dir string, lstat func(string) (fs.FileInfo, error)) bool {
	for _, name := range Markers() {
		if info, err := lstat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}
