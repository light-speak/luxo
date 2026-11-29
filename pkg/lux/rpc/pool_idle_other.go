//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows

package rpc

// Preserve idle sockets on platforms without a nonblocking TCP status check.
func idleSocketHasNoEvent(uintptr) bool { return true }
