package idleprobe

import (
	"net"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Linux readiness notifications respect SO_RCVLOWAT. A single stale byte
// below that threshold still corrupts the next LRPC response.
func TestSocketIdleBelowReceiveLowWater(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if controlErr := raw.Control(func(fd uintptr) {
		err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVLOWAT, 256)
	}); controlErr != nil || err != nil {
		t.Fatalf("set low water mark: control=%v setsockopt=%v", controlErr, err)
	}
	if _, err := peer.Write([]byte{'x'}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		var queued int
		var idle bool
		if controlErr := raw.Control(func(fd uintptr) {
			queued, err = unix.IoctlGetInt(int(fd), unix.TIOCINQ)
			idle = SocketIdle(fd)
		}); controlErr != nil || err != nil {
			t.Fatalf("check pending bytes: control=%v ioctl=%v", controlErr, err)
		}
		if queued == 1 {
			if idle {
				t.Fatal("reused a TCP connection with a pending byte")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("TCP connection never received the test byte")
}
