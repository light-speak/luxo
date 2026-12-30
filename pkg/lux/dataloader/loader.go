package dataloader

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/light-speak/luxo/internal/panicerror"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

// ErrNonUniqueRelation rejects multiple rows for a single-object relation.
var ErrNonUniqueRelation = errors.New("dataloader: multiple rows for single relation")

var errNilBatchFunction = errors.New("dataloader: batch function is nil")
var errBatchInterrupted = errors.New("dataloader: batch callback terminated before returning")

// BatchFn is the function that fetches data in batch.
// keys: all collected keys in this batch.
// fields: merged recursive selection requested by this batch. The selection is
// immutable request metadata and must not be modified by the batch function.
// Returns a map from key to result.
type BatchFn[K comparable, V any] func(ctx context.Context, keys []K, fields []*selection.Field) (map[K]V, error)

// Loader batches and deduplicates Load calls within a configurable time window.
// Thread-safe — multiple goroutines can call Load concurrently.
type Loader[K comparable, V any] struct {
	batchFn     BatchFn[K, V]
	wait        time.Duration
	maxBatch    int
	bySelection bool

	mu      sync.Mutex
	batches map[batchContextKey]*batch[K, V]
}

type batchContextKey struct {
	scope *Scope
	done  <-chan struct{}
}

// Config configures a Loader.
type Config struct {
	Wait     time.Duration // batch window (default 1ms)
	MaxBatch int           // max keys per batch (default 100, 0 = unlimited)
}

// DefaultConfig returns the default Loader configuration.
func DefaultConfig() Config {
	return Config{
		Wait:     1 * time.Millisecond,
		MaxBatch: 100,
	}
}

// New creates a Loader with the given batch function and config.
func New[K comparable, V any](fn BatchFn[K, V], cfg Config) *Loader[K, V] {
	if cfg.Wait <= 0 {
		cfg.Wait = 1 * time.Millisecond
	}
	return &Loader[K, V]{
		batchFn:  fn,
		wait:     cfg.Wait,
		maxBatch: cfg.MaxBatch,
	}
}

// NewBySelection groups only equivalent selections in the same callback.
// Use it when resolving a requested field can fail for a key that did not
// request it. Groups share the batch window, request limit and cancellation.
func NewBySelection[K comparable, V any](fn BatchFn[K, V], cfg Config) *Loader[K, V] {
	loader := New(fn, cfg)
	loader.bySelection = true
	return loader
}

// Load adds a key + fields to the current batch and waits for the result.
// Pass an immutable selection tree. A batch can borrow its slices and fields
// until its callback completes, even if cancellation makes Load return early.
// Batched loads stop waiting on caller cancellation. MaxBatch=1 executes inline;
// its callback must honor the supplied context before the call can return.
func (l *Loader[K, V]) Load(ctx context.Context, key K, fields []*selection.Field) (V, error) {
	scope, err := scopeForContext(ctx)
	if err != nil {
		var zero V
		return zero, err
	}
	if l.maxBatch == 1 {
		return l.loadImmediate(contextForScope(ctx, scope), key, fields)
	}
	if scope == nil {
		var zero V
		return zero, ErrMissingScope
	}
	return l.loadBatched(ctx, scope, key, fields)
}

func (l *Loader[K, V]) loadBatched(ctx context.Context, requestScope *Scope, key K, fields []*selection.Field) (V, error) {
	l.mu.Lock()

	scope := batchContextKey{scope: requestScope, done: ctx.Done()}
	b := l.batches[scope]
	if b == nil {
		if l.batches == nil {
			l.batches = make(map[batchContextKey]*batch[K, V])
		}
		b = newBatch[K, V](contextForScope(ctx, requestScope))
		l.batches[scope] = b
		b.run = func() { l.flushBatch(scope, b) }
		b.timer = time.AfterFunc(l.wait, b.run)
	}
	group, index := b.enqueue(key, fields, l.bySelection)

	if l.maxBatch > 0 && b.size() >= l.maxBatch {
		delete(l.batches, scope)
		l.mu.Unlock()
		// Reuse the captured callback instead of allocating a new goroutine closure.
		b.timer.Stop()
		go b.run()
	} else {
		l.mu.Unlock()
	}

	// Wait for result or context cancellation
	select {
	case <-group.done:
		if group.err != nil {
			var zero V
			return zero, group.err
		}
		return group.requests[index].value, nil
	case <-ctx.Done():
		var zero V
		err := ctx.Err()
		l.cancelBatch(scope, b, err)
		return zero, err
	}
}

