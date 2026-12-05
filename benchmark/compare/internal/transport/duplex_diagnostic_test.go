package transport

import (
	"context"
	"net"
	"net/http"
	"os"
	"strconv"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Instrument the socket below read buffering, not the protocol's small reads.
// This diagnostic changes scheduling and is not a latency/throughput benchmark.
func diagnosticClient(t *testing.T, kind, address string, counts *wireCounts) *Client {
	t.Helper()
	c, err := NewClient(kind, address)
	if err != nil {
		t.Fatal(err)
	}
	dial := func(ctx context.Context, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		counts.connections.Add(1)
		return countedConn{conn, counts}, nil
	}
	if kind == "grpc" {
		_ = c.rpc.Close()
		c.rpc, err = grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(dial), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(maxMessage)))
		if err != nil {
			t.Fatal(err)
		}
	} else {
		c.http.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, address string) (net.Conn, error) {
			conn, err := dial(ctx, address)
			if err != nil {
				return nil, err
			}
			return bufferReadsSize(conn, 8<<10), nil
		}
	}
	return c
}

func TestDuplexIODiagnostic(t *testing.T) {
	if os.Getenv("LUXO_IO_DIAGNOSTIC") != "1" {
		t.Skip("explicit socket diagnostic only")
	}
	for _, kind := range []string{"grpc", "luxo-h2-prototype"} {
		for _, workers := range []int{1, 8, 32} {
			t.Run(kind+"/"+strconv.Itoa(workers), func(t *testing.T) { diagnoseDuplex(t, kind, workers) })
		}
	}
}

func diagnoseDuplex(t *testing.T, kind string, workers int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, err := NewServer(kind)
	if err != nil {
		t.Fatal(err)
	}
	server, client := new(wireCounts), new(wireCounts)
	done := make(chan error, 1)
	go func() { done <- s.Serve(countedListener{ln, server}) }()
	defer func() { _ = s.Close(); <-done }()
	c := diagnosticClient(t, kind, ln.Addr().String(), client)
	defer c.Close()
	diagnosticCalls(t, c, 128, workers)
	sr, sw, cr, cw := server.reads.Load(), server.writes.Load(), client.reads.Load(), client.writes.Load()
	sd := server.readDeadlines.Load()
	diagnosticCalls(t, c, 4096, workers)
	if server.connections.Load() != 1 || client.connections.Load() != 1 {
		t.Fatal("connection not reused")
	}
	t.Logf("server Read/Write=%.3f/%.3f client Read/Write=%.3f/%.3f per call", float64(server.reads.Load()-sr)/4096, float64(server.writes.Load()-sw)/4096, float64(client.reads.Load()-cr)/4096, float64(client.writes.Load()-cw)/4096)
	t.Logf("server SetReadDeadline/call=%.3f", float64(server.readDeadlines.Load()-sd)/4096)
}
