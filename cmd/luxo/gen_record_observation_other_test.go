//go:build !linux && !darwin

package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestRefreshGenerationRecordReportsDisappearanceAndTypeChanges(t *testing.T) {
	for _, test := range []struct {
		name             string
		replaceDirectory bool
	}{
		{name: "missing"},
		{name: "directory", replaceDirectory: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const name = "old-0"
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := root.WriteFile(name, nil, 0600); err != nil {
				t.Fatal(err)
			}
			directory, err := root.Open(".")
			if err != nil {
				t.Fatal(err)
			}
			records, err := readGenerationRecordDirectory(directory)
			if err := errors.Join(err, directory.Close()); err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 || records[0].Name() != name || !isRegularGenerationRecord(records[0]) {
				t.Fatalf("inventory did not observe %q as a regular file: %v", name, records)
			}
			if err := root.Remove(name); err != nil {
				t.Fatal(err)
			}
			if test.replaceDirectory {
				if err := root.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
			}
			got, err := refreshGenerationRecord(root, records[0])
			if got != nil || err == nil {
				t.Fatalf("refresh after %s = %v, %v, want no record and an error", test.name, got, err)
			}
			if test.replaceDirectory {
				if !strings.Contains(err.Error(), `generation transaction object changed type: "old-0"`) {
					t.Fatalf("refresh type error = %v", err)
				}
			} else {
				_, nativeErr := root.Lstat(name)
				var nativePathErr *os.PathError
				if !errors.As(nativeErr, &nativePathErr) {
					t.Fatalf("native Lstat error = %v", nativeErr)
				}
				var pathErr *os.PathError
				if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) ||
					pathErr.Op != nativePathErr.Op || pathErr.Path != name || !errors.Is(err, nativePathErr.Err) {
					t.Fatalf("refresh missing error = %#v, want native error %#v", err, nativeErr)
				}
			}
		})
	}
}
