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
	mode uint32
	uid  uint32
	gid  uint32
	acl  []byte
}

func openForSave(root *os.Root, name string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	file, err := openExistingFile(root, name, expected)
	if err != nil {
		return nil, nil, err
	}
	return file, expected, nil
}

func stageExisting(root *os.Root, name string, data []byte, previous *os.File, expected os.FileInfo) (string, error) {
	access, err := captureLinuxSaveAccess(root, name, previous, expected)
	if err != nil {
		return "", err
	}
	return stageWithAccess(root, ".", data, stageAccess{verify: access.restore})
}

// The caller owns file. Use the same descriptor observation for identity and
// access metadata instead of constructing a FileInfo just to check identity.
func captureLinuxSaveAccess(root *os.Root, name string, file *os.File, expected os.FileInfo) (linuxAccess, error) {
	defer runtime.KeepAlive(file)
	fd := int(file.Fd())
	if fd < 0 {
		return linuxAccess{}, &os.PathError{Op: "stat", Path: file.Name(), Err: os.ErrClosed}
	}
	var info syscall.Stat_t
	var err error = syscall.EINTR
	for err == syscall.EINTR {
		err = syscall.Fstat(fd, &info)
	}
	if err != nil {
		return linuxAccess{}, &os.PathError{Op: "stat", Path: file.Name(), Err: err}
	}
	observed, ok := expected.Sys().(*syscall.Stat_t)
	if !ok || info.Mode&syscall.S_IFMT != syscall.S_IFREG || info.Dev != observed.Dev || info.Ino != observed.Ino {
		return linuxAccess{}, changedTarget(root, name)
	}
	acl, err := readLinuxACL(fd)
	if err != nil {
		return linuxAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: err}
	}
	return linuxAccess{mode: uint32(info.Mode & 0777), uid: info.Uid, gid: info.Gid, acl: acl}, nil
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
	acl, err := readLinuxACL(fd)
	if err != nil {
		return linuxAccess{}, err
	}
	return linuxAccess{mode: info.Mode & 0777, uid: info.Uid, gid: info.Gid, acl: acl}, nil
}

func readLinuxACL(fd int) ([]byte, error) {
	for range 3 {
		size, err := linuxACLDataCall(unix.SYS_FGETXATTR, fd, nil)
		if errors.Is(err, unix.ENODATA) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		acl := make([]byte, size)
		size, err = linuxACLDataCall(unix.SYS_FGETXATTR, fd, acl)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return acl[:size], nil
	}
	return nil, unix.ERANGE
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
	if got.mode != access.mode || got.uid != access.uid || got.gid != access.gid || !bytes.Equal(got.acl, access.acl) {
		return errors.New("staged file access metadata differs from the original")
	}
	return nil
}

func (access linuxAccess) restorePermissions(fd int) error {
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
