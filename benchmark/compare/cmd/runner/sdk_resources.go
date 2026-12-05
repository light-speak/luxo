package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// This read-only sampler shares the existing container counters and clock evidence.
// It does not start containers or certify the SDK measurement interval.
func runSDKResourceCapture(ctx context.Context, names string, duration time.Duration, out io.Writer) error {
	if duration <= 0 || duration > 10*time.Minute {
		return fmt.Errorf("resource duration must be in (0,10m]")
	}
	client, err := resourceClient(ctx)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	return captureSDKResources(ctx, client, strings.Split(names, ","), out, 3*time.Second)
}

func captureSDKResources(ctx context.Context, client *http.Client, names []string, out io.Writer, interval time.Duration) error {
	if len(names) == 0 || interval <= 0 {
		return fmt.Errorf("containers and positive sampling interval required")
	}
	if err := validateResourceNames(names); err != nil {
		return err
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	encoder := json.NewEncoder(out)
	for {
		if ctx.Err() != nil {
			return nil
		}
		for _, name := range names {
			observation := captureResource(ctx, client, name)
			// Shutdown can interrupt an in-flight Docker request. It is not a failed sample.
			if ctx.Err() != nil {
				return nil
			}
			if err := encoder.Encode(observation); err != nil {
				return err
			}
			if observation.Error != "" {
				return errors.New(observation.Error)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func validateResourceNames(names []string) error {
	if len(names) == 0 {
		return errors.New("containers required")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if strings.TrimSpace(name) != name || name == "" || seen[name] {
			return fmt.Errorf("invalid or duplicate container name")
		}
		seen[name] = true
	}
	return nil
}

func captureSDKResourceSnapshot(ctx context.Context, client *http.Client, names []string, out io.Writer) error {
	if err := validateResourceNames(names); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		observation := captureResource(ctx, client, name)
		if err := encoder.Encode(observation); err != nil {
			return err
		}
		if observation.Error != "" {
			return errors.New(observation.Error)
		}
	}
	return nil
}

func runSDKResourceSnapshot(ctx context.Context, names string, out io.Writer) error {
	client, err := resourceClient(ctx)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return captureSDKResourceSnapshot(ctx, client, strings.Split(names, ","), out)
}
