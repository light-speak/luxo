package h2transport

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func BenchmarkResponseHandoff(b *testing.B) {
	for _, sample := range []struct {
		name string
		size int
	}{{"small", 32}, {"4KiB", 4096}, {"64KiB", 65536}} {
		b.Run(sample.name, func(b *testing.B) {
			data := make([]byte, sample.size)
			for _, transfer := range []bool{false, true} {
				name := "copy"
				if transfer {
					name = "transfer"
				}
				b.Run(name, func(b *testing.B) {
					budget := &byteBudget{limit: 64 << 20}
					b.ReportAllocs()
					for b.Loop() {
						buf := api.GetBuf()
						buf.B = append(buf.B, data...)
						r := &response{header: make(http.Header), limit: candidateBody, budget: budget}
						if transfer {
							if !r.TakeBinaryResponse(buf) {
								b.Fatal("transfer failed")
							}
						} else {
							if _, err := r.Write(buf.B); err != nil {
								b.Fatal(err)
							}
							api.PutBuf(buf)
						}
						r.release()
					}
					if budget.used.Load() != 0 {
						b.Fatal("budget leak")
					}
				})
			}
		})
	}
}

func ownedIDRouter(t testing.TB) *api.Router {
	t.Helper()
	r := api.NewRouter()
	err := r.Schema.RegisterAPI(&schema.API{
		Name: "echo", ID: 1, ReturnType: "Int",
		Params: []schema.Param{{Name: "id", ID: 1, Type: schema.FieldInt}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Registry.RegisterSchemaAPIs(r.Schema); err != nil {
		t.Fatal(err)
	}
	r.Handle("echo", func(_ context.Context, req *api.Request) error {
		id, err := req.ParamInt("id")
		if err != nil {
			return err
		}
		req.Buf.WriteLuxoInt(id)
		return nil
	})
	if err := r.Prepare(); err != nil {
		t.Fatal(err)
	}
	return r
}

// Isolate the prepared router and the real transport's response handoff.
// This excludes the socket, HPACK, TLS and creation of the HTTP request.
func ownedIDCall(t testing.TB, router *api.Router, id int64) func() bool {
	t.Helper()
	body := append(codec.AppendSvarint([]byte{1, 0, 1}, id), 0)
	want := codec.AppendSvarint(nil, id)
	source := bytes.NewReader(body)
	req := httptest.NewRequest(http.MethodPost, "/luvia", source)
	req.Header.Set("X-Luxo-Mode", "binary")
	req.Header.Set("Content-Type", "application/x-luxo")
	budget := &byteBudget{limit: 4 << 20}
	var dst response
	return func() bool {
		source.Reset(body)
		dst = response{limit: 1 << 20, budget: budget}
		router.ServeHTTP(&dst, req)
		if dst.status != http.StatusOK || dst.err != nil || dst.owner == nil || !bytes.Equal(dst.body, want) {
			t.Fatalf("id %d: handoff status %d, body %x, err %v", id, dst.status, dst.body, dst.err)
		}
		h := dst.committed
		if h.Get("X-Luxo-Mode") != "binary" || h.Get("Content-Type") != "application/x-luxo" || h.Get("Cache-Control") != "no-store" {
			t.Fatalf("id %d: unexpected headers %v", id, h)
		}
		untouched := dst.header == nil
		dst.release()
		if budget.used.Load() != 0 {
			t.Fatal("response budget retained")
		}
		return untouched
	}
}

func BenchmarkRouterOwnedBinary(b *testing.B) {
	router := ownedIDRouter(b)
	for _, id := range []int64{42, 255, 256, 1_000_000, -1} {
		b.Run(strconv.FormatInt(id, 10), func(b *testing.B) {
			run := ownedIDCall(b, router, id)
			run()
			b.ReportAllocs()
			for b.Loop() {
				run()
			}
		})
	}
}
