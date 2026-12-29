package testrun

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestReadGoCompletedPackages(t *testing.T) {
	input := `{"Action":"build-output","ImportPath":"example/dep","Output":"linker warning\n"}
{"Action":"start","Package":"example/z"}
{"Action":"start","Package":"example/empty"}
{"Action":"output","Package":"example/empty","Output":"?   \texample/empty\t[no test files]\n"}
{"Action":"skip","Package":"example/empty"}
{"Action":"run","Package":"example/z","Test":"TestOuter"}
{"Action":"run","Package":"example/z","Test":"TestOuter/sub/with/slash"}
{"Action":"pause","Package":"example/z","Test":"TestOuter/sub/with/slash"}
{"Action":"start","Package":"example/a"}
{"Action":"run","Package":"example/a","Test":"ExampleGreeting"}
{"Action":"pass","Package":"example/a","Test":"ExampleGreeting"}
{"Action":"pass","Package":"example/a"}
{"Action":"cont","Package":"example/z","Test":"TestOuter/sub/with/slash"}
{"Action":"attr","Package":"example/z","Test":"TestOuter/sub/with/slash","Key":"mode","Value":"demo"}
{"Action":"artifacts","Package":"example/z","Test":"TestOuter/sub/with/slash","Path":"a directory"}
{"Action":"output","Package":"example/z","Test":"TestOuter/sub/with/slash","Output":"test output\n"}
{"Action":"pass","Package":"example/z","Test":"TestOuter/sub/with/slash"}
{"Action":"pass","Package":"example/z","Test":"TestOuter"}
{"Action":"pass","Package":"example/z"}
`
	var log strings.Builder
	summary, err := ReadGo(strings.NewReader(input), &log)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Packages != 3 || !slices.Equal(summary.Passed, []string{"example/a/ExampleGreeting", "example/z/TestOuter"}) ||
		len(summary.Failed)+len(summary.Skipped)+len(summary.PackageFailures)+len(summary.BuildFailures) != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if got, want := log.String(), "linker warning\n?   \texample/empty\t[no test files]\ntest output\n"; got != want {
		t.Fatalf("log %q, want %q", got, want)
	}
}

func TestReadGoPreservesTestFailureAndReportsPackageFailure(t *testing.T) {
	input := `{"Action":"start","Package":"example/fail"}
{"Action":"run","Package":"example/fail","Test":"TestWrite"}
{"Action":"run","Package":"example/fail","Test":"TestWrite/error"}
{"Action":"output","Package":"example/fail","Test":"TestWrite/error","OutputType":"error","Output":"write_test.go:12: no row inserted\n"}
{"Action":"fail","Package":"example/fail","Test":"TestWrite/error"}
{"Action":"fail","Package":"example/fail","Test":"TestWrite"}
{"Action":"output","Package":"example/fail","Output":"FAIL\n","OutputType":"frame"}
{"Action":"fail","Package":"example/fail"}
`
	var log strings.Builder
	summary, err := ReadGo(strings.NewReader(input), &log)
	if err != nil || !slices.Equal(summary.Failed, []string{"example/fail/TestWrite"}) ||
		!slices.Equal(summary.PackageFailures, []string{"example/fail"}) {
		t.Fatalf("summary %+v, error %v", summary, err)
	}
	if got := log.String(); got != "write_test.go:12: no row inserted\nFAIL\n" {
		t.Fatalf("lost failure output: %q", got)
	}
}

func TestReadGoMarksSkippedSubtestsAndTopLevelTests(t *testing.T) {
	input := `{"Action":"start","Package":"example/app"}
{"Action":"run","Package":"example/app","Test":"TestDB"}
{"Action":"run","Package":"example/app","Test":"TestDB/query"}
{"Action":"skip","Package":"example/app","Test":"TestDB/query"}
{"Action":"pass","Package":"example/app","Test":"TestDB"}
{"Action":"run","Package":"example/app","Test":"TestGateway"}
{"Action":"skip","Package":"example/app","Test":"TestGateway"}
{"Action":"run","Package":"example/app","Test":"TestHandler"}
{"Action":"pass","Package":"example/app","Test":"TestHandler"}
{"Action":"pass","Package":"example/app"}
`
	summary, err := ReadGo(strings.NewReader(input), nil)
	if err == nil || !slices.Equal(summary.Skipped, []string{"example/app/TestDB", "example/app/TestGateway"}) ||
		!slices.Equal(summary.Passed, []string{"example/app/TestHandler"}) {
		t.Fatalf("summary %+v, error %v", summary, err)
	}
}

