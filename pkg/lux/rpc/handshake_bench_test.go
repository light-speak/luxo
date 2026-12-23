package rpc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

// This measures one new TCP connection through the first application byte, not
// pool hits. The raw control has no preface; both peers otherwise do equal I/O.
func BenchmarkRPCColdConnection(b *testing.B) {
	for _, sample := range []struct {
		name    string
		methods int
	}{{"raw", -1}, {"verified", 0}, {"one-method", 1}, {"128-methods", 128}} {
		b.Run(sample.name, func(b *testing.B) { benchmarkColdConnection(b, sample.methods) })
	}
}

func benchmarkColdConnection(b *testing.B, count int) {
	var expected *requestContract
	var offered serviceMethods
	if count > 0 {
		methods, service := fixtureMethods(count)
		expected, offered = buildContract(methods), service
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if count >= 0 {
				if err := offered.handshake(conn); err != nil {
					conn.Close()
					continue
				}
			}
			_, _ = conn.Write([]byte{1})
			conn.Close()
		}
	}()
	defer func() { listener.Close(); <-done }()
	addr := listener.Addr().String()
	dialer := net.Dialer{Timeout: time.Second}
	var payload [1]byte
	b.ReportAllocs()
	for b.Loop() {
		conn, err := dialer.DialContext(context.Background(), "tcp", addr)
		if err != nil {
			b.Fatal(err)
		}
		if count >= 0 {
			if err := expected.handshake(context.Background(), conn, time.Second); err != nil {
				conn.Close()
				b.Fatal(err)
			}
		}
		_, err = io.ReadFull(conn, payload[:])
		conn.Close()
		if err != nil {
			b.Fatal(err)
		}
	}
}

// This runs once per gateway startup. No connection is opened during binding.
func BenchmarkGatewayBinding(b *testing.B) {
	for _, sample := range []struct {
		name                 string
		services, per, calls int
	}{
		{"one", 1, 1, 1},
		{"few", 4, 1, 1},
		{"empty", 4, 0, 0},
		{"public", 1, 128, 128},
		{"mixed", 1, 128, 1},
		{"private", 1, 128, 0},
		{"modules", 16, 8, 0},
		{"distributed", 16, 8, 8},
	} {
		b.Run(sample.name, func(b *testing.B) {
			local := schema.New()
			clients := make(map[string]*Client, sample.services)
			methods, _ := fixtureMethods(sample.per * sample.services)
			for i := range sample.services {
				service := fmt.Sprintf("module%d", i)
				clients[service] = NewNamedClient(service, "unused")
				defer clients[service].Close()
				for j := range sample.per {
					m := methods[i*sample.per+j]
					local.APIs[m.Name] = &schema.API{
						ID: m.ID, Name: m.Name, Module: service,
						RPCSignature: m.Signature, Internal: j >= sample.calls,
					}
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := BindGatewayClients(clients, local); err != nil {
					b.Fatal(err)
				}
				for _, client := range clients {
					client.pool.contract = nil
				}
			}
		})
	}
}

func BenchmarkRPCContract(b *testing.B) {
	for _, count := range []int{1, 128} {
		methods, service := fixtureMethods(count)
		b.Run(fmt.Sprintf("Prepare/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if c := buildContract(methods); c.err != nil {
					b.Fatal(c.err)
				}
			}
		})
		b.Run(fmt.Sprintf("Compare/%d", count), func(b *testing.B) {
			payload := buildContract(methods).hello[len(protocolPreface()):]
			r := bytes.NewReader(payload)
			b.ReportAllocs()
			for b.Loop() {
				r.Reset(payload)
				if id, err := service.compare(r, uint32(count)); err != nil || id != 0 {
					b.Fatalf("mismatch %d: %v", id, err)
				}
			}
		})
	}
}

// Historical envelope-only control. Production directly composes the complete
// request; BenchmarkLRPCDirectRequest measures that path against its predecessor.
func BenchmarkRPCRequestEnvelope(b *testing.B) {
	body := encodeCallRequest(1, nil, nil)
	for _, traced := range []bool{false, true} {
		name := "plain"
		payload := encodeRequestEnvelope(requestKindCall, "token", body)
		if traced {
			name = "traced"
			payload = encodeTracedRequestEnvelope(requestKindCall, "token", "trace", "a.b", true, body)
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := decodeRequestEnvelope(payload); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
