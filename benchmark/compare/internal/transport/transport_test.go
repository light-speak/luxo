package transport

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
)

func TestRPCClientInitializationFailure(t *testing.T) {
	want := errors.New("echo schema registration failed")
	client, err := newRPCClient(nil, want)
	if client != nil || !errors.Is(err, want) {
		t.Fatalf("failed driver initialization returned client %v and error %v", client, err)
	}
}

func TestEquivalentRoundTrips(t *testing.T) {
	kinds := []string{"luxo", "luxo-static", "luxo-rpc", "grpc", "rest", "connect", "luxo-h2single", "connect-h2single", "luxo-buffered", "connect-buffered", "luxo-server-buffered", "luxo-client-buffered", "luxo-server-buffered-8k", "luxo-server-buffered-16k", "luxo-sized", "luxo-static-sized-h2single"}
	kinds = append(kinds, "luxo-static-sized-h2single-buffered-8k")
	kinds = append(kinds, "luxo-static-pooled-h2single-buffered-8k")
	kinds = append(kinds, "luxo-h2-prototype")
	if engine, err := newIndependentH2Server(); err == nil {
		_ = engine.Close()
		kinds = append(kinds, "luxo-h2-engine")
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server, err := NewServer(kind)
			if err != nil {
				listener.Close()
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- server.Serve(listener) }()
			t.Cleanup(func() { server.Close(); <-done })
			client, err := NewClient(kind, listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			for _, size := range []int{0, 1, 128, 4096, 65536} {
				input := make([]byte, size)
				for i := range input {
					input[i] = byte(i * 31)
				}
				output, err := client.Call(context.Background(), input)
				if err != nil || !bytes.Equal(input, output) {
					t.Fatalf("size=%d: %v", size, err)
				}
			}
		})
	}
}

func TestStaticRequestMatchesDynamic(t *testing.T) {
	for _, size := range []int{0, 1, 127, 128, 4096, 65536} {
		data := bytes.Repeat([]byte{0x9a}, size)
		old, err := (&Client{kind: "luxo"}).encode(data)
		if err != nil {
			t.Fatal(err)
		}
		got, err := (&Client{kind: "luxo-static"}).encode(data)
		if err != nil || !bytes.Equal(old, got) {
			t.Fatalf("size=%d: unequal wire: %v", size, err)
		}
	}
}

func TestAlignedClientConfiguration(t *testing.T) {
	for _, kind := range []string{"luxo-static-h2single", "luxo-static-sized-h2single"} {
		c, err := NewClient(kind, "127.0.0.1:1")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if c.kind != "luxo-static" || c.sizedResponse != (kind == "luxo-static-sized-h2single") {
			t.Fatal("incorrect aligned client configuration")
		}
	}
}

func TestStaticBufferedConfiguration(t *testing.T) {
	kind := "luxo-static-sized-h2single-buffered-8k"
	base, client, server := readBufferVariant(kind)
	if base != "luxo-static-sized-h2single" || !client || !server {
		t.Fatalf("incorrect variant: %q %v %v", base, client, server)
	}
	c, err := NewClient(kind, "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.kind != "luxo-static" || !c.sizedResponse {
		t.Fatal("lost static encoder or bounded response reader")
	}
	s, err := NewServer(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	buffered, ok := s.(readBufferedServer)
	if !ok || buffered.size != 8<<10 {
		t.Fatal("incorrect server buffer size")
	}
	diagnoseTransportIO(t, kind, 8)
}

var encodedSink []byte

func BenchmarkRequestEncoding(b *testing.B) {
	for _, kind := range []string{"luxo", "luxo-static"} {
		b.Run(kind, func(b *testing.B) {
			c := &Client{kind: kind}
			data := make([]byte, 4096)
			b.ReportAllocs()
			for b.Loop() {
				var err error
				encodedSink, err = c.encode(data)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestInvalidFramework(t *testing.T) {
	if _, err := NewServer("wrong"); err == nil {
		t.Fatal("server accepted")
	}
	if _, err := NewClient("wrong", "127.0.0.1:1"); err == nil {
		t.Fatal("client accepted")
	}
}
