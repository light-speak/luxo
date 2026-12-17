package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func reportRenewalFailure(err error) {
	fmt.Fprintf(os.Stderr, "queue: progress renewal failed; delivery may repeat: %v\n", err)
}

type progressMessage struct {
	*mockMsg
	progress    atomic.Int32
	progressErr error
}

func (m *progressMessage) InProgress() error { m.progress.Add(1); return m.progressErr }

// Call with the renewal lock held or after delivery has become quiescent.
func activeRenewalCount(r *deliveryRenewal) int {
	count := 0
	for _, first := range r.buckets {
		for entry := first; entry != nil; entry = entry.next {
			count++
		}
	}
	if r.size != count {
		return -1
	}
	return count
}

func TestDeliveryRenewalLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newDeliveryRenewal(30*time.Millisecond, reportRenewalFailure)
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() { r.run(stop); close(done) }()
		message := &progressMessage{mockMsg: &mockMsg{}}
		r.handle(message, func(ctx context.Context, msg jetstream.Msg) {
			time.Sleep(100 * time.Millisecond)
			if ctx.Err() != nil || message.progress.Load() < 2 {
				t.Fatal("task was not renewed", ctx.Err(), message.progress.Load())
			}
			if err := msg.Ack(); err != nil {
				t.Fatal(err)
			}
			count := message.progress.Load()
			time.Sleep(100 * time.Millisecond)
			if message.progress.Load() != count {
				t.Fatal("renewed acknowledged message")
			}
		})
		close(stop)
		<-done
		if activeRenewalCount(r) != 0 {
			t.Fatal("completed task retained")
		}
	})
}

func TestDeliveryRenewalFailureCancelsWithoutAcknowledging(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("progress unavailable")
		r := newDeliveryRenewal(30*time.Millisecond, reportRenewalFailure)
		stop, done := make(chan struct{}), make(chan struct{})
		go func() { r.run(stop); close(done) }()
		message := &progressMessage{mockMsg: &mockMsg{}, progressErr: failure}
		r.handle(message, func(ctx context.Context, msg jetstream.Msg) {
			<-ctx.Done()
			if !errors.Is(context.Cause(ctx), failure) {
				t.Fatal(context.Cause(ctx))
			}
			if msg.Ack() == nil || msg.NakWithDelay(time.Second) == nil {
				t.Fatal("lost renewal allowed final acknowledgement")
			}
		})
		close(stop)
		<-done
		if message.acked.Load() || message.naked.Load() {
			t.Fatal("failed lease acknowledged")
		}
	})
}

func TestSingleDeliveryRenewalDoesNotAllocateMap(t *testing.T) {
	r := newDeliveryRenewal(time.Second, reportRenewalFailure)
	message := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}}
	for range 2 {
		r.handle(message, func(_ context.Context, held jetstream.Msg) {
			if &r.buckets[0] != &r.inline[0] {
				t.Fatal("single delivery allocated a separate index")
			}
			if err := held.Ack(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeliveryRenewalKeepsTrackedDeliveryWhenFirstSlotClears(t *testing.T) {
	r := newDeliveryRenewal(time.Second, reportRenewalFailure)
	first := r.hold(&mockMsg{})
	failure := errors.New("progress unavailable")
	message := &progressMessage{
		mockMsg:     &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}},
		progressErr: failure,
	}
	held := r.hold(message)
	if activeRenewalCount(r) != 2 || held == nil {
		t.Fatal("distinct deliveries did not overlap")
	}
	first.release()
	if duplicate := r.hold(message); duplicate != nil {
		t.Fatal("an empty first slot bypassed the tracked delivery")
	}
	failures := r.renewActive()
	if len(failures) != 1 || !errors.Is(failures[0], failure) || !errors.Is(context.Cause(held.ctx), failure) {
		t.Fatal("overlapping delivery did not lose its lease", failures)
	}
	next := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 2}}
	replacement := r.hold(next)
	if replacement == nil {
		t.Fatal("replacement was rejected after lease loss")
	}
	held.release()
	if activeRenewalCount(r) != 1 || r.hold(next) != nil {
		t.Fatal("old release removed the replacement")
	}
	replacement.release()
	if activeRenewalCount(r) != 0 {
		t.Fatal("overlapping delivery remained tracked")
	}
}

