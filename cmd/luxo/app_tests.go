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
	"path/filepath"
	"regexp"
	"slices"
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
	Tests           []string `json:"tests,omitempty"`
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
		Use:   "test [TestName|TestID]...",
		Short: "Run the application's Go tests / 运行应用的 Go 测试",
		Long: `Check that generated files match the source, then run the application's Go tests.
Specify exact top-level test names or package-qualified IDs from the JSON report.

先核对生成产物与源码，再运行应用的 Go 测试。可指定精确的顶层测试名或 JSON 报告中的完整测试 ID。`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args: func(cmd *cobra.Command, names []string) error {
			err := checkAppTestNames(names)
			if err == nil || !asJSON {
				return err
			}
			report := newAppTestReport(names)
			report.Error = err.Error()
			return errors.Join(err, report.write(cmd.OutOrStdout(), true))
		},
		RunE: func(cmd *cobra.Command, names []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			report, err := runAppTests(ctx, names, generate, cmd.ErrOrStderr())
			return errors.Join(err, report.write(cmd.OutOrStdout(), asJSON))
		},
	}
	cmd.Flags().BoolVar(&generate, "gen", false, "Generate Go files before testing / 先生成 Go 文件再测试")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Write a structured test result / 输出结构化测试结果")
	return cmd
}

