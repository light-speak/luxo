package load

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"
)

type Call func(context.Context, []byte) ([]byte, error)

type Result struct {
	Success, Failures          uint64
	ElapsedSeconds, Throughput float64
	P50Ns, P95Ns, P99Ns        int64
	FirstError                 string
	HistogramPrecision         string
}

type workerResult struct {
	histogram  Histogram
	failures   uint64
	firstError string
}

func Run(ctx context.Context, call Call, payload []byte, workers int, duration time.Duration) (Result, error) {
	if workers < 1 || workers > 1024 || duration <= 0 {
		return Result{}, errors.New("invalid load settings")
	}
	results := make([]workerResult, workers)
	var wg sync.WaitGroup
	start := time.Now()
	deadline := start.Add(duration)
	for i := range workers {
		wg.Go(func() { results[i] = runWorker(ctx, call, payload, deadline) })
	}
	wg.Wait()
	out := Result{ElapsedSeconds: time.Since(start).Seconds(), HistogramPrecision: "upper bucket bound, <=3.125% width above 64ns"}
	var histogram Histogram
	for i := range results {
		histogram.Merge(&results[i].histogram)
		out.Failures += results[i].failures
		if out.FirstError == "" {
			out.FirstError = results[i].firstError
		}
	}
	out.Success = histogram.count
	out.Throughput = float64(out.Success) / out.ElapsedSeconds
	out.P50Ns = int64(histogram.Quantile(.5))
	out.P95Ns = int64(histogram.Quantile(.95))
	out.P99Ns = int64(histogram.Quantile(.99))
	if out.Failures > 0 {
		return out, errors.New(out.FirstError)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if out.Success == 0 {
		return out, errors.New("no successful requests")
	}
	return out, nil
}

func runWorker(ctx context.Context, call Call, payload []byte, deadline time.Time) workerResult {
	var result workerResult
	for time.Now().Before(deadline) && ctx.Err() == nil {
		request, cancel := context.WithTimeout(ctx, 3*time.Second)
		start := time.Now()
		value, err := call(request, payload)
		if err == nil && !bytes.Equal(value, payload) {
			err = errors.New("response content mismatch")
		}
		elapsed := time.Since(start)
		cancel()
		if err != nil {
			result.failures++
			if result.firstError == "" {
				result.firstError = err.Error()
			}
			break
		}
		result.histogram.Record(elapsed)
	}
	return result
}
