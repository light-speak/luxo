//go:build !http2legacy

package transport

import "errors"

func newIndependentH2Server() (Server, error) {
	return nil, errors.New("independent HTTP/2 experiment requires -tags=http2legacy; no silent fallback")
}
