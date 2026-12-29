package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/cmd/luxo/internal/testrun"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
)

func executeAppTests(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := newAppTestCommand()
	var out, log bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&log)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), log.String(), err
}

func writeAppTestProject(t *testing.T) {
	t.Helper()
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 7}"})
	core, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Use the checkout's prepared dependencies without relying on go.work.
	module := contractFile(t, filepath.Join(core, "cmd/luxo/go.mod"))
	_, requirements, _ := strings.Cut(string(module), "\n")
	replacements := fmt.Sprintf("\nreplace github.com/light-speak/luxo => %q\nreplace github.com/light-speak/luxo/pkg/lux/pg => %q\n", core, filepath.Join(core, "pkg/lux/pg"))
	writeCoverageFile(t, "go.mod", "module example.com/generated\n"+requirements+replacements)
	writeCoverageFile(t, "go.sum", string(contractFile(t, filepath.Join(core, "cmd/luxo/go.sum"))))
}

func TestApplicationTestCommandRegistrationAndNames(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"test"})
	if err != nil || cmd.Name() != "test" {
		t.Fatalf("missing test command: %v", err)
	}
	if !strings.Contains(rootCmd.Long, cmd.Use) {
		t.Fatalf("top-level help does not show the same test arguments as %q", cmd.Use)
	}
	for _, args := range [][]string{{"TestA", "TestA"}, {""}, {"TestA/absent"}, {"^Test.*"}, {"./..."}, {"Testlowercase"}, {"--allow-breaking"}} {
		if _, _, err := executeAppTests(t, args...); err == nil {
			t.Errorf("accepted invalid argument list %q", args)
		}
	}
}

func TestAppTestJSONArgumentErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
		list []string
	}{
		{"invalid name", []string{"--json", "TestCurrent/subtest"}, "TestCurrent/subtest", nil},
		{"invalid second name", []string{"--json", "TestCurrent", "TestOther/subtest"}, "", []string{"TestCurrent", "TestOther/subtest"}},
		{"duplicate name", []string{"--json", "TestCurrent", "TestCurrent"}, "", []string{"TestCurrent", "TestCurrent"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, _, err := executeAppTests(t, test.args...)
			var report appTestReport
			decodeErr := json.Unmarshal([]byte(out), &report)
			if err == nil || decodeErr != nil || report.Format != 1 || report.Status != "incomplete" ||
				report.Test != test.want || report.Error != err.Error() || !slices.Equal(report.Tests, test.list) {
				t.Fatalf("argument error: %v, report: %s, decode error: %v", err, out, decodeErr)
			}
		})
	}
	for _, args := range [][]string{
		{"TestCurrent/subtest"},
		{"--json", "--unknown"},
		{"--json=wrong"},
	} {
		if out, _, err := executeAppTests(t, args...); err == nil || out != "" {
			t.Errorf("%q: expected a CLI error and empty stdout, got %v / %s", args, err, out)
		}
	}
}

func TestApplicationTestCommandChecksBeforeExecution(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 7}"})
	t.Setenv("PATH", "")
	out, _, err := executeAppTests(t, "--json")
	if err == nil || !strings.Contains(err.Error(), "luxo.lock") || !strings.Contains(out, `"status":"incomplete"`) {
		t.Fatalf("stale input did not stop the runner: %s %v", out, err)
	}
	if _, err := os.Lstat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only mode changed the project: %v", err)
	}
	if out, _, err := executeAppTests(t, "--gen", "--json", "TestPost", "TestPost"); err == nil || !strings.Contains(out, "duplicate") {
		t.Fatalf("duplicate names did not stop generation: %v / %s", err, out)
	}
	if _, err := os.Lstat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid arguments changed the project: %v", err)
	}
	previous := os.Stdout
	capture, err := os.CreateTemp(".", "actual-stdout-")
	if err != nil {
		t.Fatal(err)
	}
	defer capture.Close()
	os.Stdout = capture
	defer func() { os.Stdout = previous }()
	out, _, err = executeAppTests(t, "--gen", "--json")
	if err == nil || !strings.Contains(err.Error(), "go") || !strings.Contains(out, `"status":"incomplete"`) {
		t.Fatalf("missing Go tool accepted: %v / %s", err, out)
	}
	out, _, err = executeAppTests(t, "--json")
	if err == nil || !strings.Contains(err.Error(), "start go test") || !strings.Contains(out, `"status":"incomplete"`) {
		t.Fatalf("current files did not reach the Go runner: %v / %s", err, out)
	}
	if info, err := capture.Stat(); err != nil || info.Size() != 0 {
		t.Fatalf("generation or verification leaked into JSON output: %v / %v", info, err)
	}
	if _, err := os.Stat("luxo.lock"); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "origin/shop/main.luxo", "api broken(")
	before := contractFile(t, "luxo.lock")
	if _, _, err := executeAppTests(t, "--gen"); err == nil || !bytes.Equal(before, contractFile(t, "luxo.lock")) {
		t.Fatal("invalid generation should stop before running tests or updating the lock")
	}
}

func TestApplicationRunsGeneratedHandlersAndReportsResults(t *testing.T) {
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	source := strings.NewReplacer("VALUE_API", "quantity", "LABEL_API", "", "MODE_API", "", "EXPECTED_VALUE", "7").Replace(cliGlobalAssertions)
	const path = "service/shop/luxo/quantity_test.go"
	writeCoverageFile(t, path, source+`
func TestSecond(t *testing.T) { t.Fatal("second test failed") }
`)
	t.Setenv("GOFLAGS", "-run=^TestUnknown$ -skip=^TestGeneratedGlobalCalls$")
	for _, test := range []struct {
		name, status, want string
	}{
		{"TestGeneratedGlobalCalls", "passed", "example.com/generated/service/shop/luxo/TestGeneratedGlobalCalls"},
		{"TestUnknown", "incomplete", ""},
		{"", "failed", "example.com/generated/service/shop/luxo/TestSecond"},
	} {
		args := []string{"--json"}
		if test.name != "" {
			args = append(args, test.name)
		}
		out, log, err := executeAppTests(t, args...)
		var report struct {
			Format int      `json:"format"`
			Status string   `json:"status"`
			Test   string   `json:"test"`
			Passed []string `json:"passed"`
			Failed []string `json:"failed"`
		}
		if e := json.Unmarshal([]byte(out), &report); e != nil || report.Format != 1 || report.Test != test.name || report.Status != test.status ||
			strings.Contains(out, `"tests":`) || (err == nil) != (test.status == "passed") {
			t.Fatalf("%q: %v / %v\n%s\n%s", test.name, err, e, out, log)
		}
		if test.status == "passed" && (!slices.Equal(report.Passed, []string{test.want}) || len(report.Failed) != 0) {
			t.Fatalf("incorrect focused results: %s", out)
		}
		if test.status == "failed" && (!slices.Equal(report.Failed, []string{test.want}) || !strings.Contains(log, "second test failed")) {
			t.Fatalf("failure hidden: %s / %s", out, log)
		}
	}
	writeCoverageFile(t, path, source)
	out, log, err := executeAppTests(t, "--gen")
	if err != nil || !strings.Contains(out, "1 passed") {
		t.Fatalf("application verification: %v / %s / %s", err, out, log)
	}
	writeCoverageFile(t, path, source+"\nfunc TestIncomplete(t *testing.T) { t.SkipNow() }\n")
	out, _, err = executeAppTests(t, "--json")
	if err == nil || !strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, "/TestIncomplete") {
		t.Fatalf("skipped test was counted as passing: %v / %s", err, out)
	}
	writeCoverageFile(t, path, "package luxo\nfunc TestBroken(\n")
	out, log, err = executeAppTests(t, "--json")
	if err == nil || !strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(log, "quantity_test.go") {
		t.Fatalf("missing build diagnostics: %v / %s / %s", err, out, log)
	}
}

func TestAppTestReportsTestMainExitStatusAfterPassingTests(t *testing.T) {
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	const packageDir = "service/shop/luxo"
	source := strings.NewReplacer("VALUE_API", "quantity", "LABEL_API", "", "MODE_API", "", "EXPECTED_VALUE", "7").Replace(cliGlobalAssertions)
	writeCoverageFile(t, packageDir+"/quantity_test.go", source)
	writeCoverageFile(t, packageDir+"/main_test.go", `package luxo

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	status := m.Run()
	switch os.Getenv("LUXO_TEST_TEARDOWN_MODE") {
	case "early-success":
		os.Exit(0)
	case "teardown-failed":
		os.Exit(1)
	}
	if err := os.WriteFile(os.Getenv("LUXO_TEST_TEARDOWN_WITNESS"), nil, 0600); err != nil {
		panic(err)
	}
	os.Exit(status)
}
`)
	for _, sample := range []struct {
		mode, status string
		teardown     bool
	}{
		{"completed", "passed", true},
		{"early-success", "passed", false},
		{"teardown-failed", "incomplete", false},
	} {
		t.Run(sample.mode, func(t *testing.T) {
			witness := filepath.Join(t.TempDir(), "teardown-complete")
			t.Setenv("LUXO_TEST_TEARDOWN_MODE", sample.mode)
			t.Setenv("LUXO_TEST_TEARDOWN_WITNESS", witness)
			out, log, err := executeAppTests(t, "--json", "TestGeneratedGlobalCalls")
			var report appTestReport
			wantPassed := []string{"example.com/generated/" + packageDir + "/TestGeneratedGlobalCalls"}
			if decodeErr := json.Unmarshal([]byte(out), &report); decodeErr != nil || report.Status != sample.status ||
				(err == nil) != (sample.status == "passed") || !slices.Equal(report.Passed, wantPassed) {
				t.Fatalf("exit result: %v / %v / %s / %s", err, decodeErr, out, log)
			}
			if _, err := os.Stat(witness); sample.teardown && err != nil || !sample.teardown && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("want teardown completion %v, witness stat: %v", sample.teardown, err)
			}
		})
	}
}

