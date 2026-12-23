package jsonutil

import (
	"strings"
	"testing"
)

func BenchmarkCaptureScalar(b *testing.B) {
	for _, sample := range []struct{ name, document string }{
		{"first", "{\"id\":2}"},
		{"duplicate", "{\"id\":null,\"id\":2}"},
		{"depth128", "{\"id\":" + strings.Repeat("[", 128) + "1" + strings.Repeat("]", 128) + ",\"id\":2}"},
	} {
		raw := []byte(sample.document)
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var id []byte
				err := VisitObject(raw, func(_, value []byte) error {
					return CaptureScalar(&id, value)
				})
				if err != nil || string(id) != "2" {
					b.Fatal("invalid scalar capture")
				}
			}
		})
	}
}