// Single-key mode skips batch state and executes inline so transactions wait
// for their backend call to finish before completing.
func (l *Loader[K, V]) loadImmediate(ctx context.Context, key K, fields []*selection.Field) (V, error) {
	dispatchCtx, cancel := batchReadContext(ctx)
	defer cancel()
	results, err := l.invokeBatchForCaller(ctx, dispatchCtx, []K{key}, fields)
	if err != nil {
		var zero V
		return zero, err
	}
	return results[key], nil
}

// LoadAll loads multiple keys immediately — bypasses batch window.
// Used by LIST handlers where all keys are known upfront.
// Zero wait, direct dispatch.
// Every dispatched read has the same 30-second cap as single-key batching;
// an earlier caller deadline is retained. Callbacks must honor the context.
func (l *Loader[K, V]) LoadAll(ctx context.Context, keys []K, fields []*selection.Field) (map[K]V, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	scope, err := scopeForContext(ctx)
	if err != nil {
		return nil, err
	}
	caller := contextForScope(ctx, scope)
	dispatchCtx, cancel := batchReadContext(caller)
	defer cancel()
	return l.invokeBatchForCaller(caller, dispatchCtx, keys, fields)
}

func batchReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 30*time.Second)
}

// The caller owns dispatchCtx and cancels it after consuming/snapshotting values.
func (l *Loader[K, V]) invokeBatchForCaller(ctx, dispatchCtx context.Context, keys []K, fields []*selection.Field) (map[K]V, error) {
	results, err := l.invokeBatch(dispatchCtx, keys, fields)
	// Custom cancellation registration may notify a derived timer asynchronously.
	// The caller's own cancellation must still prevent a successful return.
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	return results, err
}

// Keep panic values opaque unless they are plain strings; their methods may exit.
func (l *Loader[K, V]) invokeBatch(ctx context.Context, keys []K, fields []*selection.Field) (results map[K]V, err error) {
	if l.batchFn == nil {
		return nil, errNilBatchFunction
	}
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	defer func() {
		if value := recover(); value != nil {
			results, err = nil, panicerror.New("dataloader callback panic: ", value)
		}
	}()
	results, err = l.batchFn(ctx, keys, fields)
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	return results, err
}

// A queued batch shares one request scope and cancellation channel. Dispatch removes its slot
// before invoking user code, so cancellation never completes an active batch.
func (l *Loader[K, V]) cancelBatch(scope batchContextKey, b *batch[K, V], err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.batches[scope] != b {
		return
	}
	delete(l.batches, scope)
	b.claimed = true
	b.timer.Stop()
	for group := b; group != nil; group = group.next {
		group.complete(nil, err)
	}
}

// flushBatch may race with the timer after a full window has already been
// detached. Claim the window under mu, without touching its replacement.
func (l *Loader[K, V]) flushBatch(scope batchContextKey, b *batch[K, V]) {
	l.mu.Lock()
	if b.claimed {
		l.mu.Unlock()
		return
	}
	b.claimed = true
	if l.batches[scope] == b {
		delete(l.batches, scope)
	}
	l.mu.Unlock()

	b.timer.Stop()
	// Each group has independent values and errors. Start siblings before
	// invoking the first callback, which may block or call runtime.Goexit.
	for group := b.next; group != nil; group = group.next {
		go l.fetchGroup(group)
	}
	l.fetchGroup(b)
}

func (l *Loader[K, V]) fetchGroup(b *batch[K, V]) {
	keys := b.keys()
	fields := b.mergedSelection()
	ctx, cancel := batchReadContext(b.ctx)
	defer cancel()
	var results map[K]V
	err := errBatchInterrupted
	// Goexit bypasses ordinary returns but must still release every waiter.
	defer func() { b.complete(results, err) }()
	results, err = l.invokeBatchForCaller(b.ctx, ctx, keys, fields)
}

func (b *batch[K, V]) complete(results map[K]V, err error) {
	b.err = err
	if err == nil {
		// Snapshot values in caller order before waking waiters.
		for i := range b.requests {
			request := &b.requests[i]
			request.value = results[request.key]
		}
	}
	close(b.done)
}

type loadRequest[K comparable, V any] struct {
	key   K
	value V
}

// batch collects load requests within a window.
type batch[K comparable, V any] struct {
	ctx        context.Context
	timer      *time.Timer
	run        func()
	next       *batch[K, V]
	requests   []loadRequest[K, V]
	done       chan struct{}
	err        error
	fields     []*selection.Field
	selectsAll bool
	claimed    bool // Loader.mu protects the head against late timers and cancellation.
}

