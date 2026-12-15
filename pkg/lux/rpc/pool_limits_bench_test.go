package rpc

import (
	"net"
	"runtime"
	"testing"
)

func BenchmarkLRPCPoolLimits(b *testing.B) {
	b.Run("serial/before", func(b *testing.B) {
		p := newPoolBeforeLimits("unused", 1)
		p.Put(&poolLifecycleConn{})
		defer p.Close()
		b.ReportAllocs()
		for b.Loop() {
			c, err := p.Get()
			if err != nil {
				b.Fatal(err)
			}
			p.Put(c)
		}
	})
	b.Run("serial/after", benchmarkPoolSerialAfter)
	b.Run("parallel/before", func(b *testing.B) {
		p := newPoolBeforeLimits("unused", runtime.GOMAXPROCS(0))
		for range runtime.GOMAXPROCS(0) {
			p.Put(&poolLifecycleConn{})
		}
		defer p.Close()
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				c, err := p.Get()
				if err != nil {
					b.Error(err)
					return
				}
				p.Put(c)
			}
		})
	})
	b.Run("parallel/after", benchmarkPoolParallelAfter)
}

func BenchmarkBorrowIdleTCP(b *testing.B) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()
	peer, err := listener.Accept()
	if err != nil {
		b.Fatal(err)
	}
	defer peer.Close()
	p := NewPool("unused", 1)
	defer p.Close()
	p.Put(conn)
	b.ReportAllocs()
	for b.Loop() {
		borrowed, err := p.Get()
		if err != nil {
			b.Fatal(err)
		}
		p.Put(borrowed)
	}
}
