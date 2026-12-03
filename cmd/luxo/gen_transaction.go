package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/filepublish"
)

const (
	generationPrivatePrefix  = ".luxo-gen-private-"
	generationMarkerPrefix   = "luxo generation transaction v3\n"
	generationMaxTokenLength = 64
	generationMaxMarkerSize  = len(generationMarkerPrefix) + len(generationPrivatePrefix) + generationMaxTokenLength + 1
)

type generationPublicationPhase uint8

const (
	generationBeforePrepare generationPublicationPhase = iota
	generationBeforeApply
	generationBeforeCommit
)

type generationPublicationCheck func(context.Context, generationPublicationPhase, generationJournal) error

type generationTransaction struct {
	path       string
	ownerPath  string
	phasePaths string
	directory  os.FileInfo
	owner      os.FileInfo
	scope      generationPublicationScope
	revalidate generationPublicationCheck
}

func newGenerationTransaction(path string, directory, owner os.FileInfo) *generationTransaction {
	transaction := &generationTransaction{
		path:      path,
		directory: directory,
		owner:     owner,
	}
	if owner == nil && validGenerationPrivateName(path) {
		transaction.ownerPath, transaction.phasePaths = buildGenerationPublicationPaths(path)
		transaction.path = transaction.ownerPath[:len(path)]
	} else {
		transaction.ownerPath = filepath.Join(path, generationOwnerName)
	}
	return transaction
}

// A new transaction uses all four paths. Recovered transactions still join
// phase paths on demand because they may only need to clean up the owner.
func buildGenerationPublicationPaths(path string) (owner, phases string) {
	prefixSize := len(path) + 1
	ownerSize := prefixSize + len(generationOwnerName)
	var storage strings.Builder
	storage.Grow(4*prefixSize + len(generationOwnerName) + len(generationJournalName) + len(generationPreparedName) + len(generationCommitName))
	for _, name := range [...]string{generationOwnerName, generationJournalName, generationPreparedName, generationCommitName} {
		storage.WriteString(path)
		storage.WriteByte(filepath.Separator)
		storage.WriteString(name)
	}
	paths := storage.String()
	return paths[:ownerSize], paths[ownerSize:]
}

func (transaction *generationTransaction) record(name string) string {
	if transaction.phasePaths != "" && strings.TrimSuffix(transaction.ownerPath, string(filepath.Separator)+generationOwnerName) == transaction.path {
		prefixSize := len(transaction.path) + 1
		journalEnd := prefixSize + len(generationJournalName)
		preparedEnd := journalEnd + prefixSize + len(generationPreparedName)
		switch name {
		case generationJournalName:
			return transaction.phasePaths[:journalEnd]
		case generationPreparedName:
			return transaction.phasePaths[journalEnd:preparedEnd]
		case generationCommitName:
			return transaction.phasePaths[preparedEnd:]
		}
	}
	return filepath.Join(transaction.path, name)
}

func (transaction *generationTransaction) matchesMarker(marker []byte) bool {
	prefixLength := len(generationMarkerPrefix)
	return len(marker) == prefixLength+len(transaction.path)+1 &&
		string(marker[:prefixLength]) == generationMarkerPrefix && marker[len(marker)-1] == '\n' &&
		string(marker[prefixLength:len(marker)-1]) == transaction.path
}

func beginGenerationTransaction(root *os.Root) (*generationTransaction, error) {
	transaction, err := prepareGenerationTransaction(root)
	if err != nil {
		return nil, err
	}
	if err := activateGenerationTransaction(root, transaction); err != nil {
		return nil, errors.Join(err, discardGenerationBootstrap(root, transaction))
	}
	return transaction, nil
}

