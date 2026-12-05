package load

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHistogramBounds(t *testing.T) {
	for _, n := range []uint64{0, 1, 31, 32, 63, 64, 65, 100, 1000, 1000000, 1000000000} {
		var h Histogram
		h.Record(time.Duration(n))
		upper := h.Quantile(1)
		if upper < time.Duration(n) || upper > time.Duration(float64(n)*1.04+1) {
			t.Fatal(n, upper)
		}
	}
}

func TestLoadRejectsWrongResultsAndErrors(t *testing.T) {
	for _, call := range []Call{
		func(context.Context, []byte) ([]byte, error) { return []byte("wrong"), nil },
		func(context.Context, []byte) ([]byte, error) { return nil, errors.New("failed") },
	} {
		result, err := Run(context.Background(), call, []byte("expected"), 2, 10*time.Millisecond)
		if err == nil || result.Failures == 0 {
			t.Fatal(result, err)
		}
	}
}

func TestSuccessfulLoad(t *testing.T) {
	r, err := Run(context.Background(), func(_ context.Context, b []byte) ([]byte, error) { return b, nil }, []byte("payload"), 2, 10*time.Millisecond)
	if err != nil || r.Success == 0 || r.Failures != 0 || r.Throughput <= 0 {
		t.Fatal(r, err)
	}
}
