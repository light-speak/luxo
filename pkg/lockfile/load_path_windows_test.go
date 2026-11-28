package lockfile

import (
	"os"
	"slices"
	"syscall"
	"testing"
)

func TestMissingWindowsLockParentStopsAtFilesystemBoundary(t *testing.T) {
	for _, sample := range []struct {
		name      string
		statError error
		lookups   []string
		missing   bool
	}{
		{"unavailable volume", syscall.ERROR_PATH_NOT_FOUND, []string{`Z:\project`, `Z:\`}, true},
		{"access denied at ancestor", syscall.ERROR_ACCESS_DENIED, []string{`Z:\project`, `Z:\`}, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			var lookedUp []string
			stat := func(path string) (os.FileInfo, error) {
				lookedUp = append(lookedUp, path)
				if len(lookedUp) > len(sample.lookups) {
					t.Fatalf("unexpected ancestor lookup: %s", path)
				}
				if path == `Z:\` {
					return nil, &os.PathError{Op: "stat", Path: path, Err: sample.statError}
				}
				return nil, &os.PathError{Op: "stat", Path: path, Err: syscall.ERROR_PATH_NOT_FOUND}
			}
			got := missingLockParent(`Z:\project`, stat)
			if got != sample.missing || !slices.Equal(lookedUp, sample.lookups) {
				t.Fatalf("missing = %t, lookups = %q, want %t, %q", got, lookedUp, sample.missing, sample.lookups)
			}
		})
	}
}
