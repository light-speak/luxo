package transport

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestPrototypeGeneratedConcurrent(t *testing.T) {
	s, err := NewServer("luxo-h2-prototype")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	t.Cleanup(func() { _ = s.Close(); <-done })
	c, err := NewClient("luxo-h2-prototype", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	request, _ := http.NewRequest(http.MethodPost, c.address, bytes.NewReader([]byte{255}))
	request.Header.Set("X-Luxo-Mode", "binary")
	bad, err := c.http.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.ReadAll(bad.Body)
	_ = bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest || readErr != nil {
		t.Fatal("malformed Binary bypassed Router", bad.StatusCode, readErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 1500 {
				data := bytes.Repeat([]byte{byte(worker), byte(i)}, 2048)
				got, err := c.Call(ctx, data)
				if err != nil || !bytes.Equal(got, data) {
					t.Errorf("worker %d call %d: %v", worker, i, err)
					return
				}
			}
		})
	}
	wg.Wait()
}