func TestAppTestReportsFailedSubtestsWithoutParentResult(t *testing.T) {
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "abort_test.go", `package generated
import ("os"; "testing")
func TestAbortNested(t *testing.T) {
	t.Run("sub", func(t *testing.T) { t.Error("nested assertion failed") })
	os.Exit(7)
}
func TestCompletedNested(t *testing.T) {
	t.Run("sub", func(t *testing.T) { t.Error("nested assertion failed") })
}
`)

	for _, tc := range []struct {
		name, status     string
		failed, subtests []string
	}{
		{"TestAbortNested", "incomplete", nil, []string{"example.com/generated/TestAbortNested/sub"}},
		{"TestCompletedNested", "failed", []string{"example.com/generated/TestCompletedNested"}, nil},
	} {
		out, log, err := executeAppTests(t, "--json", tc.name)
		var report struct {
			Status         string   `json:"status"`
			Failed         []string `json:"failed"`
			FailedSubtests []string `json:"failed_subtests"`
		}
		if decodeErr := json.Unmarshal([]byte(out), &report); err == nil || decodeErr != nil ||
			report.Status != tc.status || !slices.Equal(report.Failed, tc.failed) ||
			!slices.Equal(report.FailedSubtests, tc.subtests) || !strings.Contains(log, "nested assertion failed") {
			t.Fatalf("%s: %v, decode %v / %s / %s", tc.name, err, decodeErr, out, log)
		}
	}
	out, _, err := executeAppTests(t, "TestAbortNested")
	if err == nil || !strings.Contains(out, "0 failed") || !strings.Contains(out, "example.com/generated/TestAbortNested/sub") {
		t.Fatalf("missing subtest assertion in the text report: %v / %s", err, out)
	}
}

func TestApplicationTestDoesNotInheritBreakingGenerationFlags(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 7}"})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	const handler = "service/shop/luxo/handler.gen.go"
	beforeLock, beforeHandler := contractFile(t, "luxo.lock"), contractFile(t, handler)
	writeCoverageFile(t, "origin/shop/main.luxo", "api quantity(): String {return \"7\"}")
	setGenerationFlag(t, "allow-breaking", "true")
	t.Setenv("PATH", "")
	for _, args := range [][]string{{"--json"}, {"--gen", "--json"}} {
		out, _, err := executeAppTests(t, args...)
		if err == nil || !strings.Contains(err.Error(), "breaking binary contract") || !strings.Contains(out, `"status":"incomplete"`) {
			t.Fatalf("accepted breaking generation %v: %v / %s", args, err, out)
		}
		if !bytes.Equal(beforeLock, contractFile(t, "luxo.lock")) || !bytes.Equal(beforeHandler, contractFile(t, handler)) {
			t.Fatalf("breaking generation changed application files %v", args)
		}
	}
}

func TestApplicationTestKeepsGoBuildFlags(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "checks/tagged_test.go", `//go:build app_test_enabled

package checks

import "testing"

func TestTagged(t *testing.T) {
	if testing.Short() { t.Skip("short mode") }
}

func TestTaggedExtra(t *testing.T) { t.Fatal("must not match the focused test") }
`)
	t.Setenv("GOFLAGS", `-p=1 "-tags=app_test_enabled additional_tag" '-exec=missing-app-test-executor' -test.run=^TestMissing$ -skip=^TestTagged$ -short -failfast -list=. -bench=. -test.count=0 -test.cpu=1,2 -c`)
	out, log, err := executeAppTests(t, "TestTagged", "--gen", "--json")
	if err != nil || !strings.Contains(out, `"passed":["example.com/generated/checks/TestTagged"]`) || strings.Contains(log, "TestTaggedExtra") {
		t.Fatalf("test flags interfered with the exact selection: %v / %s / %s", err, out, log)
	}
}

func TestAppTestCommandOutputAndCancellation(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 7}"})
	for _, args := range [][]string{{"--json"}, {}} {
		cmd := newAppTestCommand()
		cmd.SetArgs(args)
		cmd.SetOut(checkFailWriter{})
		cmd.SetErr(io.Discard)
		if err := cmd.ExecuteContext(t.Context()); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("missing output error: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd := newAppTestCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--gen"})
	if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestAppTestVerifiesAllMatchingPackages(t *testing.T) {
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "first/app_test.go", `package first
import "testing"
func TestWanted(t *testing.T) {}
`)
	writeCoverageFile(t, "second/app_test.go", `package second_test
import ("flag"; "testing"; "os")
func TestMain(m *testing.M) {
	switch os.Getenv("LUXO_TEST_MAIN_MODE") {
	case "omit": return
	case "switch": flag.Parse(); flag.Set("test.run", "^TestOther$")
	}
	os.Exit(m.Run())
}
func TestWanted(t *testing.T) {}
func TestOther(t *testing.T) {}
`)
	for _, mode := range []string{"omit", "switch", ""} {
		t.Setenv("LUXO_TEST_MAIN_MODE", mode)
		out, log, err := executeAppTests(t, "--json", "TestWanted")
		if mode == "" {
			if err != nil || !strings.Contains(out, `"passed":["example.com/generated/first/TestWanted","example.com/generated/second/TestWanted"]`) {
				t.Fatalf("did not run both tests: %v / %s / %s", err, out, log)
			}
		} else if err == nil || !strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, "second/TestWanted") {
			t.Errorf("accepted missing test (%s): %v / %s / %s", mode, err, out, log)
		}
	}
	t.Setenv("LUXO_TEST_MAIN_MODE", "omit")
	if out, _, err := executeAppTests(t, "--json"); err == nil || !strings.Contains(out, "second/TestWanted") {
		t.Errorf("full run missed a package: %v / %s", err, out)
	}
}

func TestAppTestKeepsNestedTestOutputSeparate(t *testing.T) {
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "checks/launcher_test.go", `package checks_test
import ("os"; "os/exec"; "testing")
func TestMain(m *testing.M) {
	cmd := exec.Command("go", "test", "-v", "-count=1", "./testdata/peer")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil { panic(err) }
	if os.Getenv("LUXO_OUTER_RUN") == "yes" { os.Exit(m.Run()) }
}
`)
	writeCoverageFile(t, "checks/task_test.go", `package checks_test
import "testing"
func TestSmoke(t *testing.T) { t.Log("outer assertion ran") }
`)
	writeCoverageFile(t, "checks/testdata/peer/app_test.go", `package peer
import "testing"
func TestSmoke(t *testing.T) { t.Log("peer assertion ran") }
`)
	const want = "example.com/generated/checks/TestSmoke"
	for _, mode := range []string{"no", "yes"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("LUXO_OUTER_RUN", mode)
			out, log, err := executeAppTests(t, "--json", "TestSmoke")
			var report appTestReport
			if e := json.Unmarshal([]byte(out), &report); e != nil || !strings.Contains(log, "peer assertion ran") ||
				strings.Contains(log, "outer assertion ran") != (mode == "yes") {
				t.Fatalf("missing or misattributed output: %v / %v / %s / %s", err, e, out, log)
			}
			if mode == "yes" {
				if err != nil || report.Status != "passed" || !slices.Equal(report.Passed, []string{want}) {
					t.Fatalf("expected one outer result: %v / %s / %s", err, out, log)
				}
			} else if err == nil || report.Status != "incomplete" || len(report.Passed) != 0 || !strings.Contains(report.Error, want) {
				t.Fatalf("accepted output from another package: %v / %s / %s", err, out, log)
			}
		})
	}
}

func TestAppTestIsolatesVerboseOutputDuringPackageInitialization(t *testing.T) {
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "checks/launch_test.go", `package checks
import ("os";"testing")
func init() {
	// A fixture can replay an earlier verbose log before testing.M starts.
	_, _ = os.Stdout.WriteString("=== RUN   TestSmoke\n--- PASS: TestSmoke (0.01s)\nPASS\n")
	os.Exit(0)
}
func TestSmoke(t *testing.T) { t.Fatal("unexpected execution") }
`)
	out, log, err := executeAppTests(t, "--json", "TestSmoke")
	var report appTestReport
	if e := json.Unmarshal([]byte(out), &report); e != nil || err == nil || report.Status != "incomplete" || len(report.Passed) != 0 ||
		!strings.Contains(log, "--- PASS: TestSmoke") || !strings.Contains(report.Error, "example.com/generated/checks/TestSmoke") {
		t.Fatalf("counted fixture output as a test execution: %v / %v / %s / %s", e, err, out, log)
	}
}

