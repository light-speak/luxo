package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/benchlayout"
)

func TestIsolationProfileCommand(t *testing.T) {
	for _, tc := range []struct{ pkg, want string }{
		{"pkg/lux/api", "api-non-identity\t.\napi-local-route-export\t^BenchmarkLocalRouteExport$\n" +
			"api-static-value-params\t^BenchmarkStaticValueParams$\n" +
			"api-static-param-slot\t^BenchmarkStaticParamSlot$\n" +
			"api-canonical-json\t^BenchmarkCanonicalJSON(Structured|Typed|Bytes|Float|Value|Integer)$\n" +
			"api-binary-param-lookup\t^BenchmarkBinaryParamLookup$\n" +
			"api-request-log\t^BenchmarkRequestLogBoundary$|^BenchmarkRequestLogDelivered$\n" +
			"api-identity-condition\t^BenchmarkIdentityConditionValidity$|^BenchmarkIdentitySubjectVisibility$\n" +
			"api-handler-panic\t^BenchmarkHandlerPanicFormatting$|^BenchmarkHandlerResponseBuffer$\n" +
			"api-websocket-registrations\t^BenchmarkWSConnectionRegistrations$\n" +
			"api-response-origin-run\t^BenchmarkResponseOriginRun$\n" +
			"api-body-read\t^BenchmarkBodyRead$|^BenchmarkBodyReadReverse$\n" +
			"api-json-quote-candidate\t^BenchmarkJSONQuoteCandidate$\n" +
			"api-json-list-metadata\t^BenchmarkJSONListMetadata$\n" +
			"api-stream-source-release\t^BenchmarkStreamSourceReleaseRecovery$\n" +
			"api-websocket-json-envelope\t^BenchmarkWSJSONEnvelopeUnicode$\n"},
		{"pkg/lux/luvia", "luvia-primary-trace\t^BenchmarkPrimaryKeys$|^BenchmarkTraceEncodingComparison$\n" +
			"luvia-gateway-identity\t^BenchmarkGatewayIdentity$\n" +
			"luvia-auth-middleware\t^BenchmarkAuthMiddlewareIsolation$\n" +
			"luvia-auth-upgrade-headers\t^BenchmarkAuthUpgradeHeaders$\n" +
			"luvia-latency-percentiles\t^BenchmarkLatencyPercentiles$\n" +
			"luvia-merge-destination\t^BenchmarkMergeDestination$\n" +
			"luvia-resolved-fields\t^BenchmarkValidateResolvedFields$\n" +
			"luvia-convenience-keys\t^BenchmarkConvenienceKeyParentValidation$\n"},
		{"pkg/codegen", "codegen-integer-literals\t^BenchmarkCompileDecimalIntegerLiterals$\n" +
			"codegen-global-receiver\t^BenchmarkGlobalReceiverName$\n" +
			"codegen-migration-state\t^BenchmarkGlobalReceiverName$|^BenchmarkMigrationStateValidation$\n" +
			"codegen-relation-loader\t^BenchmarkRelationLoaderGeneration$\n" +
			"codegen-find-read\t^BenchmarkFindRead$\ncodegen-numeric-range\t^BenchmarkNumericRangeValidation$\n"},
		{"pkg/semantic", "semantic-event-emits\t^BenchmarkCollectEventEmits$\nsemantic-event-snapshot\t^BenchmarkEventSnapshotContract$\n" +
			"semantic-scope-lookup\t^(BenchmarkScopeLookup|BenchmarkScopeLookupReadOnly)$\n" +
			"semantic-identity-field-lookup\t^BenchmarkIdentityInheritedFieldLookup$\n"},
		{"pkg/lux", "lux-short-path\t^BenchmarkStrictFilterContract$|^BenchmarkDecimalAlignment$\n"},
		{"pkg/lux/rpc", "rpc-owned-request\t^BenchmarkLRPCOwnedRequest$\n" +
			"rpc-deadline-classification\t^BenchmarkRPCDeadlineClassification$\n" +
			"rpc-nil-context-guard\t^BenchmarkRPCNilContextGuard$\n" +
			"rpc-prepared-frame\t^BenchmarkLRPCPreparedFrame$\n" +
			"rpc-frame-reuse\t^BenchmarkLRPCConnectionFrameReuseCandidate$\n" +
			"rpc-handler-panic\t^BenchmarkHandlerPanicFormatting$\n" +
			"rpc-pool-return-rejection\t^BenchmarkRPCPoolReturnRejection$\n"},
		{"pkg/lux/h2transport", "h2-task-deadline-replacement\t^BenchmarkTaskDeadlineReplacement$\n" +
			"h2-reserve-data\t^BenchmarkReserveData$\n"},
		{"pkg/lux/pg", "pg-duration-write-reject\t^BenchmarkDurationWriteReject$\n" +
			"pg-database-binding\t^BenchmarkDatabaseBinding$\n" +
			"pg-bound-query\t^BenchmarkBoundDatabaseQuery$\n" +
			"pg-builder-unique-assignments\t^BenchmarkBuilderUniqueAssignments$\n" +
			"pg-sql-trace\t^BenchmarkInactiveSQLTrace$|^BenchmarkSampledSQLTrace$\n"},
		{"pkg/lux/dialect/pg", ""},
		{"pkg/lux/queue", "queue-stream-name\t^BenchmarkQueueStreamName$\n"},
	} {
		var output bytes.Buffer
		if err := run([]string{"isolation-profile", tc.pkg}, nil, &output, io.Discard); err != nil || output.String() != tc.want {
			t.Fatalf("discovery profile for %s = %q, %v", tc.pkg, &output, err)
		}
	}
	if err := run([]string{"isolation-profile", benchlayout.CodegenPackage}, nil, closedIsolationWriter{}, io.Discard); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("isolation output failure = %v", err)
	}
}

func TestConvenienceKeyProfileRejectsMissingFixture(t *testing.T) {
	root := newBenchmarkRunTree(t)
	for _, fixture := range []string{"convenience_keys_bench_test.go", "primary_keys_bench_test.go"} {
		writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.LuviaPackage, fixture), "package luvia")
	}
	_, _, err := compileOverlay(root, benchlayout.LuviaPackage, false, "luvia-convenience-keys")
	if err == nil || !strings.Contains(err.Error(), "missing Luvia convenience keys test fixture") {
		t.Fatalf("missing primary-key baseline fixture returned %v", err)
	}
	if !strings.Contains(performanceProfile+"\n", "\nluvia-convenience-keys-overlay-v1\n") {
		t.Fatal("performance compile profile lacks a convenience fixture binding")
	}
}

type closedIsolationWriter struct{}

func (closedIsolationWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestLinkedOverlaysPreserveFixtureBoundaries(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pkg, profile string
		assert       func(*testing.T, map[string]string, string)
	}{
		{benchlayout.APIPackage, "api-local-route-export", func(t *testing.T, replace map[string]string, dir string) {
			verifyOnlyListedTestFiles(t, replace, dir, "local_input_bench_test.go")
		}},
		{benchlayout.APIPackage, "api-canonical-json", verifyAPICanonicalJSONOverlay},
		{benchlayout.APIPackage, "api-binary-param-lookup", func(t *testing.T, replace map[string]string, dir string) {
			verifyOnlyListedTestFiles(t, replace, dir, "binary_param_lookup_test.go")
		}},
		{"pkg/lux/rpc", "rpc-owned-request", verifyRPCOwnedRequestOverlay},
		{"pkg/lux/rpc", "rpc-deadline-classification", verifyRPCDeadlineOverlay},
		{"pkg/lux/rpc", "rpc-nil-context-guard", verifyRPCNilContextGuardOverlay},
		{"pkg/lux/rpc", "rpc-prepared-frame", func(t *testing.T, replace map[string]string, dir string) {
			verifyNativePairedFixture(t, replace, dir, "frame_prepared_bench_test.go", "8f4ca28038d34633c5ef5b4379d2621a51272237aaf249b9e4d769538db2053e")
		}},
		{"pkg/lux/nats/queue", "queue-stream-name", func(t *testing.T, replace map[string]string, dir string) {
			verifyNativePairedFixture(t, replace, dir, "nats_retry_bench_test.go", "0f0a5195bb203151b16c1ec768d139153e822c29c7143da8193de9369ac8d8e6")
		}},
		{benchlayout.APIPackage, benchlayout.APINonIdentityProfile, verifyAPIBinaryListPayloadOverlay},
		{benchlayout.APIPackage, "api-request-log", verifyAPIRequestLogOverlay},
		{benchlayout.LuxPackage, benchlayout.LuxShortPathProfile, verifyLuxShortPathOverlay},
		{benchlayout.LuviaPackage, benchlayout.LuviaPrimaryTraceProfile, verifyLuviaOverlay},
		{benchlayout.LuviaPackage, benchlayout.LuviaGatewayIdentityProfile, verifyLuviaGatewayIdentityOverlay},
		{benchlayout.LuviaPackage, "luvia-auth-middleware", verifyLuviaAuthMiddlewareOverlay},
		{benchlayout.LuviaPackage, "luvia-auth-upgrade-headers", func(t *testing.T, replace map[string]string, dir string) {
			verifyLuviaAuthOverlay(t, replace, dir, "middleware_upgrade_bench_test.go",
				"51a1221852e6c2488499172dbd5bb904ad157e268871ec06f9a365495b3a25aa")
		}},
		{benchlayout.LuviaPackage, "luvia-merge-destination", verifyLuviaMergeDestinationOverlay},
		{benchlayout.LuviaPackage, "luvia-convenience-keys", func(t *testing.T, replace map[string]string, dir string) {
			verifyOnlyListedTestFiles(t, replace, dir, "convenience_keys_bench_test.go",
				"primary_keys_bench_test.go", "primary_keys_baseline_test.go")
		}},
		{benchlayout.LuviaPackage, "luvia-resolved-fields", func(t *testing.T, replace map[string]string, dir string) {
			verifyOnlyListedTestFiles(t, replace, dir, "grouped_response_bench_test.go", "grouped_response_test.go",
				"merger_bench_test.go", "primary_keys_bench_test.go", "primary_keys_baseline_test.go")
		}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			file, cleanup, err := compileOverlay(root, tc.pkg, false, tc.profile)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := cleanup(); err != nil {
					t.Error(err)
				}
			}()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var overlay struct{ Replace map[string]string }
			if err := json.Unmarshal(data, &overlay); err != nil {
				t.Fatal(err)
			}
			tc.assert(t, overlay.Replace, filepath.Join(root, tc.pkg))
		})
	}
}

