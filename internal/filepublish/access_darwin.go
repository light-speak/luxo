package filepublish

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

type darwinAccess struct {
	uid  uint32
	gid  uint32
	mode uint16
	acl  []byte
}

func stageExisting(root *os.Root, _ string, data []byte, previous *os.File, _ os.FileInfo) (string, error) {
	return StageReplacement(root, ".", data, previous)
}

func captureAccess(file *os.File) (stageAccess, error) {
	api, err := darwinACL()
	if err != nil {
		return stageAccess{}, err
	}
	access, err := api.readAccess(file)
	if err != nil {
		return stageAccess{}, err
	}
	return stageAccess{create: api.createStage, verify: func(staged *os.File) error {
		return api.restoreAccess(staged, access)
	}}, nil
}

func (api *darwinACLAPI) readAccess(file *os.File) (darwinAccess, error) {
	defer runtime.KeepAlive(file)
	access, err := api.readAccessFD(int(file.Fd()))
	if err != nil {
		return darwinAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: err}
	}
	return access, nil
}

func (api *darwinACLAPI) readAccessFD(fd int) (darwinAccess, error) {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return darwinAccess{}, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return darwinAccess{}, errors.New("access metadata source must be a regular file")
	}
	acl, err := api.readACL(int32(fd))
	if err != nil {
		return darwinAccess{}, err
	}
	return darwinAccess{uid: info.Uid, gid: info.Gid, mode: info.Mode & 0777, acl: acl}, nil
}

func (access darwinAccess) equal(other darwinAccess) bool {
	return access.uid == other.uid && access.gid == other.gid && access.mode == other.mode && bytes.Equal(access.acl, other.acl)
}

func (api *darwinACLAPI) restoreAccess(file *os.File, access darwinAccess) error {
	defer runtime.KeepAlive(file)
	if err := api.restoreAccessFD(int(file.Fd()), access); err != nil {
		return &os.PathError{Op: "preserve access metadata", Path: file.Name(), Err: err}
	}
	return nil
}

func (api *darwinACLAPI) restoreAccessFD(fd int, access darwinAccess) error {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return err
	}
	if info.Uid != access.uid || info.Gid != access.gid {
		if err := unix.Fchown(fd, int(access.uid), int(access.gid)); err != nil {
			return err
		}
	}
	if err := api.applyACL(int32(fd), access.mode, access.acl); err != nil {
		return err
	}
	got, err := api.readAccessFD(fd)
	if err != nil {
		return err
	}
	if !access.equal(got) {
		return errors.New("staged file access metadata differs from the original")
	}
	return nil
}

func (api *darwinACLAPI) createStage(root *os.Root, path string) (*os.File, error) {
	dir, name := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	parent, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	physicalParent, err := darwinDescriptorPath(parent)
	if err != nil {
		return nil, err
	}
	physicalPath := filepath.Join(physicalParent, name)
	fd, err := api.createProtected(physicalPath)
	if err != nil {
		return nil, &os.PathError{Op: "create protected stage", Path: physicalPath, Err: err}
	}
	staged := os.NewFile(uintptr(fd), physicalPath)
	return api.finishStage(root, path, name, staged)
}

// finishStage transfers the handle only after verifying identity and permissions.
func (api *darwinACLAPI) finishStage(root *os.Root, path, name string, staged *os.File) (*os.File, error) {
	if err := validateDarwinStage(root, path, staged); err != nil {
		return nil, errors.Join(err, discardDarwinStage(staged, name))
	}
	if err := api.validateStageProtection(staged); err != nil {
		return nil, errors.Join(err, discardDarwinStage(staged, name))
	}
	return staged, nil
}

func (api *darwinACLAPI) validateStageProtection(staged *os.File) error {
	access, err := api.readAccess(staged)
	if err != nil {
		return err
	}
	if access.mode != 0 || len(access.acl) != 0 {
		return &os.PathError{Op: "validate protected stage", Path: staged.Name(), Err: errors.New("staged file inherited access")}
	}
	return nil
}

func validateDarwinStage(root *os.Root, path string, staged *os.File) error {
	info, err := staged.Stat()
	if err != nil {
		return err
	}
	anchored, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, anchored) {
		return changedTarget(root, path)
	}
	return nil
}

func discardDarwinStage(staged *os.File, name string) (err error) {
	defer func() { err = errors.Join(err, staged.Close()) }()
	path, err := darwinDescriptorPath(staged)
	if err != nil {
		return err
	}
	if filepath.Base(path) != name {
		return &os.PathError{Op: "remove protected stage", Path: path, Err: errors.New("staged file was renamed")}
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err := validateDarwinStage(root, name, staged); err != nil {
		return err
	}
	return root.Remove(name)
}

func darwinDescriptorPath(file *os.File) (string, error) {
	defer runtime.KeepAlive(file)
	var buffer [unix.PathMax]byte
	var pinned runtime.Pinner
	pinned.Pin(&buffer[0])
	defer pinned.Unpin()
	if _, err := unix.FcntlInt(file.Fd(), unix.F_GETPATH, int(uintptr(unsafe.Pointer(&buffer[0])))); err != nil {
		return "", &os.PathError{Op: "resolve descriptor path", Path: file.Name(), Err: err}
	}
	end := bytes.IndexByte(buffer[:], 0)
	if end < 1 || buffer[0] != '/' {
		return "", &os.PathError{Op: "resolve descriptor path", Path: file.Name(), Err: unix.EINVAL}
	}
	return string(buffer[:end]), nil
}
