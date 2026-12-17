package queue

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func overlappingTask(key, count int) *deliveryBenchmarkMessage {
	msg := &deliveryBenchmarkMessage{reply: fmt.Sprintf("$JS.ACK.tasks.worker.%d.%d.%d.123456789.0", count, key, count)}
	msg.data = []byte("retry")
	return msg
}

func overlapBatch(workers int) *batchMessages {
	r := newDeliveryRenewal(30*time.Millisecond, reportRenewalFailure)
	b := &newBatchConsumer(nil, r, nil).messages
	b.initialize(workers)
	return b
}

func admitOverlap(t *testing.T, b *batchMessages, first, second jetstream.Msg) *renewedMessage {
	t.Helper()
	b.slots++
	m := b.renewal.holdFor(first, b)
	if m == nil || b.renewal.holdFor(second, b) != nil {
		t.Fatal("duplicate admitted as another job")
	}
	return m
}

func checkOverlapReleased(t *testing.T, b *batchMessages) {
	t.Helper()
	if b.waiting != 0 || b.slots != 0 || len(b.jobs) != 0 || len(b.retries) != 0 || activeRenewalCount(b.renewal) != 0 {
		t.Fatalf("retained waiting=%d slots=%d jobs=%d overlaps=%d active=%d", b.waiting, b.slots, len(b.jobs), len(b.retries), activeRenewalCount(b.renewal))
	}
}

func TestConsecutiveOverlapsKeepRealAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := overlapBatch(1)
		defer b.discardWaiting()
		client := newMockJSClient()
		q := newTestNATSQueue(client, Config{MaxRetries: 5, RetryDelay: 20 * time.Millisecond})
		defer q.Close()
		first, second := overlappingTask(1, 1), overlappingTask(1, 2)
		m := admitOverlap(t, b, first, second)
		for _, count := range []int{2, 3, 3} {
			if b.renewal.holdFor(overlappingTask(1, count), b) != nil {
				t.Fatal("unexpected admission")
			}
		}
		last := overlappingTask(1, 5)
		for attempt := 1; attempt <= 5; attempt++ {
			if deliveryCount(m) != uint64(attempt) {
				t.Fatal("incorrect delivery number", m.count)
			}
			prior := m.ctx
			b.renewal.handle(m, func(ctx context.Context, msg jetstream.Msg) {
				q.handleDelivery(ctx, "tasks", func(ctx context.Context, payload []byte) error {
					if ctx.Err() != nil || string(payload) != "retry" {
						t.Fatal("attempt reused context or modified data")
					}
					payload[0] = '!'
					if attempt == 5 {
						return nil
					}
					return errAlwaysFail
				}, msg)
				if attempt == 1 && b.renewal.holdFor(overlappingTask(1, 4), b) != nil {
					t.Fatal("duplicate before cleanup")
				}
			})
			if prior.Err() == nil {
				t.Fatal("prior context still open")
			}
			if attempt == 5 {
				break
			}
			if attempt == 1 && b.renewal.holdFor(last, b) != nil {
				t.Fatal("duplicate admitted during delay")
			}
			if b.waiting != 1 || len(b.retries) != 1 || b.slots != 1 {
				t.Fatal("missing retry or extra slot", attempt)
			}
			time.Sleep(q.retryDelay(uint64(attempt)) - time.Nanosecond)
			b.renewal.renew()
			if len(b.jobs) != 0 {
				t.Fatal("retried before backoff")
			}
			time.Sleep(time.Nanosecond)
			b.renewal.renew()
			if len(b.jobs) != 1 {
				t.Fatal("missing retry after backoff")
			}
			m = (<-b.jobs).(*renewedMessage)
		}
		if first.naked.Load() || first.acked.Load() || second.naked.Load() || !last.acked.Load() || len(client.published) != 0 {
			t.Fatal("wrong acknowledgement or dead letter")
		}
		checkOverlapReleased(t, b)
	})
}

