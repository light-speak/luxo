package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCodecProfilesStayIdenticalAcrossSamplingPhases(t *testing.T) {
	const codec = "pkg/lux/codec"
	const reader = "BenchmarkElementPayload"
	const writer = "BenchmarkWriteColumn"
	groups := []benchGroup{{Package: codec, Name: writer}, {Package: codec, Name: reader}, {Package: "pkg/example", Name: reader}}
	primary := formatShard(benchShard{Groups: groups})
	for _, row := range []string{codec + "\tcodec-reader\t^(" + reader + ")$\n", codec + "\tdefault\t^(" + writer + ")$\n", "pkg/example\tdefault\t^(" + reader + ")$\n"} {
		if !strings.Contains(primary, row) {
			t.Fatalf("primary lacks %q: %s", row, primary)
		}
	}
	confirmation := formatConfirmationBatch([]sampleKey{{codec, reader + "/one-2"}, {codec, writer + "/two-2"}})
	for _, row := range []string{codec + "\tcodec-reader\t^" + reader + "$/^one$\n", codec + "\tdefault\t^" + writer + "$/^two$\n"} {
		if !strings.Contains(confirmation, row) {
			t.Fatalf("confirmation lacks %q: %s", row, confirmation)
		}
	}
}

func TestCodecReaderInventoryRequiresExactPartition(t *testing.T) {
	if err := run([]string{"--verify-profile-inventory"}, io.Discard); err == nil {
		t.Fatal("accepted missing reader inventory arguments")
	}
	root := benchmarkTempDir(t)
	const read = "BenchmarkElementPayload/one-2 1 12 ns/op 0 B/op 0 allocs/op\n"
	const second = "BenchmarkElementPayload/two-2 1 12 ns/op 0 B/op 0 allocs/op\n"
	const write = "BenchmarkWriteColumn-2 1 12 ns/op 0 B/op 0 allocs/op\n"
	ordinary, partition := root+"/ordinary.log", root+"/partition.log"
	writeFixture(t, ordinary, read+second+write+"PASS\n")
	for _, test := range []struct {
		name, inventory string
		valid           bool
	}{
		{"same", read + second, true}, {"duplicate", read + second + second, false},
		{"missing", read, false}, {"wrong profile", read + second + write, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeFixture(t, partition, test.inventory+"PASS\n")
			if err := run([]string{"--verify-profile-inventory", "pkg/lux/codec", "codec-reader", ordinary, partition}, io.Discard); (err == nil) != test.valid {
				t.Fatalf("reader comparison valid=%v: %v", test.valid, err)
			}
		})
	}
}

func TestPairedBenchmarkProfilesRequireTheirExactInventories(t *testing.T) {
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	for _, tc := range []struct {
		pkg, profile, root, defaultRoot string
		inputs                          []string
	}{
		{"pkg/lux/rpc", "rpc-prepared-frame", "BenchmarkLRPCPreparedFrame", "BenchmarkRPCUUIDTraceGuard", []string{"0", "128", "4096", "65536"}},
		{"pkg/lux/queue", "queue-stream-name", "BenchmarkQueueStreamName", "BenchmarkMemoryRepeatedClose", []string{"tasks", "email.send", "email_send"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			var body strings.Builder
			for _, input := range tc.inputs {
				body.WriteString(tc.root + "/" + input + "/before" + measurement)
				body.WriteString(tc.root + "/" + input + "/after" + measurement)
			}
			full := body.String()
			first := tc.root + "/" + tc.inputs[0] + "/before" + measurement
			missing := strings.TrimPrefix(full, first)
			rename := tc.root + "/" + tc.inputs[0] + "/other" + measurement + missing
			extra := full + tc.root + "/unverified/after" + measurement
			sibling := tc.defaultRoot + measurement
			root := benchmarkTempDir(t)
			ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
			args := []string{"--verify-profile-inventory", tc.pkg, tc.profile, ordinary, isolated}
			for _, sample := range []struct {
				name, ordinary, isolated string
				valid                    bool
			}{
				{"full", full, full, true}, {"missing-isolated", full, missing, false},
				{"missing-both", missing, missing, false}, {"renamed-both", rename, rename, false},
				{"extra-both", extra, extra, false}, {"unrelated", full, full + sibling, false},
			} {
				t.Run(sample.name, func(t *testing.T) {
					writeFixture(t, ordinary, sample.ordinary+sibling+"PASS\n")
					writeFixture(t, isolated, sample.isolated+"PASS\n")
					if err := run(args, io.Discard); (err == nil) != sample.valid {
						t.Fatalf("inventory valid=%v, got %v", sample.valid, err)
					}
				})
			}
			leaf := tc.root + "/" + tc.inputs[1] + "/before-2"
			verifyPairedProfileBatches(t, root, tc.pkg, tc.profile, tc.root, tc.defaultRoot, leaf)
		})
	}
}

func TestPGAdapterProfilesRequireExactInventories(t *testing.T) {
	const pkg, sibling = "pkg/lux/pg", "BenchmarkDurationScanTarget"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	for _, tc := range []struct {
		profile, root string
		leaves        []string
	}{
		{"pg-database-binding", "BenchmarkDatabaseBinding",
			[]string{"Empty", "Plain1", "Plain4", "Plain128", "Decimal", "Duration", "Pointer", "Null",
				"NamedDuration", "List1", "List128", "ListPointer128"}},
		{"pg-bound-query", "BenchmarkBoundDatabaseQuery",
			[]string{"Empty", "Plain1", "Plain4", "Plain128", "Decimal", "Duration", "Pointer", "Null",
				"NamedDuration", "List1", "List128", "ListPointer128"}},
		{"pg-builder-unique-assignments", "BenchmarkBuilderUniqueAssignments",
			[]string{"create/1/legacy", "create/1/rejected-scan", "create/16/legacy", "create/16/rejected-scan",
				"create/128/legacy", "create/128/rejected-scan", "update/1/legacy", "update/1/rejected-scan",
				"update/16/legacy", "update/16/rejected-scan", "update/128/legacy", "update/128/rejected-scan"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			var body strings.Builder
			for _, leaf := range tc.leaves {
				body.WriteString(tc.root + "/" + leaf + measurement)
			}
			full := body.String()
			first := tc.root + "/" + tc.leaves[0] + measurement
			missing := strings.TrimPrefix(full, first)
			renamed := tc.root + "/unexpected" + measurement + missing
			extra := full + tc.root + "/unexpected" + measurement
			root := benchmarkTempDir(t)
			ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
			args := []string{"--verify-profile-inventory", pkg, tc.profile, ordinary, isolated}
			for _, check := range []struct {
				ordinary, isolated string
				valid              bool
			}{
				{full, full, true}, {full, missing, false}, {missing, missing, false},
				{renamed, renamed, false}, {extra, extra, false}, {full, full + sibling + measurement, false},
			} {
				writeFixture(t, ordinary, check.ordinary+sibling+measurement+"PASS\n")
				writeFixture(t, isolated, check.isolated+"PASS\n")
				if err := run(args, io.Discard); (err == nil) != check.valid {
					t.Fatalf("verify profile inventory returned %v, want valid=%t", err, check.valid)
				}
			}
			verifyPairedProfileBatches(t, root, pkg, tc.profile, tc.root, sibling, tc.root+"/"+tc.leaves[0]+"-2")
		})
	}
}

func TestScopeLookupProfileRequiresBothCompleteInventories(t *testing.T) {
	const pkg, profile = "pkg/semantic", "semantic-scope-lookup"
	const lookup, readOnly, sibling = "BenchmarkScopeLookup", "BenchmarkScopeLookupReadOnly", "BenchmarkAnalyzeLoopScopes"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	var lines strings.Builder
	for _, name := range []string{lookup, readOnly} {
		for _, depth := range []string{"depth0", "depth4", "depth32"} {
			for _, key := range []string{"local", "parent", "missing"} {
				lines.WriteString(name + "/" + depth + "/" + key + measurement)
			}
		}
	}
	full := lines.String()
	first := lookup + "/depth0/local" + measurement
	missing := strings.TrimPrefix(full, first)
	unknown := readOnly + "/depth1/local" + measurement
	onlyLookup, _, _ := strings.Cut(full, readOnly)
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	args := []string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"complete", full, full, true},
		{"missing isolated", full, missing, false},
		{"missing from both", missing, missing, false},
		{"renamed in both", unknown + missing, unknown + missing, false},
		{"extra in both", full + unknown, full + unknown, false},
		{"missing read-only root in both", onlyLookup, onlyLookup, false},
		{"extra default root", full, full + sibling + measurement, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+sibling+measurement+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("profile inventory returned %v, want valid=%t", err, tc.valid)
			}
		})
	}
	for _, name := range []string{lookup, readOnly} {
		verifyPairedProfileBatches(t, root, pkg, profile, name, sibling, name+"/depth32/parent-2")
	}
}

