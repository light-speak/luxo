//go:build !race

package api

import (
	"context"
	"testing"
)

// The race runtime deliberately drops pooled JSON decoder state. Test the
// allocation budget in regular builds and validate the same calls in both.
func TestForwardListAllocations(t *testing.T) {
	for _, kind := range forwardListKinds {
		t.Run(kind, func(t *testing.T) {
			rt := forwardFixture(t, kind, func(context.Context, ForwardRequest) error { return nil })
			body := collectionWire(kind, 128)
			var req Request
			if n := testing.AllocsPerRun(50, func() {
				if err := rt.parseUnaryBinary(body, &req); err != nil {
					t.Fatal(err)
				}
			}); n != 0 {
				t.Fatalf("forwarding allocated %g times", n)
			}
		})
	}
}
