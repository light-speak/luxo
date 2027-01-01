package scripts_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func performanceStep(t *testing.T, job, name string) string {
	t.Helper()
	for _, step := range readQualityWorkflow(t).Jobs[job].Steps {
		if step.Name == name {
			if step.ContinueOnError {
				t.Fatalf("%s must not ignore failures", name)
			}
			return step.Run
		}
	}
	t.Fatalf("missing %s/%s", job, name)
	return ""
}

func TestPerformanceDiscoversRunnablePackagesOutsideTestdata(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Select affected benchmark packages")
	discovery, _, found := strings.Cut(script, "\n}")
	if !found || !strings.Contains(discovery, "benchmark_packages()") {
		t.Fatal("missing benchmark discovery function")
	}
	root := t.TempDir()
	for _, path := range []string{
		"pkg/codegen/scanner_test.go",
		"pkg/codegen/testdata/encryption/projection_test.go",
		"pkg/lux/pg/query_test.go",
		"pkg/testdatax/standalone_test.go",
	} {
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("func BenchmarkRead(b *testing.B) {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", discovery+"\n}\nbenchmark_packages")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "pkg/codegen\npkg/lux/pg\npkg/testdatax\n" {
		t.Fatalf("expected standalone packages without generated fixtures, got %q (%v)", out, err)
	}
}

func TestPerformanceScopeProbesBenchmarkToolChangesWithoutSampling(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Select affected benchmark packages")
	// Feed the selection result directly into the workflow's decision. Discovery
	// and the planner have their own tests and need not run for every path.
	start := strings.Index(script, "if [[ -s .tmp/benchmark-packages.txt ]]")
	if start < 0 {
		t.Fatal("missing benchmark scope decision")
	}
	for _, test := range []struct {
		path     string
		selected bool
		probe    bool
	}{
		{path: "scripts/benchrun/main.go", probe: true},
		{path: "scripts/benchplan/verify.go", probe: true},
		{path: "scripts/benchscope/module.go", probe: true},
		{path: "scripts/benchscope/module_test.go"},
		{path: "internal/benchlayout/profile.go", probe: true},
		{path: "scripts/setup-modules.sh", probe: true},
		{path: ".github/workflows/test.yml", probe: true},
		{path: "scripts/benchrun/main_test.go"},
		{path: "docs/benchmarks/notes.md"},
		{path: "scripts/benchrun/main.go", selected: true},
	} {
		t.Run(fmt.Sprintf("%s/selected=%t", test.path, test.selected), func(t *testing.T) {
			fixture := newQualityFixture(t)
			fixture.write(t, ".tmp/changed-files.txt", test.path+"\n")
			if test.selected {
				fixture.write(t, ".tmp/benchmark-packages.txt", "pkg/lux/pg\n")
			}
			prefix := "set -euo pipefail\nexport PATH=/usr/bin:/bin GITHUB_EVENT_NAME=pull_request GITHUB_OUTPUT=.tmp/outputs\n"
			output, _, err := fixture.run(t, prefix+script[start:])
			if err != nil {
				t.Fatalf("scope: %v\n%s", err, output)
			}
			result := readQualityFile(t, filepath.Join(string(fixture), ".tmp/outputs"))
			if !strings.Contains(result, fmt.Sprintf("run=%t\n", test.selected)) ||
				strings.Contains(result, "probe=true\n") != test.probe {
				t.Fatalf("unexpected scope outputs: %q", result)
			}
		})
	}
}

func stubDiscoveryPlanner(t *testing.T, fixture qualityFixture, body string) {
	t.Helper()
	fixture.write(t, ".tmp/bin/benchplan", `#!/bin/sh
set -eu
printf 'benchplan %s\n' "$*" >> "$QUALITY_LOG"
`+body)
}

func TestPerformanceDiscoveryReusesPlanner(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Discover and plan benchmark batches")
	if strings.Count(script, "GOWORK=off go build -o .tmp/bin/benchplan ./scripts/benchplan") != 1 || strings.Contains(script, "go run ./scripts/benchplan") {
		t.Error("build the planner once before discovery")
	}
}

const discoveryPairEnvironment = "export GITHUB_OUTPUT=.tmp/outputs RUN_ATTEMPT=1 GOMAXPROCS=4\n"

func TestPerformanceDiscoveryWaitsForBothPRRevisions(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Discover and plan benchmark batches")
	for _, tc := range []struct {
		name       string
		base, head int
	}{
		{name: "success"},
		{name: "base fails", base: 31},
		{name: "head fails", head: 32},
		{name: "both fail", base: 31, head: 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := performanceDiscoveryPairFixture(t)
			env := fmt.Sprintf("export GITHUB_EVENT_NAME=pull_request BASE_STATUS=%d HEAD_STATUS=%d\n", tc.base, tc.head)
			output, log, err := fixture.run(t, discoveryPairEnvironment+env+script)
			if (err == nil) != (tc.base == 0 && tc.head == 0) {
				t.Fatalf("discovery result: %v\n%s\n%s", err, output, log)
			}
			assertDiscoveryPairFinished(t, fixture, output, "base", tc.base)
			assertDiscoveryPairFinished(t, fixture, output, "head", tc.head)
			planned := tc.base == 0 && tc.head == 0
			if !planned {
				status := fmt.Sprintf("Benchmark discovery failed (base=%d, head=%d).\n", tc.base, tc.head)
				if !strings.Contains(output, status) {
					t.Fatalf("workflow did not report both exit codes:\n%s", output)
				}
			}
			assertDiscoveryPairBuildLimits(t, log, "base", tc.base)
			assertDiscoveryPairBuildLimits(t, log, "head", tc.head)
			if strings.Contains(log, "benchplan --pr ") != planned ||
				strings.Contains(readQualityFile(t, filepath.Join(string(fixture), ".tmp/outputs")), "artifact=benchmark-plan-1\n") != planned {
				t.Fatalf("unexpected planner or workflow output:\n%s", log)
			}
		})
	}
}

func TestPerformanceDiscoveryPreservesManualOrder(t *testing.T) {
	fixture := performanceDiscoveryPairFixture(t)
	script := performanceStep(t, "performance-scope", "Discover and plan benchmark batches")
	output, log, err := fixture.run(t, discoveryPairEnvironment+"export GITHUB_EVENT_NAME=workflow_dispatch\n"+script)
	if err != nil {
		t.Fatalf("manual discovery: %v\n%s\n%s", err, output, log)
	}
	var seen []string
	for _, line := range strings.Split(log, "\n") {
		if evidence, found := strings.CutPrefix(line, "discovery "); found {
			seen = append(seen, evidence)
		}
	}
	want := "compile base a 4\nrun base a 4\ncompile head a 4\nrun head a 4\n" +
		"compile base b 4\nrun base b 4\ncompile head b 4\nrun head b 4"
	if strings.Join(seen, "\n") != want {
		t.Fatalf("manual discovery order or settings changed:\n%s", strings.Join(seen, "\n"))
	}
}

func performanceDiscoveryPairFixture(t *testing.T) qualityFixture {
	t.Helper()
	fixture := newQualityFixture(t)
	fixture.write(t, "bin/mkdir", "#!/bin/sh\nexec /bin/mkdir \"$@\"\n")
	fixture.write(t, "bin/cat", "#!/bin/sh\nexec /bin/cat \"$@\"\n")
	fixture.write(t, ".tmp/benchmark-packages.txt", "pkg/a\npkg/b\n")
	fixture.write(t, ".tmp/outputs", "")
	stubDiscoveryPlanner(t, fixture, "")
	fixture.write(t, ".tmp/bin/benchrun", `#!/bin/bash
set -euo pipefail
case "$1" in
  performance-profile|isolation-profile) exit 0 ;;
esac
revision=${2##*/}
package=${4##*/}
case "$1" in
  compile-performance*)
    printf 'discovery compile %s %s %s\n' "$revision" "$package" "${GOMAXPROCS:-}" >> "$QUALITY_LOG"
    if [[ "$GITHUB_EVENT_NAME" != pull_request || "$package" != a ]]; then exit 0; fi
    : > "$revision.started"
    for (( attempts=0; attempts<100; attempts++ )); do
      if [[ -f base.started && -f head.started ]]; then break; fi
      /bin/sleep 0.01
    done
    test -f base.started
    test -f head.started
    # Finish head after base to test a late success or failure on the other side.
    if [[ "$revision" == head ]]; then
      /bin/sleep 0.05
      status="$HEAD_STATUS"
    else
      status="$BASE_STATUS"
    fi
    printf '%s first compile status %s\n' "$revision" "$status" >&2
    : > "$revision.checked"
    exit "$status"
    ;;
  run-performance)
    printf 'discovery run %s %s %s\n' "$revision" "$package" "${GOMAXPROCS:-}" >> "$QUALITY_LOG"
    if [[ "$GITHUB_EVENT_NAME" == pull_request ]]; then
      test "$TMPDIR" = "$PWD/.tmp/test-tmp/$revision"
    fi
    if [[ "$package" == b ]]; then printf '%s finished all inventories\n' "$revision" >&2; fi
    ;;
esac
`)
	return fixture
}

