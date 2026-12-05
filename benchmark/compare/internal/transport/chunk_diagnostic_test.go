package transport

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

// Whole-process allocation diagnostic, not isolated server cost or timing.
// A plain HTTP endpoint removes Luxo encoding from the chunk-boundary test.
func TestHTTP2ReceiveChunkDiagnostic(t *testing.T) {
	if os.Getenv("LUXO_IO_DIAGNOSTIC") != "1" {
		t.Skip("explicit allocation diagnostic only")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil || n != r.ContentLength || r.ProtoMajor != 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	s := &http.Server{Handler: h2c.NewHandler(h, &http2.Server{})}
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	defer func() { _ = s.Close(); <-done }()
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	tr := &http.Transport{Protocols: p, MaxConnsPerHost: 1}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	for _, size := range []int{4096, 4097, 8192, 8193} {
		body := make([]byte, size)
		url := "http://" + ln.Addr().String()
		for range 32 {
			chunkRequest(t, c, url, body)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range 512 {
			chunkRequest(t, c, url, body)
		}
		runtime.ReadMemStats(&after)
		t.Logf("body=%d whole-process bytes/call=%.1f allocs/call=%.1f", size,
			float64(after.TotalAlloc-before.TotalAlloc)/512,
			float64(after.Mallocs-before.Mallocs)/512)
	}
}

func chunkRequest(t *testing.T, c *http.Client, url string, body []byte) {
	t.Helper()
	resp, err := c.Post(url, "application/octet-stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil || resp.StatusCode != http.StatusNoContent || resp.ProtoMajor != 2 {
		t.Fatalf("invalid response: status=%d read=%v close=%v", resp.StatusCode, readErr, closeErr)
	}
}
