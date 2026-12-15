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
)

func shutdownCollector(transport http.RoundTripper) *MetricsCollector {
	client := newStudioHTTPClient()
	client.Transport = transport
	return &MetricsCollector{
		studioURL: "http://studio.invalid", client: client,
		buckets: make(map[metricBucketKey]*metricBucket), done: make(chan struct{}),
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

func TestStudioShutdownDeregistersWithoutWaitingForMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var removed atomic.Bool
		mc := shutdownCollector(metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if shutdownOperation(t, req) == "deregisterGateway" {
				removed.Store(true)
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}))
		mc.Record("write", time.Millisecond, false)
		gr := &GatewayRegistrar{studioURL: mc.studioURL, client: mc.client, done: make(chan struct{})}
		g := &Gateway{metrics: mc, registrar: gr}
		done := make(chan struct{})
		go func() { g.closeIntegrations(); close(done) }()
		synctest.Wait()
		if !removed.Load() {
			t.Error("slow metrics stalled deregistration")
		}
		<-done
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
		for i := range maxExportTraceRecords + 1 {
			mc.RecordTrace(withHeadSample(observationTestTrace(strconv.Itoa(i))))
		}
		mc.worker.Go(mc.flushLoop)
		<-blocked
		start := time.Now()
		g := &Gateway{metrics: mc}
		g.closeIntegrations()
		if elapsed := time.Since(start); elapsed != 0 || len(mc.traces) != 0 {
			t.Errorf("drain took %v with %d traces left", elapsed, len(mc.traces))
		}
		if len(batches) != 3 || len(batches[0]) != maxExportTraceRecords || len(batches[1]) != 1 || len(batches[2]) != 1 ||
			batches[1][0] != strconv.Itoa(maxExportTraceRecords) || batches[2][0] != batches[1][0] {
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
		for i := range maxExportTraceRecords + 1 {
			mc.RecordTrace(withHeadSample(observationTestTrace(strconv.Itoa(i))))
		}
		g := &Gateway{metrics: mc}
		g.closeIntegrations()
		mc.Close()
		if calls != 1 || len(mc.traces) != 1 || mc.traces[0].TraceID != strconv.Itoa(maxExportTraceRecords) {
			t.Fatalf("exported %d chunks, retained %d traces", calls, len(mc.traces))
		}
	})
}

func TestStudioShutdownDoesNotDeregisterBeforeLateWorkerExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var removed atomic.Bool
		client := newStudioHTTPClient()
		client.Transport = metricsRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			req.Body.Close()
			removed.Store(true)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		gr := &GatewayRegistrar{studioURL: "http://studio.invalid", client: client, done: make(chan struct{}), ctx: ctx, cancel: cancel}
		gr.worker.Go(func() { <-release })
		g := &Gateway{registrar: gr}
		time.AfterFunc(9*time.Second, func() { close(release) })
		start := time.Now()
		g.closeIntegrations()
		if elapsed := time.Since(start); elapsed != 4*time.Second || ctx.Err() == nil {
			t.Errorf("shutdown waited %v for the worker or never canceled it", elapsed)
		}
		gr.worker.Wait()
		synctest.Wait()
		if removed.Load() {
			t.Error("deregistered after the shutdown deadline")
		}
	})
}
