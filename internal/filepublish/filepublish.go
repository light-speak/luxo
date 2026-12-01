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
	"syscall"
)

// Replace writes data beside path and renames the completed file into place.
// It preserves existing access metadata, follows a destination symbolic link
// and leaves an identical file in place.
func Replace(path string, data []byte, mode os.FileMode) (err error) {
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
	return replaceExisting(root, name, data, previous, info)
}

func compareOpenedContents(root *os.Root, name string, file *os.File, expected os.FileInfo, data []byte) (os.FileInfo, bool, error) {
	opened, stable, err := observeComparisonFile(root, name, file, expected)
	if err != nil || !stable {
		return opened, false, err
	}
	same, err := fileContentsEqual(file, data)
	if !same || err != nil {
		return opened, same, err
	}
	current, err := root.Lstat(name)
	if err != nil {
		return opened, false, err
	}
	if !os.SameFile(current, opened) {
		return opened, false, changedTarget(root, name)
	}
	return opened, current.Size() == opened.Size() && current.ModTime().Equal(opened.ModTime()), nil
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

func stageFile(root *os.Root, dir string, data []byte, mode os.FileMode, setup func(*os.File) error) (string, error) {
	return stageWithAccess(root, dir, data, stageAccess{mode: mode, verify: setup})
}

type stageAccess struct {
	mode   os.FileMode
	create func(*os.Root, string) (*os.File, error)
	verify func(*os.File) error
}

func stagingName() string {
	const prefix = ".luxo-stage-"
	// Twenty bytes encode without padding in the fixed buffer. The first
	// 26 characters preserve the existing 130-bit filename suffix.
	var random [20]byte
	var name [len(prefix) + 32]byte
	rand.Read(random[:])
	copy(name[:], prefix)
	base32.StdEncoding.Encode(name[len(prefix):], random[:])
	return string(name[:len(prefix)+26])
}

func stageWithAccess(root *os.Root, dir string, data []byte, access stageAccess) (string, error) {
	path := stagingName()
	if dir != "." {
		path = filepath.Join(dir, path)
	}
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
			opened, same, err := compareOpenedContents(root, path, file, info, data)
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

const openExistingReadWriteFlags = openExistingFlags&^os.O_WRONLY | os.O_RDWR

func openExistingFile(root *os.Root, path string, expected os.FileInfo) (*os.File, error) {
	if expected.IsDir() {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(root.Name(), path), Err: syscall.EISDIR}
	}
	if !expected.Mode().IsRegular() {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(root.Name(), path), Err: errors.New("destination must be a regular file")}
	}
	return root.OpenFile(path, openExistingFlags, 0)
}

func inspectOpenedTarget(root *os.Root, path string, file *os.File, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	opened, err := file.Stat()
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	if !opened.Mode().IsRegular() || !os.SameFile(opened, expected) {
		return nil, nil, errors.Join(changedTarget(root, path), file.Close())
	}
	return file, opened, nil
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
