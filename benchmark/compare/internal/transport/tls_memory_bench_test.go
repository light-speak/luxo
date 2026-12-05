package transport

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"testing"
)

// Counts allocations from both endpoints in one process, not client RSS.
// Use a fixed b.N and -cpu=4: parallelism=2 gives eight closed-loop workers.
func BenchmarkTLSRequestMemory(b *testing.B) {
	cert, key := benchmarkTLSCertificate(b)
	for _, size := range []int{128, 4096, 65536} {
		for _, parallel := range []bool{false, true} {
			b.Run(strconv.Itoa(size)+"/parallel="+strconv.FormatBool(parallel), func(b *testing.B) {
				benchmarkTLSRequests(b, cert, key, size, parallel)
			})
		}
	}
}

func benchmarkTLSRequests(b *testing.B, cert, key []byte, size int, parallel bool) {
	b.Helper()
	server, err := NewTLSServer("luxo-h2-prototype", cert, key)
	if err != nil {
		b.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	b.Cleanup(func() { _ = server.Close(); <-done })
	client, err := NewTLSClient("luxo-h2-prototype", listener.Addr().String(), cert)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(client.Close)
	payload := bytes.Repeat([]byte{73}, size)
	call := func() {
		out, err := client.Call(context.Background(), payload)
		if err != nil || !bytes.Equal(out, payload) {
			b.Errorf("roundtrip: %v", err)
		}
	}
	for range 32 {
		call()
	}
	b.ReportAllocs()
	b.SetParallelism(2)
	b.ResetTimer()
	if parallel {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				call()
			}
		})
	} else {
		for range b.N {
			call()
		}
	}
}
