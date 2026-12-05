package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"time"
)

type resourceObserverClock struct {
	Origin  time.Time
	Elapsed time.Duration // Monotonic time from origin through Finished.
}

func runResourceObserver(ctx context.Context, in io.Reader, out io.Writer) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("resource observer must run on the Linux Docker host")
	}
	client, err := resourceClient(ctx)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return serveResourceObservations(ctx, client, in, out)
}

func serveResourceObservations(ctx context.Context, client *http.Client, in io.Reader, out io.Writer) error {
	origin := time.Now()
	requests, replies := json.NewDecoder(in), json.NewEncoder(out)
	for ctx.Err() == nil {
		var names []string
		if err := requests.Decode(&names); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := validateResourceNames(names); err != nil {
			return err
		}
		observations := make([]resourceObservation, len(names))
		for i, name := range names {
			o := captureResource(ctx, client, name)
			o.ObserverClock = &resourceObserverClock{Origin: origin, Elapsed: o.Finished.Sub(origin)}
			observations[i] = o
		}
		if err := replies.Encode(observations); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func verifyResourceObservations(observations []resourceObservation, names []string) error {
	if len(observations) != len(names) {
		return fmt.Errorf("resource observer returned %d samples for %d containers", len(observations), len(names))
	}
	for i, o := range observations {
		if o.Container != names[i] {
			return fmt.Errorf("resource observer returned unexpected container %q", o.Container)
		}
		if o.Error != "" {
			return fmt.Errorf("%s: %s", o.Container, o.Error)
		}
		if err := o.Counters.validate(); err != nil {
			return fmt.Errorf("%s: %w", o.Container, err)
		}
		if err := verifyObserverClock(o); err != nil {
			return fmt.Errorf("%s: %w", o.Container, err)
		}
	}
	return nil
}

func verifyObserverClock(o resourceObservation) error {
	clock := o.ObserverClock
	if clock == nil || clock.Origin.IsZero() || clock.Elapsed < 0 || o.Started.Before(clock.Origin) || o.Finished.Before(o.Started) {
		return fmt.Errorf("invalid observer clock evidence")
	}
	if o.Counters.Read.Before(o.Started) || o.Counters.Read.After(o.Finished) {
		return fmt.Errorf("daemon read falls outside the observer request on the Linux clock")
	}
	// Report timestamps have no monotonic component after decoding JSON.
	if delta := o.Finished.Sub(clock.Origin) - clock.Elapsed; delta < -2*time.Millisecond || delta > 2*time.Millisecond {
		return fmt.Errorf("observer wall and monotonic clocks diverged by %s", delta)
	}
	return nil
}

type captureResourceBatch func([]string, *json.Encoder) error

func openResourceCapture(ctx context.Context, observer string, hostAnchor time.Time) (captureResourceBatch, func() error, error) {
	if observer != "" {
		return openExternalResourceCapture(ctx, observer, hostAnchor)
	}
	client, err := resourceClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	return func(names []string, output *json.Encoder) error {
		for _, name := range names {
			if err := output.Encode(captureResource(ctx, client, name)); err != nil {
				return err
			}
		}
		return nil
	}, func() error { client.CloseIdleConnections(); return nil }, nil
}

func openExternalResourceCapture(ctx context.Context, observer string, hostAnchor time.Time) (captureResourceBatch, func() error, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	cmd := exec.CommandContext(ctx, observer)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		in.Close()
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, err
	}
	requests, replies := json.NewEncoder(in), json.NewDecoder(out)
	unblock := context.AfterFunc(ctx, func() {
		_ = in.Close()
		_ = out.Close()
	})
	var origin time.Time
	capture := func(names []string, output *json.Encoder) error {
		return readResourceObservationBatch(requests, replies, names, output, &origin, hostAnchor)
	}
	stop := func() error {
		defer cancel()
		defer unblock()
		return errors.Join(in.Close(), cmd.Wait())
	}
	return capture, stop, nil
}

func readResourceObservationBatch(requests *json.Encoder, replies *json.Decoder, names []string, output *json.Encoder, origin *time.Time, hostAnchor time.Time) error {
	var hostWindow *hostRequestWindow
	if !hostAnchor.IsZero() {
		hostWindow = &hostRequestWindow{Started: time.Since(hostAnchor)}
	}
	if err := requests.Encode(names); err != nil {
		return fmt.Errorf("resource observer request: %w", err)
	}
	var observations []resourceObservation
	if err := replies.Decode(&observations); err != nil {
		return fmt.Errorf("resource observer reply: %w", err)
	}
	if hostWindow != nil {
		hostWindow.Finished = time.Since(hostAnchor)
	}
	for _, o := range observations {
		o.HostWindow = hostWindow
		if err := output.Encode(o); err != nil {
			return err
		}
	}
	if err := verifyResourceObservations(observations, names); err != nil {
		return err
	}
	for _, o := range observations {
		if origin.IsZero() {
			*origin = o.ObserverClock.Origin
		}
		if !o.ObserverClock.Origin.Equal(*origin) {
			return fmt.Errorf("resource observer changed its clock origin")
		}
	}
	return nil
}