func TestReadGoKeepsFailureWhenSiblingWasSkipped(t *testing.T) {
	input := `{"Action":"start","Package":"example/app"}
{"Action":"run","Package":"example/app","Test":"TestPrice"}
{"Action":"run","Package":"example/app","Test":"TestPrice/local"}
{"Action":"fail","Package":"example/app","Test":"TestPrice/local"}
{"Action":"run","Package":"example/app","Test":"TestPrice/remote"}
{"Action":"skip","Package":"example/app","Test":"TestPrice/remote"}
{"Action":"fail","Package":"example/app","Test":"TestPrice"}
{"Action":"fail","Package":"example/app"}
`
	summary, err := ReadGo(strings.NewReader(input), nil)
	if err == nil || !strings.Contains(err.Error(), "skipped") ||
		!slices.Equal(summary.Failed, []string{"example/app/TestPrice"}) || len(summary.Passed) != 0 {
		t.Fatalf("lost a skipped or failed subtest: %+v, %v", summary, err)
	}
}

func TestReadGoNeverReportsAnEmptyRunAsPassing(t *testing.T) {
	for _, sample := range []struct{ name, input string }{
		{"empty stream", ""},
		{"packages without tests", `{"Action":"start","Package":"example/app"}
{"Action":"skip","Package":"example/app"}`},
		{"no matching tests", `{"Action":"start","Package":"example/app"}
{"Action":"output","Package":"example/app","Output":"testing: warning: no tests to run\n"}
{"Action":"pass","Package":"example/app"}`},
		{"all skipped", `{"Action":"start","Package":"example/app"}
{"Action":"run","Package":"example/app","Test":"TestDB"}
{"Action":"skip","Package":"example/app","Test":"TestDB"}
{"Action":"pass","Package":"example/app"}`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if summary, err := ReadGo(strings.NewReader(sample.input), nil); err == nil || len(summary.Passed) != 0 {
				t.Fatalf("summary %+v, error %v", summary, err)
			}
		})
	}
}

func TestReadGoReportsBuildAndPackageProcessFailures(t *testing.T) {
	input := `{"Action":"build-output","ImportPath":"example/broken [example/app.test]","Output":"broken.go:8: invalid operation\n"}
{"Action":"build-fail","ImportPath":"example/broken [example/app.test]"}
{"Action":"start","Package":"example/app"}
{"Action":"fail","Package":"example/app","FailedBuild":"example/broken [example/app.test]"}
{"Action":"start","Package":"example/no-startup"}
{"Action":"output","Package":"example/no-startup","Output":"panic: missing seed fixture\n"}
{"Action":"fail","Package":"example/no-startup"}
{"Action":"start","Package":"example/teardown"}
{"Action":"run","Package":"example/teardown","Test":"TestExample"}
{"Action":"pass","Package":"example/teardown","Test":"TestExample"}
{"Action":"output","Package":"example/teardown","Output":"database cleanup failed\n"}
{"Action":"fail","Package":"example/teardown"}
`
	var log strings.Builder
	summary, err := ReadGo(strings.NewReader(input), &log)
	if err == nil || !slices.Equal(summary.BuildFailures, []string{"example/broken [example/app.test]"}) ||
		!slices.Equal(summary.PackageFailures, []string{"example/app", "example/no-startup", "example/teardown"}) ||
		!slices.Equal(summary.Passed, []string{"example/teardown/TestExample"}) {
		t.Fatalf("summary %+v, error %v", summary, err)
	}
	if got := log.String(); got != "broken.go:8: invalid operation\npanic: missing seed fixture\ndatabase cleanup failed\n" {
		t.Fatalf("lost diagnostics: %q", got)
	}
}

