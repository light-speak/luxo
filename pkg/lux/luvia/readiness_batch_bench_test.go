package luvia

import (
	"context"
	"strconv"
	"testing"
)

func BenchmarkGatewayReadinessBatch(b *testing.B) {
	for _, count := range []int{2, 8, 9, 32, 128} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			checks := make([]func(context.Context) error, count)
			for i := range checks {
				checks[i] = func(context.Context) error { return nil }
			}
			readiness := gatewayReadiness{checks: checks}
			b.ReportAllocs()
			for b.Loop() {
				batch := &readinessCheckBatch{
					result: readinessCheckResult{probeContext: context.Background()},
					cancel: func() {},
				}
				if !readiness.probeBatch(batch) {
					b.Fatal("available batch returned not ready")
				}
			}
		})
	}
}
