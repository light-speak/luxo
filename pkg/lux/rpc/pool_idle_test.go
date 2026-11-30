package rpc

import (
	"net"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/light-speak/luxo/pkg/lux/rpc/internal/idleprobe"
)

func TestReadinessPruneKeepsOpaqueConnection(t *testing.T) {
	p := boundedTestPool(t)
	if p.pruneIdleSockets(idleprobe.SocketIdle) || len(p.conns) != 1 || p.open.Load() != 1 {
		t.Fatalf("opaque connection changed: idle=%d open=%d", len(p.conns), p.open.Load())
	}
}

func TestReadinessPruneSkipsConnectionAlreadyClosed(t *testing.T) {
	p := boundedTestPool(t)
	conn, err := p.Get()
	if err != nil {
		t.Fatal(err)
	}
	p.Put(conn)
	conn.Close()
	if p.pruneIdleSockets(idleprobe.SocketIdle) || len(p.conns) != 0 || p.open.Load() != 0 {
		t.Fatalf("closed queue entry changed ownership: idle=%d open=%d", len(p.conns), p.open.Load())
	}
}

func TestReadinessPruneDropsSocketWithoutDescriptor(t *testing.T) {
	p := NewPool("unused", 1)
	t.Cleanup(p.Close)
	p.Put(new(net.TCPConn))
	if !p.pruneIdleSockets(idleprobe.SocketIdle) || len(p.conns) != 0 || p.open.Load() != 0 {
		t.Fatalf("invalid socket was retained: idle=%d open=%d", len(p.conns), p.open.Load())
	}
}

func TestReadinessPruneWhileOtherRequestBorrowsIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewPool("unused", 2)
		t.Cleanup(p.Close)
		first := &blockedReadinessProbe{
			Conn:    &poolLifecycleConn{},
			started: make(chan struct{}),
			release: make(chan struct{}),
		}
		second := &poolLifecycleConn{}
		p.Put(first)
		p.Put(second)

		drained := make(chan bool, 1)
		go func() { drained <- p.pruneIdleSockets(idleprobe.SocketIdle) }()
		<-first.started
		borrowed, err := p.Get()
		close(first.release)
		if err != nil {
			t.Fatal(err)
		}
		defer borrowed.Close()
		if borrowed.(*poolConn).Conn != second {
			t.Fatal("ordinary request did not borrow the second socket")
		}
		if discarded := <-drained; !discarded || len(p.conns) != 0 || p.open.Load() != 1 {
			t.Fatalf("prune discarded=%v, idle=%d, open=%d", discarded, len(p.conns), p.open.Load())
		}
	})
}

type blockedReadinessProbe struct {
	net.Conn
	started chan struct{}
	release chan struct{}
}

func (c *blockedReadinessProbe) SyscallConn() (syscall.RawConn, error) {
	return blockedReadinessControl{probe: c}, nil
}

type blockedReadinessControl struct {
	syscall.RawConn
	probe *blockedReadinessProbe
}

func (c blockedReadinessControl) Control(func(uintptr)) error {
	close(c.probe.started)
	<-c.probe.release
	return net.ErrClosed
}