func TestReadGoRejectsIncompleteEventStreams(t *testing.T) {
	const start = `{"Action":"start","Package":"example/app"}`
	const run = `{"Action":"run","Package":"example/app","Test":"TestReady"}`
	const passed = `{"Action":"pass","Package":"example/app","Test":"TestReady"}`
	const packagePassed = `{"Action":"pass","Package":"example/app"}`
	for _, sample := range []struct {
		name   string
		events []string
	}{
		{"missing package result", []string{start, run, passed}},
		{"missing test result", []string{start, run, packagePassed}},
		{"missing subtest result", []string{start, run, `{"Action":"run","Package":"example/app","Test":"TestReady/part"}`, passed, packagePassed}},
		{"missing test start", []string{start, passed, packagePassed}},
		{"duplicate package result", []string{start, run, passed, packagePassed, packagePassed}},
		{"unknown event", []string{start, run, passed, `{"Action":"something-new","Package":"example/app"}`, packagePassed}},
		{"truncated JSON", []string{start, run, passed, `{"Action":"pass"`}},
		{"cached", []string{start, run, passed, `{"Action":"output","Package":"example/app","Output":"ok  \texample/app\t(cached)\tcoverage: 100.0% of statements\n"}`, packagePassed}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if summary, err := ReadGo(strings.NewReader(strings.Join(sample.events, "\n")), nil); err == nil {
				t.Fatalf("accepted incomplete summary: %+v", summary)
			}
		})
	}
}

