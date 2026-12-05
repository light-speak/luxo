package transport

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func TestSizedResponseBody(t *testing.T) {
	for _, size := range []int{0, 1, 4096, 65536} {
		data := bytes.Repeat([]byte("x"), size)
		got, err := readSizedResponse(iotest.OneByteReader(bytes.NewReader(data)), int64(size))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	for _, tc := range []struct {
		data   string
		length int64
	}{{"x", 0}, {"", 1}, {"xx", 1}, {"", maxMessage + 1}} {
		if got, err := readSizedResponse(bytes.NewBufferString(tc.data), tc.length); err == nil || got != nil {
			t.Fatalf("accepted mismatched/oversized body: %+v", tc)
		}
	}
	if got, err := readSizedResponse(bytes.NewBufferString("abc"), -1); err != nil || string(got) != "abc" {
		t.Fatal(got, err)
	}
	if got, err := readSizedResponse(bytes.NewReader(make([]byte, maxMessage+1)), -1); err == nil || got != nil {
		t.Fatal("accepted oversized unknown-length response")
	}
}

type faultyBody struct{ err error }

func (r faultyBody) Read(p []byte) (int, error) {
	if len(p) > 0 {
		p[0] = 'x'
		return 1, r.err
	}
	return 0, r.err
}

type stalledBody struct{}

func (stalledBody) Read([]byte) (int, error) { return 0, nil }

func TestSizedResponseDoesNotHideReadErrors(t *testing.T) {
	for _, want := range []error{io.ErrUnexpectedEOF, errors.New("network failed")} {
		if got, err := readSizedResponse(faultyBody{want}, 1); got != nil || !errors.Is(err, want) {
			t.Fatal(got, err)
		}
	}
	if _, err := readSizedResponse(stalledBody{}, 1); !errors.Is(err, io.ErrNoProgress) {
		t.Fatal(err)
	}
}

var responseBodySink []byte

func BenchmarkResponseBodyAllocation(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{{"one", 1}, {"4KiB", 4096}, {"64KiB", 65536}} {
		data := bytes.Repeat([]byte("x"), tc.size)
		for _, mode := range []string{"readall", "sized"} {
			b.Run(tc.name+"/"+mode, func(b *testing.B) {
				r := bytes.NewReader(data)
				b.ReportAllocs()
				for b.Loop() {
					r.Reset(data)
					var err error
					if mode == "sized" {
						responseBodySink, err = readSizedResponse(r, int64(tc.size))
					} else {
						responseBodySink, err = io.ReadAll(io.LimitReader(r, maxMessage+1))
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
