package luvia

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux"
)

func shutdownCollector(transport http.RoundTripper) *MetricsCollector {
	client := newStudioHTTPClient()
	client.Transport = transport
	return &MetricsCollector{
		studioURL: "http://studio.invalid", client: client,
		buckets: make(map[metricBucketKey]*metricBucket), done: make(chan struct{}),
	}
}

func queueShutdownTraceChunks(mc *MetricsCollector) {
	for i := range maxExportTraceRecords + 1 {
		mc.RecordTrace(withHeadSample(observationTestTrace(strconv.Itoa(i))))
	}
}

func shutdownOperation(t *testing.T, req *http.Request) string {
	t.Helper()
	defer req.Body.Close()
	var call struct {
		API string `json:"$api"`
	}
	if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
		t.Error(err)
	}
	return call.API
}

func TestStudioShutdownSharesOneBudget(t *testing.T) {
	for _, phase := range []string{"idle", "in-flight"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				starts := make(chan time.Time, 8)
				mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					_ = shutdownOperation(t, req)
					starts <- time.Now()
					<-req.Context().Done()
					return nil, req.Context().Err()
				}))
				mc.Record("write", time.Millisecond, false)
				mc.RecordTrace(withHeadSample(observationTestTrace("trace")))
				mc.worker.Go(mc.flushLoop)
				if phase == "in-flight" {
					<-starts
				}
				g := &Gateway{metrics: mc}
				start := time.Now()
				g.closeIntegrations()
				synctest.Wait()
				if elapsed := time.Since(start); elapsed != 4*time.Second {
					t.Errorf("Studio cleanup took %v", elapsed)
				}
				if len(mc.buckets) != 1 || len(mc.traces) != 1 || mc.DroppedObservations() != (ObservationDrops{}) {
					t.Error("unacknowledged observations were lost")
				}
				if len(starts) != 1 || !start.Equal(<-starts) {
					t.Error("final export was delayed or reused an expired budget")
				}
			})
		})
	}
}

func TestStudioShutdownCancelsPeriodicExportBeforeFinalDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := make(chan string, 6)
		entered := make(chan struct{})
		mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			op := shutdownOperation(t, req)
			calls <- op
			if len(calls) == 1 {
				close(entered)
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		mc.Record("write", time.Millisecond, false)
		mc.RecordTrace(withHeadSample(observationTestTrace("trace")))
		mc.worker.Go(mc.flushLoop)
		<-entered
		start := time.Now()
		g := &Gateway{metrics: mc}
		g.closeIntegrations()
		if elapsed := time.Since(start); elapsed != 0 || len(mc.buckets) != 0 || len(mc.traces) != 0 {
			t.Errorf("drain took %v, %d buckets and %d traces remain", elapsed, len(mc.buckets), len(mc.traces))
		}
		if len(calls) != 3 || <-calls != "ingestMetrics" || <-calls != "ingestMetrics" || <-calls != "ingestTraces" {
			t.Error("interrupted metrics were not retried before flushing traces")
		}
	})
}

func TestStudioShutdownExportsBeforeDeregistration(t *testing.T) {
	for _, node := range []struct{ kind, remove string }{
		{"gateway", "deregisterGateway"}, {"service", "deregisterServiceNode"},
	} {
		t.Run(node.kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var removed, workerStopped atomic.Bool
				var accepted atomic.Int32
				mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch op := shutdownOperation(t, req); op {
					case node.remove:
						if removed.Swap(true) || accepted.Load() != 3 || !workerStopped.Load() {
							t.Error("node removed twice or before the worker and final export completed")
						}
					case "ingestMetrics", "ingestTraces":
						if ctx.Err() == nil {
							t.Error("registration worker not canceled before final export")
						}
						// Studio checks for a live node inside every ingest transaction.
						time.Sleep(time.Millisecond)
						if removed.Load() {
							return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
						}
						accepted.Add(1)
					default:
						t.Errorf("unexpected operation %q", op)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				}))
				mc.nodeType = node.kind
				mc.Record("write", time.Millisecond, false)
				queueShutdownTraceChunks(mc)
				gr := &GatewayRegistrar{nodeType: node.kind, studioURL: mc.studioURL, client: mc.client,
					done: make(chan struct{}), ctx: ctx, cancel: cancel}
				gr.worker.Go(func() {
					<-ctx.Done()
					time.Sleep(time.Second)
					workerStopped.Store(true)
				})
				g := &Gateway{metrics: mc, registrar: gr}
				g.closeIntegrations()
				if !removed.Load() || len(mc.buckets) != 0 || len(mc.traces) != 0 {
					t.Error("final observations were rejected or deregistration was skipped")
				}
			})
		})
	}
}

func TestStudioShutdownReservesTimeForDeregistration(t *testing.T) {
	for _, blocked := range []string{"ingestMetrics", "ingestTraces"} {
		t.Run(blocked, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var removed atomic.Bool
				mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch op := shutdownOperation(t, req); op {
					case "deregisterGateway":
						deadline, ok := req.Context().Deadline()
						if !ok || time.Since(start) != 3*time.Second || time.Until(deadline) != time.Second {
							t.Error("deregistration did not get the remaining second")
						}
						removed.Store(true)
						<-req.Context().Done()
						return nil, req.Context().Err()
					case blocked:
						// A custom transport can ignore cancellation and acknowledge late.
						time.Sleep(6 * time.Second)
					case "ingestMetrics":
						time.Sleep(2 * time.Second)
					default:
						t.Errorf("started %s after the export deadline", op)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				}))
				mc.Record("write", time.Millisecond, false)
				queueShutdownTraceChunks(mc)
				gr := &GatewayRegistrar{studioURL: mc.studioURL, client: mc.client, done: make(chan struct{})}
				g := &Gateway{metrics: mc, registrar: gr}
				g.closeIntegrations()
				if !removed.Load() || time.Since(start) != 4*time.Second {
					t.Errorf("gateway returned after %s, deregistration attempted=%t", time.Since(start), removed.Load())
				}
				mc.Close()
				wantPending := 1
				if blocked == "ingestMetrics" {
					wantPending += maxExportTraceRecords
				}
				if len(mc.buckets) != 0 || len(mc.traces) != wantPending {
					t.Errorf("retained %d buckets, %d traces after late acknowledgment", len(mc.buckets), len(mc.traces))
				}
			})
		})
	}
}

