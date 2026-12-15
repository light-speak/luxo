package rpc

import (
	"net"
	"syscall"

	"github.com/light-speak/luxo/pkg/lux/rpc/internal/idleprobe"
)

// A readiness check can precede a rolling restart. Drop a retired TCP socket
// before sending a single byte. Once a write starts the call is never retried.
func reusableTCP(conn net.Conn) bool {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return true
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return false
	}
	var idle bool
	return raw.Control(func(fd uintptr) { idle = idleprobe.SocketIdle(fd) }) == nil && idle
}

// Take each entry from the FIFO before inspecting it so no request uses a socket
// during its check. Healthy sockets go to the tail, after the original entries.
func (p *Pool) pruneIdleSockets(socketIdle func(uintptr) bool) bool {
	idle := len(p.conns)
	if idle == 0 {
		return false
	}
	probe := idleSocketProbe{socketIdle: socketIdle}
	observe := probe.observe
	discarded := false
	for range idle {
		select {
		case conn := <-p.conns:
			tracked := conn.(*poolConn)
			if !tracked.state.CompareAndSwap(connIdle, connBorrowed) {
				continue
			}
			if probe.reusable(tracked.Conn, observe) {
				p.Put(tracked)
			} else {
				tracked.Close()
				discarded = true
			}
		default:
			return discarded
		}
	}
	return discarded
}

type idleSocketProbe struct {
	socketIdle func(uintptr) bool
	result     bool
}

func (p *idleSocketProbe) observe(fd uintptr) { p.result = p.socketIdle(fd) }

func (p *idleSocketProbe) reusable(conn net.Conn, observe func(uintptr)) bool {
	socket, ok := conn.(syscall.Conn)
	if !ok {
		// Public Pool.Put also accepts opaque net.Conn implementations.
		return true
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return false
	}
	p.result = false
	return raw.Control(observe) == nil && p.result
}
