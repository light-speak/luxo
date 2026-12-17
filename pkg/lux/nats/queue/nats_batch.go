package queue

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	queuePullBatch     = 128
	queuePrefetchLimit = 128
)

type batchFetcher interface {
	Fetch(int, ...jetstream.FetchOpt) (jetstream.MessageBatch, error)
}

// Reserve capacity before pulling. Received messages enter renewal
// immediately, including queued work; no untracked broker prefetch is retained.
type batchMessages struct {
	source  batchFetcher
	renewal *deliveryRenewal
	ctx     context.Context
	cancel  context.CancelFunc
	jobs    chan jetstream.Msg
	wake    chan struct{}
	// One puller reserves slots. The renewal lock protects all fields
	// below, including slot transfers to delayed deliveries.
	slots   int
	blocked bool
	retries map[*renewedMessage]overlap
	waiting int
}

type batchConsumer struct {
	messageConsumer
	messages batchMessages
	done     chan struct{}
}

func newBatchConsumer(source batchFetcher, renewal *deliveryRenewal, handler jetstream.MessageHandler) *batchConsumer {
	ctx, cancel := context.WithCancel(context.Background())
	c := &batchConsumer{
		messages: batchMessages{source: source, renewal: renewal, ctx: ctx, cancel: cancel},
		done:     make(chan struct{}),
	}
	c.messageConsumer.init(&c.messages, handler, renewal.report)
	return c
}

func (b *batchMessages) initialize(workers int) {
	// Keep the prefetch bound independent from pull batch tuning.
	b.wake = make(chan struct{}, 1)
	b.jobs = make(chan jetstream.Msg, queuePrefetchLimit+workers)
}

func (c *batchConsumer) Start(workers int) {
	c.messages.initialize(workers)
	c.messageConsumer.Start(workers)
	go func() {
		c.messages.run()
		<-c.messageConsumer.Done()
		close(c.done)
	}()
}
func (c *batchConsumer) Done() <-chan struct{} { return c.done }

func (b *batchMessages) Next(...jetstream.NextOpt) (jetstream.Msg, error) {
	select {
	case <-b.ctx.Done():
		return nil, jetstream.ErrMsgIteratorClosed
	case msg, ok := <-b.jobs:
		if !ok {
			return nil, jetstream.ErrMsgIteratorClosed
		}
		return msg, nil
	}
}
func (b *batchMessages) Stop()  { b.cancel() }
func (b *batchMessages) Drain() { b.Stop() }

func (b *batchMessages) run() {
	defer b.discardWaiting()
	for {
		count := b.reserveBatch()
		if count == 0 {
			return
		}
		err := b.fetchBatch(count)
		if err != nil && b.ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
			b.renewal.report(queueDiagnostic{operation: "batch pull failed; retrying", cause: err})
			select {
			case <-b.ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
}

// Reserve the entire pull in one step. A retry in backoff can keep a
// full batch from fitting even when all workers are idle.
func (b *batchMessages) reserveBatch() int {
	for {
		b.renewal.mu.Lock()
		if b.ctx.Err() != nil {
			b.renewal.mu.Unlock()
			return 0
		}
		n := b.pullSize()
		if n > 0 {
			b.slots += n
			b.renewal.mu.Unlock()
			return n
		}
		b.blocked = true
		b.renewal.mu.Unlock()
		select {
		case <-b.wake:
		case <-b.ctx.Done():
			return 0
		}
	}
}

func (b *batchMessages) pullSize() int {
	n := min(queuePullBatch, cap(b.jobs)-b.slots)
	if n < queuePullBatch && b.waiting == 0 {
		return 0
	}
	return n
}

// Only one pull can be asleep. Reset blocked before publishing its
// single wakeup so releases never block while holding the renewal lock.
func (b *batchMessages) wakePull() {
	if b.blocked && b.pullSize() > 0 {
		b.blocked = false
		b.wake <- struct{}{}
	}
}

func (b *batchMessages) fetchBatch(count int) error {
	received := 0
	defer func() { b.releaseSlots(count - received) }()
	// Use the client default long pull expiry; shutdown still cancels immediately.
	// A short per-batch deadline repeatedly recreates subscriptions while idle.
	batch, err := b.source.Fetch(count, jetstream.FetchContext(b.ctx))
	if err != nil {
		return err
	}
	for msg := range batch.Messages() {
		received++
		if b.ctx.Err() != nil {
			b.releaseSlots(1)
			continue
		}
		held := b.renewal.holdFor(msg, b)
		if held == nil {
			b.releaseSlots(1)
			continue
		}
		b.jobs <- held // Every queued item already owns a reserved capacity slot.
	}
	return batch.Error()
}

func (b *batchMessages) releaseSlots(count int) {
	if count == 0 {
		return
	}
	b.renewal.mu.Lock()
	b.slots -= count
	b.wakePull()
	b.renewal.mu.Unlock()
}

func (b *batchMessages) discardWaiting() {
	b.Stop()
	b.renewal.mu.Lock()
	for m := range b.retries {
		if m.waiting {
			m.cancel(context.Canceled)
			b.resume(m)
		}
	}
	close(b.jobs)
	b.renewal.mu.Unlock()
	for msg := range b.jobs {
		msg.(*renewedMessage).release()
	}
}
