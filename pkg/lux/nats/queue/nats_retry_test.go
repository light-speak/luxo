package queue

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestNATSGoexitDeliveryUsesFailurePath(t *testing.T) {
	client := newMockJSClient()
	q := newTestNATSQueue(client, testConfig())
	defer q.Close()
	if err := q.Subscribe("tasks", func(context.Context, []byte) error {
		runtime.Goexit()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	message := &mockMsg{data: []byte("accepted"), meta: &jetstream.MsgMetadata{NumDelivered: 1}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.streams["luxo_q_tasks"].consumer.handler(message)
	}()
	<-done
	if message.acked.Load() || !message.naked.Load() || message.nakDelay <= 0 {
		t.Fatalf("abnormal exit skipped retry: ack=%v nak=%v delay=%v", message.acked.Load(), message.naked.Load(), message.nakDelay)
	}
}

func TestNATSExhaustedTaskRetriesOnlyTransfer(t *testing.T) {
	for _, failure := range []string{"create", "publish"} {
		t.Run(failure, func(t *testing.T) {
			client := newMockJSClient()
			q := newTestNATSQueue(client, testConfig())
			defer q.Close()
			calls := 0
			if err := q.Subscribe("tasks", func(context.Context, []byte) error { calls++; return errAlwaysFail }); err != nil {
				t.Fatal(err)
			}
			consumer := client.streams["luxo_q_tasks"].consumer
			if failure == "create" {
				client.createStreamErr = errAlwaysFail
			} else {
				client.publishErr = errAlwaysFail
			}
			for delivery := uint64(q.cfg.MaxRetries); delivery < uint64(q.cfg.MaxRetries)+3; delivery++ {
				msg := &mockMsg{data: []byte("retained"), meta: &jetstream.MsgMetadata{NumDelivered: delivery}}
				consumer.handler(msg)
				if msg.acked.Load() || !msg.naked.Load() || msg.nakDelay <= 0 || msg.nakDelay > time.Minute {
					t.Fatalf("transfer failure was not delayed: %+v", msg)
				}
			}
			client.createStreamErr = nil
			client.publishErr = nil
			msg := &mockMsg{data: []byte("retained"), meta: &jetstream.MsgMetadata{NumDelivered: uint64(q.cfg.MaxRetries) + 3}}
			consumer.handler(msg)
			if !msg.acked.Load() || msg.naked.Load() {
				t.Fatal("successful transfer not acknowledged")
			}
			if calls != 1 {
				t.Fatalf("exhausted business handler ran %d times", calls)
			}
			if len(client.published) != 1 || client.published[0].subject != "tasks.dlq" || string(client.published[0].payload) != "retained" {
				t.Fatal(client.published)
			}
		})
	}
}

func TestNATSInvalidDeliveryMetadataDoesNotRunHandler(t *testing.T) {
	for _, meta := range []*jetstream.MsgMetadata{nil, {}, {NumDelivered: 0}} {
		client := newMockJSClient()
		q := newTestNATSQueue(client, testConfig())
		t.Cleanup(func() { q.Close() })
		if err := q.Subscribe("tasks", func(context.Context, []byte) error { t.Error("untrusted delivery ran business handler"); return nil }); err != nil {
			t.Fatal(err)
		}
		msg := &mockMsg{meta: meta}
		client.streams["luxo_q_tasks"].consumer.handler(msg)
		if msg.acked.Load() || !msg.naked.Load() || msg.nakDelay <= 0 {
			t.Fatal("invalid metadata must retain original")
		}
	}
}

func TestNATSDeliveryConfigurationAndRetryBound(t *testing.T) {
	for _, attempts := range []int{1, 3, 1000} {
		t.Run(fmt.Sprint(attempts), func(t *testing.T) {
			client := newMockJSClient()
			q := newTestNATSQueue(client, Config{MaxRetries: attempts, RetryDelay: time.Second})
			defer q.Close()
			if err := q.Subscribe("tasks", func(context.Context, []byte) error { return errAlwaysFail }); err != nil {
				t.Fatal(err)
			}
			stream := client.streams["luxo_q_tasks"]
			if stream.config.MaxDeliver != -1 {
				t.Fatal("transfer retries must not exhaust broker delivery", stream.config.MaxDeliver)
			}
			if len(stream.config.BackOff) > 64 {
				t.Fatal("unbounded backoff allocation", len(stream.config.BackOff))
			}
			for _, delay := range stream.config.BackOff {
				if delay <= 0 || delay > time.Minute {
					t.Fatal("invalid backoff", delay)
				}
			}
			client.publishErr = errAlwaysFail
			msg := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: ^uint64(0)}}
			stream.consumer.handler(msg)
			if msg.acked.Load() || msg.nakDelay != time.Minute {
				t.Fatal("overflowing retry was not capped", msg.nakDelay)
			}
		})
	}
}