func TestDeliveryRenewalAllowsReplacementAfterLeaseLoss(t *testing.T) {
	failure := errors.New("lease lost")
	r := newDeliveryRenewal(time.Second, func(error) {})
	first := r.hold(&progressMessage{mockMsg: &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}}, progressErr: failure})
	next := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 2}}
	r.handle(next, func(context.Context, jetstream.Msg) { t.Error("live delivery was replaced") })
	r.renew()
	if !errors.Is(context.Cause(first.ctx), failure) {
		t.Fatal("original delivery did not lose its lease")
	}
	replacement := r.hold(next)
	if replacement == nil || deliveryCount(replacement) != 2 {
		t.Fatal("replacement was rejected after lease loss")
	}
	first.release()
	if activeRenewalCount(r) != 1 || r.hold(next) != nil {
		t.Fatal("old delivery released the replacement")
	}
	if err := replacement.Ack(); err != nil {
		t.Fatal(err)
	}
	replacement.release()
	if !next.acked.Load() || activeRenewalCount(r) != 0 {
		t.Fatal("replacement did not finish cleanly")
	}
}

func TestDeliveryRenewalPreservesWideDeliveryCount(t *testing.T) {
	r := newDeliveryRenewal(time.Second, func(error) {})
	for _, want := range []uint64{uint64(^uint32(0)) - 1, uint64(^uint32(0)), uint64(^uint32(0)) + 1, ^uint64(0)} {
		message := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: want}}
		r.handle(message, func(_ context.Context, held jetstream.Msg) {
			if got := deliveryCount(held); got != want {
				t.Fatalf("held delivery count = %d, want %d", got, want)
			}
		})
	}
}

func TestLostRenewalDoesNotTriggerDeadLetter(t *testing.T) {
	for _, mode := range []string{"success", "error", "goexit"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := newMockJSClient()
				cfg := testConfig()
				cfg.MaxRetries = 1
				q := newTestNATSQueue(client, cfg)
				r := newDeliveryRenewal(30*time.Millisecond, reportRenewalFailure)
				stop, stopped := make(chan struct{}), make(chan struct{})
				go func() { r.run(stop); close(stopped) }()
				message := &progressMessage{mockMsg: &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}}, progressErr: errors.New("renewal failed")}
				done := make(chan struct{})
				go func() {
					defer close(done)
					r.handle(message, func(ctx context.Context, msg jetstream.Msg) {
						q.handleDelivery(ctx, "tasks", func(ctx context.Context, _ []byte) error {
							<-ctx.Done()
							if mode == "goexit" {
								runtime.Goexit()
							}
							if mode == "error" {
								return errors.New("cancelled work")
							}
							return nil
						}, msg)
					})
				}()
				<-done
				close(stop)
				<-stopped
				if len(client.published) != 0 || message.acked.Load() || message.naked.Load() {
					t.Fatal("lost renewal must leave delivery for broker recovery")
				}
				if activeRenewalCount(r) != 0 {
					t.Fatal("abnormal handler retained")
				}
			})
		})
	}
}

func TestDeliveryRenewalContinuesWhileConsumerDrains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		messages := newTestMessages()
		message := &progressMessage{mockMsg: &mockMsg{}}
		messages.results <- iteratorResult{message: message}
		r := newDeliveryRenewal(30*time.Millisecond, reportRenewalFailure)
		entered, release := make(chan struct{}), make(chan struct{})
		inner := newMessageConsumer(messages, func(msg jetstream.Msg) {
			r.handle(msg, func(ctx context.Context, held jetstream.Msg) {
				close(entered)
				<-release
				if err := held.Ack(); err != nil {
					t.Error(err)
				}
			})
		}, reportRenewalFailure)
		c := &renewingConsumer{consumeContext: inner, renewal: r, done: make(chan struct{})}
		c.Start(1)
		<-entered
		c.Stop()
		time.Sleep(100 * time.Millisecond)
		if message.progress.Load() < 2 {
			t.Fatal("shutdown stopped renewal before handler finished")
		}
		select {
		case <-c.Done():
			t.Fatal("consumer reported completion early")
		default:
		}
		close(release)
		<-c.Done()
		if !message.acked.Load() || activeRenewalCount(r) != 0 {
			t.Fatal("drain did not finalize accepted task")
		}
	})
}

