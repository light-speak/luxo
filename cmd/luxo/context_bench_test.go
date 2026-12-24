package main

import (
	"io"
	"os"
	"testing"

	"github.com/spf13/cobra"
)

// Include source discovery, analysis and JSON output, excluding process startup.
func BenchmarkCLIContext(b *testing.B) {
	enterCacheGenerationScratch(b)
	if err := os.Mkdir("origin", 0700); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile("origin/stock.luxo", []byte(contextOrders+contextTypes), 0600); err != nil {
		b.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetOut(io.Discard)
	for _, sample := range []struct {
		name string
		args []string
	}{
		{"modules", nil},
		{"index", []string{"stock"}},
		{"declaration", []string{"stock/reduce"}},
		{"name", []string{"reduce"}},
		{"field", []string{"Purchase.units"}},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := runContext(cmd, sample.args); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