func TestStudioShutdownConcurrentCallersJoinDeregistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var attempts atomic.Int32
		mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if shutdownOperation(t, req) == "deregisterGateway" {
				attempts.Add(1)
				if limit, ok := req.Context().Deadline(); !ok || time.Until(limit) != 2*time.Second {
					t.Error("deregistration lost its two-second request limit")
				}
				<-release
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		gr := &GatewayRegistrar{studioURL: mc.studioURL, client: mc.client, done: make(chan struct{})}
		g := &Gateway{metrics: mc, registrar: gr}
		done := make(chan struct{}, 3)
		for range 2 {
			go func() { g.closeIntegrations(); done <- struct{}{} }()
			synctest.Wait()
		}
		go func() { gr.Close(); done <- struct{}{} }()
		synctest.Wait()
		if len(done) != 0 || attempts.Load() != 1 {
			t.Error("concurrent shutdown did not wait for the same deregistration")
		}
		close(release)
		for range 3 {
			<-done
		}
	})
}

func TestStudioShutdownRetriesOnlyUnacknowledgedChunks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		blocked := make(chan struct{})
		var batches [][]string
		mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			batches = append(batches, exportTraceIDs(t, req.Body))
			if len(batches) == 2 {
				close(blocked)
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		queueShutdownTraceChunks(mc)
		mc.worker.Go(mc.flushLoop)
		<-blocked
		mc.RecordTrace(withHeadSample(observationTestTrace("late")))
		start := time.Now()
		g := &Gateway{metrics: mc}
		g.closeIntegrations()
		if elapsed := time.Since(start); elapsed != 0 || len(mc.traces) != 0 {
			t.Errorf("drain took %v with %d traces left", elapsed, len(mc.traces))
		}
		if len(batches) != 3 || len(batches[0]) != maxExportTraceRecords || len(batches[1]) != 1 || len(batches[2]) != 2 ||
			batches[1][0] != strconv.Itoa(maxExportTraceRecords) || batches[2][0] != batches[1][0] || batches[2][1] != "late" {
			t.Fatal("cancellation lost a trace or replayed an acknowledged chunk")
		}
	})
}

func TestStudioShutdownTraceUsesRemainingTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if shutdownOperation(t, req) == "ingestMetrics" {
				time.Sleep(3 * time.Second)
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}
			if deadline, ok := req.Context().Deadline(); !ok || time.Until(deadline) != time.Second {
				t.Error("trace request renewed the shutdown deadline")
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}))
		mc.Record("write", time.Millisecond, false)
		mc.RecordTrace(withHeadSample(observationTestTrace("slow")))
		g := &Gateway{metrics: mc}
		g.closeIntegrations()
		mc.Close()
		if len(mc.buckets) != 0 || len(mc.traces) != 1 || mc.traces[0].TraceID != "slow" {
			t.Fatal("shutdown discarded pending traces or retried acknowledged metrics")
		}
	})
}

func TestStudioShutdownLateAcknowledgmentDoesNotStartAnotherChunk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			calls++
			// The response wins the race with cancellation of the first chunk.
			<-req.Context().Done()
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		queueShutdownTraceChunks(mc)
		g := &Gateway{metrics: mc}
		g.closeIntegrations()
		mc.Close()
		if calls != 1 || len(mc.traces) != 1 || mc.traces[0].TraceID != strconv.Itoa(maxExportTraceRecords) {
			t.Fatalf("exported %d chunks, retained %d traces", calls, len(mc.traces))
		}
	})
}

func TestStudioShutdownLateWorkerCannotStartAnotherOperation(t *testing.T) {
	for _, blocked := range []string{"registerGateway", "heartbeat", "dependencies"} {
		t.Run(blocked, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := make(chan struct{})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				gr := &GatewayRegistrar{studioURL: "http://studio.invalid", client: newStudioHTTPClient(),
					done: make(chan struct{}), ctx: ctx, cancel: cancel, registered: blocked != "registerGateway"}
				gr.client.Transport = metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					if op := shutdownOperation(t, req); op != blocked {
						t.Errorf("started %s after cancellation", op)
						return nil, context.Canceled
					}
					close(started)
					time.Sleep(9 * time.Second)
					status := http.StatusOK
					if blocked == "heartbeat" {
						status = http.StatusGone // Usually triggers re-registration.
					}
					return &http.Response{StatusCode: status, Body: http.NoBody}, nil
				})
				if blocked == "dependencies" {
					gr.dependencyStats = dependencyStatsProviderFunc(func(context.Context) []lux.RuntimeDependencyStats {
						close(started)
						time.Sleep(9 * time.Second)
						return nil
					})
				}
				gr.worker.Go(gr.refreshRegistration)
				<-started
				g := &Gateway{registrar: gr}
				start := time.Now()
				g.closeIntegrations()
				if elapsed := time.Since(start); elapsed != 4*time.Second || ctx.Err() == nil {
					t.Errorf("shutdown waited %v for the worker or never canceled it", elapsed)
				}
				gr.Close()
			})
		})
	}
}
