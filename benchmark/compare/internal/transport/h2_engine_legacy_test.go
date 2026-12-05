//go:build http2legacy

package transport

import "testing"

func TestIndependentEngineConfigured(t *testing.T) {
	s, err := NewServer("luxo-h2-engine")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b, ok := s.(readBufferedServer)
	if !ok || b.size != 8<<10 {
		t.Fatal("independent engine missing bounded reader")
	}
}