func checkAppTestNames(names []string) error {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if !testrun.IsTestSelector(name) {
			return fmt.Errorf("%q is not a top-level Go test name or full test ID / 请输入顶层 Go 测试名或完整测试 ID", name)
		}
		if _, duplicate := seen[name]; duplicate {
			return fmt.Errorf("duplicate Go test name %q / Go 测试名重复", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

func newAppTestReport(names []string) appTestReport {
	report := appTestReport{Format: 1, Status: "incomplete"}
	if len(names) == 1 {
		report.Test = names[0]
	} else if len(names) > 1 {
		report.Tests = names
	}
	return report
}

func runAppTests(ctx context.Context, names []string, generate bool, log io.Writer) (report appTestReport, err error) {
	report = newAppTestReport(names)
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
	var packages appTestPackages
	options := generationOptions{observePlan: packages.collect}
	if generate {
		if _, _, err := generateProject(ctx, log, options); err != nil {
			return report, fmt.Errorf("generate application: %w", err)
		}
	} else if err := checkGeneratedFilesWithOptions(ctx, options); err != nil {
		return report, fmt.Errorf("check generated application (use luxo test --gen to refresh): %w", err)
	}
	selection, commands, err := prepareAppTests(ctx, names, log, packages...)
	if err != nil {
		return report, err
	}
	summary, readErr, waitErr := readAppTestGroups(ctx, commands, log)
	readErr = errors.Join(readErr, selection.Verify(summary))
	report.Passed, report.Failed, report.Skipped = summary.Passed, summary.Failed, summary.Skipped
	report.FailedSubtests = summary.FailedSubtests
	report.PackageFailures, report.BuildFailures = summary.PackageFailures, summary.BuildFailures
	report.Status, err = appTestStatus(ctx.Err(), readErr, waitErr, len(summary.Failed))
	return report, err
}

// Go skips testdata and dot- or underscore-prefixed directories even when they
// start a recursive pattern. Only supplement roots owned by the current plan.
type appTestPackages []string

func hiddenAppTestRoot(name string) bool {
	return strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") || strings.EqualFold(name, "testdata")
}

func (roots *appTestPackages) collect(plan *generationPlan) {
	for name := range plan.modules {
		if hiddenAppTestRoot(name) {
			roots.collectPlannedRoots(plan.files)
			return
		}
	}
}

// The service may retain a resolver's original directory spelling after
// a rename. Each module writes one model file, including data-only modules.
func (roots *appTestPackages) collectPlannedRoots(files []generationFile) {
	const sep = string(filepath.Separator)
	for _, file := range files {
		if file.action == removeGeneratedFile {
			continue
		}
		var dir string
		switch {
		case strings.HasSuffix(file.path, sep+"model.gen.go") && strings.HasPrefix(file.path, "service"+sep):
			dir = filepath.Dir(filepath.Dir(file.path))
		case strings.HasSuffix(file.path, sep+"main.gen.go") && strings.HasPrefix(file.path, "lucis"+sep):
			dir = filepath.Dir(file.path)
		default:
			continue
		}
		name := filepath.Base(dir)
		if hiddenAppTestRoot(name) {
			*roots = append(*roots, dir)
		}
	}
}

// A case-only rename may leave Testdata on disk. Go's wildcard matches
// that spelling. Adding its lowercase alias would list the same package twice.
func wildcardSkipsAppRoot(root string) (bool, error) {
	parent, name := filepath.Split(root)
	if strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
		return true, nil
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() == "testdata" {
			return matchesEntryDirectory(filepath.Join(parent, entry.Name()), []string{root}, entry)
		}
	}
	return false, nil
}

func nestedAppTestModule(dir string) (bool, error) {
	info, err := os.Stat(filepath.Join(dir, "go.mod"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check test module boundary: %w", err)
	}
	return !info.IsDir(), nil
}

func (roots appTestPackages) inModule() ([]string, error) {
	var directories []string
candidate:
	for _, root := range roots {
		if !filepath.IsLocal(root) || strings.Contains(root, "...") {
			return nil, fmt.Errorf("invalid test module path %q", root)
		}
		skipped, err := wildcardSkipsAppRoot(root)
		if err != nil {
			return nil, fmt.Errorf("locate test module %s: %w", root, err)
		}
		if !skipped {
			continue
		}
		// Starting go list here would otherwise select an enclosing nested module.
		for dir := root; dir != "."; dir = filepath.Dir(dir) {
			nested, err := nestedAppTestModule(dir)
			if err != nil {
				return nil, err
			}
			if nested {
				continue candidate
			}
		}
		directories = append(directories, root)
	}
	slices.Sort(directories)
	return slices.Compact(directories), nil
}

// Resolve the platform while go list discovers the active test packages.
func prepareAppTests(ctx context.Context, names []string, log io.Writer, extra ...string) (testrun.Selection, []*exec.Cmd, error) {
	var launcher string
	var launcherErr error
	var prepare sync.WaitGroup
	prepare.Go(func() { launcher, launcherErr = appTestLauncherArgument(ctx, os.Executable) })
	selection, err := appTestSelection(ctx, names, log, extra...)
	prepare.Wait()
	if err != nil {
		return selection, nil, err
	}
	if launcherErr != nil {
		return selection, nil, fmt.Errorf("start go test: %w", launcherErr)
	}
	groups := selection.Groups()
	commands := make([]*exec.Cmd, 0, len(groups))
	for _, group := range groups {
		commands = append(commands, appGoTestCommand(ctx, group, launcher))
	}
	return selection, commands, nil
}

func appTestSelection(ctx context.Context, names []string, log io.Writer, generated ...string) (testrun.Selection, error) {
	roots, err := appTestPackages(generated).inModule()
	if err != nil {
		return testrun.Selection{}, err
	}
	const fields = "-json=Dir,ImportPath,TestGoFiles,XTestGoFiles,IgnoredGoFiles,Error"
	args := []string{fields, "./..."}
	if len(names) > 0 {
		args = []string{"-e", fields + ",Root", "./..."}
	}
	listing, err := listAppTestPackages(ctx, log, "", args)
	if err != nil {
		return testrun.Selection{}, err
	}
	var supplements [][]byte
	for _, root := range roots {
		// Starting at "." admits this root while Go still applies its normal
		// rules for build constraints, ignore directives and descendants.
		list, err := listAppTestPackages(ctx, log, root, []string{"-e", fields + ",Root", "./..."})
		if err != nil {
			return testrun.Selection{}, err
		}
		if len(list) != 0 {
			supplements = append(supplements, list)
		}
	}
	selection, err := testrun.Select(listing, names, supplements...)
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
	}
	return selection, err
}

func listAppTestPackages(ctx context.Context, log io.Writer, directory string, args []string) ([]byte, error) {
	cmd := appGoCommand(ctx, "list", args...)
	cmd.Dir, cmd.Stderr = directory, log
	list, err := cmd.Output()
	if err != nil {
		if directory != "" {
			return nil, fmt.Errorf("start go test discovery in test module directory %s: %w", directory, err)
		}
		return nil, fmt.Errorf("start go test discovery: %w", err)
	}
	return list, nil
}

func appGoTestCommand(ctx context.Context, group testrun.TestGroup, launcher string) *exec.Cmd {
	names := group.Names
	pattern := "."
	if len(names) == 1 {
		pattern = "^" + regexp.QuoteMeta(names[0]) + "$"
	} else if len(names) > 1 {
		terms := make([]string, len(names))
		for i, name := range names {
			terms[i] = regexp.QuoteMeta(name)
		}
		pattern = "^(" + strings.Join(terms, "|") + ")$"
	}
	flags := []string{"-json", "-count=1", "-run=" + pattern, launcher}
	return appGoCommand(ctx, "test", append(flags, group.Packages...)...)
}

func appTestLauncherArgument(ctx context.Context, executable func() (string, error)) (string, error) {
	arg, err := appTestExecArg(executable())
	if err != nil {
		return "", err
	}
	platform, err := appGoCommand(ctx, "env", "GOOS", "GOARCH", "GOHOSTOS", "GOHOSTARCH").Output()
	if err != nil {
		return "", fmt.Errorf("find Go test platform: %w", err)
	}
	runner, err := appTestCrossRunner(platform)
	if err != nil {
		return "", err
	}
	if runner != "" {
		arg += " " + runner
	}
	return arg, nil
}

func appGoCommand(ctx context.Context, subcommand string, args ...string) *exec.Cmd {
	prefix := []string{subcommand}
	if subcommand != "env" {
		prefix = append(prefix, "-overlay=", "-modfile=")
	}
	cmd := exec.CommandContext(ctx, "go", append(prefix, args...)...)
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

func readAppTestGroups(ctx context.Context, commands []*exec.Cmd, log io.Writer) (testrun.Summary, error, error) {
	if len(commands) == 1 {
		return readAppGoTests(commands[0], log)
	}
	var readErr, waitErr error
	groups := make([]testrun.Summary, 0, len(commands))
	for _, cmd := range commands {
		if ctx.Err() != nil {
			break
		}
		summary, groupReadErr, groupWaitErr := readAppGoTests(cmd, log)
		groups = append(groups, summary)
		readErr = errors.Join(readErr, groupReadErr)
		if len(summary.Failed) == 0 {
			// A failure in another group cannot explain this process exit.
			readErr = errors.Join(readErr, groupWaitErr)
		} else {
			waitErr = errors.Join(waitErr, groupWaitErr)
		}
	}
	return testrun.MergeSummaries(groups), readErr, waitErr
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
		_, err = fmt.Fprintf(out, "Observed subtest failures for incomplete top-level tests\n%s\n", strings.Join(report.FailedSubtests, "\n"))
	}
	return err
}
