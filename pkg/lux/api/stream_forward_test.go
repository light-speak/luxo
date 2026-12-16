package api

import (
	"context"
	"errors"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/internal/streamrelease"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func forwardedTestRouter() *Router {
	router := NewRouter()
	router.Schema.RegisterAPI(&schema.API{ID: 1, Name: "watch", Stream: true, ReturnType: "Int"})
	router.Registry.RegisterSchemaAPIs(router.Schema)
	return router
}

type customForwardedParent struct {
	context.Context
	values []string // A custom context need not be comparable.
}

type forwardedTestRelease func()

func (release forwardedTestRelease) StreamReleaseCallback(bool) func() { return release }

func TestForwardedTCPReleaseRequiresExactManagedParent(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	other, stopOther := context.WithCancel(parent)
	defer stopOther()
	for _, sample := range []struct {
		name    string
		source  context.Context
		tcp     *net.TCPConn
		managed bool
		inline  bool
	}{
		{"managed TCP", parent, new(net.TCPConn), true, true},
		{"public internal stream", parent, new(net.TCPConn), false, false},
		{"different standard parent", other, new(net.TCPConn), true, false},
		{"custom parent", customForwardedParent{Context: parent}, new(net.TCPConn), true, false},
		{"custom transport", parent, nil, true, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			router := forwardedTestRouter()
			closed := 0
			router.HandleRPCStreamForwarded("watch", func(context.Context, *Request, any) (PreparedRPCStreamSource, error) {
				source := NewPreparedRPCStreamSource(streamrelease.New(sample.source, sample.tcp, forwardedTestRelease(func() { closed++ })))
				source.Run = func(context.Context, *Stream) error { return nil }
				return source, nil
			})
			if err := router.Validate(); err != nil {
				t.Fatal(err)
			}
			prepared, _, err := router.prepareStreamHandlerMode(parent, &Request{API: "watch"}, sample.managed)
			if err != nil || prepared.directClose != sample.inline {
				t.Fatalf("inline release=%v, want %v, preparation error=%v", prepared.directClose, sample.inline, err)
			}
			sub := router.Streams.subscribePreparedMode("watch", nil, nil, nil, true, nil, nil, prepared)
			var connection connectionSubscriptions
			connection.add(1, "watch", sub)
			connection.close(router.Streams)
			connection.close(router.Streams)
			if closed != 1 || router.Streams.SubCount("watch") != 0 {
				t.Fatalf("release count=%d, remaining=%d", closed, router.Streams.SubCount("watch"))
			}
		})
	}
}

func TestRPCForwardedStreamCanceledBeforePreparation(t *testing.T) {
	router := forwardedTestRouter()
	called := false
	router.HandleRPCStreamForwarded("watch", func(context.Context, *Request, any) (PreparedRPCStreamSource, error) {
		called = true
		return PreparedRPCStreamSource{}, nil
	})
	parent, cancel := context.WithCancel(t.Context())
	cancel()
	stream, err := router.PrepareInternalStream(parent, &Request{API: "watch"})
	if !errors.Is(err, context.Canceled) || stream != nil || called || router.Streams.SubCount("watch") != 0 {
		t.Fatalf("canceled typed forwarding: stream=%v, error=%v, callback called=%v", stream, err, called)
	}
}

func TestRejectedRPCForwardingWaitsForIsolatedCleanup(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	rejection := errors.New("remote subscription rejected")
	for _, preparationError := range []error{rejection, nil} {
		router := forwardedTestRouter()
		closed := 0
		router.HandleRPCStreamForwarded("watch", func(context.Context, *Request, any) (PreparedRPCStreamSource, error) {
			return NewPreparedRPCStreamSource(streamrelease.New(parent, new(net.TCPConn), forwardedTestRelease(func() {
				closed++
				runtime.Goexit()
			}))), preparationError
		})
		prepared, _, err := router.prepareStreamHandlerMode(parent, &Request{API: "watch"}, true)
		if err == nil || preparationError == nil && !strings.Contains(err.Error(), "incomplete source") ||
			preparationError != nil && !errors.Is(err, preparationError) {
			t.Fatalf("preparation error=%v, want %v or incomplete source", err, preparationError)
		}
		if closed != 1 || prepared.valid() || prepared.release != nil {
			t.Fatalf("rejected source escaped cleanup: closed=%d, prepared=%+v", closed, prepared)
		}
	}
}

