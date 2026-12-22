package rpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestMalformedRequestsDoNotDispatchOrPoisonConnection(t *testing.T) {
	router := api.NewRouter()
	if err := router.Registry.Register("echo", 1); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterParams("echo", []api.ParamMeta{{Name: "id", FieldID: 1, Type: "Int"}}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	router.Handle("echo", func(_ context.Context, req *api.Request) error {
		calls.Add(1)
		req.Buf.B = append(req.Buf.B, req.BinaryParams()...)
		return nil
	})
	server := NewServer(router)
	conn, err := net.DialTimeout("tcp", startTestRPCServer(t, server), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := initiateHandshake(t.Context(), conn, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for i, body := range [][]byte{
		{0, 0, 0}, {0x80}, {1, 0x80}, {1, 4, 1}, {1, 0},
		{1, 0, 1, 0x80}, {1, 0, 1, 2, 1, 4, 0}, {1, 0, 0, 1},
		append(codec.AppendVarint(nil, uint64(codec.MaxAPIID)+1), 0, 0),
	} {
		response := exchangeAuditFrame(t, conn, body)
		_, err := decodeCallResponse(response, nil)
		appErr, ok := errors.AsType[*luxerrors.AppError](err)
		if !ok || appErr.Code != 400 || calls.Load() != int32(i) {
			t.Fatalf("malformed body %x dispatched or lacked 400: %v; calls=%d", body, err, calls.Load())
		}
		response = exchangeAuditFrame(t, conn, []byte{1, 0, 1, 84, 0})
		if !bytes.Equal(response, []byte{statusOK, 1, 84, 0}) || calls.Load() != int32(i+1) {
			t.Fatalf("valid request after %x changed: %x; calls=%d", body, response, calls.Load())
		}
	}
}

func exchangeAuditFrame(t *testing.T, conn net.Conn, body []byte) []byte {
	t.Helper()
	if err := WriteFrame(conn, encodeRequestEnvelope(requestKindCall, "", body)); err != nil {
		t.Fatal(err)
	}
	response, err := ReadFrame(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func TestStreamAndTraceRejectOversizeBeforeBorrow(t *testing.T) {
	c := NewClient("127.0.0.1:1")
	c.Close()
	params := make([]byte, maxFrameSize)
	if sub, err := c.SubscribeContext(t.Context(), "", 1, nil, params); sub != nil || !errors.Is(err, errRequestFrameTooLarge) {
		t.Errorf("oversized stream reached pool: subscription=%v err=%v", sub, err)
	}
	ctx, _ := api.WithDebugTrace(t.Context(), "size-boundary")
	if body, err := c.CallWithMaskContext(ctx, "", 1, nil, params); body != nil || !errors.Is(err, errRequestFrameTooLarge) {
		t.Errorf("oversized traced call reached pool: body=%v err=%v", body, err)
	}
}

func TestCallFrameConnectionReuse(t *testing.T) {
	c := &poolConn{}
	for _, size := range []int{1, 4096, 128, 65536, 0} {
		params := bytes.Repeat([]byte{17}, size)
		r := callRequest{apiID: 42, token: "token", mask: []byte{1}, params: params}
		frame, _, err := r.prepare(c)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(frame, prepareCallFrame(requestKindCall, r.token, r.apiID, r.mask, params)) {
			t.Fatal("wire changed")
		}
		if cap(c.requestBuf) > 64<<10 {
			t.Fatal("oversized buffer retained")
		}
		if size == 128 && cap(c.requestBuf) < 4096 {
			t.Fatal("buffer was not reused")
		}
	}
}

func TestReusedRequestsKeepResponsesOwned(t *testing.T) {
	router := api.NewRouter()
	router.Registry.Register("echo", 1)
	router.Registry.RegisterParams("echo", []api.ParamMeta{{Name: "id", FieldID: 1, Type: "Int"}})
	router.Handle("echo", func(ctx context.Context, req *api.Request) error {
		req.Buf.B = append(req.Buf.B, req.BinaryParams()...)
		return nil
	})
	server := NewServer(router)
	client := NewClient(startTestRPCServer(t, server))
	defer server.Close()
	defer client.Close()
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			var held []byte
			var first []byte
			for i := range 32 {
				var enc codec.Encoder
				enc.WriteFieldInt(1, int64(worker*32+i))
				enc.WriteEnd()
				body, err := client.CallWithMaskContext(t.Context(), "", 1, nil, enc.Bytes())
				if err != nil || !bytes.Equal(body, enc.Bytes()) {
					t.Errorf("echo changed: %x %v", body, err)
					return
				}
				if i == 0 {
					held, first = body, bytes.Clone(body)
				}
			}
			if !bytes.Equal(held, first) {
				t.Error("later calls overwrote response")
			}
		})
	}
	wg.Wait()
}

func TestReusedRequestCancellationClosesBorrowedConnection(t *testing.T) {
	for _, reading := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			conn, peer := net.Pipe()
			defer peer.Close()
			client := NewClient("unused")
			defer client.Close()
			client.pool.Put(conn)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := client.CallWithMaskContext(ctx, "", 1, nil, nil); done <- err }()
			if reading {
				if _, err := ReadFrame(peer, nil); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Wait()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			synctest.Wait()
			if client.pool.open.Load() != 0 {
				t.Fatal("cancelled connection retained")
			}
		})
	}
}

