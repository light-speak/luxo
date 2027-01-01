package main

import (
	"io"
	"strings"
	"testing"
)

const targetedPlatform = "goos: linux\ngoarch: amd64\n"

func TestConfirmationTargetsReportUniqueCanonicalLeaves(t *testing.T) {
	primary := targetedPlatform +
		targetedCSV("pkg/semantic", "Analyze/Options=a+b#01-2", "+5.01%", "+1.00%", "~") +
		targetedCSV("pkg/lux/cache", "EncodeEvent/size=10-2", "~", "~", "+1.00%") +
		targetedCSV("pkg/semantic", "Analyze/Clean-2", "~", "~", "~") +
		targetedCSV("pkg/semantic", "Analyze/Bare-2", "+5.01%", "~", "~")

	var output strings.Builder
	if err := run([]string{"--confirmation-targets", writeRunInput(t, primary)}, &output); err != nil {
		t.Fatal(err)
	}
	want := "pkg/lux/cache\tBenchmarkEncodeEvent/size=10-2\n" +
		"pkg/semantic\tBenchmarkAnalyze/Bare-2\n" +
		"pkg/semantic\tBenchmarkAnalyze/Options=a+b#01-2\n"
	if got := output.String(); got != want {
		t.Fatalf("target list = %q, want %q", got, want)
	}

	clean := targetedPlatform + targetedCSV("pkg/semantic", "Analyze-2", "+5.00%", "~", "~")
	output.Reset()
	if err := run([]string{"--confirmation-targets", writeRunInput(t, clean)}, &output); err != nil || output.Len() != 0 {
		t.Fatalf("clean target list = %q, error = %v", output.String(), err)
	}
}

func TestConfirmationTargetsIncludePairedFixtureContexts(t *testing.T) {
	const pkg = "pkg/lux/api"
	primary := targetedPlatform +
		targetedCSV(pkg, "BinaryJSONDocuments/128/typed-2", "+6%", "~", "~") +
		targetedCSV(pkg, "BinaryJSONDocuments/128/boxed-2", "~", "~", "~") +
		targetedCSV(pkg, "OtherJSONDocuments/128/typed-2", "+6%", "~", "~") +
		targetedCSV(pkg, "OtherJSONDocuments/128/boxed-2", "~", "~", "~") +
		targetedCSV("pkg/lux/codec", "BinaryJSONDocuments/128/typed-2", "+6%", "~", "~") +
		targetedCSV("pkg/lux/codec", "BinaryJSONDocuments/128/boxed-2", "~", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONValue/list0/after-2", "+7.70%", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONValue/list0/before-2", "~", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONValue/stringList1/after-2", "+7.55%", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONValue/stringList1/before-2", "+5.10%", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONFloat/16/After-2", "+6%", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONFloat/16/Before-2", "~", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONFloat/1/after-2", "+6%", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONFloat/1/Before-2", "~", "~", "~") +
		targetedCSV(pkg, "CanonicalJSONFloat/128/before-2", "~", "~", "~") +
		targetedCSV("pkg/lux/codec", "CanonicalJSONFloat/1/before-2", "~", "~", "~") +
		targetedCSV(pkg, "Variant/before/typed-2", "~", "~", "~") +
		targetedCSV(pkg, "Variant/after/typed-2", "+6%", "~", "~")

	var output strings.Builder
	if err := run([]string{"--confirmation-targets", writeRunInput(t, primary)}, &output); err != nil {
		t.Fatal(err)
	}
	const want = "pkg/lux/api\tBenchmarkBinaryJSONDocuments/128/boxed-2\n" +
		"pkg/lux/api\tBenchmarkBinaryJSONDocuments/128/typed-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONFloat/1/after-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONFloat/16/After-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONFloat/16/Before-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONValue/list0/after-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONValue/list0/before-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONValue/stringList1/after-2\n" +
		"pkg/lux/api\tBenchmarkCanonicalJSONValue/stringList1/before-2\n" +
		"pkg/lux/api\tBenchmarkOtherJSONDocuments/128/typed-2\n" +
		"pkg/lux/api\tBenchmarkVariant/after/typed-2\n" +
		"pkg/lux/codec\tBenchmarkBinaryJSONDocuments/128/typed-2\n"
	if got := output.String(); got != want {
		t.Fatalf("target list = %q, want %q", got, want)
	}
}