func prepareGenerationTransaction(root *os.Root) (*generationTransaction, error) {
	path := generationPrivatePrefix + rand.Text()
	if err := root.Mkdir(path, 0700); err != nil {
		return nil, fmt.Errorf("create private generation transaction: %w", err)
	}
	directory, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	transaction := newGenerationTransaction(path, directory, nil)
	if err := writeGenerationOwner(root, transaction); err != nil {
		return nil, errors.Join(err, discardGenerationBootstrap(root, transaction))
	}
	if err := syncGenerationDirectory(root, path); err != nil {
		return nil, errors.Join(err, discardGenerationBootstrap(root, transaction))
	}
	return transaction, nil
}

func writeGenerationOwner(root *os.Root, transaction *generationTransaction) error {
	if err := transaction.checkDirectory(root); err != nil {
		return err
	}
	file, err := root.OpenFile(transaction.ownerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	transaction.owner, err = file.Stat()
	if err == nil {
		var buffer [generationMaxMarkerSize]byte
		marker := append(buffer[:0], generationMarkerPrefix...)
		marker = append(marker, transaction.path...)
		marker = append(marker, '\n')
		err = writeNewGenerationData(file, marker)
	}
	return errors.Join(err, file.Close())
}

func activateGenerationTransaction(root *os.Root, transaction *generationTransaction) error {
	owner, err := transaction.checkOwner(root)
	if err != nil {
		return err
	}
	var marker [generationMaxMarkerSize + 1]byte
	n, err := readGenerationMarkerInto(root, transaction.ownerPath, owner, &marker)
	if err != nil || !transaction.matchesMarker(marker[:n]) {
		return errors.Join(err, fmt.Errorf("generation transaction owner changed before activation"))
	}
	// Both names refer to the same completed, immutable marker. Linking cannot
	// overwrite a pre-existing active marker, directory, or other name.
	return filepublish.LinkNew(root, transaction.ownerPath, generationTransactionPath)
}

func discardGenerationBootstrap(root *os.Root, transaction *generationTransaction) error {
	if err := transaction.checkDirectory(root); err != nil {
		return err
	}
	if transaction.owner != nil {
		active, err := generationPathInfo(root, generationTransactionPath)
		if err != nil {
			return err
		}
		if sameGenerationPath(active, transaction.owner) {
			return fmt.Errorf("generation transaction became active during preparation")
		}
		if err := removeGenerationOwnedRecord(root, transaction.ownerPath, transaction.owner); err != nil {
			return err
		}
	}
	return root.Remove(transaction.path)
}

func loadGenerationTransaction(root *os.Root) (*generationTransaction, error) {
	active, err := generationPathInfo(root, generationTransactionPath)
	if err != nil || active == nil {
		return nil, err
	}
	marker, err := readGenerationMarker(root, generationTransactionPath, active)
	if err != nil {
		return nil, err
	}
	path, hasPrefix := strings.CutPrefix(marker, generationMarkerPrefix)
	path, hasSuffix := strings.CutSuffix(path, "\n")
	if !hasPrefix || !hasSuffix || !validGenerationPrivateName(path) {
		return nil, fmt.Errorf("invalid generation transaction marker")
	}
	directory, err := root.Lstat(path)
	if err != nil {
		return nil, err
	}
	transaction := newGenerationTransaction(path, directory, active)
	if _, err := transaction.checkOwner(root); err != nil {
		return nil, err
	}
	return transaction, nil
}

func readGenerationMarker(root *os.Root, path string, expected os.FileInfo) (string, error) {
	var marker [generationMaxMarkerSize + 1]byte
	n, err := readGenerationMarkerInto(root, path, expected, &marker)
	if err != nil {
		return "", err
	}
	return string(marker[:n]), nil
}

func readGenerationMarkerInto(root *os.Root, path string, expected os.FileInfo, marker *[generationMaxMarkerSize + 1]byte) (int, error) {
	if !expected.Mode().IsRegular() || expected.Size() < 1 || expected.Size() > int64(generationMaxMarkerSize) {
		return 0, fmt.Errorf("invalid generation transaction marker file")
	}
	file, err := filepublish.OpenVerifiedExistingReadOnly(root, path, expected)
	if err != nil {
		return 0, fmt.Errorf("generation transaction marker changed while opening: %w", err)
	}
	n, readErr := file.ReadAt(marker[:], 0)
	if errors.Is(readErr, io.EOF) {
		readErr = nil
	}
	if err := errors.Join(readErr, file.Close()); err != nil {
		return 0, err
	}
	if int64(n) != expected.Size() || n > generationMaxMarkerSize {
		return 0, fmt.Errorf("generation transaction marker size changed while reading")
	}
	return n, nil
}

func validGenerationPrivateName(name string) bool {
	prefixLength := len(generationPrivatePrefix)
	if len(name) < prefixLength+26 || len(name) > prefixLength+generationMaxTokenLength ||
		!strings.EqualFold(name[:prefixLength], generationPrivatePrefix) {
		return false
	}
	for _, character := range name[prefixLength:] {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz234567", character) {
			return false
		}
	}
	return true
}

