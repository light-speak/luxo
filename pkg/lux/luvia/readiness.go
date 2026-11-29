package luvia

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	readinessTimeout     = 750 * time.Millisecond
	readinessCachePeriod = time.Second
	maxReadinessChecks   = 8
)

type readinessLifecycle interface {
	http.Handler
	stop()
}

func newReadiness(checks []func(context.Context) error) readinessLifecycle {
	owned := make([]func(context.Context) error, 0, len(checks))
	for _, check := range checks {
		if check != nil {
			owned = append(owned, check)
		}
	}
	if len(owned) == 0 {
		return &statelessReadiness{}
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return &gatewayReadiness{lifetime: lifetime, cancel: cancel, checks: owned}
}

type statelessReadiness struct{ stopped atomic.Bool }

func (r *statelessReadiness) stop() { r.stopped.Store(true) }

func (r *statelessReadiness) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	respondReady(w, req, !r.stopped.Load())
}

type readinessCheckResult struct {
	done         chan struct{}
	probeContext context.Context
	ready        bool
}

// A batch owns the shared worker inputs in the pending result's allocation.
type readinessCheckBatch struct {
	result  readinessCheckResult
	workers sync.WaitGroup
	next    atomic.Int64
	cancel  context.CancelFunc
}

type gatewayReadiness struct {
	lifetime context.Context
	cancel   context.CancelFunc
	checks   []func(context.Context) error
	mu       sync.Mutex
	expires  time.Time
	ready    bool
	running  *readinessCheckResult
}

func (r *gatewayReadiness) stop() { r.cancel() }

func (r *gatewayReadiness) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	respondReady(w, req, r.check(req.Context()))
}

func respondReady(w http.ResponseWriter, req *http.Request, ready bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if ready {
		handleHealth(w, req)
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	w.Write([]byte(`{"status":"unavailable"}`))
}

func (r *gatewayReadiness) check(ctx context.Context) bool {
	if ctx.Err() != nil || r.lifetime.Err() != nil {
		return false
	}
	r.mu.Lock()
	if time.Now().Before(r.expires) {
		ready := r.ready
		r.mu.Unlock()
		return r.usableResult(ctx, ready)
	}
	pending := r.running
	if pending == nil {
		pending = r.startProbeLocked()
	}
	r.mu.Unlock()

	select {
	case <-pending.done:
	case <-pending.probeContext.Done():
	case <-ctx.Done():
		return false
	}
	// A normal completion closes done before cancelling the timeout context.
	// On timeout, leave the worker registered until it actually returns.
	select {
	case <-pending.done:
		return r.usableResult(ctx, pending.ready)
	default:
		return false
	}
}

// Cancellation can race with acquiring a cached or completed result.
func (r *gatewayReadiness) usableResult(ctx context.Context, ready bool) bool {
	return ready && ctx.Err() == nil && r.lifetime.Err() == nil
}

func (r *gatewayReadiness) startProbeLocked() *readinessCheckResult {
	probeContext, cancel := context.WithTimeout(r.lifetime, readinessTimeout)
	done := make(chan struct{})
	if len(r.checks) == 1 {
		pending := &readinessCheckResult{done: done, probeContext: probeContext}
		r.running = pending
		go r.refreshSingle(pending, cancel)
		return pending
	}
	batch := &readinessCheckBatch{
		result: readinessCheckResult{done: done, probeContext: probeContext},
		cancel: cancel,
	}
	r.running = &batch.result
	go r.refreshBatch(batch)
	return &batch.result
}

func (r *gatewayReadiness) refreshSingle(pending *readinessCheckResult, cancel context.CancelFunc) {
	defer cancel()
	ready := false
	defer func() { r.publishProbe(pending, ready) }()
	ctx := pending.probeContext
	ready = ctx.Err() == nil && runReadinessCheck(ctx, r.checks[0], cancel) == nil && ctx.Err() == nil
}

func (r *gatewayReadiness) refreshBatch(batch *readinessCheckBatch) {
	defer batch.cancel()
	ready := false
	defer func() { r.publishProbe(&batch.result, ready) }()
	ready = r.probeBatch(batch)
}

func (r *gatewayReadiness) publishProbe(pending *readinessCheckResult, ready bool) {
	r.mu.Lock()
	r.ready = ready
	r.expires = time.Now().Add(readinessCachePeriod)
	r.running = nil
	pending.ready = ready
	close(pending.done)
	r.mu.Unlock()
}

func (r *gatewayReadiness) probeBatch(batch *readinessCheckBatch) bool {
	ctx := batch.result.probeContext
	if ctx.Err() != nil {
		return false
	}
	workerContext, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	workers := min(len(r.checks), maxReadinessChecks)
	batch.next.Store(int64(workers))
	batch.workers.Add(workers)
	for index := range workers {
		go r.runReadinessWorker(batch, workerContext, cancel, index)
	}
	batch.workers.Wait()
	return workerContext.Err() == nil
}

func (r *gatewayReadiness) runReadinessWorker(
	batch *readinessCheckBatch,
	ctx context.Context,
	cancel context.CancelCauseFunc,
	index int,
) {
	defer batch.workers.Done()
	for index < len(r.checks) && ctx.Err() == nil {
		if err := runReadinessCheck(ctx, r.checks[index], batch.cancel); err != nil {
			cancel(err)
			return
		}
		if len(r.checks) <= maxReadinessChecks {
			return
		}
		index = int(batch.next.Add(1) - 1)
	}
}

var errReadinessCheckPanic = errors.New("readiness check panicked")

func runReadinessCheck(ctx context.Context, probe func(context.Context) error, cancel context.CancelFunc) (err error) {
	returned := false
	defer func() {
		if returned {
			return
		}
		if recover() != nil {
			err = errReadinessCheckPanic
			return
		}
		// Goexit runs defers without returning an error to the probe group.
		cancel()
	}()
	err = probe(ctx)
	returned = true
	return err
}
