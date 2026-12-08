package scripts_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

const requiresProductChecks = "(needs.pr-test-scope.result != 'success' || (needs.pr-test-scope.outputs.kind != 'benchmark-only' && needs.pr-test-scope.outputs.kind != 'docs-only'))"
const productCheckScope = "${{ !cancelled() && github.event_name != 'workflow_dispatch' && " + requiresProductChecks + " }}"

func TestCIScopeRequiresOnlyOrdinaryBenchmarkToolFiles(t *testing.T) {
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
	if job.If != "github.event_name == 'pull_request'" || len(job.Steps) != 2 {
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
			if got := runCIScopeWorkflowStep(t, step.Run, test.adjustment); got != "kind="+test.want+"\n" {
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
  rev-list) printf '%s %s %s\n' "$TESTED_SHA" "$ACTUAL_BASE_SHA" "$ACTUAL_HEAD_SHA" ;;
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
export GITHUB_OUTPUT=output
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

func TestCIScopeLeavesCoreAndPerformanceChecksRequired(t *testing.T) {
	workflow := readQualityWorkflow(t)
	for _, name := range []string{"lint", "performance-scope", "performance-samples", "performance"} {
		job, ok := workflow.Jobs[name]
		if !ok || strings.Contains(job.If, "pr-test-scope") || strings.Contains(job.Needs.Value, "pr-test-scope") {
			t.Errorf("CI scope must leave %s required", name)
		}
	}
	for _, name := range []string{"race", "runtime-race", "external-go-consumer", "fuzz", "sdk-ts", "sdk-dart",
		"sdk-kotlin", swiftNativeCIJob} {
		job := workflow.Jobs[name]
		if job.Needs.Value != "pr-test-scope" || job.If != productCheckScope || job.ContinueOnError {
			t.Errorf("%s must run unless the verified PR changes only benchmark tools or public documentation", name)
		}
	}
}

func TestManualPerformanceQualificationDoesNotRepeatCoreChecks(t *testing.T) {
	workflow := readQualityWorkflow(t)
	if workflow.Jobs["lint"].If != "github.event_name != 'workflow_dispatch'" {
		t.Error("lint must run on ordinary push and PR events")
	}
	if workflow.Jobs["test"].If != "${{ !cancelled() && github.event_name != 'workflow_dispatch' }}" {
		t.Error("core tests must run on ordinary push and PR events even when classification is unavailable")
	}
}

func TestCIScopeRequiresDocumentationChecksWithoutStoppingTheCoreJob(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["test"]
	if job.Needs.Value != "pr-test-scope" || job.Env["LUXO_DOCS_ONLY"] != "${{ needs.pr-test-scope.result == 'success' && needs.pr-test-scope.outputs.kind == 'docs-only' }}" || job.ContinueOnError {
		t.Fatal("the core job must require successful classification before selecting documentation checks")
	}
	const docStep = "Check documentation release coordinates and Quick Start"
	conditions := map[string]string{
		docStep:                                  "env.LUXO_DOCS_ONLY == 'true'",
		"Run tests with coverage":                "env.LUXO_DOCS_ONLY != 'true'",
		"Run CLI module tests":                   "env.LUXO_DOCS_ONLY != 'true'",
		"Run code generator tests with coverage": "env.LUXO_DOCS_ONLY != 'true'",
		"Verify independent adapters against this core revision": "env.LUXO_DOCS_ONLY != 'true'",
		"Upload coverage to Codecov":                             "env.LUXO_DOCS_ONLY != 'true'",
	}
	for _, step := range job.Steps {
		if required, ok := conditions[step.Name]; ok {
			if step.If != required || step.ContinueOnError {
				t.Errorf("%s must run and block on failure when %s", step.Name, required)
			}
			delete(conditions, step.Name)
		}
		if step.Name == docStep && !strings.Contains(step.Run, "TestGoModuleReleaseTagsDocumented|TestQuickStartPreparesPostgresBeforeRunning|TestSwiftCICheckoutIsDocumented|TestSDKInstallationExamplesMatchCandidate") {
			t.Error("documentation changes must verify release coordinates and initial migration instructions")
		}
	}
	if len(conditions) != 0 {
		t.Errorf("core job lost required steps: %v", conditions)
	}
}
