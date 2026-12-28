package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/light-speak/luxo/cmd/luxo/internal/testrun"
	"github.com/spf13/cobra"
)

type appTestReport struct {
	Format          int      `json:"format"`
	Status          string   `json:"status"`
	Test            string   `json:"test"`
	Passed          []string `json:"passed"`
	Failed          []string `json:"failed"`
	Skipped         []string `json:"skipped"`
	FailedSubtests  []string `json:"failed_subtests,omitempty"`
	PackageFailures []string `json:"package_failures,omitempty"`
	BuildFailures   []string `json:"build_failures,omitempty"`
	Error           string   `json:"error,omitempty"`
}

func newAppTestCommand() *cobra.Command {
	var generate, asJSON bool
	cmd := &cobra.Command{
		Use:   "test [TestName]",
		Short: "Run the application's Go tests / 运行应用的 Go 测试",
		Long: `Check that generated files match the source, then run the application's Go tests.
Specify an exact top-level test name to focus the run.

先核对生成产物与源码，再运行应用的 Go 测试。指定顶层测试名可精确运行该测试。`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args: func(cmd *cobra.Command, args []string) error {
			err := checkAppTestName(cmd, args)
			if err == nil || !asJSON {
				return err
			}
			report := appTestReport{Format: 1, Status: "incomplete", Error: err.Error()}
			if len(args) == 1 {
				report.Test = args[0]
			}
			return errors.Join(err, report.write(cmd.OutOrStdout(), true))
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			var name string
			if len(args) > 0 {
				name = args[0]
			}
			report, err := runAppTests(ctx, name, generate, cmd.ErrOrStderr())
			return errors.Join(err, report.write(cmd.OutOrStdout(), asJSON))
		},
	}
	cmd.Flags().BoolVar(&generate, "gen", false, "Generate Go files before testing / 先生成 Go 文件再测试")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Write a structured test result / 输出结构化测试结果")
	return cmd
}

func checkAppTestName(cmd *cobra.Command, args []string) error {
	if err := cobra.MaximumNArgs(1)(cmd, args); err != nil || len(args) == 0 {
		return err
	}
	name := args[0]
	if !testrun.IsTestName(name) {
		return fmt.Errorf("%q is not a top-level Go test name / 请输入顶层 Go 测试名", name)
	}
	return nil
}

func runAppTests(ctx context.Context, name string, generate bool, log io.Writer) (report appTestReport, err error) {
	report = appTestReport{Format: 1, Status: "incomplete", Test: name}
	defer func() {
		if err != nil {
			report.Error = err.Error()
		}
	}()
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if _, err := readModulePath(); err != nil {
		return report, fmt.Errorf("read application go.mod: %w", err)
	}
	if generate {
		if _, _, err := generateProject(ctx, log, generationOptions{}); err != nil {
			return report, fmt.Errorf("generate application: %w", err)
		}
	} else if err := checkGeneratedFilesWithOptions(ctx, generationOptions{}); err != nil {
		return report, fmt.Errorf("check generated application (use luxo test --gen to refresh): %w", err)
	}
	selection, err := appTestSelection(ctx, name, log)
	if err != nil {
		return report, err
	}
	goTest := appGoTestCommand(ctx, name, selection.Packages)
	summary, readErr, waitErr := readAppGoTests(goTest, log)
	readErr = errors.Join(readErr, selection.Verify(summary))
	report.Passed, report.Failed, report.Skipped = summary.Passed, summary.Failed, summary.Skipped
	report.FailedSubtests = summary.FailedSubtests
	report.PackageFailures, report.BuildFailures = summary.PackageFailures, summary.BuildFailures
	report.Status, err = appTestStatus(ctx.Err(), readErr, waitErr, len(summary.Failed))
	return report, err
}

func appTestSelection(ctx context.Context, name string, log io.Writer) (testrun.Selection, error) {
	const fields = "-json=Dir,ImportPath,TestGoFiles,XTestGoFiles,IgnoredGoFiles,Error"
	args := []string{fields, "./..."}
	if name != "" {
		args = []string{"-e", fields + ",Root", "./..."}
	}
	cmd := appGoCommand(ctx, "list", args...)
	cmd.Stderr = log
	listing, err := cmd.Output()
	if err != nil {
		return testrun.Selection{}, fmt.Errorf("start go test discovery: %w", err)
	}
	selection, err := testrun.Select(listing, name)
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
	}
	return selection, err
}

func appGoTestCommand(ctx context.Context, name string, packages []string) *exec.Cmd {
	pattern := "."
	if name != "" {
		pattern = "^" + regexp.QuoteMeta(name) + "$"
	}
	flags := []string{"-json", "-count=1", "-run=" + pattern}
	return appGoCommand(ctx, "test", append(flags, packages...)...)
}

