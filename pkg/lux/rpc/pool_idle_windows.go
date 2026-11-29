package rpc

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var idleWSAPoll = windows.NewLazySystemDLL("ws2_32.dll").NewProc("WSAPoll")

func idleSocketHasNoEvent(fd uintptr) bool {
	// WSAPOLLFD uses a pointer-sized SOCKET and two SHORT fields.
	poll := struct {
		fd      uintptr
		events  int16
		revents int16
	}{fd: fd, events: 0x0100} // POLLRDNORM
	n, _, _ := idleWSAPoll.Call(uintptr(unsafe.Pointer(&poll)), 1, 0)
	return n == 0
}
