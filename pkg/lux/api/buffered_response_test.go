package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type ownedRecorder struct {
	*httptest.ResponseRecorder
	accept bool
	buf    *ResponseBuf
}

func (r *ownedRecorder) TakeBinaryResponse(buf *ResponseBuf) bool {
	if !r.accept {
		return false
	}
	r.buf = buf
	return true
}

func TestRouterTransfersBinaryResponseOwnership(t *testing.T) {
	for _, accept := range []bool{false, true} {
		writer := &ownedRecorder{ResponseRecorder: httptest.NewRecorder(), accept: accept}
		request := httptest.NewRequest("POST", "/", nil)
		req := &Request{API: "test"}
		marker := new(int)
		new(Router).executeHTTPHandler(writer, request, req, func(_ context.Context, req *Request) error {
			req.Buf.B = append(req.Buf.B, "body"...)
			req.Buf.Identity = marker
			return nil
		}, true, nil, nil, time.Time{})
		if writer.Code != 200 || writer.Header().Get("Content-Length") != "4" {
			t.Fatal("response metadata lost")
		}
		if accept {
			if writer.buf == nil {
				t.Fatal("no ownership transfer")
			}
			if writer.buf.Identity != marker || string(writer.buf.B) != "body" || writer.Body.Len() != 0 {
				t.Fatal("buffer returned early or copied")
			}
			PutBuf(writer.buf)
		} else if writer.buf != nil || writer.Body.String() != "body" {
			t.Fatal("fallback changed")
		}
	}
}

type binaryHeadWriter struct{ header http.Header }

func (w *binaryHeadWriter) Header() http.Header         { return w.header }
func (w *binaryHeadWriter) WriteHeader(int)             {}
func (w *binaryHeadWriter) Write(b []byte) (int, error) { return len(b), nil }

func TestBinaryResponseHeadersBelongToTheirWriter(t *testing.T) {
	first := &binaryHeadWriter{header: make(http.Header)}
	second := &binaryHeadWriter{header: make(http.Header)}
	first.header.Set("X-Audit", "keep")
	first.header.Set("Cache-Control", "no-store")
	second.header.Set("Cache-Control", "no-store")
	first.header.Add("Content-Type", "other")
	writeBinaryResponseHead(first, 3)
	writeBinaryResponseHead(second, 2048)
	for key, value := range map[string]string{"X-Luxo-Mode": "binary", "Cache-Control": "no-store", "Content-Type": "application/x-luxo", "Content-Length": "3"} {
		values := first.header[key]
		if len(values) != 1 || cap(values) != 1 || values[0] != value {
			t.Fatalf("%s=%q", key, values)
		}
		values[0] = "changed"
		first.header.Add(key, "another")
		if key == "Content-Length" {
			value = "2048"
		}
		if second.header.Get(key) != value {
			t.Fatalf("shared mutable values for %s", key)
		}
	}
	if first.header.Get("X-Audit") != "keep" {
		t.Fatal("clobbered custom header")
	}
	if allocs := testing.AllocsPerRun(100, func() { writeBinaryResponseHead(first, 7) }); allocs > 1 {
		t.Fatalf("expected at most one header array, got %g", allocs)
	}
}

func BenchmarkBinaryResponseHead(b *testing.B) {
	w := &binaryHeadWriter{header: make(http.Header)}
	b.ReportAllocs()
	for b.Loop() {
		writeBinaryResponseHead(w, 7)
	}
}

type directBinaryOwner struct {
	ownedRecorder
	direct bool
}

func (r *directBinaryOwner) TakeDefaultBinaryResponse(buf *ResponseBuf) bool {
	if !r.direct {
		return false
	}
	r.buf = buf
	return true
}
func TestFastOwnerOrOrdinaryHeaderFallback(t *testing.T) {
	for _, direct := range []bool{true, false} {
		w := &directBinaryOwner{ownedRecorder: ownedRecorder{ResponseRecorder: httptest.NewRecorder(), accept: true}, direct: direct}
		b := &ResponseBuf{B: []byte{42}}
		if !new(Router).writeOwnedResponse(w, b, nil, true) || w.buf != b {
			t.Fatal("buffer not transferred")
		}
		if direct && len(w.Header()) != 0 || !direct && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unexpected headers", w.Header())
		}
	}
}