func (transaction *generationTransaction) checkDirectory(root *os.Root) error {
	info, err := root.Lstat(transaction.path)
	if err != nil {
		return err
	}
	if !info.IsDir() || !sameGenerationPath(info, transaction.directory) {
		return fmt.Errorf("generation transaction directory changed: %q", transaction.path)
	}
	return nil
}

func (transaction *generationTransaction) checkOwner(root *os.Root) (os.FileInfo, error) {
	if err := transaction.checkDirectory(root); err != nil {
		return nil, err
	}
	owner, err := root.Lstat(transaction.ownerPath)
	if err != nil {
		return nil, err
	}
	if !owner.Mode().IsRegular() || !sameGenerationPath(owner, transaction.owner) {
		return nil, fmt.Errorf("invalid generation transaction owner: %q", transaction.path)
	}
	return owner, nil
}

// A destination can become a symlink or another special file after inspection.
// Linking such a name can succeed even though it cannot become a backup. A
// rejected link with another name can be unlinked before publication starts.
func cleanGenerationWithoutJournal(root *os.Root, transaction *generationTransaction) error {
	err := cleanGenerationTransaction(root, transaction)
	unexpected := soleUnexpectedGenerationRecord(err)
	if unexpected == nil || !isGeneratedBackupName(unexpected.record.Name()) {
		return err
	}
	if discardErr := discardRejectedGenerationBackup(root, transaction, unexpected.record); discardErr != nil {
		return errors.Join(err, discardErr)
	}
	return cleanGenerationTransaction(root, transaction)
}

// Initial cleanup may also report directory I/O errors. Recovery must only
// replace an error that comes from rejecting the backup itself.
func soleUnexpectedGenerationRecord(err error) *unexpectedGenerationRecord {
	for {
		switch cause := err.(type) {
		case *unexpectedGenerationRecord:
			return cause
		case interface{ Unwrap() []error }:
			joined := cause.Unwrap()
			if len(joined) != 1 {
				return nil
			}
			err = joined[0]
		default:
			return nil
		}
	}
}

func isGeneratedBackupName(name string) bool {
	index, ok := strings.CutPrefix(name, "old-")
	if !ok || len(index) > 1 && index[0] == '0' {
		return false
	}
	_, err := strconv.ParseUint(index, 10, strconv.IntSize-1)
	return err == nil
}

func discardRejectedGenerationBackup(root *os.Root, transaction *generationTransaction, backup generationRecord) (err error) {
	if err := checkActiveGenerationTransaction(root, transaction); err != nil {
		return err
	}
	recordsRoot, err := transaction.openRecordsRoot(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, recordsRoot.Close()) }()
	name := backup.Name()
	records, err := inspectGenerationRecords(recordsRoot, transaction, name)
	if err != nil {
		return err
	}
	for _, record := range records {
		switch record.Name() {
		case generationJournalName, generationPreparedName, generationCommitName, generationRollbackName:
			return fmt.Errorf("cannot discard rejected backup with generation phase records")
		}
	}
	if err := syncGenerationDirectory(recordsRoot, "."); err != nil {
		return err
	}
	info, err := generationPathInfo(recordsRoot, name)
	if err != nil || info == nil {
		return err
	}
	if info.IsDir() || info.Mode().IsRegular() || !matchesGenerationRecord(backup, info) {
		return changedGenerationOwnedRecord(name)
	}
	if !hasAnotherGenerationBackupLink(info) {
		return fmt.Errorf("cannot verify another link to rejected generation backup %q", name)
	}
	return recordsRoot.Remove(name)
}

