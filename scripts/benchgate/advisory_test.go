package main

import (
	"io"
	"strings"
	"testing"
)

const advisoryPlatform = targetedPlatform + "cpu: AMD EPYC 9V45 96-Core Processor\n"

func TestAdvisoryTimingKeepsTimeVisibleWithoutConfirmation(t *testing.T) {
	primary := writeRunInput(t, advisoryPlatform+
		targetedCSV("pkg/semantic", "TimeOnly-2", "+5.01%", "~", "~")+
		targetedCSV("pkg/semantic", "AtLimit-2", "+5.00%", "~", "~"))
	for _, tc := range []struct{ probe, want string }{
		{"--confirmation-targets", ""},
		{"--requires-confirmation", "false\n"},
	} {
		var output strings.Builder
		if err := run([]string{"--advisory-timing", tc.probe, primary}, &output); err != nil || output.String() != tc.want {
			t.Fatalf("%s output = %q, error = %v, want %q", tc.probe, output.String(), err, tc.want)
		}
	}
	var output strings.Builder
	if err := run([]string{"--advisory-timing", primary}, &output); err != nil ||
		!strings.Contains(output.String(), "advisory timing regression (primary): github.com/light-speak/luxo/pkg/semantic/TimeOnly-2 sec/op +5.01%") ||
		!strings.Contains(output.String(), "performance gate passed") || strings.Contains(output.String(), "AtLimit-2") {
		t.Fatalf("advisory output = %q, error = %v", output.String(), err)
	}
	if err := run([]string{"--advisory-timing", primary}, errorWriter{}); err == nil || !strings.Contains(err.Error(), "write failure") {
		t.Fatalf("advisory write error = %v", err)
	}
	if err := run([]string{"--advisory-timing", "--targeted-confirmation", primary, primary}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "requires primary regression candidates") {
		t.Fatalf("targeted confirmation without an allocation candidate error = %v", err)
	}
	if err := run([]string{"--advisory-timing", primary, primary}, io.Discard); err != nil {
		t.Fatalf("valid full confirmation error = %v", err)
	}
	output.Reset()
	if err := run([]string{primary, primary}, &output); err == nil || err.Error() != "performance gate rejected 1 regression(s)" ||
		!strings.Contains(output.String(), "confirmed performance regression") || strings.Contains(output.String(), "advisory") {
		t.Fatalf("strict output = %q, error = %v", output.String(), err)
	}
}

func TestAdvisoryTimingStillConfirmsAllocationRegressions(t *testing.T) {
	const pkg = "pkg/semantic"
	primary := writeRunInput(t, advisoryPlatform+
		targetedCSV(pkg, "Bytes/after-2", "+6%", "+1%", "~")+
		targetedCSV(pkg, "Bytes/before-2", "+6%", "~", "~")+
		targetedCSV(pkg, "Allocs-2", "+6%", "~", "+1%")+
		targetedCSV(pkg, "TimeOnly-2", "+6%", "~", "~"))
	var output strings.Builder
	const targets = "pkg/semantic\tBenchmarkAllocs-2\npkg/semantic\tBenchmarkBytes/after-2\npkg/semantic\tBenchmarkBytes/before-2\n"
	if err := run([]string{"--advisory-timing", "--confirmation-targets", primary}, &output); err != nil || output.String() != targets {
		t.Fatalf("targets = %q, error = %v", output.String(), err)
	}
	if err := run([]string{"--advisory-timing", primary}, io.Discard); err == nil || !strings.Contains(err.Error(), "requires confirmation for 2") {
		t.Fatalf("unconfirmed allocation gate error = %v", err)
	}
	for _, tc := range []struct{ allocationDelta, wantError string }{
		{"+1%", "performance gate rejected 2 regression(s)"},
		{"~", ""},
	} {
		confirmation := writeRunInput(t, advisoryPlatform+
			targetedCSV(pkg, "Bytes/before-2", "+7%", "~", "~")+
			targetedCSV(pkg, "Bytes/after-2", "+7%", tc.allocationDelta, "~")+
			targetedCSV(pkg, "Allocs-2", "+7%", "~", tc.allocationDelta))
		output.Reset()
		err := run([]string{"--advisory-timing", "--targeted-confirmation", primary, confirmation}, &output)
		if (err == nil) != (tc.wantError == "") || err != nil && err.Error() != tc.wantError {
			t.Fatalf("confirmation output = %q, error = %v", output.String(), err)
		}
		if !strings.Contains(output.String(), "advisory timing regression (primary): "+benchmarkPackagePrefix+pkg+"/TimeOnly-2") ||
			!strings.Contains(output.String(), "advisory timing regression (confirmation): "+benchmarkPackagePrefix+pkg+"/Bytes/after-2") {
			t.Fatalf("missing timing evidence in %q", output.String())
		}
	}
}