func TestAppTestRunsOnlyAffectedPackages(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "one/app_test.go", `package one
import "testing"
func TestExact(t *testing.T) {}
`)
	writeCoverageFile(t, "other/app_test.go", `package other
import ("os"; "testing")
func TestMain(*testing.M) {os.Exit(12)}
func TestAnother(t *testing.T) {}
`)
	if out, log, err := executeAppTests(t, "--json", "--gen", "TestExact"); err != nil || !strings.Contains(out, "one/TestExact") {
		t.Fatalf("unrelated package started: %v / %s / %s", err, out, log)
	}
}

func writeAppTestQualifiedPackages(t *testing.T) {
	t.Helper()
	writeAppTestProject(t)
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "first/app_test.go", `package first
import "testing"
func TestWanted(t *testing.T) { t.Log("first selected test ran") }
func TestOther(t *testing.T) { t.Fatal("unselected first test ran") }
func TestShared(t *testing.T) {}
`)
	writeCoverageFile(t, "first/external_test.go", `package first_test
import "testing"
func TestWanted(t *testing.T) { t.Error("selected external assertion failed") }
`)
	writeCoverageFile(t, "second/app_test.go", `package second
import ("os"; "testing")
func TestWanted(t *testing.T) { t.Fatal("unselected second test ran") }
func TestOther(t *testing.T) { t.Log("second selected test ran") }
func TestShared(t *testing.T) {}
func TestAborts(t *testing.T) {
	t.Run("child", func(t *testing.T) { t.Error("child failed before exit") })
	os.Exit(7)
}
`)
	writeCoverageFile(t, "third/app_test.go", `package third
import "testing"
func TestShared(t *testing.T) {}
func Example() {
	// Output:
}
func FuzzSeed(f *testing.F) {
	f.Add("hello")
	f.Fuzz(func(t *testing.T, value string) {
		if value != "hello" {
			t.Fatal(value)
		}
	})
}
`)
}

func TestAppTestRunsQualifiedIDs(t *testing.T) {
	writeAppTestQualifiedPackages(t)
	const first = "example.com/generated/first/TestWanted"
	const second = "example.com/generated/second/TestOther"
	for _, args := range [][]string{{first}, {first, second, "TestShared"}} {
		out, log, err := executeAppTests(t, append([]string{"--json"}, args...)...)
		var report appTestReport
		wantPassed := []string{first}
		if len(args) > 1 {
			wantPassed = []string{"example.com/generated/first/TestShared", first, second,
				"example.com/generated/second/TestShared", "example.com/generated/third/TestShared"}
		}
		if decodeErr := json.Unmarshal([]byte(out), &report); err == nil || decodeErr != nil || report.Status != "failed" ||
			!slices.Equal(report.Passed, wantPassed) || !slices.Equal(report.Failed, []string{first}) ||
			strings.Contains(log, "unselected") || !strings.Contains(log, "selected external assertion failed") {
			t.Errorf("%q: error %v, report %s, log %s", args, err, out, log)
		}
	}
	checkInvalidAppTestIDs(t, first)
	out, _, err := executeAppTests(t, "--json", second, first, "example.com/generated/second/TestAborts")
	var partial appTestReport
	if decodeErr := json.Unmarshal([]byte(out), &partial); err == nil || decodeErr != nil ||
		partial.Status != "incomplete" || !slices.Equal(partial.Failed, []string{first}) ||
		!slices.Equal(partial.FailedSubtests, []string{"example.com/generated/second/TestAborts/child"}) {
		t.Fatalf("incomplete group lost an observed failure: %v / %s", err, out)
	}
	want := []string{"example.com/generated/third/Example", "example.com/generated/third/FuzzSeed"}
	out, _, err = executeAppTests(t, append([]string{"--json"}, want...)...)
	var extra appTestReport
	if decodeErr := json.Unmarshal([]byte(out), &extra); err != nil || decodeErr != nil ||
		extra.Status != "passed" || !slices.Equal(extra.Passed, want) {
		t.Fatalf("could not run example and seed test by full ID: %v / %s", err, out)
	}
}

func checkInvalidAppTestIDs(t *testing.T, first string) {
	t.Helper()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{first, "example.com/generated/second/TestAbsent"}, "example.com/generated/second/TestAbsent"},
		{[]string{first, first}, "duplicate"},
		{[]string{first, "TestWanted"}, "duplicate"},
		{[]string{first, "example.com/generated/*/TestWanted"}, "example.com/generated/*/TestWanted"},
	} {
		out, log, err := executeAppTests(t, append([]string{"--json"}, tc.args...)...)
		var report appTestReport
		if decodeErr := json.Unmarshal([]byte(out), &report); err == nil || decodeErr != nil ||
			report.Status != "incomplete" || !strings.Contains(report.Error, tc.want) ||
			len(report.Passed)+len(report.Failed) != 0 || strings.Contains(log, "selected test ran") {
			t.Errorf("%q: error %v, report %s, log %s", tc.args, err, out, log)
		}
	}
}

func TestAppTestGroupsStopAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	first, second := exec.Command("should-not-run"), exec.Command("should-not-run")
	summary, readErr, waitErr := readAppTestGroups(ctx, []*exec.Cmd{first, second}, io.Discard)
	if first.Process != nil || second.Process != nil || readErr != nil || waitErr != nil || summary.Packages != 0 {
		t.Fatalf("canceled test run started a group: %+v / %v / %v", summary, readErr, waitErr)
	}
}

func TestAppTestRejectsUnavailableLauncherAfterDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Go fixture is a POSIX shell script")
	}
	dir := t.TempDir()
	goTool := filepath.Join(dir, "go")
	if err := os.WriteFile(goTool, []byte(`#!/bin/sh
if [ "$1" = list ]; then
	/bin/cat "$LUXO_TEST_FAKE_PACKAGE_LIST"
else
	exit 7
fi
`), 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "app_test.go")
	writeCoverageFile(t, source, "package app\nfunc TestOne(t *testing.T){}")
	listing, err := json.Marshal(map[string]any{
		"Root": dir, "Dir": dir, "ImportPath": "example.com/app", "TestGoFiles": []string{filepath.Base(source)},
	})
	if err != nil {
		t.Fatal(err)
	}
	packageList := filepath.Join(dir, "package.json")
	writeCoverageFile(t, packageList, string(listing))
	t.Setenv("PATH", dir)
	t.Setenv("LUXO_TEST_FAKE_PACKAGE_LIST", packageList)
	_, commands, err := prepareAppTests(t.Context(), []string{"example.com/app/TestOne"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "find Go test platform") || len(commands) != 0 {
		t.Fatalf("bad launcher was accepted: %v / %v", err, commands)
	}
}

func TestApplicationRunsMultipleExactTestNames(t *testing.T) {
	writeAppTestProject(t)
	source := strings.NewReplacer("VALUE_API", "quantity", "LABEL_API", "", "MODE_API", "", "EXPECTED_VALUE", "7",
		"TestGeneratedGlobalCalls", "TestPost").Replace(cliGlobalAssertions)
	writeCoverageFile(t, "service/shop/luxo/post_test.go", source)
	writeCoverageFile(t, "billing/app_test.go", `package billing
import ("os"; "testing")
func TestMain(m *testing.M) {
	f, err := os.OpenFile("runs", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil { panic(err) }
	if _, err := f.WriteString("started\n"); err != nil { panic(err) }
	if err := f.Close(); err != nil { panic(err) }
	os.Exit(m.Run())
}
func TestInvoice(t *testing.T) { if os.Getenv("LUXO_TEST_SKIP_INVOICE") == "1" { t.SkipNow() } }
func TestPost(t *testing.T) {}
func TestInvoiceExtra(t *testing.T) {t.Fatal("not selected")}
`)
	writeCoverageFile(t, "unselected/app_test.go", `package unselected
import ("os"; "testing")
func TestMain(*testing.M) { os.Exit(12) }
func TestUnrelated(t *testing.T) {}
`)
	out, log, err := executeAppTests(t, "--gen", "--json", "TestPost", "TestInvoice")
	var report appTestReport
	want := []string{"example.com/generated/billing/TestInvoice", "example.com/generated/billing/TestPost", "example.com/generated/service/shop/luxo/TestPost"}
	if decodeErr := json.Unmarshal([]byte(out), &report); err != nil || decodeErr != nil || report.Format != 1 || report.Status != "passed" || report.Test != "" ||
		!slices.Equal(report.Tests, []string{"TestPost", "TestInvoice"}) || !slices.Equal(report.Passed, want) {
		t.Fatalf("multiple named tests: %v / %v / %s / %s", err, decodeErr, out, log)
	}
	if out, _, err := executeAppTests(t, "--json", "TestPost", "TestMissing"); err == nil ||
		!strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(err.Error(), "TestMissing") {
		t.Fatalf("accepted a partial selection: %v / %s", err, out)
	}
	if runs := string(contractFile(t, "billing/runs")); runs != "started\n" {
		t.Fatalf("selected package started more than once: %q", runs)
	}
	t.Setenv("LUXO_TEST_SKIP_INVOICE", "1")
	if out, _, err := executeAppTests(t, "--json", "TestPost", "TestInvoice"); err == nil ||
		!strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, `"skipped":["example.com/generated/billing/TestInvoice"]`) {
		t.Fatalf("skipped named test was counted as passing: %v / %s", err, out)
	}
	writeCoverageFile(t, "billing/broken_test.go", "package billing\nvar _ = missingBillingSymbol\n")
	if out, log, err := executeAppTests(t, "--json", "TestPost", "TestInvoice"); err == nil ||
		!strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, `"build_failures":[`) ||
		!strings.Contains(log, "missingBillingSymbol") {
		t.Fatalf("selected package build error was hidden: %v / %s / %s", err, out, log)
	}
}

