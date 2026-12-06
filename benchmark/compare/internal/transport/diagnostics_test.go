package transport

import (
	"bytes"
	"context"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type wireCounts struct{ writes, written, reads, read, connections, readDeadlines atomic.Int64 }
type countedListener struct {
	net.Listener
	counts *wireCounts
}
type countedConn struct {
	net.Conn
	counts *wireCounts
}

func (l countedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.counts.connections.Add(1)
	return countedConn{c, l.counts}, nil
}
func (c countedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.counts.writes.Add(1)
	c.counts.written.Add(int64(n))
	return n, err
}
func (c countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.counts.reads.Add(1)
	c.counts.read.Add(int64(n))
	return n, err
}

func (c countedConn) SetReadDeadline(deadline time.Time) error {
	c.counts.readDeadlines.Add(1)
	return c.Conn.SetReadDeadline(deadline)
}

// Counts net.Conn calls, not kernel syscalls. Never use instrumented timings
// as a throughput result. The wrapper can alter optional connection interfaces.
func TestTransportIODiagnostic(t *testing.T) {
	if os.Getenv("LUXO_IO_DIAGNOSTIC") != "1" {
		t.Skip("explicit diagnostic only")
	}
	for _, kind := range []string{"luxo", "luxo-static", "luxo-rpc", "grpc", "connect", "luxo-h2single", "connect-h2single", "luxo-buffered", "connect-buffered", "luxo-static-h2single", "luxo-static-sized-h2single"} {
		t.Run(kind, func(t *testing.T) { diagnoseTransportIO(t, kind, 8) })
	}
}

func TestSerialTransportConnections(t *testing.T) {
	for _, kind := range []string{"grpc", "luxo-rpc", "luxo-static-sized-h2single", "luxo-h2-prototype"} {
		t.Run(kind, func(t *testing.T) { diagnoseTransportIO(t, kind, 1) })
	}
}

func TestTransportConcurrencyConnections(t *testing.T) {
	if os.Getenv("LUXO_IO_DIAGNOSTIC") != "1" {
		t.Skip("explicit connection-count diagnostic, not throughput")
	}
	for _, kind := range []string{"grpc", "luxo-rpc", "luxo-static-sized-h2single", "luxo-h2-prototype"} {
		for _, workers := range []int{1, 8, 32} {
			t.Run(kind+"/"+strconv.Itoa(workers), func(t *testing.T) {
				diagnoseTransportIO(t, kind, workers)
			})
		}
	}
}

func TestTLSMultiplexedTransportConnections(t *testing.T) {
	if os.Getenv("LUXO_IO_DIAGNOSTIC") != "1" {
		t.Skip("explicit connection-count diagnostic")
	}
	cert, key := benchmarkTLSCertificate(t)
	for _, kind := range []string{"grpc", "luxo-h2-prototype"} {
		for _, workers := range []int{1, 8, 32} {
			t.Run(kind+"/"+strconv.Itoa(workers), func(t *testing.T) {
				diagnoseTransportIOWithTLS(t, kind, workers, cert, key)
			})
		}
	}
}

func diagnoseTransportIO(t *testing.T, kind string, workers int) {
	t.Helper()
	diagnoseTransportIOWithTLS(t, kind, workers, nil, nil)
}

func diagnoseTransportIOWithTLS(t *testing.T, kind string, workers int, cert, key []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var s Server
	if cert == nil {
		s, err = NewServer(kind)
	} else {
		s, err = NewTLSServer(kind, cert, key)
	}
	if err != nil {
		t.Fatal(err)
	}
	counts := &wireCounts{}
	done := make(chan error, 1)
	go func() { done <- s.Serve(countedListener{ln, counts}) }()
	defer func() { _ = s.Close(); <-done }()
	var c *Client
	if cert == nil {
		c, err = NewClient(kind, ln.Addr().String())
	} else {
		c, err = NewTLSClient(kind, ln.Addr().String(), cert)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	diagnosticCalls(t, c, 128, workers)
	w, n, r, connects := counts.writes.Load(), counts.written.Load(), counts.reads.Load(), counts.connections.Load()
	diagnosticCalls(t, c, 1024, workers)
	if (workers == 1 || kind == "luxo-h2single" || kind == "connect-h2single" || kind == "luxo-static-h2single" || kind == "luxo-static-sized-h2single" || kind == "luxo-static-sized-h2single-buffered-8k" || kind == "luxo-h2-prototype" || kind == "grpc") && counts.connections.Load() != 1 {
		t.Fatalf("single HTTP/2 transport opened %d connections", counts.connections.Load())
	}
	t.Logf("writes/call=%.3f read-calls/call=%.3f written-bytes/call=%.1f connections=%d added=%d", float64(counts.writes.Load()-w)/1024, float64(counts.reads.Load()-r)/1024, float64(counts.written.Load()-n)/1024, connects, counts.connections.Load()-connects)
}

func diagnosticCalls(t *testing.T, c *Client, count, workers int) {
	t.Helper()
	data := bytes.Repeat([]byte{0x5a}, 4096)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range count / workers {
				out, err := c.Call(ctx, data)
				if err != nil || !bytes.Equal(out, data) {
					t.Errorf("roundtrip: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}