func TestRenewalErrorReportingDoesNotBlockOtherAcknowledgements(t *testing.T) {
	r := newDeliveryRenewal(time.Second, reportRenewalFailure)
	failed := r.hold(&progressMessage{mockMsg: &mockMsg{}, progressErr: errors.New("offline")})
	healthy := r.hold(&progressMessage{mockMsg: &mockMsg{}})
	defer failed.release()
	defer healthy.release()
	reporting, releaseReport, reported := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { r.renewAndReport(func(error) { close(reporting); <-releaseReport }); close(reported) }()
	<-reporting
	acknowledged := make(chan error, 1)
	go func() { acknowledged <- healthy.Ack() }()
	var blocked bool
	select {
	case err := <-acknowledged:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(time.Second):
		blocked = true
	}
	close(releaseReport)
	<-reported
	if blocked {
		<-acknowledged
		t.Fatal("blocked error reporting held the delivery lock")
	}
}

func TestRenewalFailureDuringDrain(t *testing.T) {
	for _, workers := range []int{1, 4} {
		for _, mode := range []string{"success", "error", "goexit"} {
			t.Run(fmt.Sprintf("workers%d/%s", workers, mode), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { testRenewalFailureDuringDrain(t, workers, mode) })
			})
		}
	}
}

func testRenewalFailureDuringDrain(t *testing.T, workers int, mode string) {
	t.Helper()
	client := newMockJSClient()
	cfg := testConfig()
	cfg.MaxRetries = 1
	q := newTestNATSQueue(client, cfg)
	failure := errors.New("renewal failed during drain")
	message := &progressMessage{mockMsg: &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}}, progressErr: failure}
	messages := newTestMessages()
	messages.results <- iteratorResult{message: message}
	renewal := newDeliveryRenewal(30*time.Millisecond, func(error) {})
	entered := make(chan struct{})
	inner := newMessageConsumer(messages, func(msg jetstream.Msg) {
		renewal.handle(msg, func(ctx context.Context, held jetstream.Msg) {
			q.handleDelivery(ctx, "tasks", func(ctx context.Context, _ []byte) error {
				close(entered)
				<-ctx.Done()
				if !errors.Is(context.Cause(ctx), failure) {
					t.Error("lost cancellation cause", context.Cause(ctx))
				}
				if mode == "goexit" {
					runtime.Goexit()
				}
				if mode == "error" {
					return errors.New("handler noticed cancellation")
				}
				return nil
			}, held)
		})
	}, func(error) {})
	consumer := &renewingConsumer{consumeContext: inner, renewal: renewal, done: make(chan struct{})}
	consumer.Start(workers)
	<-entered
	consumer.Stop()
	<-consumer.Done()
	if message.progress.Load() != 1 {
		t.Fatal("renewal did not stop after failure", message.progress.Load())
	}
	if message.acked.Load() || message.naked.Load() || len(client.published) != 0 {
		t.Fatal("lost delivery was acknowledged or transferred")
	}
	if activeRenewalCount(renewal) != 0 {
		t.Fatal("completed drain retained delivery")
	}
	if inner.parallel != nil && len(inner.parallel.slots) != 0 {
		t.Fatal("worker slot leaked")
	}
	time.Sleep(100 * time.Millisecond)
	if message.progress.Load() != 1 {
		t.Fatal("renewal continued after completion")
	}
}

func TestDeliveryRenewalAdmissionBeforeWorkerCleanup(t *testing.T) {
	failure := errors.New("acknowledgement write failed")
	for _, tc := range []struct {
		name string
		nak  bool
		err  error
	}{
		{"ack", false, nil}, {"failed-ack", false, failure},
		{"nak", true, nil}, {"failed-nak", true, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDeliveryRenewal(time.Second, reportRenewalFailure)
			m := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}, ackErr: tc.err, nakErr: tc.err}
			for _, overlap := range []bool{false, true} {
				if overlap {
					extra := r.hold(&mockMsg{})
					defer extra.release()
				}
				first := r.hold(m)
				cancel, calls := first.cancel, 0
				first.cancel = func(cause error) {
					calls++
					cancel(cause)
				}
				var err error
				if tc.nak {
					err = first.NakWithDelay(time.Millisecond)
				} else {
					err = first.Ack()
				}
				if err != tc.err {
					t.Fatalf("write error = %v, want %v", err, tc.err)
				}
				second := r.hold(&mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 2}})
				retry := tc.nak || tc.err != nil
				if (second != nil) != retry {
					t.Fatalf("overlap=%t: admitted delivery before release = %t, want %t", overlap, second != nil, retry)
				}
				if tc.err != nil && context.Cause(first.ctx) != tc.err {
					t.Fatal("lost the acknowledgement failure")
				}
				first.release()
				if calls != 1 {
					t.Fatalf("cancelled a single attempt %d times", calls)
				}
				if retry {
					if dup := r.hold(m); dup != nil {
						dup.release()
						t.Error("old release removed the retry")
					}
					second.release()
				}
			}
		})
	}
}

