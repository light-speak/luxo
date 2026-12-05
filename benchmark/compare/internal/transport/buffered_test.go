package transport

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

var bufferedCreationSink net.Conn

// Allocation-only evidence: excludes sockets, TLS state and server startup.
func BenchmarkBufferedConnCreation(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{{"8KiB", 8 << 10}, {"16KiB", 16 << 10}, {"32KiB", 32 << 10}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				bufferedCreationSink = bufferReadsSize(nil, tc.size)
			}
		})
	}
	bufferedCreationSink = nil
}

func TestBufferedConcurrentReaders(t *testing.T) {
	local, remote := net.Pipe()
	c := bufferReads(local)
	defer c.Close()
	defer remote.Close()
	go func() { _, _ = remote.Write(bytes.Repeat([]byte("a"), 4096)); _ = remote.Close() }()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			buf := make([]byte, 512)
			if _, err := io.ReadFull(c, buf); err != nil || !bytes.Equal(buf, bytes.Repeat([]byte("a"), 512)) {
				t.Errorf("concurrent read: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestBufferedCloseRejectsUnreadTail(t *testing.T) {
	local, remote := net.Pipe()
	c := bufferReads(local)
	defer remote.Close()
	go func() { _, _ = remote.Write([]byte("tail")) }()
	if _, err := c.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("closed buffered read: %v", err)
	}
}

func TestBufferedReadPreservesTailAndEOF(t *testing.T) {
	local, remote := net.Pipe()
	c := bufferReads(local)
	t.Cleanup(func() { _ = c.Close() })
	written := make(chan error, 1)
	go func() {
		_, err := remote.Write([]byte("header-body"))
		_ = remote.Close()
		written <- err
	}()
	header := make([]byte, 6)
	if _, err := io.ReadFull(c, header); err != nil || string(header) != "header" {
		t.Fatalf("header: %q, %v", header, err)
	}
	tail, err := io.ReadAll(c)
	if err != nil || string(tail) != "-body" {
		t.Fatalf("tail: %q, %v", tail, err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

func TestBufferedReadDeadlineAndClose(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	c := bufferReads(local)
	defer c.Close()
	if err := c.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); done <- err }()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("closed empty connection returned no error")
		}
	case <-time.After(time.Second):
		t.Fatal("close failed to release read")
	}
}

func TestBufferedWriteIsNotDelayed(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	c := bufferReads(local)
	defer c.Close()
	if err := remote.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Write([]byte("reply")); done <- err }()
	got := make([]byte, 5)
	if _, err := io.ReadFull(remote, got); err != nil || !bytes.Equal(got, []byte("reply")) {
		t.Fatalf("unflushed write: %q, %v", got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