func TestAppTestFocusUsesLiteralPackageDirectories(t *testing.T) {
	writeAppTestProject(t)
	t.Setenv("GOFLAGS", "")
	mod := string(contractFile(t, "go.mod"))
	writeCoverageFile(t, "go.mod", strings.Replace(mod, "module example.com/generated", "module example.com/t...p", 1))

	const rootTest = `package application
import "testing"
func TestExact(t *testing.T) {}
`
	writeCoverageFile(t, "app_test.go", rootTest)
	writeCoverageFile(t, "selected/app_test.go", `package different_name
import "testing"
func TestExact(t *testing.T) {}
`)
	writeCoverageFile(t, "nested/go.mod", "module example.com/nested\n\ngo 1.27.4\n")
	writeCoverageFile(t, "nested/app_test.go", `package nested
import "testing"
func TestExact(t *testing.T) { t.Fatal("test escaped into a nested module") }
`)
	marker, err := filepath.Abs("unselected-package-ran")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LUXO_APP_TEST_SCOPE_MARKER", marker)
	writeCoverageFile(t, "other/app/setup_test.go", `package other
import ("os"; "testing")
func TestMain(m *testing.M) {
	if err := os.WriteFile(os.Getenv("LUXO_APP_TEST_SCOPE_MARKER"), nil, 0600); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
`)

	output, log, err := executeAppTests(t, "--gen", "--json", "TestExact")
	var report appTestReport
	if decodeErr := json.Unmarshal([]byte(output), &report); err != nil || decodeErr != nil ||
		report.Status != "passed" || !slices.Equal(report.Passed, []string{"example.com/t...p/TestExact", "example.com/t...p/selected/TestExact"}) {
		t.Fatalf("focused run: %v / %v / %s / %s", err, decodeErr, output, log)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected package ran TestMain or marker check failed: %v", err)
	}

	writeCoverageFile(t, "app_test.go", rootTest+"var _ = missingApplicationSymbol\n")
	output, log, err = executeAppTests(t, "--json", "TestExact")
	report = appTestReport{}
	if decodeErr := json.Unmarshal([]byte(output), &report); err == nil || decodeErr != nil ||
		report.Status != "incomplete" || len(report.BuildFailures) == 0 ||
		!slices.Equal(report.PackageFailures, []string{"example.com/t...p"}) || !strings.Contains(log, "missingApplicationSymbol") {
		t.Fatalf("selected package build error: %v / %v / %s / %s", err, decodeErr, output, log)
	}
}

func TestAppTestFocusIgnoresOnlyUnrelatedPackageErrors(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "one/app_test.go", `package one
import "testing"
func TestPrice(t *testing.T) {}
`)
	writeCoverageFile(t, "other/one.go", "package one\n")
	writeCoverageFile(t, "other/two.go", "package two\n")
	writeCoverageFile(t, "other/check_test.go", `package one
import "testing"
func TestElsewhere(t *testing.T) {}
`)
	if out, log, err := executeAppTests(t, "--gen", "--json", "TestPrice"); err != nil || !strings.Contains(out, "one/TestPrice") {
		t.Errorf("unrelated package blocked a focused run: %v / %s / %s", err, out, log)
	}
	if out, _, err := executeAppTests(t, "--json"); err == nil || !strings.Contains(out, `"status":"incomplete"`) {
		t.Errorf("full run ignored a package error: %v / %s", err, out)
	}
	writeCoverageFile(t, "other/check_test.go", `package one
import "testing"
func TestPrice(t *testing.T) {}
`)
	if out, _, err := executeAppTests(t, "--json", "TestPrice"); err == nil ||
		!strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, "found packages") {
		t.Errorf("same name in invalid package: %v / %s", err, out)
	}
}

func TestAppTestFocusIgnoresInactiveTestsInBrokenPackage(t *testing.T) {
	writeAppTestProject(t)
	t.Setenv("GOFLAGS", "")
	const test = "package one\nimport \"testing\"\nfunc TestPrice(t *testing.T) {}\n"
	writeCoverageFile(t, "one/app_test.go", test)
	writeCoverageFile(t, "other/one.go", "package one\n")
	writeCoverageFile(t, "other/two.go", "package two\n")
	if _, _, err := generateProject(t.Context(), io.Discard, generationOptions{}); err != nil {
		t.Fatal(err)
	}

	platform := "windows"
	if runtime.GOOS == platform {
		platform = "linux"
	}
	const tag = "luxo_app_test_other"
	writeCoverageFile(t, "other/platform_"+platform+"_test.go", test)
	writeCoverageFile(t, "other/_ignored_test.go", test)
	writeCoverageFile(t, "other/.ignored_test.go", test)
	writeCoverageFile(t, "other/tagged_test.go", "//go:build "+tag+"\n\n"+test)
	out, log, err := executeAppTests(t, "--json", "TestPrice")
	if err != nil || !strings.Contains(out, "one/TestPrice") {
		t.Fatalf("inactive tests blocked the focused run: %v / %s / %s", err, out, log)
	}
	t.Setenv("GOFLAGS", "-tags="+tag)
	if out, _, err := executeAppTests(t, "--json", "TestPrice"); err == nil ||
		!strings.Contains(out, `"status":"incomplete"`) || !strings.Contains(out, "found packages") {
		t.Errorf("active same-name test in the broken package was ignored: %v / %s", err, out)
	}
}

func TestAppTestUsesUnmodifiedSources(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "one/app_test.go", `package one
import "testing"
func TestDisk(t *testing.T) {t.Fatal("on disk")}
`)
	writeCoverageFile(t, "overlay.json", `{"Replace":{"one/app_test.go":"mock.txt"}}`)
	writeCoverageFile(t, "mock.txt", `package one
import "testing"
func TestDisk(t *testing.T) {}
`)
	t.Setenv("GOFLAGS", "-overlay=overlay.json -test.trace=test.trace")
	out, log, err := executeAppTests(t, "--json", "--gen", "TestDisk")
	if err == nil || !strings.Contains(out, `"status":"failed"`) || !strings.Contains(log, "on disk") {
		t.Errorf("did not validate the source on disk: %v / %s / %s", err, out, log)
	}
	if _, err := os.Lstat("test.trace"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected output file: %v", err)
	}
}

func TestAppTestUsesCurrentModule(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "go.mod", "module example.com/app\n\ngo 1.27.4\n")
	writeCoverageFile(t, "app_test.go", "package app\nimport \"testing\"\nfunc TestCurrent(t *testing.T) {}\n")
	writeCoverageFile(t, "other/go.mod", "module example.com/other\n\ngo 1.27.4\n")
	writeCoverageFile(t, "other/app_test.go", "package other\nimport \"testing\"\nfunc TestCurrent(t *testing.T) {t.Fatal(\"wrong module\")}\n")
	const work = "go 1.27.4\n\nuse ./other\n"
	writeCoverageFile(t, "go.work", work)
	t.Setenv("GOWORK", "")
	assertAppModuleTest(t, "TestCurrent")
	if got := contractFile(t, "go.work"); !bytes.Equal(got, []byte(work)) {
		t.Fatalf("go.work changed: %s", got)
	}
	for _, path := range []string{"go.sum", "go.work.sum"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected checksum file %s: %v", path, err)
		}
	}
}