func assertDiscoveryPairBuildLimits(t *testing.T, log, revision string, status int) {
	t.Helper()
	first := "discovery compile " + revision + " a 2\n"
	if !strings.Contains(log, first) {
		t.Fatalf("missing %s build process limit:\n%s", revision, log)
	}
	if status != 0 {
		return
	}
	last := "discovery run " + revision + " a 2\n"
	second := "discovery compile " + revision + " b 2\n"
	if strings.Index(log, last) <= strings.Index(log, first) || strings.Index(log, second) <= strings.Index(log, last) {
		t.Fatalf("%s inventory lost its flags or ran out of order:\n%s", revision, log)
	}
}

func assertDiscoveryPairFinished(t *testing.T, fixture qualityFixture, output, revision string, status int) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(string(fixture), revision+".checked")); err != nil {
		t.Fatalf("%s was still running when discovery returned: %v\n%s", revision, err, output)
	}
	evidence := readQualityFile(t, filepath.Join(string(fixture), ".tmp/benchmark-inventory", revision, "discovery.log"))
	diagnostic := fmt.Sprintf("%s first compile status %d\n", revision, status)
	if !strings.Contains(evidence, diagnostic) || !strings.Contains(output, diagnostic) {
		t.Fatalf("missing %s diagnostic in evidence or workflow log:\n%s\n%s", revision, evidence, output)
	}
	completed := revision + " finished all inventories\n"
	if strings.Contains(evidence, completed) != (status == 0) {
		t.Fatalf("wrong completion status for %s:\n%s", revision, evidence)
	}
}

func TestPerformanceToolProbeReplaysOnlyItsPlan(t *testing.T) {
	fixture := newQualityFixture(t)
	fixture.write(t, ".tmp/benchmark-packages.txt", "")
	fixture.write(t, ".tmp/bin/benchrun", `#!/bin/sh
set -eu
printf 'benchrun %s\n' "$*" >> "$QUALITY_LOG"
case "$1" in
  performance-profile) printf 'profile-v1\n' ;;
  isolation-profile)
    printf 'pg-duration-write-reject\t^BenchmarkDurationWriteReject$\n'
    printf 'pg-database-binding\t^BenchmarkDBBinding$\n'
    ;;
  run-performance) printf 'probe benchmark evidence\n' ;;
esac
`)
	stubDiscoveryPlanner(t, fixture, `case "$1" in
  --normalize) /bin/cat "$2" > "$3" ;;
  --verify-profile-inventory|--verify-profile-batch) ;;
  --pr)
    test "$(/bin/cat "$2")" = pkg/lux/pg
    /bin/mkdir -p "$4"
    printf 'pkg/lux/pg\tpg-duration-write-reject\t^(BenchmarkDurationWriteReject)$\n' > "$4/shard-01.tsv"
    printf '{}\n' > "$4/shard-01.json"
    printf '{"include":[{"shard":"01"}]}\n'
    ;;
  --verify) test -s "$3" && test -s "$4" ;;
  *) exit 42 ;;
esac`)
	prefix := "export PATH=$PATH:/usr/bin:/bin GITHUB_EVENT_NAME=pull_request GITHUB_OUTPUT=.tmp/outputs RUN_ATTEMPT=1 PERFORMANCE_PROBE=true\n: > \"$GITHUB_OUTPUT\"\n"
	output, log, err := fixture.run(t, prefix+performanceStep(t, "performance-scope", "Discover and plan benchmark batches"))
	if err != nil {
		t.Fatalf("probe: %v\n%s\n%s", err, output, log)
	}
	if strings.Contains(log, "pg-database-binding") ||
		strings.Count(log, "-test.bench=^(BenchmarkDurationWriteReject)$ -test.benchmem -test.benchtime=1x -test.count=10") != 2 ||
		!strings.Contains(log, "benchplan --verify ") {
		t.Fatalf("probe did not verify both sides of the single planned profile:\n%s", log)
	}
	if result := readQualityFile(t, filepath.Join(string(fixture), ".tmp/outputs")); result != "" {
		t.Fatalf("probe published an ordinary sampling matrix: %q", result)
	}
}

func TestPerformanceCIKeepsSamplingAndEvidenceGates(t *testing.T) {
	workflow := readQualityWorkflow(t)
	job := workflow.Jobs["performance-samples"]
	if job.TimeoutMinutes != 60 || job.Strategy.FailFast == nil || *job.Strategy.FailFast {
		t.Fatal("every batch must have a bounded budget for primary and confirmation samples")
	}
	if job.Needs.Value != "performance-scope" || job.If != "needs.performance-scope.outputs.run == 'true'" {
		t.Fatal("sampling must require the successful scope and plan job")
	}
	script := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	for _, required := range []string{
		"{1..10}", "-test.benchtime=200ms", "-test.cpu=2", "-test.benchmem",
		`-test.bench="${filter}"`, "-alpha 0.01",
		"run_group primary .tmp/benchmark-batch.tsv",
		"run_group confirmation .tmp/benchmark-confirmation-batch.tsv",
		"primary_plan=.tmp/benchmark-expected.json",
		"--verify \"$primary_plan\" .tmp/benchmark-primary-base.txt .tmp/benchmark-primary-head.txt",
		"--verify .tmp/benchmark-confirmation-expected.json .tmp/benchmark-confirmation-base.txt .tmp/benchmark-confirmation-head.txt",
	} {
		if !strings.Contains(script, required) {
			t.Errorf("sampling lost %q", required)
		}
	}
	gate := performanceStep(t, "performance-samples", "Enforce performance baseline")
	if !strings.Contains(gate, `--approved-costs scripts/benchgate/approved-costs.json --base-sha "${BASE_SHA}"`) {
		t.Fatal("performance approvals must remain tied to the exact baseline")
	}
}

func TestPerformanceLayoutUsesTheSameManualChoiceForPlanningAndSampling(t *testing.T) {
	workflow := readQualityWorkflow(t)
	const layout = "${{ github.event_name == 'workflow_dispatch' && inputs.performance_layout || 'stock' }}"
	for _, endpoint := range []struct{ job, step string }{
		{"performance-scope", "Discover and plan benchmark batches"},
		{"performance-samples", "Compile benchmark binaries"},
	} {
		found := false
		for _, step := range workflow.Jobs[endpoint.job].Steps {
			if step.Name == endpoint.step && step.Env["LUXO_BENCHMARK_LAYOUT"] == layout {
				found = true
			}
		}
		if !found {
			t.Errorf("%s must use the manual layout choice and keep stock PR builds", endpoint.job)
		}
	}
}

