package api

import (
	"context"
	"math"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestWebSocketWriterReleasesManagedSourceInline(t *testing.T) {
	for _, sample := range []struct {
		name   string
		direct bool
	}{{"managed panic", true}, {"application Goexit", false}} {
		t.Run(sample.name, func(t *testing.T) {
			router := NewRouter()
			var items connectionSubscriptions
			calls, fromWriter := 0, false
			ctx, cancel := context.WithCancel(t.Context())
			release := func() {
				calls++
				var callers [32]uintptr
				frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers[:])])
				for {
					frame, more := frames.Next()
					if frame.Function == "github.com/light-speak/luxo/pkg/lux/api.(*Router).writeSubscription" {
						fromWriter = true
					}
					if !more {
						break
					}
				}
				if sample.direct {
					panic("private simulated managed release failure")
				}
				runtime.Goexit()
			}
			sub, _, writer := router.Streams.subscribePreparedWS(ctx, "watch", nil, nil, nil, true,
				preparedStream{release: release, directClose: sample.direct})
			items.add(1, "watch", sub)
			cancel()
			done := make(chan bool, 1)
			go func() {
				returned := false
				defer func() { done <- returned }()
				router.writeSubscription(writer, nil, "watch", 1, sub, &items)
				returned = true
			}()
			returned := <-done
			items.close(router.Streams)
			if !returned || fromWriter != sample.direct || calls != 1 || router.Streams.SubCount("watch") != 0 {
				t.Fatalf("writer returned=%v, inline=%v, releases=%d, remaining=%d",
					returned, fromWriter, calls, router.Streams.SubCount("watch"))
			}
		})
	}
}

func TestConnectionCloseWaitsForClaimedManagedRelease(t *testing.T) {
	checkWebSocketCleanupWaitsForManagedRelease(t, func(router *Router, items *connectionSubscriptions) {
		items.close(router.Streams)
	})
}

func TestExplicitUnsubscribeWaitsForClaimedManagedRelease(t *testing.T) {
	checkWebSocketCleanupWaitsForManagedRelease(t, func(router *Router, items *connectionSubscriptions) {
		router.unsubscribeWS(items, 1)
	})
}

func TestDisconnectedWriterLeavesOnlyItsClaimedReleaseToConnection(t *testing.T) {
	router := NewRouter()
	var items connectionSubscriptions
	parent, cancel := context.WithCancel(t.Context())
	releasing, resume, disconnected := make(chan struct{}), make(chan struct{}), make(chan struct{})
	firstCalls, secondCalls := 0, 0
	first, _, firstWriter := router.Streams.subscribePreparedWS(parent, "watch", nil, nil, nil, true,
		preparedStream{directClose: true, release: func() {
			firstCalls++
			close(releasing)
			<-resume
			if parent.Err() != nil {
				t.Error("connection canceled the parent while owning the release")
			}
		}})
	second, _, secondWriter := router.Streams.subscribePreparedWS(parent, "watch", nil, nil, nil, true,
		preparedStream{directClose: true, release: func() { secondCalls++ }})
	items.add(1, "watch", first)
	items.add(2, "watch", second)
	go func() {
		defer close(disconnected)
		defer cancel()
		items.close(router.Streams)
	}()
	wait, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	resumeRelease := sync.OnceFunc(func() { close(resume) })
	defer resumeRelease()
	requireUpgradeHandlerFinished(t, wait, releasing)

	firstReturned, secondReturned := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(firstReturned)
		router.writeSubscription(firstWriter, nil, "watch", 1, first, &items)
	}()
	select {
	case <-firstReturned:
	case <-wait.Done():
		t.Fatal("first writer waited for the release already owned by disconnect")
	}
	second.stopWriting()
	go func() {
		defer close(secondReturned)
		router.writeSubscription(secondWriter, nil, "watch", 2, second, &items)
	}()
	requireUpgradeHandlerFinished(t, wait, secondReturned)
	if secondCalls != 1 || parent.Err() != nil {
		t.Fatalf("unclaimed release count=%d, parent error=%v", secondCalls, parent.Err())
	}
	resumeRelease()
	requireUpgradeHandlerFinished(t, wait, disconnected)
	if firstCalls != 1 || secondCalls != 1 || router.Streams.SubCount("watch") != 0 {
		t.Fatalf("release counts=%d/%d or subscriptions remain", firstCalls, secondCalls)
	}
}