func cleanGenerationTransaction(root *os.Root, transaction *generationTransaction) (err error) {
	if err := pruneGenerationTransaction(root, transaction, syncGenerationDirectory); err != nil {
		return err
	}
	detached, detachErr := detachGenerationTransaction(root, transaction, (*os.File).Sync)
	if !detached {
		return detachErr
	}
	// A close error after a confirmed detach must not strand the owner.
	defer func() { err = errors.Join(err, detachErr) }()
	if err := transaction.checkDirectory(root); err != nil {
		return err
	}
	if err := removeGenerationOwnedRecord(root, transaction.ownerPath, transaction.owner); err != nil {
		return reattachGenerationTransaction(root, transaction, err, func() error {
			return syncGenerationDirectory(root, ".")
		})
	}
	if err := transaction.checkDirectory(root); err != nil {
		return err
	}
	return root.Remove(transaction.path)
}

func pruneGenerationTransaction(root *os.Root, transaction *generationTransaction, confirm func(*os.Root, string) error) (err error) {
	if err := checkActiveGenerationTransaction(root, transaction); err != nil {
		return err
	}
	recordsRoot, err := transaction.openRecordsRoot(root)
	if err != nil {
		return err
	}
	var observationCloseErr error
	defer func() { err = errors.Join(err, observationCloseErr, recordsRoot.Close()) }()
	records, err := listGenerationRecords(recordsRoot, transaction)
	if err != nil {
		return err
	}
	for index, record := range records {
		if record.Name() != generationJournalName {
			continue
		}
		if err := removeObservedGenerationRecord(recordsRoot, nil, record); err != nil {
			return err
		}
		records = slices.Delete(records, index, index+1)
		break
	}
	// Recovery treats an absent journal as cleanup-only. Make that decision
	// durable before removing any data or markers that journal replay needs.
	if err := confirm(recordsRoot, "."); err != nil || len(records) == 0 {
		return err
	}
	err, observationCloseErr = removeGenerationOwnedRecords(recordsRoot, records)
	if err != nil {
		return err
	}
	// Confirm the private removals while the active pointer can still replay
	// cleanup. Detaching must not strand a staged file or a backup.
	return confirm(recordsRoot, ".")
}

// Release the optional observation descriptor before the second directory
// sync, which opens its own descriptor. Report a close failure separately so
// completed removals still receive their durability confirmation.
func removeGenerationOwnedRecords(root *os.Root, records []generationRecord) (removeErr, closeErr error) {
	observations := openGenerationRecordObservations(root, len(records))
	if observations != nil {
		defer func() { closeErr = observations.Close() }()
	}
	for _, record := range records {
		if err := removeObservedGenerationRecord(root, observations, record); err != nil {
			return err, nil
		}
	}
	return nil, nil
}

func checkActiveGenerationTransaction(root *os.Root, transaction *generationTransaction) error {
	if _, err := transaction.checkOwner(root); err != nil {
		return err
	}
	active, err := root.Lstat(generationTransactionPath)
	if err != nil {
		return err
	}
	if !sameGenerationPath(active, transaction.owner) {
		return fmt.Errorf("generation transaction marker was replaced")
	}
	var marker [generationMaxMarkerSize + 1]byte
	n, err := readGenerationMarkerInto(root, generationTransactionPath, active, &marker)
	if err != nil || !transaction.matchesMarker(marker[:n]) {
		return errors.Join(err, fmt.Errorf("generation transaction marker changed before retirement"))
	}
	return nil
}

