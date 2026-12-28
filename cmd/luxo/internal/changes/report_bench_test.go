package changes

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkChangesMatchAPI(b *testing.B) {
	const page = "model Product @noTime { id: Int @id }\napi browse(): [Product] @paginate"
	const rows = " { return [Product { id: 1 }] }"
	const eight = "a: Int, b: Int, c: Int, d: Int, e: Int, f: Int, g: Int, h: Int"
	for _, sample := range []struct {
		name, source string
	}{
		{"unary", "api browse(): Int { return 1 }"},
		{"eightParams", "api browse(" + eight + "): Int { return a }"},
		{"nineParams", "api browse(" + eight + ", i: Int): Int { return a }"},
		{"defaultPage", page + rows},
		{"customPage", page + "(defaultPageSize: 100)" + rows},
		{"eventStream", "event Changed(value: Int)\napi browse(): Int @stream(Changed) { true }"},
		{"nativeStream", "api browse(): Int @stream @native"},
		{"stalePage", page + rows},
		{"sorters", "model Product @noTime @crud(only: [list]) { id: Int @id price: Int @hidden @sortable rating: Int @sortable }"},
	} {
		b.Run(sample.name, func(b *testing.B) {
			dir := compiledProject(b, sample.source)
			s, err := readSnapshot(b.Context(), Input{Directory: dir}, false)
			if err != nil {
				b.Fatal(err)
			}
			name := "browse"
			if sample.name == "sorters" {
				name = "listProducts"
			}
			api, method := s.schema.APIs[name], s.lock.APIs[name]
			valid := sample.name != "stalePage"
			if !valid {
				api.DefaultPageSize++
			}
			b.ReportAllocs()
			for b.Loop() {
				if matchesAPI(s.lock, name, method, api) != valid {
					b.Fatal("unexpected public API validation result")
				}
			}
		})
	}
}

func BenchmarkChangesCompareDirectories(b *testing.B) {
	base := changesProject(b, oldFixture())
	target := changesProject(b, requiredFixture())
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(report.Changes) != 2 {
			b.Fatalf("unexpected offline comparison: %+v / %v", report, err)
		}
		var out bytes.Buffer
		if err := Write(&out, report); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkChangesCompareGit(b *testing.B) {
	dir := changesProject(b, oldFixture())
	gitTest(b, dir, "init", "-q")
	commit := gitSnapshot(b, dir)
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{dir, commit}, Input{dir, ""})
		if err != nil || len(report.Changes) != 0 {
			b.Fatalf("unexpected local Git comparison: %+v / %v", report, err)
		}
	}
}

func BenchmarkChangesComparePublicModels(b *testing.B) {
	var source strings.Builder
	for model := range 16 {
		fmt.Fprintf(&source, "model Product%d @noTime { id: Int @id ", model)
		for field := range 12 {
			fmt.Fprintf(&source, "field%d: Int? ", field)
		}
		source.WriteString("}\n")
	}
	benchmarkMatchingSnapshots(b, source.String())
}

func BenchmarkChangesComparePublicTypes(b *testing.B) {
	benchmarkMatchingSnapshots(b, benchmarkPublicTypes())
}

func benchmarkPublicTypes() string {
	var source strings.Builder
	source.WriteString("enum State { Pending Active Done }\nsealed Status { Ready(state: State) Waiting }\n")
	for i := range 32 {
		fmt.Fprintf(&source, "type Output%d { id: Int label: String state: State amount: Int? status: Status }\n", i)
	}
	return source.String()
}

// Isolate decoding and validation from directory I/O and report generation.
func BenchmarkChangesReadPublicTypes(b *testing.B) {
	dir := compiledProject(b, benchmarkPublicTypes())
	artifacts := make(map[string][]byte)
	for _, name := range []string{lockPath, schemaPath} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			b.Fatal(err)
		}
		artifacts[name] = data
	}
	b.ReportAllocs()
	for b.Loop() {
		lf, doc, err := readContracts(artifacts)
		if err != nil || len(doc.Types) != 32 || len(lf.Enums) != 1 {
			b.Fatalf("unexpected public types snapshot: %v", err)
		}
	}
}

func benchmarkMatchingSnapshots(b *testing.B, source string) {
	b.Helper()
	dir := compiledProject(b, source)
	input := Input{Directory: dir}
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), input, input)
		if err != nil || len(report.Changes) != 0 {
			b.Fatalf("unexpected comparison: %+v / %v", report, err)
		}
	}
}

func BenchmarkChangesCompareRelatedSnapshots(b *testing.B) {
	base := compiledProject(b, relationFixture)
	target := compiledProject(b, strings.Replace(relationFixture, "memberships.team", "memberships.fallback", 1))
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(report.Changes) != 2 || report.Changes[0].ID != "relation-mapping" {
			b.Fatalf("unexpected relation comparison: %+v / %v", report, err)
		}
		var out bytes.Buffer
		if err := Write(&out, report); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkChangesCompareEncryptedSnapshots(b *testing.B) {
	base := compiledProject(b, storageFixture)
	target := compiledProject(b, strings.Replace(storageFixture, `"fixture-private-value"`, `"fixture-private-value" @encrypt`, 1))
	b.ReportAllocs()
	for b.Loop() {
		report, err := Compare(b.Context(), Input{Directory: base}, Input{Directory: target})
		if err != nil || len(report.Changes) != 1 || report.Changes[0].ID != "field-storage" {
			b.Fatalf("unexpected storage comparison: %+v / %v", report, err)
		}
		var out bytes.Buffer
		if err := Write(&out, report); err != nil {
			b.Fatal(err)
		}
	}
}
