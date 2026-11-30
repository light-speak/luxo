// Package readiness binds LRPC clients to the platform idle socket check.
package readiness

import (
	"context"

	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/rpc/internal/idleprobe"
)

// ClientProbe returns a readiness check for an upstream LRPC client.
func ClientProbe(client *rpc.Client) func(context.Context) error {
	return func(ctx context.Context) error {
		return rpc.CheckClientReady(ctx, client, idleprobe.SocketIdle)
	}
}
