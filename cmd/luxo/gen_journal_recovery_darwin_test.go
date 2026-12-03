package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerationJournalRecoveryPreservesReplacedTransactionDirectory(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const output, parked, external = "luxo.schema.json", "parked-transaction", "parked-user-directory"
	operations := []generationFile{{path: output, data: []byte("new schema"), action: replaceGeneratedFile}}
	writeCoverageFile(t, "luxo.lock", "existing lock")
	var transaction *generationTransaction
	beforeJournal := &cliTestCheckpoint{Context: t.Context(), at: 3, reached: func() {
		var err error
		transaction, err = loadGenerationTransaction(root)
		if err != nil || transaction == nil {
			t.Fatalf("find the active transaction before publication: %v", err)
		}
		if err := root.Rename(transaction.path, parked); err != nil {
			t.Fatal(err)
		}
		writeCoverageFile(t, filepath.Join(transaction.path, "notes.txt"), "unrelated user contents")
	}}
	// Act after the initial transaction check. Planning a new root-level file
	// does not stage it on disk before checking the transaction again.
	err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFilesAtRoot(beforeJournal, root, operations)
	})
	if transaction == nil || err == nil || !strings.Contains(err.Error(), "generation transaction directory changed") {
		t.Fatalf("publication with a replaced transaction directory = %v", err)
	}
	assertGenerationJournalDidNotFollowReplacement(t, root, transaction, parked)
	if err := root.Rename(transaction.path, external); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(parked, transaction.path); err != nil {
		t.Fatal(err)
	}
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFilesAtRoot(t.Context(), root, operations)
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, output, "new schema")
	assertPublicationContent(t, "luxo.lock", "existing lock")
	assertPublicationContent(t, filepath.Join(external, "notes.txt"), "unrelated user contents")
	assertPublicationMissing(t, transaction.path, generationTransactionPath, generationGuardPath)
}

func assertGenerationJournalDidNotFollowReplacement(t *testing.T, root *os.Root, transaction *generationTransaction, parked string) {
	t.Helper()
	active, err := root.Lstat(generationTransactionPath)
	if err != nil || !os.SameFile(active, transaction.owner) {
		t.Fatalf("failed publication replaced its active marker: %v", err)
	}
	assertPublicationContent(t, filepath.Join(parked, generationOwnerName), transaction.marker())
	assertPublicationContent(t, filepath.Join(transaction.path, "notes.txt"), "unrelated user contents")
	assertPublicationMissing(t, filepath.Join(parked, generationJournalName), transaction.record(generationJournalName), "luxo.schema.json")
}

func TestGenerationJournalRecoveryRetriesInheritedAttributeDenial(t *testing.T) {
	if os.Geteuid() <= 0 {
		t.Skip("requires an unprivileged macOS user")
	}
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	const lucis = "lucis"
	parent := filepath.Join(lucis, "probe")
	output := filepath.Join(parent, "main.gen.go")
	if err := root.Mkdir(lucis, 0700); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "luxo.lock", "existing lock")
	operations := []generationFile{{path: output, data: []byte("new entry"), action: replaceGeneratedFile}}
	var transaction *generationTransaction
	if !t.Run("new directory inherits denied stat", func(t *testing.T) {
		setCLITestACL(t, lucis, "everyone deny readattr,directory_inherit,only_inherit")
		clearGenerationFixtureACL(t, parent)
		err := withGenerationPublication(t.Context(), func() error {
			return publishGeneratedFilesAtRoot(t.Context(), root, operations)
		})
		var pathErr *os.PathError
		if !errors.Is(err, os.ErrPermission) || !errors.As(err, &pathErr) || pathErr.Op != "statat" || pathErr.Path != parent {
			t.Fatalf("staging beneath a directory with denied attributes = %v, want stat permission error at %q", err, parent)
		}
		transaction = assertUnpreparedRecoveryJournal(t, root)
	}) {
		return
	}
	assertPublicationContent(t, "luxo.lock", "existing lock")
	assertPublicationMissing(t, output)
	if err := withGenerationPublication(t.Context(), func() error {
		return publishGeneratedFilesAtRoot(t.Context(), root, operations)
	}); err != nil {
		t.Fatal(err)
	}
	assertPublicationContent(t, output, "new entry")
	assertPublicationContent(t, "luxo.lock", "existing lock")
	assertPublicationMissing(t, transaction.path, generationTransactionPath, generationGuardPath)
}

func clearGenerationFixtureACL(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		if out, err := exec.Command("/bin/chmod", "-N", path).CombinedOutput(); err != nil {
			t.Errorf("remove inherited ACL from %q: %v\n%s", path, err, out)
		}
	})
}

func assertUnpreparedRecoveryJournal(t *testing.T, root *os.Root) *generationTransaction {
	t.Helper()
	transaction, err := loadGenerationTransaction(root)
	if err != nil || transaction == nil {
		t.Fatalf("failed publication lost its recoverable transaction: %v", err)
	}
	if _, err := root.ReadFile(transaction.record(generationJournalName)); err != nil {
		t.Fatalf("failed publication lost its journal: %v", err)
	}
	assertRetainedGenerationMarker(t, root, transaction)
	assertPublicationMissing(t, transaction.record(generationPreparedName), transaction.record(generationCommitName))
	return transaction
}