func TestReadGoRepeatedTestNamesAndSubtests(t *testing.T) {
	const id = "example/app/TestSame"
	const start = `{"Action":"start","Package":"example/app"}`
	const run = `{"Action":"run","Package":"example/app","Test":"TestSame"}`
	const pass = `{"Action":"pass","Package":"example/app","Test":"TestSame"}`
	const skip = `{"Action":"skip","Package":"example/app","Test":"TestSame"}`
	const fail = `{"Action":"fail","Package":"example/app","Test":"TestSame"}`
	const runChild = `{"Action":"run","Package":"example/app","Test":"TestSame/child"}`
	const passChild = `{"Action":"pass","Package":"example/app","Test":"TestSame/child"}`
	const skipChild = `{"Action":"skip","Package":"example/app","Test":"TestSame/child"}`
	const failChild = `{"Action":"fail","Package":"example/app","Test":"TestSame/child"}`
	const runEarlyChild = `{"Action":"run","Package":"example/app","Test":"TestSame/early"}`
	const failEarlyChild = `{"Action":"fail","Package":"example/app","Test":"TestSame/early"}`
	const packagePass = `{"Action":"pass","Package":"example/app"}`
	const packageFail = `{"Action":"fail","Package":"example/app"}`
	for _, sample := range []struct {
		name                                    string
		events                                  []string
		passed, failed, skipped, failedSubtests []string
		issue                                   string
	}{
		{
			name:   "skip cannot be attributed to earlier failure",
			events: []string{start, run, run, runChild, skipChild, fail, pass, packageFail},
			failed: []string{id}, issue: "ambiguous skipped subtests",
		},
		{
			name:   "skip cannot be attributed to earlier pass",
			events: []string{start, run, run, runChild, skipChild, pass, fail, packageFail},
			failed: []string{id}, issue: "ambiguous skipped subtests",
		},
		{
			name:   "ambiguous skip between passing parents",
			events: []string{start, run, run, runChild, skipChild, pass, pass, packagePass},
			issue:  "ambiguous skipped subtests",
		},
		{
			name:   "skip is retained alongside a child failure",
			events: []string{start, run, run, runChild, skipChild, runChild, failChild, fail, pass, packageFail},
			failed: []string{id}, issue: "ambiguous skipped subtests",
		},
		{
			name:   "unfinished subtest cannot be attributed",
			events: []string{start, run, run, runChild, pass, fail, packageFail},
			failed: []string{id}, issue: "unfinished subtests",
		},
		{
			name:   "unfinished subtest and parent retain completed failure",
			events: []string{start, run, run, run, runChild, pass, fail, packageFail},
			failed: []string{id}, issue: "incomplete events",
		},
		{
			name:   "unfinished parent retains unambiguous outcomes",
			events: []string{start, run, run, run, pass, fail, packageFail},
			passed: []string{id}, failed: []string{id}, issue: "incomplete events",
		},
		{
			name:           "unfinished parent preserves child failure",
			events:         []string{start, run, runChild, failChild, packageFail},
			failedSubtests: []string{id + "/child"}, issue: "incomplete events",
		},
		{
			name:           "overlapping names leave child attribution open",
			events:         []string{start, run, run, runChild, failChild, fail, packageFail},
			failed:         []string{id},
			failedSubtests: []string{id + "/child"}, issue: "incomplete events",
		},
		{
			name:           "both child failures before one parent exits",
			events:         []string{start, run, run, runEarlyChild, failEarlyChild, runChild, failChild, fail, packageFail},
			failed:         []string{id},
			failedSubtests: []string{id + "/child", id + "/early"}, issue: "incomplete events",
		},
		{
			name:           "unfinished overlapping parent fails after sibling completion",
			events:         []string{start, run, run, fail, runChild, failChild, packageFail},
			failed:         []string{id},
			failedSubtests: []string{id + "/child"}, issue: "incomplete events",
		},
		{
			name:           "incomplete overlap preserves failures before and after the sibling result",
			events:         []string{start, run, run, runEarlyChild, failEarlyChild, fail, runChild, failChild, packageFail},
			failed:         []string{id},
			failedSubtests: []string{id + "/child", id + "/early"}, issue: "incomplete events",
		},
		{
			name:   "parallel declarations with passing subtest",
			events: []string{start, run, run, runChild, pass, passChild, pass, packagePass},
			passed: []string{id, id},
		},
		{
			name:   "later overlap preserves earlier results",
			events: []string{start, run, run, pass, run, runChild, passChild, pass, pass, packagePass},
			passed: []string{id, id, id},
		},
		{
			name:   "parallel declarations with failed subtest",
			events: []string{start, run, run, runChild, failChild, pass, fail, packageFail},
			passed: []string{id}, failed: []string{id},
		},
		{
			name:   "parallel declarations with explicit parent skip",
			events: []string{start, run, run, skip, pass, packagePass},
			passed: []string{id}, skipped: []string{id}, issue: "skipped 1 top-level test",
		},
		{
			name:   "parallel declarations with inconsistent child failure",
			events: []string{start, run, run, runChild, failChild, pass, pass, packagePass},
			issue:  "failed subtests without a parent failure",
		},
		{
			name:   "sequential declarations with distinct outcomes",
			events: []string{start, run, runChild, skipChild, pass, run, pass, packagePass},
			passed: []string{id}, skipped: []string{id}, issue: "skipped 1 top-level test",
		},
		{
			name:   "parent pass cannot be counted with unfinished subtest",
			events: []string{start, run, runChild, pass, passChild, packagePass},
			issue:  "unfinished subtests",
		},
		{
			name:   "parent failure is preserved with unfinished subtest",
			events: []string{start, run, runChild, fail, packageFail},
			failed: []string{id}, issue: "unfinished subtests",
		},
	} {
		t.Run(sample.name, func(t *testing.T) {
			summary, err := ReadGo(strings.NewReader(strings.Join(sample.events, "\n")), nil)
			if sample.issue == "" && err != nil || sample.issue != "" && (err == nil || !strings.Contains(err.Error(), sample.issue)) {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(summary.Passed, sample.passed) || !slices.Equal(summary.Failed, sample.failed) ||
				!slices.Equal(summary.Skipped, sample.skipped) || !slices.Equal(summary.FailedSubtests, sample.failedSubtests) {
				t.Fatalf("got %+v, want passed %v, failed %v, skipped %v, failed subtests %v",
					summary, sample.passed, sample.failed, sample.skipped, sample.failedSubtests)
			}
			var count int
			for _, event := range sample.events {
				switch event {
				case pass, skip, fail:
					count++
				}
			}
			selection := Selection{tests: slices.Repeat([]string{id}, count)}
			if err := selection.Verify(summary); err != nil {
				t.Fatalf("lost observed test results: %v", err)
			}
			selection.tests = append(selection.tests, id)
			if err := selection.Verify(summary); err == nil {
				t.Fatal("counted an unobserved result")
			}
		})
	}
}

func TestReadGoAcceptsFreshOutputWithCacheLikeTestLogs(t *testing.T) {
	input := `{"Action":"start","Package":"example/app"}
{"Action":"run","Package":"example/app","Test":"TestReady"}
{"Action":"output","Package":"example/app","Test":"TestReady","Output":"ok  \texample/app\t(cached)\n"}
{"Action":"pass","Package":"example/app","Test":"TestReady"}
{"Action":"output","Package":"example/app","Output":"ok  \texample/app\t0.001s\tcoverage: 100.0% of statements\n"}
{"Action":"pass","Package":"example/app"}`
	if summary, err := ReadGo(strings.NewReader(input), nil); err != nil ||
		!slices.Equal(summary.Passed, []string{"example/app/TestReady"}) {
		t.Fatalf("summary %+v, error %v", summary, err)
	}
}

func TestReadGoReportsBuildFailureWithoutPackageName(t *testing.T) {
	input := `{"Action":"build-output","Output":"directory has no main module\n"}
{"Action":"build-fail"}`
	if summary, err := ReadGo(strings.NewReader(input), nil); err == nil || len(summary.BuildFailures) != 1 {
		t.Fatalf("summary %+v, error %v", summary, err)
	}
}

func TestReadGoRequiresConsistentPackageResults(t *testing.T) {
	const start = `{"Action":"start","Package":"example/app"}`
	const run = `{"Action":"run","Package":"example/app","Test":"TestReady"}`
	const pass = `{"Action":"pass","Package":"example/app","Test":"TestReady"}`
	const fail = `{"Action":"fail","Package":"example/app","Test":"TestReady"}`
	const packagePass = `{"Action":"pass","Package":"example/app"}`
	for _, sample := range []struct {
		name   string
		events []string
	}{
		{"unnamed package", []string{`{"Action":"start"}`, start, run, pass, packagePass}},
		{"duplicate package start", []string{start, start, run, pass, packagePass}},
		{"duplicate test start", []string{start, run, run, pass, packagePass}},
		{"subtest with no parent", []string{start, `{"Action":"run","Package":"example/app","Test":"TestReady/sub"}`, run, pass, packagePass}},
		{"no active test to pause", []string{start, `{"Action":"pause","Package":"example/app","Test":"TestReady"}`, run, pass, packagePass}},
		{"failed test in passed package", []string{start, run, fail, packagePass}},
		{"package skipped after running a test", []string{start, run, pass, `{"Action":"skip","Package":"example/app"}`}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if summary, err := ReadGo(strings.NewReader(strings.Join(sample.events, "\n")), nil); err == nil {
				t.Fatalf("accepted inconsistent summary: %+v", summary)
			}
		})
	}
}