func TestPerformanceSummaryFailsClosed(t *testing.T) {
	workflow := readQualityWorkflow(t)
	job := workflow.Jobs["performance"]
	scope := workflow.Jobs["performance-scope"]
	event := "(github.event_name == 'workflow_dispatch' || (github.event_name == 'pull_request' && " + scopeGuard("performance") + "))"
	if scope.If != "${{ !cancelled() && "+event+" }}" || scope.Needs.Value != "pr-test-scope" {
		t.Fatal("performance planning must respect the selected scope and workflow cancellation")
	}
	if job.If != scope.If {
		t.Fatal("performance must report failed and skipped batches without blocking a superseding run on cancellation")
	}
	wantNeeds := "pr-test-scope,project-checks,performance-scope,performance-samples"
	var needs []string
	for _, node := range job.Needs.Content {
		needs = append(needs, node.Value)
	}
	if strings.Join(needs, ",") != wantNeeds {
		t.Fatalf("performance must wait for the benchmark tooling and samples, got %v", needs)
	}
	script := performanceStep(t, "performance", "Require every selected benchmark batch")
	for _, test := range []struct {
		scope, samples, selected string
		pass                     bool
	}{
		{"success", "success", "true", true}, {"success", "skipped", "false", true},
		{"success", "failure", "true", false}, {"success", "cancelled", "true", false},
		{"success", "skipped", "true", false}, {"failure", "skipped", "", false},
		{"cancelled", "skipped", "", false}, {"success", "success", "", false},
		{"success", "failure", "false", false},
	} {
		fixture := newQualityFixture(t)
		prefix := fmt.Sprintf("export SCOPE_RESULT=%s SAMPLES_RESULT=%s HAS_BENCHMARKS=%s\n", shellQualityQuote(test.scope), shellQualityQuote(test.samples), shellQualityQuote(test.selected))
		output, _, err := fixture.run(t, prefix+script)
		if (err == nil) != test.pass {
			t.Errorf("%+v: err=%v output=%s", test, err, output)
		}
	}
}

func TestPerformanceReusesBenchmarkToolTestsOnlyOnScopedPullRequests(t *testing.T) {
	workflow := readQualityWorkflow(t)
	const inProjectChecks = "github.event_name == 'pull_request' && needs.pr-test-scope.result == 'success' && needs.pr-test-scope.outputs.kind == 'benchmark-only'"
	const inPerformanceScope = "${{ !(" + inProjectChecks + ") }}"
	for _, step := range workflow.Jobs["performance-scope"].Steps {
		if step.Name == "Test performance gate" && step.If != inPerformanceScope {
			t.Errorf("benchmark tools may be delegated only on benchmark-only PRs, got %q", step.If)
		}
	}
	performanceStep(t, "performance-scope", "Test performance gate")

	const stepName = "Require benchmark tooling tests"
	for _, step := range workflow.Jobs["performance"].Steps {
		if step.Name == stepName && (step.If != "${{ "+inProjectChecks+" }}" || step.Env["PROJECT_CHECKS_RESULT"] != "${{ needs.project-checks.result }}") {
			t.Errorf("performance must require the delegated test job on the same PRs, got %q and %v", step.If, step.Env)
		}
	}
	script := performanceStep(t, "performance", stepName)
	for _, result := range []string{"success", "failure", "cancelled", "skipped", ""} {
		fixture := newQualityFixture(t)
		prefix := "export PROJECT_CHECKS_RESULT=" + shellQualityQuote(result) + "\n"
		output, _, err := fixture.run(t, prefix+script)
		if (err == nil) != (result == "success") {
			t.Errorf("project-checks result %q: err=%v output=%s", result, err, output)
		}
	}
}

func samplingFixture(t *testing.T, confirmation bool) qualityFixture {
	t.Helper()
	fixture := newQualityFixture(t)
	tee, err := exec.LookPath("tee")
	if err != nil {
		t.Fatal(err)
	}
	fixture.write(t, "bin/tee", "#!/bin/sh\nexec "+shellQualityQuote(tee)+" \"$@\"\n")
	fixture.write(t, ".tmp/benchmark-batch.tsv", "pkg/a\tdefault\t^(BenchmarkA|BenchmarkB)$\npkg/control\tdefault\t^BenchmarkC$\n")
	fixture.write(t, ".tmp/benchmark-expected.json", "primary expectations\n")
	for _, revision := range []string{"base", "head"} {
		for _, binary := range []string{"pkg-a.test", "pkg-control.test"} {
			fixture.write(t, ".tmp/bin/"+revision+"/"+binary, "#!/bin/sh\nrevision="+revision+"\n"+sampleEvidence)
		}
	}
	fixture.write(t, ".tmp/bin/benchstat", "#!/bin/sh\nprintf 'benchstat %s\\n' \"$*\" >> \"$QUALITY_LOG\"\nprintf 'benchmark CSV\\n'\n")
	fixture.write(t, ".tmp/bin/benchrun", `#!/bin/sh
set -eu
test "$1" = run-performance
benchmark_bin=$3
benchmark_package=$4
test "$2" = "$GITHUB_WORKSPACE/.tmp/${benchmark_bin##*/}"
test "$5" = default
shift 5
case "$benchmark_package" in
  pkg/a) exec "$benchmark_bin/pkg-a.test" "$@" ;;
  pkg/control) exec "$benchmark_bin/pkg-control.test" "$@" ;;
  *) exit 42 ;;
esac
`)
	for _, tool := range []string{"benchplan", "benchgate"} {
		fixture.write(t, ".tmp/bin/"+tool, "#!/bin/sh\nexec go run ./scripts/"+tool+" \"$@\"\n")
	}
	fixture.tool(t, "go", fmt.Sprintf("confirmation=%t\n", confirmation)+samplingTools, false)
	return fixture
}

const sampleEvidence = `set -eu
printf '%s %s\n' "$revision" "$*" >> "$QUALITY_LOG"
case "$*" in
  *'-test.bench=^(BenchmarkA|BenchmarkB)$'*) printf 'BenchmarkA-2\nBenchmarkB-2\n' ;;
  *'-test.bench=^BenchmarkC$'*) printf 'BenchmarkC-2\n' ;;
  *'-test.bench=^BenchmarkB$'*)
    test "${FAIL_STAGE:-}" != sample-confirmation
    printf 'BenchmarkB-2\n'
    ;;
  *) exit 42 ;;
esac
`

const samplingTools = `set -eu
case "$1 $2 $3" in
  'run ./scripts/benchplan --verify-profile-batch')
    test "$4" = confirmation
    test "$5" = .tmp/benchmark-confirmation-expected.json
    test "$6" = .tmp/benchmark-confirmation-batch.tsv
    ;;
  "run ./scripts/benchplan --normalize")
    /bin/cat "$4" > "$5"
    ;;
  "run ./scripts/benchplan --verify")
    test -s "$4"
    test -s "$5"
    test -s "$6"
    case "$4" in
      .tmp/benchmark-expected.json) test "${FAIL_STAGE:-}" != verify-primary ;;
      .tmp/benchmark-confirmation-expected.json) test "${FAIL_STAGE:-}" != verify-confirmation ;;
      *) exit 42 ;;
    esac
    ;;
  "run ./scripts/benchgate --confirmation-targets")
    if [ "$4" = --advisory-timing ]; then shift; fi
    test "$4" = .tmp/benchstat-primary.csv
    test -s "$4"
    test "${FAIL_STAGE:-}" != targets
    if [ "$confirmation" = true ]; then
      printf 'pkg/a\tBenchmarkB-2\n'
    fi
    ;;
  "run ./scripts/benchplan --confirmation-plan")
    test "$4" = .tmp/benchmark-expected.json
    test "$5" = .tmp/benchmark-confirmation-targets.tsv
    test "$6" = .tmp/benchmark-confirmation-batch.tsv
    test "$7" = .tmp/benchmark-confirmation-expected.json
    test -s "$4"
    test "$(/bin/cat "$5")" = "$(printf 'pkg/a\tBenchmarkB-2')"
    test "${FAIL_STAGE:-}" != plan
    if [ "${FAIL_STAGE:-}" != empty-plan ]; then
      printf 'pkg/a\tdefault\t^BenchmarkB$\n' > "$6"
    fi
    printf 'confirmation expectations\n' > "$7"
    ;;
  "run ./scripts/benchgate --approved-costs") ;;
  "run ./scripts/benchgate .tmp/benchstat-control.csv")
    test -s "$3"
    test "${FAIL_STAGE:-}" != control
    ;;
  "run ./scripts/benchgate .tmp/benchstat-control-reversed.csv")
    test -s "$3"
    test "${FAIL_STAGE:-}" != control-reversed
    ;;
  *) exit 42 ;;
esac
`

func samplingPrefix(fixture qualityFixture, failure string) string {
	return "export GITHUB_WORKSPACE=" + shellQualityQuote(string(fixture)) +
		" BASE_SHA=expected-main FAIL_STAGE=" + shellQualityQuote(failure) + "\n"
}

