package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"luxo-benchmark/internal/load"
)

var streamPayload = bytes.Repeat([]byte{0x6c, 0x75, 0x78, 0x6f}, 32)

type timingWindow struct {
	start, end atomic.Int64
}

type streamSamples struct {
	count     int
	histogram load.Histogram
	err       error
}

type lease struct {
	sub    *rpc.Subscription
	cancel context.CancelFunc
	done   chan streamSamples
}

type streamGroup struct {
	origin         time.Time
	client         *rpc.Client
	window         *timingWindow
	leases         []*lease
	expectMessages bool
}

func (g *streamGroup) fill(ctx context.Context, count int) error {
	for i := 0; i < count; i++ {
		entry, err := g.open(ctx)
		if err != nil {
			return fmt.Errorf("lease stream %d: %w", i+1, err)
		}
		g.leases = append(g.leases, entry)
	}
	return nil
}

func (g *streamGroup) open(ctx context.Context) (entry *lease, err error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer func() {
		if entry == nil {
			cancel()
		}
	}()
	sub, err := g.client.SubscribeContext(streamCtx, "", watchID, nil, nil)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case frame, ok := <-sub.Messages():
		if !ok {
			sub.Close()
			return nil, fmt.Errorf("stream ended before its first message: %v", sub.Err())
		}
		if _, err := readFrame(frame, 0, streamPayload); err != nil {
			sub.Close()
			return nil, err
		}
	case <-ctx.Done():
		sub.Close()
		return nil, ctx.Err()
	case <-timer.C:
		sub.Close()
		return nil, errors.New("stream did not send its first message")
	}
	entry = &lease{sub: sub, cancel: cancel, done: make(chan streamSamples, 1)}
	go func() { entry.done <- g.collect(entry) }()
	return entry, nil
}

func (g *streamGroup) collect(entry *lease) (samples streamSamples) {
	sequence := uint64(1)
	for frame := range entry.sub.Messages() {
		received := time.Since(g.origin)
		sent, err := readFrame(frame, sequence, streamPayload)
		if err == nil && (sent < 0 || sent > received) {
			err = errors.New("stream message has an invalid monotonic timestamp")
		}
		if err != nil {
			entry.sub.Close()
			samples.err = err
			return samples
		}
		sequence++
		start, end := g.window.start.Load(), g.window.end.Load()
		if start != 0 && int64(received) >= start && (end == 0 || int64(received) <= end) {
			samples.histogram.Record(received - sent)
			samples.count++
		}
	}
	switch err := entry.sub.Err(); {
	case errors.Is(err, context.Canceled):
		// The local release cancels the subscription.
	case err == nil:
		samples.err = errors.New("stream ended before it was released")
	default:
		samples.err = fmt.Errorf("stream ended before it was released: %w", err)
	}
	return samples
}

func (g *streamGroup) checkCapacityAndRecovery(probeCtx, streamCtx context.Context, check capacityCheck) (capacityCheck, error) {
	var histogram load.Histogram
	for i := 0; i < rejectionProbes; i++ {
		started := time.Now()
		extra, err := g.client.SubscribeContext(probeCtx, "", watchID, nil, nil)
		elapsed := time.Since(started)
		if extra != nil {
			extra.Close()
		}
		if extra != nil || !errors.Is(err, rpc.ErrPoolExhausted) {
			return check, fmt.Errorf("stream above its quota returned %v", err)
		}
		histogram.Record(elapsed)
	}
	check.Rejected = summarize(&histogram, rejectionProbes)
	first := g.leases[0]
	g.leases[0] = nil
	started := time.Now()
	first.stop()
	if samples := <-first.done; samples.err != nil {
		return check, samples.err
	}
	if !errors.Is(first.sub.Err(), context.Canceled) {
		return check, fmt.Errorf("cancelled stream ended with %v", first.sub.Err())
	}
	check.CancellationNs = time.Since(started).Nanoseconds()
	replacement, err := g.open(streamCtx)
	if err != nil {
		return check, fmt.Errorf("reopen stream after releasing its slot: %w", err)
	}
	g.leases[0] = replacement
	check.ReopenNs = time.Since(started).Nanoseconds()
	return check, nil
}

func (g *streamGroup) close() (latency, error) {
	for _, entry := range g.leases {
		if entry != nil {
			entry.stop()
		}
	}
	var histogram load.Histogram
	var count int
	var err error
	for i, entry := range g.leases {
		if entry != nil {
			samples := <-entry.done
			count += samples.count
			histogram.Merge(&samples.histogram)
			err = errors.Join(err, samples.err)
			if end := g.window.end.Load(); g.expectMessages && end != 0 && samples.count == 0 {
				width := time.Duration(end - g.window.start.Load())
				err = errors.Join(err, fmt.Errorf("active stream %d delivered no timed messages in %s", i+1, width))
			}
		}
	}
	return summarize(&histogram, count), err
}

func (entry *lease) stop() {
	entry.cancel()
}

func encodeFrame(sequence uint64, at time.Duration, payload []byte) []byte {
	const header = 16
	wire := codec.AppendVarint(make([]byte, 0, header+10+len(payload)), uint64(header+len(payload)))
	wire = binary.LittleEndian.AppendUint64(wire, sequence)
	wire = binary.LittleEndian.AppendUint64(wire, uint64(at))
	return append(wire, payload...)
}

func readFrame(wire []byte, sequence uint64, payload []byte) (time.Duration, error) {
	decoder := codec.NewDecoder(wire)
	frame := decoder.ReadBytes()
	if err := decoder.Finish(); err != nil {
		return 0, err
	}
	if len(frame) != 16+len(payload) || binary.LittleEndian.Uint64(frame) != sequence ||
		!bytes.Equal(frame[16:], payload) {
		return 0, fmt.Errorf("stream message %d changed sequence or payload", sequence)
	}
	return time.Duration(binary.LittleEndian.Uint64(frame[8:])), nil
}