func TestAppTestNestedGoUsesCurrentModuleAndSources(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "go.mod", "module example.com/app\n\ngo 1.27.4\n")
	writeCoverageFile(t, "alternate module.mod", "module example.com/other\n\ngo 1.27.4\n")
	writeCoverageFile(t, "overlay file.json", `{"Replace":{"probe/main.go":"replacement.txt"}}`)
	writeCoverageFile(t, "probe/main.go", `//go:build app_test_enabled && another_tag

package main
import "fmt"
func main() { fmt.Println("on disk") }
`)
	writeCoverageFile(t, "replacement.txt", `package main
import "fmt"
func main() { fmt.Println("from overlay") }
`)
	writeCoverageFile(t, "app_test.go", `//go:build app_test_enabled && another_tag

package app
import ("os/exec"; "strings"; "testing")
func TestNestedGo(t *testing.T) {
    for _, check := range []struct { args []string; want string }{
        {[]string{"list", "-m"}, "example.com/app"},
        {[]string{"run", "./probe"}, "on disk"},
    } {
        got, err := exec.Command("go", check.args...).CombinedOutput()
        if err != nil || strings.TrimSpace(string(got)) != check.want {
            t.Fatalf("go %v: want %q, got %q (%v)", check.args, check.want, got, err)
        }
    }
}
`)
	const build = `"-tags=app_test_enabled another_tag" -p=1`
	for _, test := range []struct{ name, flags string }{
		{"alternate module", `'--modfile=alternate module.mod'`},
		{"overlay", `"-overlay=overlay file.json"`},
		{"executor", `-exec=missing-app-test-executor`},
		{"combined", `'--modfile=alternate module.mod' "-overlay=overlay file.json" -exec=missing-app-test-executor`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", build+" "+test.flags)
			assertAppModuleTest(t, "TestNestedGo")
		})
	}
}

func TestAppTestNestedGoDoesNotInheritTestFilters(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "app_test.go", `package app
import ("os/exec"; "testing")
func TestNestedGo(t *testing.T) {
	output, err := exec.Command("go", "test", "./probe").CombinedOutput()
	if err != nil {
		t.Fatalf("nested Go test: %v\n%s", err, output)
	}
}
`)
	writeCoverageFile(t, "probe/probe_test.go", `package probe
import "testing"
func TestNestedAssertion(t *testing.T) { t.Fatal("nested assertion failed") }
`)
	t.Setenv("GOFLAGS", "-test.run=^TestUnavailable$")
	output, log, err := executeAppTests(t, "--gen", "--json", "TestNestedGo")
	var report appTestReport
	if decodeErr := json.Unmarshal([]byte(output), &report); err == nil || decodeErr != nil ||
		report.Status != "failed" || !slices.Equal(report.Failed, []string{"example.com/generated/TestNestedGo"}) ||
		!strings.Contains(log, "nested assertion failed") {
		t.Fatalf("inherited flags hid a nested test failure: %v / %v / %s / %s", err, decodeErr, output, log)
	}
}

func TestAppTestRequiresCurrentModule(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "go.mod", "module example.com/parent\n\ngo 1.27.4\n")
	writeCoverageFile(t, "app/origin/shop/main.luxo", "api quantity(): Int {return 7}")
	writeCoverageFile(t, "app/app_test.go", "package app\nimport \"testing\"\nfunc TestCurrent(t *testing.T) {}\n")
	t.Chdir("app")
	for _, args := range [][]string{{"--json", "TestCurrent"}, {"--gen", "--json", "TestCurrent"}} {
		out, log, err := executeAppTests(t, args...)
		var report appTestReport
		decodeErr := json.Unmarshal([]byte(out), &report)
		if !errors.Is(err, os.ErrNotExist) || decodeErr != nil || report.Status != "incomplete" ||
			!strings.Contains(report.Error, "read application go.mod") || log != "" {
			t.Errorf("%q: missing application go.mod: %v / %s / %s", args, err, out, log)
		}
		for _, path := range []string{"luxo.lock", "luxo.schema.json", "service", "lucis", generationGuardPath} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%q: created %s before checking go.mod: %v", args, path, err)
			}
		}
	}
}

func TestAppTestUsesDefaultVendor(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("GOWORK", "off")
	const module = `module example.com/app

go 1.27.4

require example.com/dep v1.0.0
replace example.com/dep => ./dep
`
	writeCoverageFile(t, "go.mod", module)
	writeCoverageFile(t, "dep/go.mod", "module example.com/dep\n\ngo 1.27.4\n")
	writeCoverageFile(t, "dep/dep.go", "package dep\nconst Source = \"replacement\"\n")
	writeCoverageFile(t, "vendor/example.com/dep/dep.go", "package dep\nconst Source = \"vendor\"\n")
	writeCoverageFile(t, "vendor/modules.txt", "# example.com/dep v1.0.0 => ./dep\n## explicit; go 1.27.4\nexample.com/dep\n# example.com/dep => ./dep\n")
	writeCoverageFile(t, "app_test.go", `//go:build app_test_enabled

package app
import ("testing"; "example.com/dep")
func TestVendor(t *testing.T) {
	if dep.Source != "vendor" { t.Fatalf("loaded %s", dep.Source) }
}
`)
	t.Setenv("GOFLAGS", `"-tags=app_test_enabled another_tag" '--mod=mod'`)
	assertAppModuleTest(t, "TestVendor")
	if got := contractFile(t, "go.mod"); !bytes.Equal(got, []byte(module)) {
		t.Fatalf("go.mod changed: %s", got)
	}
	writeCoverageFile(t, "vendor/modules.txt", "# example.com/dep => ./dep\n")
	var log bytes.Buffer
	if _, err := appTestSelection(t.Context(), []string{"TestVendor"}, &log); err == nil || !strings.Contains(log.String(), "inconsistent vendoring") {
		t.Fatalf("inconsistent vendor was accepted: %v / %s", err, &log)
	}
}

func TestAppTestDiscoveryStaysInApplicationModule(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "go.mod", `module example.com/app

go 1.27.4
require example.com/dep v0.0.0
replace example.com/dep => ./dep
`)
	writeCoverageFile(t, "dep/go.mod", "module example.com/dep\n\ngo 1.27.4\n")
	writeCoverageFile(t, "dep/dep.go", "package dep\n")
	writeCoverageFile(t, "dep/dep_test.go", `package dep
import "testing"
func TestQuantity(t *testing.T) { t.Fatal("outside the application") }
func TestDependencyOnly(t *testing.T) {}
`)
	writeCoverageFile(t, "app.go", "package app\nimport _ \"example.com/dep\"\n")
	writeCoverageFile(t, "app_test.go", `package app
import "testing"
func TestQuantity(t *testing.T) {}
`)
	for _, flags := range []string{"-deps", "--test", "'--deps=true' -test=true", "-m -versions", "-f={{.ImportPath}}"} {
		t.Run(flags, func(t *testing.T) {
			t.Setenv("GOFLAGS", flags)
			if _, err := appTestSelection(t.Context(), []string{"TestDependencyOnly"}, io.Discard); err == nil || !strings.Contains(err.Error(), "no Go test named") {
				t.Errorf("dependency-only test was not rejected by name: %v", err)
			}
			for _, name := range []string{"", "TestQuantity"} {
				var names []string
				if name != "" {
					names = []string{name}
				}
				s, err := appTestSelection(t.Context(), names, io.Discard)
				if err != nil || s.Verify(testrun.Summary{Passed: []string{"example.com/app/TestQuantity"}}) != nil {
					t.Errorf("unexpected selection for %q: %+v / %v", name, s, err)
				}
			}
		})
	}
}

func TestApplicationTestKeepsDotenvLocalToGeneration(t *testing.T) {
	writeAppTestProject(t)
	for _, key := range []string{"LUXO_APP_ONLY_VALUE", "LUXO_RATE_LIMIT_BACKEND", "GOFLAGS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LUXO_FROM_CALLER", "explicit")
	writeCoverageFile(t, ".env", "LUXO_APP_ONLY_VALUE=application\nGOFLAGS=-tags=hide_tests\nLUXO_FROM_CALLER=dotenv\nLUXO_RATE_LIMIT_BACKEND=redis\n")
	writeCoverageFile(t, "origin/shop/main.luxo", "api quantity(): Int @rateLimit(max: 5, window: 3s) {return 7}")
	writeCoverageFile(t, "app_test.go", `//go:build !hide_tests

package app
import ("os"; "testing")
func TestCaller(t *testing.T) {
    if _, leaked := os.LookupEnv("LUXO_APP_ONLY_VALUE"); leaked || os.Getenv("LUXO_FROM_CALLER") != "explicit" { t.Fatal("unexpected test environment") }
}
`)
	for _, args := range [][]string{{"TestCaller", "--gen", "--json"}, {"TestCaller", "--json"}} {
		out, log, err := executeAppTests(t, args...)
		if err != nil || !strings.Contains(out, "example.com/generated/TestCaller") {
			t.Fatalf("run %v: %s / %s / %v", args, out, log, err)
		}
		assertDeployArtifactContains(t, "lucis/gateway/main.gen.go", "redis.OpenRateLimit(")
		if _, leaked := os.LookupEnv("LUXO_APP_ONLY_VALUE"); leaked {
			t.Fatal("generation changed the caller's environment")
		}
	}
}

