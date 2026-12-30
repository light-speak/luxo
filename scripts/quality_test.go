package scripts_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

type qualityEntry struct {
	name, script string
}

const (
	swiftNativeCIJob  = "sdk-swift-native"
	swiftNativeScript = "bash scripts/verify-swift-native.sh"
	swiftVersionReady = "${{ !cancelled() && steps.swift-version.outcome == 'success' }}"
	swiftGoReady      = "${{ !cancelled() && steps.swift-go.outcome == 'success' }}"
	swiftModulesReady = "${{ !cancelled() && steps.swift-modules.outcome == 'success' }}"
)

type qualityWorkflow struct {
	Concurrency struct {
		Group  string
		Cancel string `yaml:"cancel-in-progress"`
	}
	On   map[string]yaml.Node
	Jobs map[string]struct {
		If              string
		Needs           yaml.Node
		TimeoutMinutes  int    `yaml:"timeout-minutes"`
		RunsOn          string `yaml:"runs-on"`
		ContinueOnError bool   `yaml:"continue-on-error"`
		Env             map[string]string
		Outputs         map[string]string
		Permissions     map[string]string
		Services        map[string]struct{ Image, Options string }
		Strategy        struct {
			FailFast    *bool `yaml:"fail-fast"`
			MaxParallel int   `yaml:"max-parallel"`
			Matrix      struct{ Dart, Lane, Shard []string }
		}
		Steps []struct {
			Name, Run, Uses, If, ID string
			WorkingDirectory        string `yaml:"working-directory"`
			With, Env               map[string]string
			ContinueOnError         bool `yaml:"continue-on-error"`
		}
	}
}

func TestCIRequiresEncryptedColumnConversion(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["go-coverage"]
	const dsn = "postgres://postgres:postgres@127.0.0.1:5432/luxo_encrypt_convert?sslmode=disable"
	if job.Env["LUXO_ENCRYPT_TEST_DATABASE_URL"] != dsn || job.Services["postgres"].Image == "" {
		t.Fatal("conversion tests need the dedicated loopback database on the test job's PostgreSQL service")
	}
	prepare, cli, adapter := -1, -1, -1
	for i, step := range job.Steps {
		switch step.Name {
		case "Create the field conversion test database":
			if step.If != "" || step.ContinueOnError ||
				step.Env["PG_SERVICE"] != "${{ job.services.postgres.id }}" ||
				strings.TrimSpace(step.Run) != `docker exec "$PG_SERVICE" createdb -U postgres luxo_encrypt_convert` {
				t.Fatal("create the conversion database inside the isolated service before running the tests")
			}
			prepare = i
		case "Run CLI module tests":
			cli = i
		case "Verify independent adapters against this core revision":
			adapter = i
		}
	}
	if prepare < 0 || cli <= prepare || adapter <= cli {
		t.Fatalf("conversion tests must run sequentially, got setup=%d CLI=%d adapter=%d", prepare, cli, adapter)
	}
}

func TestStorageCIRequiresRealS3(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["go-coverage"]
	for key, value := range map[string]string{
		"STORAGE_ENDPOINT": "127.0.0.1:9000", "STORAGE_REGION": "us-east-1",
		"STORAGE_ACCESS_KEY": "luxo-ci-storage", "STORAGE_SECRET_KEY": "luxo-ci-storage-secret",
		"STORAGE_BUCKET": "luxo-ci-storage", "STORAGE_USE_SSL": "false",
	} {
		if job.Env[key] != value {
			t.Errorf("S3 CI environment %s = %q, want %q", key, job.Env[key], value)
		}
	}
	start, tests, stop := -1, -1, -1
	for i, step := range job.Steps {
		switch step.Name {
		case "Start MinIO and verify readiness":
			start = i
			for _, required := range []string{
				"luxo-ci-minio:7aac2a2c5b7c882e68c1ce017d8256be2feea27f",
				"127.0.0.1:9000:9000", "--tmpfs /data:", "MINIO_ROOT_USER=$STORAGE_ACCESS_KEY",
				"MINIO_ROOT_PASSWORD=$STORAGE_SECRET_KEY", "http://$STORAGE_ENDPOINT/minio/health/ready",
				"--fail", "--max-time 5",
			} {
				if !strings.Contains(step.Run, required) {
					t.Errorf("S3 CI startup lost %q", required)
				}
			}
			if step.ContinueOnError {
				t.Error("S3 startup failure must block tests")
			}
		case "Run tests with coverage":
			tests = i
		case "Stop MinIO test container":
			stop = i
			if step.If != "always()" || !strings.Contains(step.Run, "docker rm --force luxo-ci-minio") {
				t.Error("S3 cleanup must run even after test failure")
			}
		}
	}
	if start < 0 || tests <= start || stop <= tests {
		t.Fatalf("S3 lifecycle order invalid: start=%d tests=%d stop=%d", start, tests, stop)
	}
}

func TestStorageCIBuildsPinnedOfficialSource(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["go-coverage"]
	checkout, build, start := -1, -1, -1
	for i, step := range job.Steps {
		switch step.Name {
		case "Checkout pinned MinIO source":
			checkout = i
			if step.With["repository"] != "minio/minio" || step.With["ref"] != "7aac2a2c5b7c882e68c1ce017d8256be2feea27f" || step.With["persist-credentials"] != "false" {
				t.Fatal("MinIO source must be pinned without credentials")
			}
		case "Build pinned MinIO test image":
			build = i
			for _, required := range []string{"set -euo pipefail", "GOWORK=off CGO_ENABLED=0 go build -mod=readonly", "FROM scratch", "docker build --tag luxo-ci-minio:7aac2a2c5b7c882e68c1ce017d8256be2feea27f"} {
				if !strings.Contains(step.Run, required) {
					t.Errorf("missing MinIO build constraint %q", required)
				}
			}
			if step.ContinueOnError {
				t.Error("MinIO build errors must block tests")
			}
		case "Start MinIO and verify readiness":
			start = i
		}
	}
	if checkout < 0 || build <= checkout || start <= build {
		t.Fatalf("invalid MinIO source lifecycle: %d %d %d", checkout, build, start)
	}
}

func TestStorageCIStartupPropagatesFailures(t *testing.T) {
	var startup string
	for _, step := range readQualityWorkflow(t).Jobs["go-coverage"].Steps {
		if step.Name == "Start MinIO and verify readiness" {
			startup = step.Run
		}
	}
	if startup == "" {
		t.Fatal("missing S3 startup command")
	}
	for _, failure := range []string{"none", "docker", "curl"} {
		t.Run(failure, func(t *testing.T) {
			fixture := newQualityFixture(t)
			for _, tool := range []string{"docker", "curl"} {
				body := ""
				if tool == failure {
					body = "exit 42"
				}
				fixture.tool(t, tool, body, false)
			}
			output, log, err := fixture.run(t, "export STORAGE_ACCESS_KEY=key STORAGE_SECRET_KEY=secret STORAGE_ENDPOINT=127.0.0.1:9000\n"+startup)
			if (err != nil) != (failure != "none") {
				t.Fatalf("failure=%s err=%v output=%s log=%s", failure, err, output, log)
			}
			if failure == "docker" && strings.Contains(log, "curl ") {
				t.Fatal("startup continued after container failure")
			}
			if failure != "docker" && !strings.Contains(log, "curl ") {
				t.Fatal("startup did not probe S3 readiness")
			}
		})
	}
}

func readQualityWorkflow(t *testing.T) qualityWorkflow {
	t.Helper()
	return readQualityWorkflowFile(t, "test.yml")
}

func readSwiftNativeWorkflow(t *testing.T) qualityWorkflow {
	t.Helper()
	return readQualityWorkflowFile(t, "swift-native.yml")
}

