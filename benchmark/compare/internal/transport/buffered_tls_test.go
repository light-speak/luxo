package transport

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/net/http2"
)

func TestBufferedTLSHTTP2(t *testing.T) {
	fixture := httptest.NewUnstartedServer(http.NotFoundHandler())
	fixture.EnableHTTP2 = true
	fixture.StartTLS()
	config := fixture.TLS.Clone()
	config.NextProtos = []string{"h2", "http/1.1"}
	client := fixture.Client()
	fixture.Close()
	client.Transport.(*http.Transport).ForceAttemptHTTP2 = true
	defer client.CloseIdleConnections()
	server := &http.Server{TLSConfig: config, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.NegotiatedProtocol != "h2" || r.ProtoMajor != 2 {
			t.Error("lost TLS state or HTTP/2 negotiation")
		}
		_, _ = io.Copy(w, r.Body)
	})}
	if err := http2.ConfigureServer(server, &http2.Server{}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- (readBufferedServer{server, 8 << 10}).Serve(tls.NewListener(ln, config)) }()
	defer func() { _ = server.Close(); <-done }()
	for _, size := range []int{0, 1, 4096, 65536} {
		payload := bytes.Repeat([]byte("x"), size)
		resp, err := client.Post("https://"+ln.Addr().String(), "application/octet-stream", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.ProtoMajor != 2 || !bytes.Equal(got, payload) {
			t.Fatalf("TLS roundtrip %d: proto=%s err=%v", size, resp.Proto, err)
		}
	}
}