func TestDelayedOverlapDoesNotBlockAnotherPull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := overlapBatch(1)
		first := admitOverlap(t, b, overlappingTask(1, 1), overlappingTask(1, 2))
		other := admitOverlap(t, b, overlappingTask(2, 1), overlappingTask(2, 2))
		reserved := make(chan int, 1)
		go func() { reserved <- b.reserveBatch() }()
		synctest.Wait()
		if len(reserved) != 0 {
			t.Fatal("ordinary pull failed to wait for capacity")
		}
		if err := first.retry(time.Minute, 2); err != nil {
			t.Fatal(err)
		}
		first.release()
		synctest.Wait()
		if len(reserved) != 1 || <-reserved != queuePullBatch-1 {
			t.Fatal("delayed task starved the intake")
		}
		b.source = fetchBatchFunc(func(count int) (jetstream.MessageBatch, error) {
			if count != queuePullBatch-1 {
				t.Fatal("pull exceeded capacity")
			}
			return nil, errAlwaysFail
		})
		if err := b.fetchBatch(queuePullBatch - 1); !errors.Is(err, errAlwaysFail) {
			t.Fatal(err)
		}
		if err := other.retry(time.Minute, 2); err != nil {
			t.Fatal(err)
		}
		other.release()
		if b.slots != 2 || b.waiting != 2 {
			t.Fatal("reservations lost during pull")
		}
		b.discardWaiting()
		b.renewal.renew()
		checkOverlapReleased(t, b)
	})
}

func TestOverlapLeaseLossAndShutdown(t *testing.T) {
	for _, mode := range []string{"renewal", "stop", "drain", "success", "gap", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			b := overlapBatch(1)
			q := newTestNATSQueue(newMockJSClient(), Config{MaxRetries: 2, RetryDelay: time.Hour})
			defer q.Close()
			first := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}}
			next := &progressMessage{mockMsg: &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 2}}}
			if mode == "gap" {
				next.meta.NumDelivered = 3
			}
			m := admitOverlap(t, b, first, next)
			switch mode {
			case "success":
				if err := m.Ack(); err != nil {
					t.Fatal(err)
				}
				if b.renewal.holdFor(next, b) != nil {
					t.Fatal("copy admitted after ack")
				}
			case "exhausted":
				q.cfg.MaxRetries = 1
				q.failedDelivery(m.ctx, "tasks", m, m.count)
			default:
				if mode == "stop" {
					b.Stop()
				}
				q.failedDelivery(m.ctx, "tasks", m, m.count)
				if mode == "drain" {
					b.Stop()
				}
			}
			m.release()
			if mode == "renewal" {
				next.progressErr = errAlwaysFail
				failed := b.renewal.renewActive()
				if len(failed) != 1 || !errors.Is(failed[0], errAlwaysFail) || len(b.jobs) != 1 {
					t.Fatal("lost lease did not release retry", failed)
				}
				b.renewal.handle(<-b.jobs, func(ctx context.Context, msg jetstream.Msg) {
					q.handleDelivery(ctx, "tasks", func(context.Context, []byte) error { t.Fatal("lost attempt ran"); return nil }, msg)
				})
			}
			if first.naked.Load() != (mode == "stop" || mode == "gap") || first.acked.Load() != (mode == "success" || mode == "exhausted") || next.naked.Load() || next.acked.Load() {
				t.Fatal("invalid terminal write")
			}
			b.discardWaiting()
			checkOverlapReleased(t, b)
		})
	}
}

func TestOverlapGoexitKeepsBackoffAndBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := overlapBatch(1)
		defer b.discardWaiting()
		client := newMockJSClient()
		q := newTestNATSQueue(client, Config{MaxRetries: 2, RetryDelay: time.Second})
		defer q.Close()
		first, second := overlappingTask(1, 1), overlappingTask(1, 2)
		m := admitOverlap(t, b, first, second)
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.renewal.handle(m, func(ctx context.Context, msg jetstream.Msg) {
				q.handleDelivery(ctx, "tasks", func(context.Context, []byte) error { runtime.Goexit(); return nil }, msg)
			})
		}()
		<-done
		if b.waiting != 1 || first.naked.Load() {
			t.Fatal("lost or duplicated retry")
		}
		time.Sleep(time.Second)
		b.renewal.renew()
		b.renewal.handle(<-b.jobs, func(ctx context.Context, msg jetstream.Msg) {
			q.handleDelivery(ctx, "tasks", func(context.Context, []byte) error { return errAlwaysFail }, msg)
		})
		if !second.acked.Load() || len(client.published) != 1 || client.published[0].subject != "tasks.dlq" {
			t.Fatal("retry exhausted without dead letter")
		}
		checkOverlapReleased(t, b)
	})
}