func readQualityWorkflowFile(t *testing.T, filename string) qualityWorkflow {
	t.Helper()
	var workflow qualityWorkflow
	if err := yaml.Unmarshal([]byte(readQualityFile(t, "../.github/workflows/"+filename)), &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow
}

func TestCodegenCoverageRunsInParallelWithTheGoSuite(t *testing.T) {
	workflow := readQualityWorkflow(t)
	core, codegen, combined := workflow.Jobs["go-coverage"], workflow.Jobs["codegen-coverage"], workflow.Jobs["test"]
	var dependencies []string
	if err := combined.Needs.Decode(&dependencies); err != nil ||
		!slices.Equal(dependencies, []string{"pr-test-scope", "go-coverage", "codegen-coverage", "external-go-consumer"}) ||
		combined.If != core.If || combined.ContinueOnError {
		t.Fatalf("test must require both coverage jobs and Go interop: %v (%v)", dependencies, err)
	}
	if core.Needs.Value != "pr-test-scope" || codegen.Needs.Value != "pr-test-scope" ||
		core.If == "" || codegen.If != core.If || codegen.RunsOn != "ubuntu-latest" {
		t.Fatal("both coverage jobs must be eligible to start in parallel")
	}
	for _, key := range []string{"DATABASE_HOST", "DATABASE_PORT", "DATABASE_USER", "DATABASE_PASSWORD",
		"DATABASE_PREFIX", "DATABASE_SSL", "LUXO_TEST_DATABASE_URL", "NATS_URL"} {
		if codegen.Env[key] == "" || codegen.Env[key] != core.Env[key] {
			t.Errorf("codegen coverage lost the integration environment %s", key)
		}
	}
	if postgres := codegen.Services["postgres"]; postgres.Image == "" || postgres.Options == "" || postgres != core.Services["postgres"] {
		t.Fatal("codegen coverage requires the same healthy PostgreSQL service as core coverage")
	}
	start := performanceStep(t, "codegen-coverage", "Start NATS with JetStream and verify readiness")
	if start != performanceStep(t, "go-coverage", "Start NATS with JetStream and verify readiness") ||
		!strings.Contains(start, "-js -m 8222") || !strings.Contains(start, "/jsz") {
		t.Fatal("codegen coverage requires the ready JetStream service")
	}
	coverage := performanceStep(t, "go-coverage", "Run tests with coverage")
	cli := performanceStep(t, "go-coverage", "Run CLI module tests")
	part := performanceStep(t, "go-coverage", "Run code generator tests with coverage")
	generator := performanceStep(t, "codegen-coverage", "Run code generator tests with coverage")
	fixture := newQualityFixture(t)
	fixture.tool(t, "bash", "", false)
	fixture.tool(t, "go", `
case "$*" in
  "list ./pkg/codegen") printf '%s\n' example/pkg/codegen ;;
  "list ./pkg/... ./cmd/... ./scripts/... ./internal/...") printf '%s\n' example/pkg/codegen example/pkg/parser example/cmd/tool example/scripts example/internal/helper ;;
esac`, false)
	output, log, err := fixture.run(t, coverage+"\n"+cli+"\n"+part+"\n"+generator)
	if err != nil {
		t.Fatalf("coverage steps failed: %v\n%s", err, output)
	}
	for _, want := range []string{
		"go test -v -coverprofile=coverage.out -timeout=180s -count=1 example/pkg/parser example/cmd/tool example/scripts example/internal/helper\n",
		"bash scripts/test-codegen-shard.sh 0 3 --manifest codegen-manifest.json -v -coverprofile=codegen-coverage.out -timeout=75m\n",
		"bash scripts/test-codegen-shard.sh 0 3 --complement --manifest codegen-manifest.json -v -coverprofile=codegen-coverage.out -timeout=75m\n",
		"go test ./cmd/luxo/... -v -timeout=5m -count=1\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q in:\n%s", want, log)
		}
	}
}

func TestCICoverageRestoresOnlySuccessfulProducerArtifacts(t *testing.T) {
	workflow := readQualityWorkflow(t)
	for _, name := range []string{"go-coverage", "codegen-coverage"} {
		job := workflow.Jobs[name]
		artifactName := "${{ format('" + name + "-{0}', github.run_attempt) }}"
		if job.Outputs["artifact"] != artifactName {
			t.Fatalf("%s must report its own attempt's artifact", name)
		}
		found := false
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/upload-artifact@") {
				found = step.If == "" && !step.ContinueOnError && step.With["name"] == artifactName &&
					step.With["if-no-files-found"] == "error" && step.With["retention-days"] == "3" &&
					strings.Contains(step.With["path"], "codegen-manifest.json") &&
					strings.Contains(step.With["path"], "codegen-coverage.out")
			}
		}
		if !found {
			t.Fatalf("%s must upload its own profile only after success", name)
		}
	}
	restore := performanceStep(t, "test", "Restore and combine coverage from both jobs")
	for _, step := range workflow.Jobs["test"].Steps {
		if step.Run != restore {
			continue
		}
		for key, value := range map[string]string{
			"CONSUMER_RESULT": "needs.external-go-consumer.result",
			"CORE_RESULT":     "needs.go-coverage.result", "CODEGEN_RESULT": "needs.codegen-coverage.result",
			"CORE_ARTIFACT": "needs.go-coverage.outputs.artifact", "CODEGEN_ARTIFACT": "needs.codegen-coverage.outputs.artifact",
		} {
			if step.Env[key] != "${{ "+value+" }}" {
				t.Errorf("coverage restore %s must come from the direct dependency", key)
			}
		}
	}
	for _, tc := range []struct{ name, override string }{
		{"successful producer from first attempt", ""},
		{"failed producer", "export CODEGEN_RESULT=failure"},
		{"failed interop", "export CONSUMER_RESULT=failure"},
		{"skipped interop", "export CONSUMER_RESULT=skipped"},
		{"missing artifact output", "export CORE_ARTIFACT="},
		{"wrong run", "export GITHUB_RUN_ID=41"},
		{"missing adapter profile", "export FIXTURE=missing"},
		{"empty codegen profile", "export FIXTURE=empty"},
		{"wrong coverage mode", "export FIXTURE=mode"},
		{"missing manifest", "export FIXTURE=absent"},
		{"different test lists", "export FIXTURE=inventory"},
		{"different selection", "export FIXTURE=omitted"},
		{"overlapping shards", "export FIXTURE=duplicate"},
		{"different source blocks", "export FIXTURE=blocks"},
		{"incomplete profile", "export FIXTURE=truncated"},
		{"invalid hit", "export FIXTURE=hit"},
		{"malformed block", "export FIXTURE=malformed"},
		{"duplicate block", "export FIXTURE=ambiguous"},
		{"non-file profile", "export FIXTURE=symlink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newQualityFixture(t)
			fixture.tool(t, "gh", fakeCoverageArtifactDownload, false)
			fixture.write(t, "scripts/merge_codegen_coverage.py", readQualityFile(t, "merge_codegen_coverage.py"))
			output, log, err := fixture.run(t, `
export PATH="$PATH:/usr/bin:/bin" RUNNER_TEMP="$PWD" GITHUB_RUN_ID=42 GITHUB_RUN_ATTEMPT=2
export CORE_RESULT=success CODEGEN_RESULT=success CONSUMER_RESULT=success CORE_ARTIFACT=go-coverage-1 CODEGEN_ARTIFACT=codegen-coverage-2
`+tc.override+"\n"+restore)
			if (err == nil) != (tc.override == "") {
				t.Fatalf("coverage restore = %v\n%s\n%s", err, output, log)
			}
			if err == nil {
				profile := readQualityFile(t, filepath.Join(string(fixture), "coverage.out"))
				if profile != "mode: set\nparser.go:1.1,2.1 1 1\ncodegen.go:1.1,2.1 1 1\ncodegen.go:3.1,4.1 2 1\ncodegen.go:5.1,5.2 1 0\n" {
					t.Errorf("combined profile lost coverage or duplicated its header:\n%s", profile)
				}
			}
		})
	}
}