func TestForwardedStreamResourceOwnership(t *testing.T) {
	for _, start := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			router := forwardedTestRouter()
			var runs, closes atomic.Int32
			router.HandleStreamForwarded("watch", func(context.Context, *Request, any) (PreparedStreamSource, error) {
				return PreparedStreamSource{Run: func(context.Context, *Stream) error { runs.Add(1); return nil }, Close: func() {
					// Re-entering the hub must not deadlock, even with concurrent cleanup.
					_ = router.Streams.SubCount("watch")
					closes.Add(1)
				}}, nil
			})
			if err := router.Validate(); err != nil {
				t.Fatal(err)
			}
			stream, err := router.PrepareInternalStream(t.Context(), &Request{API: "watch"})
			if err != nil {
				t.Fatal(err)
			}
			if runs.Load() != 0 || closes.Load() != 0 {
				t.Fatal("resource ran or closed before ACK")
			}
			if start {
				stream.Start()
				synctest.Wait()
			}
			var workers sync.WaitGroup
			for range 8 {
				workers.Go(stream.Close)
			}
			workers.Wait()
			stream.Start()
			synctest.Wait()
			if stream.run != nil {
				t.Fatal("closed subscription retained runner")
			}
			want := int32(0)
			if start {
				want = 1
			}
			if runs.Load() != want || closes.Load() != 1 || router.Streams.SubCount("watch") != 0 {
				t.Fatalf("runs=%d closes=%d", runs.Load(), closes.Load())
			}
		})
	}
}

func TestForwardedStreamPreparationFailures(t *testing.T) {
	router := forwardedTestRouter()
	failure := errors.New("remote rejection")
	for _, sample := range []struct {
		source PreparedStreamSource
		err    error
	}{
		{PreparedStreamSource{}, nil},
		{PreparedStreamSource{Run: func(context.Context, *Stream) error { return nil }}, nil},
		{PreparedStreamSource{Close: func() {}}, nil},
		{PreparedStreamSource{Close: func() {}}, failure},
	} {
		closed := 0
		source := sample.source
		if source.Close != nil {
			source.Close = func() { closed++ }
		}
		router.HandleStreamForwarded("watch", func(context.Context, *Request, any) (PreparedStreamSource, error) { return source, sample.err })
		if stream, err := router.PrepareInternalStream(t.Context(), &Request{API: "watch"}); err == nil || stream != nil {
			t.Fatal("invalid resource accepted")
		} else if sample.err != nil && !errors.Is(err, failure) {
			t.Fatal(err)
		}
		want := 0
		if source.Close != nil {
			want = 1
		}
		if closed != want {
			t.Fatalf("cleanup count %d want %d", closed, want)
		}
	}
	router.HandleStreamForwarded("watch", nil)
	if router.Validate() == nil {
		t.Fatal("nil forward factory accepted")
	}
}

func TestForwardedStreamACKAndCapacityCleanup(t *testing.T) {
	for _, binary := range []bool{false, true} {
		router := forwardedTestRouter()
		closed := 0
		ctx, cancel := context.WithCancel(t.Context())
		router.HandleStreamForwarded("watch", func(context.Context, *Request, any) (PreparedStreamSource, error) {
			cancel()
			return PreparedStreamSource{Run: func(context.Context, *Stream) error { t.Error("ran after failed ACK"); return nil }, Close: func() { closed++ }}, nil
		})
		var subs connectionSubscriptions
		router.startWSSubscription(ctx, &wsConn{ctx: t.Context()}, &subs, 1, &Request{API: "watch"}, nil, binary)
		if closed != 1 || router.Streams.SubCount("watch") != 0 || len(subs.items) != 0 {
			t.Fatal("failed ACK leaked resource")
		}
		router.Streams.subs["watch"] = make([]*StreamSub, MaxSubscribersPerAPI)
		if stream, err := router.PrepareInternalStream(t.Context(), &Request{API: "watch"}); err == nil || stream != nil || closed != 2 {
			t.Fatal("capacity failure leaked resource")
		}
	}
}

type failedSubscriptionACK struct {
	context.Context
	started chan<- struct{}
	fail    <-chan struct{}
}

