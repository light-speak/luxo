package peer

import "testing"

func TestGreeting(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		t.Log("shadow peer ran")
	})
}

func TestStatus(t *testing.T) {}
