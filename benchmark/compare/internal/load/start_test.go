package load

import (
	"context"
	"testing"
)

func TestWaitStart(t *testing.T) {
	if err := WaitStart(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if err := WaitStart(context.Background(), "start_test.go"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitStart(ctx, "nonexistent-start-marker"); err == nil {
		t.Fatal("ignored cancellation")
	}
}