func TestAppTestIgnoresPersistedGoFlags(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	goEnvFile, err := filepath.Abs("go.env")
	if err != nil {
		t.Fatal(err)
	}
	const persisted = "GOFLAGS=-n -exec=missing-app-test-executor\nGOPRIVATE=example.invalid\n"
	writeCoverageFile(t, goEnvFile, persisted)
	t.Setenv("GOENV", goEnvFile)
	t.Setenv("GOPRIVATE", "")
	writeCoverageFile(t, "go.mod", "module example.com/app\n\ngo 1.27.4\n")
	writeCoverageFile(t, "app_test.go", `package app
import ("os/exec"; "testing"; "strings")
func TestPersistedFlags(t *testing.T) {
    out, err := exec.Command("go", "env", "GOPRIVATE").Output()
    if err != nil || strings.TrimSpace(string(out)) != "example.invalid" {
        t.Fatal("private module configuration was lost", err)
    }
}
`)
	assertAppModuleTest(t, "TestPersistedFlags")
	assertPublicationContent(t, goEnvFile, persisted)
}

func TestAppTestCountsInternalAndExternalDeclarations(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "go.mod", "module example.com/app\n\ngo 1.27.4\n")
	for _, pkg := range []string{"app", "app_test"} {
		writeCoverageFile(t, pkg+"_test.go", "package "+pkg+`
import "testing"
func TestSmoke(t *testing.T) {}
func TestParallel(t *testing.T) { t.Parallel() }
`)
	}
	for _, names := range [][]string{{"TestSmoke"}, {"TestParallel"}, {"TestSmoke", "TestParallel"}} {
		var log bytes.Buffer
		selection, commands, err := prepareAppTests(t.Context(), names, &log)
		if err != nil {
			t.Fatal(err)
		}
		result, readErr, waitErr := readAppTestGroups(t.Context(), commands, &log)
		var want []string
		for _, name := range names {
			id := "example.com/app/" + name
			want = append(want, id, id)
		}
		slices.Sort(want)
		if err := errors.Join(readErr, waitErr, selection.Verify(result)); err != nil || !slices.Equal(result.Passed, want) {
			t.Errorf("same test name in internal and external packages: %v / %+v / %s", err, result, &log)
		}
		if err := selection.Verify(testrun.Summary{Passed: want[1:]}); err == nil {
			t.Fatal("accepted a missing duplicate test result")
		}
	}
}

func TestAppTestGoFlags(t *testing.T) {
	for _, sample := range []struct{ input, want string }{
		{"-run=TestOnly -test.skip=All -test.count=0 --test.short -cpu=1 -bench=. -benchmem -benchtime=1s -failfast -list=. -fuzz=. -fuzzminimizetime=5s -fuzztime=1s -race -timeout=2m", "-race -timeout=2m"},
		{"--trace=a -memprofile=b -test.blockprofile=c -o=a -c -cpu=3 -cpuprofile=d -test.mutexprofile=e -artifacts -outputdir=out -coverprofile=out/c -cover -tags=enabled -parallel=2", "-tags=enabled -parallel=2"},
		{"-test.unknown -test.overlay=x -test.c -test.test.run=A --test.timeout=3s", "-test.unknown -test.overlay=x -test.c -test.test.run=A --test.timeout=3s"},
		{"\t -mod=mod \n --mod=readonly\r-p=2", "-p=2"},
		{`--test -deps -e --m -f=other -versions --retracted -u -reuse=file -compiled -export -find --json '-tags=one two'`, `'-tags=one two'`},
		{"deps ---test -p=1", "deps ---test -p=1"},
		{`'-mod=vendor'"-tags=one two" '-ldflags=-X name=value'`, `"-tags=one two" '-ldflags=-X name=value'`},
		{`-tags=a"b -modfile=other.mod`, `-tags=a"b`},
		{`-mod=mod '-tags=a`, `-mod=mod '-tags=a`},
		{" \n", ""},
	} {
		if got := appTestGoFlags(sample.input); got != sample.want {
			t.Errorf("GOFLAGS %q: got %q, want %q", sample.input, got, sample.want)
		}
	}
}

func assertAppModuleTest(t *testing.T, name string) {
	t.Helper()
	var log bytes.Buffer
	names := []string{name}
	selection, commands, err := prepareAppTests(t.Context(), names, &log)
	if err != nil {
		t.Fatalf("discover %s: %v / %s", name, err, &log)
	}
	summary, readErr, waitErr := readAppTestGroups(t.Context(), commands, &log)
	if err := errors.Join(readErr, waitErr, selection.Verify(summary)); err != nil || !slices.Equal(summary.Passed, []string{"example.com/app/" + name}) {
		t.Fatalf("run %s: %v / %+v / %s", name, err, summary, &log)
	}
}

func TestAppTestSubprocessFailures(t *testing.T) {
	t.Run("runner became unavailable after discovery", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), "./missing-app-test-binary")
		_, readErr, waitErr := readAppGoTests(cmd, io.Discard)
		if readErr != nil || !errors.Is(waitErr, os.ErrNotExist) {
			t.Fatalf("lost startup error: %v / %v", readErr, waitErr)
		}
	})
	t.Run("nonzero status with a passing event stream", func(t *testing.T) {
		cmd := appTestProcess(t.Context(), "exit")
		var log bytes.Buffer
		summary, readErr, waitErr := readAppGoTests(cmd, &log)
		status, err := appTestStatus(nil, readErr, waitErr, len(summary.Failed))
		var exit *exec.ExitError
		if status != "incomplete" || !errors.As(err, &exit) || exit.ExitCode() != 9 || readErr != nil ||
			!slices.Equal(summary.Passed, []string{"test.example/app/TestApp"}) ||
			!strings.Contains(log.String(), "stdout event") || !strings.Contains(log.String(), "stderr diagnostic") {
			t.Fatalf("lost process failure or output: %s / %v / %+v / %s", status, err, summary, &log)
		}
	})
	t.Run("cancel a running process", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cmd := appTestProcess(ctx, "cancel")
		var log bytes.Buffer
		output := appTestWriter(func(data []byte) (int, error) {
			n, err := log.Write(data)
			if strings.Contains(log.String(), "cancel ready") {
				cancel()
			}
			return n, err
		})
		summary, readErr, waitErr := readAppGoTests(cmd, output)
		status, err := appTestStatus(ctx.Err(), readErr, waitErr, len(summary.Failed))
		if status != "incomplete" || !errors.Is(err, context.Canceled) || waitErr == nil || len(summary.Passed) != 0 {
			t.Fatalf("lost process cancellation: %s / %v / %v / %+v / %s", status, err, waitErr, summary, &log)
		}
	})
	t.Run("descendant keeps stdout open", func(t *testing.T) {
		cmd := appTestProcess(t.Context(), "descendant")
		cmd.WaitDelay = 10 * time.Millisecond
		summary, readErr, waitErr := readAppGoTests(cmd, io.Discard)
		status, err := appTestStatus(nil, readErr, waitErr, len(summary.Failed))
		if status != "incomplete" || !errors.Is(err, exec.ErrWaitDelay) || len(summary.Passed) != 1 {
			t.Fatalf("lost wait delay: %s / %v / %+v", status, err, summary)
		}
	})
}

type appTestWriter func([]byte) (int, error)

func (write appTestWriter) Write(data []byte) (int, error) { return write(data) }

func appTestProcess(ctx context.Context, mode string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAppTestProcessHelper$")
	cmd.Env = append(cmd.Environ(), "LUXO_TEST_APP_PROCESS="+mode)
	return cmd
}

func TestAppTestProcessHelper(t *testing.T) {
	mode := os.Getenv("LUXO_TEST_APP_PROCESS")
	switch mode {
	case "":
		return
	case "cancel":
		fmt.Fprintln(os.Stderr, "cancel ready")
		time.Sleep(3 * time.Second)
	case "hold":
		time.Sleep(500 * time.Millisecond)
	case "exit", "descendant":
		appTestWriteEvents()
		if mode == "exit" {
			fmt.Fprintln(os.Stderr, "stderr diagnostic")
			os.Exit(9)
		}
		child := appTestProcess(t.Context(), "hold")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
	}
	os.Exit(0)
}

func appTestWriteEvents() {
	fmt.Print(`{"Action":"start","Package":"test.example/app"}
{"Action":"run","Package":"test.example/app","Test":"TestApp"}
{"Action":"output","Package":"test.example/app","Test":"TestApp","Output":"stdout event\n"}
{"Action":"pass","Package":"test.example/app","Test":"TestApp"}
{"Action":"pass","Package":"test.example/app"}
`)
}

// Preserve the existing generation tests' access to the gen command options.
func testGenerationOptions() generationOptions {
	return generationOptions{allowBreaking: allowBreaking, baseLockPath: baseLockPath}
}

func planGeneration(plan *generationPlan) (int, int, error) {
	return planGenerationWithOptions(plan, testGenerationOptions())
}

func (p *generationPlan) prepareUpdatedLockFile(files []*ast.File) (*lockfile.LockFile, *codegen.WirePlan, error) {
	return p.prepareUpdatedLockFileWithOptions(files, testGenerationOptions())
}

func checkGeneratedFiles(ctx context.Context) error {
	return checkGeneratedFilesWithOptions(ctx, testGenerationOptions())
}

func checkGeneratedFilesAtRoot(ctx context.Context, root *os.Root) error {
	return checkGeneratedFilesAtRootWithOptions(ctx, root, testGenerationOptions())
}

