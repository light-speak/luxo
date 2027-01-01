package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type prefixFixture struct {
	root  string
	keys  expectedSamples
	sides [2][]string
}

func prFixture(t *testing.T, base, head string) prefixFixture {
	f := prefixFixture{root: benchmarkTempDir(t)}
	f.sides = [2][]string{strings.Fields(base), strings.Fields(head)}
	for side, dest := range []*[]sampleKey{&f.keys.Base, &f.keys.Head} {
		for _, name := range f.sides[side] {
			*dest = append(*dest, sampleKey{"pkg/test", "Benchmark" + name + "-2"})
		}
	}
	data, err := json.Marshal(f.keys)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, "expected.json", string(data))
	return f
}

func (f prefixFixture) put(t *testing.T, name, contents string) {
	t.Helper()
	writeFixture(t, filepath.Join(f.root, "benchmark-"+name), contents)
}

func (f prefixFixture) get(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.root, "benchmark-"+name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f prefixFixture) emit(t *testing.T, n int, metric func(string, string, int) string) {
	t.Helper()
	for i, rev := range []string{"base", "head"} {
		var log strings.Builder
		for pass := 1; pass <= n; pass++ {
			log.WriteString("goos: linux\ngoarch: amd64\npkg: github.com/light-speak/luxo/pkg/test\ncpu: Unit CPU\n")
			for _, name := range f.sides[i] {
				v := metric(rev, name, pass)
				if v != "" {
					fmt.Fprintf(&log, "Benchmark%s-2 55 %s\n", name, v)
				}
			}
			fmt.Fprintf(&log, "PASS\n# luxo-pair %d\n", pass)
		}
		f.put(t, "raw-primary-"+rev+".txt", log.String())
	}
}

func (f prefixFixture) step(t *testing.T, n int) string {
	t.Helper()
	var out bytes.Buffer
	if err := run([]string{"--pr-progress", fmt.Sprint(n), f.root}, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

const flatSample = "100 ns/op 0 B/op 0 allocs/op"

func mixedSample(rev, name string, n int) string {
	switch name {
	case "A/do[+]":
		if n > 6 {
			return ""
		}
	case "A/after", "Time":
		if rev == "head" {
			return "106 ns/op 0 B/op 0 allocs/op"
		}
	case "Memory":
		if rev == "head" {
			return "20 ns/op 1 B/op 0 allocs/op"
		}
	case "Extra":
		return flatSample + " 8 msg/s"
	case "Late":
		if n > 7 {
			return ""
		}
		if n == 1 && rev == "base" {
			return "10 ns/op 0 B/op 0 allocs/op"
		}
	}
	return flatSample
}

func TestPRProgressSeparatesProofFromFullMeasurements(t *testing.T) {
	const all = "A/do[+] A/before A/after Time Memory Extra Late"
	f := prFixture(t, all+" Removed", all+" Added")
	for n := 6; n <= 10; n++ {
		f.emit(t, n, mixedSample)
		f.step(t, n)
		if n == 10 {
			break
		}
		batch := f.get(t, "pr-next.tsv")
		if strings.Contains(batch, "do") || strings.Contains(batch, "Late") != (n == 6) {
			t.Fatal(batch)
		}
		for _, s := range []string{"before", "after", "Time", "Memory", "Extra", "Removed", "Added"} {
			if !strings.Contains(batch, s) {
				t.Fatalf("lost %s in %s", s, batch)
			}
		}
	}
	f.checkProofs(t)
	f.verifyFullSamples(t)
}

func (f prefixFixture) checkProofs(t *testing.T) {
	t.Helper()
	var proofs []prProof
	if err := json.Unmarshal([]byte(f.get(t, "pr-bounds.json")), &proofs); err != nil {
		t.Fatal(err)
	}
	if len(proofs) != 2 || proofs[0].Pairs != 6 || proofs[0].Name != "BenchmarkA/do[+]-2" ||
		proofs[0].Package != "pkg/test" || proofs[1].Pairs != 7 || proofs[1].Name != "BenchmarkLate-2" ||
		proofs[1].BaseMin != (reading{100, 0, 0}) || proofs[1].HeadMax != proofs[1].BaseMin {
		t.Fatalf("%+v", proofs)
	}
}

func (f prefixFixture) verifyFullSamples(t *testing.T) {
	t.Helper()
	verify := []string{"--verify", filepath.Join(f.root, "benchmark-pr-complete.json")}
	for _, side := range []string{"base", "head"} {
		filtered := f.get(t, "primary-"+side+".txt")
		if strings.Contains(filtered, "# luxo-pair") || strings.Contains(filtered, "BenchmarkLate-") || strings.Contains(filtered, "do[+]") ||
			strings.Count(filtered, "BenchmarkMemory-2") != 10 || strings.Count(f.get(t, "raw-primary-"+side+".txt"), "BenchmarkLate-2") != 7 {
			t.Fatal(filtered)
		}
		verify = append(verify, filepath.Join(f.root, "benchmark-primary-"+side+".txt"))
	}
	if err := run(verify, io.Discard); err != nil {
		t.Fatal(err)
	}
	verify[1] = filepath.Join(f.root, "benchmark-expected.json")
	if err := run(verify, io.Discard); err == nil {
		t.Fatal("raw plan must not pass the strict gate with missing measurements")
	}
}

func TestPRProgressRetainsAPairedWitness(t *testing.T) {
	for _, names := range []string{"One", "One Two"} {
		f := prFixture(t, names, names)
		f.emit(t, 6, func(_, _ string, _ int) string { return flatSample })
		f.step(t, 6)
		next := f.get(t, "pr-next.tsv")
		if !strings.Contains(next, "Benchmark") || strings.Contains(next, "|") {
			t.Fatal(next)
		}
	}
}

func TestPRProgressKeepsMatcherDependencies(t *testing.T) {
	const short, long, sibling = "URI//", "URI///a%20b?q=1", "URI//?"
	const after, before, detail = "Fixture/after", "Fixture/before", "Fixture/before/detail"
	const uri = short + " " + long + " " + sibling
	const fixture = after + " " + before + " " + detail
	for _, tc := range []struct {
		name, base, head, active, kept string
	}{
		{"retained prefix", uri, uri, short, short + " " + long},
		{"retained descendant", uri, uri, long, long},
		{"unpaired prefix", uri, long + " " + sibling, "", short + " " + long},
		{"retained fixture companion", fixture, fixture, after, fixture},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := prFixture(t, "Anchor "+tc.base, "Anchor "+tc.head)
			f.emit(t, 10, func(side, name string, n int) string {
				if n > 6 && name != "Anchor" && !strings.Contains(" "+tc.kept+" ", " "+name+" ") {
					return ""
				}
				if side == "head" && (name == "Anchor" || name == tc.active) {
					return "120 ns/op 0 B/op 0 allocs/op"
				}
				return flatSample
			})
			f.step(t, 10)
		})
	}
}