func verifyNativePairedFixture(t *testing.T, replace map[string]string, dir, fixture, witness string) {
	t.Helper()
	path := filepath.Join(dir, fixture)
	projected, err := os.ReadFile(replace[path])
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(projected)); got != witness {
		t.Fatalf("projection hash = %s, want native witness %s", got, witness)
	}
	delete(replace, path)
	verifyOnlyListedTestFiles(t, replace, dir, fixture)
}

func TestQueueStreamNameRequiresItsPhysicalAdapter(t *testing.T) {
	root := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, root, "pkg/lux/queue/ordinary_test.go", "package queue")
	for _, command := range []string{"compile-performance", "compile-performance-baseline", "run-performance"} {
		err := run([]string{command, root, filepath.Join(root, "bin"), "pkg/lux/queue", "queue-stream-name"}, nil, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "missing benchmark package pkg/lux/nats/queue") {
			t.Fatalf("%s fell back to the memory queue: %v", command, err)
		}
	}
}

func compilerFixtureRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRelationLoaderProfileRunsWithoutOtherTestFiles(t *testing.T) {
	root := compilerFixtureRoot(t)
	overlay, cleanup, err := compileOverlay(root, benchlayout.CodegenPackage, false, benchlayout.CodegenRelationLoaderProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	// A matching source digest cannot prove that the isolated fixture links.
	name := benchlayout.CodegenRelationLoaderBenchmark
	cmd := exec.CommandContext(t.Context(), "go", "test", "-mod=readonly", "-overlay="+overlay,
		"-run=^$", "-bench=^"+name+"$", "-benchtime=1x", "-count=1", "-cpu=2", "./"+benchlayout.CodegenPackage)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated relation loader: %v\n%s", err, data)
	}
	for _, suffix := range []string{"/1/metadata", "/1/source", "/128/metadata", "/128/source"} {
		if !bytes.Contains(data, []byte(name+suffix+"-2")) {
			t.Errorf("missing %s%s in isolated output:\n%s", name, suffix, data)
		}
	}
}

func TestCompilerBenchmarkProfilesMatchNativeFixtures(t *testing.T) {
	root := compilerFixtureRoot(t)
	for _, tc := range []struct{ pkg, profile, name, sourceHash, projectionHash string }{
		{"pkg/lux/luvia", "luvia-latency-percentiles", "metrics_json_test.go",
			"3956d8a85e34e50d5cf063966b1280b66816c0b5e7f942453d91ee8e765e5632", "964ac247762369401367e3bdcfe1568c317821432ddc2815ebb78d472bd4b3d5"},
		{"pkg/codegen", "codegen-relation-loader", "dataloader_nullable_bench_test.go",
			"4f58c514dc0f2ac9c310a3142e961c15cbaffa47b2dc745192ea3b30be95729e", "9e1e181a3e49000a4543842e444ac9387b0a30503a524eb218cd7f651276957d"},
		{"pkg/semantic", "semantic-event-emits", "analyzer_bench_test.go",
			"ee8320cdca18a8700a37b504b8ee2f3ff05624c8e25a6ef35fe9ea8d4bad2a51 c73ef2d2dee92a153bc97fb4b057d1c5bd853d82e2b3fe5026a5cbf9fbc853d8", "3af6a58e64585f264d9ee4dfe3dde3eb0da738a26e6f4eaf3e62b0f762464c50"},
		{"pkg/codegen", "codegen-find-read", "codegen_bench_test.go", "bca2f8c336051736ebb635ab0217f9c865e8551cd2126c1af5e706ffee2243d7", "e78e8f6209b54ea83f55f336b46451625877d09e3017c0467caf25c852461a73"},
		{"pkg/codegen", "codegen-find-read", "compile_test.go", "4a5fdb53694d84132be177cf1abc478dd572eef99989eef32d52c13c19003584 0a41b1e8281cb98200f261e51ba5eaa2296816a48b835418b3e9be17ed3a8a3c f05f5a55250f5c2226228c79d1ec872b1b093164bbfee350428d63a84b1bc539 6215ad36505fbd04856be2fdeef6e42b0f2dff980a8f1124d5d28e03274fcb1b 5b5e61781640bb7397cd792b9de9890f4bc2da055263ffefb94892df16899a85 cb107fe52ff20c03c30856fb55f09711855dcdffdf08e8227b38e1983fdb43ee 77e1068f3f21a9efe89f96507fc985563e6738be4a120d6bbc5ad2758734812b bb5347d3f989ae78a5ce83dc1a5d8c5a1c8fbc249ea3f8e52e063ac5e0d1d26f 751cf5a29feadf68a9b6266ee937472cc91f9dff3fdb3971cb80246d9e5854df", "ef72763ae65c312f522718994f5c3011ecd6f1e6b06fb1a50716ea36f8598981"},
		{"pkg/codegen", "codegen-find-read", "handler_test.go", "b06a2a88624ded2d7579555bd540ac773c24deb97dbe307bc589e5507785b3f0 898db0c8bbe0b59c070468586ac6bd91ec040ed5a7af38b145739ab1cfbe3082 26365649dd5602fdaa9769d40cf5f23e9c9a44932a9cb07cb73897f7d3a19e6f 76fbbc90d06b7a71a1f555e7fea38cab5bbb821e7d43154cb64ec6ab7a024d46 f66190f05e1c0c7eaa9d462fb5990683df0f32d06e64558fc02c030702bd0912 c203b3032b71f978afaef6aa4e981b52933f521b0da05c3806398644d9b09be0 5fe92c9df708f7e3fcee347408e65baa0df09633e6a8665305ef93afd0e950c5 5f37e7f2b788bb29158f3eca038ef9f57efa13e770c595dfbfb38a1857a25e95 c6afcdfac64cca300ca2c8092d9d855a47bfb73248c1dce3ddd2a47c9addbd51 3739c5b296fa68f2eeadfcc1da16a70d298c955975da62dea14be8c44eb9405b e197840c3b0ee934f96e5d0d24ef0636e77466b31a504edb2a8f4d82e058e252 636747e9f3602c0f5785895d20f3ac43d4f922850d389d7683a95ca58b3f1026 5bbeac05b1227e7d7599d62c8fa3bc6f988319878ba8345790217eeab37276c5", "3f09b46520e282f1c7b0b88864b43413767f02457e85a8ed7919034af2ebac73"},
		{"pkg/codegen", "codegen-numeric-range", "compile_auth_test.go",
			"aabfc4d4e76aa8a7e69721b62ce9c278f52b5f73404b958c77ffa6ba245a5758 e372bc6f0bdda1eb10c9eb19ed827eebdc76455494bdff4de4e089e47f06ab45 94e0a66b004ed6f93d544bfe374c92e80fe29c036c906fde28e7fa242097b3a4 a6f722546a0438072a27e5f2a196633f9648777f3733c58c14ea6b7c111ce55d",
			"d1820367c0d22379726407530f5fbc171957069f40f2d7d09ba60cbb705b741e"},
		{"pkg/codegen", "codegen-numeric-range", "numeric_literal_bench_test.go", "8f95bd3b1454ad4f190459b2a3184722ef7eef6717e53723ca8be5935e4ce05a", "7e978e414df41e93ff919b0396f81cdbd83ff3adaa4623881b40aff156762129"},
		{"pkg/codegen", "codegen-numeric-range", "numeric_range_bench_test.go", "e5068c469e3d1a2dd2472dc048ed2a6b19f2cfbecb7a351677e34229a2bda666", "e9c98c6cbdda0c1470ee30911b8825c935de96058689a30dfbdfe7350ac168ed"},
		{"pkg/semantic", "semantic-event-snapshot", "event_contract_test.go", "ac3fd6cf95db8f4ac2a51333c78aafeb8d319ab892f0b778b5f1c6d50a066f74", "07f8dad5b54ebc212c0afcd207a96aca629cc4d6c9ca7093739f37b227fe6dda"},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			binding := "\n" + tc.profile + "-overlay-v1 " + tc.name + "=" + tc.projectionHash + " " + tc.sourceHash + "\n"
			if !strings.Contains(performanceProfile+"\n", binding) {
				t.Error("performance compilation does not bind the verified source and projection")
			}
			if tc.profile == "codegen-find-read" {
				i := slices.IndexFunc(codegenFindReadFixtures, func(f pairedBenchmarkFixture) bool { return f.name == tc.name })
				if i < 0 {
					t.Fatalf("missing compiler fixture %s", tc.name)
				}
				f := codegenFindReadFixtures[i]
				accepted := append([]string{f.sourceSHA}, f.alternateSourceSHAs...)
				if !slices.Equal(accepted, strings.Fields(tc.sourceHash)) {
					t.Errorf("%s accepts different source revisions than the performance profile", tc.name)
				}
			}
			for _, baseline := range []bool{true, false} {
				path, cleanup, err := compileOverlay(root, tc.pkg, baseline, tc.profile)
				if err != nil || path == "" {
					t.Fatalf("overlay for baseline=%v: %q, %v", baseline, path, err)
				}
				t.Cleanup(func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				})
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var overlay struct{ Replace map[string]string }
				if err := json.Unmarshal(data, &overlay); err != nil {
					t.Fatal(err)
				}
				verifyCompilerNativeFixture(t, overlay.Replace, filepath.Join(root, tc.pkg), tc.profile, tc.name, tc.projectionHash)
			}
		})
	}
}