func TestPerformanceSamplingAlternatesBothRevisions(t *testing.T) {
	script := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	gate := performanceStep(t, "performance-samples", "Enforce performance baseline")
	for _, confirmation := range []bool{false, true} {
		t.Run(fmt.Sprintf("confirm=%t", confirmation), func(t *testing.T) {
			fixture := samplingFixture(t, confirmation)
			output, log, err := fixture.run(t, samplingPrefix(fixture, "")+script+"\n"+gate)
			if err != nil {
				t.Fatalf("sampling failed: %v\n%s\n%s", err, output, log)
			}
			var runs []string
			for _, line := range strings.Split(log, "\n") {
				if strings.HasPrefix(line, "base ") || strings.HasPrefix(line, "head ") {
					runs = append(runs, line)
				}
			}
			groups, totalRuns := 1, 40
			gateArgs := ".tmp/benchstat-primary.csv\n"
			targets := ""
			if confirmation {
				groups, totalRuns = 2, 60
				gateArgs = "--targeted-confirmation .tmp/benchstat-primary.csv .tmp/benchstat-confirmation.csv\n"
				targets = "pkg/a\tBenchmarkB-2\n"
			}
			wantGate := "go run ./scripts/benchgate --approved-costs scripts/benchgate/approved-costs.json --base-sha expected-main " + gateArgs
			if len(runs) != totalRuns || strings.Count(log, "./scripts/benchplan --verify ") != groups || !strings.Contains(log, wantGate) {
				t.Fatalf("sampling or gate changed; got %d runs, log:\n%s", len(runs), log)
			}
			assertSampleOrder(t, runs[:40], "^(BenchmarkA|BenchmarkB)$", "^BenchmarkC$")
			if confirmation {
				assertSampleOrder(t, runs[40:], "^BenchmarkB$")
			}
			if got := readQualityFile(t, filepath.Join(string(fixture), ".tmp/benchmark-confirmation-targets.tsv")); got != targets {
				t.Fatalf("confirmation targets = %q, want %q", got, targets)
			}
			for _, revision := range []string{"base", "head"} {
				assertSampleEvidence(t, fixture, "primary", revision, strings.Repeat("BenchmarkA-2\nBenchmarkB-2\nBenchmarkC-2\n", 10))
				if confirmation {
					assertSampleEvidence(t, fixture, "confirmation", revision, strings.Repeat("BenchmarkB-2\n", 10))
				}
			}
		})
	}
}

func assertSampleOrder(t *testing.T, runs []string, filters ...string) {
	t.Helper()
	for sample := range 10 {
		order := []string{"base", "head"}
		if sample%2 == 1 {
			order[0], order[1] = order[1], order[0]
		}
		for group, filter := range filters {
			for leg, revision := range order {
				line := runs[(sample*len(filters)+group)*2+leg]
				if !strings.HasPrefix(line, revision+" ") || !strings.Contains(line, "-test.bench="+filter+" ") {
					t.Fatalf("sample %d has unexpected order/filter %q, want %s %s", sample+1, line, revision, filter)
				}
			}
		}
	}
}

func assertSampleEvidence(t *testing.T, fixture qualityFixture, group, revision, expected string) {
	t.Helper()
	path := filepath.Join(string(fixture), ".tmp", "benchmark-"+group+"-"+revision+".txt")
	if data := readQualityFile(t, path); data != expected {
		t.Fatalf("%s/%s evidence does not cover the expected samples:\n%s", group, revision, data)
	}
}

func TestPerformanceSamplingStopsOnProcessFailure(t *testing.T) {
	fixture := samplingFixture(t, false)
	fixture.write(t, ".tmp/bin/base/pkg-a.test", "#!/bin/sh\nexit 42\n")
	script := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	_, log, err := fixture.run(t, samplingPrefix(fixture, "")+script)
	if err == nil || strings.Contains(log, "head ") || strings.Contains(log, "--confirmation-targets") {
		t.Fatalf("continued after failed benchmark: err=%v log=%s", err, log)
	}
}

func TestPerformanceSamplingStopsOnEvidenceFailure(t *testing.T) {
	script := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	gate := performanceStep(t, "performance-samples", "Enforce performance baseline")
	for _, failure := range []struct{ stage, reached, forbidden string }{
		{"verify-primary", "--verify .tmp/benchmark-expected.json .tmp/benchmark-primary-base.txt", "--confirmation-targets"},
		{"targets", "--confirmation-targets .tmp/benchstat-primary.csv", "--confirmation-plan"},
		{"plan", "--confirmation-plan .tmp/benchmark-expected.json", "-test.bench=^BenchmarkB$"},
		{"empty-plan", "--confirmation-plan .tmp/benchmark-expected.json", "-test.bench=^BenchmarkB$"},
		{"sample-confirmation", "-test.bench=^BenchmarkB$", "--verify .tmp/benchmark-confirmation-expected.json"},
		{"verify-confirmation", "--verify .tmp/benchmark-confirmation-expected.json .tmp/benchmark-confirmation-base.txt", "base=.tmp/benchmark-confirmation-base.txt"},
	} {
		t.Run(failure.stage, func(t *testing.T) {
			fixture := samplingFixture(t, true)
			output, log, err := fixture.run(t, samplingPrefix(fixture, failure.stage)+script+"\n"+gate)
			if err == nil || !strings.Contains(log, failure.reached) {
				t.Fatalf("did not reach the %s failure: err=%v output=%s log=%s", failure.stage, err, output, log)
			}
			if strings.Contains(log, failure.forbidden) || strings.Contains(log, "--approved-costs") {
				t.Fatalf("continued after %s failure: %s", failure.stage, log)
			}
		})
	}
}

func TestPerformanceGateRejectsMissingOrUnexpectedEvidence(t *testing.T) {
	gate := performanceStep(t, "performance-samples", "Enforce performance baseline")
	for _, test := range []struct{ name, primary, targets, confirmation string }{
		{"missing primary", "", "pkg/a\tBenchmarkB-2\n", "evidence"},
		{"empty confirmation with targets", "evidence", "pkg/a\tBenchmarkB-2\n", ""},
		{"unexpected confirmation", "evidence", "", "evidence"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := samplingFixture(t, false)
			fixture.write(t, ".tmp/benchstat-primary.csv", test.primary)
			fixture.write(t, ".tmp/benchmark-confirmation-targets.tsv", test.targets)
			fixture.write(t, ".tmp/benchstat-confirmation.csv", test.confirmation)
			_, log, err := fixture.run(t, samplingPrefix(fixture, "")+gate)
			if err == nil || strings.Contains(log, "--approved-costs") {
				t.Fatalf("invalid evidence reached the gate: err=%v log=%s", err, log)
			}
		})
	}
}

func TestPerformanceArtifactRetainsTargetedConfirmationEvidence(t *testing.T) {
	for _, step := range readQualityWorkflow(t).Jobs["performance-samples"].Steps {
		if step.Name != "Preserve performance evidence" {
			continue
		}
		if step.If != "always()" || step.With["name"] != "performance-evidence-${{ matrix.shard }}-${{ github.run_attempt }}" {
			t.Fatal("failed and retried samples must retain attempt-specific evidence")
		}
		for _, path := range []string{
			".tmp/benchmark-confirmation-targets.tsv", ".tmp/benchmark-confirmation-batch.tsv",
			".tmp/benchmark-confirmation-expected.json", ".tmp/benchmark-expected.json", ".tmp/benchmark-batch.tsv",
			".tmp/benchmark-*.txt", ".tmp/benchstat-*.csv", ".tmp/benchmark-pr-bounds.json", ".tmp/benchmark-pr-complete.json",
		} {
			if !strings.Contains(step.With["path"], path+"\n") {
				t.Errorf("performance artifact lost %s", path)
			}
		}
		return
	}
	t.Fatal("missing performance evidence upload")
}

func TestPerformancePlanArtifactUsesProducingAttempt(t *testing.T) {
	workflow := readQualityWorkflow(t)
	for _, step := range workflow.Jobs["performance-samples"].Steps {
		if step.Name != "Load benchmark batch" {
			continue
		}
		if step.Env["PLAN_ARTIFACT"] != "${{ needs.performance-scope.outputs.artifact }}" {
			t.Fatal("a retried sample job must load the original scope job's artifact")
		}
		for _, required := range []string{
			`gh run download "${RUN_ID}" --name "${PLAN_ARTIFACT}"`,
			`shard-${SHARD}.tsv`, `shard-${SHARD}.json`, `test -s .tmp/benchmark-batch.tsv`,
		} {
			if !strings.Contains(step.Run, required) {
				t.Errorf("plan loading lost %q", required)
			}
		}
		return
	}
	t.Fatal("missing benchmark plan loading")
}

