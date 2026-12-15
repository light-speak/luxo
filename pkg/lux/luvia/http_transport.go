package luvia

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/h2transport"
)

type gatewayHTTPRuntime interface {
	Shutdown(context.Context) error
	RegisterOnShutdown(func())
}

type gatewayHTTPServer struct {
	http.Server
	h2        *h2transport.Server
	ingress   gatewayIngress
	serveErr  chan error
	protocols http.Protocols
}

func (s *gatewayHTTPServer) Close() error {
	if s.h2 == nil {
		return s.Server.Close()
	}
	return errors.Join(s.h2.Close(), s.Server.Close())
}

func (s *gatewayHTTPServer) Shutdown(ctx context.Context) error {
	if s.h2 == nil {
		return s.ingress.shutdown(ctx, &s.Server)
	}
	// Hijacked cleartext and ALPN peers are not drained by net/http itself.
	done := make(chan error, 1)
	go func() { done <- s.h2.Shutdown(ctx) }()
	return errors.Join(s.ingress.shutdown(ctx, &s.Server), <-done)
}

// net/http leaves active connections open if graceful shutdown expires.
// Close them before returning control to code that tears down dependencies.
func (s *gatewayIngress) shutdown(ctx context.Context, server *http.Server) error {
	early := s.retire(ctx)
	var err error
	if listener, ok := s.Listener.(*gatewayTLSListener); ok {
		err = s.shutdownTLS(ctx, server, listener)
	} else {
		err = server.Shutdown(ctx)
	}
	if err != nil && ctx.Err() != nil {
		return errors.Join(early, err, server.Close())
	}
	return errors.Join(early, err)
}

// Both Shutdown (idle peers) and Close (active peers) send TLS close_notify
// serially, with a fresh five-second deadline per socket. Interrupt the raw
// sockets once at expiry, even if Shutdown is already blocked writing an alert.
func (s *gatewayIngress) shutdownTLS(ctx context.Context, server *http.Server, listener *gatewayTLSListener) error {
	// StateNew precedes the handshake. With no registered peers, the only
	// possible late accepts haven't started TLS and need no close alert.
	s.mu.Lock()
	if len(listener.peers) == 0 {
		listener.peers = nil
		s.mu.Unlock()
		return server.Shutdown(ctx)
	}
	s.mu.Unlock()
	interrupted := make(chan bool, 1)
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		peers := listener.peers
		listener.peers = nil
		s.mu.Unlock()
		for conn := range peers {
			_ = conn.NetConn().Close()
		}
		interrupted <- len(peers) != 0
	})
	err := server.Shutdown(ctx)
	if ctx.Err() == nil && stop() {
		return err
	}
	// Join the interrupt before Server.Close can start its own alert writes.
	if <-interrupted && err == nil {
		return ctx.Err()
	}
	return err
}

func newGatewayHTTPTransport(handler http.Handler, timeouts serverTimeouts, body api.BodyLimits) (*h2transport.Server, error) {
	switch mode := envOr("APP_HTTP_TRANSPORT", "luxo"); mode {
	case "standard":
		return nil, nil
	case "luxo":
		limits := h2transport.DefaultLimits()
		limits.MaxRequestBodyBytes, limits.MaxResponseBodyBytes = body.RequestBytes, body.ResponseBytes
		limits.BodyTimeout, limits.ResponseTimeout = timeouts.read, timeouts.write
		limits.IdleTimeout, limits.WriteTimeout = timeouts.idle, timeouts.write
		return h2transport.NewServerWithLimits(handler, limits)
	default:
		return nil, fmt.Errorf("APP_HTTP_TRANSPORT must be standard or luxo, got %q", mode)
	}
}