func TestPairedFixtureOverlaysRejectInvalidInputs(t *testing.T) {
	for _, fixture := range []struct{ pkg, name, profile string }{
		{"pkg/lux/rpc", "frame_prepared_bench_test.go", "rpc-prepared-frame"},
		{"pkg/lux/nats/queue", "nats_retry_bench_test.go", "queue-stream-name"},
		{"pkg/codegen", "dataloader_nullable_bench_test.go", "codegen-relation-loader"},
		{"pkg/semantic", "analyzer_bench_test.go", "semantic-event-emits"},
		{"pkg/lux/luvia", "metrics_json_test.go", "luvia-latency-percentiles"},
	} {
		t.Run(fixture.profile, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("../..", fixture.pkg, fixture.name))
			if err != nil {
				t.Fatal(err)
			}
			root := newBenchmarkRunTree(t)
			other := filepath.Join(fixture.pkg, "ordinary_test.go")
			path := filepath.Join(fixture.pkg, fixture.name)
			writeBenchmarkRunFixture(t, root, other, "package sample\n")
			checkFailure := func(message string) {
				t.Helper()
				_, cleanup, err := compileOverlay(root, fixture.pkg, true, fixture.profile)
				if cleanup != nil || err == nil || !strings.Contains(err.Error(), message) {
					t.Fatalf("wanted %q and no surviving workspace, got %v", message, err)
				}
			}
			checkFailure("missing")
			writeBenchmarkRunFixture(t, root, path, "// edited fixture\n"+string(body))
			checkFailure("does not match the verified source")
			writeBenchmarkRunFixture(t, root, path, string(body))
			writeBenchmarkRunFixture(t, root, other, "package sample\nfunc TestMain() {}\n")
			checkFailure("cannot isolate test package setup")
			writeBenchmarkRunFixture(t, root, other, "package sample\n")
			nonregular := filepath.Join(root, fixture.pkg, "nonregular_test.go")
			if err := os.Mkdir(nonregular, 0o700); err != nil {
				t.Fatal(err)
			}
			checkFailure("fixture must be a regular file")
		})
	}
}

func TestPairedFixtureRejectsInvalidWitness(t *testing.T) {
	root := newBenchmarkRunTree(t)
	const name = "bench_test.go"
	identity := pairedBenchmarkFixture{name: name}
	for _, tc := range []struct{ body, want string }{
		{"package", "expected 'IDENT'"},
		{"package sample\nfunc BenchmarkFixture() {}\n", "does not match the verified projection"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			writeBenchmarkRunFixture(t, root, name, tc.body)
			identity.sourceSHA = fmt.Sprintf("%x", sha256.Sum256([]byte(tc.body)))
			path, err := identity.projectFile(filepath.Join(root, name), root)
			if path != "" || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("invalid signed fixture returned %q, %v", path, err)
			}
		})
	}
}

func verifyLuviaAuthMiddlewareOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	verifyLuviaAuthOverlay(t, replace, dir, "middleware_bench_test.go", "a5a5cd5191827423e07bf382d572614207c3e7fb5b7df27452963c3136bb2d8e")
}

func verifyLuviaAuthOverlay(t *testing.T, replace map[string]string, dir, fixture, want string) {
	t.Helper()
	const helper = "middleware_test.go"
	for _, tc := range []struct{ path, want string }{
		{filepath.Join(dir, fixture), want},
		{replace[filepath.Join(dir, helper)], "c70f9f8da6377c484739423793d637304f974bb0e1f1ebfd10fa75eb8d6eb3f3"},
	} {
		body, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(body)); got != tc.want {
			t.Fatalf("%s hash = %s, want native witness %s", tc.path, got, tc.want)
		}
	}
	delete(replace, filepath.Join(dir, helper))
	verifyOnlyListedTestFiles(t, replace, dir, fixture, helper)
}

func TestLuviaAuthUpgradeHeadersRejectsProjectedSetup(t *testing.T) {
	const pkg = "pkg/lux/luvia"
	const profile = "luvia-auth-upgrade-headers"
	for _, tc := range []struct{ name, source string }{
		{"separate init", "unrelated_test.go"},
		{"selected helper init", "middleware_test.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newBenchmarkRunTree(t)
			for _, name := range []string{"middleware_upgrade_bench_test.go", "middleware_test.go", "unrelated_test.go"} {
				body := []byte("package luvia\n")
				if name != "unrelated_test.go" {
					var err error
					body, err = os.ReadFile(filepath.Join("../..", pkg, name))
					if err != nil {
						t.Fatal(err)
					}
				}
				if name == tc.source {
					body = append(body, "\nfunc init() {}\n"...)
				}
				writeBenchmarkRunFixture(t, root, filepath.Join(pkg, name), string(body))
			}
			path, cleanup, err := compileOverlay(root, pkg, false, profile)
			if cleanup != nil {
				t.Cleanup(func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				})
			}
			if path != "" || cleanup != nil || err == nil || !strings.Contains(err.Error(), "cannot isolate test package setup") {
				t.Fatalf("setup for %q returned %q, %v", tc.source, path, err)
			}
		})
	}
}

func TestLuviaAuthMiddlewareDefaultKeepsOrdinaryTestInputs(t *testing.T) {
	root := newBenchmarkRunTree(t)
	dir := filepath.Join(benchlayout.LuviaPackage, "ordinary_test.go")
	writeBenchmarkRunFixture(t, root, dir, "package luvia")
	for _, baseline := range []bool{false, true} {
		overlay, cleanup, err := compileOverlay(root, benchlayout.LuviaPackage, baseline, benchlayout.DefaultProfile)
		if err != nil || overlay != "" {
			t.Fatalf("ordinary Luvia overlay = %q, %v", overlay, err)
		}
		if err := cleanup(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLuviaAuthMiddlewareOverlayRejectsNonregularFixture(t *testing.T) {
	root := newBenchmarkRunTree(t)
	dir := filepath.Join(root, benchlayout.LuviaPackage)
	if _, err := writeLuviaAuthMiddlewareOverlay(dir, root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing package returned %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "nonregular_test.go"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeLuviaAuthMiddlewareOverlay(dir, root); err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("nonregular fixture returned %v", err)
	}
}

func TestLuviaAuthMiddlewareOverlayReportsUnreadableFixtures(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read fixtures without permission bits")
	}
	for _, fixture := range []string{luviaAuthBenchmarkFixture, luviaAuthHelperFixture} {
		t.Run(fixture, func(t *testing.T) {
			root := newBenchmarkRunTree(t)
			relative := filepath.Join(benchlayout.LuviaPackage, fixture)
			writeBenchmarkRunFixture(t, root, relative, "package luvia")
			filename := filepath.Join(root, relative)
			if err := os.Chmod(filename, 0); err != nil {
				t.Fatal(err)
			}
			_, cleanup, err := compileOverlay(root, benchlayout.LuviaPackage, false, benchlayout.LuviaAuthMiddlewareProfile)
			if cleanup != nil {
				defer func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				}()
			}
			if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("unreadable fixture returned %v, want permission error", err)
			}
		})
	}
}

func TestLuviaAuthMiddlewareOverlayRejectsChangedWorkload(t *testing.T) {
	const pkg = "pkg/lux/luvia"
	const profile = "luvia-auth-middleware"
	const benchmark = "middleware_bench_test.go"
	const helper = "middleware_test.go"
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(performanceProfile+"\n", "\nluvia-auth-middleware-overlay-v1 "+benchmark+"=") {
		t.Fatal("performance compile profile lacks the Luvia auth fixture binding")
	}
	for _, tc := range []struct{ name, filename, before, after, message string }{
		{"missing benchmark", benchmark, "", "", "missing Luvia auth middleware test fixture"},
		{"changed benchmark", benchmark, "middlewareTokenSink", "changedSink", "does not match the verified benchmark"},
		{"missing helper", helper, "", "", "missing Luvia auth middleware test fixture"},
		{"changed helper", helper, "time.Hour", "time.Minute", "does not match the verified projection"},
		{"missing helper boundary", helper, "func testIdentity(", "func alternateIdentity(", "missing or repeated helper declarations"},
		{"repeated helper", helper, "func testCfg()", "func testCfg() {}\nfunc testCfg()", "missing or repeated helper declarations"},
		{"unrelated test changes", helper, "func TestJWTHeaderBoundaryHTTPWebSocketAndInternal", "func TestRenamedHeaderBoundary", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := newBenchmarkRunTree(t)
			for _, name := range []string{benchmark, helper} {
				body, err := os.ReadFile(filepath.Join(root, pkg, name))
				if err != nil {
					t.Fatal(err)
				}
				source := string(body)
				if name == tc.filename {
					if tc.before == "" {
						continue
					}
					source = strings.Replace(source, tc.before, tc.after, 1)
				}
				writeBenchmarkRunFixture(t, scratch, filepath.Join(pkg, name), source)
			}
			_, cleanup, err := compileOverlay(scratch, pkg, false, profile)
			if err == nil {
				defer func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				}()
			}
			if tc.message == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("auth middleware fixture error = %v, want %s", err, tc.message)
			}
		})
	}
}

func verifyRPCDeadlineOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	for name, expected := range map[string]string{
		"stream_termination_bench_test.go": "d73d6805aa1aa0c5a0212d3cb246adc17ce92a116c4f31f83cf10b32ce531efb",
		"stream_termination_test.go":       "237955931ab9e5c7791eed9965a0262c8e0902d0e0db328d5c0ec31b84ed446a",
	} {
		input := filepath.Join(dir, name)
		projected, err := os.ReadFile(replace[input])
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(projected)); got != expected {
			t.Fatalf("%s projected hash = %s, want native witness %s", name, got, expected)
		}
		delete(replace, input)
	}
	verifyOnlyListedTestFiles(t, replace, dir, "stream_termination_bench_test.go", "stream_termination_test.go")
}

func TestRPCDeadlineOverlayRejectsChangedProjection(t *testing.T) {
	const pkg = "pkg/lux/rpc"
	const profile = "rpc-deadline-classification"
	const benchmark = "stream_termination_bench_test.go"
	const context = "stream_termination_test.go"
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(performanceProfile+"\n", "\nrpc-deadline-classification-overlay-v1 "+benchmark+"=") {
		t.Fatal("performance compile profile lacks the RPC deadline projection binding")
	}
	for _, tc := range []struct{ name, filename, before, after, message string }{
		{"missing benchmark", benchmark, "var deadlineClassificationSink error", "var alternateSink error", "missing or repeated fixture start"},
		{"duplicate benchmark", benchmark, "func BenchmarkRPCDeadlineClassification(b *testing.B)", "func BenchmarkRPCDeadlineClassification(b *testing.B) {}\nfunc BenchmarkRPCDeadlineClassification(b *testing.B)", "missing or repeated fixture end"},
		{"workload changed", benchmark, "time.Hour", "time.Minute", "does not match the verified projection"},
		{"missing context boundary", context, "pendingDeadlineContext) Deadline()", "pendingDeadlineContext) OtherDeadline()", "missing or repeated fixture end"},
		{"missing context receiver", context, "func (c pendingDeadlineContext) Deadline()", "func Deadline()", "missing or repeated fixture end"},
		{"context changed", context, "return c.deadline, true", "return c.deadline, false", "does not match the verified projection"},
		{"different package", context, "package rpc", "package rpc_test", "requires package rpc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := newBenchmarkRunTree(t)
			for _, name := range []string{benchmark, context} {
				body, err := os.ReadFile(filepath.Join(root, pkg, name))
				if err != nil {
					t.Fatal(err)
				}
				source := string(body)
				if name == tc.filename {
					source = strings.Replace(source, tc.before, tc.after, 1)
				}
				writeBenchmarkRunFixture(t, scratch, filepath.Join(pkg, name), source)
			}
			_, _, err := compileOverlay(scratch, pkg, false, profile)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("deadline fixture error = %v, want %s", err, tc.message)
			}
		})
	}
}

func verifyRPCNilContextGuardOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	const fixture = "auth_context_bench_test.go"
	const witness = "3effabf14e492ef6811b79871f20a381ac422d901f1af91278e521d171a6bae5"
	path := filepath.Join(dir, fixture)
	projected, err := os.ReadFile(replace[path])
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(projected)); got != witness {
		t.Fatalf("nil-context projection hash = %s, want native witness %s", got, witness)
	}
	delete(replace, path)
	verifyOnlyListedTestFiles(t, replace, dir, fixture)
}

func TestRPCNilContextGuardOverlayGuardsProjectionBoundaries(t *testing.T) {
	const pkg, profile = "pkg/lux/rpc", "rpc-nil-context-guard"
	const fixture, rootFn = "auth_context_bench_test.go", "func BenchmarkRPCNilContextGuard(b *testing.B)"
	data, err := os.ReadFile(filepath.Join("../..", pkg, fixture))
	if err != nil {
		t.Fatal(err)
	}
	const boundDigests = "cd1b4a5dd0d0622ce19cfc144057482a1059cd61245cf38cf9205f46aaece2c3,3effabf14e492ef6811b79871f20a381ac422d901f1af91278e521d171a6bae5"
	if !strings.Contains(performanceProfile+"\n", "\nrpc-nil-context-guard-overlay-v2 "+fixture+"="+boundDigests+"\n") {
		t.Fatal("performance compile profile lacks the RPC nil-context projection binding")
	}
	for _, tc := range []struct{ name, before, after, message string }{
		{"missing", "", "", "missing RPC nil-context guard fixture"},
		{"different package", "package rpc", "package rpc_test", "requires package rpc"},
		{"missing root", rootFn, "func BenchmarkOther(b *testing.B)", "missing or repeated fixture end"},
		{"duplicate root", rootFn, rootFn + " {}\n" + rootFn, "missing or repeated fixture end"},
		{"changed workload", "invalid token", "invalid credentials", "does not match the verified projection"},
		{"missing release", "release.close()", "release.cancel()", "does not match the verified projection"},
		{"legacy verifier",
			`{"After", func() (context.Context, error) {
					verified, release, err := server.requestContext(ctx, sample.token)
					if release.cancel != nil {
						release.close()
					}
					return verified, err
				`, `{"After", func() (context.Context, error) { return server.requestContext(ctx, sample.token) `, ""},
		{"independent benchmark renamed", "BenchmarkRPCAuthenticationErrorRecovery", "BenchmarkRPCAuthErrorRecovery", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newBenchmarkRunTree(t)
			writeBenchmarkRunFixture(t, root, filepath.Join(pkg, "other_test.go"), "package rpc")
			if tc.before != "" {
				if !strings.Contains(string(data), tc.before) {
					t.Fatal("nil-context guard fixture changed unexpectedly")
				}
				writeBenchmarkRunFixture(t, root, filepath.Join(pkg, fixture), strings.Replace(string(data), tc.before, tc.after, 1))
			}
			_, cleanup, err := compileOverlay(root, pkg, tc.message == "", profile)
			if tc.message != "" {
				if err == nil || !strings.Contains(err.Error(), tc.message) {
					t.Fatalf("nil-context fixture error = %v, want %s", err, tc.message)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := cleanup(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRPCNilContextGuardOverlayRejectsNonregularFixture(t *testing.T) {
	const pkg = "pkg/lux/rpc"
	root := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, root, filepath.Join(pkg, "other_test.go"), "package rpc")
	if err := os.Symlink("missing.go", filepath.Join(root, pkg, "auth_context_bench_test.go")); err != nil {
		t.Fatal(err)
	}
	_, _, err := compileOverlay(root, pkg, false, "rpc-nil-context-guard")
	if err == nil || !strings.Contains(err.Error(), "fixture must be a regular file") {
		t.Fatalf("nonregular nil-context fixture returned %v", err)
	}
}

func TestRPCDeadlineOverlayRequiresBothRegularFixtures(t *testing.T) {
	const pkg = "pkg/lux/rpc"
	root := newBenchmarkRunTree(t)
	dir := filepath.Join(root, pkg)
	if _, err := writeRPCDeadlineOverlay(dir, root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing RPC directory returned %v", err)
	}
	writeBenchmarkRunFixture(t, root, filepath.Join(pkg, "unrelated_test.go"), "package rpc")
	if _, err := writeRPCDeadlineOverlay(dir, root); err == nil || !strings.Contains(err.Error(), "missing RPC deadline fixture") {
		t.Fatalf("missing deadline projection returned %v", err)
	}
	if err := os.Symlink("missing.go", filepath.Join(dir, "stream_termination_test.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeRPCDeadlineOverlay(dir, root); err == nil || !strings.Contains(err.Error(), "fixture must be a regular file") {
		t.Fatalf("nonregular deadline fixture returned %v", err)
	}
}

func verifyRPCOwnedRequestOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	const name = "request_reuse_test.go"
	path := filepath.Join(dir, name)
	projected, err := os.ReadFile(replace[path])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(projected, []byte("package rpc\nimport (\"fmt\"; \"io\"; \"testing\")\nfunc BenchmarkLRPCOwnedRequest(")) ||
		bytes.Count(projected, []byte("\nfunc ")) != 1 || !bytes.HasSuffix(projected, []byte("}\n\n")) {
		t.Fatalf("unexpected owned-request projection %q", projected)
	}
	delete(replace, path)
	verifyOnlyListedTestFiles(t, replace, dir, name)
}

func TestRPCOwnedRequestOverlayRejectsChangedFixtureBoundaries(t *testing.T) {
	const pkg = "pkg/lux/rpc"
	const profile = "rpc-owned-request"
	const fixture = "request_reuse_test.go"
	const header = "package rpc\nimport (\"fmt\"; \"io\"; \"testing\")\n"
	const benchmark = "func BenchmarkLRPCOwnedRequest(b *testing.B) {}\n"
	if !strings.Contains(performanceProfile+"\n", "\nrpc-owned-request-overlay-v1 request_reuse_test.go\n") {
		t.Fatal("performance compile profile lacks the RPC owned-request fixture binding")
	}

	for _, tc := range []struct{ name, file, source, message string }{
		{"absent", "unrelated_test.go", "package rpc", "missing RPC owned-request test fixture"},
		{"missing declaration", fixture, header, "requires one BenchmarkLRPCOwnedRequest declaration"},
		{"duplicate declaration", fixture, header + benchmark + benchmark, "requires one BenchmarkLRPCOwnedRequest declaration"},
		{"renamed import", fixture, strings.Replace(header, `"fmt"`, `alias "fmt"`, 1) + benchmark, "requires the ordinary fmt import"},
		{"different package", fixture, strings.Replace(header, "package rpc", "package rpc_test", 1) + benchmark, "requires package rpc"},
		{"test setup", "unrelated_test.go", "package rpc\nfunc init() {}", "cannot isolate test package setup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newBenchmarkRunTree(t)
			writeBenchmarkRunFixture(t, root, filepath.Join(pkg, tc.file), tc.source)
			_, cleanup, err := compileOverlay(root, pkg, false, profile)
			if cleanup != nil {
				t.Cleanup(func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				})
			}
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("owned-request fixture error = %v, want %s", err, tc.message)
			}
		})
	}
	root := newBenchmarkRunTree(t)
	if _, err := writeRPCOwnedRequestOverlay(filepath.Join(root, pkg), root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing RPC directory returned %v", err)
	}
	path := filepath.Join(root, pkg, fixture)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other_test.go", path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := compileOverlay(root, pkg, true, profile); err == nil || !strings.Contains(err.Error(), "fixture must be a regular file") {
		t.Fatalf("symlink fixture returned %v", err)
	}

}

func verifyAPICanonicalJSONOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	for _, fixture := range []struct{ file, retained string }{
		{"binary_bench_test.go", "func BenchmarkCanonicalJSONTyped("},
		{"request_scalar_bench_test.go", "func benchmarkStringArray("},
	} {
		path := filepath.Join(dir, fixture.file)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		projected, err := os.ReadFile(replace[path])
		if err != nil {
			t.Fatal(err)
		}
		offset := bytes.Index(original, []byte(fixture.retained))
		if offset < 0 || bytes.Index(projected, []byte(fixture.retained)) != offset || len(projected) != len(original) {
			t.Fatalf("canonical projection changed position in %s", fixture.file)
		}
	}
	for _, name := range []string{"local_input_bench_test.go", "identity_reader_bench_test.go"} {
		if replacement, present := replace[filepath.Join(dir, name)]; !present || replacement != "" {
			t.Fatalf("canonical binary retained unrelated file %s", name)
		}
	}
}