func TestPerformanceBindsRPCCompileProfileAndCompleteInventory(t *testing.T) {
	discover := performanceStep(t, "performance-scope", "Discover and plan benchmark batches")
	compile := performanceStep(t, "performance-samples", "Compile benchmark binaries")
	for _, evidence := range []struct{ script, required string }{
		{discover, "compile=compile-performance-baseline"},
		{discover, "compile=compile-performance"},
		{discover, "benchrun performance-profile > .tmp/benchmark-compile-profile.txt"},
		{discover, "--verify-equal-inventories"},
		{discover, "--verify-profile-inventory"},
		{discover, `benchrun isolation-profile "$package"`},
		{discover, `-test.list='.*' > "$stem.$profile.roots"`},
		{discover, `record_inventory "$revision" ".tmp/bin/${revision}" "$package" "$stem.$profile" "$profile" "$filter"`},
		{compile, `read -r package profile filter`},
		{compile, `--verify-profile-batch primary .tmp/benchmark-expected.json .tmp/benchmark-batch.tsv`},
		{discover, `benchrun compile ".tmp/${revision}" ".tmp/bin/ordinary-${revision}" "${package}"`},
		{compile, "benchrun compile-performance-baseline .tmp/base"},
		{compile, "benchrun compile-performance .tmp/head"},
		{compile, "cmp .tmp/benchmark-compile-profile.txt .tmp/plan/benchmark-compile-profile.txt"},
	} {
		if !strings.Contains(evidence.script, evidence.required) {
			t.Errorf("performance pipeline lost %q", evidence.required)
		}
	}
	for _, step := range readQualityWorkflow(t).Jobs["performance-scope"].Steps {
		if step.Name == "Preserve benchmark plan and discovery evidence" {
			if !strings.Contains(step.With["path"], ".tmp/benchmark-compile-profile.txt") {
				t.Fatal("producing attempt lost its compile profile")
			}
			return
		}
	}
	t.Fatal("missing plan evidence")
}

func TestPerformancePreparesScratchWithinBothRevisions(t *testing.T) {
	for _, stage := range []struct{ job, step string }{
		{"performance-scope", "Discover and plan benchmark batches"},
		{"performance-samples", "Compile benchmark binaries"},
	} {
		t.Run(stage.job, func(t *testing.T) {
			fixture := newQualityFixture(t)
			stubDiscoveryPlanner(t, fixture, "")
			for _, revision := range []string{"base", "head"} {
				fixture.write(t, ".tmp/"+revision+"/go.mod", "")
			}
			fixture.write(t, "bin/mkdir", "#!/bin/sh\nexec /bin/mkdir \"$@\"\n")
			fixture.write(t, "bin/cmp", "#!/bin/sh\nexec /usr/bin/cmp \"$@\"\n")
			fixture.write(t, ".tmp/plan/benchmark-compile-profile.txt", "profile-v1\n")
			fixture.write(t, "scripts/setup-modules.sh", "#!/bin/sh\nexit 0\n")
			fixture.write(t, ".tmp/benchmark-packages.txt", "pkg/lux/pg\n")
			fixture.write(t, ".tmp/benchmark-batch.tsv", "pkg/lux/pg\tdefault\t^BenchmarkPendingMigrationFiles$\n")
			fixture.write(t, ".tmp/bin/benchrun", `#!/bin/sh
set -eu
if [ "$1" = performance-profile ]; then
    printf 'profile-v1\n'
    exit
fi
if [ "$1" = isolation-profile ]; then
    exit
fi
printf '%s %s\n' "$1" "$2" >> "$QUALITY_LOG"
if [ ! -d "$2/.tmp" ]; then
    printf 'missing benchmark scratch: %s/.tmp\n' "$2" >&2
    exit 1
fi
`)
			script := "export GITHUB_OUTPUT=.tmp/outputs RUN_ATTEMPT=1\n" + performanceStep(t, stage.job, stage.step)
			output, log, err := fixture.run(t, script)
			if err != nil {
				t.Fatalf("benchmark setup failed: %v\n%s", err, output)
			}
			for revision, action := range map[string]string{"base": "compile-performance-baseline", "head": "compile-performance"} {
				if !strings.Contains(log, action+" .tmp/"+revision+"\n") {
					t.Errorf("revision %s did not reach compilation:\n%s", revision, log)
				}
			}
			if stage.job == "performance-samples" {
				checkPerformanceCompileRejectsProfile(t, fixture, script)
			}
		})
	}
}

func TestPerformanceDiscoversBothCodegenProfiles(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Discover and plan benchmark batches")
	for _, broken := range []bool{false, true} {
		fixture := newQualityFixture(t)
		stubDiscoveryPlanner(t, fixture, "")
		fixture.write(t, "bin/mkdir", "#!/bin/sh\nexec /bin/mkdir \"$@\"\n")
		fixture.write(t, "bin/cat", "#!/bin/sh\nexec /bin/cat \"$@\"\n")
		fixture.write(t, ".tmp/benchmark-packages.txt", "pkg/codegen\n")
		row := "codegen-global-receiver\\t^BenchmarkGlobalReceiverName$\\n"
		if broken {
			row = "codegen-global-receiver\\n"
		}
		fixture.write(t, ".tmp/bin/benchrun", `#!/bin/sh
set -eu
printf 'benchrun %s\n' "$*" >> "$QUALITY_LOG"
case "$1" in
  isolation-profile) printf 'codegen-integer-literals\t^BenchmarkCompileDecimalIntegerLiterals$\n`+row+`' ;;
  run-performance)
    case "$*" in
      *"-test.list="*) printf 'BenchmarkGlobalReceiverName\n' ;;
    esac
    ;;
esac
`)
		output, log, err := fixture.run(t, "export GITHUB_OUTPUT=.tmp/outputs RUN_ATTEMPT=1\n"+script)
		if broken {
			if err == nil || strings.Contains(log, " pkg/codegen codegen-global-receiver\n") {
				t.Fatalf("malformed discovery row reached receiver validation: %v\n%s\n%s", err, output, log)
			}
			continue
		}
		if err != nil {
			t.Fatalf("two-profile discovery failed: %v\n%s\n%s", err, output, log)
		}
		for revision, command := range map[string]string{"base": "compile-performance-baseline", "head": "compile-performance"} {
			for _, profile := range []string{"codegen-integer-literals", "codegen-global-receiver"} {
				commandLine := "benchrun " + command + " .tmp/" + revision + " .tmp/bin/" + revision + " pkg/codegen " + profile + "\n"
				if strings.Count(log, commandLine) != 1 {
					t.Fatalf("missing independent %s discovery:\n%s", profile, log)
				}
			}
		}
		for _, profile := range []string{"codegen-integer-literals", "codegen-global-receiver"} {
			if strings.Count(log, "--verify-profile-inventory pkg/codegen "+profile+" ") != 2 {
				t.Fatalf("missing inventory validation for %s:\n%s", profile, log)
			}
		}
	}
}

