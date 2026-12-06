package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunServerUsesGoCommand(t *testing.T) {
	if kind := os.Getenv("LUXO_TEST_RUN_ENTRY_CHILD"); kind != "" {
		err := runServer(nil, nil)
		if kind == "success" || kind == "held-stderr" {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() == 0 {
				t.Fatalf("Go failure was not propagated: %v", err)
			}
			if strings.Contains(err.Error(), "go mod tidy") != (kind == "missing-sum") {
				t.Fatalf("unexpected dependency advice for %s: %v", kind, err)
			}
			fmt.Println("launcher observed Go failure")
		}
		return
	}
	for _, kind := range []string{"success", "exit", "compile", "missing-sum", "held-stderr", "held-stderr-exit"} {
		t.Run(kind, func(t *testing.T) {
			prepareRunEntryProject(t, kind)
			before := addProjectSnapshot(t)
			command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunServerUsesGoCommand$", "-test.v")
			if directory := flag.Lookup("test.gocoverdir"); directory != nil && directory.Value.String() != "" {
				command.Args = append(command.Args, "-test.gocoverdir="+directory.Value.String())
			}
			command.Env = append(os.Environ(), "LUXO_TEST_RUN_ENTRY_CHILD="+kind)
			command.Stdin = strings.NewReader("input from caller\n")
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			var err error
			if strings.HasPrefix(kind, "held-stderr") {
				err = runEntryWithOpenStdin(t, command)
			} else {
				err = command.Run()
			}
			if err != nil {
				t.Fatalf("launcher child failed: %v\n%s\n%s", err, stdout.String(), stderr.String())
			}
			assertRunEntryStreams(t, kind, stdout.String(), stderr.String())
			assertAddProjectSnapshot(t, before)
		})
	}
}

func runEntryWithOpenStdin(t *testing.T, command *exec.Cmd) error {
	t.Helper()
	input, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer release.Close()
	command.Stdin = input
	exited := make(chan error, 1)
	go func() { exited <- command.Run() }()
	select {
	case err := <-exited:
		return err
	case <-time.After(8 * time.Second):
		// Unblock the descendant even when the launcher regresses.
		release.Close()
		<-exited
		return errors.New("launcher waited for the descendant to close stderr")
	}
}

func prepareRunEntryProject(t *testing.T, kind string) {
	t.Helper()
	enterCacheGenerationScratch(t)
	// Only the standard-library fixtures use a workspace.
	t.Setenv("GOWORK", "auto")
	if err := os.MkdirAll("lucis/app", 0700); err != nil {
		t.Fatal(err)
	}
	source := "package main\nimport (\"fmt\"; \"io\"; \"os\")\nfunc main() { value, err := io.ReadAll(os.Stdin); if err != nil { panic(err) }; fmt.Printf(\"run stdout: %s\", value); fmt.Fprintln(os.Stderr, \"run stderr\") }\n"
	goMod := "module example.com/cli-run-probe\n\ngo 1.27.4\n"
	switch kind {
	case "exit":
		source = "package main\nimport (\"fmt\"; \"os\")\nfunc main() { fmt.Fprintln(os.Stderr, \"run exit sentinel\"); os.Exit(23) }\n"
	case "compile":
		source = "package main\nfunc main() { missingRunEntrySymbol() }\n"
	case "missing-sum":
		t.Setenv("GOWORK", "off")
		t.Setenv("GOPROXY", "off")
		t.Setenv("GOFLAGS", "-mod=readonly")
		goMod += "\nrequire example.com/cli-run-dependency v1.0.0\n"
		source = "package main\nimport _ \"example.com/cli-run-dependency\"\nfunc main() {}\n"
	case "held-stderr", "held-stderr-exit":
		source = inheritedStderrProgram
		if kind == "held-stderr-exit" {
			source += "\nos.Exit(23)\n"
		}
		source += "}\n"
	}
	files := map[string]string{
		"go.mod":                goMod,
		"lucis/app/main.gen.go": source,
	}
	if kind != "missing-sum" {
		files["go.work"] = "go 1.27.4\n\nuse .\n"
	}
	for path, data := range files {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

const inheritedStderrProgram = `package main
import ("fmt"; "io"; "os"; "os/exec")
func main() {
    if len(os.Args) > 1 {
        io.Copy(io.Discard, os.Stdin)
        return
    }
    descendant := exec.Command(os.Args[0], "hold-stderr")
    descendant.Stdin, descendant.Stderr = os.Stdin, os.Stderr
    if err := descendant.Start(); err != nil { panic(err) }
    fmt.Fprintln(os.Stderr, "inherited stderr sentinel")
`

func assertRunEntryStreams(t *testing.T, kind, stdout, stderr string) {
	t.Helper()
	if kind == "success" {
		if !strings.Contains(stdout, "run stdout: input from caller\n") || stderr != "run stderr\n" {
			t.Fatalf("Go standard streams were not inherited: %q %q", stdout, stderr)
		}
		return
	}
	if kind == "held-stderr" {
		if stderr != "inherited stderr sentinel\n" {
			t.Fatalf("Go stderr was not forwarded: %q", stderr)
		}
		return
	}
	if !strings.Contains(stdout, "launcher observed Go failure") {
		t.Fatalf("missing observed Go error: %s", stdout)
	}
	marker := "run exit sentinel"
	switch kind {
	case "compile":
		marker = "undefined: missingRunEntrySymbol"
	case "missing-sum":
		marker = "missing go.sum entry for module providing package example.com/cli-run-dependency"
	case "held-stderr-exit":
		marker = "exit status 23"
	}
	if !strings.Contains(stderr, marker) {
		t.Fatalf("Go diagnostic was not inherited: %q", stderr)
	}
}

func TestRunServerChecksEntryBeforeToolLookup(t *testing.T) {
	enterCacheGenerationScratch(t)
	t.Setenv("PATH", filepath.Join(mustWorkingDirectory(t), "no-go-here"))
	before := addProjectSnapshot(t)
	err := runServer(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "main.gen.go not found") {
		t.Fatalf("missing entry did not precede tool lookup: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestRunServerPropagatesToolLookupFailure(t *testing.T) {
	prepareRunEntryProject(t, "success")
	t.Setenv("PATH", filepath.Join(mustWorkingDirectory(t), "no-go-here"))
	before := addProjectSnapshot(t)
	if err := runServer(nil, nil); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("Go tool lookup failure was lost: %v", err)
	}
	assertAddProjectSnapshot(t, before)
}

func TestRunDiagnosticsAcrossWrites(t *testing.T) {
	message := "other: missing go.sum entries\nlucis/app/main.gen.go:2:8:" + goSumDiagnostic + " for module providing package example.com/dependency\n"
	for split := 0; split <= len(message); split++ {
		var output bytes.Buffer
		diagnostic := runDiagnostics{Writer: &output}
		fmt.Fprint(&diagnostic, message[:split])
		fmt.Fprint(&diagnostic, message[split:])
		if diagnostic.matched != len(goSumDiagnostic) || output.String() != message {
			t.Fatalf("split at %d lost the diagnostic or stderr", split)
		}
	}
}
