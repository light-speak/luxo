package queue

import (
	"context"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// deliveryRenewal uses one scheduler per subscription, never one per task.
// Broker delivery remains at-least-once, including uncertain progress writes.
type deliveryRenewal struct {
	mu       sync.Mutex
	inline   [1]*renewedMessage
	buckets  []*renewedMessage
	size     int
	free     *renewedMessage
	invalid  int64
	interval time.Duration
	report   func(error)
}

type renewedMessage struct {
	jetstream.Msg
	owner    *deliveryRenewal
	ctx      context.Context
	cancel   context.CancelCauseFunc
	key      deliveryIdentity
	count    uint64
	finished bool
	waiting  bool
	batch    *batchMessages
	next     *renewedMessage
}

func newDeliveryRenewal(ackWait time.Duration, report func(error)) *deliveryRenewal {
	r := &deliveryRenewal{report: report, interval: max(ackWait/3, time.Nanosecond)}
	r.buckets = r.inline[:]
	return r
}

// Sequential stream numbers spread one batch across the index. Fold the
// batch number in as well for consumers receiving every Nth message.
// The complete key, including the timestamp, always determines equality.
func (r *deliveryRenewal) bucket(key deliveryIdentity) **renewedMessage {
	if len(r.buckets) == 1 {
		return &r.inline[0]
	}
	n := key.sequence
	if n == 0 {
		n = uint64(key.timestamp)
	}
	return &r.buckets[(n^(n/queuePrefetchLimit))%uint64(len(r.buckets))]
}

// Under mu, return the link to the delivery or the empty link for insertion.
// The same next pointer links idle envelopes only after they leave the index.
func (r *deliveryRenewal) find(key deliveryIdentity) **renewedMessage {
	link := r.bucket(key)
	for *link != nil && (*link).key != key {
		link = &(*link).next
	}
	return link
}

// Avoid a table allocation for a few in-flight messages. Grow directly to
// one prefetch window, then double only for larger worker pools.
func (r *deliveryRenewal) grow() {
	old := r.buckets
	r.buckets = make([]*renewedMessage, max(queuePrefetchLimit, len(old)*2))
	for i, entry := range old {
		old[i] = nil
		for entry != nil {
			slot := r.bucket(entry.key)
			next := entry.next
			entry.next = *slot
			*slot = entry
			entry = next
		}
	}
}

func (r *deliveryRenewal) hold(msg jetstream.Msg) *renewedMessage {
	return r.holdFor(msg, nil)
}

func (r *deliveryRenewal) holdFor(msg jetstream.Msg, batch *batchMessages) *renewedMessage {
	delivery, _ := readNATSDelivery(msg.Reply())
	key := delivery.identity
	r.mu.Lock()
	defer r.mu.Unlock()
	// Valid stream sequences start at one. Give malformed messages distinct
	// keys until the worker reports their metadata error and requests retry.
	if delivery.count == 0 {
		r.invalid++
		key.timestamp = r.invalid
	}
	// One renewal owns one stream and consumer. A local copy must not spend
	// another attempt while the original can still acknowledge this message.
	link := r.find(key)
	held := *link
	if held != nil && held.ctx.Err() == nil {
		if held.batch != nil {
			held.batch.retain(held, msg, delivery.count)
		}
		return nil
	}
	entry := r.free
	if entry == nil {
		entry = &renewedMessage{}
	} else {
		r.free = entry.next
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	*entry = renewedMessage{Msg: msg, owner: r, ctx: ctx, cancel: cancel,
		key: key, count: delivery.count, batch: batch}
	if held != nil {
		entry.next = held.next
		held.next = nil
	} else {
		r.size++
	}
	*link = entry
	// Avoid allocating a separate index for small concurrent bursts.
	if r.size > 8 && r.size > 2*len(r.buckets) {
		r.grow()
	}
	return entry
}

func (m *renewedMessage) release() {
	r := m.owner
	r.mu.Lock()
	cancel, batch := m.cancel, m.batch
	if batch != nil && batch.retries != nil && batch.handoff(m) {
		// Publish the replacement only after the old context is cancelled.
		cancel(nil)
		r.mu.Unlock()
		return
	}
	// A failed attempt can finish after a replacement already owns its key.
	link := r.find(m.key)
	if *link == m {
		*link = m.next
		r.size--
	}
	// Only the queue sees the envelope. Clear every reference before reusing
	// it. The batch and worker reservations bound this list per subscription.
	*m = renewedMessage{next: r.free}
	r.free = m
	if batch != nil {
		batch.slots--
		batch.wakePull()
	}
	r.mu.Unlock()
	if cancel != nil {
		cancel(nil)
	}
}

func (r *deliveryRenewal) handle(msg jetstream.Msg, handle func(context.Context, jetstream.Msg)) {
	entry, ok := msg.(*renewedMessage)
	if !ok {
		entry = r.hold(msg)
		if entry == nil {
			return
		}
	}
	defer entry.release()
	handle(entry.ctx, entry)
}

func (r *deliveryRenewal) run(done <-chan struct{}) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			r.renew()
		}
	}
}

func (r *deliveryRenewal) renew() { r.renewAndReport(r.report) }

func (r *deliveryRenewal) renewAndReport(report func(error)) {
	for _, err := range r.renewActive() {
		report(err)
	}
}

func (r *deliveryRenewal) renewActive() []error {
	var failures []error
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, first := range r.buckets {
		for entry := first; entry != nil; entry = entry.next {
			if err := entry.renew(); err != nil {
				failures = append(failures, err)
			}
			if entry.waiting {
				entry.batch.resume(entry)
			}
		}
	}
	return failures
}

func (m *renewedMessage) renew() error {
	if m.finished || m.ctx.Err() != nil {
		return nil
	}
	err := m.Msg.InProgress()
	if err != nil {
		m.cancel(err)
	}
	return err
}

// Give up ownership under the renewal lock. The worker may still need
// to clean up the envelope, but the attempt has already been cancelled.
func (m *renewedMessage) relinquish(cause error) {
	m.cancel(cause)
	m.cancel = nil
}

func (m *renewedMessage) Ack() error {
	m.owner.mu.Lock()
	defer m.owner.mu.Unlock()
	if err := context.Cause(m.ctx); err != nil {
		return err
	}
	m.finished = true
	err := m.Msg.Ack()
	if err != nil {
		// A failed write must not block broker recovery until release.
		m.relinquish(err)
	}
	return err
}

func (m *renewedMessage) NakWithDelay(delay time.Duration) error {
	return m.retry(delay, 0)
}

func (m *renewedMessage) retry(delay time.Duration, limit uint64) error {
	m.owner.mu.Lock()
	defer m.owner.mu.Unlock()
	if err := context.Cause(m.ctx); err != nil {
		return err
	}
	m.finished = true
	if m.count < limit && m.batch != nil && m.batch.deferRetry(m, delay) {
		return nil
	}
	err := m.Msg.NakWithDelay(delay)
	// A delayed retry or recovery after a failed write may arrive before
	// worker cleanup. Relinquish ownership under the admission lock.
	m.relinquish(err)
	return err
}

// Renewal continues during graceful shutdown until accepted handlers finish.
type renewingConsumer struct {
	consumeContext
	renewal *deliveryRenewal
	done    chan struct{}
}

func (c *renewingConsumer) Start(workers int) {
	go func() { c.renewal.run(c.consumeContext.Done()); close(c.done) }()
	c.consumeContext.Start(workers)
}

func (c *renewingConsumer) Done() <-chan struct{} { return c.done }
