package lsp

import (
	"path/filepath"
	"testing"
)

func BenchmarkEditorAnalysisDiagnostics(b *testing.B) {
	const uri = "file:///luxo-lsp-benchmark.luxo"
	for _, sample := range []struct{ name, source string }{
		{"clean", `api calc(value: Int): Int { return value }`},
		{"fullwidth", `api calc(text: String = "中文🙂", value：Int): Int { return value }`},
	} {
		b.Run(sample.name, func(b *testing.B) {
			store := NewDocumentStore()
			store.Open(uri, 1, sample.source)
			b.Cleanup(func() {
				store.debounceMu.Lock()
				defer store.debounceMu.Unlock()
				if store.debounceTimer != nil {
					store.debounceTimer.Stop()
				}
			})
			version := 1
			b.ReportAllocs()
			for b.Loop() {
				version++
				store.Update(uri, version, sample.source)
				store.analyzeAll()
				_ = store.Get(uri).Diagnostics()
			}
		})
	}
}

func BenchmarkEditorContractRefresh(b *testing.B) {
	root := b.TempDir()
	file := filepath.Join(root, "origin", "shop.luxo")
	uri := PathToURI(file)
	writeEditorContractBaseline(b, root, file, editorContractBaseline)
	store := NewDocumentStore()
	store.Open(uri, 1, editorContractBreaking)
	b.Cleanup(func() {
		store.debounceMu.Lock()
		defer store.debounceMu.Unlock()
		if store.debounceTimer != nil {
			store.debounceTimer.Stop()
		}
	})
	b.ReportAllocs()
	for b.Loop() {
		store.saved(uri)
		store.analyzeAll()
		_ = store.Get(uri).Diagnostics()
	}
}