func (c failedSubscriptionACK) Err() error {
	close(c.started)
	<-c.fail
	return context.Canceled
}

func TestFailedSubscriptionACKWaitsForClaimedManagedRelease(t *testing.T) {
	for _, managed := range []bool{true, false} {
		t.Run(map[bool]string{true: "managed", false: "application"}[managed], func(t *testing.T) {
			checkClaimedReleaseAfterACKFailure(t, managed)
		})
	}
}

func checkClaimedReleaseAfterACKFailure(t *testing.T, managed bool) {
	t.Helper()
	router := forwardedTestRouter()
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	writing, fail := make(chan struct{}), make(chan struct{})
	releasing, complete := make(chan struct{}), make(chan struct{})
	returned, released := make(chan struct{}), make(chan struct{})
	run := func(context.Context, *Stream) error {
		t.Error("producer started after acknowledgement failed")
		return nil
	}
	release := func() {
		close(releasing)
		<-complete
		if parent.Err() != nil {
			t.Error("connection canceled its parent during release")
		}
	}
	if managed {
		router.HandleRPCStreamForwarded("watch", func(setup context.Context, _ *Request, _ any) (PreparedRPCStreamSource, error) {
			// Match the generated forwarder: the TCP source is owned by
			// the exact context passed to preparation, even when it is a child.
			source := NewPreparedRPCStreamSource(streamrelease.New(setup, new(net.TCPConn), forwardedTestRelease(func() {
				release()
				if setup.Err() != nil {
					t.Error("canceled the managed source before release returned")
				}
			})))
			source.Run = run
			return source, nil
		})
	} else {
		router.HandleStreamForwarded("watch", func(context.Context, *Request, any) (PreparedStreamSource, error) {
			return PreparedStreamSource{Run: run, Close: release}, nil
		})
	}
	subscriptions := connectionSubscriptions{managedWS: true}
	other := router.Streams.Subscribe("other", nil, nil, nil, nil)
	subscriptions.add(2, "other", other)
	defer router.Streams.Unsubscribe("other", other)
	ws := &wsConn{ctx: parent, auth: &wsAuthentication{ctx: failedSubscriptionACK{parent, writing, fail}}}
	go func() {
		defer close(returned)
		defer cancel()
		router.startWSSubscription(parent, ws, &subscriptions, 1, &Request{API: "watch"}, nil, true)
	}()
	<-writing
	sub := subscriptions.items[1].sub
	go func() {
		defer close(released)
		router.Streams.removeSlowSubscribers("watch", []*StreamSub{sub})
	}()
	<-releasing
	stopping := make(chan struct{})
	stop := sub.cancelWriter
	sub.cancelWriter = func() {
		stop()
		close(stopping)
	}
	close(fail)
	<-stopping
	select {
	case <-returned:
		t.Error("failed acknowledgement returned before release completed")
	case <-time.After(10 * time.Millisecond):
	}
	close(complete)
	<-released
	<-returned
	if router.Streams.SubCount("watch") != 0 || router.Streams.SubCount("other") != 1 ||
		len(subscriptions.items) != 1 || subscriptions.items[0].sub != other {
		t.Fatal("failed acknowledgement did not preserve the unrelated subscription")
	}
}

func TestInternalStreamCloseWaitsForDetachedRelease(t *testing.T) {
	router := forwardedTestRouter()
	claimed, release := make(chan struct{}), make(chan struct{})
	var stream *InternalStream
	router.HandleStreamForwarded("watch", func(context.Context, *Request, any) (PreparedStreamSource, error) {
		return PreparedStreamSource{
			Run: func(context.Context, *Stream) error { t.Error("unexpected producer"); return nil },
			Close: func() {
				stream.Close()
				close(claimed)
				<-release
			},
		}, nil
	})
	var err error
	stream, err = router.PrepareInternalStream(t.Context(), &Request{API: "watch"})
	if err != nil {
		t.Fatal(err)
	}
	go router.Streams.removeSlowSubscribers("watch", []*StreamSub{stream.sub})
	<-claimed
	joined := make(chan struct{})
	go func() {
		stream.CloseAndWait()
		close(joined)
	}()
	select {
	case <-joined:
		t.Error("returned before the winning release completed")
	case <-time.After(10 * time.Millisecond):
	}
	close(release)
	<-joined
	stream.CloseAndWait()
}