const fakeCoverageArtifactDownload = `
[ "$1 $2 $3 $4 $6" = 'run download 42 --name --dir' ] || exit 9
mkdir -p "$7/.tmp"
case "$5" in
  go-coverage-1)
    printf 'mode: set\nparser.go:1.1,2.1 1 1\n' > "$7/coverage.out"
    for file in .tmp/decimal-386-coverage.out s3-coverage.out redis-coverage.out nats-coverage.out pg-coverage.out; do
      printf 'mode: set\nfixture.go:1.1,2.1 1 1\n' > "$7/$file"
    done
    if [ "$FIXTURE" = missing ]; then rm "$7/pg-coverage.out"; fi
    selected='"TestA"'
    hits='1 0' ;;
  codegen-coverage-2)
    selected='"TestB","TestC"'
    hits='0 1' ;;
  *) exit 9 ;;
esac
tests='"TestA","TestB","TestC"'
mode=set
pos=1.1
if [ "$5" = codegen-coverage-2 ]; then
  case "$FIXTURE" in
    inventory) tests='"TestA","TestB","TestC","TestD"'; selected='"TestB","TestC","TestD"' ;;
    omitted) selected='"TestB"' ;;
    duplicate) selected='"TestA","TestB","TestC"' ;;
    blocks) pos=1.2 ;;
    mode) mode=count ;;
    hit) hits='0 2' ;;
  esac
fi
[ "$FIXTURE" = malformed ] && pos=bad
if [ "$FIXTURE" != absent ]; then
  printf '{"inventory":[%s],"selected":[%s]}\n' "$tests" "$selected" > "$7/codegen-manifest.json"
fi
file="$7/codegen-coverage.out"
printf 'mode: %s\n' "$mode" > "$file"
if [ "$FIXTURE" = empty ]; then exit 0; fi
if [ "$FIXTURE" = truncated ] && [ "$5" = codegen-coverage-2 ]; then exit 0; fi
printf 'codegen.go:%s,2.1 1 %s\ncodegen.go:3.1,4.1 2 %s\ncodegen.go:5.1,5.2 1 0\n' "$pos" $hits >> "$file"
if [ "$FIXTURE" = ambiguous ]; then printf 'codegen.go:5.1,5.2 1 0\n' >> "$file"; fi
if [ "$FIXTURE" = symlink ]; then mv "$file" "$file.bak"; ln -s "$file.bak" "$file"; fi`

func TestCompilerRaceCIIncludesGeneratedChildren(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["race"]
	if !slices.Equal(job.Strategy.Matrix.Shard, []string{"0", "1", "2", "3"}) {
		t.Error("compiler race CI must run all four distinct shards")
	}
	if job.TimeoutMinutes != 120 {
		t.Errorf("compiler race job needs room for both bounded test groups, got %d", job.TimeoutMinutes)
	}
	if postgres := job.Services["postgres"]; postgres.Image == "" || !strings.Contains(postgres.Options, "pg_isready") {
		t.Error("generated race fixtures require a ready PostgreSQL service")
	}
	if job.Env["LUXO_TEST_DATABASE_URL"] != "postgres://postgres:postgres@127.0.0.1:5432/luxo_test?sslmode=disable" {
		t.Error("generated race fixtures must reuse the CI PostgreSQL service")
	}
	found := 0
	for _, step := range job.Steps {
		if step.Name != "Verify compiler state isolation" {
			continue
		}
		found++
		if step.Env["SHARD"] != "${{ matrix.shard }}" || !slices.Contains(strings.Fields(step.Env["GOFLAGS"]), "-race") {
			t.Error("generated Go test children must inherit race instrumentation through GOFLAGS")
		}
		for _, required := range []string{
			"go test ./pkg/semantic ./pkg/lockfile -count=1 -timeout=10m",
			`if [[ "$SHARD" == 0 ]]; then`,
			`GORACE=atexit_sleep_ms=0 bash scripts/test-codegen-shard.sh "$SHARD" 4`,
		} {
			if !strings.Contains(step.Run, required) {
				t.Errorf("compiler race command lost %q", required)
			}
		}
		if step.ContinueOnError {
			t.Error("compiler race failures must block the workflow")
		}
	}
	if found != 1 {
		t.Fatalf("expected exactly one compiler race step, got %d", found)
	}
}

func qualityEntries(t *testing.T) []qualityEntry {
	t.Helper()
	entries := []qualityEntry{
		{"pre-commit", "set -- --all\n" + readQualityFile(t, "pre-commit")},
		{"lint", readQualityFile(t, "lint.sh")},
	}
	workflow := readQualityWorkflow(t)
	var checks []string
	for _, step := range workflow.Jobs["lint"].Steps {
		if step.Name == "Gofmt check" || step.Name == "Gocyclo check" {
			checks = append(checks, step.Run)
		}
	}
	if len(checks) != 2 {
		t.Fatal("expected both formatting and complexity CI steps")
	}
	return append(entries, qualityEntry{"CI", "set -e\n" + strings.Join(checks, "\n")})
}

func TestSDKInteropCIIncludesBothTopologies(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["sdk-kotlin"]
	for _, mode := range []string{"-run --", "-run -gateway --", "-run -enum-upgrade --", "-run -enum-upgrade -gateway --"} {
		command := "go run ./tests/sdk-interop " + mode + " ./packages/kotlin/gradlew -p tests/sdk-interop/kotlin build"
		found := 0
		for _, step := range job.Steps {
			if strings.Contains(step.Run, command) {
				found++
				if step.ContinueOnError {
					t.Errorf("Kotlin must not ignore %s failure", mode)
				}
			}
		}
		if found != 1 {
			t.Errorf("Kotlin needs exactly one %s consumer step; got %d", mode, found)
		}
	}
}

func TestSDKAcceptanceDriverListsSupportedSuites(t *testing.T) {
	const driver = "../tests/sdk-interop/acceptance.sh"
	if out, err := exec.CommandContext(t.Context(), "bash", "-n", driver).CombinedOutput(); err != nil {
		t.Fatalf("parse SDK acceptance driver: %v\n%s", err, out)
	}
	out, err := exec.CommandContext(t.Context(), "bash", driver, "--list").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "all ts dart kotlin swift" {
		t.Fatalf("list SDK acceptance suites: %v\n%s", err, out)
	}
}

func TestSDKAcceptanceDriverChecksKotlinTopologies(t *testing.T) {
	const driver = "tests/sdk-interop/acceptance.sh"
	const direct = "go run ./tests/sdk-interop -run -- ./packages/kotlin/gradlew -p tests/sdk-interop/kotlin build --no-daemon --warning-mode fail\n"
	const gateway = "go run ./tests/sdk-interop -run -gateway -- ./packages/kotlin/gradlew -p tests/sdk-interop/kotlin build --no-daemon --warning-mode fail\n"
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			fixture := newQualityFixture(t)
			fixture.write(t, driver, readQualityFile(t, "../"+driver))
			fixture.write(t, "packages/kotlin/gradlew", "#!/bin/sh\nexit 0\n")
			fixture.write(t, "bin/git", "#!/bin/sh\nexit 0\n")
			if fail {
				fixture.tool(t, "go", `if [ "$4" = -gateway ]; then exit 42; fi`, false)
			}
			output, calls, err := fixture.run(t, "PATH=$PATH:/usr/bin:/bin bash "+driver+" kotlin")
			if (err != nil) != fail || calls != direct+gateway {
				t.Fatalf("Kotlin direct and gateway acceptance: %v\n%s\n%s", err, output, calls)
			}
			reports, err := filepath.Glob(filepath.Join(string(fixture), ".tmp", "sdk-acceptance.*", "results.tsv"))
			if err != nil || len(reports) != 1 {
				t.Fatalf("acceptance reports: %v %v", reports, err)
			}
			result := "PASS"
			if fail {
				result = "FAIL (42)"
			}
			want := "stage\tresult\nkotlin-generated\tPASS\nkotlin-gradle\tPASS\nkotlin-direct\tPASS\nkotlin-gateway\t" + result + "\n"
			if got := readQualityFile(t, reports[0]); got != want {
				t.Fatalf("acceptance report: %q, want %q", got, want)
			}
		})
	}
}

