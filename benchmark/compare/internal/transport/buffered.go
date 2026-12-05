package transport

import (
	"bufio"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
)

func readBufferVariant(kind string) (base string, client, server bool) {
	switch kind {
	case "luxo-static-sized-h2single-buffered-8k":
		return "luxo-static-sized-h2single", true, true
	case "luxo-buffered":
		return "luxo", true, true
	case "connect-buffered":
		return "connect", true, true
	case "luxo-server-buffered":
		return "luxo", false, true
	case "luxo-server-buffered-8k", "luxo-server-buffered-16k":
		return "luxo", false, true
	case "luxo-client-buffered":
		return "luxo", true, false
	default:
		return kind, false, false
	}
}

// Diagnostic only: one bounded read buffer per connection, no delayed writes.
// Deadlines and Close still go to the original connection. No wire changes.
type readBufferedConn struct {
	net.Conn
	reader *bufio.Reader
	mu     sync.Mutex
	closed atomic.Bool
}

func bufferReads(c net.Conn) net.Conn {
	return bufferReadsSize(c, 32<<10)
}

func bufferReadsSize(c net.Conn, size int) net.Conn {
	b := &readBufferedConn{Conn: c, reader: bufio.NewReaderSize(c, size)}
	if tc, ok := c.(*tls.Conn); ok {
		return &readBufferedTLSConn{Conn: tc, buffered: b}
	}
	return b
}

func (c *readBufferedConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	return c.reader.Read(p)
}

func (c *readBufferedConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

// Preserve TLS handshake and state interfaces used by Go's HTTP server.
type readBufferedTLSConn struct {
	*tls.Conn
	buffered *readBufferedConn
}

func (c *readBufferedTLSConn) Read(p []byte) (int, error) { return c.buffered.Read(p) }
func (c *readBufferedTLSConn) Close() error               { return c.buffered.Close() }

type readBufferedListener struct {
	net.Listener
	size int
}

func (l readBufferedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return bufferReadsSize(c, l.size), nil
}

type readBufferedServer struct {
	Server
	size int
}

func (s readBufferedServer) Serve(l net.Listener) error {
	return s.Server.Serve(readBufferedListener{l, s.size})
}
