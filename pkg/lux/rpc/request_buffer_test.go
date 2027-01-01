package rpc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"testing"
	"unsafe"
)

func TestConnectionReaderMemory(t *testing.T) {
	// On 64-bit Linux the observer and one pending request shared the
	// 416-byte allocator class before the large-frame lease was added.
	const previous = 416
	if size := unsafe.Sizeof(connectionReader{}); size > previous {
		t.Fatalf("connectionReader is %d bytes, exceeds the existing %d-byte allocation class", size, previous)
	}
}

func TestRequestFrameClassesAndLease(t *testing.T) {
	var r connectionReader
	for _, size := range []int{0, 1, maxRetainedFrameSize, maxRetainedFrameSize + 1, maxRetainedFrameSize + frameBucketSize, maxRetainedFrameSize + frameBucketSize + 1, maxPooledRequestSize, maxPooledRequestSize + 1, maxFrameSize} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			payload := bytes.Repeat([]byte{byte(size)}, size)
			var wire bytes.Buffer
			if err := WriteFrame(&wire, payload); err != nil {
				t.Fatal(err)
			}
			r.input = frameInput{source: &wire}
			first, err := r.readRequest(nil)
			if err != nil || !bytes.Equal(first.payload, payload) {
				t.Fatal("payload", err)
			}
			pooled := size > maxRetainedFrameSize && size <= maxPooledRequestSize
			if (first.large != nil) != pooled {
				t.Fatal("wrong retention class")
			}
			if pooled && (cap(first.payload) != size || len(*first.large)-size >= frameBucketSize) {
				t.Fatal("exposed scratch beyond payload or oversized retention")
			}
			other := bytes.Repeat([]byte{0x5e}, size)
			if err := WriteFrame(&wire, other); err != nil {
				t.Fatal(err)
			}
			second, err := r.readRequest(nil)
			if err != nil || !bytes.Equal(first.payload, payload) || !bytes.Equal(second.payload, other) {
				t.Fatal("overlap", err)
			}
			r.recycleLocked(first)
			r.recycleLocked(second)
			if size > maxRetainedFrameSize && r.bufferCount != 0 {
				t.Fatal("large frame pinned on idle connection")
			}
			for r.bufferCount != 0 {
				r.takeBufferLocked()
			}
		})
	}
}

func TestRequestFrameReadFailures(t *testing.T) {
	for _, size := range []int{0, 16, maxRetainedFrameSize + 5, maxFrameSize + 1} {
		var wire bytes.Buffer
		if size == 0 {
			wire.WriteByte(0)
		} else {
			wire.Write(binary.BigEndian.AppendUint32(nil, uint32(size)))
			wire.WriteByte(1)
		}
		r := connectionReader{input: frameInput{source: &wire}}
		frame, err := r.readRequest(nil)
		if err == nil || (size <= maxFrameSize && !errors.Is(err, io.ErrUnexpectedEOF)) || frame.payload != nil || frame.large != nil {
			t.Fatal(size, err)
		}
	}
}

func TestRequestFrameReusesOnlyLocalSmallBuffers(t *testing.T) {
	buffer := make([]byte, 0, maxRetainedFrameSize)
	var wire bytes.Buffer
	if err := WriteFrame(&wire, []byte{4, 2}); err != nil {
		t.Fatal(err)
	}
	r := connectionReader{input: frameInput{source: &wire}}
	small, err := r.readRequest(buffer)
	if err != nil || small.large != nil || &small.payload[0] != &buffer[:1][0] || cap(small.payload) != cap(buffer) {
		t.Fatal("small frame", err)
	}
	r.recycleLocked(small)
	if cap(r.takeBufferLocked()) != cap(buffer) {
		t.Fatal("shrank local storage")
	}
}

func BenchmarkSharedRequestFrames(b *testing.B) {
	for _, size := range []int{128, 4096, 65536 + 12, 131072 + 12} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			wire := binary.BigEndian.AppendUint32(nil, uint32(size))
			wire = append(wire, make([]byte, size)...)
			reader := bytes.NewReader(wire)
			r := connectionReader{input: frameInput{source: reader}}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				reader.Reset(wire)
				block, err := r.readRequest(r.takeBufferLocked())
				if err != nil || len(block.payload) != size {
					b.Fatal(err)
				}
				r.recycleLocked(block)
			}
		})
	}
}

func TestLargeRequestPreservesAvailableSmallBuffer(t *testing.T) {
	for _, size := range []int{maxRetainedFrameSize + 1, maxPooledRequestSize + 1} {
		small := make([]byte, 4096)
		var wire bytes.Buffer
		if err := WriteFrame(&wire, make([]byte, size)); err != nil {
			t.Fatal(err)
		}
		if err := WriteFrame(&wire, []byte{1, 2}); err != nil {
			t.Fatal(err)
		}
		r := connectionReader{input: frameInput{source: &wire}}
		r.recycleLocked(incomingRequest{payload: small})
		large, err := r.readRequest(r.takeBufferLocked())
		if err != nil || len(large.payload) != size {
			t.Fatal(size, err)
		}
		r.recycleLocked(large)
		second, err := r.readRequest(r.takeBufferLocked())
		if err != nil || !bytes.Equal(second.payload, []byte{1, 2}) || &second.payload[0] != &small[0] {
			t.Fatalf("lost local buffer after a %d-byte request: capacity=%d error=%v", size, cap(second.payload), err)
		}
	}
}

func BenchmarkAlternatingRequestFrames(b *testing.B) {
	var payload bytes.Buffer
	for _, size := range []int{4096, 65536 + 12} {
		if err := WriteFrame(&payload, make([]byte, size)); err != nil {
			b.Fatal(err)
		}
	}
	wire := payload.Bytes()
	reader := bytes.NewReader(wire)
	r := connectionReader{input: frameInput{source: reader}}
	b.ReportAllocs()
	for b.Loop() {
		reader.Reset(wire)
		for range 2 {
			req, err := r.readRequest(r.takeBufferLocked())
			if err != nil {
				b.Fatal(err)
			}
			r.recycleLocked(req)
		}
	}
}
