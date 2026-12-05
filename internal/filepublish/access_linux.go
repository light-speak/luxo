package filepublish

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	accessACLName        = "system.posix_acl_access"
	accessACLNameCString = accessACLName + "\x00"
)

var emptyLinuxACLValue byte

type linuxAccess struct {
	mode           uint32
	uid            uint32
	gid            uint32
	aclUnsupported bool
	acl            []byte
}

func openForSave(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	file, err := openExistingFile(root, name, expected)
	if err != nil {
		return nil, nil, err
	}
	return file, expected, nil
}

func stageExisting(root *os.Root, name string, data []byte, previous *os.File, expected os.FileInfo) (string, error) {
	return stageObservedReplacement(root, ".", name, data, previous, expected)
}

func stageObservedReplacement(root *os.Root, dir, name string, data []byte, previous *os.File, expected os.FileInfo) (string, error) {
	access, err := captureLinuxSaveAccess(root, name, previous, expected)
	if err != nil {
		return "", err
	}
	return stageWithAccess(root, dir, data, stageAccess{verify: access.restore})
}

func writeObservedReplacementStage(root *os.Root, dir, name string, data []byte, previous *os.File, expected os.FileInfo) (string, *os.File, error) {
	access, err := captureLinuxSaveAccess(root, name, previous, expected)
	if err != nil {
		return "", nil, err
	}
	return writeStageWithAccess(root, dir, data, stageAccess{verify: access.restore})
}

// The caller owns file. Use the same descriptor observation for identity and
// access metadata instead of constructing a FileInfo just to check identity.
func captureLinuxSaveAccess(root *os.Root, name string, file *os.File, expected os.FileInfo) (linuxAccess, error) {
	defer runtime.KeepAlive(file)
	fd := int(file.Fd())
	info, err := statLinuxSaveTarget(root, name, file, fd, expected)
	if err != nil {
		return linuxAccess{}, err
	}
	access, err := linuxAccessFromStat(fd, uint32(info.Mode), info.Uid, info.Gid)
	if err != nil {
		return linuxAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: err}
	}
	return access, nil
}

func observeComparisonFile(root *os.Root, name string, file *os.File, expected os.FileInfo) (os.FileInfo, bool, error) {
	defer runtime.KeepAlive(file)
	info, err := statLinuxSaveTarget(root, name, file, int(file.Fd()), expected)
	if err != nil {
		return nil, false, err
	}
	observed := expected.Sys().(*syscall.Stat_t)
	return expected, info.Size == observed.Size && info.Mode == observed.Mode && info.Mtim == observed.Mtim, nil
}

func verifyOpenedReadIdentity(root *os.Root, path string, file *os.File, expected os.FileInfo) error {
	if !os.SameFile(expected, expected) {
		_, err := openedTargetInfo(root, path, file, expected)
		return err
	}
	defer runtime.KeepAlive(file)
	_, err := statLinuxSaveTarget(root, path, file, int(file.Fd()), expected)
	return err
}

func syncTargetMetadataMatches(root *os.Root, path string, file *os.File, expected os.FileInfo) (bool, error) {
	if !os.SameFile(expected, expected) {
		_, err := openedTargetInfo(root, path, file, expected)
		return false, err
	}
	defer runtime.KeepAlive(file)
	info, err := statLinuxSaveTarget(root, path, file, int(file.Fd()), expected)
	if err != nil {
		return false, err
	}
	observed := expected.Sys().(*syscall.Stat_t)
	// These are the Linux mode bits exposed by FileInfo.Mode for a regular file.
	const modeMask = syscall.S_ISUID | syscall.S_ISGID | syscall.S_ISVTX | 0777
	return info.Size == observed.Size && info.Mode&modeMask == observed.Mode&modeMask &&
		info.Mtim == observed.Mtim, nil
}

func statLinuxSaveTarget(root *os.Root, name string, file *os.File, fd int, expected os.FileInfo) (syscall.Stat_t, error) {
	if fd < 0 {
		return syscall.Stat_t{}, &os.PathError{Op: "stat", Path: file.Name(), Err: os.ErrClosed}
	}
	var info syscall.Stat_t
	var err error = syscall.EINTR
	for err == syscall.EINTR {
		err = syscall.Fstat(fd, &info)
	}
	if err != nil {
		return syscall.Stat_t{}, &os.PathError{Op: "stat", Path: file.Name(), Err: err}
	}
	observed, ok := expected.Sys().(*syscall.Stat_t)
	if !ok || info.Mode&syscall.S_IFMT != syscall.S_IFREG || info.Dev != observed.Dev || info.Ino != observed.Ino {
		return syscall.Stat_t{}, changedTarget(root, name)
	}
	return info, nil
}