func TestKotlinCompositeBuildsKeepSeparateProjectHistories(t *testing.T) {
	// The consumer and included SDK both own :compileKotlin. Sharing a
	// project cache makes each build invalidate the other task's history.
	for _, step := range readQualityWorkflow(t).Jobs["sdk-kotlin"].Steps {
		if strings.Contains(step.Run, "--project-cache-dir") {
			t.Errorf("%s overrides the composite's per-project cache", step.Name)
		}
	}
	for _, path := range []string{"../tests/sdk-interop/acceptance.sh", "../tests/sdk-interop/README.md"} {
		if strings.Contains(readQualityFile(t, path), "--project-cache-dir") {
			t.Errorf("%s overrides the composite's per-project cache", path)
		}
	}
}

func TestKotlinCIUsesVerifiedTemurinArchive(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["sdk-kotlin"]
	const filename = "temurin-26.tar.gz"
	for i, step := range job.Steps {
		if !strings.HasPrefix(step.Uses, "actions/setup-java@") {
			continue
		}
		if i == 0 || step.With["distribution"] != "jdkfile" || step.With["java-version"] != "26.0.2+101" ||
			step.With["jdk-file"] != "${{ runner.temp }}/"+filename || step.With["cache"] != "gradle" {
			t.Fatal("the Kotlin job must use the pinned Temurin archive and keep Gradle caching")
		}
		download := job.Steps[i-1]
		if download.ContinueOnError || download.If != "" || !strings.HasPrefix(download.Env["JDK_URL"],
			"https://github.com/adoptium/temurin26-binaries/releases/download/jdk-26.0.2.1%2B1/") ||
			download.Env["JDK_SHA256"] != "451c12e68747bcfa2fb5a2c16b00483fedb9fa6d77bc962d30957f76ac17044d" {
			t.Fatal("verify the official Temurin archive before setup-java")
		}
		checkTemurinDownload(t, download.Run, filename)
		return
	}
	t.Fatal("missing setup-java in Kotlin job")
}

func checkTemurinDownload(t *testing.T, script, filename string) {
	t.Helper()
	// Exercise the workflow with local bytes. A corrupt archive or failed
	// transfer must stop the step before the installer can read it.
	for _, tc := range []struct{ content, status string }{{"abc", "0"}, {"broken", "0"}, {"abc", "22"}} {
		dir := t.TempDir()
		stub := "curl() { printf %s \"$BODY\" > \"${!#}\"; return \"$STATUS\"; }\n"
		cmd := exec.Command("bash", "-c", stub+script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "BODY="+tc.content, "STATUS="+tc.status,
			"JDK_URL=https://example.invalid/temurin.tar.gz", "JDK_SHA256=ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
		out, err := cmd.CombinedOutput()
		data, readErr := os.ReadFile(filepath.Join(dir, filename))
		if (err == nil) != (tc.content == "abc" && tc.status == "0") || readErr != nil || string(data) != tc.content {
			t.Fatalf("archive %q with curl status %s: %v, read %v, %s", tc.content, tc.status, err, readErr, out)
		}
	}
}

func TestCIGoCacheInputsMatchTheBuild(t *testing.T) {
	workflow := readQualityWorkflow(t)
	const fixtures = "go.sum pkg/lux/pg/go.mod pkg/lux/nats/go.mod"
	for job, inputs := range map[string]string{
		"go-coverage":      "go.sum cmd/luxo/go.mod pkg/lux/pg/go.mod pkg/lux/nats/go.mod pkg/lux/cache/redis/go.mod pkg/lux/storage/s3/go.mod .tmp/minio-source/go.sum",
		"race":             fixtures + " scripts/test-codegen-shard.sh",
		"codegen-coverage": fixtures, "external-go-consumer": fixtures,
		"sdk-ts": fixtures, "sdk-dart": fixtures, "sdk-kotlin": fixtures,
	} {
		count, minio := 0, false
		for _, step := range workflow.Jobs[job].Steps {
			if step.Name == "Checkout pinned MinIO source" && step.With["path"] == ".tmp/minio-source" {
				minio = true
			}
			if !strings.HasPrefix(step.Uses, "actions/setup-go@") {
				continue
			}
			count++
			if job == "go-coverage" && !minio {
				t.Error("MinIO dependencies must be present before the cache key is computed")
			}
			paths := step.With["cache-dependency-path"]
			if strings.Join(strings.Fields(paths), " ") != inputs ||
				step.With["cache"] == "false" || step.With["go-version-file"] != "go.mod" {
				t.Errorf("%s cache inputs = %q, want %q", job, paths, inputs)
			}
		}
		if count != 1 {
			t.Errorf("%s has %d Go setup steps", job, count)
		}
	}
}

func TestCIExecutesSharedInteropFixtureSuiteOnce(t *testing.T) {
	workflow := readQualityWorkflow(t)
	found := 0
	for jobName, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if !strings.Contains(step.Run, "go test ./tests/sdk-interop") {
				continue
			}
			found++
			if jobName != "external-go-consumer" || job.ContinueOnError || job.If != workflow.Jobs["go-coverage"].If ||
				step.If != "${{ github.event_name != 'pull_request' || needs.pr-test-scope.result != 'success' || needs.pr-test-scope.outputs.kind != 'go-only' }}" ||
				step.ContinueOnError ||
				strings.TrimSpace(step.Run) != "go test ./tests/sdk-interop/... -count=1" {
				t.Errorf("only a proven Go-only PR can skip the shared Go fixture suite, got %s: %s", jobName, step.Run)
			}
		}
	}
	if found != 1 {
		t.Errorf("expected one shared Go fixture suite, got %d", found)
	}
	build := performanceStep(t, "external-go-consumer", "Build Luxo CLI")
	if strings.TrimSpace(build) != "mkdir -p .tmp\ngo build -o .tmp/luxo ./cmd/luxo" {
		t.Error("the external project needs the CLI even when the interop suite is skipped")
	}
	for _, step := range workflow.Jobs["external-go-consumer"].Steps {
		if (step.Name == "Build Luxo CLI" || step.Name == "Generate and compile an external project") && step.If != "" {
			t.Error("external Go project checks must run on Go-only PRs")
		}
	}
	for _, stepName := range []string{"Vet", "Build"} {
		found := false
		for _, step := range workflow.Jobs["lint"].Steps {
			if step.Name == stepName && step.If == coreLintGuard && !step.ContinueOnError &&
				strings.HasSuffix(step.Run, " ./tests/sdk-interop/...") {
				found = true
			}
		}
		if !found {
			t.Errorf("lint/%s must check the shared Go fixtures and their subpackages", stepName)
		}
	}
}

func TestCIIndependentModulesHaveOneVetStep(t *testing.T) {
	workflow := readQualityWorkflow(t)
	var checked []string
	for _, step := range workflow.Jobs["lint"].Steps {
		if step.Name == "Vet" && step.If == coreLintGuard && !step.ContinueOnError {
			checked = strings.Fields(step.Run)
		}
	}
	for _, module := range []string{"./cmd/luxo/...", "./pkg/lux/pg/...", "./pkg/lux/nats/...",
		"./pkg/lux/cache/redis/...", "./pkg/lux/storage/s3/..."} {
		if !slices.Contains(checked, module) {
			t.Errorf("required lint vet does not include %s", module)
		}
	}
	for _, job := range []string{"go-coverage", "codegen-coverage", "test"} {
		for _, step := range workflow.Jobs[job].Steps {
			if strings.Contains(step.Run, "go vet ") {
				t.Errorf("%s job repeats the dedicated lint vet: %s", job, step.Name)
			}
		}
	}
}