func TestReadGoPreservesDiagnosticsAfterInvalidJSON(t *testing.T) {
	input := `{"Action":"build-output","Output":"initial diagnostic\n"}
non-JSON diagnostic
`
	var log strings.Builder
	_, err := ReadGo(strings.NewReader(input), &log)
	if err == nil || !strings.Contains(log.String(), "initial diagnostic\n") ||
		!strings.Contains(log.String(), "non-JSON diagnostic\n") {
		t.Fatalf("output %q, error %v", log.String(), err)
	}
}

func TestReadGoKeepsReadingAfterLogFailure(t *testing.T) {
	input := `{"Action":"start","Package":"example/app"}
{"Action":"run","Package":"example/app","Test":"TestFail"}
{"Action":"output","Package":"example/app","Test":"TestFail","Output":"original error\n"}
{"Action":"fail","Package":"example/app","Test":"TestFail"}
{"Action":"fail","Package":"example/app"}`
	summary, err := ReadGo(strings.NewReader(input), logErrorWriter{})
	if !errors.Is(err, io.ErrClosedPipe) || !slices.Equal(summary.Failed, []string{"example/app/TestFail"}) {
		t.Fatalf("summary %+v, error %v", summary, err)
	}
}

func TestReadGoDrainsInvalidStreamAfterLogFailure(t *testing.T) {
	const badEvents = `{"Action":"output","Package":"example/app","Output":"first diagnostic\n"}
invalid JSON
`
	tail := strings.NewReader("last diagnostic\n")
	_, err := ReadGo(io.MultiReader(strings.NewReader(badEvents), tail), logErrorWriter{})
	if !errors.Is(err, io.ErrClosedPipe) || tail.Len() != 0 {
		t.Fatalf("error %v, unread bytes %d", err, tail.Len())
	}
}

type logErrorWriter struct{}

func (logErrorWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
