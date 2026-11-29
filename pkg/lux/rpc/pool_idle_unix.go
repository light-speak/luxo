//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package rpc

import "golang.org/x/sys/unix"

func idleSocketHasNoEvent(fd uintptr) bool {
	var pending [1]byte
	_, _, err := unix.Recvfrom(int(fd), pending[:], unix.MSG_DONTWAIT|unix.MSG_PEEK)
	// An idle RPC socket has no pending bytes. EOF, unsolicited bytes, and
	// transport failures make it unsuitable for the next request.
	return err == unix.EAGAIN || err == unix.EWOULDBLOCK || err == unix.EINTR
}
