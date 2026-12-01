//go:build !windows

package filepublish

import "path/filepath"

func linkTarget(path, link string) string {
	if filepath.IsAbs(link) {
		return link
	}
	// Keep the kernel's resolution order for parent components in links.
	dir, _ := filepath.Split(path)
	return dir + link
}
