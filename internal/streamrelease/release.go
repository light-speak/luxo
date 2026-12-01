// Package streamrelease carries the original dependencies of an owned RPC
// subscription across the API and RPC package boundary.
package streamrelease

import (
	"context"
	"net"
)

// Source binds the close method only after its caller determines the mode.
type Source interface {
	StreamReleaseCallback(managed bool) func()
}

// Release is minted by RPC after it has opened a subscription. Only a concrete
// native TCP transport carries a parent identity for synchronous cleanup.
type Release struct {
	source       Source
	nativeParent context.Context
}

func New(parent context.Context, tcp *net.TCPConn, source Source) Release {
	if tcp == nil {
		parent = nil
	}
	return Release{source: source, nativeParent: parent}
}

func (r Release) Callback() func() {
	return r.callback(false)
}

// CallbackFor chooses managed cleanup only for the exact WebSocket parent.
func (r Release) CallbackFor(parent context.Context, managedWS bool) (func(), bool) {
	if managedWS && r.HasManagedParent(parent) {
		return r.callback(true), true
	}
	return r.Callback(), false
}

func (r Release) callback(managed bool) func() {
	if r.source == nil {
		return nil
	}
	return r.source.StreamReleaseCallback(managed)
}

// HasManagedParent is called with a context constructed by the WS server.
// An exact identity match excludes custom Context methods and stop hooks.
func (r Release) HasManagedParent(parent context.Context) bool {
	return r.nativeParent != nil && r.nativeParent == parent
}