func TestPRProgressRejectsMissingOrRepeatedMatcherDependency(t *testing.T) {
	const short, long = "URI//", "URI///a%20b?q=1"
	for _, tc := range []struct{ replacement, errorText string }{
		{"", "unexpected PR measurement count in pair 7"},
		{"Benchmark" + short + "-2 55 100 ns/op 0 B/op 0 allocs/op\n", "unexpected or repeated PR measurement in pair 7"},
	} {
		t.Run(tc.errorText, func(t *testing.T) {
			f := prFixture(t, short+" "+long, short+" "+long)
			f.emit(t, 7, func(side, name string, _ int) string {
				if side == "head" && name == short {
					return "120 ns/op 0 B/op 0 allocs/op"
				}
				return flatSample
			})
			const boundary = "# luxo-pair 6\n"
			before, after, found := strings.Cut(f.get(t, "raw-primary-base.txt"), boundary)
			if !found {
				t.Fatal("fixture is missing the sixth pair")
			}
			row := "Benchmark" + long + "-2 55 " + flatSample + "\n"
			f.put(t, "raw-primary-base.txt", before+boundary+strings.Replace(after, row, tc.replacement, 1))
			err := run([]string{"--pr-progress", "7", f.root}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.errorText) {
				t.Fatalf("replay error = %v, want %q", err, tc.errorText)
			}
		})
	}
}

func TestPRProgressRejectsBadEvidence(t *testing.T) {
	for _, c := range []struct{ name, from, to string }{
		{"missing boundary", "# luxo-pair 1\n", ""},
		{"misnumbered boundary", "# luxo-pair 2", "# luxo-pair 3"},
		{"duplicate boundary", "# luxo-pair 1", "# luxo-pair 1\n# luxo-pair 2"},
		{"unfinished invocation", "PASS\n# luxo-pair 1", "# luxo-pair 1\nPASS"},
		{"unterminated round", "# luxo-pair 6\n", ""},
		{"earlier failure", "PASS", "FAIL"},
		{"incomplete", "PASS\n", ""},
		{"restart before pass", "BenchmarkTwo", "pkg: github.com/light-speak/luxo/pkg/test\nBenchmarkTwo"},
		{"trailing run", "# luxo-pair 6", "# luxo-pair 6\nPASS"},
		{"unexpected", "BenchmarkOne", "BenchmarkOther"},
		{"repeated", "BenchmarkOne", "BenchmarkTwo"},
		{"assumption", "goos: linux", "Unit sec/op assume=normal\ngoos: linux"},
		{"time assumption tabs", "goos: linux", "Unit\tns/op assume=normal\ngoos: linux"},
		{"invalid suffix", "BenchmarkOne-2", "BenchmarkOne-22"},
		{"duplicate metric", "0 B/op", "0 B/op 0 B/op"},
		{"malformed", "100 ns/op", "NaN ns/op"},
		{"missing metric", "0 B/op", ""},
		{"different CPU", "Unit CPU", "Another CPU"},
		{"missing platform", "goos: linux\n", ""},
		{"extra data", "PASS", "PASS\nBenchmarkOne-2 1 " + flatSample + "\nPASS"},
		{"partial", "BenchmarkOne-2 55 " + flatSample + "\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := prFixture(t, "One Two", "One Two")
			f.emit(t, 6, func(_, _ string, _ int) string { return flatSample })
			data := f.get(t, "raw-primary-base.txt")
			f.put(t, "raw-primary-base.txt", strings.Replace(data, c.from, c.to, 1))
			if err := run([]string{"--pr-progress", "6", f.root}, io.Discard); err == nil {
				t.Fatal("accepted invalid evidence")
			}
		})
	}
}