func TestPerformancePlanOnlyAcceleratesPullRequests(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Discover and plan benchmark batches")
	for _, tc := range []struct {
		event, layout, flags, env string
		compare                   bool
	}{
		{"pull_request", "stock", "", "go1.27.4\nlinux\namd64", true},
		{"workflow_dispatch", "stock", "", "go1.27.4\nlinux\namd64", false},
		{"", "stock", "", "go1.27.4\nlinux\namd64", false},
		{"push", "stock", "", "go1.27.4\nlinux\namd64", false},
		{"pull_request", "align64", "", "go1.27.4\nlinux\namd64", false},
		{"pull_request", "stock", "-ldflags=-buildid=custom", "go1.27.4\nlinux\namd64", false},
		{"pull_request", "stock", "", "go1.27.4\nlinux\namd64\n-ldflags=-w", false},
		{"pull_request", "stock", "", "go1.27.4\nlinux\namd64\n\n\n1", false},
		{"pull_request", "stock", "", "go1.27.4\nlinux\narm64", false},
		{"pull_request", "stock", "", "go1.27.5\nlinux\namd64", false},
	} {
		fixture := newQualityFixture(t)
		stubDiscoveryPlanner(t, fixture, "")
		fixture.write(t, "bin/mkdir", "#!/bin/sh\nexec /bin/mkdir \"$@\"\n")
		fixture.write(t, "bin/cat", "#!/bin/sh\nexec /bin/cat \"$@\"\n")
		fixture.write(t, ".tmp/benchmark-packages.txt", "pkg/lux/rpc\n")
		fixture.tool(t, "go", "if [ \"$1\" = env ]; then printf '%s\\n' '"+tc.env+"'; fi", false)
		fixture.write(t, ".tmp/bin/benchrun", `#!/bin/sh
set -eu
case "$1" in
  compile*) printf 'inventory %s\n' "${GOFLAGS:-}" >> "$QUALITY_LOG" ;;
  isolation-profile) printf 'rpc-test\t^BenchmarkRead$\n' ;;
  *) test "${GOFLAGS:-}" = "$ORIGINAL_FLAGS" ;;
esac
`)
		env := fmt.Sprintf("export GITHUB_EVENT_NAME=%s LUXO_BENCHMARK_LAYOUT=%s GOFLAGS=%s ORIGINAL_FLAGS=%s GITHUB_OUTPUT=.tmp/outputs RUN_ATTEMPT=1\n", tc.event, tc.layout, tc.flags, tc.flags)
		output, log, err := fixture.run(t, env+script)
		if err != nil {
			t.Fatalf("planning %+v: %v\n%s", tc, err, output)
		}
		args, flags := "benchplan ", tc.flags
		if tc.event == "pull_request" {
			args += "--pr "
		}
		if tc.compare {
			args += "--compare-images "
		}
		if strings.Count(log, "inventory "+flags+"\n") != 6 || !strings.Contains(log, args+".tmp/benchmark-packages.txt .tmp/benchmark-inventory .tmp/benchmark-plan") {
			t.Errorf("planning %+v: unexpected calls\n%s", tc, log)
		}
	}
	if strings.Contains(script, "-buildid") || strings.Contains(performanceStep(t, "performance-samples", "Compile benchmark binaries"), "-buildid") {
		t.Error("timed samples changed link mode")
	}
}

func checkPerformanceCompileRejectsProfile(t *testing.T, fixture qualityFixture, script string) {
	t.Helper()
	const profile = ".tmp/plan/benchmark-compile-profile.txt"
	fixture.write(t, profile, "different-profile\n")
	for _, test := range []string{"stale", "missing"} {
		if test == "missing" {
			if err := os.Remove(filepath.Join(string(fixture), profile)); err != nil {
				t.Fatal(err)
			}
		}
		output, log, err := fixture.run(t, ": > \"$QUALITY_LOG\"\n"+script)
		if err == nil || strings.Contains(log, "compile-performance") || strings.Contains(log, "compile .tmp/") {
			t.Fatalf("%s profile reached benchmark compilation: err=%v log=%q\n%s", test, err, log, output)
		}
	}
}

// The workflow must compare the exact tree being tested to its actual main parent.
func TestPerformanceResolvesSyntheticMergeBaseline(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Resolve benchmark revisions")
	fixture := performanceGitFixture(t)
	for _, test := range []struct {
		name, checkout, eventBase, eventHead, tested string
		valid                                        bool
	}{
		{"stale-event-base", "merge", "event_base", "pr_head", "merge", true},
		{"current-event-base", "merge", "actual_base", "pr_head", "merge", true},
		{"unrelated-event-base", "merge", "pr_head", "pr_head", "merge", false},
		{"wrong-pr-head", "merge", "event_base", "actual_base", "merge", false},
		{"wrong-tested-sha", "merge", "event_base", "pr_head", "actual_base", false},
		{"nonmerge-checkout", "actual_base", "event_base", "pr_head", "actual_base", false},
		{"octopus-checkout", "octopus", "event_base", "pr_head", "octopus", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := performanceReadGitGraph + fmt.Sprintf(
				"git update-ref --no-deref HEAD \"$%s\"\nexport EVENT_BASE_SHA=\"$%s\" EVENT_HEAD_SHA=\"$%s\" TESTED_SHA=\"$%s\"\n",
				test.checkout, test.eventBase, test.eventHead, test.tested,
			)
			suffix := ""
			if test.valid {
				suffix = "\ngrep -Fxq \"base_sha=$actual_base\" \"$GITHUB_OUTPUT\"\n" +
					"grep -Fxq \"tested_sha=$merge\" \"$GITHUB_OUTPUT\"\n" +
					"cmp \"$GITHUB_OUTPUT\" .tmp/benchmark-revisions.txt\n"
			}
			output, _, err := fixture.run(t, prefix+script+suffix)
			if (err == nil) != test.valid {
				t.Fatalf("valid=%v err=%v\n%s", test.valid, err, output)
			}
			if !test.valid {
				if got := readQualityFile(t, filepath.Join(string(fixture), "github-output")); got != "" {
					t.Fatalf("published revisions after rejecting checkout: %q", got)
				}
			}
		})
	}
}

func TestPerformanceResolvesQualificationBaseline(t *testing.T) {
	script := performanceStep(t, "performance-scope", "Resolve benchmark revisions")
	for _, tc := range []struct {
		name, baseline, tested, scope string
		valid                         bool
	}{
		{"full", "$actual_base", "$merge", "full", true},
		{"affected", "$actual_base", "$merge", "affected", true},
		{"invalid-baseline", "main", "$merge", "full", false},
		{"non-ancestor", "$octopus", "$merge", "full", false},
		{"same-commit", "$merge", "$merge", "full", false},
		{"wrong-tested-checkout", "$actual_base", "$pr_head", "full", false},
		{"invalid-scope", "$actual_base", "$merge", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := performanceGitFixture(t)
			prefix := performanceReadGitGraph + fmt.Sprintf(
				"git update-ref --no-deref HEAD \"$merge\"\nexport GITHUB_EVENT_NAME=workflow_dispatch QUALIFICATION_BASE_SHA=\"%s\" TESTED_SHA=\"%s\" PERFORMANCE_SCOPE=%s\n",
				tc.baseline, tc.tested, tc.scope,
			)
			suffix := "\ngrep -Fxq \"base_sha=$actual_base\" \"$GITHUB_OUTPUT\"\ngrep -Fxq \"tested_sha=$merge\" \"$GITHUB_OUTPUT\"\n"
			output, _, err := fixture.run(t, prefix+script+suffix)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v\n%s", tc.valid, err, output)
			}
			if !tc.valid && readQualityFile(t, filepath.Join(string(fixture), "github-output")) != "" {
				t.Fatal("invalid qualification published a revision")
			}
		})
	}
}

func TestPerformanceQualificationChecksSameBinaryControl(t *testing.T) {
	script := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	for _, failure := range []string{"control-reversed", "", "control"} {
		fixture := samplingFixture(t, true)
		output, log, err := fixture.run(t, samplingPrefix(fixture, failure)+"export PERFORMANCE_MODE=qualification\n"+script)
		if (err != nil) != (failure != "") {
			t.Fatalf("control=%q err=%v\n%s", failure, err, output)
		}
		if strings.Count(log, "base -test.run=^$ -test.bench=^BenchmarkB$") != 30 ||
			strings.Count(log, "head -test.run=^$ -test.bench=^BenchmarkB$") != 10 {
			t.Fatalf("qualification must compare the baseline with itself using 10 pairs\n%s", log)
		}
		if !strings.Contains(log, "base=.tmp/benchmark-control-base.txt head=.tmp/benchmark-control-head.txt") ||
			!strings.Contains(log, "base=.tmp/benchmark-control-head.txt head=.tmp/benchmark-control-base.txt") ||
			!strings.Contains(log, "./scripts/benchgate .tmp/benchstat-control.csv") ||
			!strings.Contains(log, "./scripts/benchgate .tmp/benchstat-control-reversed.csv") {
			t.Fatalf("qualification must score both directions of the same measurements\n%s", log)
		}
	}
}

