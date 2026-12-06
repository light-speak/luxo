package main

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"luxo-benchmark/microservices/benchdriver"
)

func TestGeneratedKitexRoundTrip(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := newEchoServer(listener, benchdriver.Echo)
	done := make(chan error, 1)
	go func() { done <- server.Run() }()
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("Kitex server did not exit")
		}
	})
	client, err := dialEcho(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.close() })
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for _, size := range []int{128, 4096, 65536} {
		input := bytes.Repeat([]byte{0x42, 0x13, 0x4e, 0xfe}, size/4)
		output, err := client.call(ctx, input)
		if err != nil || !bytes.Equal(input, output) {
			t.Fatalf("%d-byte echo returned %d bytes, error %v", size, len(output), err)
		}
	}
}