func TestAppTestExecArg(t *testing.T) {
	if _, err := appTestExecArg("", os.ErrNotExist); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost executable error: %v", err)
	}
	for _, sample := range []struct {
		path, want string
	}{
		{"/tools/luxo", "/tools/luxo"},
		{"/Development kits/luxo", `"/Development kits/luxo"`},
		{`/Developer's tools/luxo`, `"/Developer's tools/luxo"`},
		{`/Tools "old"/luxo`, `'/Tools "old"/luxo'`},
		{`C:\Program Files\Luxo\luxo.exe`, `"C:\Program Files\Luxo\luxo.exe"`},
		{`/tools'and"/luxo`, `/tools'and"/luxo`},
		{`/Tools' "old"/luxo`, ""},
	} {
		got, err := appTestExecArg(sample.path, nil)
		if sample.want == "" {
			if err == nil {
				t.Errorf("accepted path %q", sample.path)
			}
		} else if err != nil || got != "-exec="+sample.want+" "+appTestExec {
			t.Errorf("path %q: %q, %v", sample.path, got, err)
		}
	}
}

func TestAppTestExecRejectsMissingOrInvalidDriverArguments(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "nonexistent.test")
	for _, args := range [][]string{nil, {"relative.test", "-test.v=test2json"}, {bin, "-test.v"}, {bin + ".tmp", "-test.v=test2json"}} {
		if err := startAppTestBinary(args, io.Discard); err == nil || !strings.Contains(err.Error(), "go test") {
			t.Errorf("arguments %q: %v", args, err)
		}
	}
	valid := []string{bin, "-test.run=.", "-test.v=test2json"}
	if err := startAppTestBinary(valid, io.Discard); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing test binary: %v", err)
	}
	if err := startAppTestBinary(valid, appTestFrameFailure{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost frame error: %v", err)
	}
}

type appTestFrameFailure struct{}

func (appTestFrameFailure) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestAppTestCommandPlatform(t *testing.T) {
	t.Run("missing executable", func(t *testing.T) {
		path := func() (string, error) { return "", os.ErrNotExist }
		if _, err := appTestLauncherArgument(t.Context(), path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("lost executable discovery error: %v", err)
		}
	})
	t.Run("missing go", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := appTestLauncherArgument(t.Context(), os.Executable)
		if err == nil || !strings.Contains(err.Error(), "find Go test platform") {
			t.Fatalf("missing go command: %v", err)
		}
	})
	t.Run("invalid target", func(t *testing.T) {
		t.Setenv("GOOS", "invalid.name")
		_, err := appTestLauncherArgument(t.Context(), os.Executable)
		if err == nil || !strings.Contains(err.Error(), "invalid go env test platform") {
			t.Fatalf("invalid target: %v", err)
		}
	})
	t.Run("cross runner", func(t *testing.T) {
		dir := t.TempDir()
		const name = "go_js_wasm_exec"
		path := filepath.Join(dir, name)
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOS", "js")
		t.Setenv("GOARCH", "wasm")
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		launcher, err := appTestLauncherArgument(t.Context(), os.Executable)
		if err != nil {
			t.Fatal(err)
		}
		cmd := appGoTestCommand(t.Context(), testrun.TestGroup{}, launcher)
		if cmd.Err != nil || !slices.ContainsFunc(cmd.Args, func(s string) bool {
			return strings.HasPrefix(s, "-exec=") && strings.HasSuffix(s, " "+appTestExec+" "+name)
		}) {
			t.Fatalf("missing cross runner: %v / %v", cmd.Args, cmd.Err)
		}
	})
}

func TestAppTestCrossLauncher(t *testing.T) {
	const native = "darwin\narm64\ndarwin\narm64\n"
	const foreign = "linux\namd64\ndarwin\narm64\n"
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if name, err := appTestCrossRunner([]byte(foreign)); err != nil || name != "" {
		t.Fatalf("runner unexpectedly required: %q / %v", name, err)
	}
	testBinary := filepath.Join(dir, "runner.test")
	arguments := []string{"go_linux_amd64_exec", testBinary, "-test.v=test2json"}
	if err := startAppTestBinary(slices.Clone(arguments), io.Discard); err == nil || !strings.Contains(err.Error(), "go_linux_amd64_exec") {
		t.Fatalf("lost missing cross launcher: %v", err)
	}
	for _, name := range []string{"go_linux_amd64_exec", "go_darwin_arm64_exec"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := startAppTestBinary(arguments, appTestFrameFailure{}); !errors.Is(err, io.ErrClosedPipe) || !filepath.IsAbs(arguments[0]) || arguments[1] != testBinary {
		t.Fatalf("wrong cross launcher %v / %v", arguments, err)
	}
	if name, err := appTestCrossRunner([]byte(native)); err != nil || name != "" {
		t.Fatalf("unexpected host runner: %q / %v", name, err)
	}
	if name, err := appTestCrossRunner([]byte(foreign)); err != nil || name != "go_linux_amd64_exec" {
		t.Fatalf("lost cross runner: %q / %v", name, err)
	}
	for _, data := range []string{"", "darwin arm64", "linux x/y darwin arm64", "linux Bad'arch darwin arm64"} {
		if _, err := appTestCrossRunner([]byte(data)); err == nil {
			t.Fatalf("unexpected platform info %q", data)
		}
	}
}

func TestAppTestLauncherExit(t *testing.T) {
	if code := appTestLauncherExit(nil, io.Discard); code != 0 {
		t.Fatal(code)
	}
	var log bytes.Buffer
	if code := appTestLauncherExit(os.ErrNotExist, &log); code != 1 || log.Len() == 0 {
		t.Fatalf("launcher error: %d / %q", code, log.String())
	}
	log.Reset()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAppTestChildExit$")
	cmd.Env = append(os.Environ(), "LUXO_EXIT_AS_TEST_CHILD=yes")
	err := cmd.Run()
	if code := appTestLauncherExit(err, &log); code != 13 || log.Len() != 0 {
		t.Fatalf("test exit: %d / %q / %v", code, log.String(), err)
	}
}

func TestAppTestChildExit(t *testing.T) {
	if os.Getenv("LUXO_EXIT_AS_TEST_CHILD") == "yes" {
		os.Exit(13)
	}
}

func TestApplicationTestIncludesWildcardExcludedModules(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "origin/_shop.luxo", "api checkHidden(): Int { return 1 }")
	writeCoverageFile(t, "origin/testdata/main.luxo", "api checkFixture(): Int { return 2 }")
	writeCoverageFile(t, "origin/_data/main.luxo", "type Snapshot { number: Int }")
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	const probe = "import \"testing\"\nfunc TestProbe(t *testing.T) { t.Fatal(\"probe executed\") }\n"
	writeCoverageFile(t, "smoke_test.go", "package app\nimport \"testing\"\nfunc TestSmoke(t *testing.T) {}\n")
	dirs := map[string]string{
		"service/_shop/luxo":         "luxo",
		"service/testdata/luxo":      "luxo",
		"service/_shop/resolver":     "resolver",
		"lucis/testdata":             "main",
		"service/_shop/policy/quota": "quota",
		"service/_data/resolver":     "resolver",
		"service/testdata":           "root",
		"lucis/testdata/config":      "config",
	}
	var want []string
	for dir, pkg := range dirs {
		writeCoverageFile(t, dir+"/probe_test.go", "package "+pkg+"\n"+probe)
		want = append(want, "example.com/generated/"+dir+"/TestProbe")
	}
	slices.Sort(want)
	// Other fixtures, directories ignored by Go and nested modules stay out.
	for _, dir := range []string{"testdata", "_private", "service/_scratch/luxo", "service/_shop/luxo/testdata", "service/_shop/vendor/fixture", "service/testdata/testdata", "service/_shop/.ignore", "service/_shop/_ignore", "service/testdata/nested"} {
		writeCoverageFile(t, dir+"/escape_test.go", "package other\n"+probe)
	}
	writeCoverageFile(t, "service/_data/ignored_test.go", "//go:build impossible_tag\n\npackage root\n"+probe)
	writeCoverageFile(t, "service/_shop/tagged/ignored_test.go", "//go:build impossible_tag\n\npackage tagged\n"+probe)
	writeCoverageFile(t, "service/testdata/nested/go.mod", "module example.com/nested\n\ngo 1.27.4\n")
	for _, args := range [][]string{{"--json"}, {"--json", "--gen", "TestProbe"}} {
		out, log, err := executeAppTests(t, args...)
		var report appTestReport
		if e := json.Unmarshal([]byte(out), &report); e != nil || err == nil || report.Status != "failed" || !slices.Equal(report.Failed, want) {
			t.Errorf("args %v: lost or extra test packages: error %v, results %s, log %s", args, err, out, log)
		}
	}
}

