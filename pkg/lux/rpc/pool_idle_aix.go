package rpc

import "golang.org/x/sys/unix"

func idleSocketHasNoEvent(fd uintptr) bool {
	// AIX lacks MSG_DONTWAIT. A zero-timeout poll also handles blocking sockets.
	fds := [1]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds[:], 0)
	return err == nil && n == 0
}