func TestIdentityFieldLookupProfileRequiresBothCompleteInventories(t *testing.T) {
	const pkg, profile = "pkg/semantic", "semantic-identity-field-lookup"
	const lookup, sibling = "BenchmarkIdentityInheritedFieldLookup", "BenchmarkAnalyzeLoopScopes"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const first = lookup + "/Local/Previous" + measurement
	const remaining = lookup + "/Local/Current" + measurement +
		lookup + "/Inherited/Previous" + measurement + lookup + "/Inherited/Current" + measurement
	const full = first + remaining
	const unknown = lookup + "/Local/Unexpected" + measurement
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	args := []string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"complete", full, full, true},
		{"missing isolated", full, remaining, false},
		{"missing from both", remaining, remaining, false},
		{"renamed in both", unknown + remaining, unknown + remaining, false},
		{"extra in both", full + unknown, full + unknown, false},
		{"duplicate", full, full + first, false},
		{"extra default root", full, full + sibling + measurement, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+sibling+measurement+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("profile inventory returned %v, want valid=%t", err, tc.valid)
			}
		})
	}
	verifyPairedProfileBatches(t, root, pkg, profile, lookup, sibling, lookup+"/Inherited/Previous-2")
}

func verifyPairedProfileBatches(t *testing.T, dir, pkg, profile, root, defaultRoot, leaf string) {
	t.Helper()
	groups := []benchGroup{{Package: pkg, Name: root}, {Package: pkg, Name: defaultRoot}}
	leaves := []sampleKey{{pkg, leaf}, {pkg, defaultRoot + "-2"}}
	expected, batch := dir+"/expected.json", dir+"/shard.tsv"
	data, err := json.Marshal(expectedSamples{Base: leaves, Head: leaves})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, expected, string(data))
	for _, test := range []struct{ phase, rows string }{
		{"primary", formatShard(benchShard{Groups: groups})},
		{"confirmation", formatConfirmationBatch(leaves)},
	} {
		if !strings.Contains(test.rows, pkg+"\t"+profile+"\t") ||
			!strings.Contains(test.rows, pkg+"\tdefault\t") || !strings.Contains(test.rows, defaultRoot) {
			t.Fatalf("incorrect %s routing:\n%s", test.phase, test.rows)
		}
		args := []string{"--verify-profile-batch", test.phase, expected, batch}
		writeFixture(t, batch, test.rows)
		if err := run(args, io.Discard); err != nil {
			t.Fatal(err)
		}
		incorrect := strings.Replace(test.rows, "\t"+profile+"\t", "\tdefault\t", 1)
		writeFixture(t, batch, incorrect)
		if err := run(args, io.Discard); err == nil {
			t.Fatalf("accepted %s routing with the protected benchmark sent to the default binary", test.phase)
		}
	}
}

func TestProfileBatchRejectsMisroutedShard(t *testing.T) {
	root := benchmarkTempDir(t)
	expected, batch := root+"/expected.json", root+"/batch.tsv"
	const prefix = `{"Package":"pkg/lux/codec","Name":"`
	const reader = prefix + `BenchmarkElementPayload/one-2"}`
	const writer = prefix + `BenchmarkWriteColumn/two-2"}`
	const keys = `[` + reader + `,` + writer + `]`
	writeFixture(t, expected, `{"Base":`+keys+`,"Head":`+keys+`}`)
	for _, test := range []struct{ phase, reader, writer string }{
		{"primary", "^(BenchmarkElementPayload)$", "^(BenchmarkWriteColumn)$"},
		{"confirmation", "^BenchmarkElementPayload$/^one$", "^BenchmarkWriteColumn$/^two$"},
	} {
		t.Run(test.phase, func(t *testing.T) {
			args := []string{"--verify-profile-batch", test.phase, expected, batch}
			const pkg = "pkg/lux/codec\t"
			writeFixture(t, batch, pkg+"codec-reader\t"+test.reader+"\n"+pkg+"default\t"+test.writer+"\n")
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, batch, pkg+"codec-reader\t"+test.writer+"\n"+pkg+"default\t"+test.reader+"\n")
			if err := run(args, io.Discard); err == nil {
				t.Fatal("accepted swapped reader and writer profiles")
			}
		})
	}
}

func TestProfileBatchValidationRejectsBrokenPlanningArtifacts(t *testing.T) {
	root := benchmarkTempDir(t)
	const valid = `[{"Package":"pkg/lux/codec","Name":"BenchmarkElementPayload/one-2"}]`
	const wrong = `[{"Package":"pkg/lux/codec","Name":"BenchmarkElementPayload/two-2"}]`
	const badPkg = `[{"Package":"../codec","Name":"BenchmarkElementPayload/one-2"}]`
	const badLeaf = `[{"Package":"pkg/lux/codec","Name":"BenchmarkElementPayload/one"}]`
	expected, batch := root+"/expected.log", root+"/batch.tsv"
	if err := run([]string{"--verify-profile-batch"}, io.Discard); err == nil {
		t.Fatal("accepted missing batch arguments")
	}
	for _, tc := range []struct{ phase, base, head, want string }{
		{"primary", "", "", "invalid character"},
		{"primary", "[]", valid, "requires base and head leaves"},
		{"primary", badPkg, valid, "invalid benchmark batch leaf"},
		{"primary", badLeaf, valid, "invalid benchmark batch leaf"},
		{"confirmation", valid, wrong, "require the same paired leaves"},
		{"other", valid, valid, "unknown benchmark batch phase"},
	} {
		writeFixture(t, expected, `{"Base":`+tc.base+`,"Head":`+tc.head+`}`)
		writeFixture(t, batch, "unused\n")
		err := run([]string{"--verify-profile-batch", tc.phase, expected, batch}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("phase %s failure = %v, want %q", tc.phase, err, tc.want)
		}
	}
	if err := run([]string{"--verify-profile-batch", "primary", expected, root + "/missing.tsv"}, io.Discard); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing batch read error = %v", err)
	}
}

func TestAPIAndLuviaIsolatedInventoriesMatchOnlyRoutedRoots(t *testing.T) {
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	row := func(name string) string { return name + "-2 1 3 ns/op 0 B/op 0 allocs/op\n" }
	for _, tc := range []struct {
		pkg, profile, ordinaryRoot string
		isolatedRoots              []string
	}{
		{"pkg/lux/api", "api-non-identity", "BenchmarkIdentityEnumArray/valid", []string{"BenchmarkRequestLogBoundary/disabled", "BenchmarkWSOrigin/source"}},
		{"pkg/lux/luvia", "luvia-primary-trace", "BenchmarkStaticMetricsJSON", []string{"BenchmarkPrimaryKeys/row-small", "BenchmarkTraceEncodingComparison/true"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			args := []string{"--verify-profile-inventory", tc.pkg, tc.profile, ordinary, isolated}
			body := row(tc.isolatedRoots[0]) + row(tc.isolatedRoots[1])
			writeFixture(t, ordinary, row(tc.ordinaryRoot)+body+"PASS\n")
			writeFixture(t, isolated, body+"PASS\n")
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, isolated, row(tc.ordinaryRoot)+body+"PASS\n")
			if err := run(args, io.Discard); err == nil {
				t.Fatal("the isolated inventory included a benchmark assigned to the ordinary profile")
			}
			args[2] = "default"
			if err := run(args, io.Discard); err == nil {
				t.Fatal("accepted the ordinary profile as isolated")
			}
		})
	}
}