// Only internal envelopes can be reused. Handlers may retain their own context.
func TestRenewalRecycleClearsReferencesAndKeepsAttemptContextsSeparate(t *testing.T) {
	r := newDeliveryRenewal(time.Second, reportRenewalFailure)
	held := r.hold(&mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}})
	old := held.ctx
	batch := &batchMessages{slots: 1}
	held.batch = batch
	if err := held.Ack(); err != nil {
		t.Fatal(err)
	}
	held.release()
	if batch.slots != 0 || old.Err() != context.Canceled {
		t.Fatal("delivery resources retained")
	}
	if r.free != held || held.Msg != nil || held.owner != nil || held.ctx != nil || held.cancel != nil || held.batch != nil || held.next != nil {
		t.Fatal("idle entry still holds a task reference")
	}
	retry := r.hold(&mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 2}})
	defer retry.release()
	if retry != held || retry.ctx == old || retry.ctx.Err() != nil || retry.finished || retry.batch != nil || deliveryCount(retry) != 2 {
		t.Fatal("attempt state crossed a delivery boundary")
	}
}

func TestDeliveryRenewalInitialBatchAllocations(t *testing.T) {
	const size = queuePrefetchLimit
	var batch [size]deliveryBenchmarkMessage
	var held [size]*renewedMessage
	for i := range batch {
		batch[i].reply = fmt.Sprintf("$JS.ACK.stream.consumer.1.%d.%d.123456789.0", i+1, i+1)
	}
	n := testing.AllocsPerRun(10, func() {
		r := newDeliveryRenewal(time.Second, reportRenewalFailure)
		for i := range batch {
			held[i] = r.hold(&batch[i])
		}
		for _, m := range held {
			m.release()
		}
	})
	// One envelope, context and cancel function per message. The renewal and
	// its entire prefetch index need at most two more allocations.
	if n > 3*size+2 {
		t.Fatalf("first batch allocated %.0f objects, want at most %d", n, 3*size+2)
	}
}

func TestDeliveryRenewalCollidingSequences(t *testing.T) {
	const size = 2*queuePrefetchLimit + 1
	r := newDeliveryRenewal(time.Second, reportRenewalFailure)
	var batch [size]deliveryBenchmarkMessage
	var held [size]*renewedMessage
	for i := range batch {
		// Exercise a sparse stream and two messages from distinct stream
		// lifetimes with the same sequence but different timestamps.
		seq := 1 + max(i-1, 0)*queuePrefetchLimit
		batch[i].reply = fmt.Sprintf("$JS.ACK.stream.consumer.1.%d.1.%d.0", seq, 123456789+i)
		held[i] = r.hold(&batch[i])
		if held[i] == nil {
			t.Fatalf("distinct delivery %d rejected", i)
		}
	}
	for i := range batch {
		if r.hold(&batch[i]) != nil {
			t.Fatalf("duplicate %d admitted", i)
		}
	}
	for _, i := range []int{0, size / 2, size - 1} {
		old := held[i]
		old.cancel(context.Canceled)
		held[i] = r.hold(&batch[i])
		if held[i] == nil {
			t.Fatalf("replacement %d rejected", i)
		}
		old.release()
		if r.hold(&batch[i]) != nil {
			t.Fatalf("replacement %d lost", i)
		}
	}
	for i := range held {
		held[(i*2)%size].release()
	}
	if n := activeRenewalCount(r); n != 0 {
		t.Fatal("leaked active messages", n)
	}
}