func checkWebSocketCleanupWaitsForManagedRelease(t *testing.T, cleanup func(*Router, *connectionSubscriptions)) {
	t.Helper()
	for _, owner := range []string{"writer", "producer", "slow subscriber"} {
		t.Run(owner, func(t *testing.T) {
			router := NewRouter()
			var items connectionSubscriptions
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			started, resume, closing := make(chan struct{}), make(chan struct{}), make(chan struct{})
			released, disconnected := make(chan struct{}), make(chan struct{})
			sub, _, writer := router.Streams.subscribePreparedWS(parent, "watch", nil, nil, nil, true,
				preparedStream{directClose: true, release: func() {
					close(started)
					<-resume
					if parent.Err() != nil {
						t.Error("connection canceled the parent during managed release")
					}
				}})
			items.add(1, "watch", sub)
			go func() {
				defer close(released)
				switch owner {
				case "writer":
					sub.stopWriting()
					router.writeSubscription(writer, nil, "watch", 1, sub, &items)
				case "producer":
					router.Streams.finish("watch", sub, nil)
				case "slow subscriber":
					router.Streams.removeSlowSubscribers("watch", []*StreamSub{sub})
				}
			}()
			<-started
			stop := sub.cancelWriter
			sub.cancelWriter = func() {
				stop()
				close(closing)
			}
			go func() {
				defer close(disconnected)
				defer cancel()
				cleanup(router, &items)
			}()
			<-closing
			select {
			case <-disconnected:
				t.Error("WebSocket cleanup returned with the managed release still running")
			case <-time.After(10 * time.Millisecond):
				// Cleanup has started teardown while the claimant is paused.
			}
			close(resume)
			<-released
			<-disconnected
		})
	}
}

func TestExplicitUnsubscribeAllowsApplicationReleaseReentry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router := NewRouter()
		var items connectionSubscriptions
		var sub *StreamSub
		released := false
		sub, _, _ = router.Streams.subscribePreparedWS(t.Context(), "watch", nil, nil, nil, true,
			preparedStream{release: func() {
				router.unsubscribeWS(&items, 1)
				router.Streams.Unsubscribe("watch", sub)
				released = true
			}})
		items.add(1, "watch", sub)
		router.unsubscribeWS(&items, 1)
		if !released || router.Streams.SubCount("watch") != 0 {
			t.Fatal("application release did not complete after reentering unsubscribe")
		}
	})
}

func TestConnectionSubscriptionsWaitsForTypedReleaseAndContinuesAfterPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := NewStreamHub()
		var items connectionSubscriptions
		releasing := make(chan struct{})
		resume := make(chan struct{})
		var releases []int
		for i, release := range []func(){
			func() {
				items.close(hub)
				if count := hub.SubCount("watch"); count != 2 {
					t.Errorf("remaining subscriptions during first release=%d, want 2", count)
				}
				releases = append(releases, 0)
				close(releasing)
				<-resume
				// Inject a panic at the trusted boundary to keep the defensive recovery covered.
				panic("private simulated TCP cleanup error")
			},
			func() { releases = append(releases, 1); runtime.Goexit() },
			func() { releases = append(releases, 2) },
		} {
			sub := hub.subscribePreparedMode("watch", nil, nil, nil, true, nil, nil,
				preparedStream{release: release, directClose: i != 1})
			items.add(uint64(i), "watch", sub)
		}
		returned := make(chan struct{})
		go func() {
			items.close(hub)
			close(returned)
		}()
		<-releasing
		synctest.Wait()
		select {
		case <-returned:
			t.Error("connection returned before the first release completed")
		default:
		}
		close(resume)
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Error("connection did not complete after a typed panic and isolated Goexit")
		}
		items.close(hub)
		if len(releases) != 3 || releases[0] != 0 || releases[1] != 1 || releases[2] != 2 || hub.SubCount("watch") != 0 {
			t.Fatalf("release order=%v or remaining=%d", releases, hub.SubCount("watch"))
		}
	})
}