func TestSwiftCIUsesOneNativeHost(t *testing.T) {
	workflow := readSwiftNativeWorkflow(t)
	if _, ok := workflow.On["workflow_dispatch"]; !ok || len(workflow.On) != 1 || len(workflow.Jobs) != 1 {
		t.Fatal("Swift workflow must have one manually dispatched job")
	}
	job := workflow.Jobs[swiftNativeCIJob]
	if job.If != "" || job.Needs.Kind != 0 || job.RunsOn != "macos-26" || job.TimeoutMinutes != 30 ||
		job.ContinueOnError || job.Strategy.FailFast != nil || job.Strategy.MaxParallel != 0 ||
		len(job.Strategy.Matrix.Lane) != 0 {
		t.Fatal("Swift checks must run on one bounded macOS job and propagate failures")
	}
	if job.Env["DEVELOPER_DIR"] != "/Applications/Xcode_26.6.app/Contents/Developer" ||
		job.Env["LUXO_SWIFT_PATH"] != "${{ github.workspace }}/.tmp/luxo-swift" ||
		len(job.Permissions) != 1 || job.Permissions["contents"] != "read" {
		t.Fatal("Swift checks must use the shared pinned SDK, Xcode and read-only access")
	}
}

func TestSwiftCIUsesSharedChecksAndPreservesFailureGates(t *testing.T) {
	job := readSwiftNativeWorkflow(t).Jobs[swiftNativeCIJob]
	want := []struct{ id, condition, run, uses string }{
		{"swift-version", "", swiftNativeScript + " version", ""},
		{"", "", swiftNativeScript + " wire", ""},
		{"swift-go", swiftVersionReady, "", "actions/setup-go@v7"},
		{"swift-modules", swiftGoReady, "", "./.github/actions/setup-modules"},
		{"", swiftModulesReady, swiftNativeScript + " interop", ""},
	}
	found := 0
	for _, step := range job.Steps {
		if step.ContinueOnError {
			t.Errorf("Swift step %q must propagate failures", step.Name)
		}
		if !strings.HasPrefix(step.Run, swiftNativeScript+" ") && step.ID != "swift-go" && step.ID != "swift-modules" {
			continue
		}
		if found >= len(want) {
			t.Fatalf("unexpected Swift step %q", step.Name)
		}
		expected := want[found]
		if step.ID != expected.id || step.If != expected.condition || step.Run != expected.run || step.Uses != expected.uses {
			t.Errorf("unexpected Swift check at index %d: %+v", found, step)
		}
		if step.ID == "swift-go" && step.With["go-version-file"] != "go.mod" {
			t.Error("Swift Go setup must use the candidate Go version")
		}
		found++
	}
	if found != len(want) {
		t.Fatalf("expected %d Swift checks, got %d", len(want), found)
	}
}

func TestSwiftInteropRequiresLockedDependencies(t *testing.T) {
	script := readQualityFile(t, "../tests/sdk-interop/swift/run.sh")
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			fixture := newQualityFixture(t)
			body := `locked=false
for arg in "$@"; do
  if [ "$arg" = --disable-automatic-resolution ]; then locked=true; fi
done
if [ "$locked" != true ]; then echo 'missing locked resolution'; exit 24; fi`
			if fail {
				body += "\necho locked-build-failed; exit 42"
			}
			fixture.tool(t, "swift", body, false)
			command := "export LUXO_INTEROP_SCRATCH=" + shellQualityQuote(string(fixture)) +
				" LUXO_SWIFT_PATH=" + shellQualityQuote(string(fixture)) + "\n" + script
			output, log, err := fixture.run(t, command)
			if (err != nil) != fail || !strings.Contains(log, "--disable-automatic-resolution") {
				t.Fatalf("Swift must require the lock and propagate failure: %v\n%s\n%s", err, output, log)
			}
			if fail && !strings.Contains(output, "locked-build-failed") {
				t.Fatalf("lost Swift build failure: %s", output)
			}
		})
	}
	ignored := readQualityFile(t, "../tests/sdk-interop/swift/.gitignore")
	if strings.Contains(ignored, "Package.resolved") {
		t.Fatal("Swift interop must not ignore its release dependency lock")
	}
}

func TestDartCIPinsBothSupportedToolchains(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["sdk-dart"]
	versions := job.Strategy.Matrix.Dart
	if len(versions) != 2 || versions[0] != "3.13.0" || versions[1] != "3.13.4" {
		t.Fatalf("Dart CI must pin minimum and current stable versions, got %v", versions)
	}
	pubspec := readQualityFile(t, "../packages/dart/pubspec.yaml")
	if !strings.Contains(pubspec, `sdk: ">=`+versions[0]+` <4.0.0"`) {
		t.Fatal("CI minimum must match the declared SDK lower bound")
	}
	setups, reports, analyses, vm, web := 0, 0, 0, 0, 0
	for _, step := range job.Steps {
		if step.Uses == "dart-lang/setup-dart@v1" {
			setups++
			if step.With["sdk"] != "${{ matrix.dart }}" {
				t.Error("Dart setup must use the exact matrix version")
			}
		}
		if step.Name == "Verify Dart toolchain" {
			reports++
			if step.Env["DART_EXPECTED"] != "${{ matrix.dart }}" {
				t.Error("Dart verification must use the selected version")
			}
		}
		if strings.Contains(step.Run, "dart analyze --fatal-infos") {
			analyses++
		}
		if step.Run == "dart test --concurrency=2" {
			vm++
		}
		if strings.TrimSpace(step.Run) == "python3 -B ../../scripts/changed_sdk.py --check-dart-web-metadata\n"+
			"dart test -p node -c dart2js -c dart2wasm -j 1 test/web_suite.dart" {
			if !strings.Contains(readQualityFile(t, "../packages/dart/README.md"), strings.TrimSpace(step.Run)) {
				t.Error("Dart reproduction steps must include the web metadata check before the grouped suite")
			}
			web++
		}
		if step.ContinueOnError {
			t.Errorf("Dart CI must not ignore %s failures", step.Name)
		}
	}
	if setups != 1 || reports != 1 || analyses != 1 || vm != 1 || web != 1 {
		t.Fatalf("expected one shared setup/report/analyze/VM/Web suite, got %d/%d/%d/%d/%d", setups, reports, analyses, vm, web)
	}
}

func TestNodeCIUsesVerifiedPinnedToolchain(t *testing.T) {
	workflow := readQualityWorkflow(t)
	for _, job := range []string{"sdk-ts", "sdk-dart"} {
		verified := false
		for _, step := range workflow.Jobs[job].Steps {
			if step.Uses == "actions/setup-node@v7" && step.With["node-version-file"] != ".node-version" {
				t.Errorf("%s must use the shared Node version file", job)
			}
			if strings.Contains(step.Run, "scripts/check-node.sh") && !step.ContinueOnError {
				verified = true
			}
		}
		if !verified {
			t.Errorf("%s must verify the installed Node version", job)
		}
	}
}

