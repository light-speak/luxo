package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"luxo-benchmark/internal/generated"
)

const reserveProbeID = 3

var reserveReply = []byte("reserved unary response")

type reserveProbe struct {
	ready, release chan struct{}
}

func registerReserveProbe(router *api.Router) (*reserveProbe, error) {
	const name = "benchmarkReserve"
	if err := generated.RegisterProbe(router.Schema, &schema.API{ID: reserveProbeID, Name: name, ReturnType: "Bytes"}); err != nil {
		return nil, err
	}
	if err := router.Registry.Register(name, reserveProbeID); err != nil {
		return nil, err
	}
	if err := router.Registry.RegisterParams(name, nil); err != nil {
		return nil, err
	}
	probe := &reserveProbe{ready: make(chan struct{}), release: make(chan struct{})}
	router.Handle(name, probe.handle)
	return probe, nil
}

func (p *reserveProbe) handle(ctx context.Context, req *api.Request) error {
	select {
	case p.ready <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-p.release:
		encoder := codec.NewEncoder(req.Buf.B)
		encoder.WriteBytes(reserveReply)
		req.Buf.B = encoder.Bytes()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fixture) reservedCall(ctx context.Context) error {
	body, err := f.client.CallWithMaskContext(ctx, "", reserveProbeID, nil, nil)
	if err != nil {
		return err
	}
	decoder := codec.NewDecoder(body)
	reply := decoder.ReadBytes()
	if err := decoder.Finish(); err != nil {
		return err
	}
	if !bytes.Equal(reply, reserveReply) {
		return errors.New("reserved unary response changed")
	}
	return nil
}

func (f *fixture) checkReservedCalls(ctx context.Context, streams *streamGroup, count int) (capacityCheck, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, count)
	for range count {
		go func() { done <- f.reservedCall(probeCtx) }()
	}

	var check capacityCheck
	err := f.reserve.wait(probeCtx, count, &check)
	if err == nil {
		check, err = streams.checkCapacityAndRecovery(probeCtx, ctx, check)
	} else {
		cancel()
	}
	close(f.reserve.release)
	for range count {
		if callErr := <-done; callErr != nil {
			err = errors.Join(err, fmt.Errorf("reserved unary call: %w", callErr))
		} else {
			check.UnaryVerified++
		}
	}
	return check, err
}

func (p *reserveProbe) wait(ctx context.Context, count int, check *capacityCheck) error {
	for range count {
		select {
		case <-p.ready:
			check.UnaryHeld++
		case <-ctx.Done():
			return fmt.Errorf("wait for reserved unary calls: %w", ctx.Err())
		}
	}
	return nil
}
