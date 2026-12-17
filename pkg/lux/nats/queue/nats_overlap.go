package queue

import (
	"bytes"
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// The broker has already counted these deliveries. Keep one payload for
// consecutive copies of an active stream message. Never infer a delivery
// across a gap or after restart. All transitions hold the renewal lock.
type overlap struct {
	message jetstream.Msg
	through uint64
	due     time.Time
}

func (b *batchMessages) retain(m *renewedMessage, msg jetstream.Msg, count uint64) {
	next := b.retries[m]
	if m.finished && next.due.IsZero() || count != max(m.count, next.through)+1 || b.ctx.Err() != nil {
		return
	}
	if b.retries == nil {
		b.retries = make(map[*renewedMessage]overlap)
	}
	next.message = msg
	next.through = count
	b.retries[m] = next
}

// A failed handler can use a delivery already received. Do not also NAK:
// doing both would make another worker eligible during the backoff.
func (b *batchMessages) deferRetry(m *renewedMessage, delay time.Duration) bool {
	next := b.retries[m]
	if next.message == nil || b.ctx.Err() != nil {
		return false
	}
	next.due = time.Now().Add(delay)
	b.retries[m] = next
	return true
}

// Move the reservation only when the previous handler has unwound. Its
// payload may have been mutated, so use the second delivery's own bytes.
func (b *batchMessages) handoff(m *renewedMessage) bool {
	next, ok := b.retries[m]
	if !ok {
		return false
	}
	if next.due.IsZero() || b.ctx.Err() != nil {
		delete(b.retries, m)
		return false
	}
	m.count++
	m.Msg = next.message
	if m.count < next.through {
		m.Msg = sharedRetry{next.message}
	} else {
		next.message = nil
	}
	m.ctx, m.cancel = context.WithCancelCause(context.Background())
	m.finished = false
	m.waiting = true
	b.retries[m] = next
	b.waiting++
	b.wakePull()
	return true
}

// A handler may retain or modify its input. Copy only when a later
// delivery still needs the same payload, outside the renewal lock.
type sharedRetry struct{ jetstream.Msg }

func (m sharedRetry) Data() []byte { return bytes.Clone(m.Msg.Data()) }

// A waiting retry still owns its slot. This send always fits, even if a
// pull has reserved all remaining capacity. The same lock protects close.
func (b *batchMessages) resume(m *renewedMessage) {
	next := b.retries[m]
	if m.ctx.Err() == nil && time.Now().Before(next.due) {
		return
	}
	if next.message == nil {
		delete(b.retries, m)
	} else {
		next.due = time.Time{}
		b.retries[m] = next
	}
	b.waiting--
	m.waiting = false
	b.jobs <- m
}