func TestNodeToolchainGate(t *testing.T) {
	helper := readQualityFile(t, "check-node.sh")
	for _, test := range []struct {
		name, version, body, diagnostic string
		pass                            bool
	}{
		{"matching", "26.9.0\n", "echo v26.9.0", "Node v26.9.0", true},
		{"missing newline", "26.9.0", "echo v26.9.0", "Node v26.9.0", true},
		{"old version", "26.9.0\n", "echo v26.4.0", "Expected Node v26.9.0", false},
		{"preview", "26.9.0\n", "echo v26.9.0-rc.1", "Expected Node v26.9.0", false},
		{"failed command", "26.9.0\n", "echo node-failed >&2; exit 3", "node-failed", false},
		{"empty pin", "", "echo v26.9.0", "Invalid Node version pin", false},
		{"floating pin", "node\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"missing patch", "26.9\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"extra component", "26.9.0.1\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"empty component", "26..0\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"leading dot", ".26.9\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"trailing dot", "26.9.\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"multiple lines", "26.9.0\n27.0.0\n", "echo v26.9.0", "Invalid Node version pin", false},
		{"second unterminated line", "26.9.0\n27.0.0", "echo v26.9.0", "Invalid Node version pin", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newQualityFixture(t)
			fixture.write(t, "scripts/check-node.sh", helper)
			fixture.write(t, ".node-version", test.version)
			fixture.tool(t, "node", test.body, false)
			for _, command := range []string{"sh scripts/check-node.sh", "cd scripts && sh check-node.sh"} {
				output, _, err := fixture.run(t, command)
				if (err == nil) != test.pass || !strings.Contains(output, test.diagnostic) {
					t.Errorf("unexpected result: %v\n%s", err, output)
				}
			}
		})
	}
}

func TestDartCIRejectsToolchainDrift(t *testing.T) {
	var script string
	for _, step := range readQualityWorkflow(t).Jobs["sdk-dart"].Steps {
		if step.Name == "Verify Dart toolchain" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("missing Dart toolchain verification step")
	}
	for _, test := range []struct {
		name, body string
		wantError  bool
	}{
		{"exact stdout", "echo 'Dart SDK version: 3.13.4 (stable) (date) on linux_x64'", false},
		{"exact stderr", "echo 'Dart SDK version: 3.13.4 (stable) (date) on linux_x64' >&2", false},
		{"older", "echo 'Dart SDK version: 3.13.3 (stable) (date) on linux_x64'", true},
		{"newer", "echo 'Dart SDK version: 3.13.5 (stable) (date) on linux_x64'", true},
		{"preview", "echo 'Dart SDK version: 3.13.4 (beta) (date) on linux_x64'", true},
		{"prefix collision", "echo 'Dart SDK version: 3.13.40 (stable) (date) on linux_x64'", true},
		{"unrecognized", "echo 'unexpected compiler'", true},
		{"empty", "", true},
		{"failed tool", "echo 'Dart SDK version: 3.13.4 (stable) (date) on linux_x64'; exit 2", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newQualityFixture(t)
			fixture.tool(t, "dart", test.body, false)
			output, log, err := fixture.run(t, "set -e\nexport DART_EXPECTED=3.13.4\n"+script)
			if (err != nil) != test.wantError {
				t.Fatalf("toolchain check error = %v; output:\n%s", err, output)
			}
			if log != "dart --version\n" {
				t.Errorf("verification should only inspect the tool, got %q", log)
			}
		})
	}
}

func TestQualityGatesRejectToolFailures(t *testing.T) {
	tests := []struct {
		name, tool, body, diagnostic string
		missing                      bool
	}{
		{"unformatted", "gofmt", "echo pkg/unformatted.go", "pkg/unformatted.go", false},
		{"format parse error", "gofmt", "echo 'gofmt: invalid syntax' >&2; exit 2", "gofmt: invalid syntax", false},
		{"format silent failure", "gofmt", "exit 2", "", false},
		{"format warning", "gofmt", "echo 'formatter warning' >&2", "formatter warning", false},
		{"missing formatter", "gofmt", "", "gofmt", true},
		{"complexity violation", "gocyclo", "echo '26 sample Complex pkg/sample.go:1:1'; exit 1", "26 sample Complex pkg/sample.go:1:1", false},
		{"unsupported syntax", "gocyclo", "echo 'gocyclo: method must have no type parameters' >&2; exit 1", "gocyclo: method must have no type parameters", false},
		{"complexity silent failure", "gocyclo", "exit 2", "", false},
		{"unexpected stdout", "gocyclo", "echo 'unexpected tool output'", "unexpected tool output", false},
		{"unexpected stderr", "gocyclo", "echo 'unexpected tool diagnostic' >&2", "unexpected tool diagnostic", false},
		{"missing complexity tool", "gocyclo", "", "gocyclo", true},
	}
	for _, entry := range qualityEntries(t) {
		for _, test := range tests {
			t.Run(entry.name+"/"+test.name, func(t *testing.T) {
				fixture := newQualityFixture(t)
				fixture.tool(t, test.tool, test.body, test.missing)
				output, log, err := fixture.run(t, entry.script)
				if err == nil {
					t.Errorf("invalid tool result passed the gate:\n%s", output)
				}
				if output == "" || !strings.Contains(output, test.diagnostic) {
					t.Errorf("missing diagnostic %q:\n%s", test.diagnostic, output)
				}
				blocked := []string{"go test", "go mod tidy"}
				if test.tool == "gofmt" {
					blocked = append(blocked, "go vet", "gocyclo")
				}
				assertQualityStopped(t, log, blocked...)
			})
		}
	}
}

func TestQualityGatesCheckEveryGoDirectory(t *testing.T) {
	for _, entry := range qualityEntries(t) {
		t.Run(entry.name, func(t *testing.T) {
			fixture := newQualityFixture(t)
			if entry.name == "lint" {
				fixture.tool(t, "go", `
case "$*" in
    'list ./pkg/... ./cmd/... ./scripts/... ./internal/...')
        printf '%s\n' example.com/luxo/pkg/lexer example.com/luxo/pkg/codegen example.com/luxo/cmd/luxo-lsp example.com/luxo/scripts example.com/luxo/internal/sqllex
        ;;
    'list ./pkg/codegen')
        printf '%s\n' example.com/luxo/pkg/codegen
        ;;
esac
`, false)
			}
			output, log, err := fixture.run(t, entry.script)
			if err != nil {
				t.Fatalf("clean tools rejected: %v\n%s", err, output)
			}
			for _, want := range []string{"gofmt -s -l pkg/ cmd/ scripts/ internal/\n", "gocyclo -over 25 pkg/ cmd/ scripts/ internal/\n"} {
				if strings.Count(log, want) != 1 {
					t.Errorf("expected exactly one %q, got:\n%s", want, log)
				}
			}
			if entry.name != "CI" && !strings.Contains(log, "go vet ./pkg/... ./cmd/... ./cmd/luxo/... ./scripts/... ./internal/... ./pkg/lux/pg/... ./pkg/lux/nats/... ./pkg/lux/cache/redis/... ./pkg/lux/storage/s3/...\n") {
				t.Errorf("vet must cover the same directories:\n%s", log)
			}
			if entry.name == "lint" {
				for _, command := range []string{
					"go list ./pkg/... ./cmd/... ./scripts/... ./internal/...\n",
					"go test example.com/luxo/pkg/lexer example.com/luxo/cmd/luxo-lsp example.com/luxo/scripts example.com/luxo/internal/sqllex -cover -timeout=180s -count=1\n",
					"go test example.com/luxo/pkg/codegen -cover -timeout=75m -count=1\n",
				} {
					if strings.Count(log, command) != 1 {
						t.Errorf("expected exactly one %q, got:\n%s", command, log)
					}
				}
				if !strings.Contains(log, "go test ./cmd/luxo/... -timeout=5m -count=1\n") {
					t.Errorf("lint must allow five minutes for the CLI test suite:\n%s", log)
				}
				for _, module := range []string{"cmd/luxo", "pkg/lux/pg", "pkg/lux/nats", "pkg/lux/cache/redis", "pkg/lux/storage/s3"} {
					if !strings.Contains(log, "go test ./"+module+"/...") {
						t.Errorf("lint skipped nested module %s:\n%s", module, log)
					}
				}
			}
		})
	}
}

