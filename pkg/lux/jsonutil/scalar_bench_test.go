package jsonutil

import (
	"strings"
	"testing"
)

func BenchmarkParseBool(b *testing.B) {
	for _, tc := range []struct {
		name, raw string
		want      bool
	}{
		{"true", "true", true},
		{"false", "false", false},
		{"leading", " true", true},
		{"trailing", "false\t", false},
		{"padded", " \ttrue\r\n", true},
		{"long", strings.Repeat(" ", 128) + "false" + strings.Repeat("\n", 128), false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := []byte(tc.raw)
			b.ReportAllocs()
			for b.Loop() {
				if got, err := ParseBool(raw); err != nil || got != tc.want {
					b.Fatal(got, err)
				}
			}
		})
	}
}