func TestConfirmationContextRequiresAllPrimaryMetrics(t *testing.T) {
	const pkg = "pkg/lux/api"
	primary := mustEvaluate(t, targetedPlatform+
		targetedCSV(pkg, "CanonicalJSONValue/list0/after-2", "+7.70%", "~", "~")+
		targetedCSV(pkg, "CanonicalJSONValue/list0/before-2", "~", "~", "~")+
		targetedCSV(pkg, "CanonicalJSONValue/stringList1/after-2", "+7.55%", "~", "~")+
		targetedCSV(pkg, "CanonicalJSONValue/stringList1/before-2", "~", "~", "~"))
	const prefix = "github.com/light-speak/luxo/" + pkg
	delete(primary.Comparisons, comparisonKey{prefix, "CanonicalJSONValue/stringList1/before-2", "allocs/op"})
	got, err := confirmationCases(primary)
	_, complete := got[costKey{Package: prefix, Benchmark: "CanonicalJSONValue/list0/before-2"}]
	_, incomplete := got[costKey{Package: prefix, Benchmark: "CanonicalJSONValue/stringList1/before-2"}]
	if err != nil || !complete || incomplete || len(got) != 3 {
		t.Fatalf("target set = %v, error = %v", got, err)
	}
}

func TestConfirmationTargetsIncludeMatcherDependencies(t *testing.T) {
	const pkg = "pkg/lux/h2transport"
	const short, long, sibling = "URI//-2", "URI///a%20b?q=1-2", "URI//?-2"
	const after, before, detail = "Fixture/after-2", "Fixture/before-2", "Fixture/before/detail-2"
	primary := writeRunInput(t, targetedPlatform+
		targetedCSV(pkg, short, "+6%", "~", "~")+
		targetedCSV(pkg, long, "~", "~", "~")+
		targetedCSV(pkg, sibling, "~", "~", "~")+
		targetedCSV(pkg, after, "+6%", "~", "~")+
		targetedCSV(pkg, before, "~", "~", "~")+
		targetedCSV(pkg, detail, "~", "~", "~")+
		targetedCSV("pkg/lux/api", long, "~", "~", "~"))
	var output strings.Builder
	err := run([]string{"--confirmation-targets", primary}, &output)
	want := ""
	for _, name := range []string{after, before, detail, short, long} {
		want += pkg + "\tBenchmark" + name + "\n"
	}
	if err != nil || output.String() != want {
		t.Fatalf("target list = %q, want %q (error %v)", output.String(), want, err)
	}
	const clean = "~"
	confirmation := targetedPlatform
	for _, name := range []string{short, long, after, before, detail} {
		confirmation += targetedCSV(pkg, name, clean, clean, clean)
	}
	args := []string{"--targeted-confirmation", primary, writeRunInput(t, confirmation)}
	if err := run(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	args[2] = writeRunInput(t, strings.Replace(confirmation, targetedCSV(pkg, long, clean, clean, clean), "", 1))
	if err := run(args, io.Discard); err == nil || !strings.Contains(err.Error(), "comparison sets differ") {
		t.Fatalf("omitted matching descendant was not rejected: %v", err)
	}
}

func TestConfirmationTargetsRejectUnusableMatcherDependency(t *testing.T) {
	const pkg = "pkg/lux/h2transport"
	const malformed = "URI/short/bad name-2"
	path := writeRunInput(t, targetedPlatform+
		targetedCSV(pkg, "URI/short-2", "+6%", "~", "~")+
		targetedCSV(pkg, malformed, "~", "~", "~"))
	var output strings.Builder
	err := run([]string{"--confirmation-targets", path}, &output)
	if err == nil || !strings.Contains(err.Error(), malformed) || output.Len() != 0 {
		t.Fatalf("invalid matching descendant = %q, error = %v", output.String(), err)
	}
}

func TestTargetedConfirmationRequiresContextButPreservesOriginalHits(t *testing.T) {
	const pkg = "pkg/lux/api"
	const before = "CanonicalJSONValue/list0/before-2"
	const after = "CanonicalJSONValue/list0/after-2"
	primary := writeRunInput(t, targetedPlatform+
		targetedCSV(pkg, before, "~", "~", "~")+
		targetedCSV(pkg, after, "+7.70%", "~", "~"))

	for _, tt := range []struct {
		name, beforeCSV, afterTime, afterBytes, wantError string
	}{
		{"different metric and context only", targetedCSV(pkg, before, "+6%", "~", "~"), "~", "+1%", ""},
		{"same metric on target", targetedCSV(pkg, before, "~", "~", "~"), "+6%", "~", "performance gate rejected 1 regression(s)"},
		{"omitted context", "", "+6%", "~", "comparison sets differ"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			confirmation := writeRunInput(t, targetedPlatform+tt.beforeCSV+
				targetedCSV(pkg, after, tt.afterTime, tt.afterBytes, "~"))
			var output strings.Builder
			err := run([]string{"--targeted-confirmation", primary, confirmation}, &output)
			if tt.wantError == "" {
				if err != nil || strings.Contains(output.String(), "confirmed performance regression") {
					t.Fatalf("context-only regression blocked targeted gate: %q, error = %v", output.String(), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("targeted gate output = %q, error = %v, want %q", output.String(), err, tt.wantError)
			}
			if tt.afterTime == "+6%" && tt.beforeCSV != "" && !strings.Contains(output.String(), after+" sec/op") {
				t.Fatalf("missing confirmed target in %q", output.String())
			}
		})
	}
}

func TestConfirmationTargetsRejectUnusableIdentities(t *testing.T) {
	for _, test := range []struct {
		name string
		pkg  string
		leaf string
	}{
		{"outside module", "other.example/luxo/pkg/semantic", "Analyze-2"},
		{"outside package tree", "github.com/light-speak/luxo/scripts/benchgate", "Analyze-2"},
		{"parent path", "github.com/light-speak/luxo/pkg/../pkg/semantic", "Analyze-2"},
		{"package delimiter", "github.com/light-speak/luxo/pkg/lux\tother", "Analyze-2"},
		{"unsafe path", "github.com/light-speak/luxo/pkg/lux:other", "Analyze-2"},
		{"unmapped adapter path", "github.com/light-speak/luxo/pkg/lux/cache/redis", "Analyze-2"},
		{"missing cpu", "github.com/light-speak/luxo/pkg/semantic", "Analyze"},
		{"different cpu", "github.com/light-speak/luxo/pkg/semantic", "Analyze-8"},
		{"missing benchmark function", "github.com/light-speak/luxo/pkg/semantic", "-2"},
		{"unusable function", "github.com/light-speak/luxo/pkg/semantic", "A|B-2"},
		{"leaf delimiter", "github.com/light-speak/luxo/pkg/semantic", "Analyze/A\r\nB-2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			valid := targetedCSV("pkg/codegen", "Compile-2", "+6%", "~", "~")
			invalid := strings.Replace(
				targetedCSV("pkg/semantic", test.leaf, "+6%", "~", "~"),
				"pkg: github.com/light-speak/luxo/pkg/semantic", "pkg: "+test.pkg, 1,
			)
			var output strings.Builder
			path := writeRunInput(t, targetedPlatform+valid+invalid)
			if err := run([]string{"--confirmation-targets", path}, &output); err == nil || output.Len() != 0 {
				t.Fatalf("accepted invalid target with output %q: %v", output.String(), err)
			}
		})
	}
}

func TestTargetedConfirmationPreservesTwoHits(t *testing.T) {
	primary := writeRunInput(t, targetedPlatform+
		targetedCSV("pkg/semantic", "Analyze-2", "+6%", "~", "~")+
		targetedCSV("pkg/semantic", "Other-2", "~", "+1%", "~")+
		targetedCSV("pkg/codegen", "Clean-2", "~", "~", "~"))

	for _, test := range []struct {
		name      string
		time      string
		bytes     string
		wantError bool
		wantText  string
	}{
		{"noise", "~", "~", false, "unconfirmed performance variation"},
		{"different metric", "~", "+1%", false, "unconfirmed performance variation"},
		{"same metric", "+7%", "~", true, "confirmed performance regression"},
	} {
		t.Run(test.name, func(t *testing.T) {
			confirmation := writeRunInput(t, targetedPlatform+
				targetedCSV("pkg/semantic", "Analyze-2", test.time, test.bytes, "~")+
				targetedCSV("pkg/semantic", "Other-2", "~", "~", "~"))
			var output strings.Builder
			err := run([]string{"--targeted-confirmation", primary, confirmation}, &output)
			if (err != nil) != test.wantError || !strings.Contains(output.String(), test.wantText) {
				t.Fatalf("targeted confirmation output = %q, error = %v", output.String(), err)
			}
			if err == nil && !strings.Contains(output.String(), "primary 3 time and 6 allocation comparisons; targeted confirmation 2 time and 4 allocation comparisons") {
				t.Fatalf("targeted confirmation summary = %q", output.String())
			}
		})
	}
}

func TestTargetedConfirmationRejectsInexactEvidence(t *testing.T) {
	first := targetedCSV("pkg/semantic", "Analyze-2", "+6%", "~", "~")
	second := targetedCSV("pkg/semantic", "Other-2", "~", "+1%", "~")
	clean := targetedCSV("pkg/semantic", "Clean-2", "~", "~", "~")
	invalid := targetedCSV("pkg/semantic", "Analyze-8", "+6%", "~", "~")
	for _, test := range []struct {
		name    string
		primary string
		confirm string
		want    string
	}{
		{"omitted", targetedPlatform + first + second, targetedPlatform + first, "comparison sets differ"},
		{"extra", targetedPlatform + first + clean, targetedPlatform + first + clean, "comparison sets differ"},
		{"replacement", targetedPlatform + first + second, targetedPlatform + first + clean, "comparison sets differ"},
		{"clean primary", targetedPlatform + clean, targetedPlatform + clean, "requires primary regression candidates"},
		{"invalid target", targetedPlatform + invalid, targetedPlatform + invalid, "invalid confirmation target"},
		{"different platform", targetedPlatform + first, "goos: darwin\ngoarch: arm64\n" + first, "platform"},
		{"missing platform", targetedPlatform + first, first, "platform"},
		{"missing both platforms", first, first, "platform"},
		{"partial platform", "goos: linux\n" + first, "goos: linux\n" + first, "platform"},
		{"missing unit", targetedPlatform + first, targetedPlatform + first[:strings.Index(first, ",allocs/op,")], "missing paired allocs/op"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := run([]string{"--targeted-confirmation", writeRunInput(t, test.primary), writeRunInput(t, test.confirm)}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("targeted confirmation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestTargetedConfirmationHonorsApprovedCostBounds(t *testing.T) {
	primary := writeRunInput(t, targetedPlatform+compilerCostCSV("~", 256, 2)+
		targetedCSV("pkg/codegen", "Compile-2", "~", "~", "~"))
	for _, test := range []struct {
		name      string
		increase  float64
		wantError bool
		want      string
	}{
		{"approved", 11280, false, "approved allocation cost"},
		{"above bound", 11281, true, "sample approval blocked"},
	} {
		t.Run(test.name, func(t *testing.T) {
			confirmation := writeRunInput(t, targetedPlatform+compilerCostCSV("~", test.increase, 2))
			var output strings.Builder
			err := run([]string{"--targeted-confirmation", "--approved-costs", "approved-costs.json", "--base-sha", approvedBase, primary, confirmation}, &output)
			if (err != nil) != test.wantError || !strings.Contains(output.String(), test.want) {
				t.Fatalf("approval output = %q, error = %v", output.String(), err)
			}
		})
	}
}

func TestTargetedConfirmationCLIRejectsIncompleteOrConflictingOptions(t *testing.T) {
	primary := writeRunInput(t, targetedPlatform+targetedCSV("pkg/semantic", "Analyze-2", "+6%", "~", "~"))
	for _, args := range [][]string{
		{"--confirmation-targets"},
		{"--confirmation-targets", primary, primary},
		{"--targeted-confirmation", primary},
		{"--targeted-confirmation", primary, primary, primary},
		{"--requires-confirmation", "--confirmation-targets", primary},
		{"--targeted-confirmation", "--confirmation-targets", primary, primary},
		{"--targeted-confirmation", "--requires-confirmation", primary, primary},
		{"--confirmation-targets", "missing.csv"},
		{"--targeted-confirmation", "missing.csv", primary},
		{"--targeted-confirmation", primary, "missing.csv"},
	} {
		if err := run(args, io.Discard); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if err := run([]string{"--confirmation-targets", primary}, errorWriter{}); err == nil || !strings.Contains(err.Error(), "write failure") {
		t.Fatalf("target output error = %v", err)
	}
}

func targetedCSV(pkg, leaf, timeDelta, byteDelta, allocDelta string) string {
	var result strings.Builder
	result.WriteString("pkg: github.com/light-speak/luxo/" + pkg + "\n")
	name := "\"" + strings.ReplaceAll(leaf, "\"", "\"\"") + "\""
	for _, metric := range []struct{ unit, delta string }{
		{"sec/op", timeDelta},
		{"B/op", byteDelta},
		{"allocs/op", allocDelta},
	} {
		result.WriteString(strings.Replace(benchstatTable(metric.unit, metric.delta, "n=10"), "EncodeEvent-2", name, 1))
		result.WriteByte('\n')
	}
	return result.String()
}
