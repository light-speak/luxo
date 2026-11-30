//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows

package idleprobe

// Preserve idle sockets on platforms without a nonblocking TCP status check.
func SocketIdle(uintptr) bool { return true }
