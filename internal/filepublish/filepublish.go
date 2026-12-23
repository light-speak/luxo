// Package filepublish stages files before making them visible at their destination.
package filepublish

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Replace writes data beside path and renames the completed file into place.
// It preserves existing access metadata, follows a destination symbolic link
// and leaves an identical file in place.
func Replace(path string, data []byte, mode os.FileMode) (err error) {
	return ReplaceChecked(path, data, mode, nil)
}

// ReplaceChecked validates the observed file before staging a different
// version. An identical file is retained without parsing its contents again.
func ReplaceChecked(path string, data []byte, mode os.FileMode, check func(io.Reader) error) (err error) {
	path, err = resolveTarget(path, publicationReadlink)
	if err != nil {
		return err
	}
	dir, name := filepath.Split(path)
	if name == "" {
		return &os.PathError{Op: "open", Path: path, Err: syscall.EISDIR}
	}
	if dir == "" {
		dir = "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	previous, info, same, err := openTarget(root, name, data)
	if err != nil {
		return err
	}
	if previous == nil {
		staged, err := Stage(root, ".", data, mode, false)
		if err != nil {
			return err
		}
		return errors.Join(LinkNew(root, staged, name), root.Remove(staged))
	}
	if same {
		return previous.Close()
	}
	if check != nil {
		original, err := OpenVerifiedExistingReadOnly(root, name, info)
		if err != nil {
			return errors.Join(err, previous.Close())
		}
		if err := errors.Join(check(original), original.Close()); err != nil {
			return errors.Join(err, previous.Close())
		}
	}
	return replaceExisting(root, name, data, previous, info)
}

// ObservedContentsEqual compares a regular file to data without replacing it.
// The comparison is valid only while the original rooted observation holds.
func ObservedContentsEqual(root *os.Root, name string, expected os.FileInfo, data []byte) (bool, error) {
	return observedContentsEqual(root, name, expected, data, false, nil)
}

// ObservedPathStatus records a completed final lookup, or requests the usual
// rooted lookup when the optimized observation could not finish.
type ObservedPathStatus uint8

const (
	ComparisonPathUnobserved ObservedPathStatus = iota
	ComparisonPathUnchanged
	ComparisonPathMetadataChanged
	ComparisonPathIdentityChanged
)

// ObservedContentsEqualWithPathCheck allows an equivalent final observation
// after a successful comparison. An unfinished observation falls back to Lstat.
func ObservedContentsEqualWithPathCheck(root *os.Root, name string, expected os.FileInfo, data []byte, check func(*os.Root, string, os.FileInfo) (ObservedPathStatus, error)) (bool, error) {
	return observedContentsEqual(root, name, expected, data, false, check)
}

// ReadObservedContentsEqual compares data against the observed file and
// propagates permission errors when opening it for a required read.
func ReadObservedContentsEqual(root *os.Root, name string, expected os.FileInfo, data []byte) (bool, error) {
	return observedContentsEqual(root, name, expected, data, true, nil)
}

func observedContentsEqual(root *os.Root, name string, expected os.FileInfo, data []byte, readRequired bool, check func(*os.Root, string, os.FileInfo) (ObservedPathStatus, error)) (same bool, err error) {
	if !expected.Mode().IsRegular() || expected.Size() != int64(len(data)) {
		return false, nil
	}
	file, err := root.OpenFile(name, openExistingReadOnlyFlags, 0)
	if err != nil {
		if !readRequired && comparisonReadUnavailable(err) {
			// A writable target need not authorize this optional read.
			return false, nil
		}
		return false, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, same, err = compareOpenedContents(root, name, file, expected, data, check)
	return same, err
}

func compareOpenedContents(root *os.Root, name string, file *os.File, expected os.FileInfo, data []byte, check func(*os.Root, string, os.FileInfo) (ObservedPathStatus, error)) (os.FileInfo, bool, error) {
	opened, stable, err := observeComparisonFile(root, name, file, expected)
	if err != nil || !stable {
		return opened, false, err
	}
	same, err := fileContentsEqual(file, data)
	if !same || err != nil {
		return opened, same, err
	}
	if check != nil {
		status, err := check(root, name, opened)
		if err != nil {
			return opened, false, err
		}
		switch status {
		case ComparisonPathUnchanged:
			return opened, true, nil
		case ComparisonPathMetadataChanged:
			return opened, false, nil
		case ComparisonPathIdentityChanged:
			return opened, false, changedTarget(root, name)
		}
	}
	current, err := root.Lstat(name)
	if err != nil {
		return opened, false, err
	}
	if !os.SameFile(current, opened) {
		return opened, false, changedTarget(root, name)
	}
	return opened, current.Size() == opened.Size() && current.Mode() == opened.Mode() &&
		current.ModTime().Equal(opened.ModTime()), nil
}

func fileContentsEqual(file *os.File, data []byte) (bool, error) {
	var buffer [16 * 1024]byte
	for offset := 0; offset < len(data); {
		size := min(len(data)-offset, len(buffer))
		block := buffer[:size]
		if _, err := file.ReadAt(block, int64(offset)); err != nil {
			if errors.Is(err, io.EOF) {
				return false, nil
			}
			return false, err
		}
		if !bytes.Equal(block, data[offset:offset+size]) {
			return false, nil
		}
		offset += size
	}
	return true, nil
}

// Stage writes and syncs an exclusively created file. The caller owns the
// returned name until it is published or removed.
func Stage(root *os.Root, dir string, data []byte, mode os.FileMode, preserveMode bool) (string, error) {
	if !preserveMode {
		return stageFile(root, dir, data, mode, nil)
	}
	return stageFile(root, dir, data, 0600, func(file *os.File) error { return file.Chmod(mode) })
}

// WritePrivateStage creates and writes a private stage with the supplied
// creation mode. The caller must sync and close it before publication.
func WritePrivateStage(root *os.Root, dir string, data []byte, mode os.FileMode) (string, *os.File, error) {
	return writeStageWithAccess(root, dir, data, stageAccess{mode: mode})
}

// LinkNew publishes the completed staged file under an additional name. It
// fails if target already exists and leaves the staged name for its caller.
func LinkNew(root *os.Root, staged, target string) error {
	return root.Link(staged, target)
}

// StageReplacement takes access metadata from previous, which must remain open
// for the call. It leaves a staged name only after applying and verifying that
// metadata and syncing data.
func StageReplacement(root *os.Root, dir string, data []byte, previous *os.File) (string, error) {
	access, err := captureAccess(previous)
	if err != nil {
		return "", err
	}
	return stageWithAccess(root, dir, data, access)
}

// StageObservedReplacement stages data using the current access metadata of
// the source previously observed at name. It validates that opened inode before
// creating any staging file and leaves the source name and inode unchanged.
func StageObservedReplacement(root *os.Root, dir, name string, data []byte, expected os.FileInfo) (string, error) {
	previous, observed, err := openForSave(root, name, expected)
	if err != nil {
		return "", err
	}
	staged, err := stageObservedReplacement(root, dir, name, data, previous, observed)
	if err = errors.Join(err, previous.Close()); err != nil && staged != "" {
		return "", errors.Join(err, root.Remove(staged))
	}
	return staged, err
}

// WriteObservedReplacementStage returns a private stage with verified access
// metadata and written data. The caller must sync and close it before publication.
func WriteObservedReplacementStage(root *os.Root, dir, name string, data []byte, expected os.FileInfo) (string, *os.File, error) {
	previous, observed, err := openForSave(root, name, expected)
	if err != nil {
		return "", nil, err
	}
	path, stage, err := writeObservedReplacementStage(root, dir, name, data, previous, observed)
	if err = errors.Join(err, previous.Close()); err != nil && stage != nil {
		return "", nil, errors.Join(err, stage.Close(), root.Remove(path))
	}
	return path, stage, err
}

func stageFile(root *os.Root, dir string, data []byte, mode os.FileMode, setup func(*os.File) error) (string, error) {
	return stageWithAccess(root, dir, data, stageAccess{mode: mode, verify: setup})
}

type stageAccess struct {
	mode   os.FileMode
	create func(*os.Root, string) (*os.File, error)
	verify func(*os.File) error
}

const (
	stagingNamePrefix   = ".luxo-stage-"
	stagingNameCapacity = len(stagingNamePrefix) + 32
)

// StagingName generates a name for an exclusively created publication file.
func StagingName() string {
	var name [stagingNameCapacity]byte
	return string(fillStagingName(&name))
}

func fillStagingName(name *[stagingNameCapacity]byte) []byte {
	// Twenty bytes encode without padding in the fixed buffer. The first
	// 26 characters preserve the existing 130-bit filename suffix.
	var random [20]byte
	rand.Read(random[:])
	copy(name[:], stagingNamePrefix)
	base32.StdEncoding.Encode(name[len(stagingNamePrefix):], random[:])
	return name[:len(stagingNamePrefix)+26]
}

// StagingPath generates a private staging path under dir.
func StagingPath(dir string) string {
	var name [stagingNameCapacity]byte
	leaf := fillStagingName(&name)
	if dir == "" || dir == "." {
		return string(leaf)
	}
	last := dir[len(dir)-1]
	if os.IsPathSeparator(last) || last == ':' && os.PathSeparator == '\\' {
		// Join handles Windows drive-relative paths and trailing separators.
		return filepath.Join(dir, string(leaf))
	}
	// The generated leaf contains no separators. Append it before cleaning
	// so the basename doesn't need a separate string allocation.
	var path strings.Builder
	path.Grow(len(dir) + 1 + len(leaf))
	path.WriteString(dir)
	path.WriteByte(os.PathSeparator)
	path.Write(leaf)
	return filepath.Clean(path.String())
}

func stageWithAccess(root *os.Root, dir string, data []byte, access stageAccess) (string, error) {
	path := StagingPath(dir)
	file, err := access.open(root, path)
	if err != nil {
		return "", err
	}
	if access.verify != nil {
		err = access.verify(file)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return "", errors.Join(err, root.Remove(path))
	}
	return path, nil
}

func writeStageWithAccess(root *os.Root, dir string, data []byte, access stageAccess) (string, *os.File, error) {
	path := StagingPath(dir)
	file, err := access.open(root, path)
	if err != nil {
		return "", nil, err
	}
	if access.verify != nil {
		err = access.verify(file)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	if err != nil {
		return "", nil, errors.Join(err, file.Close(), root.Remove(path))
	}
	return path, file, nil
}

func (access stageAccess) open(root *os.Root, path string) (*os.File, error) {
	if access.create != nil {
		return access.create(root, path)
	}
	return root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, access.mode)
}

func replaceExisting(root *os.Root, name string, data []byte, previous *os.File, info os.FileInfo) (err error) {
	staged, err := stageExisting(root, name, data, previous, info)
	defer func() {
		if err != nil && staged != "" {
			err = errors.Join(err, root.Remove(staged))
		}
	}()
	if err = errors.Join(err, previous.Close()); err != nil {
		return err
	}
	current, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(current, info) {
		return changedTarget(root, name)
	}
	return root.Rename(staged, name)
}

func openTarget(root *os.Root, path string, data []byte) (*os.File, os.FileInfo, bool, error) {
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	if info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		file, err := root.OpenFile(path, openExistingReadWriteFlags, 0)
		if err == nil {
			opened, same, err := compareOpenedContents(root, path, file, info, data, nil)
			if err != nil {
				return nil, nil, false, errors.Join(err, file.Close())
			}
			return file, opened, same, nil
		}
		// Keep the original write authorization when the optional read cannot open.
	}
	file, info, err := openForSave(root, path, info)
	return file, info, false, err
}

// OpenExisting opens the regular file observed by an earlier Lstat for write
// access without truncating it. The caller owns the validated file handle.
func OpenExisting(root *os.Root, path string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	file, err := openExistingFile(root, path, expected)
	if err != nil {
		return nil, nil, err
	}
	return inspectOpenedTarget(root, path, file, expected)
}

// SyncObservedFile confirms the current identity, size, mode and modification
// time after opening the observed file for writing, then syncs that handle.
// metadataChanged reports a metadata mismatch on the same inode.
func SyncObservedFile(root *os.Root, path string, expected os.FileInfo, metadataChanged error) (err error) {
	file, err := openExistingFile(root, path, expected)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	matches, err := syncTargetMetadataMatches(root, path, file, expected)
	if err != nil {
		return err
	}
	if !matches {
		return metadataChanged
	}
	return file.Sync()
}

const openExistingReadWriteFlags = openExistingFlags&^os.O_WRONLY | os.O_RDWR

func openExistingFile(root *os.Root, path string, expected os.FileInfo) (*os.File, error) {
	return openExistingFileWithFlags(root, path, expected, openExistingFlags)
}

// OpenExistingReadOnly verifies the observed file identity when opening metadata for reading.
func OpenExistingReadOnly(root *os.Root, path string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	file, err := openExistingFileWithFlags(root, path, expected, openExistingReadOnlyFlags)
	if err != nil {
		return nil, nil, err
	}
	return inspectOpenedTarget(root, path, file, expected)
}

// OpenVerifiedExistingReadOnly opens the observed regular file for reading and
// verifies its current identity. The caller owns the verified handle.
func OpenVerifiedExistingReadOnly(root *os.Root, path string, expected os.FileInfo) (*os.File, error) {
	file, err := openExistingFileWithFlags(root, path, expected, openExistingReadOnlyFlags)
	if err != nil {
		return nil, err
	}
	if err := verifyOpenedReadIdentity(root, path, file, expected); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func openExistingFileWithFlags(root *os.Root, path string, expected os.FileInfo, flags int) (*os.File, error) {
	if expected.IsDir() {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(root.Name(), path), Err: syscall.EISDIR}
	}
	if !expected.Mode().IsRegular() {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(root.Name(), path), Err: errors.New("destination must be a regular file")}
	}
	return root.OpenFile(path, flags, 0)
}

