package lsp

import (
	"strings"
	"testing"
)

func timeCompletionFixture(typ, body string) (*Server, *Document, Position) {
	server, output := newTestServer()
	const uri = "file:///nullable_time.luxo"
	source := "api probe(value: " + typ + "): Int {\n" + body + "\n  return 0\n}\n"
	head, tail, _ := strings.Cut(source, "<cursor>")
	openDoc(server, output, uri, head+tail)
	position := Position{Line: strings.Count(head, "\n"), Character: len(head) - strings.LastIndexByte(head, '\n') - 1}
	return server, server.docs.Get(uri), position
}

func BenchmarkNullableTimeMemberCompletion(b *testing.B) {
	for _, sample := range []struct{ name, typ, body string }{
		{"ordinary", "DateTime", "  val item = value.<cursor>"},
		{"safe", "DateTime?", "  val item = value?.<cursor>"},
		{"unguarded", "DateTime?", "  val item = value.<cursor>"},
		{"guarded-incomplete", "DateTime?", "  if value != null {\n    val item = value.<cursor>\n  }"},
		{"guarded-complete", "DateTime?", "  if value != null {\n    val item = value.<cursor>year\n  }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			server, doc, position := timeCompletionFixture(sample.typ, sample.body)
			b.ReportAllocs()
			for b.Loop() {
				server.getCompletions(doc, position)
			}
		})
	}
}

// Measure construction independently from lookups on a running server.
func BenchmarkBuildMemberHints(b *testing.B) {
	b.Run("completion", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if len(buildCollectionMethodCompletions()) == 0 {
				b.Fatal("missing member suggestions")
			}
		}
	})
	b.Run("hover", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if buildCommonMemberDescriptions()["size"] == "" {
				b.Fatal("missing collection description")
			}
		}
	})
}

func BenchmarkStringMemberHints(b *testing.B) {
	for _, name := range []string{"trim", "toInt", "size", "where"} {
		b.Run("hover_"+name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if memberMethodDescription(name) == "" {
					b.Fatal("missing member hint")
				}
			}
		})
	}
	b.Run("completion", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if len(getCollectionMethodCompletions()) == 0 {
				b.Fatal("missing member suggestions")
			}
		}
	})
}