func TestNATSBusinessFailureUsesDelayedNak(t *testing.T) {
	client := newMockJSClient()
	q := newTestNATSQueue(client, Config{MaxRetries: 4, RetryDelay: time.Second})
	defer q.Close()
	if err := q.Subscribe("tasks", func(context.Context, []byte) error { return errAlwaysFail }); err != nil {
		t.Fatal(err)
	}
	for delivery, want := range map[uint64]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second} {
		msg := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: delivery}}
		client.streams["luxo_q_tasks"].consumer.handler(msg)
		if msg.acked.Load() || msg.nakDelay != want {
			t.Fatal(delivery, msg.nakDelay, want)
		}
	}
}

func TestNATSAcknowledgementFailureDoesNotDropTask(t *testing.T) {
	for _, success := range []bool{false, true} {
		client := newMockJSClient()
		q := newTestNATSQueue(client, testConfig())
		t.Cleanup(func() { q.Close() })
		if err := q.Subscribe("tasks", func(context.Context, []byte) error {
			if success {
				return nil
			}
			return errAlwaysFail
		}); err != nil {
			t.Fatal(err)
		}
		msg := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}, ackErr: errAlwaysFail, nakErr: errAlwaysFail}
		client.streams["luxo_q_tasks"].consumer.handler(msg)
		if msg.acked.Load() != success || msg.naked.Load() == success {
			t.Fatal("failed broker acknowledgement used the wrong termination path")
		}
	}
}