func TestAPICanonicalJSONOverlayRejectsChangedFixtureBoundaries(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.APIPackage)
	workspace := filepath.Join(root, ".tmp")
	if _, err := writeAPICanonicalJSONOverlay(pkg, workspace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing API package error = %v", err)
	}
	if err := os.MkdirAll(pkg, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAPICanonicalJSONOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "missing API CanonicalJSON fixture") {
		t.Fatalf("absent CanonicalJSON fixtures returned %v", err)
	}
	for _, tc := range []struct{ file, source, expected string }{
		{"unrelated_test.go", "package api\nfunc init() {}", "cannot isolate test package setup"},
		{"unrelated_test.go", "package api\nfunc BenchmarkCanonicalJSONInteger() {}", "unexpected CanonicalJSON benchmark"},
		{"binary_bench_test.go", "package api\nfunc BenchmarkCanonicalJSONTyped() {}", "fixture declarations changed"},
		{"binary_bench_test.go", "package api\nfunc BenchmarkCanonicalJSONTyped() {}\nfunc BenchmarkCanonicalJSONTyped() {}", "duplicate CanonicalJSON declaration"},
	} {
		t.Run(tc.expected, func(t *testing.T) {
			writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, tc.file), tc.source)
			if _, err := writeAPICanonicalJSONOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), tc.expected) {
				t.Fatalf("fixture error = %v, want %s", err, tc.expected)
			}
			if err := os.Remove(filepath.Join(pkg, tc.file)); err != nil {
				t.Fatal(err)
			}
		})
	}
	file := filepath.Join(pkg, "unrelated_test.go")
	if err := os.Symlink("outside_test.go", file); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAPICanonicalJSONOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "fixture must be a regular file") {
		t.Fatalf("symlink fixture returned %v", err)
	}
}

func TestAPICanonicalHelperProjectionKeepsTheHelperPosition(t *testing.T) {
	root := newBenchmarkRunTree(t)
	name := filepath.Join(benchlayout.APIPackage, "request_scalar_bench_test.go")
	source := "package api\nimport \"bytes\"\nfunc benchmarkStringArray() {}\n"
	writeBenchmarkRunFixture(t, root, name, source)
	output, err := projectAPICanonicalFixture(filepath.Join(root, name), filepath.Join(root, ".tmp"))
	if err != nil {
		t.Fatal(err)
	}
	projection, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	offset := strings.Index(source, "func benchmarkStringArray")
	if strings.Contains(string(projection), "\"bytes\"") || len(projection) != len(source) ||
		string(projection[offset:]) != source[offset:] {
		t.Fatalf("incorrect helper projection %q", projection)
	}
}

func verifyLuviaMergeDestinationOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	verifyOnlyListedTestFiles(t, replace, dir, "merger_bench_test.go", "primary_keys_bench_test.go", "primary_keys_baseline_test.go")
}

func verifyOnlyListedTestFiles(t *testing.T, replace map[string]string, dir string, fixtures ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	omitted := 0
	for _, entry := range entries {
		name := entry.Name()
		replacement, present := replace[filepath.Join(dir, name)]
		if slices.Contains(fixtures, name) {
			if present {
				t.Fatalf("overlay changed retained fixture %s", name)
			}
			continue
		}
		omit := strings.HasSuffix(name, "_test.go")
		if present != omit || replacement != "" {
			t.Fatalf("overlay entry for %s = %q, %v; omit=%v", name, replacement, present, omit)
		}
		if omit {
			omitted++
		}
	}
	if len(replace) != omitted {
		t.Fatalf("overlay contains an external path: %v", replace)
	}
}

func TestMergeDestinationOverlayRejectsMissingFixturesAndPackageSetup(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.LuviaPackage)
	workspace := filepath.Join(root, ".tmp")
	if _, err := writeLuviaMergeDestinationOverlay(pkg, workspace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing Luvia package error = %v", err)
	}
	writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.LuviaPackage, "merger_bench_test.go"), "package luvia")
	if _, err := writeLuviaMergeDestinationOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "missing Luvia merge destination test fixture") {
		t.Fatalf("missing required fixture error = %v", err)
	}
	unrelated := filepath.Join(benchlayout.LuviaPackage, "unrelated_test.go")
	writeBenchmarkRunFixture(t, root, unrelated, "package luvia\nfunc init() {}")
	if _, err := writeLuviaMergeDestinationOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "cannot isolate test package setup") {
		t.Fatalf("removing fixture with package setup returned %v", err)
	}
	if err := os.Remove(filepath.Join(root, unrelated)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("merger_bench_test.go", filepath.Join(root, unrelated)); err != nil {
		t.Fatal(err)
	}
	if _, err := writeLuviaMergeDestinationOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "fixture must be a regular file") {
		t.Fatalf("removing symlink fixture returned %v", err)
	}
}

func verifyAPIOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	if len(replace) != 4 {
		t.Fatalf("API overlay changed %d files", len(replace))
	}
	for _, name := range []string{"identity_reader_bench_test.go", "identity_reader_fuzz_test.go", "identity_reader_test.go", "identity_value_test.go"} {
		if replacement, present := replace[filepath.Join(dir, name)]; !present || replacement != "" {
			t.Fatalf("API overlay did not omit %s", name)
		}
	}
}

func verifyAPIBinaryListPayloadOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	const (
		fixture = "binary_payload_bench_test.go"
		stock   = "c035ddd7a9784d8dc800b672e87c2547b841582eaaeeb2778f5d146a91cfd428"
		direct  = "c6156066176bf4434082cb50189f404d513c58f09087f943b9f2e2b8aafc4325"
	)
	source := filepath.Join(dir, fixture)
	projected, err := os.ReadFile(replace[source])
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(projected)) != direct {
		t.Fatalf("API list fixture does not match the direct native witness: %v", err)
	}
	data, err := os.ReadFile(source)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != stock {
		t.Fatalf("ordinary API fixture changed: %v", err)
	}
	if !strings.Contains(performanceProfile+"\n", "\napi-non-identity-overlay-v2 "+fixture+"="+direct+" "+stock+"\n") {
		t.Fatal("API list projection is missing from the compilation fingerprint")
	}
	delete(replace, source)
	correctness := filepath.Join(dir, "binary_boolean_array_test.go")
	if replacement, present := replace[correctness]; !present || replacement != "" {
		t.Fatal("API performance compilation retained Boolean array correctness tests")
	}
	const signature = "\napi-boolean-array-correctness-optional-v1 binary_boolean_array_test.go=f6de32358c9cb6ff62954e1904fb1b2bf4a372c090b87bf791d6b3556cc7d127\n"
	if !strings.Contains(performanceProfile+"\n", signature) {
		t.Fatal("Boolean array correctness fixture is missing from the compilation fingerprint")
	}
	delete(replace, correctness)
	verifyAPIOverlay(t, replace, dir)
}