// startConfiguredGatewayServer takes ownership of listener, including on setup failure.
func startConfiguredGatewayServer(listener net.Listener, gateway *gatewayHTTPServer, useTLS bool) (*gatewayHTTPServer, <-chan error, error) {
	server := &gateway.Server
	if gateway.h2 != nil {
		if err := gateway.h2.ConfigureHTTPServer(server); err != nil {
			// Configuration failed before serving; release the owned listening socket.
			_ = listener.Close()
			return nil, nil, err
		}
	}
	if useTLS {
		listener = &gatewayTLSListener{
			Listener: tls.NewListener(listener, server.TLSConfig),
			peers:    make(map[*tls.Conn]struct{}),
		}
	}
	ingress := &gateway.ingress
	ingress.Listener = listener
	ingress.handler = server.Handler
	if ingress.handler == nil {
		ingress.handler = http.DefaultServeMux
	}
	server.Handler = ingress
	if previous := server.ConnState; previous != nil {
		server.ConnState = func(c net.Conn, state http.ConnState) {
			ingress.observe(c, state)
			previous(c, state)
		}
	} else {
		server.ConnState = ingress.observe
	}
	gateway.serveErr = make(chan error, 1)
	go func() { gateway.serveErr <- gateway.Serve(&gateway.ingress) }()
	return gateway, gateway.serveErr, nil
}

// Only TLS needs a second index of sockets. gatewayIngress.mu protects
// peers until shutdown detaches the map, leaving nil to reject late accepts.
type gatewayTLSListener struct {
	net.Listener
	peers map[*tls.Conn]struct{}
}

// A peer can already be sending the next HTTP/1.1 request when net/http
// sees an idle socket. Withdraw the listener first and let that request
// finish with Connection: close, without replaying its body.
type gatewayIngress struct {
	net.Listener
	handler http.Handler
	closed  atomic.Bool
	mu      sync.Mutex
	open    int
	empty   chan struct{}
}

func (s *gatewayIngress) Accept() (net.Conn, error) {
	conn, err := s.Listener.Accept()
	if s.closed.Load() && errors.Is(err, net.ErrClosed) {
		return nil, http.ErrServerClosed
	}
	return conn, err
}

func (s *gatewayIngress) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	return s.Listener.Close()
}

func (s *gatewayIngress) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.closed.Load() && r.ProtoMajor == 1 {
		w.Header().Set("Connection", "close")
	}
	s.handler.ServeHTTP(w, r)
}

// Count only sockets still owned by net/http. WebSocket and dedicated HTTP/2
// peers join their own shutdown after hijacking.
func (s *gatewayIngress) observe(conn net.Conn, state http.ConnState) {
	if state != http.StateNew && state != http.StateClosed && state != http.StateHijacked {
		return
	}
	listener, secure := s.Listener.(*gatewayTLSListener)
	peer, tlsConn := conn.(*tls.Conn)
	s.mu.Lock()
	if state == http.StateNew {
		s.open++
		if secure && tlsConn {
			if listener.peers == nil {
				// Accept crossed listener shutdown after the map was detached.
				s.mu.Unlock()
				_ = peer.NetConn().Close()
				return
			}
			listener.peers[peer] = struct{}{}
		}
	} else {
		s.open--
		if secure && tlsConn {
			delete(listener.peers, peer)
		}
		if s.open == 0 && s.empty != nil {
			close(s.empty)
			s.empty = nil
		}
	}
	s.mu.Unlock()
}

func (s *gatewayIngress) retire(ctx context.Context) error {
	if s.Listener == nil {
		return nil
	}
	if err := s.Close(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.open == 0 {
		s.mu.Unlock()
		return nil
	}
	if s.empty == nil {
		s.empty = make(chan struct{})
	}
	done := s.empty
	s.mu.Unlock()

	// HTTP/1 has no GOAWAY acknowledgment. Bound the final read window,
	// leaving at least three quarters of a short budget for active work.
	window := 250 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		window = min(window, time.Until(deadline)/4)
	}
	select {
	case <-done:
	case <-time.After(window):
	case <-ctx.Done():
	}
	return nil
}