func TestPerformanceRunnersBuildToolsOnce(t *testing.T) {
	compile := performanceStep(t, "performance-samples", "Compile benchmark binaries")
	samples := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	gate := performanceStep(t, "performance-samples", "Enforce performance baseline")
	if strings.Count(compile, "GOWORK=off go build -o .tmp/bin/ ./scripts/benchrun ./scripts/benchplan ./scripts/benchgate") != 1 ||
		strings.Contains(compile+samples+gate, "go run ./scripts/bench") {
		t.Fatal("build the performance tools once per runner and use the same executables throughout")
	}
}

func TestPerformancePRScreeningRunsRealPlanner(t *testing.T) {
	sample := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	builder := newQualityFixture(t)
	planner := filepath.Join(string(builder), "bin/benchplan")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", planner, "./benchplan")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build benchplan: %v\n%s", err, out)
	}
	for _, invalid := range []bool{false, true} {
		f := samplingFixture(t, true)
		f.write(t, ".tmp/bin/benchplan", "#!/bin/sh\nexec "+shellQualityQuote(planner)+" \"$@\"\n")
		const keys = `[{"Package":"pkg/a","Name":"BenchmarkA-2"},{"Package":"pkg/a","Name":"BenchmarkB-2"}]`
		f.write(t, ".tmp/benchmark-expected.json", `{"Base":`+keys+`,"Head":`+keys+`}`)
		f.write(t, ".tmp/benchmark-batch.tsv", "pkg/a\tdefault\t^(BenchmarkA|BenchmarkB)$\n")
		for _, rev := range []string{"base", "head"} {
			f.write(t, ".tmp/bin/"+rev+"/pkg-a.test", "#!/bin/sh\nrevision="+rev+"\n"+prScreeningEvidence)
		}
		prefix := samplingPrefix(f, "") + fmt.Sprintf("export GITHUB_EVENT_NAME=pull_request PERFORMANCE_MODE=advisory INVALID=%t\n", invalid)
		output, log, err := f.run(t, prefix+sample)
		if invalid {
			if err == nil || strings.Contains(log, "benchstat") || !strings.Contains(output, "unexpected PR measurement count in pair 1") {
				t.Fatalf("invalid PR evidence was not rejected: %v\n%s", err, output)
			}
			continue
		}
		if err != nil {
			t.Fatalf("PR screening failed: %v\n%s", err, output)
		}
		tmp := filepath.Join(string(f), ".tmp")
		for _, rev := range []string{"base", "head"} {
			raw := readQualityFile(t, filepath.Join(tmp, "benchmark-raw-primary-"+rev+".txt"))
			full := readQualityFile(t, filepath.Join(tmp, "benchmark-primary-"+rev+".txt"))
			confirm := readQualityFile(t, filepath.Join(tmp, "benchmark-confirmation-"+rev+".txt"))
			if strings.Count(raw, "BenchmarkA-2") != 6 || strings.Count(raw, "BenchmarkB-2") != 10 ||
				strings.Contains(full, "BenchmarkA-2") || strings.Count(full, "BenchmarkB-2") != 10 ||
				strings.Count(confirm, "BenchmarkB-2") != 10 || strings.Contains(confirm, "BenchmarkA-2") {
				t.Fatalf("bad sample counts in %s\n%s\n%s\n%s", rev, raw, full, confirm)
			}
		}
		if !strings.Contains(readQualityFile(t, filepath.Join(tmp, "benchmark-pr-summary.txt")), "8 measurements avoided") {
			t.Fatal("missing PR proof summary")
		}
	}
}

const prScreeningEvidence = `set -eu
printf 'goos: linux\ngoarch: amd64\npkg: github.com/light-speak/luxo/pkg/a\ncpu: CI\n'
case "$*" in
  *'-test.bench=^(BenchmarkA|BenchmarkB)$'*)
    if [ "$INVALID" != true ]; then printf 'BenchmarkA-2 200 12 ns/op 0 B/op 0 allocs/op\n'; fi ;;
  *'-test.bench=^BenchmarkB$'*) ;;
  *) exit 42 ;;
esac
bytes=0
if [ "$revision" = head ]; then bytes=80; fi
printf 'BenchmarkB-2 2 5 ns/op %d B/op 0 allocs/op\nPASS\n' "$bytes"
`

func TestSharedPerformanceUsesAdvisoryTimingInSelectionAndGate(t *testing.T) {
	sample := performanceStep(t, "performance-samples", "Run adaptive interleaved benchmark samples")
	gate := performanceStep(t, "performance-samples", "Enforce performance baseline")
	for _, confirmation := range []bool{false, true} {
		fixture := samplingFixture(t, confirmation)
		output, log, err := fixture.run(t, samplingPrefix(fixture, "")+"export PERFORMANCE_MODE=advisory\n"+sample+"\n"+gate)
		if err != nil {
			t.Fatalf("advisory with confirmation=%v: %v\n%s", confirmation, err, output)
		}
		if !strings.Contains(log, "--confirmation-targets --advisory-timing .tmp/benchstat-primary.csv") ||
			!strings.Contains(log, "--base-sha expected-main --advisory-timing") {
			t.Fatalf("both shared phases must select advisory timing\n%s", log)
		}
		if strings.Contains(log, "benchmark-control") {
			t.Fatal("only a strict qualification should run same-binary controls")
		}
	}
}

const performanceGitGraph = `set -euo pipefail
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid
git init -q
empty=$(git mktree </dev/null)
event_base=$(git commit-tree "$empty" -m "event base")
actual_base=$(git commit-tree "$empty" -p "$event_base" -m "advanced base")
pr_head=$(git commit-tree "$empty" -p "$event_base" -m "PR head")
extra=$(git commit-tree "$empty" -p "$event_base" -m "additional parent")
payload=$(printf 'synthetic tree\n' | git hash-object -w --stdin)
merged_tree=$(printf '100644 blob %s\tmerge-source.txt\n' "$payload" | git mktree)
merge=$(git commit-tree "$merged_tree" -p "$actual_base" -p "$pr_head" -m "synthetic merge")
octopus=$(git commit-tree "$empty" -p "$actual_base" -p "$pr_head" -p "$extra" -m "octopus merge")
printf 'event_base=%s\nactual_base=%s\npr_head=%s\nmerge=%s\noctopus=%s\n' \
    "$event_base" "$actual_base" "$pr_head" "$merge" "$octopus" > .git/benchmark-fixture-shas
`

const performanceReadGitGraph = `set -euo pipefail
source .git/benchmark-fixture-shas
export GITHUB_OUTPUT="$PWD/github-output"
: > "$GITHUB_OUTPUT"
`

func TestPerformanceRoutesResolvedRevisions(t *testing.T) {
	workflow := readQualityWorkflow(t)
	scope, samples := workflow.Jobs["performance-scope"], workflow.Jobs["performance-samples"]
	const base = "${{ needs.performance-scope.outputs.base_sha }}"
	const tested = "${{ needs.performance-scope.outputs.tested_sha }}"
	for _, name := range []string{"base_sha", "tested_sha"} {
		want := "${{ steps.benchmark_revisions.outputs." + name + " }}"
		if scope.Outputs[name] != want {
			t.Errorf("scope output %s = %q, want %q", name, scope.Outputs[name], want)
		}
	}
	for _, step := range scope.Steps {
		switch step.Name {
		case "Check out benchmark baseline":
			if step.With["ref"] != "${{ steps.benchmark_revisions.outputs.base_sha }}" {
				t.Errorf("scope baseline still uses %q", step.With["ref"])
			}
		case "Select affected benchmark packages":
			if step.Env["BASE_SHA"] != "${{ steps.benchmark_revisions.outputs.base_sha }}" {
				t.Errorf("scope diff still uses %q", step.Env["BASE_SHA"])
			}
		}
	}
	if len(samples.Steps) < 2 || samples.Steps[0].With["ref"] != tested ||
		samples.Steps[1].With["ref"] != base || samples.Steps[1].With["path"] != ".tmp/base" {
		t.Fatal("sampling must check out the scope job's tested merge and actual baseline")
	}
	for _, step := range samples.Steps {
		switch step.Name {
		case "Load benchmark batch":
			if step.Env["BASE_SHA"] != base || step.Env["TESTED_SHA"] != tested {
				t.Error("sample archive and plan must be bound to the same revisions")
			}
		case "Enforce performance baseline":
			if step.Env["BASE_SHA"] != base {
				t.Errorf("approvals still use %q", step.Env["BASE_SHA"])
			}
		}
	}
}