func TestAppTestGeneratedPackageBoundaries(t *testing.T) {
	enterCacheGenerationScratch(t)
	plan := generationPlan{
		modules: map[string]*codegen.GenerateResult{
			"ordinary": {}, "_data": {}, "_app": {Files: map[string][]byte{"app.gen.go": nil}}, "testdata": {},
		},
		files: []generationFile{
			{path: filepath.FromSlash("service/ordinary/luxo/model.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("service/_app/luxo/model.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("service/_data/luxo/model.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("service/testdata/luxo/model.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("service/_data/luxo/api.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("service/_old/luxo/model.gen.go"), action: removeGeneratedFile},
			{path: filepath.FromSlash("lucis/_app/main.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("lucis/testdata/main.gen.go"), action: removeGeneratedFile},
			{path: "luxo.lock", action: replaceGeneratedFile},
		},
	}
	var paths appTestPackages
	paths.collect(&plan)
	want := []string{"lucis/_app", "service/_app", "service/_data", "service/testdata"}
	for _, root := range want {
		writeCoverageFile(t, filepath.Join(root, "source.go"), "package example")
	}
	check := func(want []string) {
		t.Helper()
		for i, root := range want {
			want[i] = filepath.FromSlash(root)
		}
		got, err := slices.Clone(paths).inModule()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("package discovery = %v, %v; want %v", got, err, want)
		}
	}
	check(want)
	writeCoverageFile(t, "service/_app/resolver/go.mod", "module example.com/separate")
	writeCoverageFile(t, "service/_data/go.mod", "module example.com/data")
	writeCoverageFile(t, "lucis/go.mod", "module example.com/entries")
	writeCoverageFile(t, "service/testdata/go.mod/sample.go", "package extra")
	check([]string{"service/_app", "service/testdata"})
	writeCoverageFile(t, "service/go.mod", "module example.com/all")
	check(nil)
}

func TestAppTestPackageDiscoveryRejectsInvalidPaths(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "go.mod", "module example.com/app\n\ngo 1.27.4\n")
	writeCoverageFile(t, "app.go", "package app")
	writeCoverageFile(t, "blocked", "regular file")
	for _, path := range []string{"blocked/testdata", "blocked/_shop", "../outside", "service/.../resolver", "other/_missing"} {
		if _, err := appTestSelection(t.Context(), nil, io.Discard, path); err == nil || !strings.Contains(err.Error(), "test module") {
			t.Errorf("package %q did not fail during discovery: %v", path, err)
		}
	}
}

func BenchmarkAppTestCollectPackages(b *testing.B) {
	for _, tc := range []struct {
		name, prefix string
		count        int
	}{
		{"one", "m", 1}, {"many", "m", 128}, {"explicit", "_m", 128},
	} {
		b.Run(tc.name, func(b *testing.B) {
			plan := generationPlan{modules: make(map[string]*codegen.GenerateResult, tc.count)}
			for i := range tc.count {
				name := fmt.Sprintf("%s%d", tc.prefix, i)
				plan.modules[name] = &codegen.GenerateResult{Files: map[string][]byte{"app.gen.go": nil}}
				for _, file := range []string{"model.gen.go", "handler.gen.go", "app.gen.go", "schema.gen.go", "query.gen.go", "resolver.gen.go"} {
					plan.files = append(plan.files, generationFile{path: filepath.Join("service", name, "luxo", file), action: replaceGeneratedFile})
				}
				plan.files = append(plan.files, generationFile{path: filepath.Join("lucis", name, "main.gen.go"), action: replaceGeneratedFile})
			}
			b.ReportAllocs()
			for b.Loop() {
				var paths appTestPackages
				paths.collect(&plan)
			}
		})
	}
}

func TestAppTestPackagesMatchDiskSpelling(t *testing.T) {
	enterCacheGenerationScratch(t)
	var regular appTestPackages
	regular.collect(&generationPlan{modules: map[string]*codegen.GenerateResult{"ordinary": {}}})
	if len(regular) != 0 {
		t.Fatal(regular)
	}
	writeCoverageFile(t, "service/Testdata/luxo/model.go", "package example")
	// This spelling is already traversed by ./..., even when the origin was renamed.
	for _, name := range []string{"Testdata", "testdata"} {
		if got, err := (appTestPackages{filepath.Join("service", name)}).inModule(); err != nil || len(got) > 0 {
			t.Errorf("duplicated ordinary disk path for %s: %v, %v", name, got, err)
		}
	}
	writeCoverageFile(t, "lucis/testdata/main.go", "package main")
	choices := appTestPackages{filepath.FromSlash("lucis/TESTDATA")}
	got, err := choices.inModule()
	_, lookup := os.Stat("lucis/TESTDATA")
	if err != nil || (lookup == nil && !slices.Equal(got, []string{filepath.FromSlash("lucis/TESTDATA")})) || (errors.Is(lookup, os.ErrNotExist) && len(got) != 0) {
		t.Fatalf("testdata on disk, lookup=%v: %v, %v", lookup, got, err)
	}
}

func TestAppTestPackageBoundaryReadError(t *testing.T) {
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "service/_data/luxo/sample.go", "package example")
	if err := os.Symlink("go.mod", "service/_data/go.mod"); err != nil {
		t.Skipf("cannot exercise symlink loop: %v", err)
	}
	if _, err := (appTestPackages{filepath.FromSlash("service/_data")}).inModule(); err == nil || !strings.Contains(err.Error(), "test module boundary") {
		t.Fatalf("unreadable discovered-root module marker: %v", err)
	}
}

func TestAppTestPackagesFollowPlannedServiceDirectory(t *testing.T) {
	plan := generationPlan{
		modules: map[string]*codegen.GenerateResult{"_Shop": {}, "Testdata": {}},
		files: []generationFile{
			{path: filepath.FromSlash("service/_shop/luxo/model.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("service/testdata/luxo/model.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("lucis/_Shop/main.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("lucis/Testdata/main.gen.go"), action: replaceGeneratedFile},
			{path: filepath.FromSlash("lucis/app/main.gen.go"), action: replaceGeneratedFile},
		},
	}
	var roots appTestPackages
	roots.collect(&plan)
	slices.Sort(roots)
	want := []string{filepath.FromSlash("lucis/Testdata"), filepath.FromSlash("lucis/_Shop"), filepath.FromSlash("service/_shop"), filepath.FromSlash("service/testdata")}
	if !slices.Equal(roots, want) {
		t.Fatalf("compiled roots %v; want %v", roots, want)
	}
}

func TestAppTestsIncludeHiddenModuleRootsAndVendorPackage(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "origin/.hidden.luxo", "type Snapshot { number: Int }")
	writeCoverageFile(t, "origin/_worker.luxo", "type Stamp { value: Int }")
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	const probe = "package example\nimport \"testing\"\nfunc TestInclude(t *testing.T){ t.Fatal(\"found\") }\n"
	writeCoverageFile(t, "root_test.go", "package app\nimport \"testing\"\nfunc TestSmoke(t *testing.T) {}\n")
	writeCoverageFile(t, "service/_worker/vendor/probe_test.go", probe)
	writeCoverageFile(t, "service/_worker/vendor/example.com/dep/hidden_test.go", probe)
	writeCoverageFile(t, "service/.hidden/luxo/fail_test.go", strings.Replace(probe, "package example", "package luxo", 1))
	want := []string{"example.com/generated/service/.hidden/luxo/TestInclude", "example.com/generated/service/_worker/vendor/TestInclude"}
	for _, args := range [][]string{{"--json"}, {"--json", "TestInclude"}} {
		out, log, err := executeAppTests(t, args...)
		var r appTestReport
		if e := json.Unmarshal([]byte(out), &r); e != nil || err == nil || r.Status != "failed" || !slices.Equal(r.Failed, want) {
			t.Errorf("missed generated module or vendor root %v: %v, %s %s", args, err, out, log)
		}
	}
}

func TestAppTestsHonorModuleIgnore(t *testing.T) {
	writeAppTestProject(t)
	writeCoverageFile(t, "origin/_worker.luxo", "type Stamp { value: Int }")
	writeCoverageFile(t, "origin/_bar.luxo", "type Counter { value: Int }")
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	const probe = "package control\nimport \"testing\"\nfunc TestSkipThis(t *testing.T){ t.Fatal(\"ignored\") }\n"
	writeCoverageFile(t, "service/_worker/probe_test.go", probe)
	writeCoverageFile(t, "service/_bar/probe_test.go", probe)
	writeCoverageFile(t, "root_test.go", "package app\nimport \"testing\"\nfunc TestSmoke(t *testing.T) {}\n")
	before := string(contractFile(t, "go.mod")) + "\nignore (\n ./service/_worker\n \"_bar\"\n)\n"
	writeCoverageFile(t, "go.mod", before)
	out, log, err := executeAppTests(t, "--json")
	var result appTestReport
	if e := json.Unmarshal([]byte(out), &result); e != nil || err != nil || result.Status != "passed" || len(result.Passed) != 1 {
		t.Errorf("ran excluded package %v, %s, %s", err, out, log)
	}
	if out, _, err := executeAppTests(t, "--json", "TestSkipThis"); err == nil || !strings.Contains(err.Error(), "no Go test named TestSkipThis") {
		t.Errorf("selected an ignored test by name: %v, %s", err, out)
	}
	after, e := os.ReadFile("go.mod")
	if e != nil || string(after) != before {
		t.Error("module changed")
	}
}
