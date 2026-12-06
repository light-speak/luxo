package main

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"luxo-benchmark/microservices/benchdriver"
)

func TestGeneratedKratosRoundTrip(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := newEchoServer(listener, benchdriver.Echo)
	done := make(chan error, 1)
	go func() { done <- server.Start(t.Context()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := server.Stop(ctx); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("Kratos server did not exit")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	client, err := dialEcho(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.close() })
	for _, size := range []int{128, 4096, 65536} {
		input := bytes.Repeat([]byte{0x42, 0x13, 0x4e, 0xfe}, size/4)
		output, err := client.call(ctx, input)
		if err != nil || !bytes.Equal(input, output) {
			t.Fatalf("%d-byte echo returned %d bytes, error %v", size, len(output), err)
		}
	}
}
