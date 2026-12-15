//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package idleprobe

import "syscall"

func SocketIdle(fd uintptr) bool {
	// The standard library keeps the unused address on the stack.
	// With x/sys/unix.Recvfrom the Linux address escapes on every borrow.
	var pending [1]byte
	_, _, err := syscall.Recvfrom(int(fd), pending[:], syscall.MSG_DONTWAIT|syscall.MSG_PEEK)
	// An idle RPC socket has no pending bytes. EOF, unsolicited bytes, and
	// transport failures make it unsuitable for the next request.
	return err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR
}
