package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const appTestExec = "--luxo-go-test-exec"

// Run as the test driver's -exec prefix, before parsing application flags.
// The test binary receives Go's original arguments and environment.
func init() {
	if len(os.Args) < 2 || os.Args[1] != appTestExec {
		return
	}
	os.Exit(appTestLauncherExit(startAppTestBinary(os.Args[2:], os.Stdout), os.Stderr))
}

func appTestLauncherExit(err error, log io.Writer) int {
	if err == nil {
		return 0
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	fmt.Fprintln(log, err)
	return 1
}

// Explicit -exec replaces Go's automatic go_GOOS_GOARCH_exec lookup.
// Keep the same fallback to direct execution when no runner is installed.
func appTestCrossRunner(platform []byte) (string, error) {
	fields := strings.Fields(string(platform))
	if len(fields) != 4 {
		return "", errors.New("incomplete go env test platform")
	}
	if fields[0] == fields[2] && fields[1] == fields[3] {
		return "", nil
	}
	name := "go_" + fields[0] + "_" + fields[1] + "_exec"
	if !isAppTestCrossRunner(name) {
		return "", errors.New("invalid go env test platform")
	}
	if _, err := exec.LookPath(name); err != nil {
		return "", nil
	}
	return name, nil
}

func isAppTestCrossRunner(name string) bool {
	ok, _ := regexp.MatchString(`^go_[a-z0-9]+_[a-z0-9]+_exec$`, name)
	return ok
}

// The Go command splits -exec into words without shell escapes.
func appTestExecArg(path string, err error) (string, error) {
	if err != nil {
		return "", fmt.Errorf("find Luxo test launcher: %w", err)
	}
	if strings.ContainsAny(path, " \t\r\n") {
		switch {
		case !strings.Contains(path, `"`):
			path = `"` + path + `"`
		case !strings.Contains(path, "'"):
			path = "'" + path + "'"
		default:
			return "", errors.New("cannot quote the Luxo executable path for go test -exec")
		}
	}
	return "-exec=" + path + " " + appTestExec, nil
}

func startAppTestBinary(args []string, out io.Writer) error {
	test := args
	if len(args) > 0 && !filepath.IsAbs(args[0]) && isAppTestCrossRunner(args[0]) {
		runner, err := exec.LookPath(args[0])
		if err != nil {
			return err
		}
		args[0] = runner
		test = args[1:]
	}
	if len(test) < 2 || !filepath.IsAbs(test[0]) ||
		!strings.HasSuffix(strings.TrimSuffix(test[0], ".exe"), ".test") ||
		!slices.Contains(test[1:], "-test.v=test2json") {
		return errors.New("expected a go test -json test binary")
	}
	// Go accepts unmarked -v output until it sees the first test2json
	// control line. An empty NAME starts framing without emitting an event.
	// A TestMain can now print another package's verbose logs before m.Run.
	if _, err := io.WriteString(out, "\x16=== NAME  \n"); err != nil {
		return err
	}
	return execAppTestBinary(args)
}