func inspectOpenedTarget(root *os.Root, path string, file *os.File, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	opened, err := openedTargetInfo(root, path, file, expected)
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return file, opened, nil
}

func openedTargetInfo(root *os.Root, path string, file *os.File, expected os.FileInfo) (os.FileInfo, error) {
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(opened, expected) {
		return nil, changedTarget(root, path)
	}
	return opened, nil
}

func changedTarget(root *os.Root, path string) error {
	return &os.PathError{Op: "publish", Path: filepath.Join(root.Name(), path), Err: errors.New("destination changed during publication")}
}

func resolveTarget(path string, readlink func(string) (string, error)) (string, error) {
	original := path
	if path == "" {
		return "", &os.PathError{Op: "open", Path: original, Err: os.ErrNotExist}
	}
	for range 255 {
		kind, err := publicationPathType(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if kind&os.ModeSymlink == 0 {
			// A directory is never a valid destination. The later rooted
			// check still rejects one that replaced a regular leaf.
			if kind.IsDir() {
				return "", &os.PathError{Op: "open", Path: path, Err: syscall.EISDIR}
			}
			return path, nil
		}
		link, err := readlink(path)
		if err != nil {
			return "", err
		}
		path = linkTarget(path, link)
	}
	// Recover the platform's symbolic-link error for callers that inspect it.
	if _, err := os.Stat(original); err != nil {
		return "", err
	}
	return "", &os.PathError{Op: "open", Path: original, Err: errors.New("too many symbolic links")}
}
