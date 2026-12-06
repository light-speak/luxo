package rpc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func TestDirectCallEnvelopeMatchesExistingWire(t *testing.T) {
	for _, id := range []int{1, 127, 128, 1 << 21, 1<<31 - 1} {
		for _, size := range []int{0, 1, 127, 128, 4096, 65536} {
			params := bytes.Repeat([]byte{42}, size)
			mask := []byte{1, 2, 3}
			body := encodeCallRequest(id, mask, params)
			for _, token := range []string{"", "token"} {
				for _, kind := range []byte{requestKindCall, requestKindStream} {
					want := encodeRequestEnvelope(kind, token, body)
					got := prepareCallFrame(kind, token, id, mask, params)
					if !bytes.Equal(got[4:], want) {
						t.Fatalf("plain wire mismatch: id=%d size=%d", id, size)
					}
					if len(got) != cap(got) {
						t.Fatal("inexact capacity reservation")
					}
				}
				for _, details := range []bool{false, true} {
					want := encodeTracedRequestEnvelope(requestKindCall, token, "trace", "a.b", details, body)
					got := prepareTracedCallFrame(token, "trace", "a.b", details, id, mask, params)
					if !bytes.Equal(got[4:], want) {
						t.Fatalf("traced wire mismatch: id=%d size=%d", id, size)
					}
					if len(got) != cap(got) {
						t.Fatal("inexact traced capacity reservation")
					}
				}
			}
		}
	}
}

func TestDirectCallEnvelopeOwnsInputs(t *testing.T) {
	params, mask := []byte{3, 4, 0}, []byte{1}
	got := prepareCallFrame(requestKindCall, "", 1, mask, params)
	want := bytes.Clone(got)
	params[0], mask[0] = 9, 9
	if !bytes.Equal(got, want) {
		t.Fatal("request aliases caller buffers")
	}
	if got := prepareCallFrame(requestKindCall, "", 1, nil, nil); !bytes.Equal(got[4:], []byte{1, 0, 0, 1, 0, 0}) {
		t.Fatalf("empty request wire: %x", got)
	}
}

func TestDirectCallEnvelopeEmptyMaskIgnoresBackingStorage(t *testing.T) {
	storage := []byte{0xa5}
	for _, params := range [][]byte{nil, {1, 2}} {
		body := encodeCallRequest(128, nil, params)
		for _, kind := range []byte{requestKindCall, requestKindStream} {
			want := encodeRequestEnvelope(kind, "token", body)
			got := prepareCallFrame(kind, "token", 128, storage[:0], params)
			if !bytes.Equal(got[4:], want) || len(got) != cap(got) {
				t.Fatalf("empty mask changed request kind %d: got %x, want %x", kind, got[4:], want)
			}
		}
		want := encodeTracedRequestEnvelope(requestKindCall, "token", "trace", "a.b", true, body)
		got := prepareTracedCallFrame("token", "trace", "a.b", true, 128, storage[:0], params)
		if !bytes.Equal(got[4:], want) || len(got) != cap(got) {
			t.Fatalf("empty mask changed traced request: got %x, want %x", got[4:], want)
		}
	}
	if storage[0] != 0xa5 {
		t.Fatal("empty mask backing storage was modified")
	}
}