func TestAPILocalRouteExportProfileKeepsExactLeaves(t *testing.T) {
	const root = "BenchmarkLocalRouteExport/"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const other = "BenchmarkLocalRouteLookup/routes=1/current" + measurement
	leaves := []string{"routes=1/previous", "routes=1/current", "routes=16/previous", "routes=16/current", "routes=128/previous", "routes=128/current"}
	var measurements strings.Builder
	for _, leaf := range leaves {
		measurements.WriteString(root + leaf + measurement)
	}
	full := measurements.String()
	partial := strings.Replace(full, root+leaves[5]+measurement, "", 1)
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	for _, tc := range []struct {
		name, profile, ordinary, isolated string
		valid                             bool
	}{
		{"exact new partition", "api-local-route-export", full + other, full, true},
		{"missing leaf in both builds", "api-local-route-export", partial + other, partial, false},
		{"generic fixture also retains the route", "api-non-identity", full + other, full + other, true},
		{"generic fixture loses a route leaf", "api-non-identity", full + other, partial + other, false},
		{"generic fixture loses a neighbor", "api-non-identity", full + other, full, false},
		{"export profile contains the lookup", "api-local-route-export", full + other, full + other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			args := []string{"--verify-profile-inventory", "pkg/lux/api", tc.profile, ordinary, isolated}
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestAPICanonicalJSONProfileKeepsAllMeasuredLeaves(t *testing.T) {
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const other = "BenchmarkLocalRouteLookup/routes=1/current" + measurement
	var all strings.Builder
	for family, leaves := range canonicalJSONCases() {
		for _, leaf := range leaves {
			all.WriteString("BenchmarkCanonicalJSON" + family + "/" + leaf + measurement)
		}
	}
	full := all.String()
	if strings.Count(full, measurement) != 91 {
		t.Fatal("CanonicalJSON inventory must keep all 91 measured leaves")
	}
	partial := strings.Replace(full, "BenchmarkCanonicalJSONValue/object/after"+measurement, "", 1)
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	for _, tc := range []struct {
		name, profile, ordinary, isolated string
		valid                             bool
	}{
		{"dedicated keeps all leaves", "api-canonical-json", full + other, full, true},
		{"both binaries omit a leaf", "api-canonical-json", partial + other, partial, false},
		{"dedicated includes an unrelated leaf", "api-canonical-json", full + other, full + other, false},
		{"broad discovery keeps all leaves", "api-non-identity", full + other, full + other, true},
		{"broad discovery loses one leaf", "api-non-identity", full + other, partial + other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			args := []string{"--verify-profile-inventory", "pkg/lux/api", tc.profile, ordinary, isolated}
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestAPIBinaryParamLookupProfileKeepsExactLeaves(t *testing.T) {
	const root = "BenchmarkBinaryParamLookup/"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const other = "BenchmarkHandlerPanicFormatting/Success/After" + measurement
	const broad = "BenchmarkWSConnectionRegistrationCold/false" + measurement
	var samples strings.Builder
	for _, width := range []string{"n=1", "n=16"} {
		for _, stride := range []string{"stride=1", "stride=1001", "stride=65537"} {
			for _, direct := range []string{"direct=false", "direct=true"} {
				samples.WriteString(root + width + "/" + stride + "/" + direct + measurement)
			}
		}
	}
	full := samples.String()
	partial := strings.Replace(full, root+"n=16/stride=65537/direct=false"+measurement, "", 1)
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	for _, tc := range []struct {
		name, profile, ordinary, isolated string
		valid                             bool
	}{
		{"exact isolated fixture", "api-binary-param-lookup", full + other, full, true},
		{"same missing leaf in both binaries", "api-binary-param-lookup", partial + other, partial, false},
		{"unrelated leaf in isolated profile", "api-binary-param-lookup", full + other, full + other, false},
		{"discovery keeps both families", "api-non-identity", full + other + broad, full + other + broad, true},
		{"discovery loses lookup leaf", "api-non-identity", full + other + broad, partial + other + broad, false},
		{"discovery loses handler leaf", "api-non-identity", full + other + broad, full + broad, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			args := []string{"--verify-profile-inventory", "pkg/lux/api", tc.profile, ordinary, isolated}
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
}

const (
	mergeDestinationPackage = "pkg/lux/luvia"
	mergeDestinationProfile = "luvia-merge-destination"
	mergeDestinationRoot    = "BenchmarkMergeDestination"
	mergeDestinationControl = "BenchmarkGatewayStandardStartStop"
	mergeDestinationTarget  = "columnar=true/rows=1/direct=true"
)

func TestMergeDestinationProfileKeepsExactlySixLeaves(t *testing.T) {
	rows := []string{
		"columnar=false/rows=1/direct=false",
		"columnar=false/rows=1/direct=true",
		"columnar=true/rows=1/direct=false",
		mergeDestinationTarget,
		"columnar=true/rows=128/direct=false",
		"columnar=true/rows=128/direct=true",
	}
	verifyExactProfileInventory(t, mergeDestinationPackage, mergeDestinationControl, mergeDestinationProfile, mergeDestinationRoot, rows, "columnar=false/rows=128/direct=true")
}

const (
	resolvedFieldsProfile = "luvia-resolved-fields"
	resolvedFieldsRoot    = "BenchmarkValidateResolvedFields"
)

func TestResolvedFieldsProfileKeepsExactlySixLeaves(t *testing.T) {
	rows := []string{
		"object-2/per-value", "object-2/column-check",
		"list-small-128x16/per-value", "list-small-128x16/column-check",
		"list-wide-128x16/per-value", "list-wide-128x16/column-check",
	}
	verifyExactProfileInventory(t, mergeDestinationPackage, mergeDestinationControl, resolvedFieldsProfile, resolvedFieldsRoot, rows, "object-3/column-check")
}

const (
	convenienceKeyProfile = "luvia-convenience-keys"
	convenienceKeyRoot    = "BenchmarkConvenienceKeyParentValidation"
)

func TestConvenienceKeyProfileKeepsExactlyTwentyLeaves(t *testing.T) {
	rows := []string{
		"row-small/keyLast=false/before", "row-small/keyLast=false/current",
		"row-small/keyLast=true/before", "row-small/keyLast=true/current",
		"row-wide/keyLast=false/before", "row-wide/keyLast=false/current",
		"row-wide/keyLast=true/before", "row-wide/keyLast=true/current",
		"column-small/keyLast=false/before", "column-small/keyLast=false/current",
		"column-small/keyLast=true/before", "column-small/keyLast=true/current",
		"column-batch/keyLast=false/before", "column-batch/keyLast=false/current",
		"column-batch/keyLast=true/before", "column-batch/keyLast=true/current",
		"column-many/keyLast=false/before", "column-many/keyLast=false/current",
		"column-many/keyLast=true/before", "column-many/keyLast=true/current",
	}
	verifyExactProfileInventory(t, mergeDestinationPackage, mergeDestinationControl, convenienceKeyProfile, convenienceKeyRoot, rows, "column-extra/keyLast=true/current")
}

func TestConvenienceKeyPrimaryAndConfirmationStayExclusive(t *testing.T) {
	for _, key := range []string{"keyLast=false", "keyLast=true"} {
		t.Run(key, func(t *testing.T) {
			verifyExactProfileRouting(t, mergeDestinationPackage, mergeDestinationControl, convenienceKeyProfile, convenienceKeyRoot,
				"column-small/"+key+"/current", "^column-small$/^"+key+"$/^current$")
		})
	}
}

const (
	rpcOwnedProfile = "rpc-owned-request"
	rpcOwnedRoot    = "BenchmarkLRPCOwnedRequest"
	rpcOwnedControl = "BenchmarkRPC_Ping"
	rpcPackage      = "pkg/lux/rpc"
)

func TestRPCOwnedRequestProfileKeepsExactlyEightLeaves(t *testing.T) {
	rows := []string{"0/before", "0/owned", "128/before", "128/owned",
		"4096/before", "4096/owned", "65536/before", "65536/owned"}
	verifyExactProfileInventory(t, rpcPackage, rpcOwnedControl, rpcOwnedProfile, rpcOwnedRoot, rows, "65537/owned")
}

func TestRPCOwnedRequestPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, rpcPackage, rpcOwnedControl, rpcOwnedProfile, rpcOwnedRoot,
		"4096/owned", "^4096$/^owned$")
}

const (
	rpcDeadlineProfile = "rpc-deadline-classification"
	rpcDeadlineRoot    = "BenchmarkRPCDeadlineClassification"
)

func TestRPCDeadlineProfileKeepsExactlyTwelveLeaves(t *testing.T) {
	rows := []string{"NoDeadline/Before", "NoDeadline/After", "Cancelled/Before", "Cancelled/After",
		"ExpiredEOF/Before", "ExpiredEOF/After", "FutureTimeout/Before", "FutureTimeout/After",
		"ExpiredTimeout/Before", "ExpiredTimeout/After", "WrappedTimeout/Before", "WrappedTimeout/After"}
	verifyExactProfileInventory(t, rpcPackage, rpcOwnedControl, rpcDeadlineProfile, rpcDeadlineRoot, rows, "ExpiredEOF/Alias")
}

func TestRPCDeadlinePrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, rpcPackage, rpcOwnedControl, rpcDeadlineProfile, rpcDeadlineRoot,
		"ExpiredEOF/After", "^ExpiredEOF$/^After$")
}

func TestRPCNilContextGuardProfileKeepsExactlyTwelveLeaves(t *testing.T) {
	rows := []string{"NoToken/Before", "NoToken/GuardOnly", "NoToken/After", "Verified/Before", "Verified/GuardOnly", "Verified/After",
		"Rejected/Before", "Rejected/GuardOnly", "Rejected/After", "Unconfigured/Before", "Unconfigured/GuardOnly", "Unconfigured/After"}
	verifyExactProfileInventory(t, rpcPackage, "BenchmarkRPCAuthenticationErrorRecovery", "rpc-nil-context-guard",
		"BenchmarkRPCNilContextGuard", rows, "Rejected/Alias")
}

func TestRPCNilContextGuardPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, rpcPackage, "BenchmarkRPCAuthenticationErrorRecovery", "rpc-nil-context-guard",
		"BenchmarkRPCNilContextGuard", "Rejected/After", "^Rejected$/^After$")
}

const (
	luviaAuthProfile = "luvia-auth-middleware"
	luviaAuthRoot    = "BenchmarkAuthMiddlewareIsolation"
)

func TestLuviaAuthProfileKeepsExactlyTenLeaves(t *testing.T) {
	rows := []string{"valid/before", "valid/after", "anonymous/before", "anonymous/after",
		"invalid/before", "invalid/after", "inherited-missing/before", "inherited-missing/after",
		"inherited-other-key/before", "inherited-other-key/after"}
	verifyExactProfileInventory(t, mergeDestinationPackage, mergeDestinationControl, luviaAuthProfile, luviaAuthRoot,
		rows, "inherited-other-key/alternate")
}

func TestLuviaAuthPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, mergeDestinationPackage, mergeDestinationControl, luviaAuthProfile, luviaAuthRoot,
		"inherited-other-key/after", "^inherited-other-key$/^after$")
}

