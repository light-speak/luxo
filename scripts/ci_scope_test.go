package scripts_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestCIScopeRequiresOrdinaryFilesWithKnownConsumers(t *testing.T) {
	record := func(mode, status, path string) string {
		const object = " 0123456789abcdef0123456789abcdef01234567"
		return ":" + mode + object + object + " " + status + "\x00" + path + "\x00"
	}
	modified := func(path string) string { return record("100644 100644", "M", path) }
	benchmarkFiles := modified("scripts/benchplan/inventory.go") + modified("scripts/performance_test.go")
	transportBenchmarkFiles := modified("internal/benchlayout/layout_test.go") +
		modified("internal/benchlayout/profile.go") +
		modified("scripts/benchplan/inventory.go") +
		modified("scripts/benchplan/profiles_test.go") +
		modified("scripts/benchrun/compact_fixtures.go") +
		modified("scripts/benchrun/compact_fixtures_test.go") +
		modified("scripts/benchrun/linked_fixtures_test.go") +
		modified("scripts/benchrun/rpc_fixture.go")
	for _, test := range []struct {
		name, changes, want string
	}{
		{"tool edits", benchmarkFiles, "benchmark-only"},
		{"tool add", record("000000 100644", "A", "scripts/benchrun/example_test.go"), "benchmark-only"},
		{"tool delete", record("100644 000000", "D", "scripts/benchgate/obsolete.go"), "benchmark-only"},
		{"benchmark layout", modified("internal/benchlayout/layout.go"), "benchmark-only"},
		{"benchmark layout tests", modified("internal/benchlayout/layout_test.go"), "benchmark-only"},
		{"benchmark profiles", modified("internal/benchlayout/profile.go"), "benchmark-only"},
		{"HTTP transport benchmark tools", transportBenchmarkFiles, "benchmark-only"},
		{"README and reference edits", modified("README.md") + modified("docs/reference.zh.md"), "docs-only"},
		{"React hook and test", modified("packages/react/src/use-mutation.ts") + modified("packages/react/src/use-mutation.test.ts"), "react-only"},
		{"new React source", record("000000 100644", "A", "packages/react/src/feature/view.tsx"), "react-only"},
		{"deleted React test", record("100644 000000", "D", "packages/react/src/use-query.test.ts"), "react-only"},
		{"client affects consumers", modified("packages/client/src/client.ts"), "typescript-only"},
		{"generator affects consumers", modified("packages/vite-plugin/src/generator.ts"), "typescript-only"},
		{"mixed TypeScript", modified("packages/react/src/test.ts") + modified("packages/client/src/client.ts"), "typescript-only"},
		{"Dart SDK", modified("packages/dart/lib/src/transport.dart") + modified("packages/dart/test/transport_test.dart"), "dart-only"},
		{"Kotlin SDK", modified("packages/kotlin/src/main/kotlin/com/luxo/client/Transport.kt") + modified("packages/kotlin/gradle-plugin/src/main/kotlin/Generate.kt"), "kotlin-only"},
		{"changed package metadata", modified("packages/react/package.json"), "full"},
		{"lock", modified("packages/react/pnpm-lock.yaml"), "full"},
		{"SDK and backend", modified("packages/react/src/use-query.ts") + modified("pkg/lux/api/binary.go"), "full"},
		{"different SDK families", modified("packages/dart/bin/test.dart") + modified("packages/client/src/client.ts"), "full"},
		{"script among sources", modified("packages/react/src/build.sh"), "full"},
		{"unexpected source path", modified("packages/react/src/../client.ts"), "full"},
		{"ambiguous content", modified("packages/react/src/file.ts\nother.ts"), "full"},
		{"SDK mode change", record("100644 100755", "M", "packages/react/src/client.ts"), "full"},
		{"symlink", record("000000 120000", "A", "packages/dart/lib/user.dart"), "full"},
		{"benchmark report prose", modified("docs/benchmarks/native-rpc.md"), "docs-only"},
		{"benchmark report data", modified("docs/benchmarks/4891d13-postgresql.json"), "full"},
		{"docs and production", modified("README.md") + modified("pkg/lux/schema/convert.go"), "full"},
		{"docs and benchmark code", modified("README_CN.md") + benchmarkFiles, "full"},
		{"deleted public reference", record("100644 000000", "D", "docs/reference.md"), "full"},
		{"changed package installation guide", modified("packages/dart/README.md"), "full"},
		{"symlink in public docs", record("100644 120000", "T", "docs/reference.md"), "full"},
		{"empty", "", "full"},
		{"Go runtime", benchmarkFiles + modified("pkg/lux/codec/wire.go"), "full"},
		{"HTTP runtime and benchmark tools", transportBenchmarkFiles + modified("pkg/lux/api/stream_prepare.go"), "full"},
		{"SDK and benchmark tools", transportBenchmarkFiles + modified("packages/client/src/transport.ts"), "full"},
		{"shared compiler", modified("pkg/codegen/compile.go"), "full"},
		{"unlisted layout file", transportBenchmarkFiles + modified("internal/benchlayout/new.go"), "full"},
		{"nested layout file", modified("internal/benchlayout/testdata/profile.go"), "full"},
		{"other internal package", modified("internal/inferred/inferred.go"), "full"},
		{"Go dependency", modified("go.sum"), "full"},
		{"nested module", modified("scripts/benchrun/go.mod"), "full"},
		{"layout module", modified("internal/benchlayout/go.mod"), "full"},
		{"workflow", benchmarkFiles + modified(".github/workflows/test.yml"), "full"},
		{"classifier", modified("scripts/classify-ci-scope.sh"), "full"},
		{"approved limits", modified("scripts/benchgate/approved-costs.json"), "full"},
		{"symlink", benchmarkFiles + record("100644 120000", "T", "scripts/benchrun/linked.go"), "full"},
		{"layout mode", record("100644 100755", "M", "internal/benchlayout/profile.go"), "full"},
		{"renamed runtime file", record("100644 100644", "R100", "scripts/benchrun/wire.go"), "full"},
		{"malformed header", "unknown\x00scripts/benchrun/run.go\x00", "full"},
		{"truncated path", strings.TrimSuffix(benchmarkFiles, "\x00"), "full"},
		{"truncated header", benchmarkFiles + "truncated", "full"},
		{"odd path", modified("scripts/benchrun/odd\nfile.go"), "full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), "bash", "classify-ci-scope.sh")
			command.Stdin = strings.NewReader(test.changes)
			got, err := command.CombinedOutput()
			if err != nil || !bytes.Equal(got, []byte(test.want+"\n")) {
				t.Fatalf("scope = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}

func TestCIScopeRunsProductChecksForUnclassifiedRevisions(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["pr-test-scope"]
	if job.If != "" || len(job.Steps) != 2 {
		t.Fatal("scope must classify the verified PR merge before running tests")
	}
	step := job.Steps[1]
	if job.Outputs["kind"] != "${{ steps.classification.outputs.kind }}" || step.If != "" || step.ContinueOnError {
		t.Fatal("missing the classification output used by the test jobs")
	}
	for _, test := range []struct {
		name, adjustment, want string
	}{
		{"matching benchmark changes", "", "benchmark-only"},
		{"matching benchmark layout", "export DIFF_PATH=internal/benchlayout/profile.go\n", "benchmark-only"},
		{"trusted React source", "export DIFF_PATH=packages/react/src/use-query.ts\n", "react-only"},
		{"trusted main push", "export EVENT_NAME=push EVENT_HEAD_SHA= ONLY_PARENT=1 DIFF_PATH=packages/react/src/use-query.ts\n", "react-only"},
		{"main merge", "export EVENT_NAME=push EVENT_HEAD_SHA= DIFF_PATH=packages/dart/lib/src/client.dart\n", "dart-only"},
		{"non-contiguous push", "export EVENT_NAME=push EVENT_BASE_SHA=$EVENT_HEAD_SHA ONLY_PARENT=1\n", "full"},
		{"invalid PR parent count", "export ONLY_PARENT=1\n", "full"},
		{"other event", "export EVENT_NAME=workflow_dispatch\n", "full"},
		{"matching docs", "export DIFF_PATH=docs/reference.md\n", "docs-only"},
		{"unavailable checkout", "export CHECKOUT_OUTCOME=failure\n", "full"},
		{"unavailable baseline helper", "export MISSING_HELPER=1\n", "full"},
		{"invalid tested revision", "export TESTED_SHA=unexpected\n", "full"},
		{"different tested base", "export EVENT_BASE_SHA=$EVENT_HEAD_SHA\n", "full"},
		{"different tested head", "export EVENT_HEAD_SHA=$EVENT_BASE_SHA\n", "full"},
		{"incomplete diff", "export DIFF_FAILED=1\n", "full"},
		{"product path", "export DIFF_PATH=pkg/lux/codec/wire.go\n", "full"},
		{"unlisted layout path", "export DIFF_PATH=internal/benchlayout/new.go\n", "full"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := runCIScopeWorkflowStep(t, step.Run, test.adjustment); !strings.HasPrefix(got, "kind="+test.want+"\n") {
				t.Fatalf("classification output = %q, want %q", got, test.want)
			}
		})
	}
}

func runCIScopeWorkflowStep(t *testing.T, step, adjustment string) string {
	t.Helper()
	fixture := newQualityFixture(t)
	fixture.write(t, "trusted-classifier.sh", readQualityFile(t, "classify-ci-scope.sh"))
	fixture.tool(t, "bash", "exec /bin/bash \"$@\"", false)
	fixture.tool(t, "git", `
case "$1" in
  rev-list) if [ "${ONLY_PARENT:-}" = 1 ]; then printf '%s %s\n' "$TESTED_SHA" "$ACTUAL_BASE_SHA"; exit 0;fi
    printf '%s %s %s\n' "$TESTED_SHA" "$ACTUAL_BASE_SHA" "$ACTUAL_HEAD_SHA" ;;
  show)
    [ "${MISSING_HELPER:-}" != 1 ] || exit 128
    [ "$2" = "$ACTUAL_BASE_SHA:scripts/classify-ci-scope.sh" ] || exit 2
    /bin/cat trusted-classifier.sh ;;
  diff)
    printf ':100644 100644 %s %s M\000%s\000' "$ACTUAL_BASE_SHA" "$ACTUAL_HEAD_SHA" "$DIFF_PATH"
    [ "${DIFF_FAILED:-}" != 1 ] ;;
  *) exit 2 ;;
esac`, false)
	const setup = `
export EVENT_NAME=pull_request GITHUB_OUTPUT=output
export CHECKOUT_OUTCOME=success
export TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export EVENT_BASE_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export EVENT_HEAD_SHA=cccccccccccccccccccccccccccccccccccccccc
export ACTUAL_BASE_SHA=$EVENT_BASE_SHA ACTUAL_HEAD_SHA=$EVENT_HEAD_SHA
export DIFF_PATH=scripts/benchplan/inventory.go
`
	if output, log, err := fixture.run(t, setup+adjustment+step); err != nil {
		t.Fatalf("scope resolver failed: %v\n%s\n%s", err, output, log)
	}
	return readQualityFile(t, string(fixture)+"/output")
}

func TestCISelectsOnlyIndependentChecks(t *testing.T) {
	workflow := readQualityWorkflow(t)
	scope := workflow.Jobs["pr-test-scope"]
	step := scope.Steps[1]
	for _, tc := range []struct{ path, kind, skip string }{
		{"packages/react/src/use-mutation.ts", "react-only", "go lint performance dart kotlin"},
		{"packages/client/src/client.ts", "typescript-only", "go lint performance dart kotlin"},
		{"packages/vite-plugin/src/plugin.ts", "typescript-only", "go lint performance dart kotlin"},
		{"packages/dart/test/client_test.dart", "dart-only", "go lint performance ts kotlin"},
		{"packages/kotlin/src/test/Auth.kt", "kotlin-only", "go lint performance ts dart"},
		{"README_CN.md", "docs-only", "go lint performance ts dart kotlin"},
		{"scripts/benchgate/report.go", "benchmark-only", "go ts dart kotlin"},
		{"pkg/codegen/handler.go", "full", ""},
		{"scripts/classify-ci-scope.sh", "full", ""},
		{".github/workflows/test.yml", "full", ""},
	} {
		t.Run(tc.kind+"/"+tc.path, func(t *testing.T) {
			result := runCIScopeWorkflowStep(t, step.Run, "export DIFF_PATH="+tc.path+"\n")
			want := "kind=" + tc.kind + "\n"
			for _, group := range strings.Fields(tc.skip) {
				want += group + "=skip\n"
				if scope.Outputs[group] != "${{ steps.classification.outputs."+group+" }}" {
					t.Errorf("missing %s output", group)
				}
			}
			if result != want {
				t.Fatalf("check routing = %q, want %q", result, want)
			}
		})
	}
	for name, group := range map[string]string{
		"test": "go", "race": "go", "runtime-race": "go", "external-go-consumer": "go", "fuzz": "go", "lint": "lint",
		"sdk-ts": "ts", "sdk-dart": "dart", "sdk-kotlin": "kotlin",
	} {
		job := workflow.Jobs[name]
		if job.Needs.Value != "pr-test-scope" || job.ContinueOnError || job.If != "${{ !cancelled() && github.event_name != 'workflow_dispatch' && "+scopeGuard(group)+" }}" {
			t.Errorf("%s must run unless its scope was explicitly excluded", name)
		}
	}
	if _, ok := workflow.Jobs["sdk-swift-native"]; ok {
		t.Fatal("regular CI must not acquire a Mac")
	}
	body := readQualityFile(t, "../.github/workflows/test.yml")
	for _, part := range []string{
		"EVENT_NAME: ${{ github.event_name }}",
		"EVENT_BASE_SHA: ${{ github.event.pull_request.base.sha || github.event.before }}",
		`package: ${{ fromJSON(needs.pr-test-scope.result == 'success' && needs.pr-test-scope.outputs.kind == 'react-only' && '["react"]' || '["client","react","vite-plugin"]') }}`,
	} {
		if !strings.Contains(body, part) {
			t.Errorf("missing workflow binding %q", part)
		}
	}
}

func scopeGuard(group string) string {
	return "(needs.pr-test-scope.result != 'success' || needs.pr-test-scope.outputs." + group + " != 'skip')"
}

func TestCIScopeRetainsLightweightChecks(t *testing.T) {
	workflow := readQualityWorkflow(t)
	job := workflow.Jobs["project-checks"]
	if job.Needs.Value != "pr-test-scope" || job.If != "${{ needs.pr-test-scope.outputs.kind == 'docs-only' || needs.pr-test-scope.outputs.kind == 'benchmark-only' }}" || job.ContinueOnError || len(job.Services) != 0 {
		t.Fatal("documentation and benchmark changes must run isolated checks")
	}
	checks := map[string]string{"docs-only": "TestGoModuleReleaseTagsDocumented|TestQuickStartPreparesPostgresBeforeRunning|TestSwiftCICheckoutIsDocumented|TestSDKInstallationExamplesMatchCandidate", "benchmark-only": "go test ./scripts/... ./internal/benchlayout"}
	for _, step := range job.Steps {
		for kind, command := range checks {
			if strings.Contains(step.Run, command) && !step.ContinueOnError && step.If == "needs.pr-test-scope.outputs.kind == '"+kind+"'" {
				delete(checks, kind)
			}
		}
	}
	if len(checks) != 0 {
		t.Fatalf("missing scoped checks %v", checks)
	}
	for _, step := range workflow.Jobs["test"].Steps {
		if step.ContinueOnError || step.If != "" && step.If != "always()" {
			t.Errorf("mandatory test step %q may be skipped", step.Name)
		}
	}
}

func TestKotlinScopeIncludesPublicSDKExamples(t *testing.T) {
	for _, step := range readQualityWorkflow(t).Jobs["sdk-kotlin"].Steps {
		if step.If == "needs.pr-test-scope.outputs.kind == 'kotlin-only'" &&
			!step.ContinueOnError && step.Run == "GOWORK=off go test ./scripts -run '^TestSDKInstallationExamplesMatchCandidate$' -count=1" {
			return
		}
	}
	t.Fatal("Kotlin sources include WebSocket examples that the Gradle project does not check")
}

func TestEditorRunsNativeMacChecksOnRequest(t *testing.T) {
	body := readQualityFile(t, "../.github/workflows/vscode.yml")
	if !strings.Contains(body, "  workflow_dispatch:") || !strings.Contains(body, `os: ${{ fromJSON(github.event_name == 'workflow_dispatch' && '["ubuntu-latest","windows-latest","macos-latest"]' || '["ubuntu-latest","windows-latest"]') }}`) {
		t.Fatal("macOS editor validation must be available without blocking automatic checks")
	}
}