func TestScatterCallCancellationDropsTCP(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := conn.SetWriteBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := peer.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	client := NewClient("unused")
	defer client.Close()
	client.pool.Put(conn)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.CallWithMaskContext(ctx, "", 1, nil, make([]byte, 1<<20))
		result <- err
	}()
	var prefix [4]byte
	if _, err := io.ReadFull(peer, prefix[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || client.pool.open.Load() != 0 {
			t.Fatalf("cancelled write leaked connection or changed error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled scatter write did not unblock")
	}
}

func TestCallFrameReuseRejectsOversizeBeforeAllocation(t *testing.T) {
	c := &poolConn{requestBuf: make([]byte, 0, 128)}
	r := callRequest{apiID: 1, params: make([]byte, maxFrameSize)}
	if _, _, err := r.prepare(c); err == nil {
		t.Fatal("oversize accepted")
	}
	if cap(c.requestBuf) != 128 {
		t.Fatal("oversize allocated retained buffer")
	}
}

func TestUntrackedRequestPreparation(t *testing.T) {
	r := callRequest{apiID: 1}
	frame, _, err := r.prepare(nil)
	if err != nil || !bytes.Equal(frame, prepareCallFrame(requestKindCall, "", 1, nil, nil)) {
		t.Fatalf("frame %x: %v", frame, err)
	}
}

func TestOversizedRequestReturnsConnection(t *testing.T) {
	client := NewClient("unused")
	defer client.Close()
	conn, peer := net.Pipe()
	defer peer.Close()
	client.pool.Put(conn)
	if _, err := client.Call(1, make([]byte, maxFrameSize)); err == nil {
		t.Fatal("oversize accepted")
	}
	if len(client.pool.conns) != 1 || client.pool.open.Load() != 1 {
		t.Fatal("preflight error leaked connection")
	}
}

func newBytesEchoTestClient(t testing.TB) *Client {
	return bytesEchoClient(t, false)
}

func bytesEchoClient(t testing.TB, checked bool) *Client {
	t.Helper()
	router := api.NewRouter()
	var expected []*schema.Schema
	if checked {
		methods, _ := fixtureMethods(1)
		if err := router.Schema.RegisterAPI(&schema.API{ID: 1, Name: "echo", Module: "bench", RPCSignature: methods[0].Signature}); err != nil {
			t.Fatal(err)
		}
		expected = []*schema.Schema{router.Schema}
	}
	if err := router.Registry.Register("echo", 1); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterParams("echo", []api.ParamMeta{{Name: "data", Type: "Bytes", FieldID: 1}}); err != nil {
		t.Fatal(err)
	}
	router.Handle("echo", func(_ context.Context, req *api.Request) error {
		req.Buf.B = append(req.Buf.B, req.BinaryParams()...)
		return nil
	})
	server := NewServer(router)
	t.Cleanup(server.Close)
	client := NewClient(startTestRPCServer(t, server), expected...)
	t.Cleanup(client.Close)
	return client
}

func bytesEchoParams(size int, fill byte) []byte {
	var params codec.Encoder
	params.WriteFieldBytes(1, bytes.Repeat([]byte{fill}, size))
	params.WriteEnd()
	return params.Bytes()
}

func TestScatterBoundariesOverTCP(t *testing.T) {
	client := newBytesEchoTestClient(t)
	for _, frameSize := range []int{maxRetainedFrameSize, maxRetainedFrameSize + 1, maxScatterFrameSize, maxScatterFrameSize + 1} {
		const echoFrameOverhead = 14
		params := bytesEchoParams(frameSize-echoFrameOverhead, 7)
		if size := callFrameSize("", 1, nil, params) + 4; size != frameSize {
			t.Fatalf("frame fixture has %d bytes, want %d", size, frameSize)
		}
		if response, err := client.Call(1, params); err != nil || !bytes.Equal(response, params) {
			t.Fatalf("echo changed at %d frame bytes: %v", frameSize, err)
		}
	}
}

func TestOversizedScatterRequestReturnsConnection(t *testing.T) {
	client := newBytesEchoTestClient(t)
	params := bytesEchoParams(64<<10, 17)
	if _, err := client.Call(1, params); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CallWithMask(1, make([]byte, maxFrameSize), params); !errors.Is(err, errRequestFrameTooLarge) {
		t.Fatalf("oversized scatter call: %v", err)
	}
	if len(client.pool.conns) != 1 || client.pool.open.Load() != 1 {
		t.Fatal("oversized scatter call lost its connection")
	}
	if response, err := client.Call(1, params); err != nil || !bytes.Equal(response, params) {
		t.Fatalf("connection reuse after oversized request: %v", err)
	}
}

func TestLargeRPCResponseOwnsReturnedBytes(t *testing.T) {
	client := newBytesEchoTestClient(t)
	first := bytesEchoParams(64<<10, 1)
	second := bytesEchoParams(64<<10, 2)
	held, err := client.Call(1, first)
	if err != nil || !bytes.Equal(held, first) {
		t.Fatalf("first large echo changed: %v", err)
	}
	next, err := client.Call(1, second)
	if err != nil || !bytes.Equal(next, second) || !bytes.Equal(held, first) {
		t.Fatalf("second large echo changed an owned response: %v", err)
	}
}

func BenchmarkRPCBytesEcho(b *testing.B) {
	for _, size := range []int{128, 4096, 63 << 10, 64 << 10, 256 << 10} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			benchmarkBytesEcho(b, size, false)
		})
	}
}

