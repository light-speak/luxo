package queue

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// These local lifecycles exclude timers, broker I/O and contention. The control
// lacks renewal/cancellation protection and is not functionally equivalent.
func BenchmarkDeliveryRenewalLifecycle(b *testing.B) {
	for _, tracked := range []bool{false, true} {
		name := "unprotected"
		if tracked {
			name = "tracked"
		}
		b.Run(name, func(b *testing.B) {
			renewal := newDeliveryRenewal(time.Second, reportRenewalFailure)
			message := &mockMsg{}
			calls := 0
			handle := func(_ context.Context, msg jetstream.Msg) {
				calls++
				if err := msg.Ack(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if tracked {
					renewal.handle(message, handle)
				} else {
					handle(context.Background(), message)
				}
			}
			if calls != b.N || activeRenewalCount(renewal) != 0 {
				b.Fatal("incomplete lifecycle")
			}
		})
	}
}

type deliveryBenchmarkMessage struct {
	mockMsg
	reply string
}

func (m *deliveryBenchmarkMessage) Reply() string { return m.reply }

// Include admission, routing and release with immutable JetStream replies.
// Other queued tasks stay live, as they do while a batch is being processed.
func BenchmarkNATSDeliveryOwnership(b *testing.B) {
	for _, queued := range []int{0, 1, queuePrefetchLimit} {
		for _, protocol := range []string{"v1", "v2"} {
			b.Run(fmt.Sprintf("%s/queued_%d", protocol, queued), func(b *testing.B) {
				r := newDeliveryRenewal(time.Second, reportRenewalFailure)
				prefix := "$JS.ACK."
				if protocol == "v2" {
					prefix += "domain.account."
				}
				prefix += "luxo_q_tasks.luxo_q_tasks_worker.1."
				for i := 1; i <= queued; i++ {
					msg := &deliveryBenchmarkMessage{reply: fmt.Sprintf("%s%d.%d.1800000000123456789.0", prefix, i, i)}
					defer r.hold(msg).release()
				}
				q := newTestNATSQueue(newMockJSClient(), DefaultConfig())
				b.Cleanup(func() { q.Close() })
				calls := 0
				handler := func(context.Context, []byte) error { calls++; return nil }
				route := func(ctx context.Context, msg jetstream.Msg) { q.handleDelivery(ctx, "tasks", handler, msg) }
				msg := &deliveryBenchmarkMessage{reply: prefix + "1000001.1234567.1800000000123456789.0"}
				b.ReportAllocs()
				for b.Loop() {
					r.handle(msg, route)
				}
				if calls != b.N || !msg.acked.Load() || msg.naked.Load() {
					b.Fatal("incomplete delivery")
				}
			})
		}
	}
}

// Exercise the actual intake and release path without network I/O.
func BenchmarkNATSBatchAdmission(b *testing.B) {
	for _, size := range []int{1, queuePullBatch} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			messages := make([]deliveryBenchmarkMessage, size)
			for i := range messages {
				messages[i].reply = fmt.Sprintf("$JS.ACK.tasks.worker.1.%d.%d.123456789.0", i+1, i+1)
			}
			source := fetchBatchFunc(func(int) (jetstream.MessageBatch, error) {
				ch := make(chan jetstream.Msg, size)
				for i := range messages {
					ch <- &messages[i]
				}
				close(ch)
				return &readyBatch{messages: ch}, nil
			})
			r := newDeliveryRenewal(time.Second, reportRenewalFailure)
			batch := &newBatchConsumer(source, r, nil).messages
			batch.initialize(4)
			defer batch.discardWaiting()
			b.ReportAllocs()
			for b.Loop() {
				if batch.reserveBatch() != queuePullBatch || batch.fetchBatch(queuePullBatch) != nil || len(batch.jobs) != size {
					b.Fatal("incomplete pull")
				}
				for range size {
					(<-batch.jobs).(*renewedMessage).release()
				}
			}
		})
	}
}

func BenchmarkNATSBatchConstruction(b *testing.B) {
	r := newDeliveryRenewal(time.Second, reportRenewalFailure)
	b.ReportAllocs()
	for b.Loop() {
		consumer := newBatchConsumer(nil, r, nil)
		consumer.messages.initialize(4)
		consumer.messages.Stop()
	}
}
