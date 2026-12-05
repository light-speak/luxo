package transport

import (
	"bytes"
	"context"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

type frameTotals struct{ data, emptyData, endData, writes atomic.Int64 }
type frameCounter struct {
	header          [9]byte
	used, remaining int
	totals          *frameTotals
}

// Inspect server HTTP/2 frame boundaries without retaining response bodies.
func (p *frameCounter) feed(data []byte) {
	for len(data) > 0 {
		if p.remaining > 0 {
			n := min(p.remaining, len(data))
			p.remaining -= n
			data = data[n:]
			continue
		}
		n := copy(p.header[p.used:], data)
		p.used += n
		data = data[n:]
		if p.used < 9 {
			continue
		}
		p.remaining = int(p.header[0])<<16 | int(p.header[1])<<8 | int(p.header[2])
		if p.header[3] == 0 {
			p.totals.data.Add(1)
			if p.remaining == 0 {
				p.totals.emptyData.Add(1)
			}
			if p.header[4]&1 != 0 {
				p.totals.endData.Add(1)
			}
		}
		p.used = 0
	}
}

type frameConn struct {
	net.Conn
	mu      sync.Mutex
	counter frameCounter
}

func (c *frameConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, err := c.Conn.Write(p)
	c.counter.totals.writes.Add(1)
	c.counter.feed(p[:n])
	return n, err
}

type frameListener struct {
	net.Listener
	totals *frameTotals
}

func (l frameListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &frameConn{Conn: c, counter: frameCounter{totals: l.totals}}, nil
}

func TestFrameCounterFragments(t *testing.T) {
	var buf bytes.Buffer
	f := http2.NewFramer(&buf, nil)
	if err := f.WriteData(1, false, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := f.WriteData(1, true, nil); err != nil {
		t.Fatal(err)
	}
	for _, step := range []int{1, 5, 64} {
		totals := new(frameTotals)
		p := frameCounter{totals: totals}
		raw := buf.Bytes()
		for len(raw) > 0 {
			n := min(step, len(raw))
			p.feed(raw[:n])
			raw = raw[n:]
		}
		if totals.data.Load() != 2 || totals.emptyData.Load() != 1 || totals.endData.Load() != 1 || p.used != 0 || p.remaining != 0 {
			t.Fatal("incorrect fragmented frame count")
		}
	}
}

func TestHTTP2WriteBoundaryDiagnostic(t *testing.T) {
	if os.Getenv("LUXO_IO_DIAGNOSTIC") != "1" {
		t.Skip("explicit frame diagnostic, not throughput")
	}
	for _, kind := range []string{"luxo", "grpc", "luxo-h2-prototype"} {
		for _, size := range []int{128, 4080, 4094, 4095, 4096, 8192} {
			diagnoseFrames(t, kind, size)
		}
	}
}

func diagnoseFrames(t *testing.T, kind string, size int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(kind)
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	totals := new(frameTotals)
	done := make(chan error, 1)
	go func() { done <- s.Serve(frameListener{ln, totals}) }()
	defer func() { _ = s.Close(); <-done }()
	c, err := NewClient(kind, ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	payload := bytes.Repeat([]byte("x"), size)
	for i := range 272 {
		if i == 16 {
			totals.data.Store(0)
			totals.emptyData.Store(0)
			totals.endData.Store(0)
			totals.writes.Store(0)
		}
		got, err := c.Call(ctx, payload)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("%s size %d: %v", kind, size, err)
		}
	}
	t.Logf("%s payload=%d DATA/call=%.3f empty-DATA/call=%.3f END-DATA/call=%.3f net.Write/call=%.3f", kind, size, float64(totals.data.Load())/256, float64(totals.emptyData.Load())/256, float64(totals.endData.Load())/256, float64(totals.writes.Load())/256)
}