func TestLocalChangeChecks(t *testing.T) {
	checks := []string{"check_test", "changed_go_test", "changed_sdk_test"}
	runChecks := func(t *testing.T, modules []string, env ...string) {
		t.Helper()
		args := append([]string{"-B", "-m", "unittest"}, modules...)
		command := exec.CommandContext(t.Context(), "python3", args...)
		command.Env = append(os.Environ(), env...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("local checks: %v\n%s", err, output)
		}
	}
	if runtime.GOMAXPROCS(0) < 4 {
		runChecks(t, checks, "LUXO_CHECK_TEST_SHARD=")
		return
	}
	// Checker cases own their Git worktrees. Limit each worker's Go subprocesses.
	for shard, modules := range [][]string{checks, checks[:1]} {
		t.Run(fmt.Sprint(shard), func(t *testing.T) {
			t.Parallel()
			runChecks(t, modules, "GOMAXPROCS=2", fmt.Sprintf("LUXO_CHECK_TEST_SHARD=%d", shard))
		})
	}
}

func TestCIGoCommandsIncludeInternalPackages(t *testing.T) {
	workflow := readQualityWorkflow(t)
	for _, test := range []struct{ job, step, command, condition string }{
		{"go-coverage", "Run tests with coverage", "go list ./pkg/... ./cmd/... ./scripts/... ./internal/...", ""},
		{"lint", "Check independent Go modules", "./scripts/check --independent", ""},
		{"lint", "Vet", "go vet ./pkg/... ./cmd/... ./cmd/luxo/... ./scripts/... ./internal/... ./pkg/lux/pg/... ./pkg/lux/nats/... ./pkg/lux/cache/redis/... ./pkg/lux/storage/s3/...", coreLintGuard},
		{"lint", "Build", "go build ./pkg/... ./cmd/... ./cmd/luxo/... ./scripts/... ./internal/... ./pkg/lux/pg/... ./pkg/lux/nats/... ./pkg/lux/cache/redis/... ./pkg/lux/storage/s3/...", coreLintGuard},
	} {
		t.Run(test.step, func(t *testing.T) {
			found := 0
			for _, step := range workflow.Jobs[test.job].Steps {
				if step.Name != test.step {
					continue
				}
				found++
				if !strings.Contains(step.Run, test.command) || step.If != test.condition || step.ContinueOnError {
					t.Errorf("CI must enforce internal package checks: %s", step.Run)
				}
			}
			if found != 1 {
				t.Fatalf("expected one %q step, got %d", test.step, found)
			}
		})
	}
}

func TestQualityGatesStopAfterGoFailure(t *testing.T) {
	for _, entry := range qualityEntries(t)[:2] {
		for _, failed := range []string{"vet", "test", "mod tidy"} {
			if entry.name == "lint" && failed == "mod tidy" || entry.name == "pre-commit" && failed == "test" {
				continue
			}
			t.Run(entry.name+"/"+failed, func(t *testing.T) {
				fixture := newQualityFixture(t)
				body := fmt.Sprintf("case \"$*\" in %s*) echo 'go stage failed' >&2; exit 2;; esac", shellQualityQuote(failed))
				fixture.tool(t, "go", body, false)
				output, log, err := fixture.run(t, entry.script)
				if err == nil || !strings.Contains(output, "go stage failed") {
					t.Errorf("Go failure was not reported: %v\n%s", err, output)
				}
				if failed == "vet" {
					assertQualityStopped(t, log, "gocyclo", "go mod tidy", "go test")
				}
			})
		}
	}
}

func assertQualityStopped(t *testing.T, log string, blocked ...string) {
	t.Helper()
	for _, command := range blocked {
		if strings.Contains(log, command) {
			t.Errorf("ran %q after failure:\n%s", command, log)
		}
	}
}

func TestQualityHelperArguments(t *testing.T) {
	for _, args := range []string{"", "format", "unknown pkg/", "'' pkg/"} {
		t.Run(args, func(t *testing.T) {
			output, log, err := newQualityFixture(t).run(t, "sh scripts/check-go.sh "+args)
			var exitError *exec.ExitError
			if !errors.As(err, &exitError) || exitError.ExitCode() != 2 {
				t.Errorf("expected usage exit 2, got %v\n%s", err, output)
			}
			if output == "" || log != "" {
				t.Errorf("invalid arguments must report an error without running tools: output=%q, log=%q", output, log)
			}
		})
	}
	for _, mode := range []string{"format", "complexity"} {
		t.Run(mode+" quoted paths", func(t *testing.T) {
			fixture := newQualityFixture(t)
			body := "for checked_path in \"$@\"; do printf '<%s>\\n' \"$checked_path\" >> \"$QUALITY_LOG\"; done"
			fixture.tool(t, "gofmt", body, false)
			fixture.tool(t, "gocyclo", body, false)
			output, log, err := fixture.run(t, "sh scripts/check-go.sh "+mode+" 'path with space/' 'literal*path/'")
			if err != nil || output != "" {
				t.Fatalf("valid arguments rejected: %v\n%s", err, output)
			}
			if !strings.Contains(log, "<path with space/>\n<literal*path/>\n") {
				t.Errorf("path arguments were split or expanded:\n%s", log)
			}
		})
	}
}

type qualityFixture string