func TestPRProgressNeverAcceptsMissingOrFabricatedTails(t *testing.T) {
	for _, bad := range []string{"short", "long"} {
		f := prFixture(t, "Keep Stop", "Keep Stop")
		f.emit(t, 10, func(side, key string, n int) string {
			if key == "Stop" && n > 6 && !(bad == "long" && n == 7) {
				return ""
			}
			if key == "Keep" && n > 6 && bad == "short" {
				return ""
			}
			if side == "head" && key == "Keep" {
				return "120 ns/op 0 B/op 0 allocs/op"
			}
			return flatSample
		})
		if err := run([]string{"--pr-progress", "10", f.root}, io.Discard); err == nil {
			t.Fatal("accepted " + bad + " history")
		}
	}
}

func TestPRProgressRejectsUnusablePlan(t *testing.T) {
	noLogs := prFixture(t, "One", "One")
	for _, args := range [][]string{
		{"--pr-progress"},
		{"--pr-progress", "five", noLogs.root},
		{"--pr-progress", "5", noLogs.root},
		{"--pr-progress", "11", noLogs.root},
		{"--pr-progress", "6", filepath.Join(noLogs.root, "missing")},
		{"--pr-progress", "6", noLogs.root},
	} {
		if err := run(args, io.Discard); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	for _, bad := range [][2]string{{"", "A"}, {"A", "B"}, {"A A", "A"}} {
		f := prFixture(t, bad[0], bad[1])
		if err := run([]string{"--pr-progress", "6", f.root}, io.Discard); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestPRProgressExtraCompleteRun(t *testing.T) {
	f := prFixture(t, "One", "One")
	f.emit(t, 7, func(_, _ string, _ int) string { return flatSample })
	err := run([]string{"--pr-progress", "6", f.root}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "after pair 6") {
		t.Fatalf("expected excess pair, got %v", err)
	}
}

func TestPRProgressPropagatesFileErrors(t *testing.T) {
	for _, path := range []string{"pr-next.tsv", "primary-base.txt", "pr-complete.json", "pr-bounds.json"} {
		f := prFixture(t, "One", "One")
		n := 10
		if path == "pr-next.tsv" {
			n = 6
		}
		f.emit(t, n, func(_, _ string, _ int) string { return flatSample })
		if err := os.Mkdir(filepath.Join(f.root, "benchmark-"+path), 0o755); err != nil {
			t.Fatal(err)
		}
		err := run([]string{"--pr-progress", fmt.Sprint(n), f.root}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("missing write failure for %s: %v", path, err)
		}
	}
}

func TestPRProgressRejectsMeasurementsMovedBetweenPairs(t *testing.T) {
	const a = "BenchmarkOne-2 55 " + flatSample + "\n"
	const b = "BenchmarkTwo-2 55 " + flatSample + "\n"
	const header = "goos: linux\ngoarch: amd64\npkg: github.com/light-speak/luxo/pkg/test\ncpu: Unit CPU\n"
	for _, sep := range []string{"", "PASS\n" + header} {
		f := prFixture(t, "One Two", "One Two")
		f.emit(t, 6, func(_, _ string, _ int) string { return flatSample })
		// Leave the flattened total and key order valid across the first two rounds.
		data := strings.Replace(f.get(t, "raw-primary-base.txt"), a, "", 1)
		f.put(t, "raw-primary-base.txt", strings.Replace(data, a+b, a+b+sep+a, 1))
		if err := run([]string{"--pr-progress", "6", f.root}, io.Discard); err == nil {
			t.Error("accepted missing evidence in one pair compensated by the next")
		}
	}
}

func TestPRProgressMultipleInvocationsPerPair(t *testing.T) {
	const header = "goos: linux\ngoarch: amd64\npkg: github.com/light-speak/luxo/pkg/test\ncpu: Unit CPU\n"
	f := prFixture(t, "One Two", "One Two")
	f.emit(t, 6, func(_, _ string, _ int) string { return flatSample })
	data := f.get(t, "raw-primary-head.txt")
	f.put(t, "raw-primary-head.txt", strings.ReplaceAll(data, "BenchmarkTwo", "PASS\nPASS\n"+header+"BenchmarkTwo"))
	f.step(t, 6)
}
