package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const generationApplyIdentityTestPath = "service/user/luxo/model.gen.go"

func stockGenerationApplyIdentity(root *os.Root, transaction *generationTransaction, entry generationEntry, destination string) (bool, bool, error) {
	current, err := generationPathInfo(root, destination)
	if err != nil {
		return false, false, err
	}
	original, err := generationEntryAnchor(root, transaction, entry.Backup, entry.backupRecordPath)
	if err != nil {
		return false, false, err
	}
	return original != nil, sameGenerationPath(current, original), nil
}

func newGenerationApplyIdentityFixture(t *testing.T) (*os.Root, *generationTransaction, generationEntry) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.MkdirAll(filepath.Dir(generationApplyIdentityTestPath), 0700); err != nil {
		t.Fatal(err)
	}
	transaction := &generationTransaction{path: generationPrivatePrefix + strings.Repeat("A", 26)}
	if err := root.Mkdir(transaction.path, 0700); err != nil {
		t.Fatal(err)
	}
	entry := generationEntry{Path: generationApplyIdentityTestPath, Destination: generationApplyIdentityTestPath, Action: replaceGeneratedFile, Backup: "old-0"}
	entry.backupRecordPath = transaction.record(entry.Backup)
	return root, transaction, entry
}

func assertGenerationApplyIdentityParity(t *testing.T, root *os.Root, transaction *generationTransaction, entry generationEntry) {
	t.Helper()
	wantPresent, wantMatches, wantErr := stockGenerationApplyIdentity(root, transaction, entry, entry.Destination)
	gotPresent, gotMatches, gotErr := generationApplyIdentityMatches(root, transaction, &entry, entry.Destination)
	if gotPresent != wantPresent || gotMatches != wantMatches || (gotErr == nil) != (wantErr == nil) || gotErr != nil && gotErr.Error() != wantErr.Error() {
		t.Fatalf("apply identity = (%v,%v,%v), stock (%v,%v,%v)", gotPresent, gotMatches, gotErr, wantPresent, wantMatches, wantErr)
	}
}

func TestGenerationApplyIdentityKeepsFreshTypeAndMissingOrder(t *testing.T) {
	for _, kind := range []string{"same inode", "replacement", "missing current", "missing anchor", "anchor directory", "anchor link", "current directory", "current link", "new missing", "new occupied", "current parent not directory"} {
		t.Run(kind, func(t *testing.T) {
			root, transaction, entry := newGenerationApplyIdentityFixture(t)
			if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
				t.Fatal(err)
			}
			changeGenerationApplyIdentityFixture(t, root, transaction, &entry, kind)
			assertGenerationApplyIdentityParity(t, root, transaction, entry)
		})
	}
}

func changeGenerationApplyIdentityFixture(t *testing.T, root *os.Root, transaction *generationTransaction, entry *generationEntry, kind string) {
	t.Helper()
	if strings.HasPrefix(kind, "anchor ") || kind == "missing anchor" || strings.HasPrefix(kind, "new ") {
		if err := root.Remove(entry.backupRecordPath); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "replacement" || kind == "missing current" || strings.HasPrefix(kind, "current ") || kind == "new missing" {
		if err := root.Remove(entry.Destination); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	switch kind {
	case "replacement":
		err = root.WriteFile(entry.Destination, []byte("replacement"), 0600)
	case "anchor directory":
		err = root.Mkdir(entry.backupRecordPath, 0700)
	case "anchor link":
		err = root.Symlink("../"+entry.Destination, entry.backupRecordPath)
	case "current directory":
		err = root.Mkdir(entry.Destination, 0700)
	case "current link":
		err = root.Symlink("../../../../"+entry.backupRecordPath, entry.Destination)
	case "new missing", "new occupied":
		entry.Backup, entry.backupRecordPath = "", ""
	case "current parent not directory":
		parent := filepath.Dir(entry.Destination)
		if err := root.Remove(parent); err != nil {
			t.Fatal(err)
		}
		err = root.WriteFile(parent, []byte("not a directory"), 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestGenerationApplyIdentityDoesNotRetainEarlierAnchor(t *testing.T) {
	root, transaction, entry := newGenerationApplyIdentityFixture(t)
	if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
		t.Fatal(err)
	}
	present, matches, err := generationApplyIdentityMatches(root, transaction, &entry, entry.Destination)
	if !present || !matches || err != nil {
		t.Fatalf("initial match = %v,%v,%v", present, matches, err)
	}
	if err := root.Rename(entry.backupRecordPath, "retained-anchor"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(entry.backupRecordPath, []byte("other inode"), 0600); err != nil {
		t.Fatal(err)
	}
	assertGenerationApplyIdentityParity(t, root, transaction, entry)
	_, matches, err = generationApplyIdentityMatches(root, transaction, &entry, entry.Destination)
	if matches || err != nil {
		t.Fatalf("reused old anchor = %v,%v", matches, err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, err = generationApplyIdentityMatches(root, transaction, &entry, entry.Destination)
	if !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed root = %v", err)
	}
}

func TestGenerationApplyEntryKeepsPublicationAndConflict(t *testing.T) {
	for _, phase := range []string{"first", "replace", "conflict"} {
		t.Run(phase, func(t *testing.T) {
			root, transaction, entry := newGenerationApplyIdentityFixture(t)
			entry.Stage = ".luxo-stage-next"
			entry.stageRecordPath = transaction.record(entry.Stage)
			if err := root.WriteFile(entry.stageRecordPath, []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			if phase == "first" {
				entry.Backup, entry.backupRecordPath = "", ""
			} else {
				if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
				if phase == "replace" {
					if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
						t.Fatal(err)
					}
				} else if err := root.WriteFile(entry.Destination, []byte("external"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var applier generationEntryApplier
			err := applier.apply(root, transaction, entry)
			want := "new"
			if phase == "conflict" {
				want = "external"
				if err == nil || err.Error() != "generation destination changed after staging" {
					t.Fatalf("conflict error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := root.ReadFile(entry.Destination)
			if err != nil || string(data) != want {
				t.Fatalf("destination = %q,%v; want %q", data, err, want)
			}
			if _, err := root.Lstat(entry.stageRecordPath); err != nil {
				t.Fatalf("trusted stage anchor was consumed: %v", err)
			}
		})
	}
}

func TestGenerationApplyIdentityKeepsOriginalFallbackPaths(t *testing.T) {
	for _, phase := range []string{"dot", "NUL", "changed private path", "stale cached text"} {
		t.Run(phase, func(t *testing.T) {
			root, transaction, entry := newGenerationApplyIdentityFixture(t)
			if err := root.WriteFile(entry.backupRecordPath, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := root.Link(entry.backupRecordPath, entry.Destination); err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "dot":
				entry.Destination = "." + string(filepath.Separator) + entry.Destination
			case "NUL":
				entry.Destination += "\x00tail"
			case "changed private path":
				if err := root.Rename(transaction.path, "records"); err != nil {
					t.Fatal(err)
				}
				transaction.path = "records"
			case "stale cached text":
				entry.backupRecordPath = "different/old-0"
			}
			assertGenerationApplyIdentityParity(t, root, transaction, entry)
		})
	}
}
