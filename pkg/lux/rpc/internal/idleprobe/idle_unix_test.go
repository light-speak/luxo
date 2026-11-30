//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package idleprobe

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestIdleSocketProbe(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])

	if !SocketIdle(uintptr(pair[0])) {
		t.Fatal("healthy blocking socket was not reusable")
	}
	if err := unix.SetNonblock(pair[0], true); err != nil {
		t.Fatal(err)
	}
	if n, err := unix.Write(pair[1], []byte{'x'}); n != 1 || err != nil {
		t.Fatalf("want one pending byte, wrote %d: %v", n, err)
	}
	if SocketIdle(uintptr(pair[0])) {
		t.Fatal("socket with unsolicited data was reusable")
	}
	var data [1]byte
	if n, err := unix.Read(pair[0], data[:]); n != 1 || err != nil || data[0] != 'x' {
		t.Fatalf("probe consumed data: read %d bytes (%q): %v", n, data[:], err)
	}
	if err := unix.Shutdown(pair[1], unix.SHUT_WR); err != nil {
		t.Fatal(err)
	}
	if SocketIdle(uintptr(pair[0])) {
		t.Fatal("socket after peer write shutdown was reusable")
	}
}