func TestAPIBinaryListPayloadPerformanceBaselineUsesDirectCalls(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	file, cleanup, err := compileOverlay(root, benchlayout.APIPackage, true, benchlayout.APINonIdentityProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &overlay); err != nil {
		t.Fatal(err)
	}
	verifyAPIBinaryListPayloadOverlay(t, overlay.Replace, filepath.Join(root, benchlayout.APIPackage))
}

func TestAPIBooleanArrayOverlayRejectsUnverifiedFixture(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.APIPackage)
	for _, name := range apiIdentityFixtures {
		writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, name), "package api")
	}
	name := filepath.Join(benchlayout.APIPackage, "binary_boolean_array_test.go")
	writeBenchmarkRunFixture(t, root, name, "package api\nfunc BenchmarkNew() {}")
	if _, err := writeAPIBenchmarkOverlay(pkg, filepath.Join(root, ".tmp")); err == nil || !strings.Contains(err.Error(), "Boolean array correctness fixture") {
		t.Fatalf("changed Boolean correctness fixture returned %v", err)
	}
	if err := os.Remove(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing.go", filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAPIBenchmarkOverlay(pkg, filepath.Join(root, ".tmp")); err == nil || !strings.Contains(err.Error(), "fixture must be a regular file") {
		t.Fatalf("symbolic link in Boolean correctness fixture returned %v", err)
	}
}

func TestAPIBinaryListPayloadOverlayRejectsChangedSource(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.APIPackage)
	workspace := filepath.Join(root, ".tmp")
	for _, name := range apiIdentityFixtures {
		writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, name), "package api")
	}
	writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, "binary_payload_bench_test.go"), "package api")
	if _, err := writeAPIBenchmarkOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "API binary list payload fixture: fixture does not match the verified source") {
		t.Fatalf("changed API list fixture returned %v", err)
	}
}

func verifyLuviaOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	for _, name := range []string{"metrics_json_reference_test.go", "metrics_json_test.go", "primary_keys_baseline_test.go", "primary_keys_bench_test.go"} {
		if _, present := replace[filepath.Join(dir, name)]; present {
			t.Fatalf("Luvia overlay altered retained source %s", name)
		}
	}
	if v, present := replace[filepath.Join(dir, "convenience_keys_bench_test.go")]; !present || v != "" {
		t.Fatal("Luvia overlay retained an unrelated test file")
	}
	fixture := filepath.Join(dir, "metrics_retention_test.go")
	data, err := os.ReadFile(replace[fixture])
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(data, []byte("func observationTestTrace("))
	if start < 0 || !bytes.Contains(original, data[start:]) || bytes.Count(data, []byte("\nfunc ")) != 1 {
		t.Fatalf("Luvia observation projection changed its retained declaration:\n%s", data)
	}
}

func TestAPIOverlayRejectsLostAndAdditionalBenchmarkFixtures(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.APIPackage)
	workspace := filepath.Join(root, ".tmp")
	if _, err := writeAPIBenchmarkOverlay(pkg, workspace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing API fixture error = %v", err)
	}
	name := filepath.Join(benchlayout.APIPackage, "identity_reader_bench_test.go")
	for _, tc := range []struct{ content, want string }{
		{"package api\nfunc BenchmarkUnrelated() {}", "non-identity benchmark"},
		{"package api\nfunc TestMain() {}", "cannot isolate test package setup"},
	} {
		writeBenchmarkRunFixture(t, root, name, tc.content)
		if _, err := writeAPIBenchmarkOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("API fixture error = %v, want %s", err, tc.want)
		}
	}
}

func TestLuviaOverlayRejectsLostAndChangedBenchmarkFixtures(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.LuviaPackage)
	workspace := filepath.Join(root, ".tmp")
	if _, err := writeLuviaBenchmarkOverlay(pkg, workspace); !os.IsNotExist(err) {
		t.Fatalf("missing Luvia package error = %v", err)
	}
	writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.LuviaPackage, "regular.go"), "package luvia")
	if _, err := writeLuviaBenchmarkOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "missing Luvia primary and trace test fixture") {
		t.Fatalf("missing Luvia fixture error = %v", err)
	}
	name := filepath.Join(benchlayout.LuviaPackage, "metrics_retention_test.go")
	writeBenchmarkRunFixture(t, root, name, "package luvia\nfunc wrongName() {}")
	if _, err := writeLuviaBenchmarkOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "missing observationTestTrace") {
		t.Fatalf("missing Luvia observation helper error = %v", err)
	}
	target := filepath.Join(pkg, "helper_test.go")
	if err := os.Symlink("regular.go", target); err != nil {
		t.Fatal(err)
	}
	if _, err := writeLuviaBenchmarkOverlay(pkg, workspace); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink substitution error = %v", err)
	}
}

func TestAPIRequestLogUnsupportedSourceKeepsExplicitStockBuild(t *testing.T) {
	root := newBenchmarkRunTree(t)
	for _, fixture := range apiIdentityFixtures {
		writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, fixture), "package api")
	}
	writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, "request_log_async_test.go"), "package api")
	_, _, err := compileOverlay(root, benchlayout.APIPackage, false, "api-request-log")
	if err == nil || !strings.Contains(err.Error(), "unsupported API request-log fixture") {
		t.Fatalf("unsupported API request-log fixture returned %v", err)
	}
	_, cleanup, err := compileOverlay(root, benchlayout.APIPackage, false, benchlayout.APINonIdentityProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
}

func verifyAPIRequestLogOverlay(t *testing.T, replace map[string]string, dir string) {
	t.Helper()
	source := filepath.Join(dir, apiRequestLogFixture)
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	projected, changed := replace[source]
	if want := fmt.Sprintf("%x", sha256.Sum256(original)) == apiRequestLogSourceSHA; changed != want {
		t.Fatalf("request-log fixture replaced = %v, want %v", changed, want)
	}
	if changed {
		data, err := os.ReadFile(projected)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != apiRequestLogProjectionSHA {
			t.Fatalf("request-log projection at %q: %v", projected, err)
		}
		delete(replace, source)
	}
	verifyAPIOverlay(t, replace, dir)
}

func TestAPIRequestLogProjection(t *testing.T) {
	base := []byte("package api\n\nimport (\n\t\"testing\"\n)\n")
	head := []byte(strings.Replace(string(base), "import (\n", "import (\n\t\"runtime\"\n", 1) +
		"\ntype interruptedRequestLogWriter struct {\n}\n")
	baseSHA := fmt.Sprintf("%x", sha256.Sum256(base))
	headSHA := fmt.Sprintf("%x", sha256.Sum256(head))
	if got, err := apiRequestLogProjection(base, baseSHA, headSHA); err != nil || got != nil {
		t.Fatalf("already projected request-log fixture returned %q, %v", got, err)
	}
	before := bytes.Clone(head)
	if got, err := apiRequestLogProjection(head, baseSHA, headSHA); err != nil || !bytes.Equal(got, base) {
		t.Fatalf("request-log projection = %q, %v", got, err)
	}
	if !bytes.Equal(head, before) {
		t.Fatal("projection changed its input")
	}
	if _, err := apiRequestLogProjection(head, "", headSHA); err == nil || !strings.Contains(err.Error(), "does not match the verified projection") {
		t.Fatalf("request-log bad projection returned %v", err)
	}
	t.Run("overlay filesystem", func(t *testing.T) {
		root := newBenchmarkRunTree(t)
		pkg := filepath.Join(root, benchlayout.APIPackage)
		workspace := filepath.Join(root, "fixture-output")
		if _, err := writeAPIRequestLogOverlay(pkg, workspace, baseSHA, headSHA); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing identity fixture returned %v", err)
		}
		for _, fixture := range apiIdentityFixtures {
			writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, fixture), "package api")
		}
		if _, err := writeAPIRequestLogOverlay(pkg, workspace, baseSHA, headSHA); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing request-log fixture returned %v", err)
		}
		writeBenchmarkRunFixture(t, root, filepath.Join(benchlayout.APIPackage, apiRequestLogFixture), string(head))
		if _, err := writeAPIRequestLogOverlay(pkg, workspace, baseSHA, headSHA); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing projection directory returned %v", err)
		}
		if err := os.Mkdir(workspace, 0o700); err != nil {
			t.Fatal(err)
		}
		overlayPath, err := writeAPIRequestLogOverlay(pkg, workspace, baseSHA, headSHA)
		if err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(overlayPath)
		if err != nil {
			t.Fatal(err)
		}
		var overlay struct{ Replace map[string]string }
		if err := json.Unmarshal(content, &overlay); err != nil {
			t.Fatal(err)
		}
		projected, err := os.ReadFile(overlay.Replace[filepath.Join(pkg, apiRequestLogFixture)])
		if err != nil || !bytes.Equal(projected, base) {
			t.Fatalf("on-disk request-log projection = %q, %v", projected, err)
		}
	})
}