func appGoCommand(ctx context.Context, subcommand string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", append([]string{subcommand, "-overlay=", "-modfile="}, args...)...)
	// In module mode Go uses vendor when eligible and readonly otherwise.
	// An inherited workspace could change the module graph and write go.work.sum.
	// A nonempty GOFLAGS also overrides persisted test filters without
	// discarding private module and proxy settings from the Go environment.
	cmd.Env = append(cmd.Environ(), "GO111MODULE=on", "GOWORK=off", "GOFLAGS= "+appTestGoFlags(os.Getenv("GOFLAGS")))
	cmd.WaitDelay = time.Second
	configureAppGoCancellation(cmd)
	return cmd
}

func appTestGoFlags(goflags string) string {
	const whitespace = " \t\n\r"
	var kept []string
	for pending := strings.TrimLeft(goflags, whitespace); pending != ""; pending = strings.TrimLeft(pending, whitespace) {
		end := len(pending)
		valueStart, valueEnd := 0, end
		// GOFLAGS recognizes quotes only at the start of an argument.
		if quote := pending[0]; quote == '\'' || quote == '"' {
			closing := strings.IndexByte(pending[1:], quote)
			if closing < 0 {
				return goflags // Let Go report the malformed argument.
			}
			valueStart, valueEnd, end = 1, closing+1, closing+2
		} else if space := strings.IndexAny(pending, whitespace); space >= 0 {
			valueEnd, end = space, space
		}
		name, _, _ := strings.Cut(pending[valueStart:valueEnd], "=")
		if !appTestOwnsGoFlag(name) {
			kept = append(kept, pending[:end])
		}
		pending = pending[end:]
	}
	return strings.Join(kept, " ")
}

// Keep discovery and execution in the application, including Go commands
// started by a test. Discovery flags also control the shape of go list output.
func appTestOwnsGoFlag(name string) bool {
	flag, ok := strings.CutPrefix(name, "-")
	if !ok {
		return false
	}
	flag = strings.TrimPrefix(flag, "-")
	switch flag {
	case "exec", "mod", "modfile", "overlay", "c", "o", "cover":
		return true
	case "compiled", "deps", "e", "export", "f", "find", "json", "m", "retracted", "reuse", "test", "u", "versions":
		return true
	}
	// Command-line overrides only affect the outer go test. A test may run
	// another package itself, which must not silently inherit a narrower run.
	return appTestControlsTestFlag(strings.TrimPrefix(flag, "test."))
}

func appTestControlsTestFlag(flag string) bool {
	switch flag {
	case "run", "skip", "count", "cpu", "short", "failfast", "list":
		return true
	case "bench", "benchmem", "benchtime", "fuzz", "fuzztime", "fuzzminimizetime":
		return true
	case "trace", "cpuprofile", "memprofile", "blockprofile", "mutexprofile", "coverprofile", "artifacts", "outputdir":
		return true
	}
	return false
}

func appTestStatus(ctxErr, readErr, waitErr error, failed int) (string, error) {
	if ctxErr != nil || readErr != nil || errors.Is(waitErr, exec.ErrWaitDelay) {
		return "incomplete", errors.Join(ctxErr, readErr, waitErr)
	}
	if failed > 0 {
		return "failed", errors.Join(fmt.Errorf("%d Go application test(s) failed", failed), waitErr)
	}
	if waitErr != nil {
		return "incomplete", waitErr
	}
	return "passed", nil
}

func readAppGoTests(cmd *exec.Cmd, log io.Writer) (testrun.Summary, error, error) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	lockedLog := &appTestLog{output: log}
	cmd.Stdout, cmd.Stderr = writer, lockedLog
	if err := cmd.Start(); err != nil {
		return testrun.Summary{}, nil, fmt.Errorf("start go test: %w", err)
	}
	// Wait closes os/exec's pipes when a descendant outlives the Go command.
	// With an io.Writer for stdout, Wait can run while the JSON is decoded.
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = writer.Close()
		done <- err
	}()
	summary, err := testrun.ReadGo(reader, lockedLog)
	return summary, err, <-done
}

type appTestLog struct {
	mu     sync.Mutex
	output io.Writer
}

func (log *appTestLog) Write(data []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.output.Write(data)
}

func (report appTestReport) write(out io.Writer, asJSON bool) error {
	if asJSON {
		return json.MarshalWrite(out, report)
	}
	_, err := fmt.Fprintf(out, "Go application tests %s (%d passed, %d failed, %d skipped)\n", report.Status, len(report.Passed), len(report.Failed), len(report.Skipped))
	if err == nil && len(report.FailedSubtests) > 0 {
		_, err = fmt.Fprintf(out, "Observed subtest failures without a top-level result\n%s\n", strings.Join(report.FailedSubtests, "\n"))
	}
	return err
}