func performanceGitFixture(t *testing.T) qualityFixture {
	t.Helper()
	fixture := newQualityFixture(t)
	for _, tool := range []string{"git", "mkdir", "cat", "grep", "cmp", "cp", "tar", "mktemp", "mv", "rm", "sed"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		fixture.write(t, "bin/"+tool, "#!/bin/sh\nexec "+shellQualityQuote(path)+" \"$@\"\n")
	}
	if output, _, err := fixture.run(t, performanceGitGraph); err != nil {
		t.Fatalf("prepare fixture Git history: %v\n%s", err, output)
	}
	return fixture
}

func TestPerformanceSamplesRejectMismatchedRevisions(t *testing.T) {
	script := performanceStep(t, "performance-samples", "Load benchmark batch")
	fixture := performanceGitFixture(t)
	prepare := performanceReadGitGraph + "git update-ref --no-deref HEAD \"$merge\"\ngit clone -q --no-checkout . .tmp/base\n"
	if output, _, err := fixture.run(t, prepare); err != nil {
		t.Fatalf("prepare sample checkout: %v\n%s", err, output)
	}
	fixture.tool(t, "gh", `set -eu
test "$#" = 7
test "$1 $2 $3 $4 $5 $6" = "run download fixture-run --name fixture-plan --dir"
destination=$7
mkdir -p "$destination/benchmark-plan"
printf 'base_sha=%s\ntested_sha=%s\n' "$RECEIPT_BASE" "$TESTED_SHA" > "$destination/benchmark-revisions.txt"
printf 'fixture batch\n' > "$destination/benchmark-plan/shard-01.tsv"
printf 'fixture expectations\n' > "$destination/benchmark-plan/shard-01.json"
`, false)
	for _, test := range []struct {
		name, checkedBase, event, receiptBase string
		load                                  bool
		valid                                 bool
	}{
		{"stale-checkout", "event_base", "merge", "actual_base", false, false},
		{"wrong-event-commit", "actual_base", "pr_head", "actual_base", false, false},
		{"stale-plan", "actual_base", "merge", "event_base", true, false},
		{"exact", "actual_base", "merge", "actual_base", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := performanceReadGitGraph + fmt.Sprintf(
				": > \"$QUALITY_LOG\"\ngit -C .tmp/base update-ref --no-deref HEAD \"$%s\"\n"+
					"export RUN_ID=fixture-run PLAN_ARTIFACT=fixture-plan SHARD=01 BASE_SHA=\"$actual_base\" "+
					"TESTED_SHA=\"$merge\" GITHUB_SHA=\"$%s\" RECEIPT_BASE=\"$%s\"\n",
				test.checkedBase, test.event, test.receiptBase,
			)
			output, log, err := fixture.run(t, prefix+script)
			if (err == nil) != test.valid || strings.Contains(log, "gh run download") != test.load {
				t.Fatalf("valid=%v fetch=%v err=%v\n%s\n%s", test.valid, test.load, err, output, log)
			}
			source := filepath.Join(string(fixture), ".tmp", "head", "merge-source.txt")
			if test.valid {
				if got := readQualityFile(t, source); got != "synthetic tree\n" {
					t.Fatalf("sample archive = %q, want the tested merge's source", got)
				}
			} else if _, err := os.Stat(source); !os.IsNotExist(err) {
				t.Fatalf("sample extraction after rejecting revisions: %v", err)
			}
		})
	}
}

func TestPerformancePlanDownloadTransientErrors(t *testing.T) {
	script := performanceStep(t, "performance-samples", "Load benchmark batch")
	const egress = "error downloading benchmark-plan-1: HTTP 503: 503 Egress is over the account limit. (https://fixture.invalid/plan.zip?sig=fixture-secret)"
	for _, sample := range []struct {
		name, message         string
		failures, calls, code int
	}{
		{"egress succeeds", egress, 1, 2, 0},
		{"egress exhausted", egress, 4, 3, 43},
		{"network reset", "error downloading benchmark-plan-1: read: connection reset by peer", 1, 2, 0},
		{"missing", "error downloading benchmark-plan-1: HTTP 404: not found", 4, 1, 43},
		{"conflict", "error downloading benchmark-plan-1: HTTP 409: i/o timeout", 4, 1, 43},
		{"auth", "error downloading benchmark-plan-1: HTTP 401: authentication failed", 4, 1, 43},
		{"forbidden", "error downloading benchmark-plan-1: HTTP 403: denied", 4, 1, 43},
		{"other", "error finding any artifacts to download", 4, 1, 43},
	} {
		t.Run(sample.name, func(t *testing.T) {
			fixture := performanceGitFixture(t)
			fixture.tool(t, "sleep", "", false)
			fixture.tool(t, "gh", `set -eu
test "$#" = 7
test "$1 $2 $3 $4 $5 $6" = "run download fixture-run --name benchmark-plan-1 --dir"
destination=$7
calls=0
if test -f gh-attempts; then IFS= read -r calls < gh-attempts; fi
calls=$((calls + 1))
printf '%s\n' "$calls" > gh-attempts
mkdir -p "$destination/benchmark-plan"
if test "$calls" -le "$FIXTURE_FAILURES"; then
    printf 'incomplete download\n' > "$destination/partial"
    printf '%s\n' "$FIXTURE_NETWORK_ERROR" >&2
    exit 43
fi
printf 'base_sha=%s\ntested_sha=%s\n' "$BASE_SHA" "$TESTED_SHA" > "$destination/benchmark-revisions.txt"
printf 'fixture batch\n' > "$destination/benchmark-plan/shard-02.tsv"
printf 'fixture expectations\n' > "$destination/benchmark-plan/shard-02.json"
`, false)
			prepare := performanceReadGitGraph + `
git update-ref --no-deref HEAD "$merge"
git clone -q --no-checkout . .tmp/base
git -C .tmp/base update-ref --no-deref HEAD "$actual_base"
export RUN_ID=fixture-run PLAN_ARTIFACT=benchmark-plan-1 SHARD=02
export BASE_SHA="$actual_base" TESTED_SHA="$merge" GITHUB_SHA="$merge"
` + fmt.Sprintf("export FIXTURE_FAILURES=%d FIXTURE_NETWORK_ERROR=%s\n", sample.failures, shellQualityQuote(sample.message))
			output, log, err := fixture.run(t, prepare+script)
			code := 0
			if err != nil {
				failure, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				code = failure.ExitCode()
			}
			if code != sample.code || strings.Count(log, "gh run download ") != sample.calls || strings.Count(log, "sleep ") != sample.calls-1 {
				t.Fatalf("exit=%d want=%d, downloads want=%d\n%s\n%s", code, sample.code, sample.calls, output, log)
			}
			if strings.Contains(output, "fixture-secret") || !strings.Contains(output, strings.Split(sample.message, " (")[0]) {
				t.Fatalf("lost error reason or exposed download URL: %q", output)
			}
			assertPerformancePlanDownloadFiles(t, fixture, sample.code == 0)
		})
	}
}

func assertPerformancePlanDownloadFiles(t *testing.T, fixture qualityFixture, published bool) {
	t.Helper()
	tmp := filepath.Join(string(fixture), ".tmp")
	if leftovers, err := filepath.Glob(filepath.Join(tmp, "benchmark-plan-download.*")); err != nil || len(leftovers) != 0 {
		t.Fatalf("download staging left files: %v %v", leftovers, err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "plan", "partial")); !os.IsNotExist(err) {
		t.Fatalf("published a file from a partial download: %v", err)
	}
	source := filepath.Join(tmp, "head", "merge-source.txt")
	if published {
		if got := readQualityFile(t, source); got != "synthetic tree\n" {
			t.Fatalf("sample archive = %q", got)
		}
		if got := readQualityFile(t, filepath.Join(tmp, "benchmark-expected.json")); got != "fixture expectations\n" {
			t.Fatalf("selected plan expectation = %q", got)
		}
	} else {
		if _, err := os.Stat(filepath.Join(tmp, "plan")); !os.IsNotExist(err) {
			t.Fatalf("published a failed download: %v", err)
		}
		if _, err := os.Stat(source); !os.IsNotExist(err) {
			t.Fatalf("extracted source after failed plan download: %v", err)
		}
	}
}