// These whole fixtures are the same link inputs on both sides of the native comparison.
func TestAPIIntelBenchmarkOverlaysKeepOriginalFiles(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ profile, fixture, hash string }{
		{"api-identity-condition", "identity_reader_bench_test.go", "20d45a1c2a71419d6c2c44e33b49e691cf15f3522f6e1041541dbce5097a3c5f"},
		{"api-handler-panic", "handler_panic_bench_test.go", "01122e4a09e5c6d6a20018f47566fb801ad4888db504fd9d2c932be56146e302"},
		{"api-websocket-registrations", "websocket_subscriptions_bench_test.go", "5abe6b7846bb541fa73512dd924d2eec3b4a66c1ed64f5839ee658f43492b584"},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			binding := "\n" + tc.profile + "-overlay-v1 " + tc.fixture + "=" + tc.hash + "\n"
			if !strings.Contains(performanceProfile+"\n", binding) {
				t.Error("performance fingerprint lacks the verified fixture binding")
			}
			for _, baseline := range []bool{true, false} {
				verifyAPIWholeFixtureOverlay(t, root, tc.profile, baseline, tc.fixture)
			}
			missing := newBenchmarkRunTree(t)
			writeBenchmarkRunFixture(t, missing, "pkg/lux/api/ordinary_test.go", "package api")
			if _, cleanup, err := compileOverlay(missing, benchlayout.APIPackage, false, tc.profile); cleanup != nil || !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected missing retained fixture, got %v", err)
			}
			writeBenchmarkRunFixture(t, missing, "pkg/lux/api/"+tc.fixture, "package api\n// changed fixture\n")
			if _, cleanup, err := compileOverlay(missing, benchlayout.APIPackage, true, tc.profile); cleanup != nil ||
				err == nil || !strings.Contains(err.Error(), "verified source") {
				t.Fatalf("changed fixture was not rejected: %v", err)
			}
		})
	}
}

func verifyAPIWholeFixtureOverlay(t *testing.T, root, profile string, baseline bool, fixtures ...string) {
	t.Helper()
	path, cleanup, err := compileOverlay(root, benchlayout.APIPackage, baseline, profile)
	if err != nil || path == "" {
		t.Fatalf("missing retained overlay for baseline=%v: %q, %v", baseline, path, err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &overlay); err != nil {
		t.Fatal(err)
	}
	verifyOnlyListedTestFiles(t, overlay.Replace, filepath.Join(root, benchlayout.APIPackage), fixtures...)
}

func TestAPIBodyReadAndQuoteOverlaysKeepSignedFiles(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		profile  string
		fixtures []string
	}{
		{"api-body-read", []string{"request_body_test.go"}},
		{"api-json-quote-candidate", []string{"buf_quote_test.go", "buf_quote_reference_test.go"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			for _, baseline := range []bool{true, false} {
				verifyAPIWholeFixtureOverlay(t, root, tc.profile, baseline, tc.fixtures...)
			}
			dir := newBenchmarkRunTree(t)
			for _, fixture := range tc.fixtures {
				path := filepath.Join(benchlayout.APIPackage, fixture)
				data, err := os.ReadFile(filepath.Join(root, path))
				if err != nil {
					t.Fatal(err)
				}
				writeBenchmarkRunFixture(t, dir, path, string(data))
			}
			damaged := filepath.Join(benchlayout.APIPackage, tc.fixtures[len(tc.fixtures)-1])
			if err := os.Remove(filepath.Join(dir, damaged)); err != nil {
				t.Fatal(err)
			}
			if _, cleanup, err := compileOverlay(dir, benchlayout.APIPackage, false, tc.profile); cleanup != nil || !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected missing fixture %s to fail, got %v", damaged, err)
			}
			writeBenchmarkRunFixture(t, dir, damaged, "package api\n// changed fixture\n")
			if _, cleanup, err := compileOverlay(dir, benchlayout.APIPackage, true, tc.profile); cleanup != nil ||
				err == nil || !strings.Contains(err.Error(), "verified source") {
				t.Fatalf("expected changed fixture %s to fail, got %v", damaged, err)
			}
		})
	}
}

func TestAPIResponseOriginOverlayKeepsSignedBenchmarkAndHelper(t *testing.T) {
	const (
		profile       = "api-response-origin-run"
		benchmark     = "response_origin_bench_test.go"
		helper        = "response_origin_test.go"
		benchmarkSHA  = "73022ebed1b57a2f54344199b406cbc20028063819f634c74eab84a867feb1e0"
		helperSHA     = "42fb8c4bf2d07d23138b27c10302a54e42ab5de674b0ff890c55894e06cc5973"
		projectionSHA = "386e2dd6bc21b04dd35e49a9201ca0df47bf727288b9e6aa2301828336cf8683"
	)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	binding := "\n" + profile + "-overlay-v1 " + benchmark + "=" + benchmarkSHA + " " + helper + "=" + helperSHA + ":" + projectionSHA
	if !strings.Contains(performanceProfile+"\n", binding+"\n") {
		t.Error("performance fingerprint lacks the verified response origin fixture binding")
	}
	for _, baseline := range []bool{true, false} {
		verifyAPIResponseOriginOverlay(t, root, profile, benchmark, helper, projectionSHA, baseline)
	}
	for _, fixture := range []string{benchmark, helper} {
		t.Run(fixture, func(t *testing.T) {
			target := newBenchmarkRunTree(t)
			for _, file := range []string{benchmark, helper} {
				path := filepath.Join(benchlayout.APIPackage, file)
				data, err := os.ReadFile(filepath.Join(root, path))
				if err != nil {
					t.Fatal(err)
				}
				if file != fixture {
					writeBenchmarkRunFixture(t, target, path, string(data))
				}
			}
			if _, cleanup, err := compileOverlay(target, benchlayout.APIPackage, false, profile); cleanup != nil || err == nil {
				t.Fatalf("missing %s was accepted: %v", fixture, err)
			}
			writeBenchmarkRunFixture(t, target, filepath.Join(benchlayout.APIPackage, fixture), "package api\n// changed fixture\n")
			if _, cleanup, err := compileOverlay(target, benchlayout.APIPackage, true, profile); cleanup != nil ||
				err == nil || !strings.Contains(err.Error(), "verified source") {
				t.Fatalf("changed %s was not rejected: %v", fixture, err)
			}
		})
	}
}

func verifyAPIResponseOriginOverlay(t *testing.T, root, profile, benchmark, helper, digest string, baseline bool) {
	t.Helper()
	path, cleanup, err := compileOverlay(root, benchlayout.APIPackage, baseline, profile)
	if err != nil || path == "" {
		t.Fatalf("missing response origin overlay for baseline=%v: %q, %v", baseline, path, err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var overlay struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &overlay); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(root, benchlayout.APIPackage)
	source := filepath.Join(pkg, helper)
	projected, err := os.ReadFile(overlay.Replace[source])
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(projected)); got != digest {
		t.Fatalf("helper projection SHA256 = %s, want %s", got, digest)
	}
	delete(overlay.Replace, source)
	verifyOnlyListedTestFiles(t, overlay.Replace, pkg, benchmark, helper)
}

func verifyCompilerNativeFixture(t *testing.T, replace map[string]string, dir, profile, name, hash string) {
	t.Helper()
	files := []string{name}
	switch profile {
	case "codegen-find-read":
		files = []string{"codegen_bench_test.go", "compile_test.go", "handler_test.go"}
	case "codegen-numeric-range":
		files = []string{"numeric_range_bench_test.go", "numeric_literal_bench_test.go", "compile_auth_test.go"}
	}
	data, err := os.ReadFile(replace[filepath.Join(dir, name)])
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != hash {
		t.Fatalf("native fixture %s differs: %v", name, err)
	}
	for _, file := range files {
		if replace[filepath.Join(dir, file)] == "" {
			t.Fatalf("missing projection %s", file)
		}
		delete(replace, filepath.Join(dir, file))
	}
	verifyOnlyListedTestFiles(t, replace, dir, files...)
}

func TestSealedCompilerProfilesRejectMissingOrChangedDependencies(t *testing.T) {
	for _, tc := range []struct {
		pkg, profile string
		files        []string
	}{
		{"pkg/codegen", "codegen-find-read", []string{"codegen_bench_test.go", "compile_test.go", "handler_test.go"}},
		{"pkg/codegen", "codegen-numeric-range", []string{"numeric_range_bench_test.go", "numeric_literal_bench_test.go", "compile_auth_test.go"}},
		{"pkg/semantic", "semantic-event-snapshot", []string{"event_contract_test.go"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			root := newBenchmarkRunTree(t)
			for _, name := range tc.files {
				body, err := os.ReadFile(filepath.Join("../..", tc.pkg, name))
				if err != nil {
					t.Fatal(err)
				}
				writeBenchmarkRunFixture(t, root, filepath.Join(tc.pkg, name), string(body))
			}
			check := func(message string) {
				t.Helper()
				_, cleanup, err := compileOverlay(root, tc.pkg, false, tc.profile)
				if cleanup != nil || err == nil || !strings.Contains(err.Error(), message) {
					t.Fatalf("want %s with no surviving workspace, got %v", message, err)
				}
			}
			for _, name := range tc.files {
				path := filepath.Join(root, tc.pkg, name)
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				check("missing")
				writeBenchmarkRunFixture(t, root, filepath.Join(tc.pkg, name), "// changed dependency\n"+string(body))
				check("does not match the verified source")
				writeBenchmarkRunFixture(t, root, filepath.Join(tc.pkg, name), string(body))
			}
			writeBenchmarkRunFixture(t, root, filepath.Join(tc.pkg, "setup_test.go"), "package sample\nfunc TestMain() {}\n")
			check("cannot isolate test package setup")
		})
	}
}