func newBatch[K comparable, V any](ctx context.Context) *batch[K, V] {
	return &batch[K, V]{
		ctx: ctx,
	}
}

// Keep a single allocation for the usual one-selection window. Only the
// head owns a timer and dispatch state. A new shape needs its own waiters.
func (b *batch[K, V]) enqueue(key K, fields []*selection.Field, bySelection bool) (*batch[K, V], int) {
	if bySelection {
		for len(b.requests) > 0 {
			if sameSelection(b.fields, fields) {
				return b, b.appendRequest(key)
			}
			if b.next == nil {
				b.next = newBatch[K, V](b.ctx)
			}
			b = b.next
		}
	}
	return b, b.add(key, fields)
}

func (b *batch[K, V]) appendRequest(key K) int {
	index := len(b.requests)
	b.requests = append(b.requests, loadRequest[K, V]{key: key})
	return index
}

func (b *batch[K, V]) add(key K, fields []*selection.Field) int {
	index := b.appendRequest(key)
	if index == 0 {
		b.done = make(chan struct{})
		b.selectsAll = fields == nil
		if fields != nil {
			b.fields = fields
		}
	} else if !b.selectsAll {
		if fields == nil {
			b.selectsAll = true
			b.fields = nil
		} else if !sameSelection(b.fields, fields) {
			b.fields = selection.MergeReadOnly(b.fields, fields)
		}
	}
	return index
}

func sameSelection(left, right []*selection.Field) bool {
	if !sameSelectionShape(left, right) {
		return false
	}
	if len(left) == 0 || &left[0] == &right[0] {
		return true
	}
	// Bound work per sibling. Independent shallow selections stay linear
	// in the root width and do not need a graph comparison table.
	const shallowWidth = 16
	for i, field := range left {
		other := right[i]
		match, nested := compareSelectionField(field, other)
		if !match {
			return false
		}
		if !nested {
			continue
		}
		if len(field.Children) > shallowWidth {
			return sameSelectionGraph(left, right)
		}
		for j, child := range field.Children {
			match, nested := compareSelectionField(child, other.Children[j])
			if !match {
				return false
			}
			if nested {
				return sameSelectionGraph(left, right)
			}
		}
	}
	return true
}

func sameSelectionShape(left, right []*selection.Field) bool {
	return len(left) == len(right) && (len(left) != 0 || (left == nil) == (right == nil))
}

// Nil children select all fields. An explicit empty child slice selects none.
func compareSelectionField(left, right *selection.Field) (match, nested bool) {
	if left == right {
		return true, false
	}
	if left == nil || right == nil || left.Name != right.Name || !sameSelectionShape(left.Children, right.Children) {
		return false, false
	}
	return true, len(left.Children) != 0 && &left.Children[0] != &right.Children[0]
}

func sameSelectionGraph(left, right []*selection.Field) bool {
	comparison := selectionComparison{remaining: 16}
	return comparison.equal(left, right)
}

type selectionPair struct {
	left, right **selection.Field
	size        int
}

type selectionComparison struct {
	last      selectionPair
	memo      map[selectionPair]struct{}
	remaining int
}

// equal compares distinct, nonempty slices of the same length.
func (comparison *selectionComparison) equal(left, right []*selection.Field) bool {
	// Parallel relations commonly have the same child selection. Keep the
	// last result inline and only allocate a journal for larger comparisons.
	key := selectionPair{left: &left[0], right: &right[0], size: len(left)}
	if key == comparison.last {
		return true
	}
	if comparison.memo != nil {
		if _, equal := comparison.memo[key]; equal {
			return true
		}
	} else if comparison.remaining == 0 {
		comparison.memo = make(map[selectionPair]struct{})
	} else {
		comparison.remaining--
	}

	for i, field := range left {
		other := right[i]
		match, nested := compareSelectionField(field, other)
		if !match || nested && !comparison.equal(field.Children, other.Children) {
			return false
		}
	}
	comparison.last = key
	if comparison.memo != nil {
		comparison.memo[key] = struct{}{}
	}
	return true
}

func (b *batch[K, V]) size() int {
	size := len(b.requests)
	for group := b.next; group != nil; group = group.next {
		size += len(group.requests)
	}
	return size
}

func (b *batch[K, V]) keys() []K {
	seen := make(map[K]bool, len(b.requests))
	var keys []K
	for i := range b.requests {
		key := b.requests[i].key
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys
}

func (b *batch[K, V]) mergedSelection() []*selection.Field {
	if b.selectsAll || len(b.requests) == 0 {
		return nil
	}
	return b.fields
}