func newQualityFixture(t *testing.T) qualityFixture {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(root, ".tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(tmp, "quality gate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if filepath.Dir(directory) != tmp {
			t.Fatal("refusing to remove a directory outside project .tmp")
		}
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	fixture := qualityFixture(directory)
	fixture.write(t, "bin/sh", "#!/bin/sh\nexec /bin/sh \"$@\"\n")
	for _, tool := range []string{"go", "gofmt", "gocyclo"} {
		fixture.tool(t, tool, "", false)
	}
	fixture.write(t, "scripts/check-go.sh", readQualityFile(t, "check-go.sh"))
	return fixture
}

func (fixture qualityFixture) tool(t *testing.T, name, body string, missing bool) {
	t.Helper()
	path := "bin/" + name
	if missing {
		if err := os.Remove(filepath.Join(string(fixture), path)); err != nil {
			t.Fatal(err)
		}
		return
	}
	fixture.write(t, path, "#!/bin/sh\nprintf '"+name+" %s\\n' \"$*\" >> \"$QUALITY_LOG\"\n"+body+"\n")
}

func (fixture qualityFixture) write(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join(string(fixture), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (fixture qualityFixture) run(t *testing.T, script string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/bin/bash", "-c", script)
	command.Dir = string(fixture)
	logFile := filepath.Join(string(fixture), "calls.log")
	command.Env = []string{"PATH=" + filepath.Join(string(fixture), "bin"), "QUALITY_LOG=" + logFile}
	output, err := command.CombinedOutput()
	log, readErr := os.ReadFile(logFile)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	return string(output), string(log), err
}

func readQualityFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func shellQualityQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func TestSDKInteropBindsCandidateModules(t *testing.T) {
	workflow := readQualityWorkflow(t)
	for _, job := range []string{"sdk-ts", "sdk-dart", "sdk-kotlin"} {
		t.Run(job, func(t *testing.T) {
			goSetup, bindings, firstConsumer, count := -1, -1, -1, 0
			for index, step := range workflow.Jobs[job].Steps {
				if strings.HasPrefix(step.Uses, "actions/setup-go@") {
					goSetup = index
				}
				if step.Uses == "./.github/actions/setup-modules" {
					bindings = index
					count++
					condition := ""
					if job == "sdk-ts" {
						condition = "matrix.package == 'vite-plugin'"
					}
					if step.If != condition || step.ContinueOnError {
						t.Error("module setup must match Go setup and propagate failures")
					}
				}
				consumer := strings.Contains(step.Run, "./tests/sdk-interop") ||
					strings.Contains(step.Run, "pnpm test") || strings.Contains(step.Run, "./gradlew build") ||
					job == "sdk-dart" && strings.HasPrefix(step.Run, "dart test ")
				if consumer && firstConsumer < 0 {
					firstConsumer = index
				}
			}
			if count != 1 || goSetup < 0 || bindings <= goSetup || firstConsumer <= bindings {
				t.Fatalf("invalid module setup order: go=%d bindings=%d consumer=%d count=%d", goSetup, bindings, firstConsumer, count)
			}
		})
	}
}

func TestReactCIInstallsImportedGeneratorDependencies(t *testing.T) {
	install, test := -1, -1
	for i, step := range readQualityWorkflow(t).Jobs["sdk-ts"].Steps {
		if step.Name == "Install generator dependencies for React tests" {
			install = i
			if step.If != "matrix.package == 'react'" || step.WorkingDirectory != "packages/vite-plugin" || step.Run != "pnpm install --frozen-lockfile" {
				t.Fatalf("invalid generator setup: %+v", step)
			}
		}
		if step.Name == "Test and build package" {
			test = i
		}
	}
	if install < 0 || test <= install {
		t.Fatalf("React must install imported generator dependencies before tests: install=%d test=%d", install, test)
	}
}

func TestEditorCacheCatalogIsNotIgnored(t *testing.T) {
	command := exec.Command("git", "check-ignore", "--no-index",
		"editors/vscode/examples/luxo.cache.json", "editors/vscode/examples/demo.luxo",
		"editors/vscode/examples/membership/origin/main/membership.luxo")
	command.Dir = ".."
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("editor examples and cache catalog must be publishable: %s (%v)", output, err)
	}
}

func TestCoverageCIFailsClosed(t *testing.T) {
	type coverageCase struct {
		name, output string
		exit         int
		pass         bool
	}
	checked := 0
	for _, step := range readQualityWorkflow(t).Jobs["test"].Steps {
		if step.Name != "Coverage summary" && step.Name != "Coverage floor (minimum 95.0%)" {
			continue
		}
		checked++
		cases := []coverageCase{
			{"valid", "total: (statements) 96.0%", 0, true},
			{"command_failure", "total: (statements) 96.0%", 42, false},
		}
		if strings.HasPrefix(step.Name, "Coverage floor") {
			cases = append(cases, []coverageCase{
				{"empty", "", 0, false},
				{"malformed", "total: (statements) invalid", 0, false},
				{"above_range", "total: (statements) 101.0%", 0, false},
				{"below_floor", "total: (statements) 94.9%", 0, false},
				{"at_floor", "total: (statements) 95.0%", 0, true},
				{"maximum", "total: (statements) 100.0%", 0, true},
				{"missing_percent", "total: (statements) 99.0", 0, false},
				{"duplicate_total", "total: (statements) 99.0%\ntotal: (statements) 99.0%", 0, false},
			}...)
		}
		for _, tc := range cases {
			t.Run(step.Name+"/"+tc.name, func(t *testing.T) {
				fixture := newQualityFixture(t)
				fixture.tool(t, "go", "printf '%s\n' "+shellQualityQuote(tc.output)+"\nexit "+fmt.Sprint(tc.exit), false)
				output, _, err := fixture.run(t, "set -e\nexport PATH=\"$PATH:/usr/bin:/bin\"\n"+step.Run)
				if (err == nil) != tc.pass {
					t.Fatalf("pass=%v err=%v output=%s", tc.pass, err, output)
				}
			})
		}
	}
	if checked != 2 {
		t.Fatalf("checked %d coverage steps, want 2", checked)
	}
}

func TestCIFuzzScopeUsesOnlyProvenUnchangedPackages(t *testing.T) {
	job := readQualityWorkflow(t).Jobs["fuzz"]
	const when = "${{ github.event_name == 'pull_request' && needs.pr-test-scope.result == 'success' && (needs.pr-test-scope.outputs.kind == 'go-interop' || needs.pr-test-scope.outputs.kind == 'go-only') }}"
	var resolver string
	count := 0
	for _, step := range job.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") && step.With["fetch-depth"] != "2" {
			t.Fatal("fuzz scope requires the merge's first parent")
		}
		if step.ID == "dependencies" {
			if step.If != when || step.ContinueOnError {
				t.Fatal("only a verified backend PR can narrow fuzzing")
			}
			resolver = step.Run
		}
		if target, found := strings.CutPrefix(step.Name, "Fuzz "); found {
			count++
			want := "${{ steps.dependencies.outputs." + strings.ToLower(target) + " != 'unchanged' }}"
			if resolver == "" || step.If != want || step.ContinueOnError {
				t.Fatalf("missing or invalid fuzz dependency guard for %s", target)
			}
		}
	}
	if count != 3 {
		t.Fatalf("expected three fuzz targets, got %d", count)
	}
	for _, tc := range []struct{ changed, want string }{
		{"pkg/codegen", "lexer parser semantic"},
		{"pkg/lexer", ""},
		{"pkg/parser", "lexer"},
		{"pkg/semantic", "lexer parser"},
		{"internal/shared", "lexer parser"},
		{"broken-list", ""},
		{"missing-root", ""},
		{"unknown-diff", ""},
	} {
		t.Run(tc.changed, func(t *testing.T) {
			got, output, log, err := runFuzzScope(t, resolver, tc.changed)
			if err != nil || strings.Join(strings.Fields(got), " ") != tc.want {
				t.Fatalf("unchanged: got %q, want %q, error %v\n%s\n%s", got, tc.want, err, output, log)
			}
		})
	}
}

func runFuzzScope(t *testing.T, resolver, changed string) (string, string, string, error) {
	t.Helper()
	f := newQualityFixture(t)
	f.tool(t, "go", `
case "$*" in "list -mod=readonly -deps -test "*) ;; *) exit 42 ;; esac
[ "$CHANGED" != broken-list ] || exit 1
[ "$CHANGED" != missing-root ] || { echo "$PWD/irrelevant"; exit 0; }
echo "$PWD/pkg/lexer"
case "$*" in
  *./pkg/semantic) echo "$PWD/pkg/parser"; echo "$PWD/pkg/semantic"; echo "$PWD/internal/shared" ;;
  *./pkg/parser) echo "$PWD/pkg/parser" ;;
esac`, false)
	f.tool(t, "git", `
[ "$CHANGED" != unknown-diff ] || exit 128
case "$*" in *"diff "*"HEAD^1 HEAD -- "*) ;; *) exit 2 ;; esac
for path in "$@"; do
  [ "$path" != "$PWD/$CHANGED" ] || exit 1
done
exit 0`, false)
	setup := "export GITHUB_OUTPUT=out CHANGED=" + changed + "\n: >out\n"
	output, log, err := f.run(t, setup+resolver)
	got := strings.ReplaceAll(readQualityFile(t, string(f)+"/out"), "=unchanged", "")
	return got, output, log, err
}

func TestFuzzCIPreservesCommandFailures(t *testing.T) {
	checked := 0
	for _, step := range readQualityWorkflow(t).Jobs["fuzz"].Steps {
		if step.Name != "Prepare fuzz diagnostics" && !strings.HasPrefix(step.Name, "Fuzz ") {
			continue
		}
		checked++
		for _, failure := range []string{"none", "go", "tee"} {
			t.Run(step.Name+"/"+failure, func(t *testing.T) {
				fixture := newQualityFixture(t)
				body := "printf 'successful command\n'"
				if failure == "go" {
					body = "if [ \"$1\" != env ]; then exit 42; fi"
				}
				fixture.tool(t, "go", body, false)
				if failure == "tee" {
					fixture.tool(t, "tee", "cat >/dev/null\nexit 42", false)
				}
				output, _, err := fixture.run(t, "set -e\nexport PATH=\"$PATH:/usr/bin:/bin\"\nmkdir -p .tmp/fuzz\n"+step.Run)
				if (err != nil) != (failure != "none") {
					t.Fatalf("failure=%s err=%v output=%s", failure, err, output)
				}
			})
		}
	}
	if checked != 4 {
		t.Fatalf("checked %d fuzz steps, want 4", checked)
	}
}
