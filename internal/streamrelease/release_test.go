package streamrelease

import (
	"context"
	"net"
	"testing"
)

type testRelease func(bool) func()

func (release testRelease) StreamReleaseCallback(managed bool) func() { return release(managed) }

func TestReleaseBindsTransportAndCancellationParent(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls []bool
	closeSource := testRelease(func(managed bool) func() {
		return func() { calls = append(calls, managed) }
	})

	native := New(parent, new(net.TCPConn), closeSource)
	wrapped := New(parent, nil, closeSource)
	if !native.HasManagedParent(parent) || native.HasManagedParent(t.Context()) || wrapped.HasManagedParent(parent) {
		t.Fatal("release accepted an unrelated parent or transport")
	}
	native.Callback()()
	wrapped.Callback()()
	callback, direct := native.CallbackFor(parent, true)
	callback()
	if !direct || len(calls) != 3 || calls[0] || calls[1] || !calls[2] {
		t.Fatalf("managed release calls=%v, direct=%v", calls, direct)
	}
}

func TestZeroReleaseHasNoCallback(t *testing.T) {
	var release Release
	if callback := release.Callback(); callback != nil {
		t.Fatal("zero release returned a callback")
	}
	if callback, direct := release.CallbackFor(t.Context(), true); callback != nil || direct {
		t.Fatal("zero release accepted managed cleanup")
	}
}
