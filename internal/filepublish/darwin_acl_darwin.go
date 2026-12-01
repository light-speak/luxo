package filepublish

import (
	"errors"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	darwinSystemLibrary = "/usr/lib/libSystem.B.dylib"
	darwinACLExtended   = 0x100
	darwinACLNoInherit  = 1 << 17
	darwinFileSecMode   = 4
	darwinFileSecACL    = 5
	darwinRemoveACL     = 1
)

// Native ACL and file-security objects stay owned by libc.
type darwinACLAPI struct {
	open             uintptr
	getACL           uintptr
	allocateACL      uintptr
	freeACL          uintptr
	getACLFlags      uintptr
	addACLFlag       uintptr
	aclSize          uintptr
	encodeACL        uintptr
	decodeACL        uintptr
	allocateSecurity uintptr
	freeSecurity     uintptr
	property         uintptr
	chmod            uintptr
}

var darwinACL = sync.OnceValues(loadDarwinACL)

func loadDarwinACL() (*darwinACLAPI, error) {
	return loadDarwinACLFrom(darwinSystemLibrary, purego.Dlsym, purego.Dlclose)
}

func loadDarwinACLFrom(path string, lookup func(uintptr, string) (uintptr, error), closeLibrary func(uintptr) error) (*darwinACLAPI, error) {
	// PureGo reads the loader's thread-local diagnostic in a separate call.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	library, err := purego.Dlopen(path, purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return nil, err
	}
	api := new(darwinACLAPI)
	for _, binding := range []struct {
		name string
		addr *uintptr
	}{
		{"openx_np", &api.open}, {"acl_get_fd_np", &api.getACL}, {"acl_init", &api.allocateACL},
		{"acl_free", &api.freeACL}, {"acl_get_flagset_np", &api.getACLFlags}, {"acl_add_flag_np", &api.addACLFlag},
		{"acl_size", &api.aclSize}, {"acl_copy_ext_native", &api.encodeACL}, {"acl_copy_int_native", &api.decodeACL},
		{"filesec_init", &api.allocateSecurity}, {"filesec_free", &api.freeSecurity},
		{"filesec_set_property", &api.property}, {"fchmodx_np", &api.chmod},
	} {
		*binding.addr, err = lookup(library, binding.name)
		if err != nil {
			return nil, errors.Join(err, closeLibrary(library))
		}
	}
	return api, nil
}

func (api *darwinACLAPI) readACL(fd int32) ([]byte, error) {
	// SyscallN saves errno before returning to Go, where the runtime may
	// change the thread-local value even on a locked OS thread.
	acl, _, nativeErr := purego.SyscallN(api.getACL, uintptr(fd), darwinACLExtended)
	if acl == 0 {
		if syscall.Errno(uint32(nativeErr)) == syscall.ENOENT {
			return nil, nil
		}
		return nil, darwinErrno(nativeErr)
	}
	defer purego.SyscallN(api.freeACL, acl)
	rawSize, _, nativeErr := purego.SyscallN(api.aclSize, acl)
	size := int64(rawSize)
	if size < 0 {
		return nil, darwinErrno(nativeErr)
	}
	if size == 0 {
		return nil, syscall.EIO
	}
	value := make([]byte, size)
	written, _, nativeErr := purego.SyscallN(api.encodeACL, uintptr(unsafe.Pointer(&value[0])), acl, uintptr(size))
	if int64(written) < 0 {
		return nil, darwinErrno(nativeErr)
	}
	if written != rawSize {
		return nil, syscall.EIO
	}
	return value, nil
}

func (api *darwinACLAPI) createProtected(path string) (int, error) {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return -1, err
	}
	acl, _, nativeErr := purego.SyscallN(api.allocateACL, 1)
	if acl == 0 {
		return -1, darwinErrno(nativeErr)
	}
	defer purego.SyscallN(api.freeACL, acl)
	var flags uintptr
	if err := darwinStatus(purego.SyscallN(api.getACLFlags, acl, uintptr(unsafe.Pointer(&flags)))); err != nil {
		return -1, err
	}
	if err := darwinStatus(purego.SyscallN(api.addACLFlag, flags, darwinACLNoInherit)); err != nil {
		return -1, err
	}
	security, err := api.newSecurity(0)
	if err != nil {
		return -1, err
	}
	defer purego.SyscallN(api.freeSecurity, security)
	if err := darwinStatus(purego.SyscallN(api.property, security, darwinFileSecACL, uintptr(unsafe.Pointer(&acl)))); err != nil {
		return -1, err
	}
	const openFlags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_CLOEXEC | unix.O_NOFOLLOW_ANY
	fd, _, nativeErr := purego.SyscallN(api.open, uintptr(unsafe.Pointer(name)), openFlags, security)
	if int32(fd) < 0 {
		return -1, darwinErrno(nativeErr)
	}
	return int(int32(fd)), nil
}

func (api *darwinACLAPI) applyACL(fd int32, mode uint16, aclBytes []byte) error {
	security, err := api.newSecurity(mode)
	if err != nil {
		return err
	}
	defer purego.SyscallN(api.freeSecurity, security)
	if len(aclBytes) == 0 {
		if err := darwinStatus(purego.SyscallN(api.property, security, darwinFileSecACL, darwinRemoveACL)); err != nil {
			return err
		}
	} else {
		acl, _, nativeErr := purego.SyscallN(api.decodeACL, uintptr(unsafe.Pointer(&aclBytes[0])))
		if acl == 0 {
			return darwinErrno(nativeErr)
		}
		defer purego.SyscallN(api.freeACL, acl)
		if err := darwinStatus(purego.SyscallN(api.property, security, darwinFileSecACL, uintptr(unsafe.Pointer(&acl)))); err != nil {
			return err
		}
	}
	return darwinStatus(purego.SyscallN(api.chmod, uintptr(fd), security))
}

func (api *darwinACLAPI) newSecurity(mode uint16) (uintptr, error) {
	security, _, nativeErr := purego.SyscallN(api.allocateSecurity)
	if security == 0 {
		return 0, darwinErrno(nativeErr)
	}
	if err := darwinStatus(purego.SyscallN(api.property, security, darwinFileSecMode, uintptr(unsafe.Pointer(&mode)))); err != nil {
		purego.SyscallN(api.freeSecurity, security)
		return 0, err
	}
	return security, nil
}

func darwinStatus(status, _ uintptr, nativeErr uintptr) error {
	if int32(status) == 0 {
		return nil
	}
	return darwinErrno(nativeErr)
}

func darwinErrno(code uintptr) error {
	err := syscall.Errno(uint32(code))
	if err == 0 {
		return syscall.EIO
	}
	return err
}
