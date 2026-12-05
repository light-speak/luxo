package transport

import (
	"net/http"
	"testing"
)

func TestRequestHeaders(t *testing.T) {
	for _, binary := range []bool{false, true} {
		h := make(http.Header)
		setRequestHeaders(h, binary)
		want, mode := "application/json", ""
		if binary {
			want, mode = "application/octet-stream", "binary"
		}
		if h.Get("Content-Type") != want || h.Get("X-Luxo-Mode") != mode {
			t.Fatal(h)
		}
		limit := 1.0
		if binary {
			limit = 2
		}
		if allocations := testing.AllocsPerRun(100, func() { setRequestHeaders(h, binary) }); allocations > limit {
			t.Fatalf("binary=%v: %v allocations, limit %v", binary, allocations, limit)
		}
	}
}

func previousRequestHeaders(h http.Header, binary bool) {
	h.Set("Content-Type", "application/json")
	if binary {
		h.Set("X-Luxo-Mode", "binary")
		h.Set("Content-Type", "application/octet-stream")
	}
}

func BenchmarkRequestHeaders(b *testing.B) {
	for _, binary := range []bool{false, true} {
		name := "json"
		if binary {
			name = "binary"
		}
		b.Run(name+"/before", func(b *testing.B) {
			h := make(http.Header)
			b.ReportAllocs()
			for b.Loop() {
				previousRequestHeaders(h, binary)
			}
		})
		b.Run(name+"/after", func(b *testing.B) {
			h := make(http.Header)
			b.ReportAllocs()
			for b.Loop() {
				setRequestHeaders(h, binary)
			}
		})
	}
}
