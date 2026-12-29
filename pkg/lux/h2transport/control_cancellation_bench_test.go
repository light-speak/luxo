package h2transport

import (
	"context"
	"net/http"
	"testing"
)

func BenchmarkConnectionResponseBatch(b *testing.B) {
	for _, sample := range []struct {
		name   string
		status int
		size   int
	}{
		{"headers", http.StatusNoContent, 0},
		{"4KiB", http.StatusOK, 4096},
	} {
		b.Run(sample.name, func(b *testing.B) {
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			queue, err := newDataQueue(1, 8192, func([]byte) {})
			if err != nil {
				b.Fatal(err)
			}
			inbox, err := newControlMailbox(1)
			if err != nil {
				b.Fatal(err)
			}
			var wire flushCounter
			wire.Grow(8192)
			writer := newControlWriter(newDataWriter(queue, &wire, 8192))
			writer.done = ctx.Done()
			result := &response{status: sample.status, body: make([]byte, sample.size)}
			command := controlCommand{kind: responseCommand, streamID: 1, response: result}
			b.ReportAllocs()
			for b.Loop() {
				wire.Reset()
				writer.connection = 65535
				if err := queue.open(1, 65535); err != nil {
					b.Fatal(err)
				}
				if _, err := writer.writeCommands(inbox, command, true); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(wire.writes)/float64(b.N), "writes/op")
		})
	}
}
