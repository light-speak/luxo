package load

import (
	"context"
	"fmt"
	"os"
	"time"
)

// WaitStart keeps warming and measurement behind the external resource coordinator.
func WaitStart(ctx context.Context, path string) error {
	if path == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("coordinator did not start measurement: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
