//go:build !http2legacy

package transport

import "testing"

func TestIndependentEngineRequiresExplicitBuild(t *testing.T) {
	if _, err := NewServer("luxo-h2-engine"); err == nil {
		t.Fatal("independent engine silently fell back to standard library")
	}
}