func TestConnectionSubscriptionsCloseContinuesAfterSourceGoexit(t *testing.T) {
	hub := NewStreamHub()
	var items connectionSubscriptions
	first, second := 0, 0
	for i, release := range []func(){
		func() { first++; runtime.Goexit() },
		func() { second++ },
	} {
		sub := hub.subscribePreparedMode("watch", nil, nil, nil, true, nil, nil, preparedStream{release: release})
		items.add(uint64(i), "watch", sub)
	}
	done := make(chan struct{})
	returned := false
	go func() {
		defer close(done)
		items.close(hub)
		returned = true
	}()
	<-done
	items.close(hub)
	if !returned || first != 1 || second != 1 || hub.SubCount("watch") != 0 {
		t.Fatalf("connection cleanup incomplete: returned=%v releases=%d,%d remaining=%d", returned, first, second, hub.SubCount("watch"))
	}
}

func TestConnectionSubscriptionsDoNotRemoveReplacement(t *testing.T) {
	var items connectionSubscriptions
	if _, ok := items.take(1); ok {
		t.Fatal("empty connection has a subscription")
	}
	old, next := &StreamSub{}, &StreamSub{}
	items.add(1, "watch", old)
	if item, ok := items.take(1); !ok || item.sub != old {
		t.Fatal("unsubscribe did not remove its own registration")
	}
	items.add(2, "watch", next)
	items.remove(1, old)
	if len(items.items) != 1 || items.items[0].sub != next {
		t.Fatal("old writer removed a new subscription")
	}
	items.remove(2, next)
	items.remove(2, next)
	if len(items.items) != 0 {
		t.Fatal("finished writer retained a registration")
	}
}

func TestConnectionSubscriptionsCloseReleasesBeforeCancel(t *testing.T) {
	var items connectionSubscriptions
	hub := NewStreamHub()
	ctx, cancel := context.WithCancel(t.Context())
	sub := hub.Subscribe("watch", nil, nil, nil, func() {
		if _, ok := items.take(1); ok {
			t.Error("connection retained registration during cancellation")
		}
		cancel()
	})
	items.add(1, "watch", sub)
	items.close(hub)
	items.close(hub)
	if ctx.Err() == nil || hub.SubCount("watch") != 0 || items.items != nil {
		t.Fatal("connection close retained its registration or producer")
	}
}

func TestConnectionSubscriptionsRemovalClearsReferences(t *testing.T) {
	var items connectionSubscriptions
	first, middle, last := &StreamSub{}, &StreamSub{}, &StreamSub{}
	items.add(1, "first", first)
	items.add(2, "middle", middle)
	items.add(3, "last", last)
	stored := items.items
	if item, ok := items.take(2); !ok || item.sub != middle || len(items.items) != 2 || items.items[0].sub != first || items.items[1].sub != last {
		t.Fatal("removal affected an unrelated registration")
	}
	if stored[2] != (connectionSubscription{}) {
		t.Fatal("removal retained a tail reference")
	}
	items.remove(9, last)
	items.remove(1, last)
	if len(items.items) != 2 {
		t.Fatal("mismatched identity removed a registration")
	}
}

func TestConnectionSubscriptionsConcurrentCloseAndWriterExit(t *testing.T) {
	for range 1000 {
		var items connectionSubscriptions
		hub := NewStreamHub()
		sub, producer, writer := hub.subscribeWS(t.Context(), "watch", nil, nil, nil, false)
		items.add(1, "watch", sub)
		var wg sync.WaitGroup
		wg.Go(func() { items.close(hub) })
		wg.Go(func() {
			hub.Unsubscribe("watch", sub)
			items.remove(1, sub)
		})
		wg.Go(func() {
			if active, ok := items.take(1); ok {
				hub.Unsubscribe(active.apiName, active.sub)
			}
		})
		wg.Wait()
		if producer.Err() == nil || writer.Err() == nil || hub.SubCount("watch") != 0 || len(items.items) != 0 {
			t.Fatal("concurrent cleanup retained subscription state")
		}
	}
}

func TestConnectionSubscriptionsNeverReuseIDs(t *testing.T) {
	var items connectionSubscriptions
	for _, id := range []uint64{0, 1, 1 << 53, math.MaxUint64} {
		if !items.reserve(id) || items.reserve(id) {
			t.Fatalf("ID reservation/reuse failed for %d", id)
		}
	}
	if items.reserve(0) || items.reserve(math.MaxInt64) {
		t.Fatal("IDs wrapped or moved backwards")
	}
}