func TestScatterCallFrameMatchesOwnedWire(t *testing.T) {
	conn := &poolConn{Conn: &net.TCPConn{}}
	for _, tc := range []struct {
		name    string
		size    int
		token   string
		scatter bool
	}{
		{"buffered", 63 << 10, "", false},
		{"byte boundary", (64 << 10) - 13, "", false},
		{"after byte boundary", (64 << 10) - 12, "", true},
		{"64 KiB", 64 << 10, "", true},
		{"metadata crosses limit", 48 << 10, strings.Repeat("a", 16<<10), true},
		{"large", 192 << 10, "token", true},
		{"scatter upper boundary", maxScatterFrameSize - 13, "", true},
		{"beyond scatter upper boundary", maxScatterFrameSize - 12, "", false},
		{"one MiB", 1 << 20, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := callRequest{apiID: 128, token: tc.token, mask: []byte{1, 2, 3}, params: bytes.Repeat([]byte{17}, tc.size)}
			previousCapacity := cap(conn.requestBuf)
			frame, tcp, err := request.prepare(conn)
			if err != nil || (tcp != nil) != tc.scatter {
				t.Fatalf("scatter selected=%t: %v", tcp != nil, err)
			}
			var got, want bytes.Buffer
			if tcp != nil {
				err = writeScatterRequest(&got, frame, request.params)
			} else {
				err = writePreparedFrame(&got, frame)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := writePreparedFrame(&want, prepareCallFrame(requestKindCall, request.token, request.apiID, request.mask, request.params)); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) ||
				int(binary.BigEndian.Uint32(frame)) != got.Len()-4 {
				t.Fatal("scatter changed request wire bytes")
			}
			capacity := cap(conn.requestBuf)
			if capacity > maxRetainedFrameSize || tcp != nil && capacity > max(previousCapacity, len(frame), len(frameInput{}.window)) {
				t.Fatalf("scatter grew request scratch to %d bytes", capacity)
			}
		})
	}
}

func TestScatterSelectionRequiresSubstantialParams(t *testing.T) {
	conn := &poolConn{Conn: &net.TCPConn{}}
	r := callRequest{apiID: 1, mask: make([]byte, 64<<10), params: []byte{0}}
	frame, tcp, err := r.prepare(conn)
	if tcp != nil || err != nil || len(frame) <= maxRetainedFrameSize {
		t.Fatalf("large mask with small parameters took the scatter path: %v", err)
	}
}

func TestScatterCallRejectsOversizeAndKeepsFallback(t *testing.T) {
	conn := &poolConn{Conn: &net.TCPConn{}, requestBuf: make([]byte, 0, 32)}
	r := callRequest{apiID: 1, params: make([]byte, maxFrameSize)}
	prefix, tcp, err := r.prepare(conn)
	if tcp != nil || prefix != nil || !errors.Is(err, errRequestFrameTooLarge) || cap(conn.requestBuf) != 32 {
		t.Fatalf("oversize changed connection scratch or allowed write: %v", err)
	}
	plain, peer := net.Pipe()
	defer plain.Close()
	defer peer.Close()
	r.params = make([]byte, 64<<10)
	prefix, tcp, err = r.prepare(plain)
	if tcp != nil || prefix == nil || err != nil {
		t.Fatalf("unexpected scatter on an untracked connection: %v", err)
	}
	prefix, tcp, err = r.prepare(&poolConn{Conn: plain})
	if tcp != nil || prefix == nil || err != nil {
		t.Fatalf("unexpected scatter on wrapped transport: %v", err)
	}
	if err := writeScatterRequest(shortPrefaceWriter{}, make([]byte, 8), []byte{1, 2, 3}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short scatter write: %v", err)
	}
}

func FuzzDirectCallEnvelope(f *testing.F) {
	f.Add(uint32(128), "token", []byte{1, 2}, []byte{3, 4})
	f.Add(uint32(1), "", []byte{}, []byte{})
	f.Add(uint32(127), "token", bytes.Repeat([]byte{0x31}, 127), []byte{1})
	f.Add(uint32(128), "token", bytes.Repeat([]byte{0x7a}, 128), []byte{1, 2})
	f.Fuzz(func(t *testing.T, id uint32, token string, mask, params []byte) {
		if len(token) > maxBearerTokenSize || len(mask) > 8192 || len(params) > 65536 {
			return
		}
		body := encodeCallRequest(int(id), mask, params)
		want := encodeRequestEnvelope(requestKindCall, token, body)
		got := prepareCallFrame(requestKindCall, token, int(id), mask, params)
		if !bytes.Equal(got[4:], want) || len(got) != cap(got) {
			t.Fatal("plain request changed")
		}
		want = encodeTracedRequestEnvelope(requestKindCall, token, token, token, true, body)
		got = prepareTracedCallFrame(token, token, token, true, int(id), mask, params)
		if !bytes.Equal(got[4:], want) || len(got) != cap(got) {
			t.Fatal("traced request changed")
		}
	})
}