func detachGenerationTransaction(root *os.Root, transaction *generationTransaction, syncDirectory func(*os.File) error) (detached bool, err error) {
	recordsRoot, err := transaction.openRecordsRoot(root)
	if err != nil {
		return false, err
	}
	records, err := listGenerationRecords(recordsRoot, transaction)
	if err := errors.Join(err, recordsRoot.Close()); err != nil {
		return false, err
	}
	if len(records) != 0 {
		return false, fmt.Errorf("generation transaction still has private records")
	}
	if err := checkActiveGenerationTransaction(root, transaction); err != nil {
		return false, err
	}
	// Open the directory before unlinking the only public recovery name.
	// Windows does not support File.Sync on a directory.
	var directory *os.File
	if runtime.GOOS != "windows" {
		directory, err = root.Open(".")
		if err != nil {
			return false, err
		}
		defer func() { err = errors.Join(err, directory.Close()) }()
	}
	if err := root.Remove(generationTransactionPath); err != nil {
		return false, err
	}
	if directory != nil {
		if err := syncDirectory(directory); err != nil {
			return false, reattachGenerationTransaction(root, transaction, err, func() error {
				return syncDirectory(directory)
			})
		}
	}
	return true, nil
}

func reattachGenerationTransaction(root *os.Root, transaction *generationTransaction, cause error, sync func() error) error {
	// The verified private owner allows a retry without replacing any name
	// created after detaching. Never make an unrelated name our recovery pointer.
	if err := activateGenerationTransaction(root, transaction); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, sync())
}

func (transaction *generationTransaction) openRecordsRoot(project *os.Root) (*os.Root, error) {
	if err := transaction.checkDirectory(project); err != nil {
		return nil, err
	}
	return project.OpenRoot(transaction.path)
}

func listGenerationRecords(root *os.Root, transaction *generationTransaction) ([]generationRecord, error) {
	return inspectGenerationRecords(root, transaction, "")
}

type unexpectedGenerationRecord struct {
	record generationRecord
}

func (err *unexpectedGenerationRecord) Error() string {
	return fmt.Sprintf("unrecognized generation transaction object %q", err.record.Name())
}

func inspectGenerationRecords(root *os.Root, transaction *generationTransaction, rejectedBackup string) ([]generationRecord, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	info, err := directory.Stat()
	if err != nil || !sameGenerationPath(info, transaction.directory) {
		return nil, errors.Join(err, fmt.Errorf("generation transaction directory changed while opening"), directory.Close())
	}
	entries, err := readGenerationRecordDirectory(directory)
	if err := errors.Join(err, directory.Close()); err != nil {
		return nil, err
	}
	// Reuse the exclusively returned inventory without changing its fresh
	// metadata observations or retaining filtered entries beyond the result.
	records := entries[:0:len(entries)]
	for _, entry := range entries {
		name := entry.Name()
		if name == generationOwnerName {
			continue
		}
		if !knownGenerationRecord(name) || !isRegularGenerationRecord(entry) {
			if name == rejectedBackup {
				continue
			}
			return nil, &unexpectedGenerationRecord{record: entry}
		}
		info, err := refreshGenerationRecord(root, entry)
		if err != nil {
			return nil, err
		}
		records = append(records, info)
	}
	clear(entries[len(records):])
	return records, nil
}

func removeGenerationOwnedRecord(root *os.Root, path string, expected os.FileInfo) error {
	return removeGenerationRecordMatching(root, path, func(actual os.FileInfo) bool {
		return sameGenerationPath(actual, expected)
	})
}

func removeGenerationRecordMatching(root *os.Root, path string, matches func(os.FileInfo) bool) error {
	info, err := generationPathInfo(root, path)
	if err != nil || info == nil {
		return err
	}
	if !info.Mode().IsRegular() || !matches(info) {
		return changedGenerationOwnedRecord(path)
	}
	return root.Remove(path)
}

func changedGenerationOwnedRecord(path string) error {
	return fmt.Errorf("generation transaction record changed before removal: %q", path)
}
