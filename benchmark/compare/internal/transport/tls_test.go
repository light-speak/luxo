package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func benchmarkTLSCertificate(t testing.TB) ([]byte, []byte) {
	t.Helper()
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	cert := fixture.TLS.Certificates[0]
	fixture.Close()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	return certPEM, keyPEM
}

func TestTLSLuxoRoundTrips(t *testing.T) {
	certPEM, keyPEM := benchmarkTLSCertificate(t)
	for _, kind := range []string{"luxo", "luxo-server-buffered-8k", "luxo-h2-prototype"} {
		t.Run(kind, func(t *testing.T) {
			s, err := NewTLSServer(kind, certPEM, keyPEM)
			if err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.Serve(ln) }()
			defer func() { _ = s.Close(); <-done }()
			c, err := NewTLSClient(kind, ln.Addr().String(), certPEM)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			bad, err := NewTLSClient(kind, ln.Addr().String(), certPEM)
			if err != nil {
				t.Fatal(err)
			}
			defer bad.Close()
			bad.http.Transport.(*http.Transport).TLSClientConfig.ServerName = "wrong.invalid"
			if _, err := bad.Call(context.Background(), nil); err == nil {
				t.Fatal("accepted wrong TLS hostname")
			}
			for _, size := range []int{0, 1, 4096, 65536} {
				payload := bytes.Repeat([]byte("x"), size)
				out, err := c.Call(context.Background(), payload)
				if err != nil || !bytes.Equal(out, payload) {
					t.Fatalf("size %d: %v", size, err)
				}
			}
		})
	}
}

func TestTLSRejectsBadCertificates(t *testing.T) {
	if _, err := NewTLSServer("luxo", nil, nil); err == nil {
		t.Fatal("accepted invalid certificate")
	}
	if _, err := NewTLSClient("luxo", "127.0.0.1:1", nil); err == nil {
		t.Fatal("accepted invalid root")
	}
}

func TestTLSGRPCRoundTrips(t *testing.T) {
	for _, kind := range []string{"grpc", "grpc-static-window"} {
		t.Run(kind, func(t *testing.T) { testTLSGRPCRoundTrips(t, kind) })
	}
}

func testTLSGRPCRoundTrips(t *testing.T, kind string) {
	t.Helper()
	certPEM, keyPEM := benchmarkTLSCertificate(t)
	server, err := NewTLSServer(kind, certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() { _ = server.Close(); <-done }()
	client, err := NewTLSClient("grpc", listener.Addr().String(), certPEM)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, size := range []int{0, 1, 4096, 65536} {
		payload := bytes.Repeat([]byte("x"), size)
		out, err := client.Call(ctx, payload)
		if err != nil || !bytes.Equal(out, payload) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	if _, err := client.Call(ctx, make([]byte, maxMessage+1)); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("oversized request: %v", err)
	}
	err = client.rpc.Invoke(ctx, method, &wrapperspb.BytesValue{Value: make([]byte, maxMessage+1)},
		&wrapperspb.BytesValue{}, grpc.MaxCallSendMsgSize(maxMessage*2))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("server receive limit: %v", err)
	}
}

func TestTLSGRPCRejectsWrongHostname(t *testing.T) {
	certPEM, keyPEM := benchmarkTLSCertificate(t)
	server, err := NewTLSServer("grpc", certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() { _ = server.Close(); <-done }()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("invalid root")
	}
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(
		&tls.Config{RootCAs: roots, ServerName: "wrong.invalid", MinVersion: tls.VersionTLS13})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = conn.Invoke(ctx, method, &wrapperspb.BytesValue{}, &wrapperspb.BytesValue{})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("wrong hostname: %v", err)
	}
}