func captureAccess(file *os.File) (stageAccess, error) {
	defer runtime.KeepAlive(file)
	access, err := readLinuxAccess(int(file.Fd()))
	if err != nil {
		return stageAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: err}
	}
	return stageAccess{verify: access.restore}, nil
}

func readLinuxAccess(fd int) (linuxAccess, error) {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return linuxAccess{}, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return linuxAccess{}, errors.New("access metadata source must be a regular file")
	}
	return linuxAccessFromStat(fd, uint32(info.Mode), info.Uid, info.Gid)
}

func linuxAccessFromStat(fd int, mode, uid, gid uint32) (linuxAccess, error) {
	acl, unsupported, err := readLinuxACL(fd)
	if err != nil {
		return linuxAccess{}, err
	}
	return linuxAccess{mode: mode & 0777, uid: uid, gid: gid, aclUnsupported: unsupported, acl: acl}, nil
}

func readLinuxACL(fd int) ([]byte, bool, error) {
	for attempt := range 3 {
		size, err := linuxACLDataCall(unix.SYS_FGETXATTR, fd, nil)
		if errors.Is(err, unix.ENODATA) {
			return nil, false, nil
		}
		if attempt == 0 && errors.Is(err, unix.EOPNOTSUPP) {
			return nil, true, nil
		}
		if err != nil {
			return nil, false, err
		}
		acl := make([]byte, size)
		size, err = linuxACLDataCall(unix.SYS_FGETXATTR, fd, acl)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		return acl[:size], false, nil
	}
	return nil, false, unix.ERANGE
}

// The fixed attribute name already ends in NUL. The get and set calls use
// the same Linux syscall arguments as x/sys without copying that name.
func linuxACLDataCall(operation uintptr, fd int, value []byte) (int, error) {
	buffer := unsafe.SliceData(value)
	if len(value) == 0 {
		buffer = &emptyLinuxACLValue
	}
	n, _, errno := syscall.Syscall6(operation, uintptr(fd),
		uintptr(unsafe.Pointer(unsafe.StringData(accessACLNameCString))),
		uintptr(unsafe.Pointer(buffer)), uintptr(len(value)), 0, 0)
	if errno != 0 {
		return int(n), errno
	}
	return int(n), nil
}

func removeLinuxACL(fd int) error {
	_, _, errno := syscall.Syscall(unix.SYS_FREMOVEXATTR, uintptr(fd),
		uintptr(unsafe.Pointer(unsafe.StringData(accessACLNameCString))), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func (access linuxAccess) restore(file *os.File) error {
	defer runtime.KeepAlive(file)
	if err := access.restoreAndVerify(int(file.Fd())); err != nil {
		return &os.PathError{Op: "preserve access metadata", Path: file.Name(), Err: err}
	}
	return nil
}

func (access linuxAccess) restoreAndVerify(fd int) error {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return err
	}
	if access.aclUnsupported {
		if err := verifyLinuxACLUnsupported(fd); err != nil {
			return err
		}
	}
	if info.Uid != access.uid || info.Gid != access.gid {
		if err := unix.Fchown(fd, int(access.uid), int(access.gid)); err != nil {
			return err
		}
	}
	if err := access.restorePermissions(fd); err != nil {
		return err
	}
	got, err := readLinuxAccess(fd)
	if err != nil {
		return err
	}
	if got.mode != access.mode || got.uid != access.uid || got.gid != access.gid ||
		got.aclUnsupported != access.aclUnsupported || !bytes.Equal(got.acl, access.acl) {
		return errors.New("staged file access metadata differs from the original")
	}
	return nil
}

func (access linuxAccess) restorePermissions(fd int) error {
	if access.aclUnsupported {
		return unix.Fchmod(fd, access.mode)
	}
	if len(access.acl) != 0 {
		// Setting a POSIX access ACL updates the associated mode bits together.
		_, err := linuxACLDataCall(unix.SYS_FSETXATTR, fd, access.acl)
		return err
	}
	// An inherited ACL can exist behind a zero mask on the new inode.
	// Remove it before restoring nonzero group permissions.
	if err := removeLinuxACL(fd); err != nil && !errors.Is(err, unix.ENODATA) {
		return err
	}
	return unix.Fchmod(fd, access.mode)
}

// Confirm capabilities before changing mode on a stage that might have
// inherited an ACL. An empty ACL on a supporting filesystem is different.
func verifyLinuxACLUnsupported(fd int) error {
	_, err := linuxACLDataCall(unix.SYS_FGETXATTR, fd, nil)
	switch {
	case errors.Is(err, unix.EOPNOTSUPP):
		return nil
	case err == nil, errors.Is(err, unix.ENODATA):
		return errors.New("staged file supports access ACLs but the original does not")
	default:
		return err
	}
}