func TestNATSGoexitRestoresRealConsumer(t *testing.T) {
	for _, exhaust := range []bool{false, true} {
		t.Run(fmt.Sprint(exhaust), func(t *testing.T) {
			q, js, parent, name := queueNamingFixture(t)
			q.cfg = testConfig()
			cleanupQueueStream(t, js, streamName(name))
			cleanupQueueStream(t, js, streamName(name+dlqSuffix))
			ctx, cancel := context.WithTimeout(parent, 3*time.Second)
			defer cancel()
			var attempts, following atomic.Int32
			if err := q.Subscribe(name, func(_ context.Context, payload []byte) error {
				if string(payload) == "next" {
					following.Add(1)
					return nil
				}
				attempt := attempts.Add(1)
				if exhaust || attempt == 1 {
					runtime.Goexit()
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, payload := range []string{"exit", "next"} {
				if err := q.Publish(ctx, name, []byte(payload)); err != nil {
					t.Fatal(err)
				}
			}
			wantAttempts := int32(2)
			if exhaust {
				wantAttempts = int32(q.cfg.MaxRetries)
			}
			waitNATSState(t, ctx, func() bool { return attempts.Load() == wantAttempts && following.Load() == 1 })
			stream, err := js.Stream(ctx, streamName(name))
			if err != nil {
				t.Fatal(err)
			}
			waitNATSState(t, ctx, func() bool { info, err := stream.Info(ctx); return err == nil && info.State.Msgs == 0 })
			if exhaust {
				dead, err := js.Stream(ctx, streamName(name+dlqSuffix))
				if err != nil {
					t.Fatal(err)
				}
				msg, err := dead.GetMsg(ctx, 1)
				if err != nil || string(msg.Data) != "exit" {
					t.Fatalf("missing exhausted task: %v %v", msg, err)
				}
			}
		})
	}
}

func TestNATSGoexitExhaustionRetainsFailedDeadLetter(t *testing.T) {
	client := newMockJSClient()
	q := newTestNATSQueue(client, Config{MaxRetries: 1, RetryDelay: time.Millisecond})
	defer q.Close()
	var calls atomic.Int32
	if err := q.Subscribe("tasks", func(context.Context, []byte) error { calls.Add(1); runtime.Goexit(); return nil }); err != nil {
		t.Fatal(err)
	}
	client.publishErr = errAlwaysFail
	message := &mockMsg{data: []byte("keep"), meta: &jetstream.MsgMetadata{NumDelivered: 1}}
	done := make(chan struct{})
	go func() { defer close(done); client.streams["luxo_q_tasks"].consumer.handler(message) }()
	<-done
	if message.acked.Load() || !message.naked.Load() {
		t.Fatal("failed Goexit dead-letter transfer lost original")
	}
	client.publishErr = nil
	redelivery := &mockMsg{data: []byte("keep"), meta: &jetstream.MsgMetadata{NumDelivered: 2}}
	client.streams["luxo_q_tasks"].consumer.handler(redelivery)
	if calls.Load() != 1 || !redelivery.acked.Load() || redelivery.naked.Load() {
		t.Fatal("exhausted task replayed business or failed to acknowledge transfer")
	}
	if len(client.published) != 1 || client.published[0].subject != "tasks.dlq" || string(client.published[0].payload) != "keep" {
		t.Fatal("wrong retained dead letter")
	}
}

func TestNATSCanceledDeliveryLeavesMessageForRedelivery(t *testing.T) {
	q := newTestNATSQueue(newMockJSClient(), testConfig())
	defer q.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	msg := &mockMsg{}
	q.handleDelivery(ctx, "tasks", func(context.Context, []byte) error { t.Error("cancelled delivery invoked the handler"); return nil }, msg)
	if msg.acked.Load() || msg.naked.Load() {
		t.Fatal("cancelled delivery was acknowledged or retried locally")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("fixture did not cancel")
	}
}

func TestNATSInFlightRedeliveryDoesNotExhaustTask(t *testing.T) {
	q, js, ctx, name := queueNamingFixture(t)
	q.cfg.MaxRetries = 1
	cleanupQueueStream(t, js, streamName(name))
	cleanupQueueStream(t, js, streamName(name+dlqSuffix))
	if err := q.Publish(ctx, name, []byte("active")); err != nil {
		t.Fatal(err)
	}
	c, err := js.CreateOrUpdateConsumer(ctx, streamName(name), jetstream.ConsumerConfig{
		Durable: streamName(name) + "_worker", AckPolicy: jetstream.AckExplicitPolicy,
		AckWait: 50 * time.Millisecond, MaxDeliver: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Next(jetstream.FetchMaxWait(2 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	// Pause the renewal scheduler to model a missed progress update.
	renewal := newDeliveryRenewal(time.Second, reportRenewalFailure)
	calls := 0
	handler := func(context.Context, []byte) error { calls++; return nil }
	renewal.handle(first, func(parent context.Context, held jetstream.Msg) {
		next, err := c.Next(jetstream.FetchMaxWait(2 * time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if meta, err := next.Metadata(); err != nil || meta.NumDelivered != 2 {
			t.Fatalf("expected a real redelivery: %v %v", meta, err)
		}
		renewal.handle(next, func(ctx context.Context, msg jetstream.Msg) {
			q.handleDelivery(ctx, name, handler, msg)
		})
		q.handleDelivery(parent, name, handler, held)
	})
	if calls != 1 {
		t.Fatalf("handler calls = %d", calls)
	}
	if _, err := js.Stream(ctx, streamName(name+dlqSuffix)); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("healthy task reached the dead-letter stream: %v", err)
	}
	waitNATSState(t, ctx, func() bool {
		info, err := c.Info(ctx)
		return err == nil && info.NumAckPending == 0
	})
}

func TestNATSRedeliveryWhileHandlerIsRunning(t *testing.T) {
	for _, budget := range []int{1, 2} {
		client := newMockJSClient()
		q := newTestNATSQueue(client, Config{MaxRetries: budget})
		t.Cleanup(func() { q.Close() })
		first := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 1}}
		second := &mockMsg{meta: &jetstream.MsgMetadata{NumDelivered: 2}}
		calls := 0
		if err := q.Subscribe("tasks", func(context.Context, []byte) error {
			calls++
			if calls == 1 {
				client.streams["luxo_q_tasks"].consumer.handler(second)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		client.streams["luxo_q_tasks"].consumer.handler(first)
		if calls != 1 || !first.acked.Load() || second.acked.Load() || second.naked.Load() || len(client.published) != 0 {
			t.Errorf("budget=%d calls=%d ack=%v duplicateAck=%v duplicateNak=%v deadLetters=%d",
				budget, calls, first.acked.Load(), second.acked.Load(), second.naked.Load(), len(client.published))
		}
	}
}

type brokerOverlap struct {
	q    *NATSQueue
	js   jetstream.JetStream
	ctx  context.Context
	name string
	c    jetstream.Consumer
	b    *batchMessages
}

func realBrokerOverlap(t *testing.T) brokerOverlap {
	t.Helper()
	q, js, ctx, name := queueNamingFixture(t)
	q.cfg.MaxRetries, q.cfg.RetryDelay = 2, 25*time.Millisecond
	cleanupQueueStream(t, js, streamName(name))
	cleanupQueueStream(t, js, streamName(name+dlqSuffix))
	if err := q.Publish(ctx, name, []byte("active")); err != nil {
		t.Fatal(err)
	}
	c, err := js.CreateOrUpdateConsumer(ctx, streamName(name), jetstream.ConsumerConfig{
		Durable: streamName(name) + "_worker", AckPolicy: jetstream.AckExplicitPolicy,
		AckWait: 80 * time.Millisecond, MaxDeliver: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	fetched := uint64(0)
	source := fetchBatchFunc(func(int) (jetstream.MessageBatch, error) {
		msg, err := c.Next(jetstream.FetchMaxWait(2 * time.Second))
		if err != nil {
			return nil, err
		}
		fetched++
		if count := deliveryCount(msg); count != fetched {
			t.Fatalf("got delivery %d, want %d", count, fetched)
		}
		messages := make(chan jetstream.Msg, 1)
		messages <- msg
		close(messages)
		return &readyBatch{messages: messages}, nil
	})
	r := newDeliveryRenewal(q.cfg.RetryDelay, reportRenewalFailure)
	b := &newBatchConsumer(source, r, nil).messages
	b.initialize(1)
	return brokerOverlap{q, js, ctx, name, c, b}
}

func (s brokerOverlap) fetch(t *testing.T) {
	t.Helper()
	if s.b.reserveBatch() != queuePullBatch {
		t.Fatal("cancelled fetch")
	}
	if err := s.b.fetchBatch(queuePullBatch); err != nil {
		t.Fatal(err)
	}
}

func (s brokerOverlap) run(t *testing.T, handler Handler) {
	t.Helper()
	select {
	case m := <-s.b.jobs:
		s.b.renewal.handle(m, func(ctx context.Context, msg jetstream.Msg) {
			s.q.handleDelivery(ctx, s.name, handler, msg)
		})
	default:
		t.Fatal("no attempt ready")
	}
}

// Two real deliveries can overlap if the first progress update is lost.
// The second must never run concurrently, but a failure still has a retry.
func TestNATSActiveRedeliveryAfterFailure(t *testing.T) {
	s := realBrokerOverlap(t)
	defer s.b.discardWaiting()
	s.fetch(t)
	var failed time.Time
	var first context.Context
	calls := 0
	handler := func(parent context.Context, data []byte) error {
		calls++
		if string(data) != "active" {
			t.Fatalf("retry data changed: %s", data)
		}
		if calls == 1 {
			first = parent
			data[0] = 'X'
			s.fetch(t)
			if len(s.b.jobs) != 0 {
				t.Fatal("started concurrent retry")
			}
			failed = time.Now()
			return errAlwaysFail
		}
		if time.Since(failed) < s.q.cfg.RetryDelay || first.Err() == nil || parent.Err() != nil {
			t.Fatal("missing backoff or reused attempt context")
		}
		return nil
	}
	s.run(t, handler)
	if s.b.waiting != 1 {
		t.Fatal("dropped a real retry")
	}
	waitNATSState(t, s.ctx, func() bool { s.b.renewal.renew(); return len(s.b.jobs) != 0 })
	s.run(t, handler)
	waitNATSState(t, s.ctx, func() bool {
		info, err := s.c.Info(s.ctx)
		return err == nil && info.NumAckPending == 0
	})
	_, err := s.js.Stream(s.ctx, streamName(s.name+dlqSuffix))
	if calls != 2 || !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("handler calls=%d DLQ stream=%v", calls, err)
	}
	checkOverlapReleased(t, s.b)
}

func TestNATSOverlapRestartKeepsBrokerBudget(t *testing.T) {
	s := realBrokerOverlap(t)
	s.fetch(t)
	s.fetch(t)
	s.run(t, func(context.Context, []byte) error { return errAlwaysFail })
	if s.b.waiting != 1 {
		t.Fatal("retry was not pending at shutdown")
	}
	s.b.discardWaiting()
	checkOverlapReleased(t, s.b)
	// A fresh worker has no local history. Its third delivery must only
	// transfer the original to the DLQ, even though one handler ran.
	q, err := NewNATSQueue(natsTestURL(t), s.q.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	js, err := jetstream.New(q.conn)
	if err != nil {
		t.Fatal(err)
	}
	c, err := js.Consumer(s.ctx, streamName(s.name), streamName(s.name)+"_worker")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := c.Next(jetstream.FetchMaxWait(2 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if count := deliveryCount(msg); count != 3 {
		t.Fatal("incorrect delivery after restart", count)
	}
	q.handleDelivery(s.ctx, s.name, func(context.Context, []byte) error { t.Fatal("exhausted task ran after restart"); return nil }, msg)
	waitNATSState(t, s.ctx, func() bool {
		info, err := c.Info(s.ctx)
		return err == nil && info.NumAckPending == 0
	})
	stream, err := js.Stream(s.ctx, streamName(s.name+dlqSuffix))
	if err != nil {
		t.Fatal(err)
	}
	dead, err := stream.GetLastMsgForSubject(s.ctx, s.name+dlqSuffix)
	if err != nil || string(dead.Data) != "active" {
		t.Fatal("missing original dead letter", err)
	}
}
