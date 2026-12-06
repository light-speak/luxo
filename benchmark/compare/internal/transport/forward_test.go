package transport

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestForwardedEchoReachesDownstream(t *testing.T) {
	for _, kind := range []string{"luxo-rpc", "grpc"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			downstream := startForwardTestServer(t, kind, func(_ context.Context, payload []byte) ([]byte, error) {
				calls.Add(1)
				return bytes.ToUpper(payload), nil
			})
			forward, err := NewClient(kind, downstream)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(forward.Close)
			upstream := startForwardTestServer(t, kind, forward.Call)
			client, err := NewClient(kind, upstream)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			got, err := client.Call(ctx, []byte("downstream received this"))
			if err != nil || string(got) != "DOWNSTREAM RECEIVED THIS" || calls.Load() != 1 {
				t.Fatalf("got %q, %v, %d downstream calls", got, err, calls.Load())
			}
		})
	}
}

func startForwardTestServer(t *testing.T, kind string, call func(context.Context, []byte) ([]byte, error)) string {
	t.Helper()
	server, err := NewEchoServer(kind, call)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("benchmark server did not stop")
		}
	})
	return listener.Addr().String()
}
