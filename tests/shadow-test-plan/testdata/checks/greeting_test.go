package checks

import (
	"testing"

	"example.com/luxo-shadow/internal/expectations"
)

func TestGreeting(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		const name = "Ada"
		check(t, `{"$api":"greeting","name":"`+name+`"}`, expectations.Greeting(name))
	})
}
