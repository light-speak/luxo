package filepublish

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func comparisonReadUnavailable(err error) bool {
	// An existing handle can deny reads while permitting writes and replacement.
	return errors.Is(err, os.ErrPermission) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

func linkTarget(path, link string) string {
	if filepath.IsAbs(link) || filepath.VolumeName(link) != "" {
		return link
	}
	if link != "" && os.IsPathSeparator(link[0]) {
		return filepath.VolumeName(path) + link
	}
	// Keep the kernel's resolution order for parent components in links.
	dir, _ := filepath.Split(path)
	return dir + link
}

const windowsAccessInformation = windows.OWNER_SECURITY_INFORMATION | windows.GROUP_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION | windows.LABEL_SECURITY_INFORMATION

type windowsAccess struct {
	descriptor *windows.SECURITY_DESCRIPTOR
	sddl       string
	control    windows.SECURITY_DESCRIPTOR_CONTROL
	regular    bool
}

func stageExisting(root *os.Root, _ string, data []byte, previous *os.File, _ os.FileInfo) (string, error) {
	return StageReplacement(root, ".", data, previous)
}

func captureAccess(file *os.File) (stageAccess, error) {
	access, err := readWindowsAccess(file)
	if err != nil {
		return stageAccess{}, err
	}
	return access.forReplacement(file)
}

// forReplacement binds captured security metadata to the source file's type.
func (access windowsAccess) forReplacement(file *os.File) (stageAccess, error) {
	return access.forReplacementWithControl(file, nil)
}

type windowsControlReader func(*windows.SECURITY_DESCRIPTOR) (windows.SECURITY_DESCRIPTOR_CONTROL, error)

func (access windowsAccess) forReplacementWithControl(file *os.File, readControl windowsControlReader) (stageAccess, error) {
	var control windows.SECURITY_DESCRIPTOR_CONTROL
	var err error
	if readControl == nil {
		control, _, err = access.descriptor.Control()
	} else {
		control, err = readControl(access.descriptor)
	}
	if err != nil {
		return stageAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: err}
	}
	access.control = control
	if access.control&windows.SE_DACL_AUTO_INHERITED != 0 && access.control&windows.SE_DACL_PROTECTED == 0 {
		info, err := file.Stat()
		if err != nil {
			return stageAccess{}, err
		}
		access.regular = info.Mode().IsRegular()
	}
	return stageAccess{create: access.create, verify: access.verify}, nil
}

func readWindowsAccess(file *os.File) (windowsAccess, error) {
	defer runtime.KeepAlive(file)
	descriptor, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windowsAccessInformation)
	if err != nil {
		return windowsAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: err}
	}
	if sddl := descriptor.String(); sddl != "" {
		return windowsAccess{descriptor: descriptor, sddl: sddl}, nil
	}
	return windowsAccess{}, &os.PathError{Op: "read access metadata", Path: file.Name(), Err: errors.New("cannot represent file access descriptor")}
}

func (access windowsAccess) create(root *os.Root, path string) (*os.File, error) {
	dir, name := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	parent, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	objectName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		Length:             uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})),
		RootDirectory:      windows.Handle(parent.Fd()),
		ObjectName:         objectName,
		Attributes:         windows.OBJ_CASE_INSENSITIVE,
		SecurityDescriptor: access.descriptor,
	}
	var handle windows.Handle
	const sharing = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	const options = windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_NON_DIRECTORY_FILE | windows.FILE_OPEN_REPARSE_POINT
	rights := uint32(windows.FILE_GENERIC_WRITE)
	if access.control&windows.SE_DACL_AUTO_INHERITED != 0 {
		rights |= windows.WRITE_DAC
	}
	err = windows.NtCreateFile(&handle, rights, &attributes, &windows.IO_STATUS_BLOCK{}, nil,
		windows.FILE_ATTRIBUTE_NORMAL, sharing, windows.FILE_CREATE, options, 0, 0)
	name = filepath.Join(root.Name(), path)
	if err != nil {
		if status, ok := err.(windows.NTStatus); ok {
			err = status.Errno()
		}
		return nil, &os.PathError{Op: "create protected stage", Path: name, Err: err}
	}
	return os.NewFile(uintptr(handle), name), nil
}

func (access windowsAccess) verify(file *os.File) error {
	actual, err := readWindowsAccess(file)
	if err != nil {
		return err
	}
	if actual.sddl == access.sddl {
		return nil
	}
	if access.control&windows.SE_DACL_AUTO_INHERITED != 0 {
		// Windows may discard the automatic inheritance marker at creation.
		// Reapply the same DACL before writing any data, then check the full descriptor.
		if err := access.reapplyDACL(file); err != nil {
			return &os.PathError{Op: "restore stage DACL", Path: file.Name(), Err: err}
		}
		actual, err = readWindowsAccess(file)
		if err != nil {
			return err
		}
		if actual.sddl == access.sddl {
			return nil
		}
		if access.regular {
			same, err := equalRegularFileWindowsAccess(access, actual)
			if err != nil {
				return &os.PathError{Op: "compare access metadata", Path: file.Name(), Err: err}
			}
			if same {
				return nil
			}
		}
	}
	return &os.PathError{Op: "preserve access metadata", Path: file.Name(), Err: errors.New("staged file access descriptor differs from the original")}
}

func (access windowsAccess) reapplyDACL(file *os.File) error {
	dacl, _, err := access.descriptor.DACL()
	if err != nil {
		return err
	}
	var flags windows.SECURITY_INFORMATION = windows.DACL_SECURITY_INFORMATION
	if access.control&windows.SE_DACL_PROTECTED != 0 {
		flags |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	} else {
		flags |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	}
	defer runtime.KeepAlive(file)
	defer runtime.KeepAlive(access.descriptor)
	return windows.SetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, flags, nil, nil, dacl, nil)
}

func equalRegularFileWindowsAccess(original, staged windowsAccess) (bool, error) {
	originalSDDL, err := withoutChildInheritanceFlags(original.descriptor)
	if err != nil {
		return false, err
	}
	stagedSDDL, err := withoutChildInheritanceFlags(staged.descriptor)
	if err != nil {
		return false, err
	}
	return originalSDDL == stagedSDDL, nil
}

func withoutChildInheritanceFlags(descriptor *windows.SECURITY_DESCRIPTOR) (string, error) {
	return normalizeWindowsAccess(descriptor, nil)
}

type windowsACEReader func(*windows.ACL, uint32) (*windows.ACCESS_ALLOWED_ACE, error)

func normalizeWindowsAccess(descriptor *windows.SECURITY_DESCRIPTOR, readACE windowsACEReader) (string, error) {
	// Use a detached copy. Updating file security may add child propagation flags
	// to inherited entries. Regular files have no children to receive them.
	absolute, err := descriptor.ToAbsolute()
	if err != nil {
		return "", err
	}
	dacl, _, err := absolute.DACL()
	if err != nil {
		return "", err
	}
	if dacl != nil {
		count := uint32(dacl.AceCount)
		for index := range count {
			var ace *windows.ACCESS_ALLOWED_ACE
			if readACE == nil {
				err = windows.GetAce(dacl, index, &ace)
			} else {
				ace, err = readACE(dacl, index)
			}
			if err != nil {
				return "", err
			}
			if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
				ace.Header.AceFlags &^= windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
			}
		}
	}
	if sddl := absolute.String(); sddl != "" {
		return sddl, nil
	}
	return "", errors.New("cannot represent file access descriptor")
}
