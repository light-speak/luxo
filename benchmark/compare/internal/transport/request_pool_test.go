package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"
)

type delayedCloseTransport struct {
	request *http.Request
	err     error
}

func (d *delayedCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	d.request = req
	if d.err != nil {
		return nil, d.err
	}
	return &http.Response{StatusCode: 200, ProtoMajor: 2, ContentLength: 1, Body: io.NopCloser(bytes.NewReader([]byte{0})), Header: make(http.Header), Request: req}, nil
}

func TestPooledRequestDelayedTransportClose(t *testing.T) {
	for _, failure := range []error{nil, context.Canceled} {
		d := &delayedCloseTransport{err: failure}
		c := &Client{kind: "luxo-static", address: "http://localhost", pooledRequest: true, sizedResponse: true, http: &http.Client{Transport: d}}
		data := bytes.Repeat([]byte{6}, 4096)
		_, err := c.Call(context.Background(), data)
		if !errors.Is(err, failure) {
			t.Fatal(err)
		}
		body := d.request.Body.(*requestBody)
		if body.owner.refs.Load() != 1 {
			t.Fatal("transport lease not retained")
		}
		got, err := io.ReadAll(body)
		want, _ := c.encode(data)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("late transport read damaged", err)
		}
		_ = body.Close()
		if body.owner.refs.Load() != 0 {
			t.Fatal("transport lease leaked")
		}
	}
}

func TestPooledRequestOwnership(t *testing.T) {
	input := bytes.Repeat([]byte{31}, 4096)
	req, owner, err := newPooledRequest(context.Background(), "http://localhost/luvia", input)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := (&Client{kind: "luxo-static"}).encode(input)
	replay, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	clear(input)
	owner.release() // Do may return before the transport closes the body.
	for _, body := range []io.ReadCloser{req.Body, replay} {
		got, err := io.ReadAll(body)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("body changed: %v", err)
		}
		if err := body.Close(); err != nil {
			t.Fatal(err)
		}
		if err := body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := req.GetBody(); !errors.Is(err, errRequestReleased) {
		t.Fatal(err)
	}
	if owner.refs.Load() != 0 {
		t.Fatal("body leaked")
	}
}

func TestPooledRequestCloseDuringRead(t *testing.T) {
	for range 32 {
		req, owner, err := newPooledRequest(context.Background(), "http://localhost/luvia", make([]byte, 4096))
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = io.Copy(io.Discard, req.Body) })
		wg.Go(func() { _ = req.Body.Close() })
		wg.Go(func() { owner.release() })
		wg.Wait()
		if owner.refs.Load() != 0 {
			t.Fatal("body leaked")
		}
	}
}

func TestPooledRequestWireAndLimit(t *testing.T) {
	for _, size := range []int{0, 1, 127, 128, 4096, 65536} {
		data := bytes.Repeat([]byte{61}, size)
		req, owner, err := newPooledRequest(context.Background(), "http://localhost/luvia", data)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(req.Body)
		want, _ := (&Client{kind: "luxo-static"}).encode(data)
		if err != nil || !bytes.Equal(got, want) || req.ContentLength != int64(len(want)) {
			t.Fatal(size, err)
		}
		_ = req.Body.Close()
		owner.release()
	}
	if _, _, err := newPooledRequest(context.Background(), ":bad", nil); err == nil {
		t.Fatal("invalid URL accepted")
	}
	c := &Client{kind: "luxo-static", address: "http://localhost", pooledRequest: true}
	req, owner, err := c.newRequest(context.Background(), make([]byte, requestPoolLimit))
	if err != nil || owner != nil {
		t.Fatal("oversized request entered pool", err)
	}
	_ = req.Body.Close()
}

func BenchmarkRequestOwnership(b *testing.B) {
	for _, size := range []int{0, 128, 4096, 65536} {
		for _, pooled := range []bool{false, true} {
			b.Run(strconv.Itoa(size)+"/pooled="+strconv.FormatBool(pooled), func(b *testing.B) {
				c := &Client{kind: "luxo-static", address: "http://localhost", pooledRequest: pooled}
				data, scratch := make([]byte, size), make([]byte, size+16)
				b.ReportAllocs()
				for b.Loop() {
					req, owner, err := c.newRequest(context.Background(), data)
					if err != nil {
						b.Fatal(err)
					}
					for {
						_, err = req.Body.Read(scratch)
						if err == io.EOF {
							break
						}
						if err != nil {
							b.Fatal(err)
						}
					}
					_ = req.Body.Close()
					if owner != nil {
						owner.release()
					}
				}
			})
		}
	}
}

func TestPooledRequestHTTP2BodyLease(t *testing.T) {
	data := bytes.Repeat([]byte{53}, 4096)
	req, owner, err := newPooledRequest(context.Background(), "http://localhost/luvia", data)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.release()
	defer req.Body.Close()
	body := req.Body.(*requestBody)
	want := appendStaticRequest(nil, data)

	read := func(use bool) func([]byte) (bool, error) {
		return func(got []byte) (bool, error) {
			if !bytes.Equal(got, want) {
				t.Fatal("wrong request body")
			}
			return use, nil
		}
	}
	if used, err := body.WithHTTP2Body(read(false)); used || err != nil {
		t.Fatalf("fallback marked as consumed: %t, %v", used, err)
	}
	if used, err := body.WithHTTP2Body(read(true)); !used || err != nil {
		t.Fatalf("body not consumed: %t, %v", used, err)
	}
	result, err := io.ReadAll(body)
	if err != nil || len(result) != 0 {
		t.Fatalf("consumed body read again: %d, %v", len(result), err)
	}
	if used, err := body.WithHTTP2Body(read(true)); used || err != nil {
		t.Fatalf("second borrow: %t, %v", used, err)
	}
	replayed, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	defer replayed.Close()
	got, err := io.ReadAll(replayed)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("bad replay: %v", err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if used, err := body.WithHTTP2Body(read(true)); !used || !errors.Is(err, errRequestReleased) {
		t.Fatalf("closed body: %t, %v", used, err)
	}
}
