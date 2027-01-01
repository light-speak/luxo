package rpc

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"testing/iotest"

	"github.com/light-speak/luxo/pkg/lux/api"
)

func TestAppendCallRetainsPrefixAndOwnership(t *testing.T) {
	c := bytesEchoClient(t, true)
	owned, err := c.Call(1, bytesEchoParams(256, 37))
	if err != nil {
		t.Fatal(err)
	}
	ctx, _ := api.WithDebugTrace(t.Context(), "append-trace")
	for _, current := range []context.Context{t.Context(), ctx} {
		for _, size := range []int{0, 128, 4096, 65536} {
			params := bytesEchoParams(size, 42)
			for _, spare := range []int{0, len(params) - 1, len(params)} {
				dst := make([]byte, 3, 3+spare)
				copy(dst, "pre")
				got, err := c.AppendCall(current, dst, "", 1, nil, params, TraceTarget{Operation: "echo"})
				if err != nil || len(got) != 3+len(params) || string(got[:3]) != "pre" || !bytes.Equal(got[3:], params) {
					t.Fatalf("size=%d spare=%d returned %d bytes: %v", size, spare, len(got), err)
				}
				if spare == len(params) && &got[0] != &dst[0] {
					t.Fatal("ignored destination capacity")
				}
				if _, err := c.Call(1, bytesEchoParams(size, 81)); err != nil || !bytes.Equal(got[3:], params) {
					t.Fatalf("response overwritten on reuse: %v", err)
				}
			}
		}
	}
	if !bytes.Equal(owned, bytesEchoParams(256, 37)) {
		t.Fatal("ordinary Call no longer owns its result")
	}
	if got, err := c.AppendCall(t.Context(), nil, "", 1, nil, owned, TraceTarget{}); err != nil || !bytes.Equal(got, owned) {
		t.Fatal("nil destination", err)
	}
}

func TestAppendCallFailurePreservesDestination(t *testing.T) {
	client := bytesEchoClient(t, true)
	ctx, _ := api.WithDebugTrace(t.Context(), "append-error")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	dst := make([]byte, 3, 4096)
	copy(dst, "pre")
	for _, tc := range []struct {
		ctx    context.Context
		id     int
		params []byte
		want   error
	}{
		{t.Context(), 2, nil, ErrContractMismatch},
		{cancelled, 1, nil, context.Canceled},
		{t.Context(), 1, []byte{1, 6, 0}, nil},
		{ctx, 1, []byte{1, 6, 0}, nil},
	} {
		got, err := client.AppendCall(tc.ctx, dst, "", tc.id, nil, tc.params, TraceTarget{})
		if err == nil || tc.want != nil && !errors.Is(err, tc.want) || string(got) != "pre" || &got[0] != &dst[0] {
			t.Fatalf("id=%d returned %x, %v", tc.id, got, err)
		}
	}
}

func TestAppendCallRejectsMalformedReplies(t *testing.T) {
	for _, data := range [][]byte{
		{0, 0, 0, 0},
		{0, 0, 0, 1, 0xff},
		{0, 0, 0, 1, statusError},
		{0, 0, 0, 2, statusOK, 42, 7},
		{0, 0, 0, 2, statusOK},
		{0, 0, 0, 1},
		binary.BigEndian.AppendUint32(nil, maxFrameSize+1),
	} {
		cli := NewClient("unused")
		conn, peer := net.Pipe()
		cli.pool.Put(&prefaceTestConn{Conn: conn, reader: bytes.NewReader(data), writer: io.Discard})
		dst := make([]byte, 1, 10)
		dst[0] = 99
		got, err := cli.AppendCall(t.Context(), dst, "", 1, nil, nil, TraceTarget{})
		if err == nil || len(got) != 1 || got[0] != 99 || cli.pool.open.Load() != 0 {
			t.Fatalf("%x accepted or retained: %x, %v", data, got, err)
		}
		cli.Close()
		peer.Close()
	}
}

func TestAppendResponsePartialRead(t *testing.T) {
	dst := make([]byte, 2, 300)
	copy(dst, "ok")
	for _, payload := range [][]byte{{statusOK}, {statusOK, 42}, append([]byte{statusOK}, bytes.Repeat([]byte{42}, 256)...), {statusError, 99}, {0xff, 0}, nil} {
		var wire bytes.Buffer
		if err := WriteFrame(&wire, payload); err != nil {
			t.Fatal(err)
		}
		for _, split := range []func(io.Reader) io.Reader{iotest.OneByteReader, iotest.DataErrReader, iotest.HalfReader} {
			for cut := 0; cut <= wire.Len(); cut++ {
				data := wire.Bytes()[:cut]
				want, expectedErr := ReadFrame(split(bytes.NewReader(data)), nil)
				conn := &poolConn{Conn: &prefaceTestConn{reader: split(bytes.NewReader(data))}}
				got, appended, err := readClientFrameInto(conn, make([]byte, 20), dst)
				if err != expectedErr || !bytes.Equal(dst, []byte("ok")) {
					t.Fatalf("cut=%d err=%v want=%v dst=%x", cut, err, expectedErr, dst)
				}
				if err != nil && (got != nil || appended) {
					t.Fatal("partial response exposed")
				}
				if len(want) > 0 && want[0] == statusOK {
					if !appended || len(got) < 2 || &got[0] != &dst[0] || !bytes.Equal(got[2:], want[1:]) {
						t.Fatalf("cut=%d body %x want %x", cut, got, want[1:])
					}
				} else if appended || !bytes.Equal(got, want) {
					t.Fatalf("cut=%d frame %x want %x", cut, got, want)
				}
			}
		}
	}
}

func BenchmarkRPCAppendBytesEcho(b *testing.B) {
	for _, size := range []int{128, 4096, 64 << 10} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			cli := bytesEchoClient(b, true)
			params := bytesEchoParams(size, 17)
			dst := make([]byte, 0, len(params))
			ctx := context.Background()
			if out, err := cli.AppendCall(ctx, dst, "", 1, nil, params, TraceTarget{}); err != nil || !bytes.Equal(out, params) {
				b.Fatal("warmup", err)
			}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				out, err := cli.AppendCall(ctx, dst, "", 1, nil, params, TraceTarget{})
				if err != nil || !bytes.Equal(out, params) {
					b.Fatal("echo", err)
				}
			}
		})
	}
}