func BenchmarkRPCBoundBytesEcho(b *testing.B) {
	for _, size := range []int{128, 4096, 64 << 10} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			benchmarkBytesEcho(b, size, true)
		})
	}
}

func benchmarkBytesEcho(b *testing.B, size int, checked bool) {
	client := bytesEchoClient(b, checked)
	params := bytesEchoParams(size, 17)
	if body, err := client.Call(1, params); err != nil || !bytes.Equal(body, params) {
		b.Fatalf("warmup echo changed: %v", err)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		body, err := client.Call(1, params)
		if err != nil || !bytes.Equal(body, params) {
			b.Fatalf("echo changed: %v", err)
		}
	}
}

func BenchmarkLRPCOwnedRequest(b *testing.B) {
	for _, size := range []int{0, 128, 4096, 65536} {
		params := make([]byte, size)
		b.Run(fmt.Sprintf("%d/before", size), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := writePreparedFrame(io.Discard, prepareCallFrame(requestKindCall, "", 1, nil, params)); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("%d/owned", size), func(b *testing.B) {
			conn := &poolConn{}
			request := callRequest{apiID: 1, params: params}
			b.ReportAllocs()
			for b.Loop() {
				frame, _, err := request.prepare(conn)
				if err != nil {
					b.Fatal(err)
				}
				if err := writePreparedFrame(io.Discard, frame); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