func TestLuviaAuthUpgradeHeadersProfileKeepsExactlyTwelveLeaves(t *testing.T) {
	rows := []string{
		"anonymous-http/before", "anonymous-http/current", "bearer-http/before", "bearer-http/current",
		"anonymous-get/before", "anonymous-get/current", "bearer-get/before", "bearer-get/current",
		"bearer-ws/before", "bearer-ws/current", "query-ws/before", "query-ws/current",
	}
	verifyExactProfileInventory(t, mergeDestinationPackage, mergeDestinationControl, "luvia-auth-upgrade-headers",
		"BenchmarkAuthUpgradeHeaders", rows, "query-ws/alternate")
}

func TestLuviaAuthUpgradeHeadersPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, mergeDestinationPackage, mergeDestinationControl, "luvia-auth-upgrade-headers",
		"BenchmarkAuthUpgradeHeaders", "anonymous-get/current", "^anonymous-get$/^current$")
}

const (
	luviaLatencyProfile = "luvia-latency-percentiles"
	luviaLatencyRoot    = "BenchmarkLatencyPercentiles"
)

func TestLuviaLatencyProfileKeepsExactlySixLeaves(t *testing.T) {
	rows := []string{"small/previous", "small/current", "medium/previous", "medium/current", "cap/previous", "cap/current"}
	verifyExactProfileInventory(t, mergeDestinationPackage, mergeDestinationControl, luviaLatencyProfile, luviaLatencyRoot,
		rows, "small/alternate")
}

func TestLuviaLatencyPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, mergeDestinationPackage, mergeDestinationControl, luviaLatencyProfile, luviaLatencyRoot,
		"small/previous", "^small$/^previous$")
}

func exactProfileMeasurements(benchmark string, leaves []string) string {
	var output strings.Builder
	for _, leaf := range leaves {
		name := benchmark
		if leaf != "" {
			name += "/" + leaf
		}
		output.WriteString(name + "-2 1 3 ns/op 0 B/op 0 allocs/op\n")
	}
	return output.String()
}

func verifyExactProfileInventory(t *testing.T, pkg, controlRoot, profile, benchmark string, rows []string, extraLeaf string, companions ...string) {
	t.Helper()
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	required := strings.Join(companions, "")
	full := required + exactProfileMeasurements(benchmark, rows)
	shortened := required + exactProfileMeasurements(benchmark, rows[:len(rows)-1])
	extra := exactProfileMeasurements(benchmark, []string{extraLeaf})
	control := controlRoot + measurement
	args := []string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"exact", full, full, true},
		{"missing on both", shortened, shortened, false},
		{"changed on both", shortened + extra, shortened + extra, false},
		{"extra on both", full + extra, full + extra, false},
		{"default benchmark leaks", full, full + control, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+control+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestMergeDestinationPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, mergeDestinationPackage, mergeDestinationControl, mergeDestinationProfile, mergeDestinationRoot,
		mergeDestinationTarget, "^columnar=true$/^rows=1$/^direct=true$")
}

func TestResolvedFieldsPrimaryAndConfirmationStayExclusive(t *testing.T) {
	verifyExactProfileRouting(t, mergeDestinationPackage, mergeDestinationControl, resolvedFieldsProfile, resolvedFieldsRoot,
		"list-small-128x16/per-value", "^list-small-128x16$/^per-value$")
}

func verifyExactProfileRouting(t *testing.T, pkg, control, profile, root, target, targetFilter string) {
	t.Helper()
	primary := formatShard(benchShard{Groups: []benchGroup{{Package: pkg, Name: root}, {Package: pkg, Name: control}}})
	name := root
	if target != "" {
		name += "/" + target
	}
	keys := []sampleKey{{pkg, name + "-2"}, {pkg, control + "-2"}}
	confirmation := formatConfirmationBatch(keys)
	data, err := json.Marshal(expectedSamples{Base: keys, Head: keys})
	if err != nil {
		t.Fatal(err)
	}
	dir := benchmarkTempDir(t)
	expected, batch := dir+"/expected.json", dir+"/batch.tsv"
	writeFixture(t, expected, string(data))
	confirmationFilter := "^" + root + "$"
	if targetFilter != "" {
		confirmationFilter += "/" + targetFilter
	}
	for _, tc := range []struct{ phase, batch, selected, sibling string }{
		{"primary", primary, "^(" + root + ")$", "^(" + control + ")$"},
		{"confirmation", confirmation, confirmationFilter, "^" + control + "$"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			if !strings.Contains(tc.batch, pkg+"\t"+profile+"\t"+tc.selected+"\n") ||
				!strings.Contains(tc.batch, pkg+"\tdefault\t"+tc.sibling+"\n") {
				t.Fatalf("wrong profile routing:\n%s", tc.batch)
			}
			args := []string{"--verify-profile-batch", tc.phase, expected, batch}
			writeFixture(t, batch, tc.batch)
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, batch, strings.Replace(tc.batch, "\t"+profile+"\t", "\tdefault\t", 1))
			if err := run(args, io.Discard); err == nil {
				t.Fatal("accepted the isolated workload in the default profile")
			}
		})
	}
}

func TestRelationLoaderProfileKeepsExactlyFourLeaves(t *testing.T) {
	verifyExactProfileInventory(t, "pkg/codegen", "BenchmarkRelationResolverEmission", "codegen-relation-loader",
		"BenchmarkRelationLoaderGeneration", []string{"1/metadata", "1/source", "128/metadata", "128/source"}, "128/custom")
	verifyExactProfileRouting(t, "pkg/codegen", "BenchmarkRelationResolverEmission", "codegen-relation-loader",
		"BenchmarkRelationLoaderGeneration", "128/source", "^128$/^source$")
}

func TestCollectEventEmitsProfileKeepsExactlySixLeaves(t *testing.T) {
	verifyExactProfileInventory(t, "pkg/semantic", "BenchmarkEventSnapshotContract", "semantic-event-emits",
		"BenchmarkCollectEventEmits", []string{"direct_0/recursive=false", "direct_0/recursive=true",
			"direct_1/recursive=false", "direct_1/recursive=true", "direct_128/recursive=false", "direct_128/recursive=true"},
		"direct_256/recursive=true")
	verifyExactProfileRouting(t, "pkg/semantic", "BenchmarkReachableEventEmits", "semantic-event-emits",
		"BenchmarkCollectEventEmits", "direct_128/recursive=true", "^direct_128$/^recursive=true$")
}

