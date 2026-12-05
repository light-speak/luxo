//go:build http2legacy

package transport

import (
	"net/http"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

// Experimental upstream engine integration, not a new Luxo HTTP/2 implementation.
// Flow control, cancellation and header parsing stay in the existing engine.
func newIndependentH2Server() (Server, error) {
	router, err := newLuxoRouter()
	if err != nil {
		return nil, err
	}
	s := &http.Server{Handler: h2c.NewHandler(router, &http2.Server{})}
	return readBufferedServer{s, 8 << 10}, nil
}
