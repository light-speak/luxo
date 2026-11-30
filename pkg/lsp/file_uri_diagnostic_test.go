package lsp

import "testing"

var diagnosticURISink string

func BenchmarkDiagnosticFileURI(b *testing.B) {
	for _, sample := range []struct{ name, path string }{
		{"plain", "/home/source/luxo/origin/main/helper.luxo"},
		{"reserved", "/home/source/luxo #1? %23/origin/main/helper.luxo"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				diagnosticURISink = PathToURI(sample.path)
			}
		})
	}
}
