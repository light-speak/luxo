package readiness

import (
	"context"
	"errors"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/rpc"
)

func TestClientProbeHonorsCancellation(t *testing.T) {
	client := rpc.NewClient("unused")
	t.Cleanup(client.Close)
	probe := ClientProbe(client)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := probe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("client probe returned %v after cancellation", err)
	}
}
