//go:build darwin || (linux && (amd64 || arm64))

package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestGenerationStagePromotionOnlyMovesTheVerifiedInode(t *testing.T) {
	for _, sample := range []struct{ name, want string }{
		{"owned", ""},
		{"different inode", "stage changed while anchoring"},
		{"nonregular", "not a regular file"},
		{"missing", "observe new generation stage"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			root, transaction, records, owned := openStagePromotionFixture(t)
			const canonical = ".luxo-stage-verified"
			pending := transaction.record(generationPendingLinkName)
			prepareStagePromotionFixture(t, root, pending, sample.name)
			before := addProjectSnapshot(t)
			err := promoteGenerationStage(records, canonical, owned)
			if sample.want != "" {
				if err == nil || !strings.Contains(err.Error(), sample.want) {
					t.Fatalf("promotion of %s returned %v", sample.name, err)
				}
				assertAddProjectSnapshot(t, before)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			anchor, err := root.Lstat(transaction.record(canonical))
			if err != nil || !sameGenerationFileIdentity(owned, anchor) {
				t.Fatalf("verified anchor does not match the open stage: %v", err)
			}
			assertPublicationContent(t, "owned-stage", "owned data")
			assertPublicationMissing(t, pending)
		})
	}
}

func TestGenerationStagePromotionRejectsNonlocalAnchorBeforeLinking(t *testing.T) {
	root, transaction, records, owned := openStagePromotionFixture(t)
	before := addProjectSnapshot(t)
	err := anchorNewGenerationFileAt(root, records, transaction.record(generationPendingLinkName), "owned-stage", "../outside", owned)
	if err == nil || !strings.Contains(err.Error(), "invalid new generation stage anchor") {
		t.Fatalf("nonlocal anchor returned %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestGenerationStagePromotionFallbackPreservesExistingAnchor(t *testing.T) {
	root, transaction, records, owned := openStagePromotionFixture(t)
	const name = ".luxo-stage-existing"
	const other = ".luxo-stage-next"
	pending := transaction.record(generationPendingLinkName)
	writeCoverageFile(t, transaction.record(name), "existing data")
	for _, target := range []string{name, other} {
		if err := root.Link("owned-stage", pending); err != nil {
			t.Fatal(err)
		}
		var info unix.Stat_t
		fd := int(records.Fd())
		if err := statPendingGenerationStage(fd, &info); err != nil {
			t.Fatal(err)
		}
		err := linkVerifiedGenerationStage(fd, target, &info)
		if target == name {
			if !errors.Is(err, os.ErrExist) {
				t.Fatalf("fallback collision returned %v", err)
			}
			assertPublicationContent(t, transaction.record(name), "existing data")
		} else {
			if err != nil {
				t.Fatal(err)
			}
			anchor, err := root.Lstat(transaction.record(other))
			if err != nil || !sameGenerationFileIdentity(owned, anchor) {
				t.Fatalf("fallback did not anchor held stage: %v", err)
			}
		}
		assertPublicationMissing(t, pending)
	}
	assertPublicationContent(t, "owned-stage", "owned data")
}

func TestGenerationStageDirectoryRejectsChangedOrUnreadablePath(t *testing.T) {
	for _, kind := range []string{"replaced", "read denied"} {
		t.Run(kind, func(t *testing.T) {
			root, transaction, _, _ := openStagePromotionFixture(t)
			if kind == "replaced" {
				if err := root.Rename(transaction.path, "saved-private"); err != nil {
					t.Fatal(err)
				}
				if err := root.Mkdir(transaction.path, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				denyStagePromotionDirectoryAccess(t, root, transaction, 0300)
			}
			records, err := transaction.openStageDirectory(root)
			if records != nil {
				_ = records.Close()
				t.Fatal("acquired an unverified private directory")
			}
			if kind == "replaced" && (err == nil || !strings.Contains(err.Error(), "generation transaction directory changed")) {
				t.Fatalf("replaced transaction directory returned %v", err)
			}
			if kind == "read denied" && !errors.Is(err, os.ErrPermission) {
				t.Fatalf("unreadable transaction directory returned %v", err)
			}
			assertPublicationContent(t, "owned-stage", "owned data")
		})
	}
}

func TestGenerationStagePromotionCleanupChecksCurrentAlias(t *testing.T) {
	for _, kind := range []string{"gone", "replaced", "stat denied", "unlink denied"} {
		t.Run(kind, func(t *testing.T) {
			root, transaction, records, _ := openStagePromotionFixture(t)
			pending := transaction.record(generationPendingLinkName)
			prepareStagePromotionFixture(t, root, pending, "owned")
			var observed unix.Stat_t
			fd := int(records.Fd())
			if err := statPendingGenerationStage(fd, &observed); err != nil {
				t.Fatal(err)
			}
			changePendingForCleanupTest(t, root, transaction, pending, kind)
			err := removeVerifiedPendingGenerationStage(fd, &observed)
			switch kind {
			case "gone":
				if err != nil {
					t.Fatal(err)
				}
			case "replaced":
				if err == nil || !strings.Contains(err.Error(), "record changed before removal") {
					t.Fatalf("replaced pending link returned %v", err)
				}
				assertPublicationContent(t, pending, "external data")
			default:
				var pathError *os.PathError
				want := "statat"
				if kind == "unlink denied" {
					want = "removeat"
				}
				if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathError) || pathError.Op != want {
					t.Fatalf("pending cleanup did not report %s permission failure: %v", want, err)
				}
				if err := root.Chmod(transaction.path, 0700); err != nil {
					t.Fatal(err)
				}
				assertPublicationContent(t, pending, "owned data")
			}
			assertPublicationContent(t, "owned-stage", "owned data")
		})
	}
}

func changePendingForCleanupTest(t *testing.T, root *os.Root, transaction *generationTransaction, pending, kind string) {
	t.Helper()
	switch kind {
	case "gone", "replaced":
		if err := root.Remove(pending); err != nil {
			t.Fatal(err)
		}
		if kind == "replaced" {
			writeCoverageFile(t, pending, "external data")
		}
	case "stat denied":
		denyStagePromotionDirectoryAccess(t, root, transaction, 0400)
	case "unlink denied":
		denyStagePromotionDirectoryAccess(t, root, transaction, 0500)
	}
}

func denyStagePromotionDirectoryAccess(t *testing.T, root *os.Root, transaction *generationTransaction, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("directory permission changes do not restrict root")
	}
	if err := root.Chmod(transaction.path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Chmod(transaction.path, 0700) })
}

func openStagePromotionFixture(t *testing.T) (*os.Root, *generationTransaction, generationStageDirectory, generationFileIdentity) {
	t.Helper()
	t.Chdir(t.TempDir())
	root := openPublicationTestRoot(t)
	transaction, err := beginGenerationTransaction(root)
	if err != nil {
		t.Fatal(err)
	}
	records, err := transaction.openStageDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = records.Close() })
	writeCoverageFile(t, "owned-stage", "owned data")
	file, err := root.Open("owned-stage")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	owned, err := captureGenerationFileIdentity(file)
	if err != nil {
		t.Fatal(err)
	}
	return root, transaction, records, owned
}

func prepareStagePromotionFixture(t *testing.T, root *os.Root, pending, kind string) {
	t.Helper()
	var err error
	switch kind {
	case "owned":
		err = root.Link("owned-stage", pending)
	case "different inode":
		writeCoverageFile(t, pending, "someone else's data")
	case "nonregular":
		err = root.Symlink("owned-stage", pending)
	}
	if err != nil {
		t.Fatal(err)
	}
}
