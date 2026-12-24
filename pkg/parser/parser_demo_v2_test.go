package parser

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"testing"

	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/token"
)

//go:embed testdata/compiler-demo-v2.luxo
var compilerDemoV2 string

func compilerDemoV2Tokens(t testing.TB) []token.Token {
	t.Helper()
	const wantSHA = "7b78de3520c10327c19db0d8692277bc67c3e23a64f1e8d07280ab2665333025"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(compilerDemoV2))); got != wantSHA {
		t.Fatalf("parser benchmark input changed SHA-256: %s", got)
	}
	tokens, lexErrors := lexer.New(compilerDemoV2, "demo-v2.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := New(tokens).Parse("demo-v2.luxo")
	if len(parseErrors) != 0 {
		t.Fatal(parseErrors)
	}
	if len(file.Models) != 20 || len(file.APIs) != 66 || len(file.Functions) != 6 {
		t.Fatalf("parser demo returned %d models, %d APIs, and %d functions", len(file.Models), len(file.APIs), len(file.Functions))
	}
	return tokens
}

func TestCompilerDemoV2ParsesWithoutDiagnostics(t *testing.T) {
	compilerDemoV2Tokens(t)
}

// BenchmarkParseDemoFileV2 measures accepted syntax on the versioned corpus.
func BenchmarkParseDemoFileV2(b *testing.B) {
	tokens := compilerDemoV2Tokens(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, parseErrors := New(tokens).Parse("demo-v2.luxo"); len(parseErrors) != 0 {
			b.Fatal(parseErrors)
		}
	}
}
