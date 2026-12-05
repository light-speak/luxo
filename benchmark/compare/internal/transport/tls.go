package transport

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"

	h2proto "github.com/light-speak/luxo/pkg/lux/h2transport"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type tlsServer struct {
	Server
	config *tls.Config
}

func (s tlsServer) Serve(l net.Listener) error { return s.Server.Serve(tls.NewListener(l, s.config)) }

// TLS diagnostics use the same minimum version for Luxo and gRPC.
func NewTLSServer(kind string, certPEM, keyPEM []byte) (Server, error) {
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	if kind == "grpc" || kind == "grpc-static-window" {
		config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}}
		options := []grpc.ServerOption{grpc.Creds(credentials.NewTLS(config))}
		if kind == "grpc-static-window" {
			options = append(options, grpc.StaticConnWindowSize(8<<20), grpc.StaticStreamWindowSize(8<<20))
		}
		return newGRPCServer(options...), nil
	}
	if kind != "luxo" && kind != "luxo-server-buffered-8k" && kind != "luxo-h2-prototype" {
		return nil, fmt.Errorf("unsupported TLS candidate %q", kind)
	}
	handler, err := newLuxoRouter()
	if err != nil {
		return nil, err
	}
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}}
	if kind == "luxo-h2-prototype" {
		server, err := h2proto.NewServer(handler)
		if err != nil {
			return nil, err
		}
		return tlsServer{server, config}, nil
	}
	httpServer := &http.Server{Handler: handler, TLSConfig: config}
	if err := http2.ConfigureServer(httpServer, &http2.Server{}); err != nil {
		return nil, err
	}
	var server Server = httpServer
	if kind == "luxo-server-buffered-8k" {
		server = readBufferedServer{server, 8 << 10}
	}
	return tlsServer{server, config}, nil
}

func NewTLSClient(kind, address string, certPEM []byte) (*Client, error) {
	if kind != "luxo" && kind != "luxo-server-buffered-8k" && kind != "luxo-h2-prototype" && kind != "grpc" {
		return nil, fmt.Errorf("unsupported TLS candidate %q", kind)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		return nil, fmt.Errorf("invalid benchmark TLS root")
	}
	if kind == "grpc" {
		config := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
		conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(credentials.NewTLS(config)),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(maxMessage)))
		if err != nil {
			return nil, err
		}
		return &Client{kind: kind, address: address, rpc: conn}, nil
	}
	if kind == "luxo-h2-prototype" {
		client, err := NewClient(kind, address)
		if err != nil {
			return nil, err
		}
		client.address = "https://" + address
		transport := client.http.Transport.(*http.Transport)
		transport.Protocols = new(http.Protocols)
		transport.Protocols.SetHTTP2(true)
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
		return client, nil
	}
	return &Client{kind: "luxo", address: "https://" + address, http: &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true, DisableCompression: true,
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13},
	}}}, nil
}