func TestAdvisoryTimingRejectsIncompleteOrInvalidEvidence(t *testing.T) {
	const pkg = "pkg/semantic"
	rows := targetedCSV(pkg, "Mixed-2", "+6%", "+1%", "~")
	valid := advisoryPlatform + rows
	for _, tc := range []struct {
		name, primary, confirmation, want string
	}{
		{"missing platform", rows, valid, "platform"},
		{"missing cpu", targetedPlatform + rows, valid, "CPU"},
		{"mixed cpu", valid + "cpu: other\n", valid, "CPU"},
		{"wrong cpu suffix", strings.ReplaceAll(valid, "Mixed-2", "Mixed-4"), valid, "benchmark"},
		{"different cpu", valid, strings.ReplaceAll(valid, "AMD EPYC 9V45 96-Core Processor", "other"), "CPU"},
		{"different platform", valid, strings.ReplaceAll(valid, "goos: linux", "goos: darwin"), "platform"},
		{"invalid timed samples", strings.Replace(valid, "n=10", "n=10+9", 1), valid, "10 samples"},
		{"invalid confirmation timing samples", valid, strings.Replace(valid, "n=10", "n=invalid", 1), "invalid sample count"},
		{"invalid timed measurement", valid, strings.Replace(valid, ",10,0%", ",NaN,0%", 1), "invalid benchmark measurement"},
		{"missing confirmation time", valid, strings.Replace(valid, ",sec/op,", ",unknown,", 1), "no time comparisons"},
		{"unexpected confirmation leaf", valid, valid + targetedCSV(pkg, "Extra-2", "~", "~", "~"), "comparison sets differ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := run([]string{"--advisory-timing", "--targeted-confirmation", writeRunInput(t, tc.primary), writeRunInput(t, tc.confirmation)}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("evidence error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAdvisoryTimingConfirmationRequiresWritableTimingAudit(t *testing.T) {
	allocation := writeRunInput(t, advisoryPlatform+targetedCSV("pkg/semantic", "Mixed-2", "~", "+1%", "~"))
	mixed := writeRunInput(t, advisoryPlatform+targetedCSV("pkg/semantic", "Mixed-2", "+6%", "+1%", "~"))
	for _, pair := range [][2]string{{mixed, allocation}, {allocation, mixed}} {
		err := run([]string{"--advisory-timing", "--targeted-confirmation", pair[0], pair[1]}, errorWriter{})
		if err == nil || err.Error() != "write failure" {
			t.Fatalf("advisory output write error = %v", err)
		}
	}
}

func TestAdvisoryTimingUsesExistingAllocationApprovals(t *testing.T) {
	primary := writeRunInput(t, advisoryPlatform+compilerCostCSV("+6%", 256, 2))
	for _, tc := range []struct {
		name, policy, base, want string
		bytes                    float64
		fail                     bool
	}{
		{"within bound", "approved-costs.json", approvedBase, "approved allocation cost", 11280, false},
		{"over bound", "approved-costs.json", approvedBase, "sample approval blocked", 11281, true},
		{"another baseline", "approved-costs.json", strings.Repeat("a", 40), "confirmed performance regression", 11280, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			confirmation := writeRunInput(t, advisoryPlatform+compilerCostCSV("+6%", tc.bytes, 2))
			var output strings.Builder
			err := run([]string{"--advisory-timing", "--targeted-confirmation", "--approved-costs", tc.policy, "--base-sha", tc.base, primary, confirmation}, &output)
			if (err != nil) != tc.fail || !strings.Contains(output.String(), tc.want) {
				t.Fatalf("approval output = %q, error = %v", output.String(), err)
			}
		})
	}
	badPolicy := writeRunInput(t, `{"version":2,"approvals":[]}`)
	if err := run([]string{"--advisory-timing", "--approved-costs", badPolicy, "--base-sha", approvedBase, primary}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "unsupported approved cost policy") {
		t.Fatalf("invalid policy error = %v", err)
	}
}

func TestAdvisoryTimingPreservesCombinedApprovalBudget(t *testing.T) {
	const pkg = "pkg/codegen"
	const name = "GenerateModelFile-2"
	// This exact approval's allocation increases fit, but its measured time limit is exceeded.
	mixed := writeRunInput(t, advisoryPlatform+targetedCSV(pkg, name, "+6%", "+1%", "~"))
	timing := writeRunInput(t, advisoryPlatform+targetedCSV(pkg, name, "+6%", "~", "~"))
	flags := []string{"--advisory-timing", "--approved-costs", "approved-costs.json", "--base-sha", approvedBase}
	var output strings.Builder
	err := run(append(flags, "--targeted-confirmation", mixed, mixed), &output)
	if err == nil || err.Error() != "performance gate rejected 1 regression(s)" ||
		!strings.Contains(output.String(), "sample approval blocked by group 1 sec/op") ||
		!strings.Contains(output.String(), "advisory timing regression (primary)") {
		t.Fatalf("expected allocation approval to retain its joint limits, output = %q, error = %v", output.String(), err)
	}
	output.Reset()
	if err := run(append(flags, timing), &output); err != nil || strings.Contains(output.String(), "approved time cost") {
		t.Fatalf("unconfirmed advisory output = %q, error = %v", output.String(), err)
	}
}

func TestLocalRouteExportReferenceTimingScope(t *testing.T) {
	const pkg = "pkg/lux/api"
	for _, routes := range []string{"1", "16", "128"} {
		t.Run(routes, func(t *testing.T) {
			reference := "LocalRouteExport/routes=" + routes + "/previous-2"
			current := "LocalRouteExport/routes=" + routes + "/current-2"
			data := targetedPlatform + targetedCSV(pkg, reference, "+20%", "~", "~")
			primary := writeRunInput(t, data)
			var output strings.Builder
			if err := run([]string{"--confirmation-targets", primary}, &output); err != nil || output.Len() != 0 {
				t.Fatalf("reference timing generated a confirmation target: %q, %v", output.String(), err)
			}
			for _, paths := range [][]string{{primary}, {primary, primary}} {
				output.Reset()
				if err := run(paths, &output); err != nil ||
					!strings.Contains(output.String(), "historical route export reference") {
					t.Fatalf("reference result = %q, %v", output.String(), err)
				}
			}
			for _, sample := range []struct{ name, csv, want string }{
				{"production timing", targetedCSV(pkg, current, "+20%", "~", "~"), current},
				{"historical bytes", targetedCSV(pkg, reference, "+20%", "+25%", "~"), reference},
				{"historical allocations", targetedCSV(pkg, reference, "+20%", "~", "+25%"), reference},
				{"another package", targetedCSV("pkg/lux/pg", reference, "+20%", "~", "~"), reference},
				{"another size", targetedCSV(pkg, "LocalRouteExport/routes=32/previous-2", "+20%", "~", "~"), "routes=32"},
			} {
				t.Run(sample.name, func(t *testing.T) {
					input := writeRunInput(t, targetedPlatform+sample.csv)
					output.Reset()
					if err := run([]string{"--confirmation-targets", input}, &output); err != nil ||
						!strings.Contains(output.String(), sample.want) {
						t.Fatalf("required confirmation target missing: %q, %v", output.String(), err)
					}
					output.Reset()
					if err := run([]string{input, input}, &output); err == nil ||
						!strings.Contains(output.String(), "confirmed performance regression") {
						t.Fatalf("required regression did not block: %q, %v", output.String(), err)
					}
				})
			}
			for _, invalid := range []string{
				strings.ReplaceAll(data, "n=10", "n=9"),
				data[:strings.LastIndex(data, "\n,allocs/op")],
			} {
				if err := run([]string{writeRunInput(t, invalid)}, io.Discard); err == nil {
					t.Fatal("accepted incomplete historical timing sample")
				}
			}
		})
	}
}

func TestManualJSONQuoteCandidateTimingScope(t *testing.T) {
	const pkg = "pkg/lux/api"
	const benchmark = "JSONQuoteInvalidCandidate/"
	for _, size := range []string{"first16", "last16", "first1024", "last1024"} {
		t.Run(size, func(t *testing.T) {
			manual := benchmark + size + "/manual-strict-2"
			input := writeRunInput(t, targetedPlatform+targetedCSV(pkg, manual, "+20%", "~", "~"))
			var output strings.Builder
			if err := run([]string{"--confirmation-targets", input}, &output); err != nil || output.Len() != 0 {
				t.Fatalf("test-only quote timing generated a confirmation target: %q, %v", output.String(), err)
			}
			if err := run([]string{input, input}, &output); err != nil || !strings.Contains(output.String(), "test-only JSON quote candidate") {
				t.Fatalf("test-only quote timing result = %q, %v", output.String(), err)
			}
		})
	}
	for _, sample := range []struct{ name, csv string }{
		{"production", targetedCSV(pkg, benchmark+"first16/stdlib-2", "+20%", "~", "~")},
		{"non-quote", targetedCSV(pkg, "Other/first16/manual-strict-2", "+20%", "~", "~")},
		{"bytes", targetedCSV(pkg, benchmark+"first16/manual-strict-2", "+20%", "+25%", "~")},
		{"allocations", targetedCSV(pkg, benchmark+"first16/manual-strict-2", "+20%", "~", "+25%")},
		{"other package", targetedCSV("pkg/lux/pg", benchmark+"first16/manual-strict-2", "+20%", "~", "~")},
	} {
		t.Run(sample.name, func(t *testing.T) {
			input := writeRunInput(t, targetedPlatform+sample.csv)
			if err := run([]string{input, input}, io.Discard); err == nil {
				t.Fatal("the gate accepted a regression outside the test-only timing cases")
			}
		})
	}
}