func TestPairedVariableProjectionPreservesDeclarationAndSourcePositions(t *testing.T) {
	source := []byte("package sample\n// selected documentation\nvar selected string\nvar unrelated string\nvar initialized = 1\nvar left,right int\nvar (\n a string\n b string\n)\n")
	fixture := pairedBenchmarkFixture{variables: []string{"selected", "initialized", "left", "a"}}
	projected, err := projectPairedBenchmark("fixture_test.go", source, fixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(projected) != len(source) {
		t.Fatal("projection shifted source offsets")
	}
	for _, kept := range []string{"// selected documentation", "var selected string"} {
		if bytes.Index(projected, []byte(kept)) != bytes.Index(source, []byte(kept)) {
			t.Fatalf("selected declaration moved: %s", kept)
		}
	}
	for _, removed := range []string{"unrelated", "initialized", "left", "a string", "b string"} {
		if bytes.Contains(projected, []byte(removed)) {
			t.Fatalf("unselected or initialized declaration survived: %s", removed)
		}
	}
}

func TestAPIJSONListMetadataOverlayMatchesNativeWitness(t *testing.T) {
	const pkg = "pkg/lux/api"
	const profile = "api-json-list-metadata"
	const fixture = "request_list_bench_test.go"
	const sourceSHA = "7de8d4387a94119bc2c6d71287c3e344d2423453a566b750d809fab0afd1a4c5"
	const outputSHA = "a8fd9a37ceaaf2c5d61f3147fd27acc397d412247bc97e7bae3beea3274f3730"
	if !strings.Contains(performanceProfile, "\n"+profile+"-overlay-v1 "+fixture+"="+outputSHA+" "+sourceSHA) {
		t.Fatal("missing native fixture profile binding")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, baseline := range []bool{true, false} {
		candidate, cleanup, err := compileOverlay(root, pkg, baseline, profile)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cleanup(); err != nil {
				t.Error(err)
			}
		})
		data, err := os.ReadFile(candidate)
		if err != nil {
			t.Fatal(err)
		}
		var overlay struct{ Replace map[string]string }
		if err := json.Unmarshal(data, &overlay); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, pkg)
		key := filepath.Join(dir, fixture)
		projected, err := os.ReadFile(overlay.Replace[key])
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(projected)) != outputSHA {
			t.Fatalf("overlay does not reproduce the native witness: %v", err)
		}
		delete(overlay.Replace, key)
		verifyOnlyListedTestFiles(t, overlay.Replace, dir, fixture)
		if bytes.Contains(projected, []byte("BenchmarkWSJSONSubscriptionMetadata")) ||
			bytes.Contains(projected, []byte("BenchmarkStreamAPIClassification")) {
			t.Fatal("overlay linked a different benchmark root")
		}
	}
}

func TestAPIJSONListMetadataOverlayRejectsMissingAndChangedFixture(t *testing.T) {
	const pkg = "pkg/lux/api"
	const fixture = "request_list_bench_test.go"
	root := newBenchmarkRunTree(t)
	writeBenchmarkRunFixture(t, root, pkg+"/other_test.go", "package api\n")
	for _, tc := range []struct {
		prepare func()
		want    string
	}{
		{func() {}, "missing api-json-list-metadata fixture"},
		{func() {
			source, err := os.ReadFile(filepath.Join("../..", pkg, fixture))
			if err != nil {
				t.Fatal(err)
			}
			altered := bytes.Replace(source, []byte("BenchmarkJSONListMetadata"), []byte("BenchmarkJSONListMetadatX"), 1)
			writeBenchmarkRunFixture(t, root, pkg+"/"+fixture, string(altered))
		}, "does not match the verified source"},
	} {
		tc.prepare()
		path, cleanup, err := compileOverlay(root, pkg, false, "api-json-list-metadata")
		if path != "" || cleanup != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected %q and no partial overlay, got %s: %v", tc.want, path, err)
		}
	}
}

func TestLocalRouteExportOverlayRejectsUnverifiedReference(t *testing.T) {
	root := newBenchmarkRunTree(t)
	pkg := filepath.Join(root, benchlayout.APIPackage)
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	const fixture = "local_input_bench_test.go"
	for _, body := range []string{"", "package api\n\n// Modified reference workload.\n"} {
		if body != "" {
			if err := os.WriteFile(filepath.Join(pkg, fixture), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		overlay, err := writeAPILocalRouteExportOverlay(pkg, root)
		if err == nil || overlay != "" {
			t.Fatalf("accepted unverified reference %q: %s, %v", body, overlay, err)
		}
	}
}

func TestPairedFixtureChecksEveryPinnedSourceAgainstOneProjection(t *testing.T) {
	const helper = "package sample\nfunc helper() {}\n"
	const second, third = helper + "// second\n", helper + "// third\n"
	const changed = "package sample\nfunc helper() { panic(1) }\n"
	digest := func(source string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(source))) }
	fixture := pairedBenchmarkFixture{
		name: "sample_test.go", functions: []string{"helper"},
		sourceSHA: digest(helper), projectionSHA: digest(helper),
		alternateSourceSHAs: []string{digest(second), digest(third), digest(changed)},
	}
	path := filepath.Join(t.TempDir(), fixture.name)
	for _, tc := range []struct{ source, failure string }{
		{helper, ""}, {second, ""}, {third, ""},
		{helper + "// unlisted\n", "verified source"}, {changed, "verified projection"},
	} {
		if err := os.WriteFile(path, []byte(tc.source), 0o600); err != nil {
			t.Fatal(err)
		}
		output, err := fixture.projectFile(path, t.TempDir())
		if tc.failure == "" {
			if err != nil || output == "" {
				t.Fatalf("pinned source rejected: %q, %v", output, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.failure) || output != "" {
			t.Fatalf("want %s with no output, got %q, %v", tc.failure, output, err)
		}
	}
}

func TestPairedProjectionWithAlternateSourcePreservesHelperOffsets(t *testing.T) {
	fixture := pairedBenchmarkFixture{alternateSourceSHAs: []string{"second"}, functions: []string{"helper"}}
	render := func(before, after string) []byte {
		t.Helper()
		source := []byte("package sample\n" + before + "func helper() {}\n" + after)
		out, err := projectPairedBenchmark("source_test.go", source, fixture)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Index(out, []byte("func helper")) != bytes.Index(source, []byte("func helper")) {
			t.Fatal("helper position changed")
		}
		return out
	}
	native := render("", "")
	if !bytes.Equal(native, render("", "func unrelated() {}\n")) {
		t.Fatal("a change after the last helper changed the benchmark input")
	}
	if bytes.Equal(native, render("var unrelated int\n", "")) {
		t.Fatal("accepted a change before the selected helper")
	}
}

func TestCompactPairedProjectionPreservesSealedDependencies(t *testing.T) {
	const first = "package sample\nimport (\n \"strings\"\n \"testing\"\n)\nfunc TestUnrelated(t *testing.T) {}\nfunc helper(s string) string { return strings.TrimSpace(s) }\n"
	const second = "package sample\nimport (\n \"strings\"\n \"testing\"\n)\nfunc TestUpdated(t *testing.T) {\n t.Helper()\n}\nfunc helper(s string) string { return strings.TrimSpace(s) }\n"
	const projection = "package sample\n\nimport (\n\t\"strings\"\n)\n\nfunc helper(s string) string { return strings.TrimSpace(s) }\n"
	changedHelper := strings.Replace(second, "TrimSpace", "ToUpper", 1)
	digest := func(source string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(source))) }
	fixture := pairedBenchmarkFixture{
		name:                "sample_test.go",
		sourceSHA:           digest(first),
		alternateSourceSHAs: []string{digest(second), digest(changedHelper)},
		projectionSHA:       digest(projection),
		compactProjection:   true,
		imports:             []string{`"strings"`},
		functions:           []string{"helper"},
	}
	source, output := t.TempDir(), t.TempDir()
	for _, sample := range []struct{ name, data, failure string }{
		{"before", first, ""},
		{"after", second, ""},
		{"changed helper", changedHelper, "does not match the verified projection"},
		{"unverified source", second + "// unverified\n", "does not match the verified source"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			path := filepath.Join(source, fixture.name)
			if err := os.WriteFile(path, []byte(sample.data), 0o600); err != nil {
				t.Fatal(err)
			}
			projected, err := fixture.projectFile(path, output)
			if sample.failure != "" {
				if projected != "" || err == nil || !strings.Contains(err.Error(), sample.failure) {
					t.Fatalf("expected %q, got %q, %v", sample.failure, projected, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(projected)
			if err != nil || string(data) != projection {
				t.Fatalf("projection = %q, %v", data, err)
			}
		})
	}
}