func TestCodegenLiteralProfileKeepsExactlyFourLeaves(t *testing.T) {
	const pkg = "pkg/codegen"
	const profile = "codegen-integer-literals"
	const literals = "BenchmarkCompileDecimalIntegerLiterals"
	const other = "BenchmarkGenerateNumericLiteralBindings"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const ordinaryBenchmark = other + "/plain" + measurement
	const restricted = literals + "/duration_leading_zero" + measurement +
		literals + "/duration_plain" + measurement + literals + "/int_leading_zero" + measurement +
		literals + "/int_plain" + measurement
	const extra = literals + "/unverified" + measurement
	substituted := strings.Replace(restricted, literals+"/duration_plain"+measurement, extra, 1)
	wrongCPU := strings.ReplaceAll(restricted, "-2 1 3", "-4 1 3")
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	args := []string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"exact", restricted, restricted, true},
		{"missing on isolated", restricted, literals + "/int_plain" + measurement, false},
		{"extra on both", restricted + extra, restricted + extra, false},
		{"unverified replacement on both", substituted, substituted, false},
		{"wrong CPU suffix", wrongCPU, wrongCPU, false},
		{"unrelated root", restricted, restricted + ordinaryBenchmark, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+ordinaryBenchmark+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("literal inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
	primary := formatShard(benchShard{Groups: []benchGroup{{Package: pkg, Name: literals}, {Package: pkg, Name: other}}})
	confirmation := formatConfirmationBatch([]sampleKey{{pkg, literals + "/duration_plain-2"}, {pkg, other + "/plain-2"}})
	for _, tc := range []struct{ batch, selected, sibling string }{
		{primary, "^(" + literals + ")$", "^(" + other + ")$"},
		{confirmation, "^" + literals + "$/^duration_plain$", "^" + other + "$/^plain$"},
	} {
		if !strings.Contains(tc.batch, pkg+"\t"+profile+"\t"+tc.selected+"\n") ||
			!strings.Contains(tc.batch, pkg+"\tdefault\t"+tc.sibling+"\n") {
			t.Fatalf("literal profile routes the wrong benchmarks:\n%s", tc.batch)
		}
	}
}

func TestCodegenReceiverInventoryAndIndependentRouting(t *testing.T) {
	const pkg = "pkg/codegen"
	const profile = "codegen-global-receiver"
	const receiver = "BenchmarkGlobalReceiverName"
	const literal = "BenchmarkCompileDecimalIntegerLiterals"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const selected = receiver + "/User" + measurement + receiver + "/_Record" + measurement + receiver + "/用户" + measurement
	const literalMeasurement = literal + "/int_plain" + measurement
	const extra = receiver + "/Other" + measurement
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"exact", selected, selected, true},
		{"missing unicode", selected, strings.ReplaceAll(selected, receiver+"/用户"+measurement, ""), false},
		{"same wrong name", strings.ReplaceAll(selected, "用户", "Other"), strings.ReplaceAll(selected, "用户", "Other"), false},
		{"same extra leaf", selected + extra, selected + extra, false},
		{"literal in isolation", selected, selected + literalMeasurement, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+literalMeasurement+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run([]string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("receiver inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
	primary := formatShard(benchShard{Groups: []benchGroup{{Package: pkg, Name: receiver}, {Package: pkg, Name: literal}}})
	confirmation := formatConfirmationBatch([]sampleKey{{pkg, receiver + "/用户-2"}, {pkg, literal + "/int_plain-2"}})
	for _, tc := range []struct{ batch, a, b string }{
		{primary, "^(" + receiver + ")$", "^(" + literal + ")$"},
		{confirmation, "^" + receiver + "$/^用户$", "^" + literal + "$/^int_plain$"},
	} {
		if !strings.Contains(tc.batch, pkg+"\t"+profile+"\t"+tc.a+"\n") ||
			!strings.Contains(tc.batch, pkg+"\tcodegen-integer-literals\t"+tc.b+"\n") {
			t.Fatalf("codegen profiles must go to separate binaries:\n%s", tc.batch)
		}
	}
	expected, batch := root+"/expected.json", root+"/batch.tsv"
	const items = `[{"Package":"pkg/codegen","Name":"BenchmarkGlobalReceiverName/用户-2"},{"Package":"pkg/codegen","Name":"BenchmarkCompileDecimalIntegerLiterals/int_plain-2"}]`
	writeFixture(t, expected, `{"Base":`+items+`,"Head":`+items+"}")
	writeFixture(t, batch, confirmation)
	args := []string{"--verify-profile-batch", "confirmation", expected, batch}
	if err := run(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, batch, strings.NewReplacer(profile, "codegen-integer-literals", "codegen-integer-literals", profile).Replace(confirmation))
	if err := run(args, io.Discard); err == nil {
		t.Fatal("accepted swapped codegen profiles")
	}
}

func TestCodegenMigrationStateInventoryRequiresNativeCohort(t *testing.T) {
	const pkg, profile = "pkg/codegen", "codegen-migration-state"
	const migration, receiver = "BenchmarkMigrationStateValidation", "BenchmarkGlobalReceiverName"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const receiverRows = receiver + "/User" + measurement + receiver + "/_Record" + measurement + receiver + "/用户" + measurement
	const unrelated = "BenchmarkCompileDecimalIntegerLiterals/int_plain" + measurement
	var migrationRows strings.Builder
	for _, size := range []string{"empty", "small", "large"} {
		for _, op := range []string{"validate", "load/reference", "load/strict", "save/reference", "save/strict"} {
			migrationRows.WriteString(migration + "/" + size + "/" + op + measurement)
		}
	}
	cohort := migrationRows.String() + receiverRows
	missingMigration := strings.ReplaceAll(cohort, migration+"/large/save/strict"+measurement, "")
	missingReceiver := strings.ReplaceAll(cohort, receiver+"/用户"+measurement, "")
	work := benchmarkTempDir(t)
	ordinary, isolated := work+"/ordinary.log", work+"/isolated.log"
	for _, tc := range []struct {
		label, ordinary, isolated string
		valid                     bool
	}{
		{"exact cohort", cohort, cohort, true},
		{"migration leaf omitted", missingMigration, missingMigration, false},
		{"receiver leaf omitted", missingReceiver, missingReceiver, false},
		{"receiver root omitted", migrationRows.String(), migrationRows.String(), false},
		{"unexpected isolated leaf", cohort, cohort + unrelated, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+unrelated+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run([]string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("migration inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
	primary := formatShard(benchShard{Groups: []benchGroup{{Package: pkg, Name: migration}, {Package: pkg, Name: receiver}}})
	confirmation := formatConfirmationBatch([]sampleKey{{pkg, migration + "/small/load/strict-2"}, {pkg, receiver + "/用户-2"}})
	for _, tc := range []struct{ batch, migrationFilter, receiverFilter string }{
		{primary, "^(" + migration + ")$", "^(" + receiver + ")$"},
		{confirmation, "^" + migration + "$/^small$/^load$/^strict$", "^" + receiver + "$/^用户$"},
	} {
		if !strings.Contains(tc.batch, pkg+"\t"+profile+"\t"+tc.migrationFilter+"\n") ||
			!strings.Contains(tc.batch, pkg+"\tcodegen-global-receiver\t"+tc.receiverFilter+"\n") {
			t.Fatalf("migration and receiver must use separate measured binaries:\n%s", tc.batch)
		}
	}
}

func TestLuviaGatewayIdentityHasSixSeparateLeaves(t *testing.T) {
	const pkg, profile = "pkg/lux/luvia", "luvia-gateway-identity"
	const root, primaryKeys = "BenchmarkGatewayIdentity", "BenchmarkPrimaryKeys"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	var six strings.Builder
	for _, kind := range []string{"anonymous", "authenticated", "typed-nil"} {
		for _, stage := range []string{"before", "after"} {
			six.WriteString(root + "/" + kind + "/" + stage + measurement)
		}
	}
	all := six.String()
	missing := strings.ReplaceAll(all, root+"/typed-nil/before"+measurement, "")
	changed := strings.ReplaceAll(all, "/before-2", "/previous-2")
	const trace = primaryKeys + "/rows" + measurement
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"exact", all, all, true},
		{"missing in isolation", all, missing, false},
		{"missing on both", missing, missing, false},
		{"same renamed leaves", changed, changed, false},
		{"primary trace included", all, all + trace, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+trace+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run([]string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("GatewayIdentity inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
	primary := formatShard(benchShard{Groups: []benchGroup{{Package: pkg, Name: root}, {Package: pkg, Name: primaryKeys}}})
	if !strings.Contains(primary, pkg+"\t"+profile+"\t^("+root+")$\n") ||
		!strings.Contains(primary, pkg+"\tluvia-primary-trace\t^("+primaryKeys+")$\n") {
		t.Fatalf("Luvia profiles must go to separate binaries:\n%s", primary)
	}
	required := []sampleKey{{pkg, root + "/authenticated/before-2"}, {pkg, root + "/authenticated/after-2"}, {pkg, primaryKeys + "/rows-2"}}
	confirmation := formatConfirmationBatch(required)
	expected, batch := dir+"/expected.json", dir+"/batch.tsv"
	data, err := json.Marshal(expectedSamples{Base: required, Head: required})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, expected, string(data))
	writeFixture(t, batch, confirmation)
	args := []string{"--verify-profile-batch", "confirmation", expected, batch}
	if err := run(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, batch, strings.NewReplacer(profile, "luvia-primary-trace", "luvia-primary-trace", profile).Replace(confirmation))
	if err := run(args, io.Discard); err == nil {
		t.Fatal("accepted swapped Luvia profiles")
	}
}

func TestLuxShortPathPreservesAllNativeLeaves(t *testing.T) {
	const pkg, profile = "pkg/lux", "lux-short-path"
	const strict, decimal, sibling = "BenchmarkStrictFilterContract", "BenchmarkDecimalAlignment", "BenchmarkFormatDecimal"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	var selected strings.Builder
	for _, kind := range []string{"Bool", "Contains", "Float", "Int", "Search", "String", "String1KiB", "Time"} {
		for _, stage := range []string{"Before", "After"} {
			selected.WriteString(strict + "/" + kind + "/" + stage + measurement)
		}
	}
	for _, op := range []string{"Add", "Sub"} {
		for _, mode := range []string{"near", "same", "zero"} {
			for _, stage := range []string{"before", "after"} {
				selected.WriteString(decimal + "/" + op + "/" + mode + "/" + stage + measurement)
			}
		}
	}
	all := selected.String()
	missingStrict := strings.ReplaceAll(all, strict+"/Time/After"+measurement, "")
	missingDecimal := strings.ReplaceAll(all, decimal+"/Add/zero/after"+measurement, "")
	const untouched = sibling + "/example" + measurement
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	for _, tc := range []struct {
		name, normal, projected string
		valid                   bool
	}{
		{"exact", all, all, true},
		{"missing strict", missingStrict, missingStrict, false},
		{"missing decimal", missingDecimal, missingDecimal, false},
		{"sibling joined isolation", all, all + untouched, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.normal+untouched+"PASS\n")
			writeFixture(t, isolated, tc.projected+"PASS\n")
			if err := run([]string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("Lux short-path inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
	confirmation := formatConfirmationBatch([]sampleKey{{pkg, strict + "/Time/After-2"}, {pkg, decimal + "/Add/zero/after-2"}, {pkg, sibling + "/example-2"}})
	for _, route := range []string{
		pkg + "\t" + profile + "\t^" + strict + "$/^Time$/^After$|^" + decimal + "$/^Add$/^zero$/^after$\n",
		pkg + "\tdefault\t^" + sibling + "$/^example$\n",
	} {
		if !strings.Contains(confirmation, route) {
			t.Fatalf("Lux confirmation did not preserve route %q in:\n%s", route, confirmation)
		}
	}
}

func TestAPIRequestLogProfileKeepsExactLeaves(t *testing.T) {
	const profile = "api-request-log"
	const pkg = "pkg/lux/api"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	const other = "BenchmarkHTTPCompletionSampling/disabled" + measurement
	const delivered = "BenchmarkRequestLogDelivered" + measurement
	var samples strings.Builder
	for _, name := range []string{"disabled", "full", "synchronous", "unsampled"} {
		samples.WriteString("BenchmarkRequestLogBoundary/" + name + measurement)
	}
	partial := samples.String()
	full := partial + delivered
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	for _, tc := range []struct {
		name, profile, ordinary, isolated string
		valid                             bool
	}{
		{"complete", profile, full + other, full, true},
		{"same missing delivered", profile, partial + other, partial, false},
		{"same missing boundary", profile, delivered + other, delivered, false},
		{"includes completion sampling", profile, full + other, full + other, false},
		{"ordinary profile retains all", "api-non-identity", full + other, full + other, true},
		{"ordinary profile loses delivered", "api-non-identity", full + other, partial + other, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			args := []string{"--verify-profile-inventory", pkg, tc.profile, ordinary, isolated}
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestAPIRequestLogPrimaryAndConfirmationProfiles(t *testing.T) {
	const pkg = "pkg/lux/api"
	const boundary = "BenchmarkRequestLogBoundary"
	const delivered = "BenchmarkRequestLogDelivered"
	const other = "BenchmarkHTTPCompletionSampling"
	groups := []benchGroup{{Package: pkg, Name: boundary}, {Package: pkg, Name: delivered}, {Package: pkg, Name: other}}
	keys := []sampleKey{{pkg, boundary + "/full-2"}, {pkg, delivered + "-2"}, {pkg, other + "/disabled-2"}}
	body, err := json.Marshal(expectedSamples{Base: keys, Head: keys})
	if err != nil {
		t.Fatal(err)
	}
	dir := benchmarkTempDir(t)
	expected, batch := dir+"/expected.json", dir+"/batch.tsv"
	writeFixture(t, expected, string(body))
	for _, tc := range []struct{ phase, batch string }{
		{"primary", formatShard(benchShard{Groups: groups})},
		{"confirmation", formatConfirmationBatch(keys)},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			if strings.Count(tc.batch, "\tapi-request-log\t") != 1 ||
				!strings.Contains(tc.batch, "\tapi-non-identity\t") {
				t.Fatalf("wrong profile routing:\n%s", tc.batch)
			}
			args := []string{"--verify-profile-batch", tc.phase, expected, batch}
			writeFixture(t, batch, tc.batch)
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, batch, strings.Replace(tc.batch, "\tapi-request-log\t", "\tapi-non-identity\t", 1))
			if err := run(args, io.Discard); err == nil {
				t.Fatal("accepted request-log leaves in the stock profile")
			}
		})
	}
}

func TestAPIBodyReadAndQuoteInventories(t *testing.T) {
	const pkg = "pkg/lux/api"
	const bodyRead, reverse = "BenchmarkBodyRead", "BenchmarkBodyReadReverse"
	const unrelated = "BenchmarkJSONQuoteInvalidCandidate"
	leaves := benchmarkCaseProduct([]string{"0", "128", "4096", "4097", "65536"}, []string{"direct", "previous"})
	verifyExactProfileInventory(t, pkg, unrelated, "api-body-read", bodyRead, leaves, "2/direct",
		exactProfileMeasurements(reverse, leaves))
	verifyExactProfileInventory(t, pkg, unrelated, "api-body-read", reverse, leaves, "2/direct",
		exactProfileMeasurements(bodyRead, leaves))
	verifyExactProfileInventory(t, pkg, "BenchmarkJSONQuoteInvalidCandidate", "api-json-quote-candidate",
		"BenchmarkJSONQuoteCandidate", benchmarkCaseProduct(
			[]string{"empty", "ascii16", "ascii1024", "unicode24", "unicode1026", "escapes24", "html"},
			[]string{"current", "manual-strict", "stdlib"}), "empty/unverified")
}

func TestAPIIntelProfilesKeepCompleteOriginalInventories(t *testing.T) {
	const pkg = "pkg/lux/api"
	const identity = "BenchmarkIdentityConditionValidity"
	const subject = "BenchmarkIdentitySubjectVisibility"
	const handler = "BenchmarkHandlerPanicFormatting"
	const buffer = "BenchmarkHandlerResponseBuffer"
	const websocket = "BenchmarkWSConnectionRegistrations"
	identityLeaves := benchmarkCaseProduct([]string{"empty", "member", "missing", "wrong-kind"},
		[]string{"EnumChecked", "EnumReference", "OwnChecked", "OwnReference", "TextChecked", "TextReference"})
	subjectLeaves := []string{"pointer/reference", "pointer/subject", "value/reference", "value/subject"}
	handlerLeaves := []string{"BusinessError/Before", "BusinessError/After", "OpaquePanic/Before", "OpaquePanic/After",
		"StringPanic/Before", "StringPanic/After", "Success/Before", "Success/After"}
	bufferLeaves := []string{"BusinessError", "Bytes4KiB", "Empty", "Int"}
	verifyExactProfileInventory(t, pkg, "BenchmarkIdentityEnumArray", "api-identity-condition",
		identity, identityLeaves, "member/Unverified", exactProfileMeasurements(subject, subjectLeaves))
	verifyExactProfileInventory(t, pkg, "BenchmarkIdentityEnumArray", "api-identity-condition",
		subject, subjectLeaves, "other/reference", exactProfileMeasurements(identity, identityLeaves))
	verifyExactProfileInventory(t, pkg, "BenchmarkWSConnectionRegistrationCold", "api-handler-panic",
		handler, handlerLeaves, "Success/Alternate", exactProfileMeasurements(buffer, bufferLeaves))
	verifyExactProfileInventory(t, pkg, "BenchmarkWSConnectionRegistrationCold", "api-handler-panic",
		buffer, bufferLeaves, "Other", exactProfileMeasurements(handler, handlerLeaves))
	verifyExactProfileInventory(t, pkg, "BenchmarkWSConnectionRegistrationCold", "api-websocket-registrations",
		websocket, []string{"size=1/checked", "size=1/former", "size=8/checked", "size=8/former",
			"size=64/checked", "size=64/former"}, "size=128/checked")
	verifyExactProfileInventory(t, pkg, "BenchmarkResponseOriginContended", "api-response-origin-run",
		"BenchmarkResponseOriginRun", []string{"bounded", "unbounded"}, "other")
}

func TestAPIIntelProfilesKeepBroadInventoryAndRouteExclusively(t *testing.T) {
	const pkg = "pkg/lux/api"
	const identity = "BenchmarkIdentityConditionValidity"
	const subject = "BenchmarkIdentitySubjectVisibility"
	const handler = "BenchmarkHandlerPanicFormatting"
	const buffer = "BenchmarkHandlerResponseBuffer"
	const websocket = "BenchmarkWSConnectionRegistrations"
	const other = "BenchmarkWSConnectionRegistrationCold"
	const origin, contended = "BenchmarkResponseOriginRun", "BenchmarkResponseOriginContended"
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	handlerRow, websocketRow := handler+"/OpaquePanic/Before"+measurement, websocket+"/size=64/checked"+measurement
	bufferRow := buffer + "/Int" + measurement
	originRow := origin + "/unbounded" + measurement
	broad := handlerRow + bufferRow + websocketRow + originRow + contended + measurement + other + "/false" + measurement
	writeFixture(t, ordinary, identity+"/member/EnumChecked"+measurement+subject+"/value/reference"+measurement+broad+"PASS\n")
	writeFixture(t, isolated, broad+"PASS\n")
	args := []string{"--verify-profile-inventory", pkg, "api-non-identity", ordinary, isolated}
	if err := run(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{handlerRow, bufferRow, websocketRow, originRow} {
		writeFixture(t, isolated, strings.Replace(broad, row, "", 1)+"PASS\n")
		if err := run(args, io.Discard); err == nil {
			t.Fatalf("broad benchmark binary lost its verified row: %s", row)
		}
	}
	writeFixture(t, isolated, broad+subject+"/value/reference"+measurement+"PASS\n")
	if err := run(args, io.Discard); err == nil {
		t.Fatal("broad benchmark binary accepted an isolated identity subject leaf")
	}

	keys := []sampleKey{{pkg, identity + "/member/EnumChecked-2"}, {pkg, subject + "/value/reference-2"},
		{pkg, handler + "/Success/Before-2"}, {pkg, buffer + "/Int-2"},
		{pkg, websocket + "/size=64/checked-2"}, {pkg, other + "/false-2"}, {pkg, origin + "/unbounded-2"}, {pkg, contended + "-2"}}
	groups := []benchGroup{{Package: pkg, Name: identity}, {Package: pkg, Name: subject},
		{Package: pkg, Name: handler}, {Package: pkg, Name: buffer},
		{Package: pkg, Name: websocket}, {Package: pkg, Name: other}, {Package: pkg, Name: origin}, {Package: pkg, Name: contended}}
	body, err := json.Marshal(expectedSamples{Base: keys, Head: keys})
	if err != nil {
		t.Fatal(err)
	}
	expected, batch := dir+"/expected.json", dir+"/batch.tsv"
	writeFixture(t, expected, string(body))
	for _, tc := range []struct{ phase, batch string }{
		{"primary", formatShard(benchShard{Groups: groups})},
		{"confirmation", formatConfirmationBatch(keys)},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			for _, profile := range []string{"api-identity-condition", "api-handler-panic", "api-websocket-registrations", "api-response-origin-run", "api-non-identity"} {
				if strings.Count(tc.batch, "\t"+profile+"\t") != 1 {
					t.Fatalf("wrong routed profile %s in %s", profile, tc.batch)
				}
			}
			for root, profile := range map[string]string{subject: "api-identity-condition", buffer: "api-handler-panic",
				origin: "api-response-origin-run", contended: "api-non-identity"} {
				for _, row := range strings.Split(tc.batch, "\n") {
					if strings.Contains(row, root) && !strings.Contains(row, "\t"+profile+"\t") {
						t.Fatalf("misrouted %s in %s", root, row)
					}
				}
			}
			args := []string{"--verify-profile-batch", tc.phase, expected, batch}
			writeFixture(t, batch, tc.batch)
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			for _, profile := range []string{"api-handler-panic", "api-response-origin-run"} {
				writeFixture(t, batch, strings.Replace(tc.batch, "\t"+profile+"\t", "\tapi-non-identity\t", 1))
				if err := run(args, io.Discard); err == nil {
					t.Fatalf("accepted %s samples from a different benchmark binary", profile)
				}
			}
		})
	}
}

func TestRPCHandlerPanicProfileKeepsAllEightLeavesAndRoutesBothPhases(t *testing.T) {
	const pkg, root, profile = "pkg/lux/rpc", "BenchmarkHandlerPanicFormatting", "rpc-handler-panic"
	leaves := benchmarkCaseProduct([]string{"BusinessError", "OpaquePanic", "StringPanic", "Success"}, []string{"Before", "After"})
	verifyExactProfileInventory(t, pkg, "BenchmarkRPCUUIDTraceGuard", profile, root, leaves, "Success/Alternate")
	verifyExactProfileRouting(t, pkg, "BenchmarkRPCUUIDTraceGuard", profile, root, "Success/After", "^Success$/^After$")
}

func TestRPCInventoryRejectsUnsupportedProfile(t *testing.T) {
	if err := verifyRPCProfileLeaves("not-rpc", nil); err == nil {
		t.Fatal("unknown RPC inventory profile accepted")
	}
}

func TestTransportRejectionAndReplacementInventoriesAndRouting(t *testing.T) {
	const rpc, h2 = "pkg/lux/rpc", "pkg/lux/h2transport"
	const rpcRoot, h2Root = "BenchmarkRPCPoolReturnRejection", "BenchmarkTaskDeadlineReplacement"
	const rpcProfile, h2Profile = "rpc-pool-return-rejection", "h2-task-deadline-replacement"
	verifyExactProfileInventory(t, rpc, "BenchmarkRPC_Ping", rpcProfile, rpcRoot,
		[]string{"closed/after", "closed/before", "full/after", "full/before"}, "other/before")
	verifyExactProfileInventory(t, h2, "BenchmarkRequestHead", h2Profile, h2Root,
		benchmarkCaseProduct([]string{"1", "8", "128"}, []string{"conditional", "scan"}), "16/scan")
	verifyExactProfileRouting(t, rpc, "BenchmarkRPC_Ping", rpcProfile, rpcRoot, "full/after", "^full$/^after$")
	verifyExactProfileRouting(t, h2, "BenchmarkRequestHead", h2Profile, h2Root, "128/conditional", "^128$/^conditional$")
}

func TestReserveDataInventoryAndRouting(t *testing.T) {
	const pkg, root, profile = "pkg/lux/h2transport", "BenchmarkReserveData", "h2-reserve-data"
	verifyExactProfileInventory(t, pkg, "BenchmarkRequestHead", profile, root, []string{""}, "alternate")
	verifyExactProfileRouting(t, pkg, "BenchmarkRequestHead", profile, root, "", "")
}

func TestSealedCompilerProfilesKeepAllLeavesAndRouteConfirmation(t *testing.T) {
	for _, tc := range []struct {
		pkg, control, profile, root, target, filter string
		leaves                                      []string
	}{
		{"pkg/codegen", "BenchmarkRelationResolverEmission", "codegen-find-read", "BenchmarkFindRead", "", "", []string{""}},
		{"pkg/codegen", "BenchmarkRelationResolverEmission", "codegen-numeric-range", "BenchmarkNumericRangeValidation", "none", "^none$", []string{"none", "positive", "signed_int", "signed_float"}},
		{"pkg/semantic", "BenchmarkReachableEventEmits", "semantic-event-snapshot", "BenchmarkEventSnapshotContract", "nested_types_0", "^nested_types_0$", []string{"nested_types_0", "nested_types_1", "nested_types_16", "nested_types_128"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			verifyExactProfileInventory(t, tc.pkg, tc.control, tc.profile, tc.root, tc.leaves, "unknown")
			verifyExactProfileRouting(t, tc.pkg, tc.control, tc.profile, tc.root, tc.target, tc.filter)
		})
	}
}

func TestAPIJSONListMetadataCompleteInventory(t *testing.T) {
	groups := benchmarkCaseProduct([]string{"filters", "escaped", "sorters"}, []string{"0", "1", "16", "100"})
	leaves := benchmarkCaseProduct(append(groups, "chinese72KB/1"), []string{"metadata", "request"})
	verifyExactProfileInventory(t, "pkg/lux/api", "BenchmarkStreamAPIClassification", "api-json-list-metadata",
		"BenchmarkJSONListMetadata", leaves, "filters/2/metadata")
}

func TestAPIWebSocketJSONEnvelopeInventory(t *testing.T) {
	const pkg, profile = "pkg/lux/api", "api-websocket-json-envelope"
	const envelope, neighbor = "BenchmarkWSJSONEnvelopeUnicode", "BenchmarkJSONRequestUnicode"
	leaves := benchmarkCaseProduct(
		[]string{"ascii16", "ascii1024", "unicode24", "unicode1026", "unicode72000", "escaped", "nested", "subscribe"},
		[]string{"before", "strict"})
	verifyExactProfileInventory(t, pkg, neighbor, profile, envelope, leaves, "subscribe/unverified")

	dir := benchmarkTempDir(t)
	ordinary, broad := dir+"/ordinary.log", dir+"/broad.log"
	full := exactProfileMeasurements(envelope, leaves)
	control := exactProfileMeasurements(neighbor, []string{"ascii1024/strict"})
	writeFixture(t, ordinary, full+control+"PASS\n")
	args := []string{"--verify-profile-inventory", pkg, "api-non-identity", ordinary, broad}
	writeFixture(t, broad, full+control+"PASS\n")
	if err := run(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, leaf := range leaves {
		missing := strings.Replace(full, exactProfileMeasurements(envelope, []string{leaf}), "", 1)
		writeFixture(t, broad, missing+control+"PASS\n")
		if err := run(args, io.Discard); err == nil {
			t.Fatalf("broad discovery accepted a missing WebSocket JSON envelope leaf %s", leaf)
		}
	}
}

func TestAPIStreamSourceReleaseInventoriesAndSampling(t *testing.T) {
	const pkg, profile = "pkg/lux/api", "api-stream-source-release"
	const root, neighbor = "BenchmarkStreamSourceReleaseRecovery", "BenchmarkStreamPreparation"
	leaves := []string{"1/Before", "1/After", "64/Before", "64/After"}
	verifyExactProfileInventory(t, pkg, neighbor, profile, root, leaves, "128/After")

	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	measurements := exactProfileMeasurements(neighbor, []string{""})
	full := exactProfileMeasurements(root, leaves)
	writeFixture(t, ordinary, full+measurements+"PASS\n")
	writeFixture(t, isolated, full+measurements+"PASS\n")
	broad := []string{"--verify-profile-inventory", pkg, "api-non-identity", ordinary, isolated}
	if err := run(broad, io.Discard); err != nil {
		t.Fatal(err)
	}
	keys := []sampleKey{{pkg, neighbor + "-2"}}
	for _, leaf := range leaves {
		sample := exactProfileMeasurements(root, []string{leaf})
		writeFixture(t, isolated, strings.Replace(full, sample, "", 1)+measurements+"PASS\n")
		if err := run(broad, io.Discard); err == nil {
			t.Fatalf("broad discovery accepted a missing release leaf %s", leaf)
		}
		keys = append(keys, sampleKey{pkg, root + "/" + leaf + "-2"})
	}
	data, err := json.Marshal(expectedSamples{Base: keys, Head: keys})
	if err != nil {
		t.Fatal(err)
	}
	expected, batch := dir+"/expected.json", dir+"/batch.tsv"
	writeFixture(t, expected, string(data))
	groups := []benchGroup{{Package: pkg, Name: root}, {Package: pkg, Name: neighbor}}
	for _, tc := range []struct{ phase, rows string }{
		{"primary", formatShard(benchShard{Groups: groups})},
		{"confirmation", formatConfirmationBatch(keys)},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			writeFixture(t, batch, tc.rows)
			args := []string{"--verify-profile-batch", tc.phase, expected, batch}
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			wrong := strings.Replace(tc.rows, "\t"+profile+"\t", "\tapi-non-identity\t", 1)
			writeFixture(t, batch, wrong)
			if err := run(args, io.Discard); err == nil {
				t.Fatal("accepted stream source release sampling in the broad binary")
			}
		})
	}
}

func TestAPIJSONListMetadataKeepsBroadInventoryAndRoutesExclusively(t *testing.T) {
	const pkg = "pkg/lux/api"
	const profile = "api-json-list-metadata"
	const list = "BenchmarkJSONListMetadata"
	const stream = "BenchmarkStreamAPIClassification"
	const ws = "BenchmarkWSJSONSubscriptionMetadata"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	broad := list + "/filters/0/metadata" + measurement + stream + measurement + ws + measurement
	dir := benchmarkTempDir(t)
	ordinary, isolated := dir+"/ordinary.log", dir+"/isolated.log"
	writeFixture(t, ordinary, broad+"PASS\n")
	args := []string{"--verify-profile-inventory", pkg, "api-non-identity", ordinary, isolated}
	for _, tc := range []struct {
		missing string
		valid   bool
	}{{"", true}, {list + "/filters/0/metadata" + measurement, false}, {stream + measurement, false}, {ws + measurement, false}} {
		binary := broad
		if tc.missing != "" {
			binary = strings.Replace(broad, tc.missing, "", 1)
		}
		writeFixture(t, isolated, binary+"PASS\n")
		if err := run(args, io.Discard); (err == nil) != tc.valid {
			t.Fatalf("broad binary missing %q valid=%v: %v", tc.missing, tc.valid, err)
		}
	}
	keys := []sampleKey{{pkg, list + "/filters/0/metadata-2"}, {pkg, stream + "-2"}, {pkg, ws + "-2"}}
	groups := []benchGroup{{Package: pkg, Name: list}, {Package: pkg, Name: stream}, {Package: pkg, Name: ws}}
	payload, err := json.Marshal(expectedSamples{Base: keys, Head: keys})
	if err != nil {
		t.Fatal(err)
	}
	expected, batch := dir+"/expected.json", dir+"/batch.tsv"
	writeFixture(t, expected, string(payload))
	for _, tc := range []struct{ phase, batch string }{
		{"primary", formatShard(benchShard{Groups: groups})},
		{"confirmation", formatConfirmationBatch(keys)},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			if strings.Count(tc.batch, "\t"+profile+"\t") != 1 || strings.Count(tc.batch, "\tapi-non-identity\t") != 1 {
				t.Fatalf("incorrect route:\n%s", tc.batch)
			}
			args := []string{"--verify-profile-batch", tc.phase, expected, batch}
			writeFixture(t, batch, tc.batch)
			if err := run(args, io.Discard); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, batch, strings.Replace(tc.batch, "\t"+profile+"\t", "\tapi-non-identity\t", 1))
			if err := run(args, io.Discard); err == nil {
				t.Fatal("accepted JSONList metadata measurements in the broad profile")
			}
		})
	}
}

func TestPGSQLTraceProfileRequiresBothOriginalLeaves(t *testing.T) {
	const pkg, profile = "pkg/lux/pg", "pg-sql-trace"
	const inactive, sampled = "BenchmarkInactiveSQLTrace", "BenchmarkSampledSQLTrace"
	const measurement = "-2 1 3 ns/op 0 B/op 0 allocs/op\n"
	first, second := inactive+measurement, sampled+measurement
	full, sibling := first+second, "BenchmarkDurationScanTarget/days"+measurement
	root := benchmarkTempDir(t)
	ordinary, isolated := root+"/ordinary.log", root+"/isolated.log"
	args := []string{"--verify-profile-inventory", pkg, profile, ordinary, isolated}
	for _, tc := range []struct {
		name, ordinary, isolated string
		valid                    bool
	}{
		{"complete", full, full, true},
		{"missing isolated", full, first, false},
		{"missing both", first, first, false},
		{"missing inactive both", second, second, false},
		{"renamed both", inactive + "/other" + measurement + second, inactive + "/other" + measurement + second, false},
		{"extra both", full + inactive + "/other" + measurement, full + inactive + "/other" + measurement, false},
		{"duplicate", full, full + first, false},
		{"unrelated", full, full + sibling, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, ordinary, tc.ordinary+sibling+"PASS\n")
			writeFixture(t, isolated, tc.isolated+"PASS\n")
			if err := run(args, io.Discard); (err == nil) != tc.valid {
				t.Fatalf("SQL trace inventory valid=%v: %v", tc.valid, err)
			}
		})
	}
	for _, name := range []string{inactive, sampled} {
		verifyPairedProfileBatches(t, root, pkg, profile, name, "BenchmarkDurationScanTarget", name+"-2")
	}
}
